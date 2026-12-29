<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { LayoutEdge, LayoutNode, LayoutState, ViewportTransform } from './layoutEngine'
import {
  clipEdge,
  fitViewport,
  matchesStatusFilter,
  polygonPointsAttr,
  type GraphStatusFilter,
} from './layoutEngine'

export type GraphGlyphKind =
  | 'entity'
  | 'event'
  | 'type'
  | 'process_definition'
  | 'process_instance'
  | 'claim'
  | 'observation'

export interface GraphNodeStage7Meta {
  objectKind?: string
  autoAcceptLinks?: boolean
  processVersion?: number
  stateLabel?: string
  spawnBasisStatus?: string
  propSummary?: string
  pendingAction?: 'create' | 'archive'
}

const props = withDefaults(
  defineProps<{
    layout: LayoutState
    selectedId?: string | null
    statusFilter?: GraphStatusFilter
    hiddenKinds?: ReadonlyArray<GraphGlyphKind>
    nodeMetaById?: Record<string, GraphNodeStage7Meta>
    width?: number
    height?: number
  }>(),
  {
    selectedId: null,
    statusFilter: 'all',
    hiddenKinds: () => [],
    nodeMetaById: () => ({}),
    width: 1000,
    height: 700,
  },
)

const emit = defineEmits<{
  select: [nodeId: string]
  expand: [nodeId: string]
  collapse: [nodeId: string]
  'drag-node': [payload: { nodeId: string; x: number; y: number }]
  'drag-end': [payload: { nodeId: string; x: number; y: number; moved: boolean }]
}>()

const svgEl = ref<SVGSVGElement | null>(null)
const transform = ref<ViewportTransform>({ scale: 1, x: 0, y: 0 })
const canvasWidth = ref(props.width)
const canvasHeight = ref(props.height)
let resizeObserver: ResizeObserver | null = null

const dragging = ref<{
  nodeId: string
  pointerId: number
  startClientX: number
  startClientY: number
  grabOffsetX: number
  grabOffsetY: number
  lastX: number
  lastY: number
} | null>(null)
let didDrag = false

const panning = ref<{
  pointerId: number
  startClientX: number
  startClientY: number
  originX: number
  originY: number
} | null>(null)

const hiddenKindSet = computed(() => new Set<string>(props.hiddenKinds ?? []))

function nodeStage7Record(node: LayoutNode): Record<string, unknown> {
  return node as unknown as Record<string, unknown>
}

function nodeStage7Meta(node: LayoutNode): GraphNodeStage7Meta | undefined {
  if (node.kind === 'opaque' || node.opaque) return undefined
  const byId = props.nodeMetaById?.[node.id]
  if (byId) return byId
  if (node.entityId && !node.entityId.startsWith('opaque:')) return props.nodeMetaById?.[node.entityId]
  return undefined
}

function resolveObjectKind(
  node: LayoutNode,
): 'entity' | 'event' | 'type' | 'process_definition' | 'process_instance' {
  const meta = nodeStage7Meta(node)
  const raw = nodeStage7Record(node)
  const candidate = String(
    meta?.objectKind ??
      raw.objectKind ??
      raw.object_kind ??
      raw.entityKind ??
      raw.entity_kind ??
      'entity',
  )
    .trim()
    .toLowerCase()
  switch (candidate) {
    case 'event':
      return 'event'
    case 'type':
      return 'type'
    case 'process_definition':
      return 'process_definition'
    case 'process_instance':
      return 'process_instance'
    default:
      return 'entity'
  }
}

function glyphKindOf(node: LayoutNode): GraphGlyphKind {
  if (node.kind === 'claim') return 'claim'
  if (node.kind === 'observation') return 'observation'
  if (node.kind === 'opaque') return 'entity'
  return resolveObjectKind(node)
}

function isAutoAcceptLinks(node: LayoutNode): boolean {
  if (node.kind !== 'entity' || node.opaque || resolveObjectKind(node) !== 'entity') return false
  const meta = nodeStage7Meta(node)
  if (typeof meta?.autoAcceptLinks === 'boolean') return meta.autoAcceptLinks
  const raw = nodeStage7Record(node)
  return raw.autoAcceptLinks === true || raw.auto_accept_links === true
}

function processVersionTag(node: LayoutNode): string {
  const meta = nodeStage7Meta(node)
  const raw = nodeStage7Record(node)
  const version = meta?.processVersion ?? raw.processVersion ?? raw.process_def_version
  if (typeof version === 'number' && Number.isFinite(version) && version > 0) {
    return `@v${Math.trunc(version)}`
  }
  return '@v1'
}

function processStateLabel(node: LayoutNode): string {
  const meta = nodeStage7Meta(node)
  const raw = nodeStage7Record(node)
  const label = meta?.stateLabel ?? raw.stateLabel ?? raw.current_state
  return typeof label === 'string' && label.trim() !== '' ? label.trim() : ''
}

function spawnBasisStatusOf(node: LayoutNode): string {
  const meta = nodeStage7Meta(node)
  const raw = nodeStage7Record(node)
  const status = meta?.spawnBasisStatus ?? raw.spawnBasisStatus ?? raw.spawn_basis_status
  return typeof status === 'string' ? status.trim().toUpperCase() : ''
}

function typePropSummary(node: LayoutNode): string {
  const meta = nodeStage7Meta(node)
  const raw = nodeStage7Record(node)
  const summary = meta?.propSummary ?? raw.propSummary ?? raw.prop_summary
  if (typeof summary === 'string' && summary.trim() !== '') {
    return summary.trim().slice(0, 14)
  }
  return '同类隔离'
}

function pendingActionOf(node: LayoutNode): 'create' | 'archive' | null {
  const meta = nodeStage7Meta(node)
  const raw = nodeStage7Record(node)
  const action = meta?.pendingAction ?? raw.pendingAction ?? raw.pending_action
  if (action === 'create' || action === 'archive') return action
  return null
}

