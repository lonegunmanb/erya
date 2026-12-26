<script lang="ts">
import { scanPrimitivesInMarkdown } from './primitiveCapsuleWidgets'

export interface SourcePosition {
  line: number
  col: number
  utf16_offset: number
}

export interface PokaYokeDiagnostic {
  axis: number
  code: string
  severity: 'error' | 'warning' | string
  message: string
  position: SourcePosition
  related?: SourcePosition[]
  counterexample?: string
}

export interface StateMachineNode {
  id: string
  initial?: boolean
  terminal?: boolean
  ghost?: boolean
  label?: string
}

export interface StateMachineEdge {
  id: string
  from: string
  to: string
  event_type_id: string
  match_roles?: string[]
  guard?: string
  label?: string
  source_from?: number
  source_to?: number
}

export interface StateMachineRole {
  name: string
  type_id: string
  label?: string
}

export interface StateMachineIR {
  process_def_id: string
  nodes: StateMachineNode[]
  edges: StateMachineEdge[]
  roles?: StateMachineRole[]
}

export interface ProcessFocusSelection {
  kind: 'state' | 'transition'
  id: string
}

export interface AgentPulseState {
  principal: string
  rev: number
  states?: string[]
  transitions?: string[]
  lines?: number[]
}

export interface AwarenessFocusTarget {
  kind: string
  id: string
  fingerprint?: string
}

export interface AwarenessUpdatePayload {
  kind: 'awareness_update'
  type: 'awareness_update'
  editor_session_id: string
  draft_id: string
  draft_rev: number
  cursor_utf16: number
  selection_utf16?: { from: number; to: number }
  focused_target?: AwarenessFocusTarget
  has_unsynced_local_edits: boolean
  online?: boolean
}

/**
 * Derives a read-only StateMachineIR projection directly from Markdown primitives
 * (code-fence exempt via `scanPrimitivesInMarkdown`) when no server IR override is provided.
 */
export function deriveStateMachineFromMarkdown(markdown: string): StateMachineIR {
  const scan = scanPrimitivesInMarkdown(markdown)
  let processDefId = ''
  const declaredNodes: StateMachineNode[] = []
  const declaredIds = new Set<string>()
  const edges: StateMachineEdge[] = []
  const roles: StateMachineRole[] = []

  for (const prim of scan.primitives) {
    if (prim.kind === 'process_meta' && !processDefId) {
      processDefId = prim.redacted ? '[REDACTED]' : prim.targetId || prim.id
    } else if (prim.kind === 'role') {
      roles.push({
        name: prim.predicate || prim.id,
        type_id: prim.redacted ? '[REDACTED]' : prim.targetId || '[REDACTED]',
        label: prim.label,
      })
    } else if (prim.kind === 'state') {
      const stateId = prim.stableId || prim.id
      if (!declaredIds.has(stateId)) {
        declaredIds.add(stateId)
        declaredNodes.push({
          id: stateId,
          initial: prim.stateMode === 'initial' ? true : undefined,
          terminal: prim.stateMode === 'terminal' ? true : undefined,
          label: prim.label,
        })
      }
    } else if (prim.kind === 'transition') {
      edges.push({
        id: prim.stableId || prim.id,
        from: prim.fromState || '',
        to: prim.toState || '',
        event_type_id: prim.eventTypeId || (prim.redacted ? '[REDACTED]' : ''),
        match_roles: prim.matchRoles ? [...prim.matchRoles] : undefined,
        guard: prim.guard,
        label: prim.label,
        source_from: prim.from,
        source_to: prim.to,
      })
    }
  }

  const ghostIds = new Set<string>()
  const ghostNodes: StateMachineNode[] = []
  for (const edge of edges) {
    for (const endpoint of [edge.from, edge.to]) {
      if (endpoint && !declaredIds.has(endpoint) && !ghostIds.has(endpoint)) {
        ghostIds.add(endpoint)
        ghostNodes.push({ id: endpoint, ghost: true })
      }
    }
  }

  return {
    process_def_id: processDefId,
    nodes: [...declaredNodes, ...ghostNodes],
    edges,
    roles: roles.length > 0 ? roles : undefined,
  }
}
</script>

