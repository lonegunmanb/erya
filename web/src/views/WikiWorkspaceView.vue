<script setup lang="ts">
import { computed, inject, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import type {
  AsyncEvalResult,
  CatalogEntityMeta,
  CatalogResp,
  DelegationCompletionSource,
  EvalResponse,
  EvalSnapshot,
  GroundedFact,
  InboxItem,
  PackageImport,
  ProposeLinkReq,
  ScopeMode,
  ScopeRequest,
  WikiApi,
  WikiProposal,
  WikiPutResp,
  WikiReadResp,
} from '../api/wiki'
import { HttpWikiApi, isApiError, visibilityLabel } from '../api/wiki'
import { createDraftCollabApi } from '../api/draftCollab'
import { sessionState } from '../api/session'
import { setSharedCatalog, sharedCatalogState } from '../stores/catalog'
import { onEryaBroadcast, type EryaBroadcast } from '../stores/telemetry'
import {
  ERYA_SHELL_SIDEBAR_KEY,
  navigateBack,
  setSelectedSpacePath,
} from '../stores/workspace'
import DirectoryNavSidebar from '../components/common/DirectoryNavSidebar.vue'
import OverlayWikiWorkspace from '../components/overlay/OverlayWikiWorkspace.vue'
import WikiTocSidebar from '../components/wiki/WikiTocSidebar.vue'
import WikiReadPane from '../components/wiki/WikiReadPane.vue'
import WikiInspectorPane from '../components/wiki/WikiInspectorPane.vue'
import WikiHistoryDiffPane from '../components/wiki/WikiHistoryDiffPane.vue'
import WikiEditorPane from '../components/wiki/WikiEditorPane.vue'
import ProcessInstanceReplayBar from '../components/wiki/ProcessInstanceReplayBar.vue'
import ApprovalQueuePane from '../components/review/ApprovalQueuePane.vue'
import { resolveVerifiedTocHeadings, type WikiSelection } from '../components/wiki/markdown'
import { formatDisplayURI } from '../utils/eryaUri'
import { overlayState, routeOverlayId } from '../stores/overlay'

const props = withDefaults(
  defineProps<{
    api?: WikiApi
    canGovern?: boolean
    delegationCompletions?: DelegationCompletionSource
  }>(),
  { canGovern: undefined },
)

const route = useRoute()
const router = useRouter()
const hasShellSidebar = inject(ERYA_SHELL_SIDEBAR_KEY, false)
const fallbackApi = new HttpWikiApi()
const apiClient = computed<WikiApi>(() => props.api ?? fallbackApi)
const draftCollabClient = createDraftCollabApi()

const activeDraftId = ref('')
const activeDraftRev = ref(0)

const PERM_GOVERN = 4

const pendingRouteId = computed(() => {
  const raw = route.params.pendingId
  if (Array.isArray(raw)) {
    return (raw[0] ?? '').trim()
  }
  return typeof raw === 'string' ? raw.trim() : ''
})

const isPendingRoute = computed(() => pendingRouteId.value !== '')
const pendingResolvedEntityId = ref('')
const pendingRouteItem = ref<InboxItem | null>(null)
const pendingRouteNotFound = ref(false)
const pendingRouteLoading = ref(false)

const backToGraphPath = computed(() => {
  const from = typeof route.query.from === 'string' ? route.query.from : ''
  if (from !== 'graph') return ''
  const target = typeof route.query.entity === 'string' ? route.query.entity.trim() : ''
  return target ? `/graph/${encodeURIComponent(target)}` : '/graph'
})

const entityId = computed(() => {
  if (isPendingRoute.value) {
    return pendingResolvedEntityId.value
  }
  const raw = route.params.entityId
  if (Array.isArray(raw)) {
    return raw[0] ?? ''
  }
  return typeof raw === 'string' ? raw : ''
})

const overlayId = computed(() => routeOverlayId(route.query) ?? '')
const overlayActive = computed(() => overlayId.value !== '')

const wiki = ref<WikiReadResp | null>(null)
const loading = ref(false)
const notFound = ref(false)
const errorMessage = ref('')

const activeTab = ref<'read' | 'edit' | 'pending' | 'history'>('read')
const INBOX_PAGE_LIMIT = 50
const pendingItems = ref<InboxItem[]>([])
const pendingCapped = ref(false)
const pendingStatus = ref<'idle' | 'loading' | 'known' | 'error' | 'unavailable'>('idle')
const pendingGlobalScope = ref(false)
let globalInboxToken = 0
const pendingCount = computed(() =>
  pendingStatus.value === 'known' ? pendingItems.value.length : 0,
)
const pendingCountLabel = computed(() =>
  pendingCapped.value ? `${pendingCount.value}+` : `${pendingCount.value}`,
)
const historyTotal = ref(0)
const historyTotalKnown = ref(false)
const activeHeadingId = ref('')

const catalog = ref<CatalogResp | null>(null)
const catalogStatus = ref<'idle' | 'loading' | 'ready' | 'error' | 'unavailable'>('idle')
const navCatalog = computed(() => sharedCatalogState.catalog ?? catalog.value)
const navCatalogLoading = ref(false)

async function refreshNavCatalog(): Promise<void> {
  const fetcher = apiClient.value.getCatalog
  if (!fetcher || navCatalogLoading.value) {
    return
  }
  navCatalogLoading.value = true
  try {
    const response = await fetcher.call(apiClient.value, {})
    if (response) {
      catalog.value = response
      setSharedCatalog(response)
      catalogStatus.value = 'ready'
    }
  } catch {
    // Ignore manual refresh failure; sidebar retains previous state.
  } finally {
    navCatalogLoading.value = false
  }
}
const selection = ref<WikiSelection | null>(null)
const autoAcceptLinks = ref(false)
const savingSettings = ref(false)
const settingsError = ref('')
const revokeMessage = ref('')
const linkProposalOpen = ref(false)
const linkProposalForm = reactive({
  sourceSpacePath: '',
  sourceEntityId: '',
  targetSpacePath: '',
  targetEntityId: '',
  predicate: '',
  evidenceOriginSpace: '',
  evidenceClaimId: '',
  revokedLinkId: '',
  submitting: false,
  error: '',
  success: '',
})

const readPaneRef = ref<{ scrollToHeading?: (id: string) => boolean } | null>(null)
const historical = ref(false)
const asOfSeq = ref<number | null>(null)
const asOfError = ref('')
const asOfSnapshot = ref<EvalSnapshot | null>(null)
const asOfLoading = ref(false)

const evalResult = ref<EvalResponse | null>(null)
const lastEvalRequest = ref<ScopeRequest | null>(null)
const evalBusy = ref(false)
const evalError = ref('')
const conflict = ref(false)
const revalidationMessage = ref('')
const revalidationNeedsRetry = ref(false)
const delegationAdapterMissing = ref(false)

let revalidating = false
let activeLoad = 0
let activeAsOf = 0
let evalRun = 0
let revalidateRun = 0
let sessionEpoch = 0
let delegationEpoch = 0
let delegationOrigin: { epoch: number; taskId: string; request: ScopeRequest } | null = null
let wikiController: AbortController | null = null
let asOfController: AbortController | null = null
let evalController: AbortController | null = null
let revalidateController: AbortController | null = null
let unsubscribeBroadcast: (() => void) | null = null

function currentSessionKey(): string {
  return [
    sessionState.generation,
    sessionState.authenticated ? '1' : '0',
    sessionState.signOutUnconfirmed ? '1' : '0',
    sessionState.suspended ? '1' : '0',
    sessionState.identityId,
    sessionState.principalKind,
  ].join('|')
}

let lastSessionKey = currentSessionKey()

function isAbortError(error: unknown): boolean {
  return (error as { name?: string } | null)?.name === 'AbortError'
}

const ownerSpacePath = computed(() => wiki.value?.owner_space_path ?? '')

const currentObjectKind = computed(() => {
  const fromCatalog = entityRegistryEntry(catalog.value?.catalog?.entity_registry)?.object_kind
  const fromWiki = (wiki.value as (WikiReadResp & { object_kind?: string }) | null)?.object_kind
  return fromCatalog ?? fromWiki ?? ''
})

const isProcessInstance = computed(() => currentObjectKind.value === 'process_instance')

const boundProcessInfo = computed<{ defId: string; version?: number }>(() => {
  const md = wiki.value?.content_markdown ?? ''
  const match = md.match(/\[\[process_bind:([^@|\]]+)@([1-9][0-9]*)(?:\|[^\]]*)?\]\]/)
  if (match) {
    return { defId: match[1].trim(), version: Number(match[2]) }
  }
  return { defId: '', version: undefined }
})

const latestProcessDefVersion = computed<number | undefined>(() => {
  const defId = boundProcessInfo.value.defId
  if (!defId) {
    return undefined
  }
  const manifests = (
    catalog.value?.catalog as
      | { semantic_manifests?: Record<string, { process_def_id?: string; process_def_version?: number }> }
      | undefined
  )?.semantic_manifests
  if (!manifests || typeof manifests !== 'object') {
    return undefined
  }
  let maxVer: number | undefined
  for (const m of Object.values(manifests)) {
    if (m?.process_def_id === defId && typeof m.process_def_version === 'number' && m.process_def_version > 0) {
      if (maxVer === undefined || m.process_def_version > maxVer) {
        maxVer = Math.trunc(m.process_def_version)
      }
    }
  }
  return maxVer
})

const verifiedSnapshotOptions = computed<Array<{ id: string; label: string }>>(() => {
  const snaps = (
    catalog.value?.catalog as
      | { verified_snapshots?: Record<string, { snapshot_id?: string; label?: string }> }
      | undefined
  )?.verified_snapshots
  if (!snaps || typeof snaps !== 'object') {
    return []
  }
  return Object.entries(snaps).map(([key, snap]) => {
    const id = snap?.snapshot_id || key
    return { id, label: snap?.label ? `${snap.label} (${id})` : id }
  })
})

const uriCopied = ref(false)
const uriCopyFailed = ref(false)
let uriCopyTimer: ReturnType<typeof setTimeout> | null = null

const displayUri = computed(() => {
  const current = wiki.value as
    | (WikiReadResp & {
        workspace_id?: string
        canonical_uri?: string
        display_uri?: string
      })
    | null
  if (!current) {
    return ''
  }
  if (typeof current.display_uri === 'string' && current.display_uri.trim() !== '') {
    return current.display_uri.trim()
  }
  if (typeof current.canonical_uri === 'string' && current.canonical_uri.trim() !== '') {
    return current.canonical_uri.trim()
  }
  if (typeof current.workspace_id === 'string' && current.workspace_id.trim() !== '') {
    try {
      return formatDisplayURI(
        {
          workspace_id: current.workspace_id.trim(),
          kind: 'objects',
          entity_id: current.entity_id,
        },
        current.headings?.[0]?.text ?? current.entity_id,
      )
    } catch {
      return ''
    }
  }
  return ''
})