function canExpandNode(node: LayoutNode): boolean {
  if (node.kind !== 'entity' || node.opaque) return false
  // Type nodes obey two-stage fanout isolation and never expose reverse-instance expansion.
  if (resolveObjectKind(node) === 'type') return false
  return true
}

function flagPolygonPoints(radius: number): string {
  const w = Number((radius * 1.15).toFixed(2))
  const h = Number((radius * 0.68).toFixed(2))
  const notch = Number((w * 0.56).toFixed(2))
  return `${-w},${-h} ${w},${-h} ${notch},0 ${w},${h} ${-w},${h}`
}

function boxPolygonPoints(halfW: number, halfH: number): string {
  const w = Number(halfW.toFixed(2))
  const h = Number(halfH.toFixed(2))
  return `${-w},${-h} ${w},${-h} ${w},${h} ${-w},${h}`
}

const hideObservationsByLod = computed(() => transform.value.scale < 0.55)

const visibleNodes = computed<LayoutNode[]>(() => {
  const lodHideObs = hideObservationsByLod.value
  const nodes = Object.values(props.layout.nodes).filter(
    (node) =>
      !(lodHideObs && node.kind === 'observation' && node.id !== props.selectedId) &&
      matchesStatusFilter(node, props.statusFilter) &&
      !hiddenKindSet.value.has(glyphKindOf(node)),
  )
  const priority: Record<string, number> = { claim: 0, observation: 1, entity: 2, opaque: 3 }
  return nodes.sort((a, b) => {
    const diff = (priority[a.kind] ?? 0) - (priority[b.kind] ?? 0)
    if (diff !== 0) return diff
    if (a.id === props.layout.rootId) return 1
    if (b.id === props.layout.rootId) return -1
    return a.id.localeCompare(b.id)
  })
})

const visibleNodeIds = computed(() => new Set(visibleNodes.value.map((node) => node.id)))

const visibleEdges = computed<LayoutEdge[]>(() =>
  props.layout.edges.filter(
    (edge) => visibleNodeIds.value.has(edge.from) && visibleNodeIds.value.has(edge.to),
  ),
)

const renderEdges = computed(() =>
  visibleEdges.value
    .map((edge) => {
      const from = props.layout.nodes[edge.from]
      const to = props.layout.nodes[edge.to]
      if (!from || !to) return null
      return { edge, line: clipEdge(from, to) }
    })
    .filter((item): item is NonNullable<typeof item> => item !== null),
)

const focusNeighborhood = computed<{
  active: boolean
  nodeIds: Set<string>
  edgeIds: Set<string>
}>(() => {
  const selId = props.selectedId
  const nodeIds = new Set<string>()
  const edgeIds = new Set<string>()
  if (!selId || !props.layout.nodes[selId]) {
    return { active: false, nodeIds, edgeIds }
  }
  const sel = props.layout.nodes[selId]
  nodeIds.add(selId)

  const claimIds = new Set<string>()
  if (sel.kind === 'claim') {
    claimIds.add(selId)
  } else if (sel.kind === 'observation') {
    if (sel.parentId && props.layout.nodes[sel.parentId]) {
      claimIds.add(sel.parentId)
      nodeIds.add(sel.parentId)
    }
  } else {
    // Entity or opaque: collect all incident relation/standalone claim diamonds.
    for (const edge of props.layout.edges) {
      if (edge.from === selId && props.layout.nodes[edge.to]?.kind === 'claim') {
        claimIds.add(edge.to)
      } else if (edge.to === selId && props.layout.nodes[edge.from]?.kind === 'claim') {
        claimIds.add(edge.from)
      }
    }
  }

  for (const cid of claimIds) {
    nodeIds.add(cid)
    const claimNode = props.layout.nodes[cid]
    if (claimNode?.fromEntity && props.layout.nodes[claimNode.fromEntity]) {
      nodeIds.add(claimNode.fromEntity)
    }
    if (claimNode?.toEntity && props.layout.nodes[claimNode.toEntity]) {
      nodeIds.add(claimNode.toEntity)
    }
    if (claimNode?.entityId && props.layout.nodes[claimNode.entityId]) {
      nodeIds.add(claimNode.entityId)
    }
  }

  // Include attached observations for highlighted claims (when selecting a claim or entity).
  for (const edge of props.layout.edges) {
    if (edge.kind === 'observation') {
      if (claimIds.has(edge.from) || claimIds.has(edge.to) || edge.from === selId || edge.to === selId) {
        nodeIds.add(edge.from)
        nodeIds.add(edge.to)
        edgeIds.add(edge.id)
      }
    } else if (claimIds.has(edge.from) || claimIds.has(edge.to)) {
      nodeIds.add(edge.from)
      nodeIds.add(edge.to)
      edgeIds.add(edge.id)
    }
  }

  return { active: true, nodeIds, edgeIds }
})

function isEdgeHighlighted(edge: LayoutEdge): boolean {
  return focusNeighborhood.value.active && focusNeighborhood.value.edgeIds.has(edge.id)
}

function isEdgeDimmed(edge: LayoutEdge): boolean {
  return focusNeighborhood.value.active && !focusNeighborhood.value.edgeIds.has(edge.id)
}

function isNodeRelated(node: LayoutNode): boolean {
  return (
    focusNeighborhood.value.active &&
    node.id !== props.selectedId &&
    focusNeighborhood.value.nodeIds.has(node.id)
  )
}

function isNodeDimmed(node: LayoutNode): boolean {
  return focusNeighborhood.value.active && !focusNeighborhood.value.nodeIds.has(node.id)
}

function markerFor(edge: LayoutEdge): string {
  const bucket = edge.statusBucket ?? 'active'
  return `url(#graph-arrow-${bucket})`
}

function edgeColor(edge: LayoutEdge): string {
  const bucket = edge.statusBucket ?? 'active'
  if (edge.kind === 'observation') return 'var(--erya-neutral-ash, #7d858f)'
  if (bucket === 'pending') return 'var(--erya-signal-amber, #d6a84b)'
  if (bucket === 'disconnected') return 'var(--erya-signal-crimson, #d05a5a)'
  return 'var(--erya-neutral-slate, #8a949f)'
}

