<script setup lang="ts">
import { computed, inject, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { isApiError } from '../api/wiki'
import type {
  AsyncEvalResult,
  CatalogEntityMeta,
  CatalogSpaceNode,
  DelegationCompletionSource,
  EvalResponse,
  ScopeRequest,
  WikiApi,
} from '../api/wiki'
import type { OverlayApi, OverlayMeta } from '../api/overlay'
import { HttpOverlayApi } from '../api/overlay'
import { sessionState } from '../api/session'
import { setSharedCatalog, sharedCatalogState } from '../stores/catalog'
import { openCreateOverlayModal, overlayState, routeOverlayId } from '../stores/overlay'
import { onEryaBroadcast, type EryaBroadcast } from '../stores/telemetry'
import {
  ERYA_SHELL_SIDEBAR_KEY,
  setSelectedSpacePath,
  workspaceState,
} from '../stores/workspace'
import DirectoryNavSidebar from '../components/common/DirectoryNavSidebar.vue'
import GraphCanvas, {
  type GraphGlyphKind,
  type GraphNodeStage7Meta,
  type OverlayDiffState,
  type OverlayDiffSummary,
  type OverlayEdgeDiffMeta,
  type OverlayNodeDiffMeta,
} from '../components/graph/GraphCanvas.vue'
import GraphInspectorPane, {
  type GraphPendingOverlayInfo,
} from '../components/graph/GraphInspectorPane.vue'
import GraphLegendBar from '../components/graph/GraphLegendBar.vue'
import OverlayControlDrawer from '../components/overlay/OverlayControlDrawer.vue'
import OverlayGraphToolbar from '../components/overlay/OverlayGraphToolbar.vue'
import type {
  GraphApi,
  GraphPreviewReq,
  GraphPreviewResp,
  PeerReviewSide,
} from '../components/graph/graphApi'
import { HttpGraphApi } from '../components/graph/graphApi'
import type { GraphStatusFilter, LayoutNode, LayoutState } from '../components/graph/layoutEngine'
import {
  buildInitialLayout,
  buildNetworkLayout,
  collapseNode,
  dragNode,
  expandNode,
} from '../components/graph/layoutEngine'

const props = withDefaults(
  defineProps<{
    api?: GraphApi
    mediaApi?: WikiApi
    overlayApi?: OverlayApi
    overlayId?: string
    entityId?: string
    canGovern?: boolean
    delegationCompletions?: DelegationCompletionSource
  }>(),
  {
    api: undefined,
    mediaApi: undefined,
    overlayApi: undefined,
    overlayId: '',
    entityId: '',
    canGovern: true,
    delegationCompletions: undefined,
  },
)

const route = useRoute()
const router = useRouter()
const hasShellSidebar = inject(ERYA_SHELL_SIDEBAR_KEY, false)

const BUDGET = {
  max_facts_read: 2000,
  max_visited_entities: 256,
  max_edges_read: 1024,
}

const HOP_OPTIONS = [0, 1, 3, 6]

const canvasRef = ref<InstanceType<typeof GraphCanvas> | null>(null)
const preview = ref<GraphPreviewResp | null>(null)
const layout = ref<LayoutState | null>(null)
const selectedId = ref<string | null>(null)
const statusFilter = ref<GraphStatusFilter>('all')
const hiddenKinds = ref<GraphGlyphKind[]>([])
const hops = ref(3)
const legendOpen = ref(true)
const showPendingOverlay = ref(true)
const pendingOverlaysByEntity = ref<Record<string, GraphPendingOverlayInfo>>({})
const pendingOverlayCount = computed(() => Object.keys(pendingOverlaysByEntity.value).length)
const loading = ref(false)
const error = ref('')
const expandBusyId = ref<string | null>(null)
const entityInput = ref('')
const entityMetaById = ref<Record<string, { name?: string; ownerSpacePath?: string }>>({})
const catalogRegistry = ref<Record<string, CatalogEntityMeta>>({})
const catalogSpaces = ref<Record<string, CatalogSpaceNode>>({})
const selectedSpaceFilter = ref('')
const navCatalogLoading = ref(false)
const spaceSyncCount = ref(0)

const activeSpacePath = computed(() => {
  if (entityId.value !== '') return ''
  const rawQuery = route.query?.space
  const fromQuery = typeof rawQuery === 'string' ? rawQuery.trim() : ''
  if (fromQuery) return fromQuery
  if (selectedSpaceFilter.value.trim()) return selectedSpaceFilter.value.trim()
  if (hasShellSidebar && sessionState.authenticated && workspaceState.selectedSpacePath) {
    return workspaceState.selectedSpacePath
  }
  return ''
})

const activeOverlayId = computed(() => {
  const propId = (props.overlayId ?? '').trim()
  if (propId !== '') return propId
  return routeOverlayId(route.query ?? {}) ?? ''
})

const overlayMode = computed(() => activeOverlayId.value !== '')

const overlayApiClient = computed<OverlayApi>(() => props.overlayApi ?? new HttpOverlayApi())

interface OverlayGraphDiffNodeWire {
  entity_id?: string
  status?: string
  state?: string
  label?: string
  owner_space_path?: string
  owner?: string
  comment_count?: number
  added_claims?: number
  retracted_claims?: number
  wiki_changed?: boolean
  total_degree?: number
  folded_super_node?: boolean
}

interface OverlayGraphDiffEdgeWire {
  from_entity?: string
  to_entity?: string
  predicate?: string
  status?: string
  state?: string
  link_id?: string
  space_path?: string
  is_candidate?: boolean
  comment_count?: number
}

interface OverlayGraphDiffWire {
  nodes?: OverlayGraphDiffNodeWire[]
  edges?: OverlayGraphDiffEdgeWire[]
  truncated?: boolean
  total_changed_entities?: number
  folded_super_node?: boolean
}

function emptyOverlaySummary(): OverlayDiffSummary {
  return { addedEntities: 0, addedClaims: 0, addedRelations: 0, removedRelations: 0 }
}

const overlayMeta = ref<OverlayMeta | null>(null)
const overlayLayout = ref<LayoutState | null>(null)
const overlayDiffOnly = ref(true)
const overlayNodeDiff = ref<Record<string, OverlayNodeDiffMeta>>({})
const overlayEdgeDiff = ref<Record<string, OverlayEdgeDiffMeta>>({})
const overlaySummary = ref<OverlayDiffSummary>(emptyOverlaySummary())
const overlayTruncated = ref(false)
const overlayTotalChangedEntities = ref(0)
const overlayFoldedSuperNode = ref(false)
const overlayLoading = ref(false)
const overlayError = ref('')
const pendingGraphAction = ref<string | null>(null)
const overlayOwnerLookupInFlight = ref<Record<string, number>>({})
let overlayLoadToken = 0
let overlayController: AbortController | null = null

const navSpaces = computed<Record<string, CatalogSpaceNode> | null>(() => {
  if (sharedCatalogState.catalog?.catalog?.spaces) {
    return sharedCatalogState.catalog.catalog.spaces
  }
  if (Object.keys(catalogSpaces.value).length > 0) return catalogSpaces.value
  return null
})

const navEntityRegistry = computed<Record<string, CatalogEntityMeta> | null>(() => {
  if (sharedCatalogState.catalog?.catalog?.entity_registry) {
    return sharedCatalogState.catalog.catalog.entity_registry
  }
  if (Object.keys(catalogRegistry.value).length > 0) return catalogRegistry.value
  return null
})

function handleSelectNavSpace(spacePath: string): void {
  const normalized = spacePath.trim()
  if (!normalized) {
    selectedSpaceFilter.value = ''
    if (route.query?.space) {
      void router.push({ name: 'graph' })
    }
    return
  }
  selectedSpaceFilter.value = normalized
  if (entityId.value !== '' || route.query?.space !== normalized) {
    void router.push({ name: 'graph', query: { space: normalized } })
  }
}

function handleSelectNavEntity(targetEntityId: string): void {
  if (!targetEntityId) return
  void router.push({ name: 'graph', params: { entityId: targetEntityId } })
}

async function refreshNavCatalog(): Promise<void> {
  const client = apiClient.value
  if (typeof client.getCatalog !== 'function' || navCatalogLoading.value) return
  navCatalogLoading.value = true
  try {
    const resp = await client.getCatalog({})
    if (resp) {
      catalogRegistry.value = resp.catalog?.entity_registry ?? {}
      catalogSpaces.value = resp.catalog?.spaces ?? {}
      setSharedCatalog(resp)
      catalogLoaded.value = true
    }
  } catch {
    // Ignore manual refresh failure.
  } finally {
    navCatalogLoading.value = false
  }
}

const operationBusy = ref(false)
const reviewMessage = ref('')
const reviewError = ref('')

const graphStale = ref(false)
const staleMessage = ref('')
const ownerResolutionError = ref('')
const catalogLoaded = ref(false)
const evalValidatedReplay = ref(false)

const evalResult = ref<EvalResponse | null>(null)
const evalBusy = ref(false)
const evalError = ref('')
const conflict = ref(false)
const lastEvalRequest = ref<ScopeRequest | null>(null)
const revalidationMessage = ref('')
const revalidationNeedsRetry = ref(false)
const revalidating = ref(false)
const delegationAdapterMissing = ref(false)

interface ViewContext {
  token: number
  sessionKey: string
}

let loadToken = 0
let evalRun = 0
let revalidateRun = 0
let delegationEpoch = 0
let loadController: AbortController | null = null
let evalController: AbortController | null = null
let revalidateController: AbortController | null = null
let metadataController: AbortController | null = null
let expandController: AbortController | null = null
let mutationController: AbortController | null = null
let spaceSyncTimer: ReturnType<typeof setTimeout> | null = null
const metadataPending = new Set<string>()
let delegationOrigin: {
  epoch: number
  taskId: string
  request: ScopeRequest
} | null = null
let unsubscribeBroadcast: (() => void) | null = null

const apiClient = computed<GraphApi>(() => props.api ?? new HttpGraphApi())

const currentSessionKey = computed(() =>
  [
    sessionState.generation,
    sessionState.authenticated ? '1' : '0',
    sessionState.signOutUnconfirmed ? '1' : '0',
    sessionState.suspended ? '1' : '0',
    sessionState.identityId,
    sessionState.principalKind,
  ].join('|'),
)
let lastSessionKey = currentSessionKey.value

const entityId = computed(() => {
  const propId = (props.entityId ?? '').trim()
  if (propId !== '') return propId
  const raw = route.params.entityId
  const fromParam = Array.isArray(raw) ? (raw[0] ?? '').trim() : typeof raw === 'string' ? raw.trim() : ''
  if (fromParam !== '') return fromParam
  const query = route.query.entity
  const fromQuery = Array.isArray(query)
    ? (query[0] ?? '').trim()
    : typeof query === 'string'
      ? query.trim()
      : ''
  return fromQuery
})

const selectedNode = computed<LayoutNode | null>(() => {
  if (!layout.value || !selectedId.value) return null
  return layout.value.nodes[selectedId.value] ?? null
})

const relatedNodes = computed<LayoutNode[]>(() => {
  if (!layout.value || !selectedNode.value) return []
  const node = selectedNode.value
  return Object.values(layout.value.nodes).filter(
    (candidate) => candidate.kind === 'observation' && candidate.parentId === node.id,
  )
})

const incidentRelations = computed<LayoutNode[]>(() => {
  const node = selectedNode.value
  if (!layout.value || !node || node.kind !== 'entity' || node.opaque) return []
  const entityKey = node.entityId ?? node.id
  return Object.values(layout.value.nodes)
    .filter((candidate) => {
      if (candidate.kind !== 'claim') return false
      if (candidate.standalone) return (candidate.entityId ?? '') === entityKey
      return candidate.fromEntity === entityKey || candidate.toEntity === entityKey
    })
    .sort((a, b) => a.id.localeCompare(b.id))
})

const entityNamesById = computed<Record<string, string>>(() => {
  const names: Record<string, string> = {}
  const nodes = layout.value?.nodes
  if (nodes) {
    for (const node of Object.values(nodes)) {
      if (node.kind !== 'entity' || node.opaque) continue
      const key = (node.entityId ?? node.id).trim()
      if (!key || key.startsWith('opaque:')) continue
      const candidate =
        entityMetaById.value[key]?.name?.trim() ||
        node.displayName?.trim() ||
        (node.label && node.label !== key ? node.label.trim() : '')
      if (candidate && candidate !== key) {
        names[key] = candidate
      }
    }
  }
  for (const [key, meta] of Object.entries(entityMetaById.value)) {
    if (meta?.name?.trim() && meta.name.trim() !== key) {
      names[key] = meta.name.trim()
    }
  }
  return names
})

const selectedEntityMeta = computed<{ name?: string; ownerSpacePath?: string } | null>(() => {
  const node = selectedNode.value
  if (!node || node.kind !== 'entity' || node.opaque) return null
  const key = node.entityId ?? node.id
  const meta = entityMetaById.value[key]
  const registry = catalogRegistry.value[key]
  const ownerSpacePath =
    meta?.ownerSpacePath ??
    (registry?.owner_space_path && registry.owner_space_path.trim() !== ''
      ? registry.owner_space_path
      : undefined)
  const registryName = (registry as Record<string, unknown> | undefined)?.name
  const name =
    meta?.name ??
    (typeof registryName === 'string' && registryName.trim() !== '' ? registryName.trim() : undefined)
  if (!name && !ownerSpacePath) return null
  return { name, ownerSpacePath }
})

const hasGraph = computed(() => layout.value !== null && preview.value !== null)

const previewNodesById = computed<Record<string, Record<string, unknown>>>(() => {
  const map: Record<string, Record<string, unknown>> = {}
  for (const raw of preview.value?.nodes ?? []) {
    if (!raw || raw.opaque || !raw.entity_id || raw.entity_id.startsWith('opaque:')) continue
    map[raw.entity_id] = raw as unknown as Record<string, unknown>
  }
  return map
})

const nodeMetaById = computed<Record<string, GraphNodeStage7Meta>>(() => {
  const result: Record<string, GraphNodeStage7Meta> = {}
  const nodes = layout.value?.nodes
  if (!nodes) return result
  const registry = catalogRegistry.value
  const previewMap = previewNodesById.value
  for (const node of Object.values(nodes)) {
    if (node.kind !== 'entity' || node.opaque) continue
    const key = (node.entityId ?? node.id).trim()
    if (key === '' || key.startsWith('opaque:')) continue
    const reg = registry[key] as Record<string, unknown> | undefined
    const pnode = previewMap[key]
    if (!reg && !pnode) continue
    const meta: GraphNodeStage7Meta = {}
    const objectKind =
      reg?.object_kind ?? reg?.objectKind ?? pnode?.object_kind ?? pnode?.entity_kind
    if (typeof objectKind === 'string' && objectKind.trim() !== '') {
      meta.objectKind = objectKind.trim().toLowerCase()
    }
    const autoAccept =
      reg?.auto_accept_links ??
      reg?.autoAcceptLinks ??
      pnode?.auto_accept_links ??
      pnode?.autoAcceptLinks
    if (typeof autoAccept === 'boolean') {
      meta.autoAcceptLinks = autoAccept
    }
    const procVer =
      reg?.process_def_version ??
      reg?.processVersion ??
      pnode?.process_def_version ??
      pnode?.processVersion
    if (typeof procVer === 'number' && Number.isFinite(procVer) && procVer > 0) {
      meta.processVersion = Math.trunc(procVer)
    }
    const stateLabel =
      reg?.current_state ??
      reg?.state_label ??
      reg?.stateLabel ??
      pnode?.current_state ??
      pnode?.state_label ??
      pnode?.stateLabel
    if (typeof stateLabel === 'string' && stateLabel.trim() !== '') {
      meta.stateLabel = stateLabel.trim()
    }
    const spawnBasis =
      reg?.spawn_basis_status ??
      reg?.spawnBasisStatus ??
      pnode?.spawn_basis_status ??
      pnode?.spawnBasisStatus
    if (typeof spawnBasis === 'string' && spawnBasis.trim() !== '') {
      meta.spawnBasisStatus = spawnBasis.trim()
    }
    const propSummary =
      reg?.prop_summary ?? reg?.propSummary ?? pnode?.prop_summary ?? pnode?.propSummary
    if (typeof propSummary === 'string' && propSummary.trim() !== '') {
      meta.propSummary = propSummary.trim()
    }
    if (showPendingOverlay.value) {
      const overlay = pendingOverlaysByEntity.value[key] ?? pendingOverlaysByEntity.value[node.id]
      if (overlay) {
        meta.pendingAction = overlay.action
      }
    }
    if (Object.keys(meta).length > 0) {
      result[node.id] = meta
      if (key !== node.id) result[key] = meta
    }
  }
  return result
})

const selectedPendingOverlay = computed<GraphPendingOverlayInfo | null>(() => {
  if (!showPendingOverlay.value || !selectedNode.value) return null
  const key = (selectedNode.value.entityId ?? selectedNode.value.id).trim()
  return (
    pendingOverlaysByEntity.value[key] ??
    pendingOverlaysByEntity.value[selectedNode.value.id] ??
    null
  )
})

const canvasLayout = computed<LayoutState | null>(() =>
  overlayMode.value ? overlayLayout.value : layout.value,
)

const bodyStyle = computed<Record<string, string>>(() => {
  const columns = overlayMode.value
    ? hasShellSidebar
      ? '1fr 390px'
      : 'auto 1fr 390px'
    : hasShellSidebar
      ? '1fr 356px'
      : 'auto 1fr 356px'
  return {
    display: 'grid',
    gridTemplateColumns: columns,
    padding: overlayMode.value ? '0' : '10px 20px 16px',
    gap: '0',
  }
})

const selectedOverlayNode = computed<LayoutNode | null>(() => {
  if (!overlayMode.value || !overlayLayout.value || !selectedId.value) return null
  return overlayLayout.value.nodes[selectedId.value] ?? null
})

const selectedOverlayEntityId = computed(() => {
  const node = selectedOverlayNode.value
  if (!node) return ''
  return (node.entityId ?? node.id ?? '').trim()
})

const selectedOverlayNodeDiff = computed<OverlayNodeDiffMeta | undefined>(() => {
  const id = selectedOverlayEntityId.value
  return id !== '' ? overlayNodeDiff.value[id] : undefined
})

const selectedOverlayState = computed<OverlayDiffState>(
  () => selectedOverlayNodeDiff.value?.state ?? 'BASE_UNCHANGED',
)

const selectedOverlayStateLabel = computed(() => overlayStateDisplayLabel(selectedOverlayState.value))

const selectedOverlayOwnerSpace = computed(
  () => selectedOverlayNodeDiff.value?.ownerSpacePath ?? '',
)

const overlaySpacePath = computed(() => {
  const metaSpace = (overlayMeta.value?.space_path ?? '').trim()
  if (metaSpace !== '') return metaSpace
  const querySpace = route.query?.space
  return typeof querySpace === 'string' ? querySpace.trim() : ''
})

const selectedOverlayIsExternal = computed(() => {
  const owner = selectedOverlayOwnerSpace.value
  return owner !== '' && overlaySpacePath.value !== '' && owner !== overlaySpacePath.value
})

const selectedOverlayOwnerResolving = computed(
  () => overlayOwnerLookupInFlight.value[selectedOverlayEntityId.value] !== undefined,
)

const overlayEditWikiHref = computed(() => {
  const entityKey = selectedOverlayEntityId.value
  const overlayKey = activeOverlayId.value
  return `/wiki/${encodeURIComponent(entityKey)}?overlay=${encodeURIComponent(overlayKey)}`
})

function overlayStateDisplayLabel(state: OverlayDiffState): string {
  switch (state) {
    case 'ADDED':
      return 'ADDED · +新建'
    case 'MODIFIED':
      return 'MODIFIED · ~已修改'
    case 'REMOVED':
      return 'REMOVED · ✕撤回'
    default:
      return 'BASE_UNCHANGED'
  }
}
const evalStatus = computed(() => (evalResult.value?.status ?? '').toUpperCase())
const isBudgetExceeded = computed(() => evalStatus.value === 'INCOMPLETE_BUDGET_EXCEEDED')
const isDelegated = computed(() => evalStatus.value === 'DELEGATED_TO_NIB')
const budgetLabel = computed(
  () =>
    `${BUDGET.max_facts_read} 事实 / ${BUDGET.max_visited_entities} 实体 / ${BUDGET.max_edges_read} 边 / 5s`,
)

function isAbortError(candidate: unknown): boolean {
  return (candidate as { name?: string } | null)?.name === 'AbortError'
}

function captureViewContext(token = loadToken): ViewContext {
  return { token, sessionKey: currentSessionKey.value }
}

function isContextCurrent(ctx: ViewContext, signal?: AbortSignal): boolean {
  return (
    ctx.token === loadToken &&
    ctx.sessionKey === currentSessionKey.value &&
    !(signal?.aborted ?? false)
  )
}

function invalidatePending(): void {
  loadToken += 1
  evalRun += 1
  revalidateRun += 1
  delegationEpoch += 1
  loadController?.abort()
  loadController = null
  evalController?.abort()
  evalController = null
  revalidateController?.abort()
  revalidateController = null
  metadataController?.abort()
  metadataController = null
  expandController?.abort()
  expandController = null
  mutationController?.abort()
  mutationController = null
  metadataPending.clear()
  loading.value = false
  evalBusy.value = false
  revalidating.value = false
  expandBusyId.value = null
  operationBusy.value = false
}

function clearGraphContent(): void {
  preview.value = null
  layout.value = null
  selectedId.value = null
  evalResult.value = null
  evalValidatedReplay.value = false
  lastEvalRequest.value = null
  delegationOrigin = null
  revalidationMessage.value = ''
  revalidationNeedsRetry.value = false
  delegationAdapterMissing.value = false
  conflict.value = false
  reviewMessage.value = ''
  reviewError.value = ''
  catalogRegistry.value = {}
  catalogLoaded.value = false
  entityMetaById.value = {}
  hiddenKinds.value = []
  graphStale.value = false
  staleMessage.value = ''
  ownerResolutionError.value = ''
}

function resetTransientState(): void {
  invalidatePending()
  clearGraphContent()
  error.value = ''
  evalError.value = ''
}

async function loadCatalogRegistry(
  signal?: AbortSignal,
): Promise<{ ok: boolean; registry: Record<string, CatalogEntityMeta> }> {
  const client = apiClient.value
  if (typeof client.getCatalog !== 'function') return { ok: true, registry: {} }
  try {
    const resp = await client.getCatalog({ signal })
    catalogSpaces.value = resp.catalog?.spaces ?? {}
    setSharedCatalog(resp)
    return { ok: true, registry: resp.catalog?.entity_registry ?? {} }
  } catch (caught) {
    if (isAbortError(caught)) return { ok: false, registry: {} }
    return { ok: false, registry: {} }
  }
}

interface EntityDisplayMeta {
  name?: string
  ownerSpacePath?: string
}

function extractWikiMarkdownTitle(markdown?: string): string {
  if (!markdown) return ''
  for (const rawLine of markdown.split('\n')) {
    const line = rawLine.trim()
    if (line === '') continue
    if (line.startsWith('#')) {
      const title = line.replace(/^#+\s*/, '').trim()
      if (title !== '') return title
    }
    break
  }
  return ''
}

async function enrichEntityMetadata(
  entityKey: string,
  opts: { signal?: AbortSignal; ctx?: ViewContext } = {},
): Promise<EntityDisplayMeta | null> {
  if (entityKey === '') return null
  const ctx = opts.ctx ?? captureViewContext()
  const signal = opts.signal ?? metadataController?.signal
  if (!isContextCurrent(ctx, signal)) return null
  const pendingKey = `${entityKey}|${ctx.token}|${ctx.sessionKey}`
  if (metadataPending.has(pendingKey)) return null
  metadataPending.add(pendingKey)
  const client = apiClient.value
  try {
    const existing = entityMetaById.value[entityKey] ?? {}
    const registry = catalogRegistry.value[entityKey]
    let name = existing.name
    let ownerSpacePath =
      existing.ownerSpacePath ??
      (registry?.owner_space_path && registry.owner_space_path.trim() !== ''
        ? registry.owner_space_path.trim()
        : undefined)
    const registryName = (registry as Record<string, unknown> | undefined)?.name
    if (!name && typeof registryName === 'string' && registryName.trim() !== '') {
      name = registryName.trim()
    }
    if (typeof client.getWiki === 'function') {
      try {
        const wiki = await client.getWiki(entityKey, signal ? { signal } : {})
        if (!isContextCurrent(ctx, signal)) return null
        if (!ownerSpacePath && wiki.owner_space_path && wiki.owner_space_path.trim() !== '') {
          ownerSpacePath = wiki.owner_space_path.trim()
        }
        const entity = (wiki.entities ?? {})[entityKey] as unknown as
          | Record<string, unknown>
          | undefined
        const wikiRecord = wiki as unknown as Record<string, unknown>
        const wikiName =
          entity?.name ??
          entity?.label ??
          entity?.title ??
          wikiRecord.title ??
          extractWikiMarkdownTitle(
            typeof wikiRecord.content_markdown === 'string' ? wikiRecord.content_markdown : undefined,
          )
        if (!name && typeof wikiName === 'string' && wikiName.trim() !== '') {
          name = wikiName.trim()
        }
      } catch (caught) {
        if (!isContextCurrent(ctx, signal)) return null
        if (isAbortError(caught)) return null
        // Metadata enrichment is best-effort; fall back to safe labels.
      }
    }
    if (!isContextCurrent(ctx, signal)) return null
    if (!name && !ownerSpacePath) return null
    const merged: EntityDisplayMeta = {
      ...(name ? { name } : {}),
      ...(ownerSpacePath ? { ownerSpacePath } : {}),
    }
    entityMetaById.value = { ...entityMetaById.value, [entityKey]: merged }
    return merged
  } finally {
    metadataPending.delete(pendingKey)
  }
}

function sortedReadableFootprints(resp: GraphPreviewResp, rootId?: string): string {
  const spaces = new Set<string>()
  const rootKey = rootId ?? resp.root_entity_id
  const rootNode = (resp.nodes ?? []).find(
    (node) => node.entity_id === (resp.root_entity_id || rootKey),
  )
  for (const space of rootNode?.visible_spaces ?? []) {
    if (space && space.trim() !== '') spaces.add(space.trim())
  }
  for (const footprint of resp.visible_footprints ?? []) {
    if (footprint.space_path && footprint.space_path.trim() !== '') {
      spaces.add(footprint.space_path.trim())
    }
  }
  // Match Go slices.Sort ordinal order used by the server's readable footprints.
  const sorted = [...spaces].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))
  return sorted[0] ?? '/'
}