async function copyDisplayUri() {
  const target = displayUri.value
  if (!target) {
    return
  }
  if (typeof navigator === 'undefined' || typeof navigator.clipboard?.writeText !== 'function') {
    uriCopied.value = false
    if (typeof uriCopyFailed !== 'undefined') {
      uriCopyFailed.value = true
    }
    return
  }
  try {
    await navigator.clipboard.writeText(target)
    uriCopied.value = true
    if (typeof uriCopyFailed !== 'undefined') {
      uriCopyFailed.value = false
    }
    if (uriCopyTimer !== null) {
      clearTimeout(uriCopyTimer)
    }
    uriCopyTimer = setTimeout(() => {
      uriCopied.value = false
      uriCopyTimer = null
    }, 1800)
  } catch {
    uriCopied.value = false
    if (typeof uriCopyFailed !== 'undefined') {
      uriCopyFailed.value = true
    }
  }
}

function entityRegistryEntry(
  registry: Record<string, CatalogEntityMeta> | undefined,
): CatalogEntityMeta | undefined {
  if (!registry) {
    return undefined
  }
  return registry[entityId.value] ?? registry[wiki.value?.entity_id ?? '']
}

function humanPrincipalIdentity(): string {
  if (!sessionState.authenticated) {
    return ''
  }
  const identity = sessionState.identityId.trim()
  if (identity === '') {
    return ''
  }
  const kind = sessionState.principalKind.trim().toLowerCase()
  if (kind !== 'user' && kind !== 'human') {
    return ''
  }
  return identity
}

function normalizeSpacePath(path: string): string | null {
  const trimmed = path.trim()
  if (trimmed === '') {
    return null
  }
  let normalized = trimmed.startsWith('/') ? trimmed : `/${trimmed}`
  normalized = normalized.replace(/\/+/g, '/')
  if (normalized.length > 1) {
    normalized = normalized.replace(/\/+$/, '')
  }
  return normalized === '' ? null : normalized
}

function ancestorSpacePaths(path: string): string[] | null {
  const normalized = normalizeSpacePath(path)
  if (!normalized) {
    return null
  }
  if (normalized === '/') {
    return ['/']
  }
  const chain = ['/']
  let cursor = ''
  for (const segment of normalized.slice(1).split('/')) {
    if (segment === '') {
      return null
    }
    cursor += `/${segment}`
    chain.push(cursor)
  }
  return chain
}

function humanGovernanceDecision(spacePath: string): 'govern' | 'non-govern' | 'unknown' {
  const identity = humanPrincipalIdentity()
  if (!identity) {
    return 'unknown'
  }
  const spaces = catalog.value?.catalog?.spaces
  if (!spaces) {
    return 'unknown'
  }
  const chain = ancestorSpacePaths(spacePath)
  if (!chain) {
    return 'unknown'
  }
  const target = chain[chain.length - 1]
  if (!spaces[target]) {
    return 'unknown'
  }
  let mask = 0
  let complete = true
  for (let i = chain.length - 1; i >= 0; i--) {
    const path = chain[i]
    const node = spaces[path]
    if (!node) {
      complete = false
      break
    }
    const grants = node.user_grants
    if (grants) {
      const value = grants[identity]
      if (typeof value === 'number' && Number.isFinite(value)) {
        mask |= value
      }
    }
    if (path !== '/' && node.vault_fence === true) {
      complete = true
      break
    }
  }
  if ((mask & PERM_GOVERN) !== 0) {
    return 'govern'
  }
  return complete ? 'non-govern' : 'unknown'
}

function humanGovernsSpace(spacePath: string): boolean {
  return humanGovernanceDecision(spacePath) === 'govern'
}

function humanGovernsLink(linkId: string): boolean {
  if (linkId.trim() === '') {
    return false
  }
  if (props.canGovern === true) {
    return true
  }
  const catalogState = catalog.value?.catalog
  const peerLinks = catalogState?.peer_links
  const raw = peerLinks?.[linkId]
  if (!raw || typeof raw !== 'object') {
    return false
  }
  const meta = raw as Record<string, unknown>
  const registry = catalogState?.entity_registry
  const readString = (value: unknown): string =>
    typeof value === 'string' && value.trim() !== '' ? value : ''
  const endpointPath = (spaceKey: string, entityKey: string): string => {
    const direct = readString(meta[spaceKey])
    if (direct !== '') {
      return direct
    }
    const entityId = readString(meta[entityKey])
    if (entityId === '') {
      return ''
    }
    return readString(registry?.[entityId]?.owner_space_path)
  }
  const sourcePath = endpointPath('source_space_path', 'source_entity_id')
  const targetPath = endpointPath('target_space_path', 'target_entity_id')
  if (sourcePath === '' || targetPath === '') {
    return false
  }
  return humanGovernsSpace(sourcePath) || humanGovernsSpace(targetPath)
}

const isHumanAdmin = computed(() => {
  if (props.canGovern === true) {
    return true
  }
  return humanGovernsSpace(ownerSpacePath.value)
})

const canGovernNow = computed(() => isHumanAdmin.value && !historical.value)
const pendingQueueCanGovern = computed(() => !historical.value && props.canGovern !== false)

function pendingReviewScope(item: InboxItem): string {
  const space = (item.space_path ?? '').trim()
  return space !== '' ? space : ownerSpacePath.value
}

function authorizePendingItem(item: InboxItem): boolean {
  if (historical.value) return false
  if (props.canGovern === true) return true
  if (props.canGovern === false) return false
  const scope = pendingReviewScope(item)
  if (scope === '') return false
  return humanGovernsSpace(scope)
}
const wikiEditorImports = computed<PackageImport[]>(() => {
  const spaces = catalog.value?.catalog?.spaces
  if (!spaces) {
    return []
  }
  const node =
    spaces[ownerSpacePath.value] ??
    Object.values(spaces).find((item) => item?.path === ownerSpacePath.value)
  return Array.isArray(node?.imports) ? node.imports : []
})

const selectedProposalId = ref('')
const proposalDetailsMap = ref<Record<string, WikiProposal>>({})
const proposalBaseMarkdownMap = ref<Record<string, string>>({})
const proposalBaseVersionMap = ref<Record<string, number>>({})
const locallyAdoptedProposals = ref<
  Record<string, { proposal_id: string; summary: string; entity_id?: string }>
>({})
let proposalFetchSeq = 0
let proposalBaseFetchSeq = 0

const hydrationRefreshPending = ref(false)
const hydrationRefreshVersion = ref<number | null>(null)
let hydrationRefreshSeq = 0

const proposalOptions = computed(() => {
  const targetEntity = wiki.value?.entity_id ?? entityId.value
  const options: Array<{ proposal_id: string; summary: string }> = []
  const seen = new Set<string>()
  for (const entry of pendingItems.value) {
    if (entry.kind !== 'WIKI_PROPOSAL') {
      continue
    }
    if (
      entry.entity_id &&
      entry.entity_id !== entityId.value &&
      entry.entity_id !== targetEntity
    ) {
      continue
    }
    const id = entry.proposal_id ?? entry.pending_id ?? ''
    if (id === '' || seen.has(id)) {
      continue
    }
    seen.add(id)
    options.push({ proposal_id: id, summary: entry.summary ?? id })
  }
  for (const [id, adopted] of Object.entries(locallyAdoptedProposals.value)) {
    if (seen.has(id)) {
      continue
    }
    if (
      adopted.entity_id &&
      adopted.entity_id !== entityId.value &&
      adopted.entity_id !== targetEntity
    ) {
      continue
    }
    seen.add(id)
    options.push({ proposal_id: id, summary: adopted.summary || id })
  }
  return options
})

watch(
  proposalOptions,
  (options) => {
    if (options.length === 0) {
      selectedProposalId.value = ''
      return
    }
    if (!options.some((option) => option.proposal_id === selectedProposalId.value)) {
      selectedProposalId.value = options[0].proposal_id
    }
  },
  { immediate: true, deep: true },
)

const wikiProposalId = computed(() => {
  if (
    selectedProposalId.value &&
    proposalOptions.value.some((option) => option.proposal_id === selectedProposalId.value)
  ) {
    return selectedProposalId.value
  }
  return proposalOptions.value[0]?.proposal_id ?? ''
})

const selectedProposalMarkdown = computed(() => {
  const id = wikiProposalId.value
  if (id === '') {
    return ''
  }
  return proposalDetailsMap.value[id]?.proposed_markdown ?? ''
})

const selectedProposalBaseMarkdown = computed(() => {
  const id = wikiProposalId.value
  if (id === '') {
    return ''
  }
  return proposalBaseMarkdownMap.value[id] ?? ''
})

const selectedProposalBaseVersion = computed(() => {
  const id = wikiProposalId.value
  if (id === '') {
    return 0
  }
  const detail = proposalDetailsMap.value[id]
  if (detail && typeof detail.base_version === 'number') {
    return detail.base_version
  }
  return proposalBaseVersionMap.value[id] ?? 0
})

const editorPermission = computed<'govern' | 'non-govern' | 'unknown'>(() => {
  if (historical.value) {
    return 'unknown'
  }
  if (props.canGovern === true) {
    return 'govern'
  }
  if (props.canGovern === false) {
    return 'non-govern'
  }
  if (catalogStatus.value !== 'ready') {
    return 'unknown'
  }
  return humanGovernanceDecision(ownerSpacePath.value)
})

function routeQueryString(value: unknown): string {
  if (Array.isArray(value)) {
    return typeof value[0] === 'string' ? value[0] : ''
  }
  return typeof value === 'string' ? value : ''
}

function clearRouteIntent(keys: string[]): void {
  const nextQuery: Record<string, string | string[]> = {}
  for (const [key, value] of Object.entries(route.query)) {
    if (keys.includes(key)) continue
    if (typeof value === 'string') {
      nextQuery[key] = value
    } else if (Array.isArray(value)) {
      const list = value.filter((entry): entry is string => typeof entry === 'string')
      if (list.length > 0) nextQuery[key] = list
    }
  }
  void router.replace({ path: route.path, query: nextQuery, hash: route.hash })
}

function closeLinkProposal(): void {
  linkProposalOpen.value = false
  linkProposalForm.error = ''
  linkProposalForm.success = ''
}

let linkIdSeq = 0

function generateFreshLinkId(revokedId: string): string {
  let id = ''
  do {
    linkIdSeq += 1
    id = `lnk-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}-${linkIdSeq}`
  } while (id === '' || id === revokedId)
  return id
}