<script setup lang="ts">
import { computed } from 'vue'

const props = withDefaults(
  defineProps<{
    stateMachine: StateMachineIR
    diagnostics?: PokaYokeDiagnostic[]
    selectedTarget?: ProcessFocusSelection | null
    agentPulse?: AgentPulseState | null
    markdown?: string
  }>(),
  {
    diagnostics: () => [],
    selectedTarget: null,
    agentPulse: null,
    markdown: '',
  },
)

const emit = defineEmits<{
  (e: 'select-node', node: StateMachineNode): void
  (e: 'select-edge', edge: StateMachineEdge): void
}>()

const NODE_W = 148
const NODE_H = 44
const COL_GAP = 224
const ROW_GAP = 92
const PAD_X = 64
const PAD_Y = 48

interface LayoutNode {
  node: StateMachineNode
  x: number
  y: number
  cx: number
  cy: number
}

interface LayoutEdge {
  edge: StateMachineEdge
  path: string
  labelX: number
  labelY: number
  severity: 'none' | 'warning' | 'error'
  summary: string
}

const layout = computed(() => {
  const nodes = props.stateMachine.nodes ?? []
  const edges = props.stateMachine.edges ?? []
  if (nodes.length === 0) {
    return {
      width: 480,
      height: 120,
      nodes: [] as LayoutNode[],
      edges: [] as LayoutEdge[],
    }
  }

  const adj = new Map<string, string[]>()
  for (const n of nodes) {
    adj.set(n.id, [])
  }
  for (const e of edges) {
    const list = adj.get(e.from)
    if (list && e.to && e.to !== e.from) {
      list.push(e.to)
    }
  }

  const depth = new Map<string, number>()
  const queue: string[] = []
  const initialNodes = nodes.filter((n) => n.initial && !n.ghost)
  const seeds = initialNodes.length > 0 ? initialNodes : [nodes[0]]
  for (const s of seeds) {
    if (!depth.has(s.id)) {
      depth.set(s.id, 0)
      queue.push(s.id)
    }
  }

  while (queue.length > 0) {
    const curr = queue.shift()!
    const currDepth = depth.get(curr) ?? 0
    for (const next of adj.get(curr) ?? []) {
      if (!depth.has(next)) {
        depth.set(next, currDepth + 1)
        queue.push(next)
      }
    }
  }

  let maxDepth = 0
  for (const d of depth.values()) {
    if (d > maxDepth) {
      maxDepth = d
    }
  }
  for (const n of nodes) {
    if (!depth.has(n.id)) {
      depth.set(n.id, n.ghost ? maxDepth + 1 : maxDepth)
    }
  }

  const columns = new Map<number, StateMachineNode[]>()
  for (const n of nodes) {
    const col = depth.get(n.id) ?? 0
    const bucket = columns.get(col) ?? []
    bucket.push(n)
    columns.set(col, bucket)
  }

  const sortedCols = Array.from(columns.keys()).sort((a, b) => a - b)
  const layoutNodes: LayoutNode[] = []
  const nodeMap = new Map<string, LayoutNode>()
  let maxRows = 1

  for (let colIdx = 0; colIdx < sortedCols.length; colIdx += 1) {
    const colNodes = columns.get(sortedCols[colIdx]) ?? []
    if (colNodes.length > maxRows) {
      maxRows = colNodes.length
    }
    for (let rowIdx = 0; rowIdx < colNodes.length; rowIdx += 1) {
      const node = colNodes[rowIdx]
      const x = PAD_X + colIdx * COL_GAP
      const y = PAD_Y + rowIdx * ROW_GAP
      const item: LayoutNode = {
        node,
        x,
        y,
        cx: x + NODE_W / 2,
        cy: y + NODE_H / 2,
      }
      layoutNodes.push(item)
      nodeMap.set(node.id, item)
    }
  }

  const unorderedPairCounts = new Map<string, number>()
  const unorderedPairIndex = new Map<string, number>()
  const unorderedPairKey = (a: string, b: string) => (a < b ? `${a}<->${b}` : `${b}<->${a}`)
  for (const e of edges) {
    if (e.from === e.to) {
      const selfKey = `self:${e.from}`
      unorderedPairCounts.set(selfKey, (unorderedPairCounts.get(selfKey) ?? 0) + 1)
    } else {
      const key = unorderedPairKey(e.from, e.to)
      unorderedPairCounts.set(key, (unorderedPairCounts.get(key) ?? 0) + 1)
    }
  }

  const layoutEdges: LayoutEdge[] = []
  for (const e of edges) {
    const src = nodeMap.get(e.from)
    const dst = nodeMap.get(e.to)
    if (!src || !dst) {
      continue
    }
    const isSelf = e.from === e.to
    const key = isSelf ? `self:${e.from}` : unorderedPairKey(e.from, e.to)
    const idx = unorderedPairIndex.get(key) ?? 0
    unorderedPairIndex.set(key, idx + 1)
    const total = unorderedPairCounts.get(key) ?? 1
    const laneOffset = (idx - (total - 1) / 2) * 32

    let path = ''
    let labelX = 0
    let labelY = 0
    if (isSelf) {
      const loopH = 38 + idx * 18
      path = `M ${src.cx - 22} ${src.y} C ${src.cx - 32} ${src.y - loopH}, ${src.cx + 32} ${src.y - loopH}, ${src.cx + 22} ${src.y}`
      labelX = src.cx
      labelY = src.y - loopH + 6
    } else {
      const goingRight = dst.cx >= src.cx
      const startX = goingRight ? src.x + NODE_W : src.x
      const endX = goingRight ? dst.x : dst.x + NODE_W
      // Use laneOffset on both endpoints and curve control point so opposite
      // directions (open->closed vs closed->open) occupy completely distinct routes & hit areas.
      const startY = src.cy + laneOffset * 0.3
      const endY = dst.cy + laneOffset * 0.3
      const midX = (startX + endX) / 2
      const midY = (startY + endY) / 2 + laneOffset
      path =
        laneOffset === 0
          ? `M ${startX} ${startY} L ${endX} ${endY}`
          : `M ${startX} ${startY} Q ${midX} ${midY} ${endX} ${endY}`
      labelX = midX
      labelY = midY + (laneOffset > 0 ? 14 : -6)
    }

    const parts = [e.id, `@on:${e.event_type_id}`]
    if (e.guard) {
      parts.push(`#${e.guard}`)
    }
    layoutEdges.push({
      edge: e,
      path,
      labelX,
      labelY,
      severity: edgeSeverity(e),
      summary: parts.join(' · '),
    })
  }

  const width = Math.max(480, PAD_X * 2 + Math.max(1, sortedCols.length - 1) * COL_GAP + NODE_W)
  const height = Math.max(150, PAD_Y * 2 + Math.max(1, maxRows - 1) * ROW_GAP + NODE_H + 24)

  return { width, height, nodes: layoutNodes, edges: layoutEdges }
})