function viewerSpaceFor(resp: GraphPreviewResp, rootId?: string): string | null {
  const rootKey = rootId ?? resp.root_entity_id
  const registered = catalogRegistry.value[rootKey]
  if (registered?.owner_space_path && registered.owner_space_path.trim() !== '') {
    return registered.owner_space_path.trim()
  }
  const meta = entityMetaById.value[rootKey]
  if (meta?.ownerSpacePath && meta.ownerSpacePath.trim() !== '') {
    return meta.ownerSpacePath.trim()
  }
  if (registered) {
    // Registered root with unresolved owner: never guess from footprints.
    return null
  }
  if (!catalogLoaded.value) {
    // Catalog metadata unavailable, so registry absence is unconfirmed.
    return null
  }
  return sortedReadableFootprints(resp, rootKey)
}

function buildEvalRequest(rootId: string, viewerSpace: string): ScopeRequest {
  return {
    mode: 'ROOTS',
    viewer_space_path: viewerSpace,
    root_entity_ids: [rootId],
    budget: {
      max_hops: hops.value,
      max_facts_read: BUDGET.max_facts_read,
      max_visited_entities: BUDGET.max_visited_entities,
      max_edges_read: BUDGET.max_edges_read,
    },
  }
}

async function loadGraph(targetId: string): Promise<void> {
  if (targetId === '') {
    resetTransientState()
    return
  }
  invalidatePending()
  const token = ++loadToken
  loadController = new AbortController()
  const signal = loadController.signal
  metadataController = new AbortController()
  const metadataSignal = metadataController.signal
  loading.value = true
  clearGraphContent()
  error.value = ''
  evalError.value = ''
  const client = apiClient.value
  const ctx = captureViewContext(token)
  try {
    const [resp, catalog] = await Promise.all([
      client.preview(
        {
          entity_id: targetId,
          max_hops: hops.value === 0 ? 0 : 2,
          include_non_active_links: true,
        },
        { signal },
      ),
      loadCatalogRegistry(metadataSignal),
    ])
    if (!isContextCurrent(ctx, signal) || !isContextCurrent(ctx, metadataSignal)) return
    catalogLoaded.value = catalog.ok
    catalogRegistry.value = catalog.ok ? catalog.registry : {}
    preview.value = resp
    layout.value = buildInitialLayout(resp)
    const rootId = resp.root_entity_id || targetId
    selectedId.value = resp.root_entity_id ?? null
    await enrichEntityMetadata(rootId, { signal: metadataSignal, ctx })
    if (!isContextCurrent(ctx, signal) || !isContextCurrent(ctx, metadataSignal)) return
    const viewerSpace = viewerSpaceFor(resp, rootId)
    if (!viewerSpace) {
      ownerResolutionError.value = '无法确认实体所属目录，暂时无法确定推演范围；请重试加载以解析所属目录'
      return
    }
    ownerResolutionError.value = ''
    const request = buildEvalRequest(rootId, viewerSpace)
    void executeEval(request, token)
  } catch (caught) {
    if (!isContextCurrent(ctx, signal) || isAbortError(caught)) return
    invalidatePending()
    clearGraphContent()
    if (isApiError(caught, 409)) {
      conflict.value = true
      error.value = ''
    } else if (isApiError(caught, 403) || isApiError(caught, 404)) {
      error.value = '当前无权查看该实体图谱，请确认访问权限'
    } else {
      error.value = '图谱加载失败，请稍后重试'
    }
  } finally {
    if (token === loadToken) loading.value = false
  }
}