function edgeDash(edge: LayoutEdge): string | undefined {
  const bucket = edge.statusBucket ?? 'active'
  if (edge.kind === 'observation') return '3 3'
  if (bucket === 'pending' || bucket === 'disconnected') return '5 4'
  if (isEdgeHighlighted(edge)) return '8 4'
  return undefined
}

function entityStroke(node: LayoutNode): string {
  if (node.kind === 'opaque') return 'var(--erya-neutral-ash, #7d858f)'
  if (node.id === props.layout.rootId) return 'var(--erya-signal-ice, #7aa7c7)'
  if ((node.visibility ?? 'PUBLIC').toUpperCase() === 'PUBLIC') {
    return 'var(--erya-signal-sage, #7fb08a)'
  }
  return 'var(--erya-signal-ice, #7aa7c7)'
}

function entityFill(node: LayoutNode): string {
  if (node.kind === 'opaque') return 'rgba(125, 133, 143, 0.08)'
  if (node.id === props.layout.rootId) return 'rgba(122, 167, 199, 0.16)'
  if ((node.visibility ?? 'PUBLIC').toUpperCase() === 'PUBLIC') {
    return 'rgba(127, 176, 138, 0.14)'
  }
  return 'rgba(122, 167, 199, 0.14)'
}

function claimStroke(node: LayoutNode): string {
  const bucket = node.statusBucket ?? 'active'
  if (bucket === 'pending') return 'var(--erya-signal-amber, #d6a84b)'
  if (bucket === 'disconnected') return 'var(--erya-signal-crimson, #d05a5a)'
  return 'var(--erya-signal-sage, #7fb08a)'
}

function claimFill(node: LayoutNode): string {
  const bucket = node.statusBucket ?? 'active'
  if (bucket === 'pending') return 'rgba(214, 168, 75, 0.14)'
  if (bucket === 'disconnected') return 'rgba(208, 90, 90, 0.12)'
  return 'rgba(127, 176, 138, 0.14)'
}

function claimDash(node: LayoutNode): string | undefined {
  const bucket = node.statusBucket ?? 'active'
  return bucket === 'active' ? undefined : '4 3'
}

function observationStroke(node: LayoutNode): string {
  const category = (node.observation?.media_category ?? '').toUpperCase()
  if (category === 'AUDIO' || category === 'VIDEO') {
    return 'var(--erya-signal-ice, #7aa7c7)'
  }
  return 'var(--erya-signal-sage, #7fb08a)'
}

function observationFill(node: LayoutNode): string {
  const category = (node.observation?.media_category ?? '').toUpperCase()
  if (category === 'AUDIO' || category === 'VIDEO') {
    return 'rgba(122, 167, 199, 0.2)'
  }
  return 'rgba(127, 176, 138, 0.2)'
}

function nodeLabel(node: LayoutNode): string {
  if (node.kind === 'opaque') return '[无权查看]'
  const raw = node.label || node.title || node.predicate || node.id
  const compact = raw.replace(/\s+/g, ' ').trim()
  if (compact.length <= 18) return compact
  return `${compact.slice(0, 17)}…`
}

function nodeSubLabel(node: LayoutNode): string {
  if (node.kind !== 'entity' || node.opaque) return ''
  const id = (node.entityId ?? node.id).trim()
  const primary = (node.displayName ?? node.label ?? '').trim()
  if (!primary || primary === id) return ''
  if (id.length <= 22) return id
  return `${id.slice(0, 21)}…`
}

function isExpanded(node: LayoutNode): boolean {
  return props.layout.expanded[node.id] === true
}

function nodeTransform(node: LayoutNode): string {
  return `translate(${node.x.toFixed(2)}, ${node.y.toFixed(2)})`
}


let skipNextClickNodeId: string | null = null
let focusDismissTimer: ReturnType<typeof setTimeout> | null = null

function scheduleFocusDismiss(target: EventTarget | null): void {
  if (focusDismissTimer !== null) {
    clearTimeout(focusDismissTimer)
    focusDismissTimer = null
  }
  const focusable = target as { blur?: () => void } | null
  if (!focusable || typeof focusable.blur !== 'function') return
  focusDismissTimer = setTimeout(() => {
    focusDismissTimer = null
    if (document.activeElement === (focusable as unknown as Element)) {
      focusable.blur?.()
    }
  }, 3000)
}

function onNodeClick(node: LayoutNode, event?: MouseEvent): void {
  scheduleFocusDismiss(event?.currentTarget ?? null)
  if (didDrag) {
    didDrag = false
    return
  }
  if (skipNextClickNodeId === node.id) {
    skipNextClickNodeId = null
    return
  }
  emit('select', node.id)
}

function onToggle(node: LayoutNode, event?: Event): void {
  scheduleFocusDismiss(event?.currentTarget ?? null)
  if (!canExpandNode(node)) return
  if (isExpanded(node)) {
    emit('collapse', node.id)
  } else {
    emit('expand', node.id)
  }
}

function onNodeKeydown(event: KeyboardEvent, node: LayoutNode): void {
  if (event.key === 'Enter' || event.key === ' ') {
    event.preventDefault()
    emit('select', node.id)
  }
}

function clientToCanvas(clientX: number, clientY: number): { x: number; y: number } {
  const rect = svgEl.value?.getBoundingClientRect?.()
  const left = rect && rect.width > 0 ? rect.left : 0
  const top = rect && rect.height > 0 ? rect.top : 0
  const scaleX = rect && rect.width > 0 ? rect.width / canvasWidth.value : 1
  const scaleY = rect && rect.height > 0 ? rect.height / canvasHeight.value : 1
  return {
    x: (clientX - left) / scaleX,
    y: (clientY - top) / scaleY,
  }
}

function clientToWorld(clientX: number, clientY: number): { x: number; y: number } {
  const point = clientToCanvas(clientX, clientY)
  return {
    x: (point.x - transform.value.x) / transform.value.scale,
    y: (point.y - transform.value.y) / transform.value.scale,
  }
}

