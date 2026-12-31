<script setup lang="ts">
import { computed, inject, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { routeLocationKey, routerKey } from 'vue-router'
import { setSharedCatalog } from '../stores/catalog'
import { onEryaBroadcast, type EryaBroadcast } from '../stores/telemetry'
import {
  ERYA_SHELL_SIDEBAR_KEY,
  setSelectedSpacePath,
  workspaceState,
} from '../stores/workspace'
import type { OverlayApi } from '../api/overlay'
import { HttpOverlayApi } from '../api/overlay'
import { loadSpaceOverlays, overlayState, routeOverlayId } from '../stores/overlay'
import SpaceSettingsPanel from '../components/space/SpaceSettingsPanel.vue'
import SpaceRulesPane from '../components/space/SpaceRulesPane.vue'
import SpaceOverlaysPane from '../components/space/SpaceOverlaysPane.vue'
import EntityExplorerTable from '../components/space/EntityExplorerTable.vue'
import SpaceObjectKindFilter, {
  type ObjectKindFilterValue,
} from '../components/space/SpaceObjectKindFilter.vue'
import MovePreviewPane, { type MoveOutcome } from '../components/space/MovePreviewPane.vue'
import MemberPermissionsPane from '../components/space/MemberPermissionsPane.vue'
import ArchiveConfirmPane, {
  type ArchiveConfirmTarget,
  type ArchiveImpact,
} from '../components/space/ArchiveConfirmPane.vue'
import ArchiveBinPane from '../components/space/ArchiveBinPane.vue'
import RestorePreviewPane from '../components/space/RestorePreviewPane.vue'
import type { MemberPermissionRow, AgentPermissionRow } from '../components/space/spaceTypes'
import {
  HttpSpaceApi,
  archiveRowKey,
  maskHasGovern,
  normalizeErrorMessage,
  type ArchiveKind,
  type ArchivedCatalogItem,
  type ExplorerClaim,
  type ExplorerEntity,
  type MoveEntityReq,
  type RestoreArchivedReq,
  type SpaceExplorerApi,
} from '../api/spaceApi'
import type {
  CatalogResp,
  CatalogSpaceNode,
  SpaceQueryRequest,
  WikiApi,
} from '../api/wiki'
import { sessionState } from '../api/session'

type CenterTab = 'entities' | 'claims' | 'rules' | 'overlays' | 'humans' | 'agents' | 'settings'
type InspectorNotice = string

const props = withDefaults(
  defineProps<{
    api?: SpaceExplorerApi
    settingsApi?: WikiApi
    initialSpacePath?: string
  }>(),
  { initialSpacePath: '/' },
)

const catalog = ref<CatalogResp | null>(null)
const catalogLoading = ref(false)
const catalogError = ref('')
const hasShellSidebar = inject(ERYA_SHELL_SIDEBAR_KEY, false)
const injectedRouter = inject(routerKey, null)
const injectedRoute = inject(routeLocationKey, null)

function applyRouteFocusQuery(): void {
  if (!injectedRoute) return
  const rawSpace = injectedRoute.query?.space
  const qSpace = typeof rawSpace === 'string' ? rawSpace.trim() : ''
  const rawEntity = injectedRoute.query?.entity
  const qEntity = typeof rawEntity === 'string' ? rawEntity.trim() : ''
  if (qSpace && qSpace.startsWith('/')) {
    activeSpacePath.value = qSpace
    if (hasShellSidebar) setSelectedSpacePath(qSpace)
    archiveView.value = false
  }
  if (qEntity) {
    activeTab.value = 'entities'
    selectedObjectKind.value = 'all'
    archiveView.value = false
    selectedIds.value = [qEntity]
    void nextTick(() => {
      const row = document.querySelector(`[data-testid="entity-row-${CSS.escape(qEntity)}"]`)
      if (row && typeof (row as HTMLElement).scrollIntoView === 'function') {
        ;(row as HTMLElement).scrollIntoView({ block: 'center' })
      }
    })
  }
}

function openEntityWiki(entityId: string): void {
  if (!entityId) return
  if (injectedRouter) {
    const overlayId = injectedRoute ? routeOverlayId(injectedRoute.query) : null
    void injectedRouter.push({
      name: 'wiki',
      params: { entityId },
      query: overlayId ? { overlay: overlayId } : {},
    })
  }
}
const activeSpacePath = ref(
  hasShellSidebar ? workspaceState.selectedSpacePath : props.initialSpacePath || '/',
)
const activeTab = ref<CenterTab>('entities')
const activeOverlayCount = computed(() => {
  let count = 0
  for (const item of overlayState.spaceOverlays) {
    const status = typeof item.status === 'string' ? item.status.toUpperCase() : ''
    if (status === 'DRAFT' || status === 'PENDING_REVIEW') count += 1
  }
  return count
})
const selectedObjectKind = ref<ObjectKindFilterValue>('all')
const notice = ref<InspectorNotice>('')

const selectedIds = ref<string[]>([])
const lastSelectedIndex = ref(-1)
const clipboard = ref<{ ids: string[]; fromSpacePath: string } | null>(null)
const dragPayload = ref<{ ids: string[]; fromSpacePath: string } | null>(null)
const dragHoverSpace = ref<string | null>(null)
const dragHoverBin = ref(false)

interface MoveBatchState {
  entityIds: string[]
  fromSpacePath: string
  toSpacePath: string
  succeeded: string[]
  failed: Array<{ entityId: string; reason: string }>
  progress: { done: number; total: number; currentId?: string } | null
  running: boolean
}

const movePreview = ref<{ entityIds: string[]; fromSpacePath: string; toSpacePath: string } | null>(null)
const moveBatch = ref<MoveBatchState | null>(null)
const moving = computed(() => moveBatch.value?.running === true)

const archiveConfirm = ref<ArchiveConfirmTarget | null>(null)
const archiveImpact = ref<ArchiveImpact>({ spaces: 0, entities: 0, claims: 0, links: 0 })
const archiveImpactLoading = ref(false)
const archiveImpactIncomplete = ref(false)
const archiveError = ref('')
const archiving = ref(false)

const archiveView = ref(false)
const binTab = ref<ArchiveKind>('ALL')
const binQuery = ref('')
const binItems = ref<ArchivedCatalogItem[]>([])
const binLoading = ref(false)
const binError = ref('')
const binSelectedKeys = ref<string[]>([])
const lastBinIndex = ref(-1)
const archiveCount = ref(0)
const archiveCountCapped = ref(false)
const restoreTarget = ref<ArchivedCatalogItem | null>(null)
const restoreBusy = ref(false)
const restoreError = ref<{ code?: string; message?: string } | null>(null)
const pathConflict = ref(false)

interface RestorePlan {
  key: string
  mode: 'original' | 'redirect' | 'with-parents'
  targetSpacePath: string
  restoreLocalClaims: boolean
  canConfirm: boolean
  request: RestoreArchivedReq | null
}

interface MultiRestorePlan {
  key: string
  item: ArchivedCatalogItem
  request: RestoreArchivedReq | null
  canConfirm: boolean
  reason: string
}

const restorePlan = ref<RestorePlan | null>(null)
const multiRestorePlans = ref<MultiRestorePlan[] | null>(null)
const multiRestoreBusy = ref(false)
const multiRestoreOutcome = ref('')

const claims = ref<ExplorerClaim[]>([])
const claimsLoading = ref(false)
const claimsError = ref('')
const claimOffset = ref(0)
const claimPageSize = 20
const claimNextOffset = ref<number | null>(null)
const claimHasMore = ref(false)

let fallbackApi: SpaceExplorerApi | null = null
function api(): SpaceExplorerApi {
  if (props.api) return props.api
  if (!fallbackApi) fallbackApi = new HttpSpaceApi()
  return fallbackApi
}

const injectedOverlayApi = inject<OverlayApi | null>('overlayApi', null)
let fallbackOverlayApi: OverlayApi | null = null
function overlayApi(): OverlayApi {
  if (injectedOverlayApi) return injectedOverlayApi
  if (!fallbackOverlayApi) fallbackOverlayApi = new HttpOverlayApi()
  return fallbackOverlayApi
}

function refreshOverlayStore(): void {
  if (!injectedOverlayApi) return
  const spacePath = activeSpacePath.value.trim()
  if (!spacePath) return
  void loadSpaceOverlays(spacePath, overlayApi())
}

let viewEpoch = 0
let catalogSeq = 0
let catalogAbort: AbortController | null = null
let claimsSeq = 0
let claimsAbort: AbortController | null = null
let binSeq = 0
let binAbort: AbortController | null = null
let archiveCountSeq = 0
let archiveCountAbort: AbortController | null = null
let impactSeq = 0
let impactAbort: AbortController | null = null

function abortAllRequests(): void {
  catalogAbort?.abort()
  catalogAbort = null
  claimsAbort?.abort()
  claimsAbort = null
  binAbort?.abort()
  binAbort = null
  archiveCountAbort?.abort()
  archiveCountAbort = null
  impactAbort?.abort()
  impactAbort = null
  catalogSeq += 1
  claimsSeq += 1
  binSeq += 1
  archiveCountSeq += 1
  impactSeq += 1
}

function isCurrentEpoch(epoch: number): boolean {
  return epoch === viewEpoch
}

const rawCatalog = computed<Record<string, any>>(
  () => ((catalog.value as any)?.catalog ?? {}) as Record<string, any>,
)

const allSpaces = computed<Record<string, CatalogSpaceNode>>(
  () => (rawCatalog.value.spaces ?? {}) as Record<string, CatalogSpaceNode>,
)

const activeSpaces = computed<Array<CatalogSpaceNode & { path: string }>>(() =>
  Object.keys(allSpaces.value)
    .filter((path) => isSpaceActive(path))
    .map((path) => ({ ...allSpaces.value[path], path }))
    .sort((a, b) => (a.path ?? '').localeCompare(b.path ?? '')),
)

const activeSpacePathsSet = computed(() => new Set(activeSpaces.value.map((space) => space.path)))

const currentSpaceNode = computed<CatalogSpaceNode | null>(
  () => allSpaces.value[activeSpacePath.value] ?? null,
)

const callerIdentity = computed(() => sessionState.identityId)
const callerPrincipalKind = computed(() => sessionState.principalKind)
const isHumanPrincipal = computed(() => {
  const kind = callerPrincipalKind.value.toUpperCase()
  return (kind === 'USER' || kind === 'HUMAN') && callerIdentity.value.trim() !== ''
})

const entities = computed<ExplorerEntity[]>(() => {
  const registry = (rawCatalog.value.entity_registry ?? {}) as Record<string, any>
  return Object.values(registry)
    .map((raw) => ({
      entity_id: String(raw.entity_id ?? raw.entityId ?? ''),
      name: String(raw.name ?? raw.display_name ?? raw.title ?? raw.entity_id ?? raw.entityId ?? ''),
      object_kind: String(raw.object_kind ?? raw.objectKind ?? 'entity'),
      visibility: String(raw.visibility ?? 'INTERNAL'),
      auto_accept_links: Boolean(raw.auto_accept_links ?? raw.autoAcceptLinks),
      owner_space_path: String(raw.owner_space_path ?? raw.ownerSpacePath ?? activeSpacePath.value),
    }))
    .filter((entity) => !entity.entity_id?.startsWith('__') && !(registry[entity.entity_id]?.archived === true))
    .filter((entity) => entity.owner_space_path === activeSpacePath.value)
    .sort((a, b) => a.entity_id.localeCompare(b.entity_id))
})

const defaultOverlayEntityId = computed(() => {
  const directoryIds = new Set(entities.value.map((entity) => entity.entity_id))
  const selected = selectedIds.value.find((id) => directoryIds.has(id))
  return selected ?? entities.value[0]?.entity_id ?? ''
})

const entityKindCounts = computed<Partial<Record<ObjectKindFilterValue, number>>>(() => {
  const counts: Record<ObjectKindFilterValue, number> = {
    all: entities.value.length,
    entity: 0,
    event: 0,
    type: 0,
    process_definition: 0,
    process_instance: 0,
  }
  for (const entity of entities.value) {
    const kind = (entity.object_kind || 'entity').toLowerCase() as ObjectKindFilterValue
    if (kind in counts && kind !== 'all') {
      counts[kind] += 1
    } else {
      counts.entity += 1
    }
  }
  return counts
})

const filteredEntities = computed<ExplorerEntity[]>(() => {
  if (selectedObjectKind.value === 'all') return entities.value
  return entities.value.filter(
    (entity) => (entity.object_kind || 'entity').toLowerCase() === selectedObjectKind.value,
  )
})

const allEntities = computed<ExplorerEntity[]>(() => {
  const registry = (rawCatalog.value.entity_registry ?? {}) as Record<string, any>
  return Object.values(registry)
    .map((raw) => ({
      entity_id: String(raw.entity_id ?? raw.entityId ?? ''),
      name: String(raw.name ?? raw.display_name ?? raw.title ?? raw.entity_id ?? raw.entityId ?? ''),
      visibility: String(raw.visibility ?? 'INTERNAL'),
      auto_accept_links: Boolean(raw.auto_accept_links ?? raw.autoAcceptLinks),
      owner_space_path: String(raw.owner_space_path ?? raw.ownerSpacePath ?? ''),
    }))
    .filter((entity) => entity.entity_id !== '' && !(registry[entity.entity_id]?.archived === true))
})

function ancestorPaths(path: string): string[] {
  if (!path || path === '/') return ['/']
  const parts = path.split('/').filter(Boolean)
  const result = ['/']
  let current = ''
  for (const part of parts) {
    current += `/${part}`
    result.push(current)
  }
  return result
}

function parentOf(path: string): string {
  if (!path || path === '/') return '/'
  const parts = path.split('/').filter(Boolean)
  parts.pop()
  return parts.length === 0 ? '/' : `/${parts.join('/')}`
}

function isSpaceActive(path: string): boolean {
  const node = allSpaces.value[path]
  if (!node || node.archived) return false
  return ancestorPaths(path).every((ancestor) => {
    if (ancestor === path) return true
    const ancestorNode = allSpaces.value[ancestor]
    return !ancestorNode?.archived
  })
}

function spaceDepth(path: string): number {
  return path === '/' ? 0 : path.split('/').filter(Boolean).length - 1
}

function directGrantFor(subject: string, path: string): number {
  const node = allSpaces.value[path]
  return Number(node?.user_grants?.[subject] ?? 0)
}

// Mirrors domain.resolveGrantAlongTree: OR grants from root to base, resetting
// the accumulated mask only when entering a non-root vault fence, before that
// node's own grants are applied. Package visibility never blocks inheritance.
function resolveGrantAlongTree(subject: string, basePath: string): number {
  if (!subject || !basePath) return 0
  const chain = ancestorPaths(basePath)
  let mask = 0
  for (const path of chain) {
    const node = allSpaces.value[path]
    if (!node) continue
    if (path !== '/' && node.vault_fence === true) mask = 0
    mask |= Number(node.user_grants?.[subject] ?? 0)
  }
  return mask
}

function canGovernSpace(path: string): boolean {
  if (!path || !isHumanPrincipal.value) return false
  return maskHasGovern(resolveGrantAlongTree(callerIdentity.value, path))
}

const governedSpacePaths = computed<string[]>(() =>
  Object.keys(allSpaces.value).filter((path) => canGovernSpace(path)),
)

const canGovernMoveFrom = computed(() =>
  movePane.value ? canGovernSpace(movePane.value.fromSpacePath) : false,
)
const canGovernMoveTo = computed(() =>
  movePane.value ? canGovernSpace(movePane.value.toSpacePath) : false,
)
const moveTargetSpace = computed<CatalogSpaceNode | null>(() =>
  movePane.value ? allSpaces.value[movePane.value.toSpacePath] ?? null : null,
)

const entitySpaceLookup = computed(() => {
  const map = new Map<string, string>()
  for (const entity of allEntities.value) {
    map.set(entity.entity_id, entity.owner_space_path ?? '')
  }
  return map
})

const moveRedaction = computed<{ count: number; incomplete: boolean }>(() => {
  const active = movePane.value
  if (!active) return { count: 0, incomplete: false }
  const moved = new Set(active.entityIds)
  let count = 0
  let incomplete = false
  const denied = (catalog.value as { denied_vault_fences?: string[] } | null)?.denied_vault_fences
  if (Array.isArray(denied) && denied.length > 0) incomplete = true
  for (const link of peerLinkList()) {
    if (isDisconnectedLink(link)) continue
    const { src, tgt } = endpointsOfLink(link)
    if (!moved.has(src) && !moved.has(tgt)) continue
    const srcSpace = src ? (moved.has(src) ? active.toSpacePath : entitySpaceLookup.value.get(src) ?? '') : ''
    const tgtSpace = tgt ? (moved.has(tgt) ? active.toSpacePath : entitySpaceLookup.value.get(tgt) ?? '') : ''
    if (!srcSpace || !tgtSpace) {
      incomplete = true
      continue
    }
    if (srcSpace === tgtSpace) continue
    count += 1
  }
  return { count, incomplete }
})
const moveCrossLinkCount = computed(() => moveRedaction.value.count)
const moveCrossLinkIncomplete = computed(() => moveRedaction.value.incomplete)

function visibilityLabel(value: string | undefined): string {
  switch ((value || 'INTERNAL').toUpperCase()) {
    case 'PUBLIC':
      return '公开'
    case 'PRIVATE':
      return '私有'
    default:
      return '内部'
  }
}

function agentModeLabel(mode: string | undefined): string {
  const normalized = (mode || '').toUpperCase()
  if (normalized === '') return '继承默认策略'
  if (normalized.includes('READ_ONLY')) return 'AI 只读受限'
  if (normalized.includes('DISABLED') || normalized === 'OFF' || normalized === 'NONE') return 'AI 已停用'
  if (normalized.includes('AUTO')) return 'AI 自动发布'
  return 'AI 修改需人工确认'
}

function isDisconnectedLink(link: any): boolean {
  const status = String(link?.status ?? link?.state ?? '').toUpperCase()
  return status === 'REVOKED' || status === 'WITHDRAWN' || status === 'ARCHIVED' || status === 'SUSPENDED' || status === 'TERMINATED'
}

function peerLinkList(): any[] {
  return Object.values((rawCatalog.value.peer_links ?? {}) as Record<string, any>)
}

function endpointsOfLink(link: any): { src: string; tgt: string } {
  return {
    src: String(link?.source_entity_id ?? link?.from_entity_id ?? link?.source_id ?? link?.from ?? ''),
    tgt: String(link?.target_entity_id ?? link?.to_entity_id ?? link?.target_id ?? link?.to ?? ''),
  }
}

function linksInvolvingEntities(ids: string[], onlyDisconnected: boolean): number {
  if (ids.length === 0) return 0
  const idSet = new Set(ids)
  return peerLinkList().filter((link) => {
    const { src, tgt } = endpointsOfLink(link)
    if (!idSet.has(src) && !idSet.has(tgt)) return false
    return onlyDisconnected ? isDisconnectedLink(link) : !isDisconnectedLink(link)
  }).length
}

function linksInvolvingSpaces(paths: string[], onlyDisconnected: boolean): number {
  if (paths.length === 0) return 0
  const set = new Set(paths)
  return peerLinkList().filter((link) => {
    const srcSpace = String(link?.source_space_path ?? link?.from_space_path ?? link?.source_space ?? '')
    const tgtSpace = String(link?.target_space_path ?? link?.to_space_path ?? link?.target_space ?? '')
    if (!set.has(srcSpace) && !set.has(tgtSpace)) return false
    return onlyDisconnected ? isDisconnectedLink(link) : !isDisconnectedLink(link)
  }).length
}

const spaceBadges = computed(() => {
  const node = currentSpaceNode.value
  const imports = Array.isArray(node?.imports) ? node!.imports : []
  return {
    visibility: visibilityLabel(node?.package_visibility ?? ''),
    agentMode: agentModeLabel(node?.explicit_agent_mode ?? ''),
    vaultFence: node?.vault_fence === true,
    importsCount: imports.length,
  }
})

function ensureActiveSpace(): void {
  if (activeSpacePathsSet.value.has(activeSpacePath.value)) return
  if (hasShellSidebar && activeSpacePathsSet.value.has(workspaceState.selectedSpacePath)) {
    activeSpacePath.value = workspaceState.selectedSpacePath
    return
  }
  if (activeSpacePathsSet.value.has(props.initialSpacePath || '/')) {
    activeSpacePath.value = props.initialSpacePath || '/'
    return
  }
  if (activeSpacePathsSet.value.has('/')) {
    activeSpacePath.value = '/'
    return
  }
  const first = activeSpaces.value[0]?.path
  if (first) activeSpacePath.value = first
}

async function loadCatalog(): Promise<void> {
  const epoch = viewEpoch
  const token = ++catalogSeq
  catalogAbort?.abort()
  const controller = new AbortController()
  catalogAbort = controller
  catalogLoading.value = true
  catalogError.value = ''
  try {
    const res = await api().getCatalog({ signal: controller.signal })
    if (!isCurrentEpoch(epoch) || token !== catalogSeq) return
    catalog.value = res
    setSharedCatalog(res)
    ensureActiveSpace()
    applyRouteFocusQuery()
    if (!archiveView.value && activeTab.value === 'claims') {
      await loadClaims(0)
    }
  } catch (error) {
    if (!isCurrentEpoch(epoch) || token !== catalogSeq) return
    if ((error as { name?: string })?.name === 'AbortError') return
    catalogError.value = normalizeErrorMessage(error)
  } finally {
    if (isCurrentEpoch(epoch) && token === catalogSeq) catalogLoading.value = false
  }
}

async function loadArchiveCount(): Promise<void> {
  const epoch = viewEpoch
  const token = ++archiveCountSeq
  archiveCountAbort?.abort()
  const controller = new AbortController()
  archiveCountAbort = controller
  try {
    const res = await api().listArchiveBin({ kind: 'ALL', limit: 200 }, { signal: controller.signal })
    if (!isCurrentEpoch(epoch) || token !== archiveCountSeq) return
    const items = Array.isArray(res?.items) ? res.items : []
    archiveCount.value = items.length
    archiveCountCapped.value = items.length >= 200
  } catch (error) {
    if (!isCurrentEpoch(epoch) || token !== archiveCountSeq) return
    if ((error as { name?: string })?.name === 'AbortError') return
    archiveCount.value = 0
    archiveCountCapped.value = false
  }
}

async function loadArchiveBin(): Promise<void> {
  const epoch = viewEpoch
  const token = ++binSeq
  binAbort?.abort()
  const controller = new AbortController()
  binAbort = controller
  const kind = binTab.value
  const query = binQuery.value
  binLoading.value = true
  binError.value = ''
  binItems.value = []
  try {
    const res = await api().listArchiveBin({ kind, q: query, limit: 200 }, { signal: controller.signal })
    if (!isCurrentEpoch(epoch) || token !== binSeq) return
    if (kind !== binTab.value || query !== binQuery.value) return
    const items = Array.isArray(res?.items) ? res.items : []
    binItems.value = kind === 'ALL' ? items : items.filter((item) => item.kind === kind)
  } catch (error) {
    if (!isCurrentEpoch(epoch) || token !== binSeq) return
    if ((error as { name?: string })?.name === 'AbortError') return
    binError.value = normalizeErrorMessage(error)
    binItems.value = []
  } finally {
    if (isCurrentEpoch(epoch) && token === binSeq) binLoading.value = false
  }
}

function claimId(claim: ExplorerClaim): string {
  return String(claim?.id ?? claim?.claim_id ?? '')
}

function claimPredicate(claim: ExplorerClaim): string {
  return String(claim?.predicate ?? '事实记录')
}

function claimMentions(claim: ExplorerClaim): string[] {
  const raw = claim?.arg_mention_ids
  return Array.isArray(raw) ? raw.map((item) => String(item)) : []
}

function claimScalarIndexes(claim: ExplorerClaim): number[] {
  const raw = claim?.scalar_arg_indexes
  return Array.isArray(raw)
    ? raw.map((item) => Number(item)).filter((value) => Number.isFinite(value))
    : []
}

function claimNonScalarMentions(claim: ExplorerClaim): string[] {
  const mentions = claimMentions(claim)
  const scalars = new Set(claimScalarIndexes(claim))
  return mentions.filter((_, index) => !scalars.has(index))
}

function claimEntityId(claim: ExplorerClaim): string {
  return claimNonScalarMentions(claim)[0] ?? ''
}

function resolveEntityLabel(mention: string): string {
  const entity = allEntities.value.find((item) => item.entity_id === mention)
  return entity ? entity.name?.trim() || entity.entity_id : mention
}

function claimArguments(claim: ExplorerClaim): string {
  const mentions = claimMentions(claim)
  if (mentions.length === 0) return '—'
  const scalars = new Set(claimScalarIndexes(claim))
  return mentions
    .map((mention, index) => (scalars.has(index) ? mention : resolveEntityLabel(mention)))
    .join('，')
}

function claimStatusLabel(claim: ExplorerClaim): string {
  const polarity = String(claim?.polarity ?? '').toUpperCase()
  if (polarity.includes('NEG')) return '否定生效'
  return '生效中'
}

async function loadClaims(offset = 0): Promise<void> {
  const epoch = viewEpoch
  const token = ++claimsSeq
  claimsAbort?.abort()
  const controller = new AbortController()
  claimsAbort = controller
  const spacePath = activeSpacePath.value
  claimsLoading.value = true
  claimsError.value = ''
  claims.value = []
  try {
    const req: SpaceQueryRequest = {
      space_path: spacePath,
      kind: 'ACTIVE_CLAIMS',
      offset,
      limit: claimPageSize,
    }
    const res = await api().querySpace(req, { signal: controller.signal })
    if (!isCurrentEpoch(epoch) || token !== claimsSeq) return
    if (spacePath !== activeSpacePath.value) return
    const raw = res?.claims ?? []
    claims.value = Array.isArray(raw) ? (raw as ExplorerClaim[]) : []
    claimOffset.value = offset
    const nextFromServer =
      typeof res?.next_offset === 'number' && res.next_offset > offset ? res.next_offset : null
    const next =
      nextFromServer ?? (res?.has_more === true ? offset + claims.value.length : null)
    claimNextOffset.value = next
    claimHasMore.value = next !== null
  } catch (error) {
    if (!isCurrentEpoch(epoch) || token !== claimsSeq) return
    if ((error as { name?: string })?.name === 'AbortError') return
    claimsError.value = normalizeErrorMessage(error)
    claims.value = []
    claimNextOffset.value = null
    claimHasMore.value = false
  } finally {
    if (isCurrentEpoch(epoch) && token === claimsSeq) claimsLoading.value = false
  }
}

function isAgentSubject(subject: string): boolean {
  const lower = subject.toLowerCase()
  return lower.startsWith('agent:') || lower.startsWith('assistant:') || lower.startsWith('ai:')
}

const humanRows = computed<MemberPermissionRow[]>(() => {
  const chain = ancestorPaths(activeSpacePath.value)
  const subjects = new Set<string>()
  for (const path of chain) {
    const grants = (allSpaces.value[path]?.user_grants ?? {}) as Record<string, number>
    for (const subject of Object.keys(grants)) {
      if (!isAgentSubject(subject) && Number(grants[subject] ?? 0) > 0) subjects.add(subject)
    }
  }
  const rows: MemberPermissionRow[] = []
  for (const subject of Array.from(subjects).sort()) {
    const effective = resolveGrantAlongTree(subject, activeSpacePath.value)
    const direct = directGrantFor(subject, activeSpacePath.value)
    if (effective === 0) {
      rows.push({
        subjectId: subject,
        permMask: 0,
        sourceLabel: '🔒 被私有隔离拦截（不可继承）',
        blocked: true,
        directMask: direct,
      })
      continue
    }
    let sourceLabel = '自上级目录继承'
    if (direct > 0) {
      sourceLabel = effective !== direct ? '本目录直授（含继承权限）' : '本目录直授'
    }
    rows.push({
      subjectId: subject,
      permMask: effective,
      sourceLabel,
      blocked: false,
      directMask: direct,
      inheritedMask: effective & ~direct,
    })
  }
  return rows
})

function rawAgentMap(): Record<string, any> {
  const raw = rawCatalog.value
  const merged: Record<string, any> = {}
  for (const key of ['agent_ceilings', 'agentCeilings', 'agents']) {
    const value = raw[key]
    if (value && typeof value === 'object' && !Array.isArray(value)) {
      Object.assign(merged, value)
    }
  }
  return merged
}

interface AgentCeilingEntry {
  maxPerm: number
  allowedPrefixes: string[] | null
}

function agentCeilingEntry(agentId: string): AgentCeilingEntry | null {
  const entry = rawAgentMap()[agentId]
  if (typeof entry === 'number') return { maxPerm: entry, allowedPrefixes: null }
  if (entry && typeof entry === 'object') {
    const value = entry.max_perm ?? entry.maxPerm ?? entry.perm_mask ?? entry.mask
    const prefixes = entry.allowed_prefixes ?? entry.allowedPrefixes
    return {
      maxPerm: typeof value === 'number' ? value : 0,
      allowedPrefixes: Array.isArray(prefixes) ? prefixes.map((item: unknown) => String(item)) : null,
    }
  }
  return null
}

function agentCeilingMask(agentId: string): number {
  const entry = agentCeilingEntry(agentId)
  if (entry) return entry.maxPerm & 3
  let max = 0
  for (const node of Object.values(allSpaces.value)) {
    const mask = Number((node?.user_grants ?? {})[agentId] ?? 0)
    if (mask > max) max = mask
  }
  return max & 3
}

function pathWithinPrefix(path: string, prefix: string): boolean {
  const rawPrefix = (prefix || '').trim()
  if (rawPrefix === '') return false
  const normPrefix = rawPrefix === '/' ? '/' : rawPrefix.replace(/\/+$/, '')
  if (normPrefix === '/') return true
  return path === normPrefix || path.startsWith(`${normPrefix}/`)
}

function resolveAgentMode(basePath: string): string {
  let mode = ''
  for (const path of ancestorPaths(basePath)) {
    const explicit = String(allSpaces.value[path]?.explicit_agent_mode ?? '').trim()
    if (explicit !== '') mode = explicit.toUpperCase()
  }
  return mode
}

function applyAgentMode(mask: number, mode: string): number {
  if (mode.includes('DISABLED') || mode === 'OFF' || mode === 'NONE' || mode.includes('HUMAN_ONLY')) {
    return 0
  }
  if (mode.includes('READ_ONLY') || mode.includes('NO_WRITE')) {
    return Math.min(mask, 1)
  }
  return mask
}

const agentRows = computed<AgentPermissionRow[]>(() => {
  const subjects = new Set<string>()
  for (const node of Object.values(allSpaces.value)) {
    for (const subject of Object.keys((node?.user_grants ?? {}) as Record<string, number>)) {
      if (isAgentSubject(subject)) subjects.add(subject)
    }
  }
  for (const key of Object.keys(rawAgentMap())) subjects.add(key)
  const activePath = activeSpacePath.value
  const mode = resolveAgentMode(activePath)
  return Array.from(subjects)
    .sort()
    .map((agentId) => {
      const entry = agentCeilingEntry(agentId)
      const ceilingMask = agentCeilingMask(agentId)
      const scopePaths = entry?.allowedPrefixes ?? []
      const scopeKnown = entry !== null && entry.allowedPrefixes !== null
      const mountedHere = scopeKnown
        ? scopePaths.some((prefix) => pathWithinPrefix(activePath, prefix))
        : true
      if (scopeKnown && !mountedHere) {
        return {
          agentId,
          ceilingMask,
          effectiveMask: 0,
          scopePaths,
          mountedHere: false,
          conditional: false,
        }
      }
      const ownGrants = resolveGrantAlongTree(agentId, activePath)
      if (!scopeKnown || ownGrants === 0) {
        return {
          agentId,
          ceilingMask,
          effectiveMask: 0,
          scopePaths,
          mountedHere,
          conditional: true,
        }
      }
      const effectiveMask = ownGrants & applyAgentMode(ceilingMask, mode) & ~4
      return {
        agentId,
        ceilingMask,
        effectiveMask,
        scopePaths,
        mountedHere,
        conditional: false,
      }
    })
})

function applySelection(entityId: string, modifiers: { ctrlKey: boolean; metaKey: boolean; shiftKey: boolean }): void {
  const ids = filteredEntities.value.map((entity) => entity.entity_id)
  const index = ids.indexOf(entityId)
  if (index < 0) return
  if (modifiers.shiftKey && lastSelectedIndex.value >= 0 && index >= 0) {
    const start = Math.min(lastSelectedIndex.value, index)
    const end = Math.max(lastSelectedIndex.value, index)
    const range = ids.slice(start, end + 1)
    if (modifiers.ctrlKey || modifiers.metaKey) {
      selectedIds.value = Array.from(new Set([...selectedIds.value, ...range]))
    } else {
      selectedIds.value = range
    }
    return
  }
  if (modifiers.ctrlKey || modifiers.metaKey) {
    toggleSelection(entityId)
    return
  }
  selectedIds.value = [entityId]
  lastSelectedIndex.value = index
}

function toggleSelection(entityId: string): void {
  if (selectedIds.value.includes(entityId)) {
    selectedIds.value = selectedIds.value.filter((id) => id !== entityId)
  } else {
    selectedIds.value = [...selectedIds.value, entityId]
  }
  lastSelectedIndex.value = filteredEntities.value.findIndex((entity) => entity.entity_id === entityId)
}

function cutSelection(): void {
  if (selectedIds.value.length === 0) return
  clipboard.value = { ids: [...selectedIds.value], fromSpacePath: activeSpacePath.value }
  notice.value = `已剪切 ${selectedIds.value.length} 个实体，点击左侧目标目录后按 Ctrl+V 粘贴，或点击“粘贴到此目录”。`
}

function pasteClipboard(): void {
  const clip = clipboard.value
  if (!clip || clip.ids.length === 0) return
  if (clip.fromSpacePath === activeSpacePath.value) {
    notice.value = '目标目录与原目录相同，无需移动。'
    return
  }
  openMovePreview(clip.ids, clip.fromSpacePath, activeSpacePath.value)
}

function openMovePreview(ids: string[], fromSpacePath: string, toSpacePath: string): void {
  if (ids.length === 0) return
  if (fromSpacePath === toSpacePath) {
    notice.value = '目标目录与原目录相同，无需移动。'
    return
  }
  if (moveBatch.value?.running) {
    notice.value = '正在移动中，请等待当前批次完成。'
    return
  }
  if (moveBatch.value && moveBatch.value.failed.length > 0) {
    notice.value = '请先处理上一批移动结果（重试失败项或取消），再发起新的移动。'
    return
  }
  archiveView.value = false
  archiveConfirm.value = null
  restoreTarget.value = null
  archiveError.value = ''
  moveBatch.value = null
  movePreview.value = {
    entityIds: Array.from(new Set(ids)),
    fromSpacePath,
    toSpacePath,
  }
}

const movePane = computed(() => {
  const batch = moveBatch.value
  if (batch) {
    const failedIds = batch.failed.map((item) => item.entityId)
    const retryMode = !batch.running && failedIds.length > 0
    return {
      entityIds: retryMode ? failedIds : batch.entityIds,
      fromSpacePath: batch.fromSpacePath,
      toSpacePath: batch.toSpacePath,
      outcome: {
        succeeded: [...batch.succeeded],
        failed: batch.failed.map((item) => ({ ...item })),
      } as MoveOutcome,
      progress: batch.progress,
      busy: batch.running,
      retryMode,
    }
  }
  const preview = movePreview.value
  if (preview) {
    return {
      entityIds: preview.entityIds,
      fromSpacePath: preview.fromSpacePath,
      toSpacePath: preview.toSpacePath,
      outcome: null as MoveOutcome | null,
      progress: null,
      busy: false,
      retryMode: false,
    }
  }
  return null
})

async function executeMove(): Promise<void> {
  if (moving.value) return
  const epoch = viewEpoch
  const existing = moveBatch.value
  let batch: MoveBatchState
  let ids: string[]
  if (existing && !existing.running && existing.failed.length > 0) {
    batch = existing
    ids = batch.failed.map((item) => item.entityId)
    batch.failed = []
  } else {
    const preview = movePreview.value
    if (!preview) return
    if (!canGovernSpace(preview.fromSpacePath) || !canGovernSpace(preview.toSpacePath)) return
    ids = [...preview.entityIds]
    batch = {
      entityIds: [...ids],
      fromSpacePath: preview.fromSpacePath,
      toSpacePath: preview.toSpacePath,
      succeeded: [],
      failed: [],
      progress: { done: 0, total: ids.length },
      running: true,
    }
    moveBatch.value = batch
    batch = moveBatch.value as MoveBatchState
  }
  if (!canGovernSpace(batch.fromSpacePath) || !canGovernSpace(batch.toSpacePath)) return
  batch.running = true
  const total = ids.length
  let processed = 0
  batch.progress = { done: 0, total }
  for (const entityId of ids) {
    if (!isCurrentEpoch(epoch)) {
      batch.running = false
      return
    }
    batch.progress = { done: processed, total, currentId: entityId }
    try {
      const req: MoveEntityReq = {
        entity_id: entityId,
        from_space_path: batch.fromSpacePath,
        to_space_path: batch.toSpacePath,
      }
      await api().moveEntity(req)
      if (!isCurrentEpoch(epoch)) {
        batch.running = false
        return
      }
      batch.succeeded.push(entityId)
    } catch (error) {
      if (!isCurrentEpoch(epoch)) {
        batch.running = false
        return
      }
      batch.failed.push({ entityId, reason: normalizeErrorMessage(error) })
    }
    processed += 1
  }
  batch.progress = { done: total, total }
  batch.running = false
  if (!isCurrentEpoch(epoch)) return
  await loadCatalog()
  if (!isCurrentEpoch(epoch)) return
  if (batch.failed.length === 0) {
    const target = batch.toSpacePath
    const count = batch.succeeded.length
    selectedIds.value = []
    lastSelectedIndex.value = -1
    movePreview.value = null
    moveBatch.value = null
    clipboard.value = null
    notice.value = `已成功移动 ${count} 个实体到 ${target}。`
  } else {
    notice.value = `批量移动完成：成功 ${batch.succeeded.length} 项，失败 ${batch.failed.length} 项，请查看失败原因后重试。`
  }
}

function openArchiveSpaceConfirm(): void {
  const path = activeSpacePath.value
  if (path === '/' || archiveView.value) return
  archiveError.value = ''
  movePreview.value = null
  restoreTarget.value = null
  archiveConfirm.value = { type: 'space', spacePath: path, entityIds: [] }
  void computeArchiveImpact(path, [])
}

function openArchiveEntitiesConfirm(): void {
  if (selectedIds.value.length === 0) return
  archiveError.value = ''
  movePreview.value = null
  archiveConfirm.value = {
    type: 'entities',
    spacePath: activeSpacePath.value,
    entityIds: [...selectedIds.value],
  }
  void computeArchiveImpact(activeSpacePath.value, [...selectedIds.value])
}

function affectedSpacePaths(spacePath: string): string[] {
  return Object.keys(allSpaces.value)
    .filter((path) => {
      const node = allSpaces.value[path]
      if (!node || node.archived) return false
      return spacePath === '/' ? true : path === spacePath || path.startsWith(`${spacePath}/`)
    })
    .sort()
}

function entityIdsInSpaces(spacePaths: string[]): string[] {
  const set = new Set(spacePaths)
  const registry = (rawCatalog.value.entity_registry ?? {}) as Record<string, any>
  return Object.values(registry)
    .filter((raw) => {
      if (raw?.archived === true) return false
      const owner = String(raw?.owner_space_path ?? raw?.ownerSpacePath ?? '')
      return set.has(owner)
    })
    .map((raw) => String(raw?.entity_id ?? raw?.entityId ?? ''))
    .filter((id) => id !== '')
}

function linkSpaceOf(
  link: Record<string, any>,
  side: 'source' | 'target',
  entityId: string,
): string {
  const explicit =
    side === 'source'
      ? link?.source_space_path ?? link?.from_space_path ?? link?.source_space
      : link?.target_space_path ?? link?.to_space_path ?? link?.target_space
  if (typeof explicit === 'string' && explicit !== '') return explicit
  return entitySpaceLookup.value.get(entityId) ?? ''
}

function revokedLinkImpact(
  affectedEntities: Set<string>,
  affectedSpaces: Set<string>,
  includeSpaces: boolean,
): { count: number; incomplete: boolean } {
  let count = 0
  let incomplete = false
  for (const link of peerLinkList()) {
    if (isDisconnectedLink(link)) continue
    const { src, tgt } = endpointsOfLink(link)
    if (!src || !tgt) {
      incomplete = true
      continue
    }
    const srcSpace = linkSpaceOf(link, 'source', src)
    const tgtSpace = linkSpaceOf(link, 'target', tgt)
    const evidenceSpace = String(
      link?.evidence_origin_space ?? link?.evidence_space_path ?? link?.origin_space_path ?? '',
    )
    const sourceAffected = affectedEntities.has(src) || (includeSpaces && affectedSpaces.has(srcSpace))
    const targetAffected = affectedEntities.has(tgt) || (includeSpaces && affectedSpaces.has(tgtSpace))
    const evidenceAffected =
      includeSpaces && evidenceSpace !== '' && affectedSpaces.has(evidenceSpace)
    if (sourceAffected || targetAffected || evidenceAffected) count += 1
  }
  return { count, incomplete }
}

const ARCHIVE_IMPACT_MAX_PAGES = 50

async function collectSubtreeClaims(
  spacePaths: string[],
  affectedEntities: Set<string>,
  epoch: number,
  token: number,
  signal: AbortSignal,
): Promise<{ count: number; incomplete: boolean }> {
  let count = 0
  let pages = 0
  for (const spacePath of spacePaths) {
    let offset = 0
    for (;;) {
      if (pages >= ARCHIVE_IMPACT_MAX_PAGES) {
        return { count, incomplete: true }
      }
      const res = await api().querySpace(
        { space_path: spacePath, kind: 'ACTIVE_CLAIMS', offset, limit: 100 },
        { signal },
      )
      if (!isCurrentEpoch(epoch) || token !== impactSeq) return { count, incomplete: true }
      pages += 1
      const rows = Array.isArray(res?.claims) ? (res.claims as ExplorerClaim[]) : []
      for (const row of rows) {
        const mentions = claimNonScalarMentions(row)
        if (mentions.some((mention) => affectedEntities.has(mention))) count += 1
      }
      const next =
        typeof res?.next_offset === 'number' && res.next_offset > offset ? res.next_offset : null
      if (next === null) break
      offset = next
    }
  }
  return { count, incomplete: false }
}

async function computeArchiveImpact(spacePath: string, entityIds: string[]): Promise<void> {
  const epoch = viewEpoch
  const token = ++impactSeq
  impactAbort?.abort()
  const controller = new AbortController()
  impactAbort = controller
  archiveImpactLoading.value = true
  archiveImpactIncomplete.value = false
  archiveImpact.value = { spaces: 0, entities: 0, claims: 0, links: 0 }
  const isEntityArchive = entityIds.length > 0
  try {
    const scopedSpaces = isEntityArchive ? [spacePath] : affectedSpacePaths(spacePath)
    const affectedEntities = new Set(
      isEntityArchive ? entityIds : entityIdsInSpaces(scopedSpaces),
    )
    const linkResult = revokedLinkImpact(
      affectedEntities,
      new Set(scopedSpaces),
      !isEntityArchive,
    )
    if (!isCurrentEpoch(epoch) || token !== impactSeq) return
    archiveImpact.value = {
      spaces: isEntityArchive ? 0 : Math.max(scopedSpaces.length - 1, 0),
      entities: affectedEntities.size,
      claims: 0,
      links: linkResult.count,
    }
    const claimResult = await collectSubtreeClaims(
      scopedSpaces,
      affectedEntities,
      epoch,
      token,
      controller.signal,
    )
    if (!isCurrentEpoch(epoch) || token !== impactSeq) return
    const confirm = archiveConfirm.value
    if (!confirm || confirm.spacePath !== spacePath) return
    if (confirm.entityIds.join(',') !== entityIds.join(',')) return
    const denied = (catalog.value as { denied_vault_fences?: string[] } | null)?.denied_vault_fences
    const projectionIncomplete = Array.isArray(denied) && denied.length > 0
    archiveImpact.value = { ...archiveImpact.value, claims: claimResult.count }
    archiveImpactIncomplete.value = linkResult.incomplete || claimResult.incomplete || projectionIncomplete
  } catch (error) {
    if (!isCurrentEpoch(epoch) || token !== impactSeq) return
    if ((error as { name?: string })?.name === 'AbortError') return
    archiveImpactIncomplete.value = true
  } finally {
    if (isCurrentEpoch(epoch) && token === impactSeq) archiveImpactLoading.value = false
  }
}

async function confirmArchive(payload: {
  type: 'space' | 'entities'
  spacePath: string
  confirmPath: string
  entityIds: string[]
  reason: string
}): Promise<void> {
  if (archiving.value || archiveImpactLoading.value || archiveImpactIncomplete.value) return
  archiving.value = true
  archiveError.value = ''
  try {
    if (payload.type === 'space') {
      await api().archiveSpace({
        space_path: payload.spacePath,
        confirm_path: payload.confirmPath,
        reason: payload.reason,
      })
      await loadCatalog()
      await loadArchiveCount()
      archiveConfirm.value = null
      const parent = parentOf(payload.spacePath)
      if (activeSpacePathsSet.value.has(parent)) {
        activeSpacePath.value = parent
      } else if (activeSpacePathsSet.value.has('/')) {
        activeSpacePath.value = '/'
      }
      notice.value = `目录 ${payload.spacePath} 已移入归档回收站。`
    } else {
      await api().archiveEntities({
        space_path: payload.spacePath,
        entity_ids: payload.entityIds,
        reason: payload.reason,
      })
      await loadCatalog()
      await loadArchiveCount()
      archiveConfirm.value = null
      selectedIds.value = []
      lastSelectedIndex.value = -1
      notice.value = `已归档停用 ${payload.entityIds.length} 个实体。`
    }
  } catch (error) {
    archiveError.value = normalizeErrorMessage(error)
  } finally {
    archiving.value = false
  }
}

function selectActiveSpace(path: string): void {
  archiveView.value = false
  restoreTarget.value = null
  pathConflict.value = false
  restoreError.value = null
  archiveConfirm.value = null
  movePreview.value = null
  activeSpacePath.value = path
}

function enterArchiveBin(): void {
  archiveView.value = true
  movePreview.value = null
  archiveConfirm.value = null
  restoreTarget.value = null
  pathConflict.value = false
  restoreError.value = null
  binSelectedKeys.value = []
  lastBinIndex.value = -1
  activeTab.value = 'entities'
  void loadArchiveBin()
  void loadArchiveCount()
}

function onDropOnSpace(path: string): void {
  const payload = dragPayload.value
  dragPayload.value = null
  dragHoverSpace.value = null
  dragHoverBin.value = false
  if (!payload || payload.ids.length === 0) return
  if (path === payload.fromSpacePath) return
  openMovePreview(payload.ids, payload.fromSpacePath, path)
}

function onDropOnBin(): void {
  const payload = dragPayload.value
  dragPayload.value = null
  dragHoverSpace.value = null
  dragHoverBin.value = false
  if (!payload || payload.ids.length === 0) return
  archiveView.value = false
  movePreview.value = null
  restoreTarget.value = null
  archiveError.value = ''
  archiveConfirm.value = {
    type: 'entities',
    spacePath: payload.fromSpacePath,
    entityIds: [...payload.ids],
  }
  void computeArchiveImpact(payload.fromSpacePath, [...payload.ids])
}

function onDragStart(ids: string[], fromSpacePath: string): void {
  dragPayload.value = { ids: [...ids], fromSpacePath }
}

function onDragEnd(): void {
  dragPayload.value = null
  dragHoverSpace.value = null
  dragHoverBin.value = false
}

function onDragEnterSpace(path: string): void {
  if (!dragPayload.value) return
  dragHoverSpace.value = path
}

function onDragLeaveSpace(path: string): void {
  if (dragHoverSpace.value === path) dragHoverSpace.value = null
}

function onDragEnterBin(): void {
  if (!dragPayload.value) return
  dragHoverBin.value = true
}

function onDragLeaveBin(): void {
  dragHoverBin.value = false
}

function cancelMovePreview(): void {
  if (moveBatch.value?.running) return
  movePreview.value = null
  moveBatch.value = null
}

function cancelArchiveConfirm(): void {
  archiveConfirm.value = null
  archiveError.value = ''
}

function onBinTabChange(kind: ArchiveKind): void {
  binTab.value = kind
  binSelectedKeys.value = []
  lastBinIndex.value = -1
  restoreTarget.value = null
  restorePlan.value = null
  multiRestorePlans.value = null
  multiRestoreOutcome.value = ''
  pathConflict.value = false
  restoreError.value = null
  void loadArchiveBin()
}

function onBinSearch(): void {
  binSelectedKeys.value = []
  lastBinIndex.value = -1
  restoreTarget.value = null
  restorePlan.value = null
  multiRestorePlans.value = null
  multiRestoreOutcome.value = ''
  pathConflict.value = false
  restoreError.value = null
  void loadArchiveBin()
}

function selectBinTarget(item: ArchivedCatalogItem): void {
  restoreTarget.value = item
  restorePlan.value = null
  multiRestorePlans.value = null
  multiRestoreOutcome.value = ''
  pathConflict.value = false
  restoreError.value = null
}

function onBinSelect(
  item: ArchivedCatalogItem,
  modifiers: { ctrlKey: boolean; metaKey: boolean; shiftKey: boolean },
): void {
  const key = archiveRowKey(item)
  const index = binItems.value.findIndex((row) => archiveRowKey(row) === key)
  if (modifiers.shiftKey && lastBinIndex.value >= 0 && index >= 0) {
    const start = Math.min(lastBinIndex.value, index)
    const end = Math.max(lastBinIndex.value, index)
    const range = binItems.value.slice(start, end + 1).map((row) => archiveRowKey(row))
    if (modifiers.ctrlKey || modifiers.metaKey) {
      binSelectedKeys.value = Array.from(new Set([...binSelectedKeys.value, ...range]))
    } else {
      binSelectedKeys.value = range
    }
  } else if (modifiers.ctrlKey || modifiers.metaKey) {
    binSelectedKeys.value = binSelectedKeys.value.includes(key)
      ? binSelectedKeys.value.filter((itemKey) => itemKey !== key)
      : [...binSelectedKeys.value, key]
    lastBinIndex.value = index
  } else {
    binSelectedKeys.value = [key]
    lastBinIndex.value = index
  }
  selectBinTarget(item)
}

function onBinToggle(key: string, shiftKey: boolean): void {
  const index = binItems.value.findIndex((row) => archiveRowKey(row) === key)
  if (shiftKey && lastBinIndex.value >= 0 && index >= 0) {
    const start = Math.min(lastBinIndex.value, index)
    const end = Math.max(lastBinIndex.value, index)
    const range = binItems.value.slice(start, end + 1).map((row) => archiveRowKey(row))
    binSelectedKeys.value = Array.from(new Set([...binSelectedKeys.value, ...range]))
    lastBinIndex.value = index
  } else {
    if (binSelectedKeys.value.includes(key)) {
      binSelectedKeys.value = binSelectedKeys.value.filter((itemKey) => itemKey !== key)
    } else {
      binSelectedKeys.value = [...binSelectedKeys.value, key]
    }
    lastBinIndex.value = index
  }
  const item = binItems.value.find((row) => archiveRowKey(row) === key)
  if (item) selectBinTarget(item)
}

const archivedSpacePaths = computed<string[]>(() => {
  const paths = new Set<string>()
  for (const item of binItems.value) {
    if (item.kind === 'SPACE' && item.id) paths.add(item.id)
  }
  if (restoreTarget.value?.kind === 'SPACE' && restoreTarget.value.id) {
    paths.add(restoreTarget.value.id)
  }
  return Array.from(paths)
})

const unaddressableBinKeys = computed<string[]>(() => {
  const groups = new Map<string, ArchivedCatalogItem[]>()
  for (const item of binItems.value) {
    if (item.kind !== 'SPACE') continue
    const list = groups.get(item.id) ?? []
    list.push(item)
    groups.set(item.id, list)
  }
  const keys: string[] = []
  for (const list of groups.values()) {
    if (list.length < 2) continue
    const sorted = [...list].sort((a, b) => {
      const seqDiff = (b.archived_at_seq ?? 0) - (a.archived_at_seq ?? 0)
      if (seqDiff !== 0) return seqDiff
      return String(b.archive_batch_id ?? '').localeCompare(String(a.archive_batch_id ?? ''))
    })
    const latestKey = archiveRowKey(sorted[0])
    for (const item of list) {
      const key = archiveRowKey(item)
      if (key !== latestKey) keys.push(key)
    }
  }
  return keys
})

function isUnaddressable(item: ArchivedCatalogItem | null): boolean {
  if (!item) return false
  return unaddressableBinKeys.value.includes(archiveRowKey(item))
}

const governedRestorePaths = computed<string[]>(() => {
  const set = new Set(governedSpacePaths.value)
  if (isHumanPrincipal.value) {
    for (const path of archivedSpacePaths.value) set.add(path)
  }
  return Array.from(set)
})

function planForItem(item: ArchivedCatalogItem): MultiRestorePlan {
  const key = archiveRowKey(item)
  if (item.kind === 'CLAIM') {
    return { key, item, request: null, canConfirm: false, reason: '已撤回声明不支持直接恢复' }
  }
  if (unaddressableBinKeys.value.includes(key)) {
    return {
      key,
      item,
      request: null,
      canConfirm: false,
      reason: '历史归档版本无法按批次单独恢复，请恢复最新版本',
    }
  }
  const original = item.kind === 'SPACE' ? item.id : item.space_path
  const originArchived =
    archivedSpacePaths.value.includes(original) || allSpaces.value[original]?.archived === true
  const parentPath = parentOf(original)
  const parentNode = allSpaces.value[parentPath]
  const parentActive = Boolean(parentNode && !parentNode.archived)
  const canGovernOriginal = governedRestorePaths.value.includes(original)
  if (item.kind === 'SPACE') {
    if (parentActive && canGovernOriginal) {
      return {
        key,
        item,
        request: { kind: 'SPACE', id: item.id, restore_local_claims: true },
        canConfirm: true,
        reason: '',
      }
    }
    const wp = computeWithParents(item)
    if (wp.ok) {
      return {
        key,
        item,
        request: { kind: 'SPACE', id: item.id, with_parents: true, restore_local_claims: true },
        canConfirm: true,
        reason: '',
      }
    }
    return { key, item, request: null, canConfirm: false, reason: '缺少上级目录的管理权限' }
  }
  if (parentActive && !originArchived && canGovernOriginal) {
    return {
      key,
      item,
      request: { kind: 'ENTITY', id: item.id, restore_local_claims: true },
      canConfirm: true,
      reason: '',
    }
  }
  const wp = computeWithParents(item)
  if (wp.ok) {
    return {
      key,
      item,
      request: { kind: 'ENTITY', id: item.id, with_parents: true, restore_local_claims: true },
      canConfirm: true,
      reason: '',
    }
  }
  const targets = governedSpacePaths.value
    .filter((path) => {
      const node = allSpaces.value[path]
      return node && !node.archived && path !== item.space_path
    })
    .sort()
  if (canGovernOriginal && targets.length > 0) {
    return {
      key,
      item,
      request: {
        kind: 'ENTITY',
        id: item.id,
        to_space_path: targets[0],
        restore_local_claims: true,
      },
      canConfirm: true,
      reason: '',
    }
  }
  return { key, item, request: null, canConfirm: false, reason: '缺少原目录或目标目录的管理权限' }
}

function onRestorePlanChange(plan: {
  mode: RestorePlan['mode']
  targetSpacePath: string
  restoreLocalClaims: boolean
  canConfirm: boolean
  request: RestoreArchivedReq | null
}): void {
  if (!restoreTarget.value) return
  restorePlan.value = { ...plan, key: archiveRowKey(restoreTarget.value) }
}

function selectedBinItems(): ArchivedCatalogItem[] {
  const keys = new Set(binSelectedKeys.value)
  return binItems.value.filter((item) => keys.has(archiveRowKey(item)))
}

async function restoreSelectedFromToolbar(): Promise<void> {
  if (restoreBusy.value || multiRestoreBusy.value) return
  let candidates = selectedBinItems().filter(
    (item) => item.kind === 'SPACE' || item.kind === 'ENTITY',
  )
  if (candidates.length === 0 && restoreTarget.value && restoreTarget.value.kind !== 'CLAIM') {
    candidates = [restoreTarget.value]
  }
  if (candidates.length === 0) return
  if (candidates.length === 1) {
    const item = candidates[0]
    const key = archiveRowKey(item)
    const targetKey = restoreTarget.value ? archiveRowKey(restoreTarget.value) : ''
    if (targetKey === key && restorePlan.value && restorePlan.value.key === key) {
      if (restorePlan.value.canConfirm && restorePlan.value.request) {
        await confirmRestore(restorePlan.value.request)
      } else {
        restoreError.value = { message: '请先在右侧确认有效的恢复方案。' }
      }
      return
    }
    const plan = planForItem(item)
    if (!plan.canConfirm || !plan.request) {
      restoreTarget.value = item
      restoreError.value = { message: plan.reason || '当前无法恢复该归档记录' }
      return
    }
    restoreTarget.value = item
    await confirmRestore(plan.request)
    return
  }
  multiRestorePlans.value = candidates.map((item) => planForItem(item))
  multiRestoreOutcome.value = ''
  restoreError.value = null
  pathConflict.value = false
}

function cancelMultiRestore(): void {
  multiRestorePlans.value = null
  multiRestoreOutcome.value = ''
}

async function executeMultiRestore(): Promise<void> {
  const plans = multiRestorePlans.value
  if (!plans || plans.length === 0 || multiRestoreBusy.value) return
  const runnable = plans.filter((plan) => plan.canConfirm && plan.request)
  if (runnable.length === 0) return
  multiRestoreBusy.value = true
  restoreError.value = null
  pathConflict.value = false
  const succeeded: string[] = []
  const failed: Array<{ item: ArchivedCatalogItem; code?: string; message: string }> = []
  for (const plan of runnable) {
    if (!plan.request) continue
    try {
      await api().restoreArchived(plan.request)
      succeeded.push(plan.key)
    } catch (error) {
      const record = error as { code?: string; status?: number }
      failed.push({ item: plan.item, code: record?.code, message: normalizeErrorMessage(error) })
    }
  }
  if (succeeded.length > 0) {
    binSelectedKeys.value = binSelectedKeys.value.filter((key) => !succeeded.includes(key))
    if (restoreTarget.value && succeeded.includes(archiveRowKey(restoreTarget.value))) {
      restoreTarget.value = null
      restorePlan.value = null
    }
  }
  await loadCatalog()
  await loadArchiveCount()
  await loadArchiveBin()
  if (failed.length > 0) {
    const first = failed[0]
    restoreTarget.value = first.item
    restorePlan.value = null
    restoreError.value = { code: first.code, message: first.message }
    if (first.code === 'PATH_CONFLICT') pathConflict.value = true
    multiRestoreOutcome.value = `批量恢复完成：成功 ${succeeded.length} 项，失败 ${failed.length} 项。`
    multiRestorePlans.value = failed.map((failure) => planForItem(failure.item))
    notice.value = multiRestoreOutcome.value
  } else {
    multiRestorePlans.value = null
    multiRestoreOutcome.value = ''
    notice.value = `已恢复 ${succeeded.length} 项归档内容。`
  }
  multiRestoreBusy.value = false
}

async function confirmRestore(req: RestoreArchivedReq): Promise<void> {
  if (restoreBusy.value) return
  restoreBusy.value = true
  restoreError.value = null
  pathConflict.value = false
  const restoredKey = restoreTarget.value ? archiveRowKey(restoreTarget.value) : ''
  try {
    await api().restoreArchived(req)
    restoreBusy.value = false
    restoreTarget.value = null
    restorePlan.value = null
    if (restoredKey) {
      binSelectedKeys.value = binSelectedKeys.value.filter((key) => key !== restoredKey)
    } else {
      binSelectedKeys.value = []
    }
    await loadCatalog()
    await loadArchiveCount()
    await loadArchiveBin()
    notice.value = '已成功恢复所选归档内容。'
  } catch (error) {
    restoreBusy.value = false
    const record = error as { code?: string; status?: number }
    restoreError.value = { code: record?.code, message: normalizeErrorMessage(error) }
    if (record?.code === 'PATH_CONFLICT' || record?.status === 409) {
      pathConflict.value = true
    }
  }
}

function closeRestorePane(): void {
  restoreTarget.value = null
  restorePlan.value = null
  multiRestorePlans.value = null
  multiRestoreOutcome.value = ''
  pathConflict.value = false
  restoreError.value = null
}

function archivedChainFor(target: ArchivedCatalogItem): { archived: string[]; nearest: string } {
  const origin = target.kind === 'SPACE' ? target.id : target.space_path
  const chain = ancestorPaths(origin)
  const archivedSet = new Set(archivedSpacePaths.value)
  const archived: string[] = []
  let nearest = ''
  for (let i = chain.length - 1; i >= 0; i--) {
    const path = chain[i]
    const node = allSpaces.value[path]
    const isArchived = archivedSet.has(path) || node?.archived === true
    if (isArchived) {
      archived.push(path)
      continue
    }
    if (node && !node.archived) {
      nearest = path
      break
    }
    // Unknown path (neither active nor known archived): fail closed.
    archived.push(path)
  }
  return { archived, nearest }
}

function computeWithParents(target: ArchivedCatalogItem | null): { ok: boolean; missing: string[]; needed: string[]; nearest: string } {
  if (!target || target.kind === 'CLAIM') return { ok: false, missing: [], needed: [], nearest: '' }
  const { archived, nearest } = archivedChainFor(target)
  const needed = Array.from(new Set([...archived, ...(nearest ? [nearest] : [])]))
  const archivedSet = new Set(archivedSpacePaths.value)
  const missing = needed.filter((path) => {
    if (archivedSet.has(path)) return !isHumanPrincipal.value
    const node = allSpaces.value[path]
    if (node?.archived === true) return !canGovernSpace(path)
    if (node && !node.archived) return !canGovernSpace(path)
    return true
  })
  return {
    ok: missing.length === 0 && nearest !== '' && archived.length > 0,
    missing,
    needed,
    nearest,
  }
}

const withParentsInfo = computed(() => computeWithParents(restoreTarget.value))
const restoreAllSpacesList = computed(() => {
  const merged: Record<string, CatalogSpaceNode> = { ...allSpaces.value }
  for (const item of binItems.value) {
    if (item.kind !== 'SPACE' || !item.id) continue
    if (!merged[item.id]) {
      merged[item.id] = {
        path: item.id,
        archived: true,
        package_visibility: 'PUBLIC',
        user_grants: {},
      } as CatalogSpaceNode
    }
  }
  if (restoreTarget.value?.kind === 'SPACE' && restoreTarget.value.id && !merged[restoreTarget.value.id]) {
    merged[restoreTarget.value.id] = {
      path: restoreTarget.value.id,
      archived: true,
      package_visibility: 'PUBLIC',
      user_grants: {},
    } as CatalogSpaceNode
  }
  return merged
})
const restoreActiveSpacesArray = computed(() =>
  Object.values(restoreAllSpacesList.value)
    .filter((space) => !space.archived)
    .sort((a, b) => String(a.path ?? '').localeCompare(String(b.path ?? ''))),
)
const restoreLinksCount = computed(() => {
  const target = restoreTarget.value
  if (!target || target.kind === 'CLAIM') return 0
  if (target.kind === 'ENTITY') {
    return linksInvolvingEntities([target.id], true)
  }
  const scoped = Object.keys(restoreAllSpacesList.value).filter(
    (path) => path === target.id || path.startsWith(`${target.id}/`),
  )
  return linksInvolvingSpaces(scoped, true)
})

const settingsApi = computed<WikiApi>(() => {
  if (props.settingsApi) return props.settingsApi
  const current = api()
  return {
    getCatalog: (options?: { signal?: AbortSignal }) => current.getCatalog(options),
    setSpaceVisibility: (req: any) => current.setSpaceVisibility(req),
    setSpaceImports: (req: any) => current.setSpaceImports(req),
    setAgentMode: (req: any) => current.setAgentMode(req),
    setVaultFence: (req: any) => current.setVaultFence(req),
    getSpaceSpawnPolicy: current.getSpaceSpawnPolicy
      ? (spacePath: string, options?: { signal?: AbortSignal }) =>
          current.getSpaceSpawnPolicy!(spacePath, options)
      : undefined,
    setSpaceSpawnPolicy: current.setSpaceSpawnPolicy
      ? (req: any) => current.setSpaceSpawnPolicy!(req)
      : undefined,
  } as unknown as WikiApi
})

async function onSettingsSaved(): Promise<void> {
  await loadCatalog()
  notice.value = '目录设置已保存。'
}

const activeRelations = computed(() => {
  const currentPath = activeSpacePath.value
  return peerLinkList()
    .filter((link) => !isDisconnectedLink(link))
    .map((link) => {
      const { src, tgt } = endpointsOfLink(link)
      const srcSpace = linkSpaceOf(link, 'source', src)
      const tgtSpace = linkSpaceOf(link, 'target', tgt)
      return {
        id: String(link?.link_id ?? link?.id ?? `${src}->${tgt}`),
        srcId: src,
        tgtId: tgt,
        srcName: resolveEntityLabel(src),
        tgtName: resolveEntityLabel(tgt),
        srcSpace,
        tgtSpace,
      }
    })
    .filter((relation) => relation.srcSpace === currentPath || relation.tgtSpace === currentPath)
})

async function saveAgentCeiling(
  agentId: string,
  maxPerm: number,
  options?: { mount?: boolean; scopePaths?: string[] },
): Promise<void> {
  const sanitized = maxPerm & 3
  let allowedPrefixes: string[]
  if (options?.mount) {
    allowedPrefixes = [activeSpacePath.value]
  } else {
    const entry = agentCeilingEntry(agentId)
    const catalogPrefixes = (catalog.value as { allowed_prefixes?: string[] } | null)?.allowed_prefixes
    const callerFullScope = Array.isArray(catalogPrefixes) && catalogPrefixes.includes('/')
    if (
      !callerFullScope ||
      !entry ||
      entry.allowedPrefixes === null ||
      entry.allowedPrefixes.length === 0
    ) {
      notice.value = `无法确认 ${agentId} 的生效范围，已阻止修改权限上限以避免越权。`
      return
    }
    allowedPrefixes = [...entry.allowedPrefixes]
  }
  try {
    await api().setAgentCeiling({
      agent_id: agentId,
      max_perm: sanitized,
      allowed_prefixes: allowedPrefixes,
    })
    await loadCatalog()
    notice.value = `已更新 ${agentId} 的权限上限。`
  } catch (error) {
    notice.value = normalizeErrorMessage(error)
  }
}

function handleKeydown(event: KeyboardEvent): void {
  const target = event.target as HTMLElement | null
  const tag = target?.tagName?.toLowerCase() ?? ''
  const editing = tag === 'input' || tag === 'textarea' || tag === 'select' || Boolean((target as any)?.isContentEditable)

  if (event.key === 'Escape') {
    if (archiveView.value) {
      if (restoreTarget.value) {
        closeRestorePane()
        return
      }
      if (multiRestorePlans.value) {
        cancelMultiRestore()
        return
      }
      if (binSelectedKeys.value.length > 0) {
        binSelectedKeys.value = []
        return
      }
      return
    }
    if (movePreview.value) {
      movePreview.value = null
      return
    }
    if (moveBatch.value) {
      if (!moveBatch.value.running) moveBatch.value = null
      return
    }
    if (archiveConfirm.value) {
      archiveConfirm.value = null
      archiveError.value = ''
      return
    }
    if (clipboard.value) {
      clipboard.value = null
      return
    }
    selectedIds.value = []
    lastSelectedIndex.value = -1
    return
  }
  if (editing) return
  const key = event.key.toLowerCase()
  if ((event.ctrlKey || event.metaKey) && key === 'a') {
    if (archiveView.value) {
      binSelectedKeys.value = binItems.value.map((item) => archiveRowKey(item))
      event.preventDefault()
      return
    }
    if (activeTab.value === 'entities') {
      selectedIds.value = filteredEntities.value.map((entity) => entity.entity_id)
      lastSelectedIndex.value = filteredEntities.value.length > 0 ? filteredEntities.value.length - 1 : -1
      event.preventDefault()
    }
    return
  }
  if ((event.ctrlKey || event.metaKey) && key === 'x') {
    if (!archiveView.value) {
      cutSelection()
      event.preventDefault()
    }
    return
  }
  if ((event.ctrlKey || event.metaKey) && key === 'v') {
    if (!archiveView.value) {
      pasteClipboard()
      event.preventDefault()
    }
  }
}

const createSpaceOpen = ref(false)
const createSpacePath = ref('')
const createSpaceMode = ref('')
const createSpaceVaultFence = ref(false)
const createSpaceBusy = ref(false)
const createSpaceError = ref('')

function openCreateSpaceForm(): void {
  createSpaceOpen.value = !createSpaceOpen.value
  createSpaceError.value = ''
  if (createSpaceOpen.value) {
    const base = activeSpacePath.value && activeSpacePath.value !== '/' ? `${activeSpacePath.value}/` : '/'
    createSpacePath.value = base
    createSpaceMode.value = ''
    createSpaceVaultFence.value = false
  }
}

async function submitCreateSpace(): Promise<void> {
  const raw = createSpacePath.value.trim()
  if (!raw || raw === '/' || !raw.startsWith('/')) {
    createSpaceError.value = '请输入以 / 开头的合法目录路径，例如 /sales/east'
    return
  }
  const normalized = raw.replace(/\/+/g, '/').replace(/\/+$/, '')
  const createFn = api().createSpace
  if (typeof createFn !== 'function') {
    createSpaceError.value = '当前客户端不支持创建目录'
    return
  }
  createSpaceBusy.value = true
  createSpaceError.value = ''
  try {
    await createFn.call(api(), {
      space_path: normalized,
      ...(createSpaceMode.value ? { explicit_mode: createSpaceMode.value } : {}),
      ...(createSpaceVaultFence.value ? { vault_fence: true } : {}),
    })
    createSpaceOpen.value = false
    createSpacePath.value = ''
    await loadCatalog()
    activeSpacePath.value = normalized
    archiveView.value = false
    notice.value = `已创建目录 ${normalized}`
  } catch (err) {
    createSpaceError.value = normalizeErrorMessage(err)
  } finally {
    createSpaceBusy.value = false
  }
}

function resetViewForSession(): void {
  viewEpoch += 1
  abortAllRequests()
  catalog.value = null
  catalogLoading.value = false
  catalogError.value = ''
  activeSpacePath.value = hasShellSidebar
    ? workspaceState.selectedSpacePath || '/'
    : props.initialSpacePath || '/'
  activeTab.value = 'entities'
  selectedObjectKind.value = 'all'
  notice.value = ''
  selectedIds.value = []
  lastSelectedIndex.value = -1
  clipboard.value = null
  dragPayload.value = null
  dragHoverSpace.value = null
  dragHoverBin.value = false
  movePreview.value = null
  moveBatch.value = null
  archiveConfirm.value = null
  archiveImpact.value = { spaces: 0, entities: 0, claims: 0, links: 0 }
  archiveImpactLoading.value = false
  archiveImpactIncomplete.value = false
  archiveError.value = ''
  archiving.value = false
  archiveView.value = false
  binTab.value = 'ALL'
  binQuery.value = ''
  binItems.value = []
  binLoading.value = false
  binError.value = ''
  binSelectedKeys.value = []
  lastBinIndex.value = -1
  archiveCount.value = 0
  archiveCountCapped.value = false
  restoreTarget.value = null
  restoreBusy.value = false
  restoreError.value = null
  pathConflict.value = false
  restorePlan.value = null
  multiRestorePlans.value = null
  multiRestoreBusy.value = false
  multiRestoreOutcome.value = ''
  claims.value = []
  claimsLoading.value = false
  claimsError.value = ''
  claimOffset.value = 0
  claimNextOffset.value = null
  claimHasMore.value = false
  refreshOverlayStore()
}

async function bootstrapSession(): Promise<void> {
  if (!sessionState.authenticated) return
  await loadCatalog()
  if (!sessionState.authenticated) return
  void loadArchiveCount()
}

const sessionKey = computed(
  () =>
    `${sessionState.epoch}|${sessionState.authenticated ? '1' : '0'}|${sessionState.identityId}|${sessionState.principalKind}`,
)

watch(
  sessionKey,
  () => {
    resetViewForSession()
    if (sessionState.authenticated) {
      void bootstrapSession()
    }
  },
  { immediate: true },
)

watch(selectedObjectKind, () => {
  const visibleSet = new Set(filteredEntities.value.map((entity) => entity.entity_id))
  selectedIds.value = selectedIds.value.filter((id) => visibleSet.has(id))
  lastSelectedIndex.value = -1
})

watch(filteredEntities, (visible) => {
  const visibleSet = new Set(visible.map((entity) => entity.entity_id))
  const pruned = selectedIds.value.filter((id) => visibleSet.has(id))
  if (pruned.length !== selectedIds.value.length) {
    selectedIds.value = pruned
  }
  if (lastSelectedIndex.value >= visible.length) {
    lastSelectedIndex.value = visible.length - 1
  }
})

watch(activeSpacePath, (path) => {
  if (hasShellSidebar && path) {
    setSelectedSpacePath(path)
  }
  selectedIds.value = []
  lastSelectedIndex.value = -1
  movePreview.value = null
  archiveConfirm.value = null
  archiveError.value = ''
  if (!archiveView.value && activeTab.value === 'claims') {
    void loadClaims(0)
  }
  refreshOverlayStore()
})

watch(
  () => [injectedRoute?.query?.space, injectedRoute?.query?.entity] as const,
  () => {
    applyRouteFocusQuery()
  },
)

watch(
  () => workspaceState.selectedSpacePath,
  (path) => {
    if (hasShellSidebar && path && path !== activeSpacePath.value) {
      activeSpacePath.value = path
      archiveView.value = false
    }
  },
)

watch(activeTab, (tab) => {
  if (!archiveView.value && tab === 'claims') {
    void loadClaims(0)
  }
})

let unsubscribeBroadcast: (() => void) | null = null
let liveRefreshTimer: ReturnType<typeof setTimeout> | null = null

function eventAffectsSpace(message: EryaBroadcast, spacePath: string): boolean {
  const event = message.record?.event as unknown as Record<string, unknown> | undefined
  if (!event) return false
  const evSpace = typeof event.space_path === 'string' ? event.space_path.trim() : ''
  if (evSpace === spacePath) return true
  if (spacePath === '/' && evSpace.startsWith('/')) return true
  if (evSpace !== '' && evSpace.startsWith(`${spacePath}/`)) return true
  const rawType = typeof event.type === 'string' ? event.type.toLowerCase() : ''
  return (
    evSpace === '' &&
    (rawType.includes('space') ||
      rawType.includes('entity') ||
      rawType.includes('claim') ||
      rawType.includes('rule') ||
      rawType.includes('revision') ||
      rawType.includes('archive') ||
      rawType.includes('move'))
  )
}

function scheduleSpaceContentRefresh(): void {
  if (liveRefreshTimer !== null) return
  liveRefreshTimer = setTimeout(() => {
    liveRefreshTimer = null
    if (!sessionState.authenticated) return
    void loadCatalog()
    if (archiveView.value) {
      void loadArchiveBin()
      void loadArchiveCount()
    } else if (activeTab.value === 'claims') {
      void loadClaims(claimOffset.value)
    }
  }, 150)
}

onMounted(() => {
  window.addEventListener('keydown', handleKeydown)
  applyRouteFocusQuery()
  unsubscribeBroadcast = onEryaBroadcast((message) => {
    if (!sessionState.authenticated) return
    if (eventAffectsSpace(message, activeSpacePath.value)) {
      scheduleSpaceContentRefresh()
    }
  })
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', handleKeydown)
  unsubscribeBroadcast?.()
  if (liveRefreshTimer !== null) {
    clearTimeout(liveRefreshTimer)
    liveRefreshTimer = null
  }
  abortAllRequests()
})
</script>

<template>
  <div class="explorer" :class="{ 'explorer--no-tree': hasShellSidebar }" data-testid="space-explorer">
    <aside
      v-if="!hasShellSidebar"
      class="explorer__tree"
      data-testid="space-tree"
      aria-label="活跃目录树"
    >
      <div class="tree__header">
        <span class="tree__title">⬡ 活跃目录</span>
        <div class="tree__header-right">
          <span class="tree__count">{{ activeSpaces.length }}</span>
          <button
            type="button"
            class="tree__create-btn"
            data-testid="create-space-btn"
            :aria-expanded="createSpaceOpen"
            @click="openCreateSpaceForm"
          >
            + 新建目录
          </button>
        </div>
      </div>
      <form
        v-if="createSpaceOpen"
        class="tree__create-form"
        data-testid="create-space-form"
        @submit.prevent="submitCreateSpace"
      >
        <input
          v-model="createSpacePath"
          type="text"
          class="tree__create-input"
          placeholder="例如 /china/shanghai"
          aria-label="新目录路径"
          data-testid="create-space-path-input"
          :disabled="createSpaceBusy"
        />
        <select
          v-model="createSpaceMode"
          class="tree__create-select"
          aria-label="Agent 档位"
          :disabled="createSpaceBusy"
        >
          <option value="">继承上级档位</option>
          <option value="READ_ONLY">只读 (READ_ONLY)</option>
          <option value="HUMAN_REVIEW">人类审阅 (HUMAN_REVIEW)</option>
          <option value="AUTOPILOT">自动巡航 (AUTOPILOT)</option>
        </select>
        <label class="tree__create-check">
          <input v-model="createSpaceVaultFence" type="checkbox" :disabled="createSpaceBusy" />
          <span>🔒 私有隔离围栏 (Vault Fence)</span>
        </label>
        <p v-if="createSpaceError" class="tree__create-error" role="alert">{{ createSpaceError }}</p>
        <div class="tree__create-actions">
          <button
            type="submit"
            class="tree__create-submit"
            data-testid="create-space-submit"
            :disabled="createSpaceBusy"
          >
            {{ createSpaceBusy ? '创建中…' : '确认创建' }}
          </button>
          <button
            type="button"
            class="tree__create-cancel"
            :disabled="createSpaceBusy"
            @click="createSpaceOpen = false"
          >
            取消
          </button>
        </div>
      </form>
      <nav class="tree__nodes">
        <button
          v-for="space in activeSpaces"
          :key="space.path"
          type="button"
          class="tree-node"
          :class="{
            'tree-node--active': !archiveView && activeSpacePath === space.path,
            'tree-node--private': (space.package_visibility || '').toUpperCase() === 'PRIVATE',
            'tree-node--drop-normal':
              dragHoverSpace === space.path && (space.package_visibility || '').toUpperCase() !== 'PRIVATE',
            'tree-node--drop-private':
              dragHoverSpace === space.path && (space.package_visibility || '').toUpperCase() === 'PRIVATE',
          }"
          :style="{ paddingLeft: `${12 + spaceDepth(space.path) * 14}px` }"
          :data-testid="`space-node-${space.path}`"
          :data-drop-hover="
            dragHoverSpace === space.path
              ? (space.package_visibility || '').toUpperCase() === 'PRIVATE'
                ? 'private'
                : 'normal'
              : ''
          "
          @click="selectActiveSpace(space.path)"
          @dragenter.prevent="onDragEnterSpace(space.path)"
          @dragover.prevent="onDragEnterSpace(space.path)"
          @dragleave="onDragLeaveSpace(space.path)"
          @drop.prevent="onDropOnSpace(space.path)"
        >
          <span class="tree-node__icon">{{ (space.package_visibility || '').toUpperCase() === 'PRIVATE' ? '🔒' : '⬡' }}</span>
          <span class="tree-node__label">{{ space.path }}</span>
          <span v-if="dragHoverSpace === space.path" class="tree-node__drop-hint" data-testid="tree-drop-hint">
            {{ (space.package_visibility || '').toUpperCase() === 'PRIVATE' ? '移入私有目录（将脱敏外部关联）' : '移入此目录' }}
          </span>
          <span v-if="(space.package_visibility || '').toUpperCase() === 'PRIVATE'" class="tree-node__badge">私有</span>
        </button>
      </nav>
      <button
        type="button"
        class="tree__bin"
        :class="{ 'tree__bin--active': archiveView, 'tree__bin--drop': dragHoverBin }"
        data-testid="archive-bin-target"
        @click="enterArchiveBin"
        @dragenter.prevent="onDragEnterBin"
        @dragover.prevent="onDragEnterBin"
        @dragleave="onDragLeaveBin"
        @drop.prevent="onDropOnBin"
      >
        🗑 归档回收站 ({{ archiveCount }}{{ archiveCountCapped ? '+' : '' }})
        <span v-if="dragHoverBin" class="tree__bin-hint" data-testid="bin-drop-hint">松开以归档所选实体</span>
      </button>
    </aside>

    <main class="explorer__main">
      <header class="explorer__header">
        <div class="explorer__path-row">
          <div class="explorer__path">
            <span class="explorer__path-label">{{ archiveView ? '回收站' : '当前目录' }}</span>
            <code data-testid="current-space-path">{{ archiveView ? '归档回收站' : activeSpacePath }}</code>
          </div>
          <div v-if="!archiveView" class="explorer__badges" data-testid="current-space-badges">
            <span class="badge" data-testid="badge-visibility">可见性：{{ spaceBadges.visibility }}</span>
            <span class="badge" data-testid="badge-agent-mode">{{ spaceBadges.agentMode }}</span>
            <span v-if="spaceBadges.vaultFence" class="badge badge--private" data-testid="badge-vault-fence">私有隔离墙已开启</span>
            <span class="badge" data-testid="badge-imports">词表引入 {{ spaceBadges.importsCount }} 项</span>
          </div>
          <button
            v-if="!archiveView"
            type="button"
            class="header-btn header-btn--danger"
            data-testid="archive-space-button"
            :disabled="activeSpacePath === '/' || catalogLoading"
            :title="activeSpacePath === '/' ? '根目录 / 不可删除或归档' : '删除当前目录（归档）'"
            @click="openArchiveSpaceConfirm"
          >
            🗑 删除目录（归档）
          </button>
        </div>

        <nav v-if="!archiveView" class="explorer__tabs" role="tablist">
          <button
            type="button"
            role="tab"
            class="explorer__tab"
            :class="{ 'explorer__tab--active': activeTab === 'entities' }"
            data-testid="tab-entities"
            :aria-selected="activeTab === 'entities'"
            @click="activeTab = 'entities'"
          >
            ⬡ 实体列表
          </button>
          <button
            type="button"
            role="tab"
            class="explorer__tab"
            :class="{ 'explorer__tab--active': activeTab === 'claims' }"
            data-testid="tab-claims"
            :aria-selected="activeTab === 'claims'"
            @click="activeTab = 'claims'"
          >
            ◇ 声明与关系
          </button>
          <button
            type="button"
            role="tab"
            class="explorer__tab"
            :class="{ 'explorer__tab--active': activeTab === 'rules' }"
            data-testid="tab-rules"
            :aria-selected="activeTab === 'rules'"
            @click="activeTab = 'rules'"
          >
            λ 推理规则
          </button>
          <button
            type="button"
            role="tab"
            class="explorer__tab"
            :class="{ 'explorer__tab--active': activeTab === 'overlays' }"
            data-testid="tab-overlays"
            :aria-selected="activeTab === 'overlays'"
            @click="activeTab = 'overlays'"
          >
            ◫ 描图纸 ({{ activeOverlayCount }})
          </button>
          <button
            type="button"
            role="tab"
            class="explorer__tab"
            :class="{ 'explorer__tab--active': activeTab === 'humans' }"
            data-testid="tab-humans"
            :aria-selected="activeTab === 'humans'"
            @click="activeTab = 'humans'"
          >
            ■ 人类用户权限
          </button>
          <button
            type="button"
            role="tab"
            class="explorer__tab"
            :class="{ 'explorer__tab--active': activeTab === 'agents' }"
            data-testid="tab-agents"
            :aria-selected="activeTab === 'agents'"
            @click="activeTab = 'agents'"
          >
            ▲ AI 助手权限
          </button>
          <button
            type="button"
            role="tab"
            class="explorer__tab"
            :class="{ 'explorer__tab--active': activeTab === 'settings' }"
            data-testid="tab-settings"
            :aria-selected="activeTab === 'settings'"
            @click="activeTab = 'settings'"
          >
            ⚙ 目录设置
          </button>
          <button
            v-if="hasShellSidebar"
            type="button"
            class="explorer__tab"
            data-testid="shell-archive-bin-btn"
            @click="enterArchiveBin"
          >
            🗑 回收站 ({{ archiveCount }}{{ archiveCountCapped ? '+' : '' }})
          </button>
        </nav>

        <nav v-else class="explorer__tabs" role="tablist">
          <button
            type="button"
            role="tab"
            class="explorer__tab"
            :class="{ 'explorer__tab--active': binTab === 'ALL' }"
            data-testid="bin-tab-ALL"
            :aria-selected="binTab === 'ALL'"
            @click="onBinTabChange('ALL')"
          >
            全部归档
          </button>
          <button
            type="button"
            role="tab"
            class="explorer__tab"
            :class="{ 'explorer__tab--active': binTab === 'SPACE' }"
            data-testid="bin-tab-SPACE"
            :aria-selected="binTab === 'SPACE'"
            @click="onBinTabChange('SPACE')"
          >
            ⊘ □ 已归档目录
          </button>
          <button
            type="button"
            role="tab"
            class="explorer__tab"
            :class="{ 'explorer__tab--active': binTab === 'ENTITY' }"
            data-testid="bin-tab-ENTITY"
            :aria-selected="binTab === 'ENTITY'"
            @click="onBinTabChange('ENTITY')"
          >
            ⊘ ⬡ 已归档实体
          </button>
          <button
            type="button"
            role="tab"
            class="explorer__tab"
            :class="{ 'explorer__tab--active': binTab === 'CLAIM' }"
            data-testid="bin-tab-CLAIM"
            :aria-selected="binTab === 'CLAIM'"
            @click="onBinTabChange('CLAIM')"
          >
            ⊘ ◇ 已撤回声明
          </button>
        </nav>

        <div v-if="clipboard && !archiveView" class="clipboard-banner" data-testid="clipboard-banner">
          <span>
            已从 <code>{{ clipboard.fromSpacePath }}</code> 剪切 {{ clipboard.ids.length }} 个实体。请选择目标目录后粘贴。
          </span>
          <button
            type="button"
            class="banner-btn"
            data-testid="clipboard-paste"
            :disabled="clipboard.fromSpacePath === activeSpacePath"
            @click="pasteClipboard"
          >
            📋 粘贴到此目录
          </button>
          <button
            type="button"
            class="banner-btn"
            data-testid="clipboard-cancel"
            @click="clipboard = null"
          >
            取消剪切 (Esc)
          </button>
        </div>
        <p v-if="notice" class="explorer__notice" data-testid="explorer-notice" role="status">
          {{ notice }}
          <button type="button" class="notice-dismiss" aria-label="关闭提示" @click="notice = ''">×</button>
        </p>
        <p v-if="catalogError" class="explorer__error" data-testid="catalog-error" role="alert">{{ catalogError }}</p>
      </header>

      <div class="explorer__workspace">
        <section class="explorer__center">
          <template v-if="archiveView">
            <p v-if="binError" class="explorer__error" data-testid="bin-error" role="alert">{{ binError }}</p>
            <ArchiveBinPane
              :items="binItems"
              :active-tab="binTab"
              :query="binQuery"
              :selected-keys="binSelectedKeys"
              :unaddressable-keys="unaddressableBinKeys"
              :loading="binLoading"
              @update:query="binQuery = $event"
              @select="onBinSelect"
              @toggle-select="onBinToggle"
              @restore-selected="restoreSelectedFromToolbar"
              @refresh="onBinSearch"
            />
          </template>
          <template v-else>
            <template v-if="activeTab === 'entities'">
              <SpaceObjectKindFilter
                v-model="selectedObjectKind"
                :counts="entityKindCounts"
              />
              <EntityExplorerTable
                :entities="filteredEntities"
                :selected-ids="selectedIds"
                :clipboard-ids="clipboard?.ids ?? []"
                :clipboard-from-space="clipboard?.fromSpacePath ?? ''"
                :current-space-path="activeSpacePath"
                :busy="moving || archiving"
                @row-click="applySelection"
                @open-entity="openEntityWiki"
                @toggle-select="toggleSelection"
                @cut="cutSelection"
                @paste="pasteClipboard"
                @archive-selected="openArchiveEntitiesConfirm"
                @drag-start="onDragStart"
                @drag-end="onDragEnd"
              />
            </template>

            <section v-else-if="activeTab === 'claims'" class="claims-pane" data-testid="claims-pane">
              <header class="claims-pane__header">
                <h3>声明与关系</h3>
                <span class="claims-pane__hint">仅展示当前目录内生效中的事实记录，可跳转至词条溯源查看完整证据链。</span>
              </header>
              <p v-if="claimsLoading" class="claims-pane__status" data-testid="claims-loading">正在加载声明记录…</p>
              <p v-else-if="claimsError" class="explorer__error" data-testid="claims-error" role="alert">{{ claimsError }}</p>
              <p v-else-if="claims.length === 0" class="claims-pane__status" data-testid="claims-empty">当前目录暂无生效中的声明记录。</p>
              <table v-else class="claims-pane__grid" data-testid="claims-table">
                <thead>
                  <tr>
                    <th>事实谓词</th>
                    <th>参数</th>
                    <th>状态</th>
                    <th>溯源</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="(claim, index) in claims" :key="claimId(claim) || index" :data-testid="`claim-row-${index}`">
                    <td>{{ claimPredicate(claim) }}</td>
                    <td>{{ claimArguments(claim) }}</td>
                    <td>{{ claimStatusLabel(claim) }}</td>
                    <td>
                      <a
                        v-if="claimEntityId(claim)"
                        :href="`/wiki/${encodeURIComponent(claimEntityId(claim))}`"
                        :data-testid="`claim-trace-${index}`"
                      >查看溯源 →</a>
                      <span v-else>—</span>
                    </td>
                  </tr>
                </tbody>
              </table>
              <footer class="claims-pane__pagination">
                <button type="button" class="pane-btn" data-testid="claims-prev" :disabled="claimOffset === 0 || claimsLoading" @click="loadClaims(Math.max(0, claimOffset - claimPageSize))">上一页</button>
                <span>第 {{ Math.floor(claimOffset / claimPageSize) + 1 }} 页</span>
                <button type="button" class="pane-btn" data-testid="claims-next" :disabled="!claimHasMore || claimsLoading" @click="loadClaims(claimNextOffset ?? claimOffset + claimPageSize)">下一页</button>
              </footer>
              <section class="relations-pane" data-testid="active-relations">
                <header class="claims-pane__header">
                  <h3>活跃关联</h3>
                  <span class="claims-pane__hint">当前目录实体与其他目录实体之间仍然生效的关联。</span>
                </header>
                <p v-if="activeRelations.length === 0" class="claims-pane__status" data-testid="relations-empty">当前目录暂无生效中的跨目录关联。</p>
                <table v-else class="claims-pane__grid" data-testid="active-relations-table">
                  <thead>
                    <tr>
                      <th>来源实体</th>
                      <th>关联实体</th>
                      <th>所在目录</th>
                    </tr>
                  </thead>
                  <tbody>
                    <tr v-for="(relation, index) in activeRelations" :key="relation.id || index" :data-testid="`relation-row-${index}`">
                      <td>{{ relation.srcName }}</td>
                      <td>{{ relation.tgtName }}</td>
                      <td>{{ relation.srcSpace }} ↔ {{ relation.tgtSpace }}</td>
                    </tr>
                  </tbody>
                </table>
              </section>
            </section>

            <SpaceRulesPane
              v-else-if="activeTab === 'rules'"
              :space-path="activeSpacePath"
              :api="api()"
              :can-govern="canGovernSpace(activeSpacePath)"
            />

            <SpaceOverlaysPane
              v-else-if="activeTab === 'overlays'"
              :space-path="activeSpacePath"
              :default-entity-id="defaultOverlayEntityId"
            />

            <MemberPermissionsPane
              v-else-if="activeTab === 'humans'"
              kind="human"
              :rows="humanRows"
            />

            <MemberPermissionsPane
              v-else-if="activeTab === 'agents'"
              kind="agent"
              :agents="agentRows"
              @save-agent="saveAgentCeiling"
            />

            <SpaceSettingsPanel
              v-else-if="activeTab === 'settings'"
              :api="settingsApi"
              :space-path="activeSpacePath"
              :catalog="catalog"
              :can-govern="canGovernSpace(activeSpacePath)"
              :current-principal-kind="callerPrincipalKind"
              @saved="onSettingsSaved"
            />
          </template>
        </section>

        <aside class="explorer__inspector" data-testid="space-inspector">
          <section
            v-if="multiRestorePlans"
            class="multi-restore-pane"
            data-testid="multi-restore-review"
          >
            <h3>批量恢复确认</h3>
            <p class="multi-restore-pane__hint">请逐项确认以下恢复方案后再执行；无法恢复的记录会被跳过并保留在回收站中。</p>
            <ul class="multi-restore-pane__list">
              <li
                v-for="plan in multiRestorePlans"
                :key="plan.key"
                :data-testid="`multi-restore-plan-${plan.key}`"
              >
                <strong>{{ plan.item.kind === 'SPACE' ? '目录' : plan.item.kind === 'ENTITY' ? '实体' : '声明' }} {{ plan.item.label || plan.item.id }}</strong>
                <span v-if="plan.canConfirm"> → {{ plan.request?.to_space_path || plan.item.space_path || '原目录' }}（{{ plan.request?.restore_local_claims ? '恢复本地事实' : '不恢复本地事实' }}）</span>
                <span v-else class="multi-restore-pane__blocked">{{ plan.reason || '当前方案不可执行' }}</span>
              </li>
            </ul>
            <p v-if="multiRestoreOutcome" class="multi-restore-pane__outcome" data-testid="multi-restore-outcome">{{ multiRestoreOutcome }}</p>
            <div class="multi-restore-pane__actions">
              <button
                type="button"
                class="pane-btn pane-btn--primary"
                data-testid="multi-restore-confirm"
                :disabled="multiRestoreBusy || !multiRestorePlans.some((plan) => plan.canConfirm)"
                @click="executeMultiRestore"
              >
                {{ multiRestoreBusy ? '正在恢复…' : '确认恢复可执行项' }}
              </button>
              <button type="button" class="pane-btn" data-testid="multi-restore-cancel" @click="cancelMultiRestore">取消</button>
            </div>
          </section>

          <MovePreviewPane
            v-else-if="movePane"
            :entity-ids="movePane.entityIds"
            :entities="allEntities"
            :from-space-path="movePane.fromSpacePath"
            :to-space-path="movePane.toSpacePath"
            :target-space="moveTargetSpace"
            :can-govern-from="canGovernMoveFrom"
            :can-govern-to="canGovernMoveTo"
            :cross-link-count="moveCrossLinkCount"
            :cross-link-incomplete="moveCrossLinkIncomplete"
            :busy="movePane.busy"
            :progress="movePane.progress"
            :outcome="movePane.outcome"
            :retry-mode="movePane.retryMode"
            @confirm="executeMove"
            @cancel="cancelMovePreview"
          />

          <ArchiveConfirmPane
            v-else-if="archiveConfirm"
            :target="archiveConfirm"
            :impact="archiveImpact"
            :impact-loading="archiveImpactLoading"
            :impact-incomplete="archiveImpactIncomplete"
            :busy="archiving"
            :error="archiveError"
            @confirm="confirmArchive"
            @cancel="cancelArchiveConfirm"
          />

          <RestorePreviewPane
            v-else-if="restoreTarget && !multiRestorePlans"
            :target="restoreTarget"
            :active-spaces="restoreActiveSpacesArray"
            :all-spaces="restoreAllSpacesList"
            :governed-space-paths="governedRestorePaths"
            :can-restore-with-parents="withParentsInfo.ok"
            :with-parents-message="'你缺少上级目录的管理权限，请选择恢复到你有管理权的其他活跃目录'"
            :restored-links-count="restoreLinksCount"
            :busy="restoreBusy"
            :restore-error="restoreError"
            :path-conflict="pathConflict"
            :unaddressable="isUnaddressable(restoreTarget)"
            @confirm="confirmRestore"
            @cancel="closeRestorePane"
            @plan-change="onRestorePlanChange"
          />

          <section v-else class="overview-pane" data-testid="inspector-overview">
            <h3>{{ archiveView ? '归档回收站说明' : '目录概览' }}</h3>
            <template v-if="archiveView">
              <p>点击左侧任一归档记录可在右侧查看停用影响与恢复方案；支持多选与拖拽归档。</p>
              <p>为保证历史回看与审计完整，所有停用内容都会保留历史记录，不提供彻底清除。</p>
            </template>
            <template v-else>
              <p>当前目录：<code>{{ activeSpacePath }}</code></p>
              <p>包括 {{ entities.length }} 个活跃实体。</p>
              <p>在实体列表中点击或使用 Ctrl/⌘ 多选、Shift 连选、Ctrl+A 全选、Ctrl+X 剪切、Ctrl+V 粘贴，也可将实体拖拽至左侧目标目录或左下角归档回收站。</p>
              <p v-if="selectedIds.length > 0">当前已选择 {{ selectedIds.length }} 个实体。</p>
            </template>
          </section>
        </aside>
      </div>
    </main>
  </div>