async function executeEval(request: ScopeRequest, token = loadToken): Promise<void> {
  const client = apiClient.value
  if (typeof client.evalScope !== 'function') return
  const run = ++evalRun
  revalidateRun += 1
  revalidateController?.abort()
  revalidateController = null
  revalidating.value = false
  evalController?.abort()
  evalController = new AbortController()
  const signal = evalController.signal
  const ctx = captureViewContext(token)
  evalResult.value = null
  evalValidatedReplay.value = false
  evalBusy.value = true
  evalError.value = ''
  conflict.value = false
  revalidationMessage.value = ''
  revalidationNeedsRetry.value = false
  delegationAdapterMissing.value = false
  lastEvalRequest.value = request
  try {
    const response = await client.evalScope(request, { signal })
    if (run !== evalRun || !isContextCurrent(ctx, signal)) return
    evalResult.value = response
    evalValidatedReplay.value = false
    lastEvalRequest.value = request
    if (response.status === 'DELEGATED_TO_NIB') {
      delegationOrigin = {
        epoch: delegationEpoch,
        taskId: response.delegation_task_id ?? '',
        request: lastEvalRequest.value ?? request,
      }
    }
  } catch (caught) {
    if (run !== evalRun || !isContextCurrent(ctx, signal) || isAbortError(caught)) return
    if (isApiError(caught, 409)) {
      conflict.value = true
      evalError.value = ''
    } else if (isApiError(caught, 403) || isApiError(caught, 404)) {
      evalError.value = '当前无权推演该范围，请确认访问权限'
    } else {
      evalError.value = '推演失败，请稍后重试'
    }
  } finally {
    if (run === evalRun) evalBusy.value = false
  }
}

function retryEval(): void {
  if (evalBusy.value) return
  if (ownerResolutionError.value && entityId.value !== '') {
    void loadGraph(entityId.value)
    return
  }
  if (lastEvalRequest.value) {
    void executeEval(lastEvalRequest.value)
    return
  }
  if (preview.value && layout.value) {
    const rootId = preview.value.root_entity_id || layout.value.rootId
    const viewerSpace = viewerSpaceFor(preview.value, rootId)
    if (!viewerSpace) {
      ownerResolutionError.value = '无法确认实体所属目录，暂时无法确定推演范围；请重试加载以解析所属目录'
      if (entityId.value !== '') void loadGraph(entityId.value)
      return
    }
    void executeEval(buildEvalRequest(rootId, viewerSpace))
    return
  }
  if (entityId.value !== '') void loadGraph(entityId.value)
}

async function handleExpand(nodeId: string): Promise<void> {
  if (overlayMode.value || !layout.value || expandBusyId.value) return
  const node = layout.value.nodes[nodeId]
  if (!node || node.kind !== 'entity' || node.opaque) return
  const targetId = node.entityId ?? node.id
  if (targetId === '' || targetId.startsWith('opaque:')) return
  const resolvedKind =
    nodeMetaById.value[node.id]?.objectKind ?? nodeMetaById.value[targetId]?.objectKind
  if (resolvedKind === 'type') return
  const client = apiClient.value
  if (typeof client.preview !== 'function') return
  expandBusyId.value = nodeId
  error.value = ''
  expandController?.abort()
  expandController = new AbortController()
  const signal = expandController.signal
  const ctx = captureViewContext()
  try {
    const req: GraphPreviewReq = {
      entity_id: targetId,
      max_hops: 1,
      include_non_active_links: true,
    }
    const degree = node.degree ?? 0
    if (node.foldedSuperNode || degree > 50) {
      req.super_node_degree_threshold = Math.min(1000, Math.max(200, degree + 50))
    }
    const resp = await client.preview(req, { signal })
    if (!isContextCurrent(ctx, signal) || !layout.value) return
    layout.value = expandNode(layout.value, resp, nodeId)
  } catch (caught) {
    if (!isContextCurrent(ctx, signal) || isAbortError(caught)) return
    if (isApiError(caught, 409)) {
      conflict.value = true
    } else {
      error.value = '展开相邻节点失败，请稍后重试'
    }
  } finally {
    if (isContextCurrent(ctx, signal) && expandBusyId.value === nodeId) {
      expandBusyId.value = null
    }
  }
}

function handleCollapse(nodeId: string): void {
  if (overlayMode.value || !layout.value) return
  const next = collapseNode(layout.value, nodeId)
  layout.value = next
  if (selectedId.value && !next.nodes[selectedId.value]) {
    selectedId.value = next.rootId
  }
}

let preDragLayout: LayoutState | null = null
let settleRafId: number | null = null

function cancelSettleAnimation(): void {
  if (settleRafId !== null && typeof cancelAnimationFrame === 'function') {
    cancelAnimationFrame(settleRafId)
  }
  settleRafId = null
}

function animateLayoutToTarget(target: LayoutState, durationMs = 420): void {
  cancelSettleAnimation()
  const current = layout.value
  const reducedMotion =
    typeof window !== 'undefined' &&
    typeof window.matchMedia === 'function' &&
    window.matchMedia('(prefers-reduced-motion: reduce)').matches
  if (!current || reducedMotion || typeof requestAnimationFrame !== 'function' || durationMs <= 0) {
    layout.value = target
    return
  }
  const starts: Record<string, { x: number; y: number }> = {}
  for (const [id, node] of Object.entries(target.nodes)) {
    const existing = current.nodes[id]
    starts[id] = existing ? { x: existing.x, y: existing.y } : { x: node.x, y: node.y }
  }
  const startedAt = typeof performance !== 'undefined' ? performance.now() : Date.now()
  const step = (now: number): void => {
    const t = Math.min(1, Math.max(0, (now - startedAt) / durationMs))
    const ease = 1 - Math.pow(1 - t, 3)
    if (t >= 1) {
      settleRafId = null
      layout.value = target
      return
    }
    const interpolated: Record<string, LayoutNode> = {}
    for (const [id, goal] of Object.entries(target.nodes)) {
      const start = starts[id] ?? goal
      interpolated[id] = {
        ...goal,
        x: start.x + (goal.x - start.x) * ease,
        y: start.y + (goal.y - start.y) * ease,
      }
    }
    layout.value = {
      ...target,
      nodes: interpolated,
    }
    settleRafId = requestAnimationFrame(step)
  }
  settleRafId = requestAnimationFrame(step)
}

function handleDragNode(payload: { nodeId: string; x: number; y: number }): void {
  if (!layout.value) return
  const target = layout.value.nodes[payload.nodeId]
  if (!target) return
  cancelSettleAnimation()
  if (!preDragLayout) {
    preDragLayout = layout.value
  }
  layout.value = {
    ...layout.value,
    nodes: {
      ...layout.value.nodes,
      [payload.nodeId]: {
        ...target,
        x: payload.x,
        y: payload.y,
      },
    },
  }
}