const markdownTransitionSpans = computed(() => {
  const map = new Map<string, Array<{ from: number; to: number }>>()
  if (props.markdown) {
    const scan = scanPrimitivesInMarkdown(props.markdown)
    for (const prim of scan.primitives) {
      if (prim.kind === 'transition') {
        const id = prim.stableId || prim.id
        const list = map.get(id) ?? []
        list.push({ from: prim.from, to: prim.to })
        map.set(id, list)
      }
    }
  }
  for (const edge of props.stateMachine.edges ?? []) {
    if (typeof edge.source_from === 'number' && typeof edge.source_to === 'number') {
      const list = map.get(edge.id) ?? []
      if (!list.some((s) => s.from === edge.source_from && s.to === edge.source_to)) {
        list.push({ from: edge.source_from, to: edge.source_to })
      }
      map.set(edge.id, list)
    }
  }
  return map
})

function extractDiagnosticTransitionIds(message: string): Set<string> {
  const ids = new Set<string>()
  const quoted = message.matchAll(/"([^"]+)"/g)
  for (const m of quoted) {
    if (m[1]) {
      ids.add(m[1])
    }
  }
  const single = message.matchAll(/\btransition\s+([A-Za-z0-9_.:/-]+)/gi)
  for (const m of single) {
    if (m[1]) {
      ids.add(m[1])
    }
  }
  const pair = message.matchAll(/\btransitions\s+([A-Za-z0-9_.:/-]+)\s+and\s+([A-Za-z0-9_.:/-]+)/gi)
  for (const m of pair) {
    if (m[1]) ids.add(m[1])
    if (m[2]) ids.add(m[2])
  }
  return ids
}