function consumeLinkRelaunchIntent(): void {
  const action = routeQueryString(route.query.action)
  if (action !== 'link') return
  const sourceEntity = entityId.value.trim()
  const targetEntity = routeQueryString(route.query.target).trim()
  const revokedLinkId = routeQueryString(route.query.revoked_link_id).trim()
  const registry = catalog.value?.catalog?.entity_registry
  const sourceSpace =
    routeQueryString(route.query.source_space).trim() ||
    ownerSpacePath.value.trim() ||
    (registry?.[sourceEntity]?.owner_space_path ?? '').trim()
  const targetSpace =
    routeQueryString(route.query.target_space).trim() ||
    (registry?.[targetEntity]?.owner_space_path ?? '').trim()
  const predicate = routeQueryString(route.query.predicate).trim()
  clearRouteIntent([
    'action',
    'target',
    'source_space',
    'target_space',
    'predicate',
    'revoked_link_id',
  ])
  if (
    sourceEntity === '' ||
    targetEntity === '' ||
    sourceSpace === '' ||
    targetSpace === '' ||
    sourceEntity === targetEntity
  ) {
    closeLinkProposal()
    return
  }
  linkProposalForm.sourceSpacePath = sourceSpace
  linkProposalForm.sourceEntityId = sourceEntity
  linkProposalForm.targetSpacePath = targetSpace
  linkProposalForm.targetEntityId = targetEntity
  linkProposalForm.predicate = predicate
  linkProposalForm.evidenceOriginSpace = sourceSpace
  linkProposalForm.evidenceClaimId = ''
  linkProposalForm.revokedLinkId = revokedLinkId
  linkProposalForm.submitting = false
  linkProposalForm.error = ''
  linkProposalForm.success = ''
  linkProposalOpen.value = true
}

async function submitLinkProposal(): Promise<void> {
  if (linkProposalForm.submitting) return
  linkProposalForm.error = ''
  linkProposalForm.success = ''
  const sourceSpace = linkProposalForm.sourceSpacePath.trim()
  const sourceEntity = linkProposalForm.sourceEntityId.trim()
  const targetSpace = linkProposalForm.targetSpacePath.trim()
  const targetEntity = linkProposalForm.targetEntityId.trim()
  const predicate = linkProposalForm.predicate.trim()
  const evidenceOriginSpace = linkProposalForm.evidenceOriginSpace.trim()
  const evidenceClaimId = linkProposalForm.evidenceClaimId.trim()
  if (
    sourceSpace === '' ||
    sourceEntity === '' ||
    targetSpace === '' ||
    targetEntity === '' ||
    predicate === '' ||
    evidenceOriginSpace === '' ||
    evidenceClaimId === ''
  ) {
    linkProposalForm.error = '请填写完整的关系名称与依据信息。'
    return
  }
  if (sourceEntity === targetEntity) {
    linkProposalForm.error = '关联双方不能是同一个词条。'
    return
  }
  const proposer = apiClient.value.proposeLink
  if (!proposer) {
    linkProposalForm.error = '当前环境暂不支持发起关联申请。'
    return
  }
  linkProposalForm.submitting = true
  try {
    const req: ProposeLinkReq = {
      link_id: generateFreshLinkId(linkProposalForm.revokedLinkId.trim()),
      source_space_path: sourceSpace,
      source_entity_id: sourceEntity,
      target_space_path: targetSpace,
      target_entity_id: targetEntity,
      predicate,
      evidence_origin_space: evidenceOriginSpace,
      evidence_claim_id: evidenceClaimId,
    }
    await proposer.call(apiClient.value, req)
    linkProposalForm.success = '关联申请已提交，等待相关目录管理员审核。'
  } catch (error) {
    if (isApiError(error, 403)) {
      linkProposalForm.error = '仅相关目录成员可发起关联申请。'
    } else if (isApiError(error, 409)) {
      linkProposalForm.error = '已存在相同的关联申请或关联关系。'
    } else {
      linkProposalForm.error = '提交关联申请失败，请核对填写内容后重试。'
    }
  } finally {
    linkProposalForm.submitting = false
  }
}

watch(
  () => [route.query.tab, wiki.value, loading.value, editorPermission.value, historical.value] as const,
  ([tab, currentWiki, isLoading, permission]) => {
    if (tab !== 'edit') return
    if (!currentWiki || isLoading || permission === 'unknown' || historical.value) return
    activeTab.value = 'edit'
    clearRouteIntent(['tab'])
  },
  { immediate: true },
)

watch(
  () => [route.query.action, wiki.value] as const,
  ([action, currentWiki]) => {
    if (action !== 'link' || !currentWiki) return
    consumeLinkRelaunchIntent()
  },
  { immediate: true },
)

async function handleEditorPublished(
  response: WikiPutResp,
  meta?: { draftSaved?: boolean },
): Promise<void> {
  if (!wiki.value) {
    return
  }
  const id = entityId.value
  const sess = sessionEpoch
  const token = activeLoad
  if (response.proposal) {
    const proposal = response.proposal
    if (proposal.proposal_id) {
      selectedProposalId.value = proposal.proposal_id
      locallyAdoptedProposals.value = {
        ...locallyAdoptedProposals.value,
        [proposal.proposal_id]: {
          proposal_id: proposal.proposal_id,
          summary: proposal.summary ?? proposal.proposal_id,
          entity_id: wiki.value.entity_id,
        },
      }
      if (
        !pendingItems.value.some(
          (entry) => (entry.proposal_id ?? entry.pending_id) === proposal.proposal_id,
        )
      ) {
        pendingItems.value = [
          ...pendingItems.value,
          {
            kind: 'WIKI_PROPOSAL',
            space_path: wiki.value.owner_space_path,
            entity_id: wiki.value.entity_id,
            proposal_id: proposal.proposal_id,
            summary: proposal.summary,
            retract_links: proposal.retract_links,
            pending_ledger_adds: proposal.pending_ledger_adds,
          },
        ]
        pendingStatus.value = 'known'
      }
      void loadProposals(id, token, sess)
      void loadProposalBase(proposal.proposal_id, token, sess)
    }
    wiki.value = {
      ...wiki.value,
      has_user_draft: meta?.draftSaved === true,
    }
    return
  }
  if (!response.document) {
    return
  }
  const document = response.document
  hydrationRefreshVersion.value = document.version
  hydrationRefreshPending.value = true
  await refreshCommittedWiki(document.version)
}

async function refreshCommittedWiki(version: number): Promise<void> {
  const id = entityId.value
  const sess = sessionEpoch
  const token = activeLoad
  if (id === '' || !wiki.value) {
    return
  }
  const seq = ++hydrationRefreshSeq
  hydrationRefreshVersion.value = version
  hydrationRefreshPending.value = true
  try {
    const fresh = await apiClient.value.getWiki(id, { version })
    if (
      sess !== sessionEpoch ||
      token !== activeLoad ||
      id !== entityId.value ||
      seq !== hydrationRefreshSeq
    ) {
      return
    }
    if (!fresh || fresh.entity_id !== id) {
      return
    }
    if (wiki.value && wiki.value.version > fresh.version) {
      if (wiki.value.version >= (hydrationRefreshVersion.value ?? version)) {
        hydrationRefreshPending.value = false
      }
      return
    }
    wiki.value = fresh
    hydrationRefreshPending.value = false
  } catch {
    if (
      sess !== sessionEpoch ||
      token !== activeLoad ||
      id !== entityId.value ||
      seq !== hydrationRefreshSeq
    ) {
      return
    }
    hydrationRefreshPending.value = true
  }
}

async function retryCommittedHydration(): Promise<void> {
  if (hydrationRefreshVersion.value === null) {
    return
  }
  await refreshCommittedWiki(hydrationRefreshVersion.value)
}

function handleEditorSavedDraft(): void {
  if (wiki.value) {
    wiki.value = { ...wiki.value, has_user_draft: true }
  }
}

async function handleEditorReload(): Promise<void> {
  const id = entityId.value
  if (id === '') {
    return
  }
  const sess = sessionEpoch
  const token = activeLoad
  try {
    const response = await apiClient.value.getWiki(id)
    if (sess !== sessionEpoch || token !== activeLoad || id !== entityId.value) {
      return
    }
    wiki.value = response
    hydrationRefreshPending.value = false
    activeTab.value = 'edit'
  } catch {
    if (sess !== sessionEpoch || token !== activeLoad || id !== entityId.value) {
      return
    }
    activeTab.value = 'edit'
  }
}

async function loadProposals(
  id: string,
  token: number,
  sess: number,
  signal?: AbortSignal,
): Promise<void> {
  const api = apiClient.value
  if (!api || typeof api.listProposals !== 'function') {
    return
  }
  const seq = ++proposalFetchSeq
  try {
    const response = await api.listProposals({ entity_id: id }, { signal })
    if (
      !isCurrentLoad(token, sess, id) ||
      seq !== proposalFetchSeq
    ) {
      return
    }
    const map: Record<string, WikiProposal> = {}
    for (const proposal of response?.proposals ?? []) {
      if (proposal && proposal.proposal_id) {
        map[proposal.proposal_id] = proposal
      }
    }
    proposalDetailsMap.value = map
  } catch {
    if (!isCurrentLoad(token, sess, id) || seq !== proposalFetchSeq) {
      return
    }
    proposalDetailsMap.value = {}
  }
}

async function loadProposalBase(
  proposalId?: string,
  tokenArg?: number,
  sessArg?: number,
): Promise<void> {
  const pid = proposalId ?? wikiProposalId.value
  if (pid === '') {
    return
  }
  const detail = proposalDetailsMap.value[pid]
  if (!detail) {
    return
  }
  const baseVersion = typeof detail.base_version === 'number' ? detail.base_version : 0
  if (
    proposalBaseMarkdownMap.value[pid] !== undefined &&
    proposalBaseVersionMap.value[pid] === baseVersion
  ) {
    return
  }
  if (baseVersion <= 0) {
    proposalBaseMarkdownMap.value = { ...proposalBaseMarkdownMap.value, [pid]: '' }
    proposalBaseVersionMap.value = { ...proposalBaseVersionMap.value, [pid]: 0 }
    return
  }
  const id = entityId.value
  const sess = sessArg ?? sessionEpoch
  const token = tokenArg ?? activeLoad
  const seq = ++proposalBaseFetchSeq
  try {
    const baseDoc = await apiClient.value.getWiki(id, { version: baseVersion })
    if (
      !isCurrentLoad(token, sess, id) ||
      seq !== proposalBaseFetchSeq ||
      (proposalId === undefined && wikiProposalId.value !== pid)
    ) {
      return
    }
    proposalBaseMarkdownMap.value = {
      ...proposalBaseMarkdownMap.value,
      [pid]: baseDoc?.content_markdown ?? '',
    }
    proposalBaseVersionMap.value = {
      ...proposalBaseVersionMap.value,
      [pid]: baseVersion,
    }
  } catch {
    if (
      !isCurrentLoad(token, sess, id) ||
      seq !== proposalBaseFetchSeq ||
      (proposalId === undefined && wikiProposalId.value !== pid)
    ) {
      return
    }
  }
}

watch(
  () => [wikiProposalId.value, proposalDetailsMap.value[wikiProposalId.value]] as const,
  ([pid]) => {
    if (pid === '') {
      return
    }
    void loadProposalBase(pid)
  },
  { immediate: true },
)

const canRevokeSelectedLink = computed(
  () => !historical.value && humanGovernsLink(selection.value?.linkId ?? ''),
)

const verifiedHeadings = computed(() =>
  resolveVerifiedTocHeadings(wiki.value?.content_markdown ?? '', wiki.value?.headings),
)

const settingsKnown = computed(() => {
  if (catalogStatus.value === 'ready') {
    const registry = catalog.value?.catalog?.entity_registry
    return Boolean(entityRegistryEntry(registry))
  }
  return props.canGovern === true
})