function handleDragEnd(payload: { nodeId: string; x: number; y: number; moved: boolean }): void {
  const base = preDragLayout ?? layout.value
  preDragLayout = null
  if (!base || !payload.moved) return
  const bounds = canvasRef.value?.worldBounds?.() ?? { width: 1000, height: 700 }
  const settled = dragNode(base, payload.nodeId, payload.x, payload.y, { bounds, damping: 1 })
  animateLayoutToTarget(settled, 420)
}

function handleSelect(nodeId: string): void {
  if (!canvasLayout.value?.nodes[nodeId]) return
  selectedId.value = nodeId
  reviewMessage.value = ''
  reviewError.value = ''
}

function resetLayout(): void {
  if (!preview.value || graphStale.value || operationBusy.value) return
  cancelSettleAnimation()
  preDragLayout = null
  expandController?.abort()
  expandController = null
  expandBusyId.value = null
  layout.value =
    entityId.value === '' && activeSpacePath.value !== ''
      ? buildNetworkLayout(preview.value)
      : buildInitialLayout(preview.value)
  selectedId.value = preview.value.root_entity_id ?? layout.value.rootId
  canvasRef.value?.resetView()
}

function markGraphStale(message: string): void {
  graphStale.value = true
  staleMessage.value = message
}

async function reconcileAfterMutation(ctx: ViewContext): Promise<void> {
  const targetId = preview.value?.root_entity_id || layout.value?.rootId || entityId.value
  const client = apiClient.value
  const selectedLink = selectedId.value
  if (targetId === '' || typeof client.preview !== 'function') {
    markGraphStale('关系状态已更新，但无法重新加载图谱以确认最新状态，请重新加载后继续。')
    return
  }
  mutationController?.abort()
  mutationController = new AbortController()
  const signal = mutationController.signal
  try {
    const resp = await client.preview(
      {
        entity_id: targetId,
        max_hops: hops.value === 0 ? 0 : 2,
        include_non_active_links: true,
      },
      { signal },
    )
    if (!isContextCurrent(ctx, signal)) return
    preview.value = resp
    layout.value = buildInitialLayout(resp)
    graphStale.value = false
    staleMessage.value = ''
    if (selectedLink && layout.value.nodes[selectedLink]) {
      selectedId.value = selectedLink
    } else {
      selectedId.value = layout.value.rootId
    }
  } catch (caught) {
    if (!isContextCurrent(ctx, signal) || isAbortError(caught)) return
    if (isApiError(caught, 403) || isApiError(caught, 404)) {
      invalidatePending()
      clearGraphContent()
      error.value = '当前无权查看该实体图谱，请确认访问权限'
      return
    }
    markGraphStale('关系状态已提交，但重新加载图谱失败，治理操作和恢复布局已暂停；请重新加载图谱后继续。')
  }
}

async function handleReviewLink(payload: {
  linkId: string
  side: PeerReviewSide
  expectedVersion: number
  approve: boolean
  comment: string
}): Promise<void> {
  if (operationBusy.value || graphStale.value) return
  const comment = payload.comment.trim()
  if (comment === '' || payload.linkId === '') return
  const client = apiClient.value
  if (typeof client.reviewLink !== 'function') return
  const ctx = captureViewContext()
  operationBusy.value = true
  reviewMessage.value = ''
  reviewError.value = ''
  try {
    await client.reviewLink(payload.linkId, {
      side: payload.side,
      expected_version: payload.expectedVersion,
      approve: payload.approve,
      comment,
    })
    if (!isContextCurrent(ctx)) return
    reviewMessage.value = payload.approve ? '已批准该同伴关系' : '已拒绝该同伴关系'
    await reconcileAfterMutation(ctx)
  } catch (caught) {
    if (!isContextCurrent(ctx)) return
    if (isApiError(caught, 409, 'SNAPSHOT_CONFLICT')) {
      conflict.value = true
    } else if (isApiError(caught, 409, 'STALE_LINK_VERSION')) {
      reviewError.value = '关系版本已过期，请重新加载图谱后再试'
    } else if (isApiError(caught, 400, 'REVIEW_COMMENT_REQUIRED')) {
      reviewError.value = '请填写审查意见'
    } else if (isApiError(caught, 403)) {
      reviewError.value = '当前无权审查该关系'
    } else {
      reviewError.value = '审查操作失败，请稍后重试'
    }
  } finally {
    if (isContextCurrent(ctx)) operationBusy.value = false
  }
}

async function handleRevokeLink(payload: { linkId: string; reason: string }): Promise<void> {
  if (operationBusy.value || graphStale.value) return
  const reason = payload.reason.trim()
  if (reason === '' || payload.linkId === '') return
  const client = apiClient.value
  if (typeof client.revokeLink !== 'function') return
  const ctx = captureViewContext()
  operationBusy.value = true
  reviewMessage.value = ''
  reviewError.value = ''
  try {
    await client.revokeLink(payload.linkId, reason)
    if (!isContextCurrent(ctx)) return
    reviewMessage.value = '已撤回该关系'
    await reconcileAfterMutation(ctx)
  } catch (caught) {
    if (!isContextCurrent(ctx)) return
    if (isApiError(caught, 409, 'SNAPSHOT_CONFLICT')) {
      conflict.value = true
    } else if (isApiError(caught, 403)) {
      reviewError.value = '当前无权撤回该关系'
    } else {
      reviewError.value = '撤回操作失败，请稍后重试'
    }
  } finally {
    if (isContextCurrent(ctx)) operationBusy.value = false
  }
}

function delegationEventTaskId(message: EryaBroadcast): string {
  const event = message.record?.event as unknown as Record<string, unknown> | undefined
  if (!event) return ''
  for (const key of ['target_id', 'task_id', 'delegation_task_id']) {
    const value = event[key]
    if (typeof value === 'string' && value.trim() !== '') return value.trim()
  }
  const payload = event.payload
  if (payload && typeof payload === 'object') {
    const record = payload as Record<string, unknown>
    for (const key of ['task_id', 'delegation_task_id', 'target_id']) {
      const value = record[key]
      if (typeof value === 'string' && value.trim() !== '') return value.trim()
    }
  }
  return ''
}

async function resolveDelegationResult(taskId: string): Promise<AsyncEvalResult | null> {
  const source = props.delegationCompletions
  if (source) {
    if (typeof source === 'function') {
      try {
        return (await source(taskId)) ?? null
      } catch {
        return null
      }
    }
    return source[taskId] ?? null
  }
  const resolver = apiClient.value.resolveDelegationCompletion
  if (resolver) {
    try {
      return (await resolver.call(apiClient.value, taskId)) ?? null
    } catch {
      return null
    }
  }
  return null
}

function referencedEntityIds(result: EvalResponse, currentId: string): string[] {
  const referenced = new Set<string>()
  for (const id of result.manifest?.root_entity_ids ?? []) referenced.add(id)
  if (currentId) referenced.add(currentId)
  for (const fact of Object.values(result.snapshot?.facts ?? {})) {
    for (const arg of fact.args ?? []) {
      if (arg.includes(':')) referenced.add(arg)
    }
  }
  return [...referenced]
}

function revalidationRequestWithReplayBudget(
  request: ScopeRequest,
  completed: AsyncEvalResult,
): ScopeRequest {
  const replayBudget = completed.replay_manifest?.budget
  if (!replayBudget) return request
  return {
    ...request,
    ...(Array.isArray(request.root_entity_ids)
      ? { root_entity_ids: [...request.root_entity_ids] }
      : {}),
    budget: { ...(request.budget ?? {}), ...replayBudget },
  }
}

function isCurrentRevalidation(
  run: number,
  token: number,
  sessionKey: string,
  taskId: string,
  epoch: number,
  originRequest: ScopeRequest,
): boolean {
  const origin = delegationOrigin
  const currentTaskId = evalResult.value?.delegation_task_id ?? ''
  return (
    run === revalidateRun &&
    token === loadToken &&
    sessionKey === currentSessionKey.value &&
    origin !== null &&
    origin.epoch === epoch &&
    origin.epoch === delegationEpoch &&
    origin.request === originRequest &&
    evalResult.value?.status === 'DELEGATED_TO_NIB' &&
    (currentTaskId === taskId || currentTaskId === '') &&
    (origin.taskId === taskId || origin.taskId === '')
  )
}

async function revalidateDelegated(eventTaskId: string): Promise<void> {
  const result = evalResult.value
  const origin = delegationOrigin
  const request = origin?.request ?? lastEvalRequest.value
  const activeTaskId = result?.delegation_task_id ?? ''
  if (
    !result ||
    result.status !== 'DELEGATED_TO_NIB' ||
    !request ||
    !origin ||
    revalidating.value ||
    origin.epoch !== delegationEpoch ||
    origin.request !== lastEvalRequest.value
  ) {
    return
  }
  const originTaskId = origin.taskId || activeTaskId
  if (eventTaskId === '' && originTaskId === '') return
  if (eventTaskId !== '' && originTaskId !== '' && eventTaskId !== originTaskId) return
  if (activeTaskId !== '' && originTaskId !== '' && activeTaskId !== originTaskId) return
  const client = apiClient.value
  if (typeof client.revalidate !== 'function') return
  const token = loadToken
  const sessionKey = currentSessionKey.value
  const taskId = activeTaskId || originTaskId || eventTaskId
  const epoch = origin.epoch
  const originRequest = origin.request
  const run = ++revalidateRun
  revalidationMessage.value = ''
  revalidationNeedsRetry.value = false
  delegationAdapterMissing.value = false
  revalidating.value = true
  try {
    const completed = await resolveDelegationResult(taskId)
    if (!isCurrentRevalidation(run, token, sessionKey, taskId, epoch, originRequest)) return
    if (!completed) {
      delegationAdapterMissing.value = true
      revalidationMessage.value =
        '后台任务已完成，但客户端未取回完整推演结果，暂时无法应用；请等待适配器结果后重试'
      return
    }
    const currentRequest = revalidationRequestWithReplayBudget(request, completed)
    const asyncResult: AsyncEvalResult = {
      prior_manifest: completed.prior_manifest ?? result.manifest,
      referenced_entity_ids:
        Array.isArray(completed.referenced_entity_ids) && completed.referenced_entity_ids.length > 0
          ? completed.referenced_entity_ids
          : referencedEntityIds(result, entityId.value),
      snapshot: completed.snapshot,
    }
    if (completed.replay_manifest) asyncResult.replay_manifest = completed.replay_manifest
    revalidateController?.abort()
    revalidateController = new AbortController()
    const response = await client.revalidate(currentRequest, asyncResult, {
      signal: revalidateController.signal,
    })
    if (!isCurrentRevalidation(run, token, sessionKey, taskId, epoch, originRequest)) return
    if (response.verdict === 'VALID') {
      if (!completed.snapshot) {
        revalidationMessage.value = '推演结果校验通过，但缺少可展示的快照；请重新推演'
        revalidationNeedsRetry.value = true
        return
      }
      const manifest = completed.replay_manifest ?? result.manifest
      evalResult.value = {
        ...result,
        status: 'COMPLETE',
        publishable: true,
        manifest,
        snapshot: completed.snapshot,
        retry_hint: undefined,
      }
      evalValidatedReplay.value = true
      revalidationMessage.value = '后台深度推演已完成，结果校验通过'
    } else if (response.verdict === 'STALE_MUST_REEVAL') {
      lastEvalRequest.value = currentRequest
      revalidationMessage.value = '推演期间数据已有更新，点击重新计算'
      revalidationNeedsRetry.value = true
    } else if (response.verdict === 'PERMISSION_DENIED') {
      invalidatePending()
      clearGraphContent()
      error.value = '当前无权查看该实体图谱，请确认访问权限'
      revalidationMessage.value = '权限已变更，请重新加载图谱'
      revalidationNeedsRetry.value = true
    } else {
      revalidationMessage.value = '推演结果需要重新校验'
      revalidationNeedsRetry.value = true
    }
  } catch (caught) {
    if (
      !isCurrentRevalidation(run, token, sessionKey, taskId, epoch, originRequest) ||
      isAbortError(caught)
    ) {
      return
    }
    revalidationMessage.value = '校验推演结果失败，请稍后重试'
  } finally {
    if (run === revalidateRun) revalidating.value = false
  }
}