function worldBounds(): {
  minX: number
  minY: number
  maxX: number
  maxY: number
  width: number
  height: number
} {
  const scale = transform.value.scale
  const minX = (0 - transform.value.x) / scale
  const minY = (0 - transform.value.y) / scale
  const maxX = (canvasWidth.value - transform.value.x) / scale
  const maxY = (canvasHeight.value - transform.value.y) / scale
  return { minX, minY, maxX, maxY, width: maxX - minX, height: maxY - minY }
}

function capturePointer(pointerId: number | undefined): void {
  if (typeof pointerId !== 'number') return
  try {
    svgEl.value?.setPointerCapture?.(pointerId)
  } catch {
    // Synthetic or JSDOM pointer events may not have an active pointerId.
  }
}

function releasePointer(pointerId: number | undefined): void {
  if (typeof pointerId !== 'number') return
  try {
    if (svgEl.value?.hasPointerCapture?.(pointerId)) {
      svgEl.value.releasePointerCapture(pointerId)
    }
  } catch {
    // Ignore release errors on detached or synthetic pointers.
  }
}

function beginNodeDrag(event: PointerEvent, node: LayoutNode): void {
  if (event.button !== undefined && event.button !== 0) return
  scheduleFocusDismiss(event.currentTarget)
  didDrag = false
  skipNextClickNodeId = null
  const world = clientToWorld(event.clientX, event.clientY)
  dragging.value = {
    nodeId: node.id,
    pointerId: event.pointerId,
    startClientX: event.clientX,
    startClientY: event.clientY,
    grabOffsetX: node.x - world.x,
    grabOffsetY: node.y - world.y,
    lastX: node.x,
    lastY: node.y,
  }
}

function beginPan(event: PointerEvent): void {
  if (event.button !== undefined && event.button !== 0) return
  panning.value = {
    pointerId: event.pointerId,
    startClientX: event.clientX,
    startClientY: event.clientY,
    originX: transform.value.x,
    originY: transform.value.y,
  }
  capturePointer(event.pointerId)
}

function handlePointerMove(event: PointerEvent): void {
  if (dragging.value) {
    const dxScreen = event.clientX - dragging.value.startClientX
    const dyScreen = event.clientY - dragging.value.startClientY
    if (!didDrag && Math.hypot(dxScreen, dyScreen) > 3) {
      didDrag = true
      capturePointer(dragging.value.pointerId)
    }
    if (!didDrag) return
    const world = clientToWorld(event.clientX, event.clientY)
    const nextX = world.x + dragging.value.grabOffsetX
    const nextY = world.y + dragging.value.grabOffsetY
    dragging.value.lastX = nextX
    dragging.value.lastY = nextY
    emit('drag-node', {
      nodeId: dragging.value.nodeId,
      x: nextX,
      y: nextY,
    })
    return
  }
  if (panning.value) {
    const startCanvas = clientToCanvas(panning.value.startClientX, panning.value.startClientY)
    const curCanvas = clientToCanvas(event.clientX, event.clientY)
    transform.value = {
      ...transform.value,
      x: panning.value.originX + (curCanvas.x - startCanvas.x),
      y: panning.value.originY + (curCanvas.y - startCanvas.y),
    }
  }
}

function handlePointerUp(): void {
  if (dragging.value) {
    const finished = dragging.value
    const moved = didDrag
    dragging.value = null
    releasePointer(finished.pointerId)
    if (!moved) {
      skipNextClickNodeId = finished.nodeId
      emit('select', finished.nodeId)
    }
    emit('drag-end', {
      nodeId: finished.nodeId,
      x: finished.lastX,
      y: finished.lastY,
      moved,
    })
    return
  }
  if (panning.value) {
    const finished = panning.value
    panning.value = null
    releasePointer(finished.pointerId)
  }
}

function onWheel(event: WheelEvent): void {
  const factor = event.deltaY < 0 ? 1.1 : 1 / 1.1
  zoomBy(factor, event.clientX, event.clientY)
}

function zoomBy(factor: number, clientX?: number, clientY?: number): void {
  const nextScale = Math.min(3, Math.max(0.25, transform.value.scale * factor))
  if (clientX !== undefined && clientY !== undefined) {
    const point = clientToCanvas(clientX, clientY)
    const world = clientToWorld(clientX, clientY)
    transform.value = {
      scale: nextScale,
      x: point.x - world.x * nextScale,
      y: point.y - world.y * nextScale,
    }
    return
  }
  transform.value = { ...transform.value, scale: nextScale }
}

function fitToGraph(): void {
  transform.value = fitViewport(props.layout, canvasWidth.value, canvasHeight.value)
}

function resetView(): void {
  transform.value = {
    scale: 1,
    x: canvasWidth.value / 2,
    y: canvasHeight.value / 2,
  }
}

function measure(): void {
  const el = svgEl.value
  if (!el) return
  const width = el.clientWidth || props.width
  const height = el.clientHeight || props.height
  canvasWidth.value = width
  canvasHeight.value = height
}

watch(
  () => props.layout.rootId,
  () => {
    fitToGraph()
  },
  { immediate: true },
)

onMounted(() => {
  measure()
  fitToGraph()
  if (typeof ResizeObserver !== 'undefined' && svgEl.value) {
    resizeObserver = new ResizeObserver(() => {
      measure()
    })
    resizeObserver.observe(svgEl.value)
  }
  window.addEventListener('pointermove', handlePointerMove)
  window.addEventListener('pointerup', handlePointerUp)
  window.addEventListener('pointercancel', handlePointerUp)
})

onBeforeUnmount(() => {
  if (focusDismissTimer !== null) {
    clearTimeout(focusDismissTimer)
    focusDismissTimer = null
  }
  resizeObserver?.disconnect()
  resizeObserver = null
  window.removeEventListener('pointermove', handlePointerMove)
  window.removeEventListener('pointerup', handlePointerUp)
  window.removeEventListener('pointercancel', handlePointerUp)
})