function positionMatchesEdge(edge: StateMachineEdge, diag: PokaYokeDiagnostic): boolean {
  const spans = markdownTransitionSpans.value.get(edge.id) ?? []
  if (spans.length === 0) {
    return false
  }
  const positions = [diag.position, ...(diag.related ?? [])].filter(
    (p): p is SourcePosition => Boolean(p) && typeof p.utf16_offset === 'number',
  )
  for (const pos of positions) {
    for (const span of spans) {
      if (pos.utf16_offset >= span.from && pos.utf16_offset < span.to) {
        return true
      }
    }
  }
  return false
}

function edgeSeverity(edge: StateMachineEdge): 'none' | 'warning' | 'error' {
  let result: 'none' | 'warning' | 'error' = 'none'
  for (const diag of props.diagnostics) {
    const isEdgeDiag =
      diag.code === 'GUARD_CONFLICT' ||
      diag.code === 'REQUIRES_RUNTIME_DISAMBIGUATION' ||
      diag.code === 'TERMINAL_OUTEDGE' ||
      diag.code === 'DUPLICATE_TRANSITION'
    if (!isEdgeDiag) {
      continue
    }
    const referencedIds = extractDiagnosticTransitionIds(diag.message || '')
    const matchesByPos = positionMatchesEdge(edge, diag)
    const matchesById = edge.id !== '' && referencedIds.has(edge.id)
    const matchesTerminalOutedge =
      diag.code === 'TERMINAL_OUTEDGE' &&
      !matchesByPos &&
      referencedIds.size > 0 &&
      referencedIds.has(edge.from)
    if (!matchesByPos && !matchesById && !matchesTerminalOutedge) {
      continue
    }
    if (diag.severity === 'error') {
      return 'error'
    }
    result = 'warning'
  }
  return result
}

function isNodeSelected(id: string): boolean {
  return props.selectedTarget?.kind === 'state' && props.selectedTarget.id === id
}

function isEdgeSelected(id: string): boolean {
  return props.selectedTarget?.kind === 'transition' && props.selectedTarget.id === id
}

function isNodePulsing(id: string): boolean {
  return Boolean(props.agentPulse?.states?.includes(id))
}

function isEdgePulsing(id: string): boolean {
  return Boolean(props.agentPulse?.transitions?.includes(id))
}

function markerEndFor(item: LayoutEdge): string {
  if (isEdgePulsing(item.edge.id)) {
    return 'url(#fsm-arrow-cyan)'
  }
  if (item.severity === 'error') {
    return 'url(#fsm-arrow-crimson)'
  }
  if (item.severity === 'warning') {
    return 'url(#fsm-arrow-amber)'
  }
  if (isEdgeSelected(item.edge.id)) {
    return 'url(#fsm-arrow-selected)'
  }
  return 'url(#fsm-arrow-default)'
}
</script>