function applyPendingBroadcast(message: EryaBroadcast): void {
  const event = message.record?.event as unknown as Record<string, unknown> | undefined
  if (!event) return
  const rawType = typeof event.type === 'string' ? event.type.toLowerCase() : ''
  const isArchive = rawType.includes('archive') || rawType.includes('delete')
  const isPending =
    rawType.includes('pending') ||
    rawType.includes('proposal') ||
    rawType.includes('proposed') ||
    rawType.includes('review_requested') ||
    (isArchive && rawType.includes('request'))
  if (!isPending) return
  const targetEntity =
    (typeof event.entity_id === 'string' && event.entity_id.trim()) ||
    (typeof event.target_id === 'string' && event.target_id.trim()) ||
    ''
  if (!targetEntity) return
  const pendingId =
    (typeof event.proposal_id === 'string' && event.proposal_id.trim()) ||
    (typeof event.pending_id === 'string' && event.pending_id.trim()) ||
    (typeof event.target_id === 'string' && event.target_id.trim()) ||
    targetEntity
  const actor = event.actor as Record<string, unknown> | undefined
  const author =
    typeof actor?.identity_id === 'string' && actor.identity_id.trim() !== ''
      ? actor.identity_id.trim()
      : undefined
  const summary =
    typeof event.summary === 'string' && event.summary.trim() !== ''
      ? event.summary.trim()
      : undefined
  const spacePath =
    typeof event.space_path === 'string' && event.space_path.trim() !== ''
      ? event.space_path.trim()
      : undefined
  pendingOverlaysByEntity.value = {
    ...pendingOverlaysByEntity.value,
    [targetEntity]: {
      pendingId,
      action: isArchive ? 'archive' : 'create',
      summary,
      author,
      spacePath,
    },
  }
}

function mergePreservingNodePositions(prev: LayoutState, next: LayoutState): LayoutState {
  const mergedNodes: Record<string, LayoutNode> = {}
  const occupied: LayoutNode[] = []
  const newNodes: LayoutNode[] = []
  for (const [id, node] of Object.entries(next.nodes)) {
    const existing = prev.nodes[id]
    if (existing) {
      const preserved = { ...node, x: existing.x, y: existing.y }
      mergedNodes[id] = preserved
      occupied.push(preserved)
    } else {
      const fresh = { ...node }
      mergedNodes[id] = fresh
      newNodes.push(fresh)
    }
  }
  const root = mergedNodes[next.rootId] ?? { x: 0, y: 0, radius: 30 }
  const margin = 18
  for (const fresh of newNodes) {
    let dx = fresh.x - root.x
    let dy = fresh.y - root.y
    let dist = Math.hypot(dx, dy)
    let angle = dist > 1e-3 ? Math.atan2(dy, dx) : 0
    if (dist < 1e-3) {
      dist = Math.max(140, root.radius + fresh.radius + margin + 60)
      fresh.x = root.x + Math.cos(angle) * dist
      fresh.y = root.y + Math.sin(angle) * dist
    }
    for (let attempt = 0; attempt < 48; attempt += 1) {
      let collided = false
      for (const other of occupied) {
        const minDist = fresh.radius + other.radius + margin
        if (Math.hypot(fresh.x - other.x, fresh.y - other.y) < minDist - 0.5) {
          collided = true
          break
        }
      }
      if (!collided) break
      dist += Math.max(fresh.radius * 2 + margin, 52)
      angle += 0.18
      fresh.x = root.x + Math.cos(angle) * dist
      fresh.y = root.y + Math.sin(angle) * dist
    }
    occupied.push(fresh)
  }
  return {
    ...next,
    nodes: mergedNodes,
  }
}

let silentSyncInFlight = false
let silentSyncQueuedSpace: string | null = null

async function loadSpaceGraph(
  spacePath: string,
  options: { silent?: boolean } = {},
): Promise<void> {
  const client = apiClient.value
  if (typeof client.previewSpace !== 'function') {
    error.value = '当前环境暂不支持目录全图加载'
    loading.value = false
    return
  }
  const silent = options.silent === true
  if (silent && silentSyncInFlight) {
    silentSyncQueuedSpace = spacePath
    return
  }
  const token = ++loadToken
  const sessionKey = currentSessionKey.value
  let controller: AbortController
  if (silent) {
    silentSyncInFlight = true
    controller = new AbortController()
  } else {
    silentSyncQueuedSpace = null
    loadController?.abort()
    controller = new AbortController()
    loadController = controller
    cancelSettleAnimation()
    preDragLayout = null
    loading.value = true
    error.value = ''
    conflict.value = false
    graphStale.value = false
    staleMessage.value = ''
    ownerResolutionError.value = ''
    evalResult.value = null
    evalError.value = ''
  }
  try {
    if ((!navEntityRegistry.value || silent) && typeof client.getCatalog === 'function') {
      await refreshNavCatalog()
    }
    const resp = await client.previewSpace(spacePath, {
      signal: controller.signal,
      catalogRegistry: navEntityRegistry.value,
    })
    if (token !== loadToken || sessionKey !== currentSessionKey.value) return
    preview.value = resp
    if (resp.nodes.length === 0) {
      layout.value = null
      selectedId.value = null
    } else {
      const built = buildNetworkLayout(resp)
      const prev = layout.value
      layout.value = silent && prev ? mergePreservingNodePositions(prev, built) : built
      if (!selectedId.value || !layout.value.nodes[selectedId.value]) {
        selectedId.value = resp.root_entity_id || layout.value.rootId
      }
    }
    if (silent) {
      spaceSyncCount.value += 1
    }
  } catch (caught) {
    if (isAbortError(caught)) return
    if (token !== loadToken || sessionKey !== currentSessionKey.value) return
    if (!silent) {
      preview.value = null
      layout.value = null
      selectedId.value = null
      error.value = `加载目录 ${spacePath} 图谱失败，请稍后重试`
    }
  } finally {
    if (silent) {
      silentSyncInFlight = false
      const queued = silentSyncQueuedSpace
      silentSyncQueuedSpace = null
      if (queued && entityId.value === '' && activeSpacePath.value === queued) {
        void loadSpaceGraph(queued, { silent: true })
      }
    } else if (token === loadToken) {
      loading.value = false
    }
  }
}

function normalizeOverlayDiffState(raw: unknown): OverlayDiffState {
  const value = String(raw ?? '').toUpperCase()
  if (value === 'ADDED' || value === 'MODIFIED' || value === 'REMOVED' || value === 'BASE_UNCHANGED') {
    return value
  }
  return 'BASE_UNCHANGED'
}

function buildOverlayPreview(
  rawNodes: OverlayGraphDiffNodeWire[],
  rawEdges: OverlayGraphDiffEdgeWire[],
): GraphPreviewResp {
  const validNodes = rawNodes.filter(
    (node) => typeof node.entity_id === 'string' && node.entity_id.trim() !== '',
  )
  const rootId =
    entityId.value !== '' && validNodes.some((node) => node.entity_id === entityId.value)
      ? entityId.value
      : (validNodes[0]?.entity_id ?? '')
  const fallbackSpace =
    overlayMeta.value?.space_path ?? activeSpacePath.value ?? ''
  return {
    root_entity_id: rootId,
    nodes: validNodes.map((node) => ({
      entity_id: node.entity_id as string,
      label: node.label || node.entity_id,
      total_degree: node.total_degree,
      folded_super_node: node.folded_super_node,
      visible_spaces: node.owner_space_path ? [node.owner_space_path] : undefined,
    })),
    edges: rawEdges
      .filter(
        (edge) =>
          typeof edge.from_entity === 'string' &&
          edge.from_entity !== '' &&
          typeof edge.to_entity === 'string' &&
          edge.to_entity !== '',
      )
      .map((edge, index) => ({
        space_path: edge.space_path || fallbackSpace,
        from_entity: edge.from_entity as string,
        to_entity: edge.to_entity as string,
        predicate: edge.predicate || 'related',
        link_id: edge.link_id || `overlay-edge-${index}`,
        is_candidate: edge.is_candidate,
        link_status: normalizeOverlayDiffState(edge.status ?? edge.state) === 'REMOVED'
          ? 'REVOKED'
          : 'ACTIVE',
      })),
  }
}

function emptyOverlayLayout(): LayoutState {
  return {
    nodes: {},
    edges: [],
    rootId: '',
    layoutMode: 'network',
    expanded: {},
    childrenByParent: {},
    branchAngles: {},
  }
}

function resolveOverlayNodeOwner(
  entityKey: string,
  raw: OverlayGraphDiffNodeWire,
): string {
  const rawOwner = String(raw.owner_space_path ?? raw.owner ?? '').trim()
  if (rawOwner !== '') return rawOwner
  const registryOwner = String(catalogRegistry.value[entityKey]?.owner_space_path ?? '').trim()
  if (registryOwner !== '') return registryOwner
  const sharedRegistryOwner = String(
    sharedCatalogState.catalog?.catalog?.entity_registry?.[entityKey]?.owner_space_path ?? '',
  ).trim()
  if (sharedRegistryOwner !== '') return sharedRegistryOwner
  return String(entityMetaById.value[entityKey]?.ownerSpacePath ?? '').trim()
}

function applyOverlayGraphDiff(rawDiff: unknown): void {
  const diff = (rawDiff ?? {}) as OverlayGraphDiffWire
  const rawNodes = Array.isArray(diff.nodes) ? diff.nodes : []
  const rawEdges = Array.isArray(diff.edges) ? diff.edges : []
  const nodeDiff: Record<string, OverlayNodeDiffMeta> = {}
  let addedEntities = 0
  let addedClaims = 0
  let foldedSuper = diff.folded_super_node === true
  for (const raw of rawNodes) {
    const entityKey = String(raw?.entity_id ?? '').trim()
    if (entityKey === '') continue
    const state = normalizeOverlayDiffState(raw.status ?? raw.state)
    if (state === 'ADDED') addedEntities += 1
    addedClaims += Number(raw.added_claims ?? 0) || 0
    if (raw.folded_super_node === true) foldedSuper = true
    const owner = resolveOverlayNodeOwner(entityKey, raw)
    nodeDiff[entityKey] = {
      state,
      commentCount: Number(raw.comment_count ?? 0) || 0,
      ownerSpacePath: owner || undefined,
      label: typeof raw.label === 'string' ? raw.label : undefined,
    }
  }
  const edgeDiff: Record<string, OverlayEdgeDiffMeta> = {}
  let addedRelations = 0
  let removedRelations = 0
  for (const raw of rawEdges) {
    const from = String(raw?.from_entity ?? '').trim()
    const to = String(raw?.to_entity ?? '').trim()
    const predicate = String(raw?.predicate ?? '').trim()
    const state = normalizeOverlayDiffState(raw.status ?? raw.state)
    if (state === 'ADDED') addedRelations += 1
    if (state === 'REMOVED') removedRelations += 1
    const meta: OverlayEdgeDiffMeta = {
      state,
      commentCount: Number(raw.comment_count ?? 0) || 0,
    }
    const keys = new Set<string>()
    if (raw.link_id) {
      keys.add(raw.link_id)
      keys.add(`edge:${raw.link_id}`)
    }
    if (from !== '' && to !== '') {
      const space = raw.space_path || overlayMeta.value?.space_path || ''
      keys.add(`${from}->${to}`)
      if (predicate !== '') {
        keys.add(`${from}|${predicate}|${to}`)
        keys.add(`${from}->${to}:${predicate}`)
        keys.add(`edge:${space}|${from}|${predicate}|${to}`)
      }
    }
    for (const key of keys) edgeDiff[key] = meta
  }
  overlayNodeDiff.value = nodeDiff
  overlayEdgeDiff.value = edgeDiff
  overlaySummary.value = { addedEntities, addedClaims, addedRelations, removedRelations }
  overlayTruncated.value = diff.truncated === true
  overlayTotalChangedEntities.value = Number(diff.total_changed_entities ?? 0) || 0
  overlayFoldedSuperNode.value = foldedSuper

  if (rawNodes.length === 0) {
    overlayLayout.value = emptyOverlayLayout()
    selectedId.value = null
    return
  }
  const built = buildNetworkLayout(buildOverlayPreview(rawNodes, rawEdges))
  overlayLayout.value = built
  const centerId = entityId.value
  let nextSelected = selectedId.value
  if (centerId !== '' && built.nodes[centerId]) {
    nextSelected = centerId
  } else if (!nextSelected || !built.nodes[nextSelected]) {
    nextSelected = built.rootId && built.nodes[built.rootId]
      ? built.rootId
      : (Object.keys(built.nodes)[0] ?? null)
  }
  selectedId.value = nextSelected
}