defineExpose({
  fitToGraph,
  resetView,
  zoomBy,
  transform,
  worldBounds,
})
</script>

<template>
  <div class="graph-canvas-wrap" data-testid="graph-canvas-wrap">
    <svg
      ref="svgEl"
      class="graph-canvas"
      :class="{ 'is-dragging': dragging !== null || panning !== null }"
      data-testid="graph-canvas"
      :viewBox="`0 0 ${canvasWidth} ${canvasHeight}`"
      role="application"
      aria-label="关联图谱画布"
      @wheel.prevent="onWheel"
    >
      <defs>
        <marker
          id="graph-arrow-active"
          viewBox="0 0 10 10"
          refX="9"
          refY="5"
          markerWidth="7"
          markerHeight="7"
          orient="auto-start-reverse"
        >
          <path d="M 0 1 L 9 5 L 0 9 z" fill="var(--erya-signal-sage, #7fb08a)" />
        </marker>
        <marker
          id="graph-arrow-pending"
          viewBox="0 0 10 10"
          refX="9"
          refY="5"
          markerWidth="7"
          markerHeight="7"
          orient="auto-start-reverse"
        >
          <path d="M 0 1 L 9 5 L 0 9 z" fill="var(--erya-signal-amber, #d6a84b)" />
        </marker>
        <marker
          id="graph-arrow-disconnected"
          viewBox="0 0 10 10"
          refX="9"
          refY="5"
          markerWidth="7"
          markerHeight="7"
          orient="auto-start-reverse"
        >
          <path d="M 0 1 L 9 5 L 0 9 z" fill="var(--erya-signal-crimson, #d05a5a)" />
        </marker>
      </defs>

      <rect
        class="graph-canvas__bg"
        x="0"
        y="0"
        :width="canvasWidth"
        :height="canvasHeight"
        fill="transparent"
        @pointerdown.stop="beginPan"
      />

      <g
        class="graph-canvas__scene"
        :transform="`translate(${transform.x}, ${transform.y}) scale(${transform.scale})`"
      >
        <g class="graph-canvas__edges">
          <template v-for="item in renderEdges" :key="item.edge.id">
            <line
              class="graph-edge"
              :class="{
                'graph-edge--highlighted': isEdgeHighlighted(item.edge),
                'graph-edge--dimmed': isEdgeDimmed(item.edge),
              }"
              data-testid="graph-edge"
              :data-edge-id="item.edge.id"
              :data-edge-kind="item.edge.kind"
              :data-status-bucket="item.edge.statusBucket ?? 'active'"
              :x1="item.line.x1.toFixed(2)"
              :y1="item.line.y1.toFixed(2)"
              :x2="item.line.x2.toFixed(2)"
              :y2="item.line.y2.toFixed(2)"
              :stroke="
                isEdgeHighlighted(item.edge) && (item.edge.statusBucket ?? 'active') === 'active'
                  ? 'var(--erya-sig-ice-hi, #8db4d6)'
                  : edgeColor(item.edge)
              "
              :stroke-width="
                isEdgeHighlighted(item.edge)
                  ? item.edge.kind === 'observation'
                    ? 1.7
                    : 2.1
                  : item.edge.kind === 'observation'
                    ? 1.2
                    : 1.5
              "
              :stroke-dasharray="edgeDash(item.edge)"
              :marker-end="markerFor(item.edge)"
            />
          </template>
        </g>

        <g class="graph-canvas__nodes">
          <template v-for="node in visibleNodes" :key="node.id">
            <g
              class="graph-node"
              :class="{
                'graph-node--selected': selectedId === node.id,
                'graph-node--related': isNodeRelated(node),
                'graph-node--dimmed': isNodeDimmed(node),
                'graph-node--root': node.id === layout.rootId,
                'graph-node--opaque': node.kind === 'opaque',
                'graph-node--super': node.foldedSuperNode === true,
              }"
              :data-testid="`graph-node-${node.id}`"
              :data-node-id="node.id"
              :data-node-kind="node.kind"
              :data-object-kind="node.kind === 'entity' ? resolveObjectKind(node) : undefined"
              :data-opaque="node.opaque ? 'true' : undefined"
              :data-pending-action="pendingActionOf(node) ?? undefined"
              :data-status-bucket="node.statusBucket"
              :transform="nodeTransform(node)"
              role="button"
              :tabindex="0"
              :aria-label="node.kind === 'opaque' ? '[无权查看]' : nodeLabel(node)"
              @click.stop="onNodeClick(node, $event)"
              @keydown="onNodeKeydown($event, node)"
              @pointerdown.stop="beginNodeDrag($event, node)"
            >
              <rect
                v-if="selectedId === node.id"
                class="graph-node__reticle"
                :x="-(node.radius + 8)"
                :y="-(node.radius + 8)"
                :width="(node.radius + 8) * 2"
                :height="(node.radius + 8) * 2"
                fill="none"
                stroke="var(--erya-text-primary, #e6e9ed)"
                stroke-width="1"
                stroke-dasharray="4 4"
              />

              <template v-if="node.kind === 'entity' && resolveObjectKind(node) === 'event'">
                <polygon
                  class="graph-node__shape graph-node__shape--flag"
                  data-testid="graph-shape-flag"
                  :points="flagPolygonPoints(node.radius)"
                  :fill="pendingActionOf(node) === 'create' ? 'rgba(214, 168, 75, 0.14)' : 'rgba(214, 168, 75, 0.12)'"
                  :stroke="pendingActionOf(node) === 'archive' ? 'var(--erya-signal-crimson, #d05a5a)' : 'var(--erya-signal-amber, #d6a84b)'"
                  stroke-width="1.8"
                  :stroke-dasharray="pendingActionOf(node) ? '5 4' : undefined"
                />
                <text
                  class="graph-node__event-bolt"
                  data-testid="graph-event-bolt"
                  x="-4"
                  y="5"
                  text-anchor="middle"
                  font-size="14"
                  fill="var(--erya-signal-amber, #d6a84b)"
                >
                  ⚡
                </text>
                <text
                  class="graph-node__label"
                  :y="node.radius * 0.68 + 16"
                  text-anchor="middle"
                  font-size="11"
                  :text-decoration="pendingActionOf(node) === 'archive' ? 'line-through' : undefined"
                  fill="var(--erya-text-secondary, #aab2bc)"
                >
                  {{ nodeLabel(node) }}
                </text>
                <text
                  v-if="nodeSubLabel(node)"
                  class="graph-node__sublabel"
                  :y="node.radius + 30"
                  text-anchor="middle"
                  font-size="9.5"
                  fill="var(--erya-text-muted, #8394a9)"
                >
                  {{ nodeSubLabel(node) }}
                </text>
              </template>

              <template v-else-if="node.kind === 'entity' && resolveObjectKind(node) === 'type'">
                <polygon
                  class="graph-node__shape graph-node__shape--uml"
                  data-testid="graph-shape-uml"
                  :points="boxPolygonPoints(node.radius * 1.25, node.radius * 0.85)"
                  fill="rgba(77, 115, 150, 0.14)"
                  :stroke="pendingActionOf(node) === 'archive' ? 'var(--erya-signal-crimson, #d05a5a)' : 'var(--erya-signal-ice, #7aa7c7)'"
                  stroke-width="1.8"
                  :stroke-dasharray="pendingActionOf(node) ? '5 4' : undefined"
                />
                <line
                  class="graph-node__uml-divider"
                  :x1="(-node.radius * 1.25).toFixed(2)"
                  :y1="(-node.radius * 0.12).toFixed(2)"
                  :x2="(node.radius * 1.25).toFixed(2)"
                  :y2="(-node.radius * 0.12).toFixed(2)"
                  stroke="var(--erya-signal-ice, #7aa7c7)"
                  stroke-width="1.2"
                />
                <text
                  class="graph-node__uml-stereo"
                  :y="(-node.radius * 0.34).toFixed(2)"
                  text-anchor="middle"
                  font-size="9"
                  fill="var(--erya-signal-ice, #7aa7c7)"
                >
                  «type»
                </text>
                <text
                  class="graph-node__uml-compartment"
                  data-testid="graph-type-isolation-note"
                  :y="(node.radius * 0.42).toFixed(2)"
                  text-anchor="middle"
                  font-size="9"
                  fill="var(--erya-text-muted, #8394a9)"
                >
                  {{ typePropSummary(node) }}
                </text>
                <text
                  class="graph-node__label"
                  :y="node.radius * 0.85 + 16"
                  text-anchor="middle"
                  font-size="11"
                  :text-decoration="pendingActionOf(node) === 'archive' ? 'line-through' : undefined"
                  fill="var(--erya-text-secondary, #aab2bc)"
                >
                  {{ nodeLabel(node) }}
                </text>
                <text
                  v-if="nodeSubLabel(node)"
                  class="graph-node__sublabel"
                  :y="node.radius + 30"
                  text-anchor="middle"
                  font-size="9.5"
                  fill="var(--erya-text-muted, #8394a9)"
                >
                  {{ nodeSubLabel(node) }}
                </text>
              </template>

              <template v-else-if="node.kind === 'entity' && resolveObjectKind(node) === 'process_definition'">
                <polygon
                  class="graph-node__shape graph-node__shape--pdef"
                  data-testid="graph-shape-pdef"
                  :points="boxPolygonPoints(node.radius * 1.25, node.radius * 0.82)"
                  fill="rgba(77, 115, 150, 0.15)"
                  :stroke="pendingActionOf(node) === 'archive' ? 'var(--erya-signal-crimson, #d05a5a)' : 'var(--erya-signal-ice, #7aa7c7)'"
                  stroke-width="1.8"
                  :stroke-dasharray="pendingActionOf(node) ? '5 4' : undefined"
                />
                <line
                  class="graph-node__pdef-wall"
                  :x1="(-node.radius * 1.25 + 6).toFixed(2)"
                  :y1="(-node.radius * 0.82).toFixed(2)"
                  :x2="(-node.radius * 1.25 + 6).toFixed(2)"
                  :y2="(node.radius * 0.82).toFixed(2)"
                  stroke="var(--erya-signal-ice, #7aa7c7)"
                  stroke-width="1.2"
                />
                <line
                  class="graph-node__pdef-wall"
                  :x1="(node.radius * 1.25 - 6).toFixed(2)"
                  :y1="(-node.radius * 0.82).toFixed(2)"
                  :x2="(node.radius * 1.25 - 6).toFixed(2)"
                  :y2="(node.radius * 0.82).toFixed(2)"
                  stroke="var(--erya-signal-ice, #7aa7c7)"
                  stroke-width="1.2"
                />
                <text
                  class="graph-node__pdef-stereo"
                  :y="(-node.radius * 0.24).toFixed(2)"
                  text-anchor="middle"
                  font-size="8.5"
                  fill="var(--erya-signal-ice, #7aa7c7)"
                >
                  «process»
                </text>
                <text
                  class="graph-node__pdef-flow"
                  :y="(node.radius * 0.36).toFixed(2)"
                  text-anchor="middle"
                  font-size="10"
                  fill="var(--erya-text-primary, #c2ccd9)"
                >
                  ○→◎
                </text>
                <text
                  class="graph-node__label"
                  :y="node.radius * 0.82 + 16"
                  text-anchor="middle"
                  font-size="11"
                  :text-decoration="pendingActionOf(node) === 'archive' ? 'line-through' : undefined"
                  fill="var(--erya-text-secondary, #aab2bc)"
                >
                  {{ nodeLabel(node) }}
                </text>
                <text
                  v-if="nodeSubLabel(node)"
                  class="graph-node__sublabel"
                  :y="node.radius + 30"
                  text-anchor="middle"
                  font-size="9.5"
                  fill="var(--erya-text-muted, #8394a9)"
                >
                  {{ nodeSubLabel(node) }}
                </text>
              </template>

              <template v-else-if="node.kind === 'entity' && resolveObjectKind(node) === 'process_instance'">
                <polygon
                  class="graph-node__shape graph-node__shape--pinst"
                  data-testid="graph-shape-pinst"
                  :points="boxPolygonPoints(node.radius * 1.32, node.radius * 0.82)"
                  fill="rgba(66, 117, 98, 0.14)"
                  :stroke="
                    spawnBasisStatusOf(node) === 'NEEDS_VERIFICATION'
                      ? 'var(--erya-signal-amber, #d6a84b)'
                      : 'var(--erya-signal-sage, #7fb08a)'
                  "
                  stroke-width="1.8"
                  :stroke-dasharray="pendingActionOf(node) ? '5 4' : undefined"
                />
                <line
                  class="graph-node__pinst-bar"
                  :x1="(-node.radius * 1.32 + 2).toFixed(2)"
                  :y1="(-node.radius * 0.82 + 1).toFixed(2)"
                  :x2="(-node.radius * 1.32 + 2).toFixed(2)"
                  :y2="(node.radius * 0.82 - 1).toFixed(2)"
                  :stroke="
                    spawnBasisStatusOf(node) === 'NEEDS_VERIFICATION'
                      ? 'var(--erya-signal-amber, #d6a84b)'
                      : 'var(--erya-signal-sage, #7fb08a)'
                  "
                  stroke-width="3.5"
                />
                <line
                  v-if="spawnBasisStatusOf(node) === 'NEEDS_VERIFICATION'"
                  data-testid="graph-pinst-needs-verification"
                  :x1="(-node.radius * 1.32).toFixed(2)"
                  :y1="(-node.radius * 0.82).toFixed(2)"
                  :x2="(node.radius * 1.32).toFixed(2)"
                  :y2="(-node.radius * 0.82).toFixed(2)"
                  stroke="var(--erya-signal-amber, #d6a84b)"
                  stroke-width="3"
                />
                <text
                  class="graph-node__pinst-version"
                  data-testid="graph-pinst-version"
                  :x="(node.radius * 1.15).toFixed(2)"
                  :y="(-node.radius * 0.34).toFixed(2)"
                  text-anchor="end"
                  font-size="8.5"
                  fill="var(--erya-text-muted, #8394a9)"
                >
                  {{ processVersionTag(node) }}
                </text>
                <text
                  class="graph-node__pinst-name"
                  data-testid="graph-pinst-name"
                  y="3"
                  text-anchor="middle"
                  font-size="10"
                  text-decoration="underline"
                  fill="var(--erya-text-primary, #c2ccd9)"
                >
                  {{ nodeLabel(node) }}
                </text>
                <text
                  v-if="processStateLabel(node)"
                  class="graph-node__pinst-state"
                  data-testid="graph-pinst-state"
                  :y="(node.radius * 0.54).toFixed(2)"
                  text-anchor="middle"
                  font-size="8.5"
                  fill="var(--erya-signal-sage, #7fb08a)"
                >
                  {{ processStateLabel(node) }}
                </text>
              </template>

              <template v-else-if="node.kind === 'entity' || node.kind === 'opaque'">
                <polygon
                  class="graph-node__shape"
                  data-testid="graph-shape-hexagon"
                  :points="polygonPointsAttr(node.kind, node.radius)"
                  :fill="entityFill(node)"
                  :stroke="
                    pendingActionOf(node) === 'create'
                      ? 'var(--erya-signal-amber, #d6a84b)'
                      : pendingActionOf(node) === 'archive'
                        ? 'var(--erya-signal-crimson, #d05a5a)'
                        : entityStroke(node)
                  "
                  :stroke-width="node.kind === 'opaque' ? 1.4 : 2"
                  :stroke-dasharray="node.kind === 'opaque' || pendingActionOf(node) ? '5 4' : undefined"
                />
                <polygon
                  v-if="node.foldedSuperNode && node.kind === 'entity'"
                  class="graph-node__shape graph-node__shape--inner"
                  data-testid="graph-shape-hexagon-inner"
                  :points="polygonPointsAttr(node.kind, node.radius - 6)"
                  fill="none"
                  :stroke="entityStroke(node)"
                  stroke-width="1.2"
                />
                <text
                  v-if="isAutoAcceptLinks(node)"
                  class="graph-node__auto-accept"
                  data-testid="graph-auto-accept-badge"
                  :x="(-node.radius * 0.72).toFixed(2)"
                  :y="(-node.radius * 0.72).toFixed(2)"
                  text-anchor="middle"
                  font-size="11"
                  font-weight="700"
                  fill="var(--erya-signal-sage, #7fb08a)"
                >
                  ⇄
                </text>
                <text
                  v-if="node.kind === 'opaque'"
                  class="graph-node__opaque-mark"
                  y="4"
                  text-anchor="middle"
                  font-size="14"
                  fill="var(--erya-neutral-ash, #7d858f)"
                >
                  ⊘
                </text>
                <text
                  v-if="node.foldedSuperNode && node.kind === 'entity'"
                  class="graph-node__degree"
                  :y="-(node.radius + 8)"
                  text-anchor="middle"
                  font-size="10"
                  fill="var(--erya-signal-amber, #d6a84b)"
                  data-testid="graph-super-degree"
                >
                  ×{{ node.degree ?? 0 }}
                </text>
                <text
                  class="graph-node__label"
                  :y="node.radius + 17"
                  text-anchor="middle"
                  font-size="11"
                  :text-decoration="pendingActionOf(node) === 'archive' ? 'line-through' : undefined"
                  :fill="
                    node.kind === 'opaque'
                      ? 'var(--erya-neutral-ash, #7d858f)'
                      : 'var(--erya-text-secondary, #aab2bc)'
                  "
                >
                  {{ nodeLabel(node) }}
                </text>
                <text
                  v-if="nodeSubLabel(node)"
                  class="graph-node__sublabel"
                  :y="node.radius + 30"
                  text-anchor="middle"
                  font-size="9.5"
                  fill="var(--erya-text-muted, #8394a9)"
                >
                  {{ nodeSubLabel(node) }}
                </text>
              </template>

              <template v-else-if="node.kind === 'claim'">
                <polygon
                  class="graph-node__shape"
                  data-testid="graph-shape-diamond"
                  :points="polygonPointsAttr(node.kind, node.radius)"
                  :fill="claimFill(node)"
                  :stroke="claimStroke(node)"
                  stroke-width="1.8"
                  :stroke-dasharray="claimDash(node)"
                />
                <text
                  class="graph-node__label"
                  :y="node.radius + 15"
                  text-anchor="middle"
                  font-size="10"
                  fill="var(--erya-text-secondary, #aab2bc)"
                >
                  {{ nodeLabel(node) }}
                </text>
                <text
                  v-if="nodeSubLabel(node)"
                  class="graph-node__sublabel"
                  :y="node.radius + 30"
                  text-anchor="middle"
                  font-size="9.5"
                  fill="var(--erya-text-muted, #8394a9)"
                >
                  {{ nodeSubLabel(node) }}
                </text>
              </template>

              <template v-else>
                <circle
                  class="graph-node__shape"
                  data-testid="graph-shape-circle"
                  :r="node.radius"
                  :fill="observationFill(node)"
                  :stroke="observationStroke(node)"
                  stroke-width="1.6"
                />
                <circle
                  class="graph-node__dot"
                  :r="3"
                  :fill="observationStroke(node)"
                />
                <text
                  class="graph-node__label"
                  :y="node.radius + 15"
                  text-anchor="middle"
                  font-size="10"
                  fill="var(--erya-text-muted, #7d858f)"
                >
                  {{ nodeLabel(node) }}
                </text>
                <text
                  v-if="nodeSubLabel(node)"
                  class="graph-node__sublabel"
                  :y="node.radius + 30"
                  text-anchor="middle"
                  font-size="9.5"
                  fill="var(--erya-text-muted, #8394a9)"
                >
                  {{ nodeSubLabel(node) }}
                </text>
              </template>

              <text
                v-if="pendingActionOf(node) === 'create'"
                class="graph-node__pending-badge"
                data-testid="graph-pending-create-badge"
                :y="-(node.radius + 9)"
                text-anchor="middle"
                font-size="9.5"
                fill="var(--erya-signal-amber, #d6a84b)"
              >
                + 待审
              </text>
              <text
                v-else-if="pendingActionOf(node) === 'archive'"
                class="graph-node__pending-badge"
                data-testid="graph-pending-archive-badge"
                :y="-(node.radius + 9)"
                text-anchor="middle"
                font-size="9.5"
                fill="var(--erya-signal-crimson, #d05a5a)"
              >
                ⊘ 待归档
              </text>

              <g
                v-if="canExpandNode(node)"
                class="graph-node__toggle"
                :data-testid="`graph-toggle-${node.id}`"
                :data-action="isExpanded(node) ? 'collapse' : 'expand'"
                role="button"
                tabindex="0"
                :aria-label="isExpanded(node) ? '收起子树' : '展开相邻节点'"
                :transform="`translate(${(node.radius * 0.72).toFixed(2)}, ${(-node.radius * 0.78).toFixed(2)})`"
                @click.stop="onToggle(node, $event)"
                @keydown.enter.stop.prevent="onToggle(node, $event)"
                @keydown.space.stop.prevent="onToggle(node, $event)"
                @pointerdown.stop
              >
                <circle
                  r="9"
                  :fill="isExpanded(node) ? 'var(--erya-signal-amber, #d6a84b)' : 'var(--erya-signal-sage, #7fb08a)'"
                  stroke="var(--erya-bg-void, #0f1114)"
                  stroke-width="1.5"
                />
                <text
                  y="3.5"
                  text-anchor="middle"
                  font-size="12"
                  font-weight="700"
                  fill="var(--erya-bg-void, #0f1114)"
                >
                  {{ isExpanded(node) ? '−' : '+' }}
                </text>
              </g>
            </g>
          </template>
        </g>
      </g>
    </svg>
  </div>