const displayName = computed(() => {
  const current = wiki.value
  if (!current) {
    return ''
  }
  return (
    current.entities[entityId.value]?.name ??
    current.entities[current.entity_id]?.name ??
    current.entity_id
  )
})

const visibility = computed(() => {
  const current = wiki.value
  if (!current) {
    return visibilityLabel('INTERNAL')
  }
  const entity = current.entities[entityId.value] ?? current.entities[current.entity_id]
  return visibilityLabel(entity?.visibility ?? 'INTERNAL')
})

const inspectorFacts = computed<GroundedFact[]>(() => {
  const snapshot = historical.value
    ? asOfSnapshot.value
    : (evalResult.value?.snapshot ?? null)
  if (!snapshot) {
    return []
  }
  if (Array.isArray(snapshot.ordered_facts) && snapshot.ordered_facts.length > 0) {
    return snapshot.ordered_facts
  }
  return Object.values(snapshot.facts ?? {})
})

const pendingTabLabel = computed(() => {
  switch (pendingStatus.value) {
    case 'known':
      return `待审核 (${pendingCountLabel.value})`
    case 'loading':
    case 'idle':
      return '待审核 (加载中)'
    case 'error':
      return '待审核 (不可用)'
    default:
      return '待审核'
  }
})

const historicalToggleTitle = computed(() => {
  if (historical.value) {
    return '历史回看模式下不可修改设置'
  }
  if (!isHumanAdmin.value) {
    return '仅目录人类管理员可切换'
  }
  return '自动接收外部关联'
})

function resetForEntity(): void {
  wiki.value = null
  notFound.value = false
  errorMessage.value = ''
  activeDraftId.value = ''
  activeDraftRev.value = 0
  activeTab.value = route.query.tab === 'edit' ? 'edit' : 'read'
  pendingItems.value = []
  pendingCapped.value = false
  pendingStatus.value = 'idle'
  pendingGlobalScope.value = false
  globalInboxToken += 1
  linkProposalOpen.value = false
  selectedProposalId.value = ''
  proposalDetailsMap.value = {}
  proposalBaseMarkdownMap.value = {}
  proposalBaseVersionMap.value = {}
  locallyAdoptedProposals.value = {}
  proposalFetchSeq += 1
  proposalBaseFetchSeq += 1
  hydrationRefreshSeq += 1
  hydrationRefreshPending.value = false
  hydrationRefreshVersion.value = null
  historyTotal.value = 0
  historyTotalKnown.value = false
  activeHeadingId.value = ''
  catalog.value = null
  catalogStatus.value = 'idle'
  selection.value = null
  autoAcceptLinks.value = false
  savingSettings.value = false
  settingsError.value = ''
  revokeMessage.value = ''
  historical.value = false
  asOfSeq.value = null
  asOfError.value = ''
  asOfSnapshot.value = null
  asOfLoading.value = false
  evalResult.value = null
  lastEvalRequest.value = null
  evalBusy.value = false
  evalError.value = ''
  conflict.value = false
  revalidationMessage.value = ''
  revalidationNeedsRetry.value = false
  delegationAdapterMissing.value = false
  delegationOrigin = null
}

function abortAll(): void {
  wikiController?.abort()
  wikiController = null
  asOfController?.abort()
  asOfController = null
  evalController?.abort()
  evalController = null
  revalidateController?.abort()
  revalidateController = null
}

function isCurrentLoad(token: number, sess: number, id: string): boolean {
  return token === activeLoad && sess === sessionEpoch && id === entityId.value
}