function resetOverlayGraphState(): void {
  overlayLoadToken += 1
  overlayController?.abort()
  overlayController = null
  overlayMeta.value = null
  overlayLayout.value = null
  overlayNodeDiff.value = {}
  overlayEdgeDiff.value = {}
  overlaySummary.value = emptyOverlaySummary()
  overlayTruncated.value = false
  overlayTotalChangedEntities.value = 0
  overlayFoldedSuperNode.value = false
  overlayLoading.value = false
  overlayError.value = ''
  pendingGraphAction.value = null
  overlayOwnerLookupInFlight.value = {}
}

async function hydrateOverlayNodeOwner(entityKey: string): Promise<void> {
  const key = entityKey.trim()
  const existingDiff = overlayNodeDiff.value[key]
  if (key === '' || !existingDiff || existingDiff.ownerSpacePath) return
  if (overlayOwnerLookupInFlight.value[key] !== undefined) return
  const client = overlayApiClient.value
  if (typeof client.getOverlayEntity !== 'function') return
  const token = overlayLoadToken
  overlayOwnerLookupInFlight.value = { ...overlayOwnerLookupInFlight.value, [key]: token }
  try {
    const entity = await client.getOverlayEntity(
      activeOverlayId.value,
      key,
      { include_working: true },
    ) as Record<string, unknown> | null
    if (token !== overlayLoadToken) return
    const owner = String(entity?.owner_space_path ?? entity?.owner ?? '').trim()
    if (owner === '') return
    const existing = overlayNodeDiff.value[key]
    if (existing) {
      overlayNodeDiff.value = {
        ...overlayNodeDiff.value,
        [key]: { ...existing, ownerSpacePath: owner },
      }
    }
  } catch {
    // Owner resolution is best-effort; keep local-safe behavior on failure.
  } finally {
    if (overlayOwnerLookupInFlight.value[key] === token) {
      const next = { ...overlayOwnerLookupInFlight.value }
      delete next[key]
      overlayOwnerLookupInFlight.value = next
    }
  }
}

async function loadOverlayGraph(): Promise<void> {
  const overlayKey = activeOverlayId.value
  if (overlayKey === '') return
  const token = ++overlayLoadToken
  overlayOwnerLookupInFlight.value = {}
  overlayController?.abort()
  overlayController = new AbortController()
  const signal = overlayController.signal
  overlayLoading.value = true
  overlayError.value = ''
  const client = overlayApiClient.value
  try {
    const metaRequest =
      typeof client.getOverlay === 'function'
        ? client.getOverlay(overlayKey, { signal }).catch(() => null)
        : Promise.resolve(null)
    const diffRequest = client.getOverlayGraphDiff(
      overlayKey,
      {
        include_working: true,
        diff_only: overlayDiffOnly.value,
        ...(entityId.value !== '' ? { center_entity_id: entityId.value } : {}),
      },
      { signal },
    )
    const catalogRequest = loadCatalogRegistry(signal)
    const [meta, diff, catalog] = await Promise.all([metaRequest, diffRequest, catalogRequest])
    if (token !== overlayLoadToken) return
    catalogRegistry.value = catalog.ok ? catalog.registry : {}
    if (meta) {
      overlayMeta.value = meta
    } else if (overlayState.activeOverlay && overlayState.activeOverlay.overlay_id === overlayKey) {
      overlayMeta.value = overlayState.activeOverlay
    }
    applyOverlayGraphDiff(diff)
    const selectedKey = selectedOverlayEntityId.value
    if (selectedKey !== '' && !overlayNodeDiff.value[selectedKey]?.ownerSpacePath) {
      void hydrateOverlayNodeOwner(selectedKey)
    }
  } catch (caught) {
    if (token !== overlayLoadToken || isAbortError(caught)) return
    overlayError.value = '加载描图纸叠影失败，请稍后重试'
  } finally {
    if (token === overlayLoadToken) overlayLoading.value = false
  }
}

function handleOverlayDiffOnlyToggle(value: boolean): void {
  if (overlayDiffOnly.value === value) return
  overlayDiffOnly.value = value
  void loadOverlayGraph()
}

function handleOverlayFocusEntity(targetId: string): void {
  const key = targetId.trim()
  if (key === '' || !overlayLayout.value) return
  if (overlayLayout.value.nodes[key]) {
    selectedId.value = key
    return
  }
  const found = Object.values(overlayLayout.value.nodes).find(
    (node) => (node.entityId ?? node.id) === key,
  )
  if (found) selectedId.value = found.id
}

function handleCreateOverlayInOwnerSpace(): void {
  const owner = selectedOverlayOwnerSpace.value
  if (owner === '') return
  openCreateOverlayModal(owner)
}

function emitOverlayGraphAction(action: string): void {
  pendingGraphAction.value = action
  const detail = {
    overlayId: activeOverlayId.value,
    action,
    entityId: selectedOverlayEntityId.value,
    ownerSpacePath: selectedOverlayOwnerSpace.value || undefined,
  }
  if (typeof window !== 'undefined' && typeof window.dispatchEvent === 'function') {
    window.dispatchEvent(new CustomEvent('erya:overlay-graph-action', { detail }))
  }
}

function scheduleSpaceLiveSync(spacePath: string): void {
  if (silentSyncInFlight) {
    silentSyncQueuedSpace = spacePath
    return
  }
  if (spaceSyncTimer !== null) {
    // Throttle instead of trailing-debounce: keep the pending timer so rapid
    // MCP mutations stream progressively onto the canvas instead of waiting
    // until the entire burst finishes.
    return
  }
  spaceSyncTimer = setTimeout(() => {
    spaceSyncTimer = null
    if (entityId.value !== '' || activeSpacePath.value !== spacePath) return
    void loadSpaceGraph(spacePath, { silent: true })
  }, 120)
}

function eventAffectsSpace(event: Record<string, unknown>, spacePath: string): boolean {
  const evSpace = typeof event.space_path === 'string' ? event.space_path.trim() : ''
  if (evSpace === spacePath) return true
  if (spacePath === '/' && evSpace.startsWith('/')) return true
  if (evSpace !== '' && evSpace.startsWith(`${spacePath}/`)) return true
  const rawType = typeof event.type === 'string' ? event.type.toLowerCase() : ''
  return evSpace === '' && (rawType.includes('entity') || rawType.includes('space') || rawType.includes('link'))
}

function handleBroadcast(message: EryaBroadcast): void {
  applyPendingBroadcast(message)
  const spacePath = activeSpacePath.value
  if (spacePath && entityId.value === '') {
    const event = message.record?.event as unknown as Record<string, unknown> | undefined
    if (event && eventAffectsSpace(event, spacePath)) {
      scheduleSpaceLiveSync(spacePath)
    }
  }
  if (!message.delegationCompleted) return
  void revalidateDelegated(delegationEventTaskId(message))
}

function startExplore(): void {
  const id = entityInput.value.trim()
  if (id === '') return
  void router.push(`/graph/${encodeURIComponent(id)}`)
}

function zoomIn(): void {
  canvasRef.value?.zoomBy(1.2)
}

function zoomOut(): void {
  canvasRef.value?.zoomBy(1 / 1.2)
}

function fitToGraph(): void {
  canvasRef.value?.fitToGraph()
}

watch(
  [entityId, activeSpacePath, activeOverlayId],
  ([id, spacePath, overlayKey]) => {
    if (overlayKey !== '') {
      void loadOverlayGraph()
      return
    }
    resetOverlayGraphState()
    if (id !== '') {
      void loadGraph(id)
      return
    }
    if (spacePath !== '') {
      selectedSpaceFilter.value = spacePath
      void loadSpaceGraph(spacePath)
      return
    }
    resetTransientState()
    loading.value = false
  },
  { immediate: true },
)

watch(currentSessionKey, (key) => {
  if (key === lastSessionKey) return
  lastSessionKey = key
  resetTransientState()
  if (activeOverlayId.value !== '') {
    void loadOverlayGraph()
  } else if (entityId.value !== '') {
    void loadGraph(entityId.value)
  } else if (activeSpacePath.value !== '') {
    void loadSpaceGraph(activeSpacePath.value)
  }
})

watch(selectedId, (id) => {
  if (overlayMode.value) return
  if (!id || !layout.value) return
  const node = layout.value.nodes[id]
  if (!node || node.kind !== 'entity' || node.opaque) return
  const key = node.entityId ?? node.id
  if (
    !entityMetaById.value[key]?.name &&
    !metadataPending.has(`${key}|${loadToken}|${currentSessionKey.value}`)
  ) {
    void enrichEntityMetadata(key)
  }
  // Best-effort resolve names for up to 8 direct relation peers without human-readable labels.
  const peers = new Set<string>()
  for (const rel of incidentRelations.value) {
    const peer =
      rel.fromEntity === key ? rel.toEntity : rel.toEntity === key ? rel.fromEntity : undefined
    if (!peer || peer === key || peer.startsWith('opaque:')) continue
    if (entityNamesById.value[peer]) continue
    peers.add(peer)
    if (peers.size >= 8) break
  }
  for (const peer of peers) {
    if (!metadataPending.has(`${peer}|${loadToken}|${currentSessionKey.value}`)) {
      void enrichEntityMetadata(peer)
    }
  }
})

watch(selectedOverlayEntityId, (entityKey) => {
  if (!overlayMode.value || entityKey === '') return
  if (!overlayNodeDiff.value[entityKey]?.ownerSpacePath) {
    void hydrateOverlayNodeOwner(entityKey)
  }
})

watch(hops, () => {
  if (!preview.value || !layout.value) return
  const rootId = preview.value.root_entity_id || layout.value.rootId
  const viewerSpace = viewerSpaceFor(preview.value, rootId)
  if (!viewerSpace) {
    ownerResolutionError.value = '无法确认实体所属目录，暂时无法确定推演范围；请重试加载以解析所属目录'
    return
  }
  ownerResolutionError.value = ''
  void executeEval(buildEvalRequest(rootId, viewerSpace))
})

onMounted(() => {
  unsubscribeBroadcast = onEryaBroadcast(handleBroadcast)
  if (!entityId.value && sessionState.authenticated && !navSpaces.value) {
    void refreshNavCatalog()
  }
})

watch(activeSpacePath, (path) => {
  if (hasShellSidebar && path) {
    setSelectedSpacePath(path)
  }
})

watch(
  () => [sessionState.authenticated, sessionState.generation] as const,
  ([authed]) => {
    if (authed && !entityId.value && !navSpaces.value) {
      void refreshNavCatalog()
    }
  },
)

onBeforeUnmount(() => {
  cancelSettleAnimation()
  if (spaceSyncTimer !== null) {
    clearTimeout(spaceSyncTimer)
    spaceSyncTimer = null
  }
  preDragLayout = null
  loadToken += 1
  evalRun += 1
  revalidateRun += 1
  loadController?.abort()
  overlayController?.abort()
  evalController?.abort()
  revalidateController?.abort()
  metadataController?.abort()
  expandController?.abort()
  mutationController?.abort()
  metadataPending.clear()
  unsubscribeBroadcast?.()
})
</script>