<template>
  <section
    class="fsm-readonly-pane"
    aria-label="只读状态机视图"
    data-testid="process-state-machine-svg"
  >
    <header class="fsm-readonly-pane__header">
      <div class="fsm-readonly-pane__title-group">
        <span class="fsm-readonly-pane__title">状态机实时投影（只读）</span>
        <span
          v-if="stateMachine.process_def_id"
          class="fsm-readonly-pane__id"
          data-testid="fsm-process-id"
        >
          {{ stateMachine.process_def_id }}
        </span>
      </div>
      <div class="fsm-readonly-pane__meta">
        <span class="fsm-readonly-pane__count">
          {{ stateMachine.nodes.length }} 状态 · {{ stateMachine.edges.length }} 迁移
        </span>
        <span
          v-if="agentPulse"
          class="fsm-agent-pulse-badge"
          data-testid="fsm-agent-pulse-badge"
        >
          {{ agentPulse.principal }} · rev {{ agentPulse.rev }}
        </span>
      </div>
    </header>

    <p
      v-if="layout.nodes.length === 0"
      class="fsm-readonly-pane__empty"
      data-testid="fsm-empty-state"
    >
      尚未声明状态节点，请在下方 Markdown 中添加 <code>[[state:...]]</code> 原语。
    </p>

    <div v-else class="fsm-readonly-pane__canvas">
      <svg
        class="fsm-svg"
        :viewBox="`0 0 ${layout.width} ${layout.height}`"
        :width="layout.width"
        :height="layout.height"
        role="img"
        aria-label="过程状态机只读图谱"
      >
        <defs>
          <marker
            id="fsm-arrow-default"
            viewBox="0 0 10 10"
            refX="9"
            refY="5"
            markerWidth="6"
            markerHeight="6"
            orient="auto-start-reverse"
          >
            <path d="M 0 1 L 10 5 L 0 9 z" fill="#4D7396" />
          </marker>
          <marker
            id="fsm-arrow-selected"
            viewBox="0 0 10 10"
            refX="9"
            refY="5"
            markerWidth="6"
            markerHeight="6"
            orient="auto-start-reverse"
          >
            <path d="M 0 1 L 10 5 L 0 9 z" fill="#7FB4E0" />
          </marker>
          <marker
            id="fsm-arrow-amber"
            viewBox="0 0 10 10"
            refX="9"
            refY="5"
            markerWidth="6"
            markerHeight="6"
            orient="auto-start-reverse"
          >
            <path d="M 0 1 L 10 5 L 0 9 z" fill="#9A7838" />
          </marker>
          <marker
            id="fsm-arrow-crimson"
            viewBox="0 0 10 10"
            refX="9"
            refY="5"
            markerWidth="6"
            markerHeight="6"
            orient="auto-start-reverse"
          >
            <path d="M 0 1 L 10 5 L 0 9 z" fill="#9E3E42" />
          </marker>
          <marker
            id="fsm-arrow-cyan"
            viewBox="0 0 10 10"
            refX="9"
            refY="5"
            markerWidth="6"
            markerHeight="6"
            orient="auto-start-reverse"
          >
            <path d="M 0 1 L 10 5 L 0 9 z" fill="#38BDF8" />
          </marker>
        </defs>

        <!-- Transitions -->
        <g class="fsm-edges">
          <g
            v-for="item in layout.edges"
            :key="`edge-${item.edge.id}-${item.edge.from}-${item.edge.to}`"
            class="fsm-edge"
            :class="{
              'is-selected': isEdgeSelected(item.edge.id),
              'is-error': item.severity === 'error',
              'is-warning': item.severity === 'warning',
              'is-agent-pulse': isEdgePulsing(item.edge.id),
            }"
            role="button"
            tabindex="0"
            :data-testid="`fsm-edge-${item.edge.id}`"
            :data-edge-id="item.edge.id"
            :data-edge-severity="item.severity"
            :data-selected="isEdgeSelected(item.edge.id) ? 'true' : 'false'"
            :data-agent-pulse="isEdgePulsing(item.edge.id) ? 'true' : 'false'"
            @click="emit('select-edge', item.edge)"
            @keydown.enter.prevent="emit('select-edge', item.edge)"
            @keydown.space.prevent="emit('select-edge', item.edge)"
          >
            <path :d="item.path" class="fsm-edge__hit" />
            <path
              :d="item.path"
              class="fsm-edge__line"
              :marker-end="markerEndFor(item)"
            />
            <text
              :x="item.labelX"
              :y="item.labelY"
              text-anchor="middle"
              class="fsm-edge__label"
            >
              {{ item.summary }}
            </text>
          </g>
        </g>

        <!-- States -->
        <g class="fsm-nodes">
          <g
            v-for="item in layout.nodes"
            :key="`node-${item.node.id}`"
            class="fsm-node"
            :class="{
              'is-initial': item.node.initial === true,
              'is-terminal': item.node.terminal === true,
              'is-ghost': item.node.ghost === true,
              'is-selected': isNodeSelected(item.node.id),
              'is-agent-pulse': isNodePulsing(item.node.id),
            }"
            role="button"
            tabindex="0"
            :data-testid="`fsm-node-${item.node.id}`"
            :data-node-id="item.node.id"
            :data-node-initial="item.node.initial ? 'true' : 'false'"
            :data-node-terminal="item.node.terminal ? 'true' : 'false'"
            :data-node-ghost="item.node.ghost ? 'true' : 'false'"
            :data-selected="isNodeSelected(item.node.id) ? 'true' : 'false'"
            :data-agent-pulse="isNodePulsing(item.node.id) ? 'true' : 'false'"
            @click="emit('select-node', item.node)"
            @keydown.enter.prevent="emit('select-node', item.node)"
            @keydown.space.prevent="emit('select-node', item.node)"
          >
            <!-- *initial incoming arrow -->
            <g v-if="item.node.initial" data-initial-arrow="true">
              <circle
                :cx="item.x - 28"
                :cy="item.cy"
                r="4"
                class="fsm-initial-dot"
              />
              <line
                :x1="item.x - 24"
                :y1="item.cy"
                :x2="item.x - 2"
                :y2="item.cy"
                class="fsm-initial-line"
                marker-end="url(#fsm-arrow-default)"
              />
            </g>

            <rect
              :x="item.x"
              :y="item.y"
              :width="NODE_W"
              :height="NODE_H"
              rx="0"
              ry="0"
              class="fsm-node__box"
            />

            <!-- *terminal double ring -->
            <rect
              v-if="item.node.terminal"
              :x="item.x + 4"
              :y="item.y + 4"
              :width="NODE_W - 8"
              :height="NODE_H - 8"
              rx="0"
              ry="0"
              class="fsm-node__terminal-ring"
              data-terminal-ring="true"
            />

            <text
              :x="item.cx"
              :y="item.cy + (item.node.label && item.node.label !== item.node.id ? -3 : 4)"
              text-anchor="middle"
              class="fsm-node__id"
            >
              {{ item.node.ghost ? `? ${item.node.id}` : item.node.id }}
            </text>
            <text
              v-if="item.node.label && item.node.label !== item.node.id"
              :x="item.cx"
              :y="item.cy + 13"
              text-anchor="middle"
              class="fsm-node__label"
            >
              {{ item.node.label }}
            </text>
          </g>
        </g>
      </svg>
    </div>
  </section>