</template>

<style scoped>
.explorer { display: grid; grid-template-columns: 272px minmax(0, 1fr); height: 100%; min-height: 0; background: var(--erya-bg-void); color: var(--erya-text-primary); font-family: var(--erya-font-body); }
.explorer__tree { width: 272px; min-width: 272px; border-right: 1px solid var(--erya-border-strong); display: flex; flex-direction: column; min-height: 0; background: var(--erya-bg-inset); }
.tree__header { display: flex; justify-content: space-between; align-items: center; padding: 10px 12px; border-bottom: 1px solid var(--erya-border-subtle); }
.tree__title { font-family: var(--erya-font-display); font-size: 13px; font-weight: 600; }
.tree__count { font-size: 11px; color: var(--erya-text-muted); }
.tree__nodes { display: flex; flex-direction: column; overflow: auto; flex: 1; padding: 6px 0; }
.tree-node { display: flex; align-items: center; gap: 6px; text-align: left; background: transparent; border: 1px dashed transparent; color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 7px 12px; cursor: pointer; }
.tree-node:hover { background: var(--erya-bg-elevated); }
.tree-node--active { background: var(--erya-signal-ice-tint); border-left: 2px solid var(--erya-signal-ice); }
.tree-node--private { border-right: 1px dashed var(--erya-signal-crimson); }
.tree-node__icon { width: 16px; text-align: center; }
.tree-node__label { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; flex: 1; }
.tree-node__badge { font-size: 10px; border: 1px solid var(--erya-signal-crimson); color: #e4b6b8; padding: 0 4px; }
.tree-node__drop-hint { font-size: 10px; color: var(--erya-text-secondary); white-space: nowrap; }
.tree-node--drop-normal { background: var(--erya-signal-ice-tint); border: 1px dashed var(--erya-signal-ice); }
.tree-node--drop-private { background: rgba(158, 62, 66, 0.18); border: 1px dashed var(--erya-signal-crimson); }
.tree__bin { margin-top: auto; border: none; border-top: 1px solid var(--erya-border-strong); background: var(--erya-bg-inset); color: var(--erya-text-secondary); font-family: var(--erya-font-body); font-size: 12px; padding: 12px; text-align: left; cursor: pointer; }
.tree__bin:hover, .tree__bin--active { background: var(--erya-bg-elevated); color: var(--erya-text-primary); }
.tree__bin--drop { background: rgba(158, 62, 66, 0.18); color: #e4b6b8; }
.tree__bin-hint { display: block; font-size: 10px; color: #e4b6b8; margin-top: 2px; }
.explorer__main { display: flex; flex-direction: column; min-width: 0; min-height: 0; }
.explorer__header { border-bottom: 1px solid var(--erya-border-strong); padding: 10px 12px 0; position: sticky; top: 0; background: var(--erya-bg-void); z-index: 2; }
.explorer__path-row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-bottom: 8px; }
.explorer__path { display: flex; align-items: center; gap: 6px; }
.explorer__path-label { font-size: 11px; color: var(--erya-text-muted); }
.explorer__path code { font-family: var(--erya-font-mono); font-size: 13px; }
.explorer__badges { display: flex; gap: 6px; flex-wrap: wrap; flex: 1; }
.badge { font-size: 11px; border: 1px solid var(--erya-border-strong); padding: 2px 6px; color: var(--erya-text-secondary); }
.badge--private { border-color: var(--erya-signal-crimson); color: #e4b6b8; }
.header-btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 10px; cursor: pointer; margin-left: auto; }
.header-btn:disabled { opacity: 0.45; cursor: not-allowed; }
.header-btn--danger:not(:disabled) { border-color: var(--erya-signal-crimson); color: #e4b6b8; }
.explorer__tabs { display: flex; gap: 2px; flex-wrap: wrap; }
.explorer__tab { background: transparent; border: 1px solid transparent; border-bottom: none; color: var(--erya-text-secondary); font-family: var(--erya-font-body); font-size: 12px; padding: 7px 10px; cursor: pointer; }
.explorer__tab--active { color: var(--erya-text-primary); border-color: var(--erya-border-strong); background: var(--erya-bg-elevated); }
.clipboard-banner { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin: 8px 0; padding: 8px; border: 1px dashed var(--erya-signal-amber); background: var(--erya-signal-amber-tint); color: #e2cb9b; font-size: 12px; }
.clipboard-banner code { font-family: var(--erya-font-mono); }
.banner-btn { border: 1px solid var(--erya-signal-amber); background: transparent; color: #e2cb9b; font-family: var(--erya-font-body); font-size: 12px; padding: 4px 8px; cursor: pointer; }
.banner-btn:disabled { opacity: 0.45; cursor: not-allowed; }
.explorer__notice { margin: 8px 0; padding: 6px 8px; border: 1px solid var(--erya-signal-sage); background: rgba(78, 125, 110, 0.12); color: #9fc7b7; font-size: 12px; display: flex; justify-content: space-between; gap: 8px; }
.notice-dismiss { background: transparent; border: none; color: inherit; cursor: pointer; font-size: 14px; }
.explorer__error { margin: 8px 0; padding: 6px 8px; border: 1px solid var(--erya-signal-crimson); background: rgba(158, 62, 66, 0.12); color: #e4b6b8; font-size: 12px; }
.explorer__workspace { display: grid; grid-template-columns: minmax(0, 1fr) 356px; flex: 1; min-height: 0; }
.explorer__center { display: flex; flex-direction: column; min-width: 0; min-height: 0; overflow: auto; }
.explorer__inspector { width: 356px; border-left: 1px solid var(--erya-border-strong); background: var(--erya-bg-inset); overflow: auto; min-height: 0; }
.overview-pane { padding: 14px; font-size: 12px; color: var(--erya-text-secondary); display: flex; flex-direction: column; gap: 8px; }
.overview-pane h3 { margin: 0; font-family: var(--erya-font-display); font-size: 14px; color: var(--erya-text-primary); }
.overview-pane p { margin: 0; line-height: 1.55; }
.overview-pane code { font-family: var(--erya-font-mono); }
.claims-pane { display: flex; flex-direction: column; flex: 1; padding: 12px; gap: 10px; min-width: 0; overflow: auto; }
.claims-pane__header h3 { margin: 0 0 4px; font-family: var(--erya-font-display); font-size: 14px; }
.claims-pane__hint { font-size: 12px; color: var(--erya-text-secondary); }
.claims-pane__status { font-size: 12px; color: var(--erya-text-secondary); }
.claims-pane__grid { width: 100%; border-collapse: collapse; font-size: 12px; }
.claims-pane__grid th { text-align: left; padding: 8px; border-bottom: 1px solid var(--erya-border-strong); color: var(--erya-text-secondary); }
.claims-pane__grid td { padding: 8px; border-bottom: 1px solid var(--erya-border-subtle); }
.claims-pane__grid a { color: #bfe3f2; font-size: 12px; }
.claims-pane__pagination { display: flex; gap: 10px; align-items: center; font-size: 12px; color: var(--erya-text-secondary); }
.pane-btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 10px; cursor: pointer; }
.pane-btn:disabled { opacity: 0.45; cursor: not-allowed; }
.pane-btn--primary:not(:disabled) { border-color: var(--erya-signal-ice); color: #bfe3f2; }
.relations-pane { display: flex; flex-direction: column; gap: 8px; margin-top: 8px; }
.multi-restore-pane { padding: 14px; display: flex; flex-direction: column; gap: 8px; font-size: 12px; color: var(--erya-text-secondary); }
.multi-restore-pane h3 { margin: 0; font-family: var(--erya-font-display); font-size: 14px; color: var(--erya-text-primary); }
.multi-restore-pane__hint { margin: 0; line-height: 1.5; }
.multi-restore-pane__list { margin: 0; padding-left: 16px; display: flex; flex-direction: column; gap: 6px; }
.multi-restore-pane__blocked { color: #e4b6b8; }
.explorer--no-tree { grid-template-columns: minmax(0, 1fr); }
.multi-restore-pane__outcome { margin: 0; color: #9fc7b7; }
.multi-restore-pane__actions { display: flex; gap: 8px; }
.tree__header-right { display: flex; align-items: center; gap: 6px; }
.tree__create-btn { border: 1px solid var(--erya-signal-ice); background: var(--erya-signal-ice-tint); color: var(--erya-sig-ice-hi, #8db4d6); font-size: 11px; font-weight: 600; padding: 2px 7px; cursor: pointer; }
.tree__create-btn:hover { border-color: var(--erya-sig-ice-hi, #8db4d6); }
.tree__create-form { display: flex; flex-direction: column; gap: 6px; padding: 8px 10px; border-bottom: 1px solid var(--erya-border-strong); background: var(--erya-bg-surface); }
.tree__create-input, .tree__create-select { width: 100%; height: 26px; padding: 0 7px; border: 1px solid var(--erya-border-strong); background: var(--erya-bg-void); color: var(--erya-text-primary); font-family: var(--erya-font-mono); font-size: 11.5px; outline: none; }
.tree__create-input:focus, .tree__create-select:focus { border-color: var(--erya-signal-ice); }
.tree__create-check { display: flex; align-items: center; gap: 6px; font-size: 11px; color: var(--erya-text-secondary); cursor: pointer; }
.tree__create-error { margin: 0; font-size: 11px; color: var(--erya-sig-crimson-hi, #df7b7e); }
.tree__create-actions { display: flex; gap: 6px; }
.tree__create-submit { flex: 1; height: 24px; border: 1px solid var(--erya-signal-ice); background: var(--erya-signal-ice-tint); color: var(--erya-sig-ice-hi, #8db4d6); font-size: 11px; font-weight: 600; cursor: pointer; }
.tree__create-cancel { height: 24px; padding: 0 8px; border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-secondary); font-size: 11px; cursor: pointer; }
</style>