<template>
  <div class="kg-view" data-testid="knowledge-graph-view">
    <header class="kg-view__header">
      <div class="kg-view__heading">
        <h1 class="kg-view__title workspace-placeholder__title">关联图谱</h1>
        <p class="kg-view__subtitle workspace-placeholder__description">
          探索实体关系、跨目录引用与证据链；点击 <strong>+</strong> 增量展开，<strong>−</strong> 递归收起。
        </p>
      </div>

      <div v-if="hasGraph" class="kg-view__toolbar" data-testid="graph-toolbar">
        <div class="kg-view__tool-group" role="group" aria-label="缩放与布局">
          <button type="button" class="kg-view__tool-btn" data-testid="zoom-out" aria-label="缩小" @click="zoomOut">
            －
          </button>
          <button type="button" class="kg-view__tool-btn" data-testid="zoom-in" aria-label="放大" @click="zoomIn">
            ＋
          </button>
          <button type="button" class="kg-view__tool-btn" data-testid="fit-graph" @click="fitToGraph">
            ⊞ 适应全图
          </button>
          <button
            type="button"
            class="kg-view__tool-btn"
            data-testid="reset-layout"
            :disabled="graphStale || operationBusy"
            @click="resetLayout"
          >
            ↺ 恢复初始布局
          </button>
        </div>

        <div class="kg-view__tool-group">
          <label class="kg-view__field">
            <span>状态筛选</span>
            <select v-model="statusFilter" class="kg-view__select" data-testid="status-filter">
              <option value="all">全部</option>
              <option value="active">已生效</option>
              <option value="pending">待确认</option>
              <option value="disconnected">已断开</option>
            </select>
          </label>
          <label class="kg-view__field">
            <span>探索跳数</span>
            <select v-model.number="hops" class="kg-view__select" data-testid="hops-select">
              <option v-for="option in HOP_OPTIONS" :key="option" :value="option">
                {{ option }} 跳
              </option>
            </select>
          </label>
        </div>

        <div class="kg-view__tool-group">
          <button
            v-if="!overlayMode"
            type="button"
            class="kg-view__tool-btn"
            :class="{ 'is-active': showPendingOverlay }"
            data-testid="toggle-pending-overlay"
            :aria-pressed="showPendingOverlay"
            @click="showPendingOverlay = !showPendingOverlay"
          >
            {{ showPendingOverlay ? '✓' : '○' }} 叠加待审变更 ({{ pendingOverlayCount }})
          </button>
          <span class="kg-view__budget" data-testid="budget-readout">预算：{{ budgetLabel }}</span>
          <span v-if="evalBusy" class="kg-view__eval-busy" data-testid="eval-busy">推演中…</span>
          <button
            type="button"
            class="kg-view__tool-btn"
            data-testid="legend-toggle"
            :aria-expanded="legendOpen"
            @click="legendOpen = !legendOpen"
          >
            ⓘ 图元说明
          </button>
        </div>
      </div>
    </header>

    <div v-if="!entityId && !activeSpacePath && !activeOverlayId" class="kg-view__empty-layout">
      <DirectoryNavSidebar
        v-if="!hasShellSidebar"
        mode="graph"
        title="目录包足迹"
        subtitle="PACKAGES"
        :spaces="navSpaces"
        :entity-registry="navEntityRegistry"
        :active-entity-id="entityId"
        :selected-space-filter="selectedSpaceFilter"
        :loading="navCatalogLoading"
        @select-space="handleSelectNavSpace"
        @select-entity="handleSelectNavEntity"
        @refresh-catalog="refreshNavCatalog"
      />
      <div class="kg-view__empty" data-testid="graph-empty-state">
      <p class="kg-view__empty-title">选择词条实体开始图谱探索</p>
      <p class="kg-view__empty-desc">
        输入实体 ID，或从左侧目录树 / 词条百科页面进入关联图谱。画布将按需增量展开，已有节点坐标保持冻结。
      </p>
      <form class="kg-view__explore-form" @submit.prevent="startExplore">
        <input
          v-model="entityInput"
          class="kg-view__input"
          data-testid="entity-id-input"
          type="text"
          placeholder="输入实体 ID，例如 ent:zhangsan"
          aria-label="实体 ID"
        />
        <button type="submit" class="kg-view__tool-btn" data-testid="start-explore">开始探索</button>
      </form>
      </div>
    </div>

    <template v-else>
      <div class="kg-view__alerts">
        <div v-if="conflict" class="kg-view__alert kg-view__alert--error" data-testid="conflict-banner">
          <span>数据快照已过期（SNAPSHOT_CONFLICT），请重新加载图谱后再继续。</span>
          <button type="button" class="kg-view__alert-btn" data-testid="reload-graph" @click="loadGraph(entityId)">
            重新加载
          </button>
        </div>
        <div v-if="error" class="kg-view__alert kg-view__alert--error" data-testid="graph-error">
          <span>{{ error }}</span>
          <button type="button" class="kg-view__alert-btn" @click="loadGraph(entityId)">重试</button>
        </div>
        <div
          v-if="graphStale"
          class="kg-view__alert kg-view__alert--warning"
          data-testid="graph-stale-banner"
        >
          <span>{{ staleMessage }}</span>
          <button
            type="button"
            class="kg-view__alert-btn"
            data-testid="reload-stale-graph"
            @click="loadGraph(entityId)"
          >
            重新加载图谱
          </button>
        </div>
        <div
          v-if="ownerResolutionError"
          class="kg-view__alert kg-view__alert--error"
          data-testid="owner-resolution-error"
        >
          <span>{{ ownerResolutionError }}</span>
          <button
            type="button"
            class="kg-view__alert-btn"
            data-testid="retry-owner-resolution"
            @click="loadGraph(entityId)"
          >
            重试解析所属目录
          </button>
        </div>
        <div
          v-if="isBudgetExceeded"
          class="kg-view__alert kg-view__alert--warning"
          data-testid="budget-exceeded-banner"
        >
          <span>
            结果不完整：推演预算已耗尽（INCOMPLETE_BUDGET_EXCEEDED），下方推演结果仅包含已读取范围内的事实；画布为独立的探索预览。
          </span>
          <button type="button" class="kg-view__alert-btn" data-testid="retry-eval" @click="retryEval">
            重试推演
          </button>
        </div>
        <div v-if="evalError" class="kg-view__alert kg-view__alert--error" data-testid="eval-error">
          <span>{{ evalError }}</span>
          <button type="button" class="kg-view__alert-btn" @click="retryEval">重试推演</button>
        </div>
        <div
          v-if="isDelegated"
          class="kg-view__alert kg-view__alert--info"
          data-testid="delegated-banner"
        >
          <span>
            后台深度推演进行中（DELEGATED_TO_NIB）
            <template v-if="evalResult?.delegation_task_id">
              · 任务 {{ evalResult.delegation_task_id }}
            </template>
          </span>
          <span v-if="revalidating" data-testid="revalidating">正在校验后台结果…</span>
        </div>
        <div
          v-if="revalidationMessage"
          class="kg-view__alert"
          :class="
            revalidationNeedsRetry || delegationAdapterMissing
              ? 'kg-view__alert--warning'
              : 'kg-view__alert--success'
          "
          data-testid="revalidation-message"
        >
          <span>{{ revalidationMessage }}</span>
          <button
            v-if="revalidationNeedsRetry"
            type="button"
            class="kg-view__alert-btn"
            data-testid="revalidate-retry"
            @click="retryEval"
          >
            重新计算
          </button>
        </div>
      </div>

      <div v-if="legendOpen && hasGraph" class="kg-view__legend">
        <GraphLegendBar v-model:hidden-kinds="hiddenKinds" @close="legendOpen = false" />
      </div>

      <section
        v-if="entityId"
        class="kg-view__eval"
        data-testid="eval-result-panel"
        aria-label="推演结果"
      >
        <div class="kg-view__eval-head">
          <span class="kg-view__eval-title">推演结果</span>
          <span
            v-if="evalResult"
            class="kg-view__eval-status"
            data-testid="eval-result-status"
          >
            {{ evalStatus }}
          </span>
          <span v-else-if="evalBusy" class="kg-view__eval-status" data-testid="eval-busy">
            推演中…
          </span>
        </div>
        <div v-if="evalResult" class="kg-view__eval-meta" data-testid="eval-result-scope">
          <span>
            范围 {{ evalResult.manifest?.scope_mode }} · 生效跳数
            {{ evalResult.manifest?.expand_hops }} · 请求跳数
            {{ evalResult.manifest?.budget?.max_hops ?? lastEvalRequest?.budget?.max_hops ?? '默认' }}
          </span>
          <span v-if="evalValidatedReplay" data-testid="eval-result-replay-usage">
            校验回放结果（事实 {{ evalResult.snapshot?.ordered_facts?.length ?? 0 }}；不继承初次推演用量与截断信息）
          </span>
          <span v-else data-testid="eval-result-usage">
            事实 {{ evalResult.snapshot?.ordered_facts?.length ?? 0 }} · 读取
            {{ evalResult.usage?.facts_loaded ?? 0 }} · 实体
            {{ evalResult.usage?.entities_visited ?? 0 }}
          </span>
          <span
            v-if="!evalValidatedReplay && evalResult.usage?.truncated"
            data-testid="eval-result-truncated"
          >
            预算截断：{{ evalResult.usage?.truncation_reason || '已截断' }}
          </span>
          <span v-if="!evalResult.publishable" data-testid="eval-result-unpublishable">
            非完整结果（不可发布）
          </span>
        </div>
        <ul
          v-if="evalResult?.snapshot?.ordered_facts?.length"
          class="kg-view__eval-facts"
          data-testid="eval-result-facts"
        >
          <li
            v-for="fact in evalResult.snapshot.ordered_facts"
            :key="fact.fact_key"
            data-testid="eval-result-fact"
          >
            <span class="kg-view__eval-fact-pred">{{ fact.predicate }}({{ (fact.args ?? []).join(', ') }})</span>
            <span class="kg-view__eval-fact-status">{{ fact.status }}</span>
          </li>
        </ul>
        <p
          v-else-if="evalResult && !evalResult.snapshot"
          class="kg-view__eval-empty"
          data-testid="eval-result-missing-snapshot"
        >
          推演结果未包含可展示的快照（缺少 snapshot）。
        </p>
        <p
          v-else-if="evalResult"
          class="kg-view__eval-empty"
          data-testid="eval-result-empty"
        >
          当前推演范围内暂无事实。
        </p>
        <p v-else-if="evalBusy" class="kg-view__eval-empty">推演进行中…</p>
        <p v-else class="kg-view__eval-empty">尚未获得推演结果。</p>
      </section>

      <div class="kg-view__body" :style="bodyStyle">
        <DirectoryNavSidebar
          v-if="!hasShellSidebar"
          mode="graph"
          title="目录包足迹"
          subtitle="PACKAGES"
          :spaces="navSpaces"
          :entity-registry="navEntityRegistry"
          :active-entity-id="entityId"
          :selected-space-filter="selectedSpaceFilter"
          :loading="navCatalogLoading"
          @select-space="handleSelectNavSpace"
          @select-entity="handleSelectNavEntity"
          @refresh-catalog="refreshNavCatalog"
        />
        <main class="kg-view__canvas" :class="{ 'kg-view__canvas--overlay': overlayMode }">
          <OverlayGraphToolbar
            v-if="overlayMode"
            :overlay="overlayMeta"
            :selected-node-id="selectedId"
            :pending-graph-action="pendingGraphAction"
            @focus-entity="handleOverlayFocusEntity"
            @reload-graph-diff="loadOverlayGraph"
          />
          <div
            v-if="overlayMode && selectedOverlayNode"
            class="kg-view__overlay-card"
            data-testid="overlay-node-card"
          >
            <div class="kg-view__overlay-card-head">
              <strong>{{ selectedOverlayNode.label || selectedOverlayEntityId }}</strong>
              <span class="kg-view__overlay-state" :data-overlay-state="selectedOverlayState">
                {{ selectedOverlayStateLabel }}
              </span>
            </div>
            <p
              v-if="(selectedOverlayNodeDiff?.commentCount ?? 0) > 0"
              class="kg-view__overlay-comments"
              data-testid="overlay-card-comments"
            >
              💬 {{ selectedOverlayNodeDiff?.commentCount }} 条未解决留言
            </p>
            <p
              v-if="selectedOverlayIsExternal"
              class="kg-view__overlay-owner"
              data-testid="overlay-external-owner"
            >
              归属 {{ selectedOverlayOwnerSpace }}（只读参照）
            </p>
            <div
              v-if="!selectedOverlayOwnerResolving"
              class="kg-view__overlay-card-actions"
            >
              <template v-if="!selectedOverlayIsExternal">
                <a
                  class="kg-view__overlay-btn"
                  data-testid="overlay-edit-wiki"
                  :href="overlayEditWikiHref"
                >
                  在描图中编辑词条 →
                </a>
                <button
                  type="button"
                  class="kg-view__overlay-btn"
                  data-testid="overlay-toggle-edge"
                  @click="emitOverlayGraphAction('retract-edge')"
                >
                  撤回/恢复关联边
                </button>
              </template>
              <template v-else>
                <button
                  type="button"
                  class="kg-view__overlay-btn"
                  data-testid="overlay-propose-peer-link"
                  @click="emitOverlayGraphAction('ItemPeerLinkPropose')"
                >
                  拉跨目录关联边
                </button>
                <button
                  type="button"
                  class="kg-view__overlay-btn"
                  data-testid="overlay-create-in-owner-space"
                  @click="handleCreateOverlayInOwnerSpace"
                >
                  在目标目录新建关联描图纸
                </button>
              </template>
            </div>
          </div>
          <div v-if="!overlayMode && activeSpacePath && !entityId" class="kg-view__preview-label" data-testid="space-graph-scope-label">
            目录全图：{{ activeSpacePath }}（{{ preview?.nodes.length ?? 0 }} 实体 · {{ preview?.edges.length ?? 0 }} 关系 · 实时同步）
          </div>
          <div v-else-if="!overlayMode && hasGraph" class="kg-view__preview-label" data-testid="preview-scope-label">
            探索预览（独立于上方推演结果）
          </div>
          <div
            v-if="overlayMode && overlayLoading && !overlayLayout"
            class="kg-view__state"
            data-testid="overlay-graph-loading"
          >
            正在加载描图纸叠影…
          </div>
          <div
            v-else-if="overlayMode && overlayError && !overlayLayout"
            class="kg-view__state"
            data-testid="overlay-graph-error"
          >
            {{ overlayError }}
          </div>
          <div v-else-if="!overlayMode && loading && !layout" class="kg-view__state" data-testid="graph-loading">
            正在加载图谱…
          </div>
          <div v-else-if="!overlayMode && !layout && error" class="kg-view__state">
            图谱加载失败
          </div>
          <div
            v-else-if="!overlayMode && activeSpacePath && !entityId && !layout"
            class="kg-view__state"
            data-testid="space-graph-empty"
          >
            目录 {{ activeSpacePath }} 暂无实体，新录入的实体与关系将自动实时显示
          </div>
          <GraphCanvas
            v-else-if="canvasLayout"
            ref="canvasRef"
            :layout="canvasLayout"
            :selected-id="selectedId"
            :status-filter="statusFilter"
            :hidden-kinds="hiddenKinds"
            :node-meta-by-id="nodeMetaById"
            :overlay-mode="overlayMode"
            :overlay-id="activeOverlayId"
            :overlay-version="overlayMeta?.current_rev ?? 0"
            :overlay-diff-only="overlayDiffOnly"
            :overlay-node-diff="overlayNodeDiff"
            :overlay-edge-diff="overlayEdgeDiff"
            :overlay-summary="overlaySummary"
            :overlay-truncated="overlayTruncated"
            :overlay-total-changed-entities="overlayTotalChangedEntities"
            :overlay-folded-super-node="overlayFoldedSuperNode"
            @select="handleSelect"
            @expand="handleExpand"
            @collapse="handleCollapse"
            @drag-node="handleDragNode"
            @drag-end="handleDragEnd"
            @toggle-diff-only="handleOverlayDiffOnlyToggle"
          />
        </main>

        <div
          v-if="overlayMode"
          class="kg-view__overlay-drawer"
          data-testid="overlay-drawer-slot"
          style="width: 390px"
        >
          <OverlayControlDrawer
            :overlay="overlayMeta"
            :selected-node-id="selectedId"
            :pending-graph-action="pendingGraphAction"
            @focus-entity="handleOverlayFocusEntity"
            @reload-graph-diff="loadOverlayGraph"
          />
        </div>
        <div v-else class="kg-view__inspector" data-testid="inspector-pane">
          <GraphInspectorPane
            :node="selectedNode"
            :related-nodes="relatedNodes"
            :incident-relations="incidentRelations"
            :entity-meta="selectedEntityMeta"
            :entity-names-by-id="entityNamesById"
            :pending-overlay="selectedPendingOverlay"
            :root-entity-id="entityId"
            :api="apiClient"
            :media-api="props.mediaApi"
            :can-govern="props.canGovern"
            :busy="operationBusy"
            :stale="graphStale"
            :message="reviewMessage"
            :error="reviewError"
            @review-link="handleReviewLink"
            @revoke-link="handleRevokeLink"
            @close="selectedId = null"
          />
        </div>
      </div>
    </template>
  </div>