</template>

<style scoped>
.graph-canvas-wrap {
  position: relative;
  width: 100%;
  height: 100%;
  min-height: 420px;
  background:
    radial-gradient(circle at 1px 1px, rgba(255, 255, 255, 0.06) 1px, transparent 0) 0 0 / 28px 28px,
    var(--erya-bg-void, #0f1114);
  overflow: hidden;
}

.graph-canvas {
  display: block;
  width: 100%;
  height: 100%;
  min-height: 420px;
  cursor: grab;
  user-select: none;
  touch-action: none;
}

.graph-canvas:active,
.graph-canvas.is-dragging {
  cursor: grabbing;
}

.graph-node {
  cursor: grab;
  transition: opacity 150ms ease;
}

.graph-node--dimmed {
  opacity: 0.22;
}

.graph-node--related {
  opacity: 1;
}

.graph-edge {
  transition: opacity 150ms ease;
}

.graph-edge--dimmed {
  opacity: 0.16;
}

.graph-edge--highlighted {
  opacity: 0.95;
  animation: erya-edge-flow 1.8s linear infinite;
}

@keyframes erya-edge-flow {
  from {
    stroke-dashoffset: 36;
  }
  to {
    stroke-dashoffset: 0;
  }
}

@media (prefers-reduced-motion: reduce) {
  .graph-edge--highlighted {
    animation: none;
  }
}

.graph-canvas.is-dragging .graph-node {
  cursor: grabbing;
}

.graph-node__toggle {
  cursor: pointer;
}

.graph-node__label {
  pointer-events: none;
  font-family: var(--erya-font-body, sans-serif);
  paint-order: stroke;
  stroke: var(--erya-bg-void, #0f1114);
  stroke-width: 3px;
  stroke-linejoin: round;
}

.graph-node__degree {
  pointer-events: none;
  font-family: var(--erya-font-mono, monospace);
}

.graph-edge {
  pointer-events: none;
}
</style>