async function loadWiki(): Promise<void> {
  sessionEpoch += 1
  const sess = sessionEpoch
  activeLoad += 1
  const token = activeLoad
  activeAsOf += 1
  evalRun += 1
  revalidateRun += 1
  delegationEpoch += 1
  delegationOrigin = null
  abortAll()
  revalidating = false
  resetForEntity()
  const id = entityId.value
  if (id === '') {
    loading.value = false
    return
  }
  loading.value = true
  wikiController = new AbortController()
  const signal = wikiController.signal
  try {
    const response = await apiClient.value.getWiki(id, { signal })
    if (!isCurrentLoad(token, sess, id)) {
      return
    }
    wiki.value = response
    void loadCatalog(id, token, sess, signal)
    void loadInbox(id, token, sess, signal)
  } catch (error) {
    if (!isCurrentLoad(token, sess, id) || isAbortError(error)) {
      return
    }
    const requestedDraftId =
      typeof route.query.draft_id === 'string' ? route.query.draft_id.trim() : ''
    const wantsDraftEdit =
      isApiError(error, 404) && (requestedDraftId !== '' || route.query.tab === 'edit')
    if (wantsDraftEdit) {
      try {
        const draft = requestedDraftId
          ? await draftCollabClient.getDraftById(requestedDraftId, { signal })
          : await draftCollabClient.getDraftByEntity(id, { signal })
        if (!isCurrentLoad(token, sess, id)) {
          return
        }
        const entityMatches = draft.entity_id === id
        const draftIdMatches = !requestedDraftId || draft.draft_id === requestedDraftId
        if (entityMatches && draftIdMatches) {
          const md = typeof draft.content_markdown === 'string' ? draft.content_markdown : ''
          const headingMatch = md.match(/^#\s+(.+)$/m)
          const title = headingMatch?.[1]?.trim() || id
          activeDraftId.value = draft.draft_id
          activeDraftRev.value = typeof draft.draft_rev === 'number' ? draft.draft_rev : 0
          activeTab.value = 'edit'
          notFound.value = false
          errorMessage.value = ''
          wiki.value = {
            entity_id: id,
            owner_space_path: '',
            version: 0,
            content_markdown: md,
            headings: [],
            has_redacted_content: false,
            has_user_draft: true,
            entities: {
              [id]: { name: title, visibility: 'INTERNAL', space_path: '' },
            },
            claims: {},
            links: {},
            observations: {},
          }
          void loadCatalog(id, token, sess, signal)
          return
        }
      } catch (draftError) {
        if (!isCurrentLoad(token, sess, id) || isAbortError(draftError)) {
          return
        }
      }
    }
    const isHistoricalVersionReq =
      typeof route.query.version === 'string' && route.query.version.trim() !== ''
    const hasDraftQuery =
      typeof route.query.draft_id === 'string' && route.query.draft_id.trim() !== ''
    if (
      isApiError(error, 404) &&
      !isHistoricalVersionReq &&
      !hasDraftQuery &&
      typeof apiClient.value.getCatalog === 'function'
    ) {
      try {
        const freshCatalog = await apiClient.value.getCatalog({ signal })
        if (!isCurrentLoad(token, sess, id)) {
          return
        }
        catalog.value = freshCatalog ?? null
        if (freshCatalog) {
          setSharedCatalog(freshCatalog)
        }
        catalogStatus.value = 'ready'
        const meta = freshCatalog?.catalog?.entity_registry?.[id]
        if (meta && !meta.archived) {
          autoAcceptLinks.value = meta.auto_accept_links === true
          notFound.value = false
          errorMessage.value = ''
          wiki.value = {
            entity_id: id,
            owner_space_path: meta.owner_space_path || '',
            version: 0,
            content_markdown: '',
            headings: [],
            has_redacted_content: false,
            has_user_draft: false,
            entities: {
              [id]: {
                name: id,
                visibility: meta.visibility || 'INTERNAL',
                space_path: meta.owner_space_path || '',
              },
            },
            claims: {},
            links: {},
            observations: {},
          }
          void loadInbox(id, token, sess, signal)
          return
        }
      } catch (catError) {
        if (!isCurrentLoad(token, sess, id) || isAbortError(catError)) {
          return
        }
      }
    }
    wiki.value = null
    if (isApiError(error, 404) || isApiError(error, 403)) {
      notFound.value = true
      errorMessage.value = ''
    } else {
      errorMessage.value = '加载词条失败，请稍后重试'
    }
  } finally {
    if (token === activeLoad && sess === sessionEpoch) {
      loading.value = false
    }
  }
}

async function loadCatalog(
  id: string,
  token: number,
  sess: number,
  signal: AbortSignal,
): Promise<void> {
  const fetcher = apiClient.value.getCatalog
  if (!fetcher) {
    catalogStatus.value = 'unavailable'
    catalog.value = null
    return
  }
  catalogStatus.value = 'loading'
  try {
    const response = await fetcher.call(apiClient.value, { signal })
    if (!isCurrentLoad(token, sess, id)) {
      return
    }
    catalog.value = response ?? null
    if (response) {
      setSharedCatalog(response)
    }
    catalogStatus.value = 'ready'
    const entry = entityRegistryEntry(response?.catalog?.entity_registry)
    autoAcceptLinks.value = entry?.auto_accept_links === true
  } catch (error) {
    if (!isCurrentLoad(token, sess, id) || isAbortError(error)) {
      return
    }
    catalog.value = null
    catalogStatus.value = 'error'
    autoAcceptLinks.value = false
  }
}

async function loadInbox(
  id: string,
  token: number,
  sess: number,
  signal: AbortSignal,
): Promise<void> {
  const fetcher = apiClient.value.getInbox
  if (!fetcher) {
    pendingStatus.value = 'unavailable'
    pendingCapped.value = false
    pendingItems.value = []
    return
  }
  pendingGlobalScope.value = false
  pendingStatus.value = 'loading'
  try {
    const response = await fetcher.call(
      apiClient.value,
      { entity_id: id, limit: INBOX_PAGE_LIMIT },
      { signal },
    )
    if (!isCurrentLoad(token, sess, id)) {
      return
    }
    const items = Array.isArray(response?.items) ? [...response.items] : []
    for (const adopted of Object.values(locallyAdoptedProposals.value)) {
      if (adopted.entity_id && adopted.entity_id !== id) {
        continue
      }
      if (
        items.some(
          (entry) =>
            entry.kind === 'WIKI_PROPOSAL' &&
            (entry.proposal_id ?? entry.pending_id) === adopted.proposal_id,
        )
      ) {
        continue
      }
      items.push({
        kind: 'WIKI_PROPOSAL',
        space_path: wiki.value?.owner_space_path ?? '',
        entity_id: id,
        proposal_id: adopted.proposal_id,
        summary: adopted.summary,
      })
    }
    pendingItems.value = items
    pendingCapped.value = pendingItems.value.length >= INBOX_PAGE_LIMIT
    pendingStatus.value = 'known'
    void loadProposals(id, token, sess, signal)
  } catch (error) {
    if (!isCurrentLoad(token, sess, id) || isAbortError(error)) {
      return
    }
    pendingItems.value = []
    pendingCapped.value = false
    pendingStatus.value = 'error'
  }
}

async function onToggleAutoAccept(event: Event): Promise<void> {
  const target = event.target as HTMLInputElement | null
  if (!target) {
    return
  }
  const desired = target.checked
  if (
    !wiki.value ||
    savingSettings.value ||
    !canGovernNow.value ||
    !settingsKnown.value
  ) {
    target.checked = autoAcceptLinks.value
    return
  }
  const sess = sessionEpoch
  const loadToken = activeLoad
  const targetId = wiki.value.entity_id || entityId.value
  const ownerPath = wiki.value.owner_space_path
  savingSettings.value = true
  settingsError.value = ''
  try {
    await apiClient.value.updateEntitySettings(targetId, {
      space_path: ownerPath,
      auto_accept_links: desired,
    })
    if (sess !== sessionEpoch || loadToken !== activeLoad || historical.value) {
      return
    }
    autoAcceptLinks.value = desired
    const registration = catalog.value?.catalog?.entity_registry?.[targetId]
    if (registration) {
      registration.auto_accept_links = desired
    }
  } catch (error) {
    if (sess !== sessionEpoch || loadToken !== activeLoad) {
      return
    }
    target.checked = autoAcceptLinks.value
    if (isApiError(error, 403) || isApiError(error, 404)) {
      settingsError.value = '仅目录人类管理员可修改此设置'
    } else {
      settingsError.value = '保存自动接收外部关联设置失败，请稍后重试'
    }
  } finally {
    if (sess === sessionEpoch && loadToken === activeLoad) {
      savingSettings.value = false
    }
  }
}

function scrollToHeading(headingId: string): void {
  if (!verifiedHeadings.value.some((heading) => heading.id === headingId)) {
    return
  }
  const pane = readPaneRef.value
  if (pane?.scrollToHeading && pane.scrollToHeading(headingId)) {
    activeHeadingId.value = headingId
    return
  }
  const element = document.getElementById(headingId)
  if (element && typeof element.scrollIntoView === 'function') {
    element.scrollIntoView({ behavior: 'smooth', block: 'start' })
    activeHeadingId.value = headingId
  }
}

function handleSelection(next: WikiSelection): void {
  selection.value = next
}

function handleHeadingActive(id: string): void {
  if (id !== '') {
    activeHeadingId.value = id
  }
}

async function applyAsOf(seq: number): Promise<void> {
  if (!wiki.value || !Number.isFinite(seq) || seq < 0) {
    return
  }
  asOfController?.abort()
  activeAsOf += 1
  const token = activeAsOf
  const sess = sessionEpoch
  const id = entityId.value
  const owner = wiki.value.owner_space_path

  evalRun += 1
  revalidateRun += 1
  evalController?.abort()
  evalController = null
  revalidateController?.abort()
  revalidateController = null
  revalidating = false
  evalBusy.value = false
  evalError.value = ''
  conflict.value = false
  revalidationMessage.value = ''
  revalidationNeedsRetry.value = false
  delegationAdapterMissing.value = false

  historical.value = true
  asOfSeq.value = seq
  asOfError.value = ''
  asOfSnapshot.value = null
  asOfLoading.value = true
  asOfController = new AbortController()
  const signal = asOfController.signal
  try {
    const response = await apiClient.value.querySpace(
      {
        space_path: owner,
        kind: 'EVAL_SNAPSHOT',
        eval_opts: { AsOfSeq: seq },
      },
      { signal },
    )
    if (
      token !== activeAsOf ||
      sess !== sessionEpoch ||
      id !== entityId.value ||
      !historical.value ||
      asOfSeq.value !== seq
    ) {
      return
    }
    const snapshot = response?.snapshot
    if (
      !snapshot ||
      typeof snapshot.as_of_seq !== 'number' ||
      snapshot.as_of_seq !== seq
    ) {
      asOfSnapshot.value = null
      asOfError.value = '未能获取该版本序号对应的历史快照，请确认版本序号后重试'
      return
    }
    asOfSnapshot.value = snapshot
  } catch (error) {
    if (
      token !== activeAsOf ||
      sess !== sessionEpoch ||
      id !== entityId.value ||
      isAbortError(error)
    ) {
      return
    }
    asOfSnapshot.value = null
    asOfError.value = '加载历史快照失败，请稍后重试'
  } finally {
    if (token === activeAsOf && sess === sessionEpoch) {
      asOfLoading.value = false
    }
  }
}

function backToLatest(): void {
  asOfController?.abort()
  asOfController = null
  activeAsOf += 1
  historical.value = false
  asOfSeq.value = null
  asOfError.value = ''
  asOfSnapshot.value = null
  asOfLoading.value = false
}

function isCurrentEval(run: number, sess: number, id: string, loadToken: number): boolean {
  return (
    run === evalRun &&
    sess === sessionEpoch &&
    loadToken === activeLoad &&
    id === entityId.value &&
    !historical.value
  )
}

async function executeEval(
  request: ScopeRequest,
  options: { silent?: boolean } = {},
): Promise<void> {
  if (historical.value || evalBusy.value) {
    return
  }
  const sess = sessionEpoch
  const id = entityId.value
  const loadToken = activeLoad
  evalRun += 1
  const run = evalRun
  delegationEpoch += 1
  delegationOrigin = null
  revalidateRun += 1
  revalidateController?.abort()
  revalidateController = null
  revalidating = false
  evalResult.value = null
  evalController?.abort()
  evalController = new AbortController()
  const signal = evalController.signal
  evalBusy.value = true
  evalError.value = ''
  delegationAdapterMissing.value = false
  if (!options.silent) {
    conflict.value = false
  }
  revalidationMessage.value = ''
  revalidationNeedsRetry.value = false
  lastEvalRequest.value = request
  try {
    const response = await apiClient.value.evalScope(request, { signal })
    if (!isCurrentEval(run, sess, id, loadToken)) {
      return
    }
    evalResult.value = response
    lastEvalRequest.value = request
    if (response.status === 'DELEGATED_TO_NIB') {
      delegationOrigin = {
        epoch: delegationEpoch,
        taskId: response.delegation_task_id ?? '',
        request: lastEvalRequest.value ?? request,
      }
    }
  } catch (error) {
    if (!isCurrentEval(run, sess, id, loadToken) || isAbortError(error)) {
      return
    }
    if (isApiError(error, 409)) {
      conflict.value = true
      evalError.value = ''
    } else if (isApiError(error, 403) || isApiError(error, 404)) {
      evalError.value = '当前无权推演该范围，请确认访问权限'
    } else {
      evalError.value = '推演失败，请稍后重试'
    }
  } finally {
    if (run === evalRun && sess === sessionEpoch) {
      evalBusy.value = false
    }
  }
}

async function runEval(payload: { mode: ScopeMode; maxHops: number }): Promise<void> {
  if (historical.value || !wiki.value || evalBusy.value) {
    return
  }
  revalidateRun += 1
  revalidateController?.abort()
  revalidateController = null
  revalidating = false
  const request: ScopeRequest = {
    mode: payload.mode,
    viewer_space_path: wiki.value.owner_space_path,
    root_entity_ids: payload.mode === 'ROOTS' ? [entityId.value] : undefined,
    budget: {
      max_hops: payload.maxHops,
      max_facts_read: 2000,
      max_visited_entities: 256,
      max_edges_read: 1024,
    },
  }
  await executeEval(request)
}

function retryEval(): void {
  if (historical.value || evalBusy.value) {
    return
  }
  if (lastEvalRequest.value) {
    void executeEval(lastEvalRequest.value)
    return
  }
  void runEval({ mode: 'ROOTS', maxHops: 3 })
}

function delegationEventTaskId(message: EryaBroadcast): string {
  const event = message.record?.event as unknown as Record<string, unknown> | undefined
  if (!event) {
    return ''
  }
  for (const key of ['target_id', 'task_id', 'delegation_task_id']) {
    const value = event[key]
    if (typeof value === 'string' && value.trim() !== '') {
      return value.trim()
    }
  }
  const payload = event.payload
  if (payload && typeof payload === 'object') {
    const record = payload as Record<string, unknown>
    for (const key of ['task_id', 'delegation_task_id', 'target_id']) {
      const value = record[key]
      if (typeof value === 'string' && value.trim() !== '') {
        return value.trim()
      }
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
  for (const id of result.manifest?.root_entity_ids ?? []) {
    referenced.add(id)
  }
  if (currentId) {
    referenced.add(currentId)
  }
  for (const fact of Object.values(result.snapshot?.facts ?? {})) {
    for (const arg of fact.args ?? []) {
      if (arg.includes(':')) {
        referenced.add(arg)
      }
    }
  }
  return [...referenced]
}

function isCurrentRevalidation(
  run: number,
  sess: number,
  id: string,
  loadToken: number,
  taskId: string,
  epoch: number,
  originRequest: ScopeRequest,
): boolean {
  const origin = delegationOrigin
  const currentTaskId = evalResult.value?.delegation_task_id ?? ''
  return (
    run === revalidateRun &&
    sess === sessionEpoch &&
    loadToken === activeLoad &&
    id === entityId.value &&
    !historical.value &&
    origin !== null &&
    origin.epoch === epoch &&
    origin.epoch === delegationEpoch &&
    origin.request === originRequest &&
    evalResult.value?.status === 'DELEGATED_TO_NIB' &&
    (currentTaskId === taskId || currentTaskId === '') &&
    (origin.taskId === taskId || origin.taskId === '')
  )
}

function revalidationRequestWithReplayBudget(
  request: ScopeRequest,
  completed: AsyncEvalResult,
): ScopeRequest {
  const replayBudget = completed.replay_manifest?.budget
  if (!replayBudget) {
    return request
  }
  return {
    ...request,
    ...(Array.isArray(request.root_entity_ids)
      ? { root_entity_ids: [...request.root_entity_ids] }
      : {}),
    budget: { ...(request.budget ?? {}), ...replayBudget },
  }
}

async function revalidateDelegated(eventTaskId: string): Promise<void> {
  if (historical.value) {
    return
  }
  const result = evalResult.value
  const origin = delegationOrigin
  const request = origin?.request ?? lastEvalRequest.value
  const activeTaskId = result?.delegation_task_id ?? ''
  if (
    !result ||
    result.status !== 'DELEGATED_TO_NIB' ||
    !request ||
    !origin ||
    revalidating ||
    origin.epoch !== delegationEpoch ||
    origin.request !== lastEvalRequest.value
  ) {
    return
  }
  const originTaskId = origin.taskId || activeTaskId
  if (eventTaskId === '' && originTaskId === '') {
    return
  }
  if (eventTaskId !== '' && originTaskId !== '' && eventTaskId !== originTaskId) {
    return
  }
  if (activeTaskId !== '' && originTaskId !== '' && activeTaskId !== originTaskId) {
    return
  }
  const sess = sessionEpoch
  const id = entityId.value
  const loadToken = activeLoad
  const taskId = activeTaskId || originTaskId || eventTaskId
  const epoch = origin.epoch
  const originRequest = origin.request
  const run = ++revalidateRun
  revalidationMessage.value = ''
  revalidationNeedsRetry.value = false
  delegationAdapterMissing.value = false
  revalidating = true
  try {
    const completed = await resolveDelegationResult(taskId)
    if (!isCurrentRevalidation(run, sess, id, loadToken, taskId, epoch, originRequest)) {
      return
    }
    if (!completed) {
      delegationAdapterMissing.value = true
      revalidationMessage.value =
        '后台任务已完成，但客户端未取回完整推演结果，暂时无法应用；请等待适配器结果后重试'
      revalidationNeedsRetry.value = false
      return
    }
    const currentRequest = revalidationRequestWithReplayBudget(request, completed)
    const asyncResult: AsyncEvalResult = {
      prior_manifest: completed.prior_manifest ?? result.manifest,
      referenced_entity_ids:
        Array.isArray(completed.referenced_entity_ids) &&
        completed.referenced_entity_ids.length > 0
          ? completed.referenced_entity_ids
          : referencedEntityIds(result, id),
      snapshot: completed.snapshot,
    }
    if (completed.replay_manifest) {
      asyncResult.replay_manifest = completed.replay_manifest
    }
    revalidateController?.abort()
    revalidateController = new AbortController()
    const response = await apiClient.value.revalidate(currentRequest, asyncResult, {
      signal: revalidateController.signal,
    })
    if (!isCurrentRevalidation(run, sess, id, loadToken, taskId, epoch, originRequest)) {
      return
    }
    if (response.verdict === 'VALID') {
      if (!completed.snapshot) {
        revalidationMessage.value = '推演结果校验通过，但缺少可展示的快照；请重新推演'
        revalidationNeedsRetry.value = true
        return
      }
      const manifest = completed.replay_manifest
      if (!manifest || manifest.complete !== true || manifest.coverage_status !== 'COMPLETE') {
        revalidationMessage.value = '推演结果校验通过，但缺少完整回放清单，请重新推演'
        revalidationNeedsRetry.value = true
        return
      }
      evalResult.value = {
        ...result,
        status: 'COMPLETE',
        publishable: true,
        manifest,
        snapshot: completed.snapshot,
        retry_hint: undefined,
      }
      revalidationMessage.value = '后台深度推演已完成，结果校验通过'
    } else if (response.verdict === 'STALE_MUST_REEVAL') {
      lastEvalRequest.value = currentRequest
      revalidationMessage.value = '推演期间数据已有更新，点击重新计算'
      revalidationNeedsRetry.value = true
    } else if (response.verdict === 'PERMISSION_DENIED') {
      evalResult.value = null
      lastEvalRequest.value = null
      delegationOrigin = null
      const reloadId = id
      const reloadPromise = loadWiki()
      const reloadSess = sessionEpoch
      const reloadLoad = activeLoad
      const reloadEvalRun = evalRun
      const reloadEntity = entityId.value
      await reloadPromise
      if (
        reloadSess === sessionEpoch &&
        reloadLoad === activeLoad &&
        reloadEvalRun === evalRun &&
        reloadEntity === entityId.value &&
        reloadId === entityId.value &&
        !historical.value
      ) {
        revalidationMessage.value = '权限已变更，已按当前权限重新加载'
      }
    } else {
      revalidationMessage.value = '推演结果需要重新校验'
      revalidationNeedsRetry.value = true
    }
  } catch (error) {
    if (!isCurrentRevalidation(run, sess, id, loadToken, taskId, epoch, originRequest) || isAbortError(error)) {
      return
    }
    revalidationMessage.value = '校验推演结果失败，请稍后重试'
  } finally {
    if (run === revalidateRun && sess === sessionEpoch) {
      revalidating = false
    }
  }
}

function handleJumpToVersion(revision: { committed_at_seq: number }): void {
  activeTab.value = 'read'
  void applyAsOf(revision.committed_at_seq)
}

function handleHistoryCount(total: number): void {
  historyTotal.value = total
  historyTotalKnown.value = true
}

function openEntity(targetId: string): void {
  if (!targetId) {
    return
  }
  void router.push({ name: 'wiki', params: { entityId: targetId } })
}

function expandGraph(targetId: string): void {
  if (!targetId) {
    return
  }
  void router.push({ path: '/graph', query: { entity: targetId } })
}

async function handleRevoke(payload: { linkId: string; reason: string }): Promise<void> {
  if (historical.value || !humanGovernsLink(payload.linkId)) {
    return
  }
  revokeMessage.value = ''
  const sess = sessionEpoch
  const loadToken = activeLoad
  const currentWiki = wiki.value
  try {
    if (apiClient.value.revokeLink) {
      await apiClient.value.revokeLink(payload.linkId, payload.reason)
    }
    if (
      sess !== sessionEpoch ||
      loadToken !== activeLoad ||
      !currentWiki ||
      wiki.value !== currentWiki
    ) {
      return
    }
    const link = currentWiki.links[payload.linkId]
    if (link) {
      currentWiki.links[payload.linkId] = { ...link, status: 'REVOKED' }
    }
    evalRun += 1
    revalidateRun += 1
    delegationEpoch += 1
    delegationOrigin = null
    evalController?.abort()
    evalController = null
    revalidateController?.abort()
    revalidateController = null
    revalidating = false
    evalBusy.value = false
    evalResult.value = null
    lastEvalRequest.value = null
    conflict.value = false
    evalError.value = ''
    revalidationMessage.value = ''
    revalidationNeedsRetry.value = false
    delegationAdapterMissing.value = false
    revokeMessage.value = '已断开关联'
  } catch (error) {
    if (sess !== sessionEpoch || loadToken !== activeLoad) {
      return
    }
    if (isApiError(error, 403) || isApiError(error, 404)) {
      revokeMessage.value = '仅目录人类管理员可断开关联'
    } else {
      revokeMessage.value = '断开关联失败，请稍后重试'
    }
  }
}

async function loadGlobalInbox(): Promise<void> {
  const fetcher = apiClient.value.getInbox
  if (!fetcher) {
    pendingStatus.value = 'unavailable'
    pendingCapped.value = false
    pendingItems.value = []
    return
  }
  const token = ++globalInboxToken
  const sess = sessionEpoch
  pendingGlobalScope.value = true
  pendingStatus.value = 'loading'
  try {
    const response = await fetcher.call(
      apiClient.value,
      { limit: INBOX_PAGE_LIMIT },
      {},
    )
    if (token !== globalInboxToken || sess !== sessionEpoch) return
    pendingItems.value = Array.isArray(response?.items) ? [...response.items] : []
    pendingCapped.value = pendingItems.value.length >= INBOX_PAGE_LIMIT
    pendingStatus.value = 'known'
  } catch (error) {
    if (token !== globalInboxToken || sess !== sessionEpoch || isAbortError(error)) return
    pendingItems.value = []
    pendingCapped.value = false
    pendingStatus.value = 'error'
  }
}

function handleClearScope(): void {
  pendingGlobalScope.value = true
  void loadGlobalInbox()
  void router.push({ path: '/inbox' })
}

function refreshInbox(): void {
  if (pendingGlobalScope.value) {
    void loadGlobalInbox()
    return
  }
  const id = entityId.value
  if (id === '') return
  const signal = wikiController?.signal ?? new AbortController().signal
  void loadInbox(id, activeLoad, sessionEpoch, signal)
}

async function resolvePendingRoute(id: string): Promise<void> {
  if (!id) {
    pendingResolvedEntityId.value = ''
    pendingRouteItem.value = null
    pendingRouteNotFound.value = false
    pendingRouteLoading.value = false
    return
  }
  pendingRouteLoading.value = true
  pendingRouteNotFound.value = false
  pendingRouteItem.value = null
  pendingResolvedEntityId.value = ''
  const fetcher = apiClient.value.getInbox
  if (!fetcher) {
    pendingRouteLoading.value = false
    pendingRouteNotFound.value = true
    return
  }
  try {
    const response = await fetcher.call(apiClient.value, { limit: INBOX_PAGE_LIMIT }, {})
    if (pendingRouteId.value !== id) return
    const items = Array.isArray(response?.items) ? response.items : []
    const matched = items.find(
      (item) =>
        item.proposal_id === id ||
        item.item_id === id ||
        item.link_id === id ||
        item.entity_id === id,
    )
    if (!matched) {
      pendingRouteNotFound.value = true
      return
    }
    pendingRouteItem.value = matched
    if (matched.entity_id && matched.entity_id.trim() !== '') {
      pendingResolvedEntityId.value = matched.entity_id.trim()
      activeTab.value = 'pending'
    } else {
      pendingRouteNotFound.value = true
    }
  } catch {
    if (pendingRouteId.value !== id) return
    pendingRouteNotFound.value = true
  } finally {
    if (pendingRouteId.value === id) {
      pendingRouteLoading.value = false
    }
  }
}

watch(ownerSpacePath, (path) => {
  if (path) {
    setSelectedSpacePath(path)
  }
})

watch(
  pendingRouteId,
  (id) => {
    void resolvePendingRoute(id)
  },
  { immediate: true },
)

watch(
  entityId,
  () => {
    void loadWiki()
  },
  { immediate: true },
)

watch(
  () => currentSessionKey(),
  (next) => {
    if (next === lastSessionKey) {
      return
    }
    lastSessionKey = next
    if (!entityId.value && sessionState.authenticated && !navCatalog.value) {
      void refreshNavCatalog()
    }
    void loadWiki()
  },
)

onMounted(() => {
  if (!entityId.value && sessionState.authenticated && !navCatalog.value) {
    void refreshNavCatalog()
  }
  unsubscribeBroadcast = onEryaBroadcast((message) => {
    if (!message.delegationCompleted || historical.value) {
      return
    }
    const eventTaskId = delegationEventTaskId(message)
    if (eventTaskId === '') {
      return
    }
    const activeTaskId = evalResult.value?.delegation_task_id ?? ''
    if (activeTaskId !== '' && eventTaskId !== activeTaskId) {
      return
    }
    void revalidateDelegated(eventTaskId)
  })
})

onUnmounted(() => {
  unsubscribeBroadcast?.()
  abortAll()
})
</script>
<template>
  <OverlayWikiWorkspace
    v-if="overlayActive"
    :overlay="overlayState.activeOverlay"
    :overlay-id="overlayId"
    :entity-id="entityId"
  />
  <main v-else class="wiki-workspace" data-testid="wiki-workspace">
    <DirectoryNavSidebar
      v-if="!hasShellSidebar"
      mode="wiki"
      title="目录导航"
      subtitle="SPACES"
      :spaces="navCatalog?.catalog?.spaces ?? null"
      :entity-registry="navCatalog?.catalog?.entity_registry ?? null"
      :active-entity-id="entityId"
      :active-space-path="ownerSpacePath"
      :loading="catalogStatus === 'loading' || navCatalogLoading"
      @select-entity="openEntity"
      @refresh-catalog="refreshNavCatalog"
    />
    <div class="wiki-workspace__content">
    <div
      v-if="isPendingRoute"
      class="wiki-pending-route-banner"
      data-testid="pending-wiki-banner"
    >
      <div class="wiki-pending-route-banner__left">
        <span class="wiki-pending-route-banner__badge">待审变更全文</span>
        <span class="wiki-pending-route-banner__id">#{{ pendingRouteId }}</span>
        <span v-if="pendingRouteItem?.summary" class="wiki-pending-route-banner__summary">
          {{ pendingRouteItem.summary }}
        </span>
      </div>
      <RouterLink
        v-if="backToGraphPath"
        :to="backToGraphPath"
        class="wiki-pending-route-banner__back"
        data-testid="back-to-graph-btn"
      >
        ← 返回关联图谱
      </RouterLink>
    </div>

    <section v-if="isPendingRoute && pendingRouteLoading" class="wiki-empty" data-testid="wiki-loading">
      <p>正在加载待审词条全文…</p>
    </section>

    <section v-else-if="isPendingRoute && pendingRouteNotFound" class="wiki-empty" data-testid="wiki-not-found">
      <div class="wiki-empty__glyph" aria-hidden="true">⬡</div>
      <h1>词条不存在或无权查看</h1>
      <p>该待审变更不存在、已处理，或你无权查看其内容。</p>
      <RouterLink :to="backToGraphPath || '/wiki'" class="wiki-empty__link">
        {{ backToGraphPath ? '← 返回关联图谱' : '返回词条首页' }}
      </RouterLink>
    </section>

    <section v-else-if="!entityId" class="wiki-empty" data-testid="wiki-no-selection">
      <div class="wiki-empty__glyph" aria-hidden="true">⬡</div>
      <h1>选择词条开始阅读</h1>
      <p>从搜索或目录进入一个词条，查看正文、关系溯源与修订历史。</p>
      <RouterLink to="/wiki" class="wiki-empty__link">返回词条首页</RouterLink>
    </section>

    <section v-else-if="loading && !wiki" class="wiki-empty" data-testid="wiki-loading">
      <p>正在加载词条…</p>
    </section>

    <section v-else-if="notFound" class="wiki-empty" data-testid="wiki-not-found">
      <div class="wiki-empty__glyph" aria-hidden="true">⬡</div>
      <h1>词条不存在或无权查看</h1>
      <p>请确认链接是否正确，或返回词条首页浏览你有权查看的词条。</p>
      <RouterLink to="/wiki" class="wiki-empty__link">返回词条首页</RouterLink>
    </section>

    <section v-else-if="errorMessage" class="wiki-empty" data-testid="wiki-error">
      <h1>无法加载词条</h1>
      <p>{{ errorMessage }}</p>
      <button type="button" class="wiki-empty__link" @click="loadWiki">重试</button>
    </section>

    <template v-else-if="wiki">
      <header class="wiki-header">
        <div class="wiki-header__main">
          <div class="wiki-header__identity">
            <span class="wiki-header__glyph" aria-hidden="true">⬡</span>
            <h1 class="wiki-header__title">{{ displayName }}</h1>
            <span class="wiki-header__visibility">{{ visibility }}</span>
          </div>
          <nav class="wiki-header__breadcrumb" aria-label="面包屑">
            <button
              type="button"
              class="wiki-header__back-btn"
              data-testid="wiki-back-btn"
              @click="navigateBack(router, '/spaces')"
            >
              ← 返回上一页
            </button>
            <RouterLink to="/spaces">目录</RouterLink>
            <span aria-hidden="true"> / </span>
            <span>{{ ownerSpacePath }}</span>
            <button
              v-if="displayUri"
              type="button"
              class="wiki-header__copy-uri"
              data-testid="copy-display-uri-btn"
              :data-copy-state="uriCopied ? 'copied' : uriCopyFailed ? 'failed' : 'idle'"
              :title="displayUri"
              :aria-label="`复制 URI: ${displayUri}`"
              @click="copyDisplayUri"
            >
              {{ uriCopied ? '已复制 URI' : uriCopyFailed ? '复制失败' : '复制 URI' }}
            </button>
          </nav>
          <div class="wiki-header__controls">
            <label class="wiki-header__toggle" :title="historicalToggleTitle">
              <input
                type="checkbox"
                role="switch"
                :checked="autoAcceptLinks"
                :disabled="!canGovernNow || !settingsKnown || savingSettings"
                data-testid="auto-accept-toggle"
                aria-label="⚡ 自动接收外部关联"
                @change="onToggleAutoAccept"
              />
              <span>⚡ 自动接收外部关联</span>
            </label>
            <RouterLink to="/spaces" class="wiki-header__move">
              前往目录管理移动 →
            </RouterLink>
          </div>
        </div>

        <div class="wiki-header__tabs" role="tablist" aria-label="词条工作区">
          <button
            type="button"
            role="tab"
            class="wiki-header__tab"
            :class="{ 'is-active': activeTab === 'read' }"
            :aria-selected="activeTab === 'read'"
            data-testid="tab-read"
            @click="activeTab = 'read'"
          >
            阅读
          </button>
          <button
            type="button"
            role="tab"
            class="wiki-header__tab"
            :class="{ 'is-active': activeTab === 'edit' }"
            :aria-selected="activeTab === 'edit'"
            data-testid="tab-edit"
            @click="activeTab = 'edit'"
          >
            ✎ 编辑
          </button>
          <button
            type="button"
            role="tab"
            class="wiki-header__tab"
            :class="{ 'is-active': activeTab === 'pending' }"
            :aria-selected="activeTab === 'pending'"
            data-testid="tab-pending"
            @click="activeTab = 'pending'"
          >
            {{ pendingTabLabel }}
          </button>
          <button
            type="button"
            role="tab"
            class="wiki-header__tab"
            :class="{ 'is-active': activeTab === 'history' }"
            :aria-selected="activeTab === 'history'"
            data-testid="tab-history"
            @click="activeTab = 'history'"
          >
            {{ historyTotalKnown ? `历史 (${historyTotal})` : '历史' }}
          </button>
        </div>

        <div
          v-if="wiki.has_user_draft || pendingCount > 0 || pendingStatus === 'error'"
          class="wiki-flagged"
          data-testid="flagged-revs"
        >
          <span v-if="wiki.has_user_draft">你有 1 份未提交的个人草稿</span>
          <span v-if="pendingCount > 0">当前词条有 {{ pendingCapped ? `至少 ${pendingCount}` : pendingCount }} 项待审修改或外部连入申请</span>
          <span v-if="pendingStatus === 'error'">
            待审项加载失败，暂时无法确认是否存在待审修改或外部连入申请
          </span>
          <button
            v-if="wiki.has_user_draft"
            type="button"
            class="wiki-flagged__action"
            @click="activeTab = 'edit'"
          >
            继续编辑
          </button>
          <button
            v-if="pendingCount > 0 || pendingStatus === 'error'"
            type="button"
            class="wiki-flagged__action"
            data-testid="flagged-review-link"
            @click="activeTab = 'pending'"
          >
            查看待审项
          </button>
        </div>

        <p v-if="settingsError" class="wiki-toast wiki-toast--error" role="alert">
          {{ settingsError }}
        </p>
        <p v-if="revokeMessage" class="wiki-toast">{{ revokeMessage }}</p>
      </header>

      <div class="wiki-workspace__body">
        <section v-if="linkProposalOpen" class="link-proposal" data-testid="link-proposal-form">
          <header class="link-proposal__header">
            <div>
              <h2>发起新的关联申请</h2>
              <p class="link-proposal__note">
                已填入原关联的双方词条。请核对关系名称与依据后提交；这不会修改已断开的关联记录。
              </p>
            </div>
            <button type="button" class="link-proposal__cancel" data-testid="link-proposal-cancel" @click="closeLinkProposal">
              取消
            </button>
          </header>
          <form class="link-proposal__form" @submit.prevent="submitLinkProposal">
            <label class="link-proposal__field">
              <span>源目录</span>
              <input v-model="linkProposalForm.sourceSpacePath" data-testid="link-proposal-source-space" required />
            </label>
            <label class="link-proposal__field">
              <span>源词条</span>
              <input v-model="linkProposalForm.sourceEntityId" data-testid="link-proposal-source-entity" required />
            </label>
            <label class="link-proposal__field">
              <span>目标目录</span>
              <input v-model="linkProposalForm.targetSpacePath" data-testid="link-proposal-target-space" required />
            </label>
            <label class="link-proposal__field">
              <span>目标词条</span>
              <input v-model="linkProposalForm.targetEntityId" data-testid="link-proposal-target-entity" required />
            </label>
            <label class="link-proposal__field">
              <span>关系名称</span>
              <input v-model="linkProposalForm.predicate" data-testid="link-proposal-predicate" required />
            </label>
            <label class="link-proposal__field">
              <span>依据所在目录</span>
              <input v-model="linkProposalForm.evidenceOriginSpace" data-testid="link-proposal-evidence-space" required />
            </label>
            <label class="link-proposal__field">
              <span>依据声明编号</span>
              <input v-model="linkProposalForm.evidenceClaimId" data-testid="link-proposal-evidence-claim" required />
            </label>
            <p v-if="linkProposalForm.error" class="link-proposal__error" data-testid="link-proposal-error" role="alert">
              {{ linkProposalForm.error }}
            </p>
            <p v-if="linkProposalForm.success" class="link-proposal__success" data-testid="link-proposal-success" role="status">
              {{ linkProposalForm.success }}
            </p>
            <button
              type="submit"
              class="link-proposal__submit"
              data-testid="link-proposal-submit"
              :disabled="linkProposalForm.submitting"
            >
              {{ linkProposalForm.submitting ? '正在提交…' : '提交关联申请' }}
            </button>
          </form>
        </section>
        <div
          v-if="hydrationRefreshPending"
          class="wiki-toast wiki-toast--warn"
          data-testid="hydration-refresh-pending"
          role="status"
        >
          <span>修订已提交，但完整词条内容尚未刷新（当前显示内容保持为已授权版本）。</span>
          <button
            type="button"
            data-testid="hydration-refresh-retry"
            @click="retryCommittedHydration"
          >
            重试刷新
          </button>
        </div>
        <template v-if="activeTab === 'read'">
          <ProcessInstanceReplayBar
            v-if="isProcessInstance"
            :entity-id="entityId"
            :process-def-label="boundProcessInfo.defId"
            :pinned-def-version="boundProcessInfo.version"
            :latest-def-version="latestProcessDefVersion"
            :verified-snapshots="verifiedSnapshotOptions"
          />
          <div class="wiki-read-layout">
          <WikiTocSidebar
            :headings="verifiedHeadings"
            :historical="historical"
            :as-of-seq="asOfSeq"
            :eval-busy="evalBusy"
            :eval-error="evalError"
            :active-heading-id="activeHeadingId"
            @select-heading="scrollToHeading"
            @apply-as-of="applyAsOf"
            @back-to-latest="backToLatest"
            @run-eval="runEval"
            @expand-graph="expandGraph(entityId)"
          />
          <WikiReadPane
            ref="readPaneRef"
            :markdown="wiki.content_markdown"
            :hydration="wiki"
            :current-entity-id="entityId"
            :version="wiki.version"
            :historical="historical"
            :as-of-seq="asOfSeq"
            :as-of-error="asOfError"
            :as-of-snapshot="asOfSnapshot"
            :headings="verifiedHeadings"
            :eval-result="historical ? null : evalResult"
            :eval-busy="evalBusy"
            :eval-error="evalError"
            :conflict="conflict"
            :revalidation-message="revalidationMessage"
            :revalidation-needs-retry="revalidationNeedsRetry"
            @select="handleSelection"
            @retry-eval="retryEval"
            @heading-active="handleHeadingActive"
          />
          <WikiInspectorPane
            :selection="selection"
            :hydration="wiki"
            :current-entity-id="entityId"
            :can-govern="canGovernNow"
            :historical="historical"
            :link-revoke-permission="canRevokeSelectedLink ? 'allow' : 'deny'"
            :facts="inspectorFacts"
            :api="apiClient"
            @open-entity="openEntity"
            @expand-graph="expandGraph"
            @revoke-link="handleRevoke"
          />
          </div>
        </template>

        <section v-else-if="activeTab === 'edit'" class="wiki-editor-panel" data-testid="tab-edit-panel">
          <div
            v-if="proposalOptions.length > 0"
            class="wiki-editor-proposal-picker"
            data-testid="proposal-selector"
          >
            <label>
              <span>正在查看提案</span>
              <select v-model="selectedProposalId" data-testid="proposal-select">
                <option
                  v-for="option in proposalOptions"
                  :key="option.proposal_id"
                  :value="option.proposal_id"
                >
                  {{ option.summary || option.proposal_id }}
                </option>
              </select>
            </label>
          </div>
          <WikiEditorPane
            :wiki="wiki"
            :api="apiClient"
            :can-govern="canGovernNow"
            :permission="editorPermission"
            :historical="historical"
            :imports="wikiEditorImports"
            :draft-id="activeDraftId"
            :draft-rev="activeDraftRev"
            :object-kind="currentObjectKind"
            :proposal-id="wikiProposalId"
            :proposal-markdown="selectedProposalMarkdown"
            :proposal-base-markdown="selectedProposalBaseMarkdown"
            :proposal-base-version="selectedProposalBaseVersion"
            @published="handleEditorPublished"
            @saved-draft="handleEditorSavedDraft"
            @reload="handleEditorReload"
            @open-entity="openEntity"
            @back-to-latest="backToLatest"
          />
        </section>

        <section
          v-else-if="activeTab === 'pending'"
          class="wiki-pending-tab"
          data-testid="tab-pending-panel"
        >
          <p v-if="pendingCapped" class="wiki-pending-summary" data-testid="pending-summary">
            当前词条有至少 {{ pendingCount }} 项待审内容。
          </p>
          <p v-else-if="pendingCount > 0" class="wiki-pending-summary">
            当前词条有 {{ pendingCount }} 项待审内容。
          </p>
          <ApprovalQueuePane
            :api="apiClient"
            :entity-id="pendingGlobalScope ? '' : entityId"
            :items="pendingItems"
            :status="pendingStatus"
            :capped="pendingCapped"
            :can-govern="pendingQueueCanGovern"
            :authorize-item="authorizePendingItem"
            @refresh="refreshInbox"
            @clear-scope="handleClearScope"
          />
        </section>

        <WikiHistoryDiffPane
          v-else-if="activeTab === 'history'"
          :api="apiClient"
          :space-path="ownerSpacePath"
          @jump-to-version="handleJumpToVersion"
          @count="handleHistoryCount"
        />
      </div>
    </template>
    </div>
  </main>
</template>

<style scoped>
.wiki-workspace {
  display: flex;
  flex-direction: row;
  flex: 1;
  min-height: 0;
  height: 100%;
  color: var(--erya-text-primary);
  background: var(--erya-bg-void);
  overflow: hidden;
}

.wiki-workspace__content {
  display: flex;
  flex-direction: column;
  flex: 1;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
}

.wiki-pending-route-banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 8px 16px;
  border-bottom: 1px solid var(--erya-signal-amber);
  background: rgba(154, 120, 56, 0.16);
  color: var(--erya-sig-amber-hi);
  font-size: 12px;
}

.wiki-pending-route-banner__left {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.wiki-pending-route-banner__badge {
  border: 1px solid var(--erya-signal-amber);
  padding: 1px 6px;
  font-size: 11px;
  font-weight: 700;
}

.wiki-pending-route-banner__id {
  font-family: var(--erya-font-mono);
}

.wiki-pending-route-banner__summary {
  color: var(--erya-text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.wiki-pending-route-banner__back {
  border: 1px solid var(--erya-signal-amber);
  background: var(--erya-bg-elevated);
  color: var(--erya-sig-amber-hi);
  padding: 3px 10px;
  font-size: 11.5px;
  font-weight: 600;
  text-decoration: none;
  white-space: nowrap;
}

.wiki-empty {
  flex: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 10px;
  padding: 32px;
  text-align: center;
  color: var(--erya-text-secondary);
}

.wiki-empty__glyph {
  font-size: 28px;
  color: var(--erya-border-strong);
}

.wiki-empty h1 {
  margin: 0;
  font-family: var(--erya-font-display);
  font-size: 20px;
  color: var(--erya-text-primary);
}

.wiki-empty p {
  margin: 0;
  font-size: 13px;
  color: var(--erya-text-muted);
}

.wiki-empty__link {
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-surface);
  color: var(--erya-text-primary);
  text-decoration: none;
  font-size: 12px;
  padding: 6px 12px;
  cursor: pointer;
  margin-top: 6px;
}

.wiki-header {
  border-bottom: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-surface);
  padding: 12px 20px 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.wiki-header__main {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  gap: 4px 16px;
  align-items: center;
  padding-bottom: 6px;
}

.wiki-header__identity {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.wiki-header__glyph {
  color: var(--erya-signal-ice);
  font-size: 18px;
}

.wiki-header__title {
  margin: 0;
  font-family: var(--erya-font-display);
  font-size: 20px;
  font-weight: 600;
  color: var(--erya-text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.wiki-header__visibility {
  border: 1px solid var(--erya-border-strong);
  color: var(--erya-text-secondary);
  font-size: 11px;
  padding: 1px 6px;
  white-space: nowrap;
}

.wiki-header__breadcrumb {
  grid-column: 1;
  font-size: 12px;
  color: var(--erya-text-muted);
  display: flex;
  align-items: center;
  gap: 6px;
}

.wiki-header__back-btn {
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  font-size: 11.5px;
  padding: 2px 8px;
  cursor: pointer;
}

.wiki-header__back-btn:hover {
  border-color: var(--erya-signal-ice);
  color: var(--erya-sig-ice-hi);
}

.wiki-header__breadcrumb a {
  color: var(--erya-signal-ice);
  text-decoration: none;
}

.wiki-header__breadcrumb a:hover {
  text-decoration: underline;
}

.wiki-header__controls {
  grid-column: 2;
  grid-row: 1 / span 2;
  display: flex;
  align-items: center;
  gap: 14px;
  flex-wrap: wrap;
  justify-content: flex-end;
}

.wiki-header__toggle {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--erya-text-secondary);
  cursor: pointer;
}

.wiki-header__toggle input:disabled + span {
  opacity: 0.5;
}

.wiki-header__move {
  color: var(--erya-signal-ice);
  font-size: 12px;
  text-decoration: none;
}

.wiki-header__move:hover {
  text-decoration: underline;
}

.wiki-header__tabs {
  display: flex;
  gap: 2px;
  border-top: 1px solid var(--erya-border-subtle);
  margin: 0 -20px;
  padding: 0 20px;
}

.wiki-header__tab {
  border: 0;
  border-bottom: 2px solid transparent;
  background: transparent;
  color: var(--erya-text-secondary);
  font-family: var(--erya-font-body);
  font-size: 12px;
  padding: 8px 12px;
  cursor: pointer;
}

.wiki-header__tab:hover {
  color: var(--erya-text-primary);
}

.wiki-header__tab.is-active {
  border-bottom-color: var(--erya-signal-ice);
  color: var(--erya-text-primary);
}

.wiki-flagged {
  display: flex;
  align-items: center;
  gap: 10px;
  border: 1px solid var(--erya-signal-amber);
  background: rgba(154, 120, 56, 0.14);
  color: #e2cb9b;
  font-size: 12px;
  padding: 6px 10px;
  margin-bottom: 8px;
}

.wiki-flagged__action {
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  font-size: 11px;
  padding: 3px 8px;
  cursor: pointer;
}

.wiki-toast {
  margin: 0 0 8px;
  font-size: 12px;
  color: var(--erya-text-secondary);
}

.wiki-toast--error {
  color: #e4b6b8;
}

.wiki-workspace__body {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
}

.wiki-read-layout {
  display: flex;
  flex: 1;
  min-height: 0;
  overflow: hidden;
}

.wiki-read-layout > :deep(.wiki-read) {
  flex: 1;
  min-width: 0;
}

.wiki-placeholder {
  padding: 24px;
  max-width: 680px;
  color: var(--erya-text-secondary);
}

.wiki-placeholder h2 {
  margin: 0 0 8px;
  font-family: var(--erya-font-display);
  color: var(--erya-text-primary);
  font-size: 18px;
}

.wiki-placeholder p {
  margin: 0 0 8px;
  font-size: 13px;
  line-height: 1.6;
}

.wiki-pending-list {
  list-style: none;
  margin: 0 0 10px;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.wiki-pending-list li {
  display: flex;
  gap: 8px;
  align-items: baseline;
  font-size: 13px;
  color: var(--erya-text-primary);
}

.wiki-pending-list__kind {
  font-size: 11px;
  padding: 1px 6px;
  border: 1px solid var(--erya-border-subtle);
  color: var(--erya-text-secondary);
}

.wiki-pending-hint {
  font-size: 12px;
  color: var(--erya-text-muted);
}

@media (max-width: 1120px) {
  .wiki-read-layout {
    overflow-x: auto;
  }
}
.link-proposal { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-surface); padding: 12px 14px; margin-bottom: 12px; }
.link-proposal__header { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; margin-bottom: 10px; }
.link-proposal__header h2 { margin: 0 0 4px; font-family: var(--erya-font-display); font-size: 15px; }
.link-proposal__note { margin: 0; font-size: 12px; color: var(--erya-text-secondary); }
.link-proposal__cancel { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-secondary); font-size: 11px; padding: 3px 10px; cursor: pointer; }
.link-proposal__form { display: grid; grid-template-columns: repeat(auto-fit, minmax(200px, 1fr)); gap: 8px 12px; align-items: end; }
.link-proposal__field { display: flex; flex-direction: column; gap: 4px; font-size: 11px; color: var(--erya-text-secondary); }
.link-proposal__field input { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-inset); color: var(--erya-text-primary); font-size: 12px; padding: 5px 7px; }
.link-proposal__error { grid-column: 1 / -1; margin: 0; font-size: 12px; color: #e4b6b8; }
.link-proposal__success { grid-column: 1 / -1; margin: 0; font-size: 12px; color: #a9d3c3; }
.link-proposal__submit { justify-self: start; border: 1px solid var(--erya-signal-ice); background: rgba(62, 143, 176, 0.16); color: #bfe3f2; font-size: 12px; padding: 6px 12px; cursor: pointer; }
.link-proposal__submit:disabled { opacity: 0.5; cursor: not-allowed; }
</style>