</template>

<style scoped>
.kg-view {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
  background: var(--erya-bg-void, #0f1114);
  color: var(--erya-text-primary, #e6e9ed);
}

.kg-view__header {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-end;
  justify-content: space-between;
  gap: 10px 20px;
  padding: 14px 20px 12px;
  border-bottom: 1px solid var(--erya-border-subtle, #2a2f36);
  background: var(--erya-bg-surface, #171a1f);
}

.kg-view__heading {
  min-width: 220px;
}

.kg-view__title {
  margin: 0;
  font-family: var(--erya-font-display, sans-serif);
  font-size: 20px;
  letter-spacing: 0.06em;
  color: var(--erya-text-primary, #e6e9ed);
}

.kg-view__subtitle {
  margin: 4px 0 0;
  color: var(--erya-text-muted, #7d858f);
  font-size: 12px;
}

.kg-view__toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 14px;
}

.kg-view__tool-group {
  display: flex;
  align-items: center;
  gap: 6px;
}

.kg-view__tool-btn {
  padding: 6px 10px;
  border: 1px solid var(--erya-border-strong, #3a414a);
  background: var(--erya-bg-elevated, #1d2127);
  color: var(--erya-text-primary, #e6e9ed);
  font-size: 12px;
  cursor: pointer;
  font-family: var(--erya-font-body, sans-serif);
}

.kg-view__tool-btn:hover {
  border-color: var(--erya-signal-ice, #7aa7c7);
  color: var(--erya-signal-ice, #7aa7c7);
}

.kg-view__field {
  display: flex;
  align-items: center;
  gap: 5px;
  font-size: 11px;
  color: var(--erya-text-muted, #7d858f);
}

.kg-view__select {
  border: 1px solid var(--erya-border-strong, #3a414a);
  background: var(--erya-bg-inset, #121519);
  color: var(--erya-text-primary, #e6e9ed);
  padding: 5px 7px;
  font-size: 12px;
}

.kg-view__budget {
  color: var(--erya-text-muted, #7d858f);
  font-size: 11px;
  font-family: var(--erya-font-mono, monospace);
}

.kg-view__eval-busy {
  color: var(--erya-signal-amber, #d6a84b);
  font-size: 11px;
}

.kg-view__empty-layout {
  display: flex;
  flex: 1;
  min-height: 0;
  overflow: hidden;
}

.kg-view__empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  flex: 1;
  gap: 10px;
  padding: 40px 20px;
  text-align: center;
}

.kg-view__empty-title {
  margin: 0;
  font-family: var(--erya-font-display, sans-serif);
  font-size: 18px;
  color: var(--erya-text-primary, #e6e9ed);
}

.kg-view__empty-desc {
  margin: 0;
  max-width: 520px;
  color: var(--erya-text-muted, #7d858f);
  line-height: 1.7;
  font-size: 13px;
}

.kg-view__explore-form {
  display: flex;
  gap: 8px;
  margin-top: 10px;
  width: min(520px, 100%);
}

.kg-view__input {
  flex: 1;
  border: 1px solid var(--erya-border-strong, #3a414a);
  background: var(--erya-bg-inset, #121519);
  color: var(--erya-text-primary, #e6e9ed);
  padding: 8px 10px;
  font-size: 13px;
}

.kg-view__alerts {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 0 20px;
}

.kg-view__alerts:not(:empty) {
  padding-top: 10px;
}

.kg-view__alert {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 12px;
  border: 1px solid var(--erya-border-strong, #3a414a);
  background: var(--erya-bg-surface, #171a1f);
  font-size: 12px;
  line-height: 1.5;
}

.kg-view__alert--error {
  border-color: var(--erya-signal-crimson, #d05a5a);
  color: var(--erya-signal-crimson, #d05a5a);
}

.kg-view__alert--warning {
  border-color: var(--erya-signal-amber, #d6a84b);
  color: var(--erya-signal-amber, #d6a84b);
}

.kg-view__alert--info {
  border-color: var(--erya-signal-ice, #7aa7c7);
  color: var(--erya-signal-ice, #7aa7c7);
}

.kg-view__alert--success {
  border-color: var(--erya-signal-sage, #7fb08a);
  color: var(--erya-signal-sage, #7fb08a);
}

.kg-view__alert-btn {
  padding: 4px 10px;
  border: 1px solid currentColor;
  background: transparent;
  color: inherit;
  cursor: pointer;
  font-size: 11px;
}

.kg-view__legend {
  padding: 10px 20px 0;
}

.kg-view__eval {
  margin: 10px 20px 0;
  padding: 8px 12px;
  border: 1px solid var(--erya-border-subtle, #2a2f36);
  background: var(--erya-bg-surface, #171a1f);
  font-size: 12px;
}

.kg-view__eval-head {
  display: flex;
  align-items: center;
  gap: 8px;
}

.kg-view__eval-title {
  font-family: var(--erya-font-display, sans-serif);
  color: var(--erya-signal-ice, #7aa7c7);
  letter-spacing: 0.04em;
}

.kg-view__eval-status {
  font-family: var(--erya-font-mono, monospace);
  color: var(--erya-text-muted, #7d858f);
}

.kg-view__eval-meta {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 14px;
  margin-top: 4px;
  color: var(--erya-text-muted, #7d858f);
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
}

.kg-view__eval-facts {
  list-style: none;
  margin: 6px 0 0;
  padding: 0;
  max-height: 120px;
  overflow: auto;
}

.kg-view__eval-facts li {
  display: flex;
  justify-content: space-between;
  gap: 10px;
  padding: 2px 0;
  border-top: 1px dashed var(--erya-border-subtle, #2a2f36);
}

.kg-view__eval-fact-pred {
  font-family: var(--erya-font-mono, monospace);
  color: var(--erya-text-primary, #e6e9ed);
}

.kg-view__eval-fact-status {
  color: var(--erya-signal-amber, #d6a84b);
}

.kg-view__eval-empty {
  margin: 6px 0 0;
  color: var(--erya-text-muted, #7d858f);
}

.kg-view__canvas {
  position: relative;
}

.kg-view__preview-label {
  position: absolute;
  top: 8px;
  left: 10px;
  z-index: 2;
  padding: 2px 8px;
  border: 1px solid var(--erya-border-subtle, #2a2f36);
  background: rgba(15, 17, 20, 0.82);
  color: var(--erya-text-muted, #7d858f);
  font-size: 11px;
  pointer-events: none;
}

.kg-view__body {
  display: flex;
  flex: 1;
  min-height: 0;
  padding: 10px 20px 16px;
  gap: 0;
}

.kg-view__canvas {
  flex: 1;
  min-width: 0;
  min-height: 420px;
  border: 1px solid var(--erya-border-subtle, #2a2f36);
  background: var(--erya-bg-void, #0f1114);
}

.kg-view__state {
  display: flex;
  align-items: center;
  justify-content: center;
  height: 100%;
  color: var(--erya-text-muted, #7d858f);
  font-size: 13px;
}

.kg-view__inspector {
  width: 356px;
  flex: none;
  min-height: 420px;
  max-height: 100%;
}

.kg-view__canvas--overlay {
  min-height: 0;
  border: none;
  background: #1b3348;
}

.kg-view__overlay-drawer {
  width: 390px;
  min-width: 0;
  min-height: 0;
  max-height: 100%;
  overflow: auto;
}

.kg-view__overlay-card {
  position: absolute;
  right: 16px;
  bottom: 16px;
  z-index: 20;
  width: 292px;
  padding: 10px 12px;
  background: rgba(21, 30, 44, 0.96);
  border: 1px solid var(--erya-border-strong, #2f3f57);
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.kg-view__overlay-card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.kg-view__overlay-state {
  padding: 1px 6px;
  border: 1px solid var(--erya-border-strong, #2f3f57);
  font-family: var(--erya-font-mono, monospace);
  font-size: 10px;
  color: var(--erya-text-secondary, #aab2bc);
}

.kg-view__overlay-owner {
  margin: 0;
  font-size: 11.5px;
  color: var(--erya-sig-ice-hi, #8db4d6);
}

.kg-view__overlay-comments {
  margin: 0;
  font-size: 11.5px;
  color: var(--erya-sig-amber-hi, #dfb564);
}

.kg-view__overlay-card-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.kg-view__overlay-btn {
  display: inline-flex;
  align-items: center;
  height: 24px;
  padding: 0 8px;
  background: var(--erya-bg-elevated, #1b2638);
  border: 1px solid var(--erya-border-strong, #2f3f57);
  color: var(--erya-text-primary, #c2ccd9);
  font-size: 11px;
  text-decoration: none;
  cursor: pointer;
}

.kg-view__overlay-btn:hover {
  border-color: var(--erya-sig-ice-hi, #8db4d6);
  color: #dce5f0;
}

@media (max-width: 980px) {
  .kg-view__body {
    flex-direction: column;
  }

  .kg-view__inspector {
    width: 100%;
    margin-top: 10px;
  }
}
</style>