</template>

<style scoped>
.fsm-readonly-pane {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  background: var(--erya-bg-surface, #151e2c);
  border: 1px solid var(--erya-border-subtle, #222f42);
  border-radius: 0;
  color: var(--erya-text-primary, #c2ccd9);
}

.fsm-readonly-pane__header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12px;
}

.fsm-readonly-pane__title-group,
.fsm-readonly-pane__meta {
  display: flex;
  align-items: center;
  gap: 8px;
}

.fsm-readonly-pane__title {
  font-family: var(--erya-font-display, 'Chakra Petch', sans-serif);
  font-weight: 600;
  letter-spacing: 0.03em;
  color: var(--erya-text-primary, #c2ccd9);
}

.fsm-readonly-pane__id,
.fsm-readonly-pane__count {
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
  color: var(--erya-text-secondary, #8c9bae);
}

.fsm-agent-pulse-badge {
  padding: 2px 6px;
  border: 1px solid #38bdf8;
  background: rgba(56, 189, 248, 0.14);
  color: #7dd3fc;
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
  font-weight: 600;
}

.fsm-readonly-pane__empty {
  margin: 0;
  font-size: 12px;
  color: var(--erya-text-muted, #8394a9);
}

.fsm-readonly-pane__canvas {
  width: 100%;
  overflow-x: auto;
  background: var(--erya-bg-inset, #121a26);
  border: 1px solid var(--erya-border-subtle, #222f42);
}

.fsm-svg {
  display: block;
}

.fsm-node {
  cursor: pointer;
}

.fsm-node__box {
  fill: var(--erya-bg-surface, #151e2c);
  stroke: var(--erya-signal-ice, #4d7396);
  stroke-width: 1.25;
}

.fsm-node.is-initial .fsm-node__box {
  stroke: var(--erya-signal-sage, #427562);
}

.fsm-node.is-ghost .fsm-node__box {
  fill: rgba(154, 120, 56, 0.1);
  stroke: var(--erya-signal-amber, #9a7838);
  stroke-dasharray: 5 3;
}

.fsm-node.is-selected .fsm-node__box {
  stroke: #7fb4e0;
  stroke-width: 2;
  fill: rgba(77, 115, 150, 0.22);
}

.fsm-node.is-agent-pulse .fsm-node__box {
  stroke: #38bdf8;
  stroke-width: 2;
  fill: rgba(56, 189, 248, 0.16);
}

.fsm-node__terminal-ring {
  fill: none;
  stroke: var(--erya-signal-ice, #4d7396);
  stroke-width: 1;
  pointer-events: none;
}

.fsm-initial-dot {
  fill: var(--erya-signal-sage, #427562);
}

.fsm-initial-line {
  stroke: var(--erya-signal-sage, #427562);
  stroke-width: 1.5;
}

.fsm-node__id {
  fill: var(--erya-text-primary, #c2ccd9);
  font-family: var(--erya-font-mono, monospace);
  font-size: 12px;
  font-weight: 600;
  pointer-events: none;
}

.fsm-node__label {
  fill: var(--erya-text-secondary, #8c9bae);
  font-family: var(--erya-font-body, sans-serif);
  font-size: 10px;
  pointer-events: none;
}

.fsm-edge {
  cursor: pointer;
}

.fsm-edge__hit {
  fill: none;
  stroke: transparent;
  stroke-width: 14;
}

.fsm-edge__line {
  fill: none;
  stroke: var(--erya-signal-ice, #4d7396);
  stroke-width: 1.5;
}

.fsm-edge.is-warning .fsm-edge__line {
  stroke: var(--erya-signal-amber, #9a7838);
  stroke-width: 2;
}

.fsm-edge.is-error .fsm-edge__line {
  stroke: var(--erya-signal-crimson, #9e3e42);
  stroke-width: 2;
}

.fsm-edge.is-selected .fsm-edge__line {
  stroke: #7fb4e0;
  stroke-width: 2.25;
}

.fsm-edge.is-agent-pulse .fsm-edge__line {
  stroke: #38bdf8;
  stroke-width: 2.5;
}

.fsm-edge__label {
  fill: var(--erya-text-secondary, #8c9bae);
  font-family: var(--erya-font-mono, monospace);
  font-size: 10px;
  pointer-events: none;
}

.fsm-edge.is-error .fsm-edge__label {
  fill: #e07a7e;
}

.fsm-edge.is-warning .fsm-edge__label {
  fill: #d9b266;
}
</style>
