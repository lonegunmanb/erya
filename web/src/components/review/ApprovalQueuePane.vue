<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import type {
  InboxItem,
  PendingLedgerAddSpec,
  RetractLinkSpec,
  WikiApi,
  WikiObservation,
  WikiProposal,
} from '../../api/wiki'
import { HttpWikiApi, isApiError } from '../../api/wiki'
import { HttpOverlayApi, type OverlayApi } from '../../api/overlay'
import { sessionState } from '../../api/session'
import OverlayReviewDetailPane from '../inbox/OverlayReviewDetailPane.vue'
import MediaEvidencePlayer from '../wiki/MediaEvidencePlayer.vue'
import { diffLines, foldDiffRows } from '../wiki/editor'
import { parseWikiMarkdown } from '../wiki/markdown'

type PaneStatus = 'idle' | 'loading' | 'known' | 'error' | 'unavailable'
type ApprovalFilter = 'ALL' | 'OVERLAY' | 'PEERING' | 'CONTENT' | 'DRIFT'

const props = withDefaults(
  defineProps<{
    api?: WikiApi
    spacePath?: string
    entityId?: string
    items?: InboxItem[]
    status?: PaneStatus
    capped?: boolean
    canGovern?: boolean
    authorizeItem?: (item: InboxItem) => boolean
    currentPrincipalKind?: string
    currentIdentityId?: string
    observations?: Record<string, WikiObservation>
    driftLockedProposalIds?: ReadonlyArray<string>
    limit?: number
    initialKind?: string
    overlayApi?: OverlayApi
    canApproveOverlay?: boolean
  }>(),
  { canGovern: true, limit: 50, driftLockedProposalIds: () => [], initialKind: '' },
)

const emit = defineEmits<{
  (e: 'decided', item: InboxItem): void
  (e: 'select', item: InboxItem | null): void
  (e: 'refresh'): void
  (e: 'count', count: number): void
  (e: 'clear-scope'): void
  (e: 'open-graph', spacePath: string, overlayId: string, drawerTab?: string): void
  (e: 'overlay-decided', status: 'APPLIED' | 'DISCARDED', item: InboxItem): void
  (e: 'request-discard', item: InboxItem): void
}>()

const fallbackApi = new HttpWikiApi()
const apiClient = computed<WikiApi>(() => props.api ?? fallbackApi)
const controlled = computed(() => props.items !== undefined)
const localItems = ref<InboxItem[]>([])
const localStatus = ref<PaneStatus>('idle')
const localCapped = ref(false)
const selectedKey = ref('')
const comment = ref('')
const revokeReason = ref('')
const busy = ref(false)
const alertMessage = ref('')
const alertKind = ref<'error' | 'info'>('info')
const proposalDetails = ref<Record<string, WikiProposal>>({})
const resolvedEvidence = ref<Record<string, WikiObservation>>({})
const evidenceStatus = ref<'idle' | 'loading' | 'ready' | 'empty' | 'unavailable' | 'error'>('idle')
const baseMarkdown = ref<string | null>(null)
const baseStatus = ref<'idle' | 'loading' | 'ready' | 'error'>('idle')
const compareMode = ref<'full' | 'changes'>('full')
let loadToken = 0
let evidenceToken = 0
let baseToken = 0

const effectiveItems = computed<InboxItem[]>(() =>
  controlled.value ? (props.items ?? []) : localItems.value,
)
const effectiveStatus = computed<PaneStatus>(() =>
  controlled.value ? (props.status ?? 'known') : localStatus.value,
)
const effectiveCapped = computed(() =>
  controlled.value ? (props.capped ?? false) : localCapped.value,
)

function itemKey(item: InboxItem, index: number): string {
  if ((item.overlay_id ?? '').trim() !== '') {
    return `OVERLAY-${(item.overlay_id ?? '').trim()}`
  }
  if (item.kind === 'SPACE_PENDING') {
    const space = (item.space_path ?? '').trim()
    return `SPACE_PENDING-${space}-${item.pending_id ?? item.entity_id ?? index}`
  }
  return `${item.kind}-${item.link_id ?? item.proposal_id ?? item.pending_id ?? item.entity_id ?? index}`
}

const selectedIndex = computed(() =>
  selectedKey.value
    ? effectiveItems.value.findIndex((item, index) => itemKey(item, index) === selectedKey.value)
    : -1,
)
const selectedItem = computed<InboxItem | null>(() => {
  const index = selectedIndex.value
  return index >= 0 ? effectiveItems.value[index] : null
})
const selectedProposal = computed<WikiProposal | null>(() => {
  const item = selectedItem.value
  return item && item.kind === 'WIKI_PROPOSAL'
    ? proposalDetails.value[item.proposal_id ?? ''] ?? null
    : null
})

const effectivePrincipalKind = computed(() =>
  (props.currentPrincipalKind ?? sessionState.principalKind).trim().toUpperCase(),
)
const effectiveIdentity = computed(() =>
  (props.currentIdentityId ?? sessionState.identityId).trim(),
)
const isAgentPrincipal = computed(() => {
  const kind = effectivePrincipalKind.value
  return kind !== '' && kind !== 'USER' && kind !== 'HUMAN'
})
const authorIdentities = computed<string[]>(() => {
  const author = selectedItem.value?.author_principal
  if (!author) return []
  const identities: string[] = []
  const identity = typeof author.identity_id === 'string' ? author.identity_id.trim() : ''
  if (identity !== '') identities.push(identity)
  const onBehalf = typeof author.on_behalf_of_user === 'string' ? author.on_behalf_of_user.trim() : ''
  if (onBehalf !== '') identities.push(onBehalf)
  return identities
})
const isSelfApproval = computed(() => {
  if (isAgentPrincipal.value) return false
  const identity = effectiveIdentity.value
  return identity !== '' && authorIdentities.value.includes(identity)
})
const authorizedForSelected = computed(() => {
  if (!props.canGovern) return false
  if (!props.authorizeItem) return true
  const item = selectedItem.value
  if (!item) return false
  return props.authorizeItem(item)
})
const guardMessage = computed(() => {
  if (!props.canGovern) return '仅人类目录管理员可执行审批操作。'
  if (selectedItem.value && !authorizedForSelected.value) {
    return '仅人类目录管理员可执行审批操作。'
  }
  if (isAgentPrincipal.value) return '仅人类目录管理员可执行审批操作，AI 助手不能审批。'
  if (isSelfApproval.value) return '不能审批自己提交的申请，请由其他人类目录管理员处理。'
  return ''
})
const listReady = computed(() => effectiveStatus.value === 'known')
const isSelectedDriftLocked = computed(() => {
  const item = selectedItem.value
  return item ? isDriftLocked(item) : false
})
const canAct = computed(() => guardMessage.value === '' && !busy.value && listReady.value)
const canApprove = computed(
  () => canAct.value && comment.value.trim() !== '' && !isSelectedDriftLocked.value,
)
const canReject = computed(() => canAct.value && comment.value.trim() !== '')
const canRevoke = computed(
  () =>
    canAct.value &&
    revokeReason.value.trim() !== '' &&
    selectedItem.value !== null &&
    isPeerLink(selectedItem.value),
)
const countLabel = computed(() =>
  effectiveCapped.value ? `${effectiveItems.value.length}+` : `${effectiveItems.value.length}`,
)
const fallbackOverlayApi = new HttpOverlayApi()
const overlayApiClient = computed<OverlayApi>(() => props.overlayApi ?? fallbackOverlayApi)
const overlayApproveAllowed = computed(() => props.canApproveOverlay ?? props.canGovern)
const overlayDiscardFocusToken = ref(0)
const activeFilter = ref<ApprovalFilter>(normalizeApprovalFilter(props.initialKind))
const filterCounts = computed(() => ({
  ALL: effectiveItems.value.length,
  OVERLAY: effectiveItems.value.filter((item) => item.kind === 'OVERLAY').length,
  PEERING: effectiveItems.value.filter((item) => isPeerLink(item)).length,
  CONTENT: effectiveItems.value.filter((item) => item.kind === 'WIKI_PROPOSAL').length,
  DRIFT: effectiveItems.value.filter((item) => isDriftLocked(item)).length,
}))
const filterPills = computed<Array<{ key: ApprovalFilter; label: string; count: number }>>(() => [
  { key: 'ALL', label: '全部', count: filterCounts.value.ALL },
  { key: 'OVERLAY', label: '描图纸待审', count: filterCounts.value.OVERLAY },
  { key: 'PEERING', label: '跨目录握手', count: filterCounts.value.PEERING },
  { key: 'CONTENT', label: '内容更改请求', count: filterCounts.value.CONTENT },
  { key: 'DRIFT', label: '自动建单漂移', count: filterCounts.value.DRIFT },
])
const filteredEntries = computed(() =>
  effectiveItems.value
    .map((item, index) => ({ item, index }))
    .filter(({ item }) => matchesApprovalFilter(item, activeFilter.value)),
)
const evidenceEntries = computed<Array<[string, WikiObservation]>>(() => {
  const merged: Record<string, WikiObservation> = {
    ...(props.observations ?? {}),
    ...resolvedEvidence.value,
  }
  return Object.entries(merged).filter(([, obs]) => obs != null)
})
const selectedReviewSignature = computed(() => {
  const item = selectedItem.value
  if (!item) return ''
  return [
    selectedKey.value,
    String(item.version ?? ''),
    item.predicate ?? '',
    item.proposal_id ?? '',
    item.overlay_id ?? '',
    String(item.current_rev ?? ''),
    item.title ?? '',
    item.updated_at ?? '',
    item.summary ?? '',
    item.is_modification_review ? 'mod' : '',
  ].join('|')
})
const proposalDiffRows = computed(() => {
  if (selectedItem.value?.kind !== 'WIKI_PROPOSAL') return []
  const proposal = selectedProposal.value
  if (!proposal || baseStatus.value !== 'ready') return []
  const proposed = proposal.proposed_markdown ?? ''
  const before = baseMarkdown.value ?? ''
  const rows = diffLines(before, proposed)
  return compareMode.value === 'changes' ? foldDiffRows(rows) : rows
})
const hasScope = computed(() => Boolean(props.spacePath || props.entityId))

function isPeerLink(item: InboxItem): boolean {
  return item.kind === 'PEER_LINK_SOURCE' || item.kind === 'PEER_LINK_TARGET'
}

function inboxKindLabel(kind: string): string {
  switch (kind) {
    case 'WIKI_PROPOSAL':
      return '词条修改建议'
    case 'PEER_LINK_SOURCE':
    case 'PEER_LINK_TARGET':
      return '外部关联申请'
    case 'SPACE_PENDING':
      return '目录待审项'
    case 'OVERLAY':
      return '描图纸待审'
    default:
      return '待审项'
  }
}

function isDriftLocked(item: InboxItem): boolean {
  if (item.kind !== 'WIKI_PROPOSAL') return false
  const pid = (item.proposal_id ?? '').trim()
  return pid !== '' && (props.driftLockedProposalIds ?? []).includes(pid)
}

function matchesApprovalFilter(item: InboxItem, filter: ApprovalFilter): boolean {
  switch (filter) {
    case 'OVERLAY':
      return item.kind === 'OVERLAY'
    case 'PEERING':
      return isPeerLink(item)
    case 'CONTENT':
      return item.kind === 'WIKI_PROPOSAL'
    case 'DRIFT':
      return isDriftLocked(item)
    default:
      return true
  }
}

function normalizeApprovalFilter(raw?: string): ApprovalFilter {
  switch ((raw ?? '').trim().toUpperCase()) {
    case 'OVERLAY':
      return 'OVERLAY'
    case 'PEER_LINK':
    case 'PEER_LINK_SOURCE':
    case 'PEER_LINK_TARGET':
    case 'PEERING':
      return 'PEERING'
    case 'WIKI_PROPOSAL':
    case 'CONTENT':
    case 'CONTENT_CHANGE':
      return 'CONTENT'
    case 'DRIFT':
    case 'AUTO_SPAWN_DRIFT':
      return 'DRIFT'
    default:
      return 'ALL'
  }
}

function setApprovalFilter(next: ApprovalFilter): void {
  activeFilter.value = next
}

function selectFirstVisible(): void {
  const first = filteredEntries.value[0]
  if (first) selectItem(first.item, first.index, true)
}

function handleOverlayOpenGraph(item: InboxItem): void {
  const id = (item.overlay_id ?? '').trim()
  if (id === '') return
  emit('open-graph', (item.space_path ?? props.spacePath ?? '').trim(), id)
}

function requestOverlayDiscard(item: InboxItem, index: number): void {
  selectItem(item, index)
  overlayDiscardFocusToken.value += 1
  emit('request-discard', item)
}

function handleFallbackOverlayOpenGraph(spacePath: string, overlayId: string, drawerTab?: string): void {
  emit('open-graph', spacePath, overlayId, drawerTab)
}

async function handleFallbackOverlayDecided(status: 'APPLIED' | 'DISCARDED'): Promise<void> {
  const item = selectedItem.value
  if (!item) return
  emit('overlay-decided', status, item)
  clearSelection()
  await reload()
}

function peerStatusLabel(item: InboxItem): string {
  if (item.kind === 'PEER_LINK_SOURCE') return '待源目录确认'
  if (item.kind === 'PEER_LINK_TARGET') {
    if (!item.is_modification_review) return '待目标目录确认'
    const version = typeof item.version === 'number' && Number.isFinite(item.version) ? item.version : 0
    if (version >= 2) return `待目标目录确认 · 修改重审 v${version - 1} → v${version}`
    return '待目标目录确认 · 修改重审'
  }
  return ''
}

function endpointLabel(endpoint: InboxItem['source'], fallback: string): string {
  if (!endpoint) return fallback
  if (endpoint.opaque) return '[无权查看]'
  const name = (endpoint.name ?? '').trim()
  if (name !== '') return name
  const entity = (endpoint.entity_id ?? '').trim()
  return entity !== '' ? entity : fallback
}

function subjectLabel(item: InboxItem): string {
  return endpointLabel(item.source, '源实体')
}

function objectLabel(item: InboxItem): string {
  return endpointLabel(item.target, '目标实体')
}

function peerSentence(item: InboxItem): string {
  const subject = subjectLabel(item)
  const object = objectLabel(item)
  const predicate = (item.predicate ?? '').trim() || '关联关系'
  return `「${subject}」申请与「${object}」建立关系：${predicate}`
}

function cardHeadline(item: InboxItem): string {
  if (item.kind === 'OVERLAY') {
    return item.title || item.change_summary || item.description_excerpt || item.summary || '描图纸待审'
  }
  if (isPeerLink(item)) return peerSentence(item)
  return item.summary || item.predicate || '待审项'
}

function asRetractLinks(item: InboxItem | null): RetractLinkSpec[] {
  return item && Array.isArray(item.retract_links) ? item.retract_links : []
}

function asPendingLedgerAdds(item: InboxItem | null): PendingLedgerAddSpec[] {
  return item && Array.isArray(item.pending_ledger_adds) ? item.pending_ledger_adds : []
}

function retractTargetLabel(spec: RetractLinkSpec): string {
  return spec.kind === 'claim' ? spec.claim_id ?? '' : spec.link_id ?? ''
}

function ledgerAddLabel(spec: PendingLedgerAddSpec): string {
  if (spec.kind === 'rel') {
    const args = Array.isArray(spec.args) ? spec.args.map((arg) => arg.value).join(', ') : ''
    return `${spec.negative ? '否定关系' : '关系'} ${spec.predicate ?? ''}${spec.direction ? ` ${spec.direction}` : ''} (${args})`
  }
  if (spec.kind === 'claim') return `断言 ${spec.predicate ?? ''}`
  if (spec.kind === 'obs') return `观察 ${spec.observation_id ?? ''}`
  return `实体 ${spec.entity_id ?? ''}`
}

function unresolvedCount(item: InboxItem | null): number {
  const count = item?.unresolved_comment_count
  return typeof count === 'number' && Number.isFinite(count) && count > 0 ? count : 0
}

function selectItem(item: InboxItem, index: number, preserveAlert = false): void {
  selectedKey.value = itemKey(item, index)
  comment.value = ''
  revokeReason.value = ''
  if (!preserveAlert) {
    alertMessage.value = ''
    alertKind.value = 'info'
  }
  if (item.kind === 'WIKI_PROPOSAL') void loadProposalDetail(item)
}

function clearSelection(): void {
  selectedKey.value = ''
  comment.value = ''
  revokeReason.value = ''
}

async function loadProposalDetail(item: InboxItem): Promise<void> {
  const proposalId = (item.proposal_id ?? '').trim()
  if (!proposalId || proposalDetails.value[proposalId]) return
  const lister = apiClient.value.listProposals
  if (!lister) return
  try {
    const response = await lister.call(apiClient.value, { entity_id: item.entity_id })
    const proposals = Array.isArray(response?.proposals) ? response.proposals : []
    const next: Record<string, WikiProposal> = { ...proposalDetails.value }
    for (const proposal of proposals) {
      if (proposal?.proposal_id) next[proposal.proposal_id] = proposal
    }
    proposalDetails.value = next
  } catch {
    // Detail enrichment is best-effort; the inbox item remains authoritative.
  }
}

function evidenceEntityIds(item: InboxItem): string[] {
  const ids: string[] = []
  const push = (raw?: string) => {
    const id = (raw ?? '').trim()
    if (id !== '' && !id.startsWith('opaque:') && !ids.includes(id)) ids.push(id)
  }
  if (item.kind === 'WIKI_PROPOSAL') {
    push(item.entity_id)
    if (Array.isArray(item.target_entity_ids)) item.target_entity_ids.forEach(push)
  } else if (item.kind === 'PEER_LINK_SOURCE' || item.kind === 'PEER_LINK_TARGET') {
    if (!item.source?.opaque) push(item.source?.entity_id ?? item.entity_id)
    if (!item.target?.opaque) push(item.target?.entity_id)
  } else if (item.kind === 'SPACE_PENDING') {
    push(item.entity_id)
    if (Array.isArray(item.target_entity_ids)) item.target_entity_ids.forEach(push)
  }
  return ids
}

function observationIdsFromMarkdown(markdown: string | undefined, claimId?: string): string[] {
  const text = typeof markdown === 'string' ? markdown : ''
  if (text === '') return []
  const ids: string[] = []
  const add = (raw?: string) => {
    const id = (raw ?? '').trim()
    if (id !== '' && id !== 'redacted' && !ids.includes(id)) ids.push(id)
  }
  for (const prim of parseWikiMarkdown(text).primitives) {
    if (claimId) {
      if (prim.claim_id === claimId) add(prim.observation_id)
      continue
    }
    add(prim.observation_id)
  }
  return ids
}

function proposalObservationIds(item: InboxItem, proposal: WikiProposal | null): Set<string> {
  const ids = new Set<string>()
  const add = (raw?: string) => {
    const id = (raw ?? '').trim()
    if (id !== '' && id !== 'redacted') ids.add(id)
  }
  for (const spec of asPendingLedgerAdds(item)) {
    if (spec.kind === 'obs') add(spec.observation_id)
  }
  if (proposal) {
    const adds = Array.isArray(proposal.pending_ledger_adds) ? proposal.pending_ledger_adds : []
    for (const spec of adds) {
      if (spec.kind === 'obs') add(spec.observation_id)
    }
    for (const id of observationIdsFromMarkdown(proposal.proposed_markdown)) add(id)
  }
  return ids
}

type LinkEvidenceBinding =
  | { status: 'empty' }
  | { status: 'unavailable' }
  | { status: 'bound'; claimId: string; originSpace: string; originEntityId: string }

async function resolveLinkBinding(item: InboxItem): Promise<LinkEvidenceBinding> {
  const linkId = (item.link_id ?? '').trim()
  const getter = apiClient.value.getCatalog
  if (linkId === '' || !getter) return { status: 'empty' }
  const response = await getter.call(apiClient.value)
  const link = response?.catalog?.peer_links?.[linkId]
  if (!link) return { status: 'empty' }
  const itemVersion = typeof item.version === 'number' ? item.version : undefined
  if (itemVersion !== undefined && link.version !== itemVersion) {
    return { status: 'unavailable' }
  }
  const claimId = (link.evidence_claim_id ?? '').trim()
  if (claimId === '') return { status: 'empty' }
  const originSpace = (link.evidence_origin_space ?? '').trim()
  if (originSpace === '') return { status: 'unavailable' }
  let originEntityId = ''
  const sourceSpace = (link.source_space_path ?? '').trim()
  const targetSpace = (link.target_space_path ?? '').trim()
  if (sourceSpace === originSpace) {
    originEntityId = (link.source_entity_id ?? '').trim()
  } else if (targetSpace === originSpace) {
    originEntityId = (link.target_entity_id ?? '').trim()
  } else {
    const itemSourceSpace = (item.source?.space_path ?? '').trim()
    const itemTargetSpace = (item.target?.space_path ?? '').trim()
    if (itemSourceSpace === originSpace) {
      originEntityId = (item.source?.entity_id ?? '').trim()
    } else if (itemTargetSpace === originSpace) {
      originEntityId = (item.target?.entity_id ?? '').trim()
    }
  }
  if (originEntityId === '') return { status: 'unavailable' }
  return { status: 'bound', claimId, originSpace, originEntityId }
}

async function loadEvidence(item: InboxItem): Promise<void> {
  const token = ++evidenceToken
  resolvedEvidence.value = {}
  const hasExplicit = Object.keys(props.observations ?? {}).length > 0

  if (item.kind === 'OVERLAY') {
    evidenceStatus.value = 'idle'
    return
  }

  if (item.kind === 'SPACE_PENDING') {
    evidenceStatus.value = hasExplicit ? 'ready' : 'empty'
    return
  }

  const entityIds = evidenceEntityIds(item)
  const getter = apiClient.value.getWiki

  if (item.kind === 'WIKI_PROPOSAL') {
    const referenced = proposalObservationIds(item, selectedProposal.value)
    if (referenced.size === 0) {
      evidenceStatus.value = hasExplicit ? 'ready' : 'empty'
      return
    }
    if (entityIds.length === 0) {
      evidenceStatus.value = 'unavailable'
      return
    }
    if (!getter) {
      evidenceStatus.value = 'error'
      return
    }
    evidenceStatus.value = 'loading'
    let successes = 0
    let failures = 0
    const collected: Record<string, WikiObservation> = {}
    await Promise.all(
      entityIds.map(async (entityId) => {
        try {
          const response = await getter.call(apiClient.value, entityId, {})
          if (token !== evidenceToken) return
          successes += 1
          const observations = response?.observations
          if (observations && typeof observations === 'object') {
            for (const [obsId, observation] of Object.entries(observations)) {
              if (!observation || !referenced.has(obsId)) continue
              collected[obsId] = observation
            }
          }
        } catch {
          failures += 1
        }
      }),
    )
    if (token !== evidenceToken) return
    if (Object.keys(collected).length > 0) {
      resolvedEvidence.value = collected
      evidenceStatus.value = 'ready'
    } else if (successes === 0 && failures > 0) {
      evidenceStatus.value = 'error'
    } else {
      evidenceStatus.value = 'unavailable'
    }
    return
  }

  // Peer link reviews bind evidence to the versioned catalog link's backing claim.
  let binding: LinkEvidenceBinding
  try {
    binding = await resolveLinkBinding(item)
  } catch {
    if (token !== evidenceToken) return
    evidenceStatus.value = 'error'
    return
  }
  if (token !== evidenceToken) return
  if (binding.status === 'empty') {
    evidenceStatus.value = hasExplicit ? 'ready' : 'empty'
    return
  }
  if (binding.status === 'unavailable') {
    evidenceStatus.value = hasExplicit ? 'ready' : 'unavailable'
    return
  }
  if (binding.originEntityId === '') {
    evidenceStatus.value = 'unavailable'
    return
  }
  if (!getter) {
    evidenceStatus.value = 'error'
    return
  }
  evidenceStatus.value = 'loading'
  let response
  try {
    response = await getter.call(apiClient.value, binding.originEntityId, {})
  } catch {
    if (token !== evidenceToken) return
    evidenceStatus.value = 'error'
    return
  }
  if (token !== evidenceToken) return
  const ownerSpace = (response?.owner_space_path ?? '').trim()
  if (ownerSpace !== binding.originSpace) {
    evidenceStatus.value = hasExplicit ? 'ready' : 'unavailable'
    return
  }
  const observations = response?.observations
  if (!observations || typeof observations !== 'object') {
    evidenceStatus.value = hasExplicit ? 'ready' : 'unavailable'
    return
  }
  const markdown = typeof response?.content_markdown === 'string' ? response.content_markdown : ''
  const obsIds = observationIdsFromMarkdown(markdown, binding.claimId)
  const collected: Record<string, WikiObservation> = {}
  for (const obsId of obsIds) {
    const observation = observations[obsId]
    if (observation) collected[obsId] = observation
  }
  if (Object.keys(collected).length > 0) {
    resolvedEvidence.value = collected
    evidenceStatus.value = 'ready'
  } else {
    evidenceStatus.value = hasExplicit ? 'ready' : 'unavailable'
  }
}

async function loadBaseMarkdown(item: InboxItem, proposal: WikiProposal | null): Promise<void> {
  const token = ++baseToken
  baseMarkdown.value = null
  const entityId = (item.entity_id ?? '').trim()
  const baseVersion = proposal?.base_version
  if (
    !proposal ||
    typeof baseVersion !== 'number' ||
    !Number.isFinite(baseVersion) ||
    baseVersion < 0 ||
    entityId === ''
  ) {
    baseStatus.value = 'idle'
    return
  }
  if (baseVersion === 0) {
    // version=0 on the wire means "latest", so a first-document proposal must
    // compare against a known empty base without fetching.
    baseMarkdown.value = ''
    baseStatus.value = 'ready'
    return
  }
  const getter = apiClient.value.getWiki
  if (!getter) {
    baseStatus.value = 'idle'
    return
  }
  baseStatus.value = 'loading'
  try {
    const response = await getter.call(apiClient.value, entityId, { version: baseVersion })
    if (token !== baseToken) return
    baseMarkdown.value = typeof response?.content_markdown === 'string' ? response.content_markdown : ''
    baseStatus.value = 'ready'
  } catch {
    if (token !== baseToken) return
    baseStatus.value = 'error'
  }
}

function forgetProposal(proposalId?: string): void {
  const id = (proposalId ?? '').trim()
  if (!id || !proposalDetails.value[id]) return
  const next = { ...proposalDetails.value }
  delete next[id]
  proposalDetails.value = next
}

function forgetSelectedProposal(): void {
  forgetProposal(selectedItem.value?.proposal_id)
}

async function reload(): Promise<void> {
  if (controlled.value) {
    emit('refresh')
    return
  }
  const fetcher = apiClient.value.getInbox
  if (!fetcher) {
    localStatus.value = 'unavailable'
    localItems.value = []
    localCapped.value = false
    return
  }
  const token = ++loadToken
  localStatus.value = 'loading'
  try {
    const response = await fetcher.call(
      apiClient.value,
      {
        space: props.spacePath || undefined,
        entity_id: props.entityId || undefined,
        limit: props.limit,
      },
      {},
    )
    if (token !== loadToken) return
    const items = Array.isArray(response?.items) ? response.items : []
    localItems.value = items
    localCapped.value = items.length >= props.limit
    localStatus.value = 'known'
  } catch {
    if (token !== loadToken) return
    localItems.value = []
    localCapped.value = false
    localStatus.value = 'error'
  }
}

function humanizeError(error: unknown, fallback: string): string {
  if (isApiError(error)) {
    if (error.status === 403) return '仅人类目录管理员可执行该操作。'
    if (error.status === 404) return '该待审项已不存在，已为你刷新列表。'
    if (error.message && !/^HTTP \d+$/.test(error.message)) return error.message
  }
  return fallback
}

async function handleConflictRefresh(error: unknown): Promise<boolean> {
  if (isApiError(error, 409, 'STALE_LINK_VERSION')) {
    alertKind.value = 'error'
    alertMessage.value = '对方刚刚修改了该申请内容，已为你刷新最新版本，请重新确认后再审批。'
    clearSelection()
    await reload()
    return true
  }
  if (isApiError(error, 409, 'STALE_WIKI_VERSION')) {
    alertKind.value = 'error'
    alertMessage.value = '该词条刚刚被修改，已为你刷新最新版本，请重新确认后再审批。'
    forgetSelectedProposal()
    clearSelection()
    await reload()
    return true
  }
  if (isApiError(error, 409, 'PROPOSAL_NOT_PENDING')) {
    alertKind.value = 'error'
    alertMessage.value = '该申请已被处理，已为你刷新列表。'
    forgetSelectedProposal()
    clearSelection()
    await reload()
    return true
  }
  return false
}

async function decide(item: InboxItem, approve: boolean): Promise<void> {
  if (busy.value) return
  if (item.kind === 'OVERLAY') return
  if (!canAct.value) {
    alertKind.value = 'error'
    alertMessage.value = guardMessage.value || '当前无法执行审批操作。'
    return
  }
  if (approve && item.kind === 'WIKI_PROPOSAL') {
    const pid = (item.proposal_id ?? '').trim()
    if (pid !== '' && (props.driftLockedProposalIds ?? []).includes(pid)) {
      alertKind.value = 'error'
      alertMessage.value =
        '该提案的建单目标已漂移，请先在上方漂移核验卡片中重新预览并确认后再批准。'
      return
    }
  }
  const trimmed = comment.value.trim()
  if (trimmed === '') {
    alertKind.value = 'error'
    alertMessage.value = '请填写审查批注后再提交。'
    return
  }
  busy.value = true
  alertMessage.value = ''
  try {
    if (item.kind === 'PEER_LINK_SOURCE' || item.kind === 'PEER_LINK_TARGET') {
      const reviewer = apiClient.value.reviewLink
      if (!reviewer) throw new Error('missing reviewLink')
      await reviewer.call(apiClient.value, item.link_id ?? '', {
        side: item.kind === 'PEER_LINK_SOURCE' ? 'SOURCE' : 'TARGET',
        expected_version: typeof item.version === 'number' ? item.version : 0,
        approve,
        comment: trimmed,
      })
    } else if (item.kind === 'WIKI_PROPOSAL') {
      const reviewer = apiClient.value.reviewWikiProposal
      if (!reviewer) throw new Error('missing reviewWikiProposal')
      await reviewer.call(apiClient.value, item.proposal_id ?? '', { approve, comment: trimmed })
    } else if (item.kind === 'SPACE_PENDING') {
      const reviewer = apiClient.value.reviewPending
      if (!reviewer) throw new Error('missing reviewPending')
      await reviewer.call(apiClient.value, item.pending_id ?? '', {
        space_path: item.space_path,
        approve,
        comment: trimmed,
      })
    } else {
      throw new Error('unsupported kind')
    }
    alertKind.value = 'info'
    alertMessage.value = approve ? '已批准该申请。' : '已驳回该申请。'
    if (item.kind === 'WIKI_PROPOSAL') forgetProposal(item.proposal_id)
    emit('decided', item)
    clearSelection()
    await reload()
  } catch (error) {
    if (await handleConflictRefresh(error)) return
    alertKind.value = 'error'
    alertMessage.value = humanizeError(error, '审批失败，请稍后重试。')
  } finally {
    busy.value = false
  }
}

async function revoke(item: InboxItem): Promise<void> {
  if (busy.value) return
  if (!canAct.value) {
    alertKind.value = 'error'
    alertMessage.value = guardMessage.value || '当前无法断开关联。'
    return
  }
  const reason = revokeReason.value.trim()
  if (reason === '') {
    alertKind.value = 'error'
    alertMessage.value = '请填写断开理由后再提交。'
    return
  }
  const revoker = apiClient.value.revokeLink
  if (!revoker) {
    alertKind.value = 'error'
    alertMessage.value = '当前环境暂不支持断开关联。'
    return
  }
  busy.value = true
  alertMessage.value = ''
  try {
    await revoker.call(apiClient.value, item.link_id ?? '', reason)
    alertKind.value = 'info'
    alertMessage.value = '已单方断开关联。'
    revokeReason.value = ''
    clearSelection()
    await reload()
  } catch (error) {
    alertKind.value = 'error'
    alertMessage.value = humanizeError(error, '断开关联失败，请稍后重试。')
  } finally {
    busy.value = false
  }
}

watch(
  () => [props.spacePath, props.entityId] as const,
  () => {
    if (!controlled.value) {
      clearSelection()
      void reload()
    }
  },
)

watch(
  effectiveItems,
  (items) => {
    emit('count', items.length)
    const visible = items
      .map((item, index) => ({ item, index }))
      .filter(({ item }) => matchesApprovalFilter(item, activeFilter.value))
    if (!selectedKey.value) {
      if (visible.length > 0) selectItem(visible[0].item, visible[0].index, true)
    } else if (selectedKey.value && !items.some((item, index) => itemKey(item, index) === selectedKey.value)) {
      clearSelection()
    }
  },
  { immediate: true },
)

watch(
  () => props.initialKind,
  (next) => {
    activeFilter.value = normalizeApprovalFilter(next)
  },
)

watch(activeFilter, () => {
  const current = selectedItem.value
  if (current && matchesApprovalFilter(current, activeFilter.value)) return
  clearSelection()
  selectFirstVisible()
})

if (!controlled.value) void reload()

watch(
  selectedItem,
  (item) => {
    emit('select', item ?? null)
  },
  { immediate: true },
)

watch(
  selectedReviewSignature,
  (next, prev) => {
    if (prev !== '' && next !== '' && next !== prev) {
      comment.value = ''
      revokeReason.value = ''
    }
    evidenceToken += 1
    resolvedEvidence.value = {}
    const item = selectedItem.value
    if (!item) {
      evidenceStatus.value = 'idle'
      return
    }
    void loadEvidence(item)
  },
  { immediate: true },
)

watch(
  () => [
    selectedProposal.value?.proposed_markdown,
    selectedProposal.value?.pending_ledger_adds,
  ] as const,
  () => {
    const item = selectedItem.value
    if (item?.kind !== 'WIKI_PROPOSAL') return
    evidenceToken += 1
    resolvedEvidence.value = {}
    void loadEvidence(item)
  },
)

watch(
  () => [
    selectedItem.value?.kind,
    selectedItem.value?.entity_id,
    selectedItem.value?.proposal_id,
    selectedProposal.value?.base_version,
    selectedProposal.value?.proposed_markdown,
  ] as const,
  () => {
    baseToken += 1
    baseMarkdown.value = null
    baseStatus.value = 'idle'
    const item = selectedItem.value
    if (item?.kind === 'WIKI_PROPOSAL' && selectedProposal.value) {
      void loadBaseMarkdown(item, selectedProposal.value)
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  loadToken += 1
  evidenceToken += 1
  baseToken += 1
})

defineExpose({ reload })
</script>

<template>
  <section class="approval-queue" data-testid="approval-queue">
    <header class="approval-queue__toolbar">
      <div class="approval-queue__summary">
        <span class="approval-queue__title">待我审批</span>
        <span class="approval-queue__count" data-testid="approval-count">{{ countLabel }}</span>
        <span v-if="hasScope" class="approval-queue__scope" data-testid="scope-capsule">
          <template v-if="entityId">词条 {{ entityId }} ×</template>
          <template v-else>目录 {{ spacePath }} ×</template>
          <button type="button" class="approval-queue__scope-clear" data-testid="clear-scope" @click="emit('clear-scope')">
            清除
          </button>
        </span>
      </div>
      <button
        type="button"
        class="approval-queue__refresh"
        data-testid="approval-refresh"
        :disabled="effectiveStatus === 'loading'"
        @click="reload"
      >
        刷新
      </button>
    </header>

    <div class="approval-queue__body">
      <div class="approval-queue__list" data-testid="approval-list">
        <div class="approval-queue__filters" role="group" aria-label="待审项筛选">
          <button
            v-for="pill in filterPills"
            :key="pill.key"
            type="button"
            class="approval-filter-pill"
            :class="{ 'is-active': activeFilter === pill.key }"
            :aria-pressed="activeFilter === pill.key"
            :data-testid="`approval-filter-${pill.key.toLowerCase()}`"
            @click="setApprovalFilter(pill.key)"
          >
            {{ pill.label }} ({{ pill.count }})
          </button>
        </div>
        <p v-if="effectiveStatus === 'loading' || effectiveStatus === 'idle'" class="approval-queue__state">
          正在加载待审项…
        </p>
        <p v-else-if="effectiveStatus === 'error'" class="approval-queue__state" data-testid="approval-error">
          待审项加载失败，请稍后重试。
        </p>
        <p v-else-if="effectiveStatus === 'unavailable'" class="approval-queue__state">
          当前无法获取待审项列表，请稍后重试。
        </p>
        <p v-else-if="effectiveItems.length === 0" class="approval-queue__state" data-testid="approval-empty">
          当前范围暂无待我审批的内容。
        </p>
        <p v-else-if="filteredEntries.length === 0" class="approval-queue__state" data-testid="approval-filter-empty">
          当前筛选条件下暂无待审项。
        </p>
        <template v-else>
          <p v-if="effectiveCapped" class="approval-queue__capped" data-testid="approval-capped">
            仅显示前 {{ effectiveItems.length }} 项，可能还有更多待审内容。
          </p>
          <ul class="wiki-pending-list approval-queue__items">
            <li
              v-for="{ item, index } in filteredEntries"
              :key="itemKey(item, index)"
              :data-testid="`inbox-item-${index}`"
            >
              <div
                v-if="item.kind === 'OVERLAY'"
                class="approval-card overlay-card"
                :class="{ 'is-selected': selectedKey === itemKey(item, index) }"
                role="button"
                tabindex="0"
                :aria-pressed="selectedKey === itemKey(item, index)"
                :data-testid="`overlay-card-${item.overlay_id ?? index}`"
                @click="selectItem(item, index)"
                @keydown.enter.prevent="selectItem(item, index)"
                @keydown.space.prevent="selectItem(item, index)"
              >
                <span class="approval-card__top">
                  <span class="wiki-pending-list__kind">描图纸待审 (OVERLAY)</span>
                  <span v-if="item.current_rev !== undefined" class="approval-card__rev">v{{ item.current_rev }}</span>
                  <span v-if="unresolvedCount(item) > 0" class="approval-card__comments" data-testid="overlay-unresolved-comments">
                    {{ unresolvedCount(item) }} 条未解决留言
                  </span>
                </span>
                <span class="approval-card__headline">{{ cardHeadline(item) }}</span>
                <span v-if="item.description_excerpt" class="approval-card__excerpt">{{ item.description_excerpt }}</span>
                <span v-if="item.change_summary" class="approval-card__change">{{ item.change_summary }}</span>
                <span class="approval-card__author">{{ item.space_path }}</span>
                <div class="overlay-card__actions">
                  <button
                    type="button"
                    class="approval-card__action approval-card__action--ice"
                    data-testid="overlay-card-open-graph"
                    @click.stop="handleOverlayOpenGraph(item)"
                  >
                    在图谱中叠影查看 →
                  </button>
                  <button
                    type="button"
                    class="approval-card__action"
                    data-testid="overlay-card-view-detail"
                    @click.stop="selectItem(item, index)"
                  >
                    查看说明与留言
                  </button>
                  <button
                    type="button"
                    class="approval-card__action approval-card__action--crimson"
                    data-testid="overlay-card-discard"
                    @click.stop="requestOverlayDiscard(item, index)"
                  >
                    撤销描图
                  </button>
                </div>
              </div>
              <button
                v-else
                type="button"
                class="approval-card"
                :class="{ 'is-selected': selectedIndex === index }"
                :aria-pressed="selectedIndex === index"
                @click="selectItem(item, index)"
              >
                <span class="approval-card__top">
                  <span class="wiki-pending-list__kind">{{ inboxKindLabel(item.kind) }}</span>
                  <span v-if="peerStatusLabel(item)" class="approval-card__status" data-testid="peer-status">
                    {{ peerStatusLabel(item) }}
                  </span>
                  <span v-if="unresolvedCount(item) > 0" class="approval-card__comments" data-testid="unresolved-comments">
                    {{ unresolvedCount(item) }} 条未解决批注
                  </span>
                </span>
                <span class="approval-card__headline">{{ cardHeadline(item) }}</span>
                <span v-if="item.author_principal?.identity_id" class="approval-card__author">
                  提交人：{{ item.author_principal.identity_id }}
                </span>
              </button>
            </li>
          </ul>
        </template>
      </div>

      <aside class="approval-queue__inspector" data-testid="approval-inspector">
        <p v-if="!selectedItem" class="approval-queue__inspector-empty" data-testid="inspector-empty">
          请从左侧选择一项待审内容，在右侧核对后填写审查批注。
        </p>
        <template v-else-if="selectedItem.kind === 'OVERLAY'">
          <slot name="overlay-inspector" :item="selectedItem" :can-approve="overlayApproveAllowed">
            <OverlayReviewDetailPane
              :overlay-id="selectedItem.overlay_id ?? ''"
              :space-path="selectedItem.space_path || spacePath || ''"
              :api="overlayApiClient"
              :can-approve="overlayApproveAllowed"
              :item="selectedItem"
              :focus-discard-token="overlayDiscardFocusToken"
              @open-graph="handleFallbackOverlayOpenGraph"
              @decided="handleFallbackOverlayDecided"
            />
          </slot>
        </template>
        <template v-else>
          <header class="inspector__header">
            <div class="inspector__kind">{{ inboxKindLabel(selectedItem.kind) }}</div>
            <span v-if="peerStatusLabel(selectedItem)" class="inspector__status" data-testid="inspector-peer-status">
              {{ peerStatusLabel(selectedItem) }}
            </span>
          </header>

          <section v-if="isPeerLink(selectedItem)" class="inspector__spo" data-testid="spo-box">
            <div class="spo-row" data-testid="spo-subject">
              <span class="spo-row__label">主体（谁）</span>
              <span class="spo-row__value">{{ subjectLabel(selectedItem) }}</span>
            </div>
            <div class="spo-row" data-testid="spo-predicate">
              <span class="spo-row__label">关系动作</span>
              <span class="spo-row__value">{{ selectedItem.predicate || '关联关系' }}</span>
            </div>
            <div class="spo-row" data-testid="spo-object">
              <span class="spo-row__label">客体（对谁）</span>
              <span class="spo-row__value">{{ objectLabel(selectedItem) }}</span>
            </div>
          </section>
          <p v-else class="inspector__summary" data-testid="inspector-summary">
            {{ selectedItem.summary || '待审内容' }}
          </p>

          <section v-if="selectedItem.kind === 'WIKI_PROPOSAL'" class="inspector__wiki" data-testid="wiki-proposal-review">
            <div v-if="selectedProposal" class="inspector__proposal-meta">
              <p class="inspector__proposal-summary">{{ selectedProposal.summary }}</p>
              <p class="inspector__proposal-version">基于版本 v{{ selectedProposal.base_version }} 的修改建议</p>
              <pre v-if="selectedProposal.proposed_markdown" class="inspector__proposal-markdown" data-testid="proposal-markdown">{{ selectedProposal.proposed_markdown }}</pre>
              <div class="inspector__proposal-compare" data-testid="proposal-compare">
                <div class="inspector__compare-modes" role="group" aria-label="对比模式">
                  <button
                    type="button"
                    class="inspector__mode-btn"
                    :class="{ 'is-active': compareMode === 'full' }"
                    :aria-pressed="compareMode === 'full'"
                    data-testid="proposal-mode-full"
                    @click="compareMode = 'full'"
                  >
                    完整上下文
                  </button>
                  <button
                    type="button"
                    class="inspector__mode-btn"
                    :class="{ 'is-active': compareMode === 'changes' }"
                    :aria-pressed="compareMode === 'changes'"
                    data-testid="proposal-mode-changes"
                    @click="compareMode = 'changes'"
                  >
                    仅看变更
                  </button>
                </div>
                <p v-if="baseStatus === 'loading'" class="inspector__none" data-testid="proposal-base-loading">
                  正在加载基线版本 v{{ selectedProposal.base_version }}…
                </p>
                <p v-else-if="baseStatus === 'error'" class="inspector__proposal-error" data-testid="proposal-base-error">
                  基线版本内容加载失败，无法显示差异对比。
                </p>
                <p v-else-if="baseStatus === 'idle'" class="inspector__none" data-testid="proposal-base-unavailable">
                  未记录可用的基线版本，无法显示差异对比。
                </p>
                <div v-else class="inspector__proposal-diff" data-testid="proposal-diff" :data-mode="compareMode">
                  <div
                    v-for="(row, dIdx) in proposalDiffRows"
                    :key="dIdx"
                    class="proposal-diff-row"
                    :class="`proposal-diff-row--${row.kind}`"
                    :data-testid="row.kind === 'removed' ? `proposal-diff-removed-${dIdx}` : `proposal-diff-row-${dIdx}`"
                  >
                    <span class="proposal-diff-row__mark">{{
                      row.kind === 'added' ? '+' : row.kind === 'removed' ? '-' : row.kind === 'fold' ? '…' : ' '
                    }}</span>
                    <span class="proposal-diff-row__text">{{
                      row.kind === 'fold' ? `省略 ${row.count ?? 0} 行未变化内容` : row.text
                    }}</span>
                  </div>
                </div>
              </div>
            </div>

            <p v-if="unresolvedCount(selectedItem) > 0" class="inspector__comment-warning" data-testid="unresolved-comment-warning">
              仍有 {{ unresolvedCount(selectedItem) }} 条未解决批注，请先核对后再审批。
            </p>

            <section class="inspector__ledger-mutations" data-testid="ledger-mutations">
              <h4>账本新增变更（批准前请务必核对）</h4>
              <ul
                v-if="asPendingLedgerAdds(selectedItem).length > 0"
                class="wiki-pending-ledger-adds"
                data-testid="pending-ledger-adds"
              >
                <li
                  v-for="(spec, aIdx) in asPendingLedgerAdds(selectedItem)"
                  :key="`add-${aIdx}`"
                  :data-testid="`pending-ledger-add-${aIdx}`"
                >
                  {{ ledgerAddLabel(spec) }}
                </li>
              </ul>
              <p v-else class="inspector__none" data-testid="no-pending-ledger-adds">无新增账本变更。</p>

              <h4>将撤回或断开的关系与理由</h4>
              <ul
                v-if="asRetractLinks(selectedItem).length > 0"
                class="wiki-pending-retracts"
                data-testid="pending-retract-links"
              >
                <li
                  v-for="(spec, rIdx) in asRetractLinks(selectedItem)"
                  :key="`retract-${rIdx}`"
                  :data-testid="`pending-retract-${rIdx}`"
                >
                  <span>撤回 {{ retractTargetLabel(spec) }}</span>
                  <span v-if="spec.reason"> · 原因：{{ spec.reason }}</span>
                </li>
              </ul>
              <p v-else class="inspector__none" data-testid="no-retract-links">无撤回或断开的关系。</p>
            </section>
          </section>

          <section
            v-if="selectedItem.kind === 'SPACE_PENDING'"
            class="inspector__space-pending"
            data-testid="space-pending-details"
          >
            <p class="inspector__none" data-testid="space-pending-details-unavailable">
              当前接口仅提供该目录待审项的摘要，具体变更详情暂不可用，请勿将其视为已完整核对。
            </p>
          </section>

          <section class="inspector__evidence" data-testid="evidence-section">
            <h4>附带原始依据</h4>
            <p v-if="evidenceStatus === 'loading' && evidenceEntries.length === 0" class="inspector__none" data-testid="evidence-loading">
              正在加载附带原始依据…
            </p>
            <p v-else-if="evidenceStatus === 'error' && evidenceEntries.length === 0" class="inspector__none inspector__proposal-error" data-testid="evidence-error">
              附带原始依据加载失败，请稍后重试。
            </p>
            <template v-else-if="evidenceEntries.length > 0">
              <MediaEvidencePlayer
                v-for="[obsId, observation] in evidenceEntries"
                :key="obsId"
                :observation="observation"
                :observation-id="obsId"
                :api="apiClient"
              />
            </template>
            <p v-else-if="evidenceStatus === 'unavailable'" class="inspector__none inspector__proposal-error" data-testid="evidence-unavailable">
              已知该待审项关联了原始依据，但当前无法投影展示，请谨慎审批。
            </p>
            <p v-else class="inspector__none" data-testid="no-evidence">暂无附带原始依据。</p>
          </section>

          <p v-if="guardMessage" class="inspector__guard" data-testid="approval-guard-message">{{ guardMessage }}</p>

          <label class="inspector__field">
            <span>审查批注（必填）</span>
            <textarea
              v-model="comment"
              data-testid="review-comment"
              rows="3"
              placeholder="请填写批准或驳回的理由"
              :disabled="!canAct"
            ></textarea>
          </label>

          <div class="inspector__actions">
            <button
              type="button"
              class="inspector__btn inspector__btn--approve"
              data-testid="approve-button"
              :disabled="!canApprove"
              @click="decide(selectedItem, true)"
            >
              批准
            </button>
            <button
              type="button"
              class="inspector__btn inspector__btn--reject"
              data-testid="reject-button"
              :disabled="!canReject"
              @click="decide(selectedItem, false)"
            >
              驳回
            </button>
          </div>

          <section v-if="isPeerLink(selectedItem)" class="inspector__revoke" data-testid="revoke-section">
            <h4>单方断开关联</h4>
            <label class="inspector__field">
              <span>断开理由（必填）</span>
              <textarea
                v-model="revokeReason"
                data-testid="revoke-reason"
                rows="2"
                placeholder="请填写单方断开的原因"
                :disabled="!canAct"
              ></textarea>
            </label>
            <button
              type="button"
              class="inspector__btn inspector__btn--revoke"
              data-testid="revoke-button"
              :disabled="!canRevoke"
              @click="revoke(selectedItem)"
            >
              单方断开关联
            </button>
          </section>
        </template>

        <p
          v-if="alertMessage"
          class="approval-queue__alert"
          :class="`approval-queue__alert--${alertKind}`"
          data-testid="review-alert"
          role="status"
        >
          {{ alertMessage }}
        </p>
      </aside>
    </div>
  </section>
</template>

<style scoped>
.approval-queue { display: flex; flex-direction: column; flex: 1; min-height: 0; color: var(--erya-text-primary); }
.approval-queue__toolbar { display: flex; align-items: center; justify-content: space-between; padding: 8px 14px; border-bottom: 1px solid var(--erya-border-subtle); }
.approval-queue__summary { display: flex; align-items: center; gap: 8px; }
.approval-queue__title { font-family: var(--erya-font-display); font-size: 14px; font-weight: 600; }
.approval-queue__count { font-variant-numeric: tabular-nums; font-size: 11px; padding: 1px 6px; border: 1px solid var(--erya-border-strong); color: var(--erya-signal-amber); }
.approval-queue__scope { font-size: 11px; padding: 1px 6px; border: 1px solid var(--erya-signal-ice); color: var(--erya-signal-ice); display: inline-flex; gap: 4px; align-items: center; }
.approval-queue__scope-clear { border: 0; background: transparent; color: inherit; cursor: pointer; font-size: 11px; padding: 0; }
.approval-queue__refresh { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-secondary); font-size: 11px; padding: 3px 10px; cursor: pointer; }
.approval-queue__body { display: flex; flex: 1; min-height: 0; overflow: hidden; }
.approval-queue__list { flex: 1; min-width: 0; overflow-y: auto; padding: 12px 14px; }
.approval-queue__inspector { width: 428px; flex: 0 0 428px; border-left: 1px solid var(--erya-border-subtle); background: var(--erya-bg-surface); padding: 14px; overflow-y: auto; }
.approval-queue__state, .approval-queue__inspector-empty, .approval-queue__capped { color: var(--erya-text-secondary); font-size: 12px; }
.approval-queue__items { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 6px; }
.approval-card { width: 100%; text-align: left; display: flex; flex-direction: column; gap: 4px; border: 1px solid var(--erya-border-subtle); background: var(--erya-bg-surface); color: var(--erya-text-primary); padding: 8px 10px; cursor: pointer; font-family: var(--erya-font-body); font-size: 12px; }
.approval-card:hover { border-color: var(--erya-border-strong); }
.approval-card.is-selected { border-color: var(--erya-signal-ice); background: var(--erya-bg-elevated); }
.approval-card__top { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; }
.wiki-pending-list__kind { font-size: 11px; padding: 1px 6px; border: 1px solid var(--erya-border-subtle); color: var(--erya-text-secondary); }
.approval-card__status, .approval-card__comments { font-size: 11px; color: var(--erya-signal-amber); }
.approval-card__headline { font-size: 13px; color: var(--erya-text-primary); }
.approval-card__author { font-size: 11px; color: var(--erya-text-muted); }
.approval-queue__filters { display: flex; flex-wrap: wrap; gap: 5px; margin-bottom: 10px; }
.approval-filter-pill { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-secondary); font-family: var(--erya-font-body); font-size: 11px; padding: 3px 8px; cursor: pointer; white-space: nowrap; }
.approval-filter-pill.is-active { border-color: var(--erya-signal-ice); color: #dce5f0; background: rgba(77, 115, 150, 0.18); }
.overlay-card { cursor: pointer; }
.overlay-card__actions { display: flex; flex-wrap: wrap; gap: 5px; margin-top: 2px; }
.approval-card__action { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 11px; padding: 2px 7px; cursor: pointer; }
.approval-card__action--ice { border-color: var(--erya-signal-ice); color: var(--erya-signal-ice); }
.approval-card__action--crimson { border-color: var(--erya-signal-crimson); color: #df7b7e; }
.approval-card__rev { font-family: var(--erya-font-mono, monospace); font-size: 10.5px; color: var(--erya-text-muted); }
.approval-card__excerpt, .approval-card__change { font-size: 11.5px; color: var(--erya-text-secondary); }
.inspector__header { display: flex; align-items: center; gap: 8px; margin-bottom: 10px; }
.inspector__kind { font-family: var(--erya-font-display); font-size: 14px; font-weight: 600; }
.inspector__status { font-size: 11px; color: var(--erya-signal-amber); }
.inspector__spo { border: 1px solid var(--erya-border-strong); margin-bottom: 12px; }
.spo-row { display: grid; grid-template-columns: 92px 1fr; gap: 8px; padding: 7px 9px; border-bottom: 1px solid var(--erya-border-subtle); font-size: 12px; }
.spo-row:last-child { border-bottom: 0; }
.spo-row__label { color: var(--erya-text-muted); }
.spo-row__value { color: var(--erya-text-primary); word-break: break-word; }
.inspector__summary { font-size: 12px; color: var(--erya-text-secondary); margin: 0 0 12px; }
.inspector__wiki, .inspector__evidence, .inspector__revoke { border-top: 1px solid var(--erya-border-subtle); padding-top: 10px; margin-top: 10px; }
.inspector__wiki h4, .inspector__evidence h4, .inspector__revoke h4, .inspector__ledger-mutations h4 { margin: 0 0 6px; font-size: 12px; font-weight: 600; color: var(--erya-text-primary); }
.inspector__proposal-markdown { white-space: pre-wrap; word-break: break-word; background: var(--erya-bg-inset); border: 1px solid var(--erya-border-subtle); padding: 8px; font-size: 11px; max-height: 180px; overflow: auto; }
.inspector__proposal-summary, .inspector__proposal-version { margin: 0 0 4px; font-size: 12px; color: var(--erya-text-secondary); }
.inspector__proposal-compare { margin-top: 8px; border-top: 1px solid var(--erya-border-subtle); padding-top: 8px; }
.inspector__compare-modes { display: flex; gap: 6px; margin-bottom: 6px; }
.inspector__mode-btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-secondary); font-family: var(--erya-font-body); font-size: 11px; padding: 3px 8px; cursor: pointer; }
.inspector__mode-btn.is-active { border-color: var(--erya-signal-ice); color: #bfe3f2; }
.inspector__proposal-error { font-size: 11px; color: #e4b6b8; margin: 0 0 6px; }
.inspector__proposal-diff { border: 1px solid var(--erya-border-subtle); background: var(--erya-bg-inset); max-height: 220px; overflow: auto; font-family: var(--erya-font-mono, monospace); font-size: 11px; }
.proposal-diff-row { display: flex; gap: 6px; padding: 1px 6px; white-space: pre-wrap; word-break: break-word; }
.proposal-diff-row__mark { width: 10px; flex: 0 0 10px; color: var(--erya-text-muted); }
.proposal-diff-row--added { background: rgba(60, 140, 110, 0.16); color: #a9d3c3; }
.proposal-diff-row--removed { background: rgba(154, 56, 68, 0.18); color: #e4b6b8; }
.proposal-diff-row--fold { color: var(--erya-text-muted); font-style: italic; }
.inspector__space-pending { border-top: 1px solid var(--erya-border-subtle); padding-top: 10px; margin-top: 10px; }
.inspector__comment-warning, .inspector__guard { font-size: 12px; color: #e2cb9b; border: 1px solid var(--erya-signal-amber); background: rgba(154, 120, 56, 0.14); padding: 6px 8px; margin: 8px 0; }
.inspector__ledger-mutations { border: 1px solid var(--erya-signal-amber); background: rgba(154, 120, 56, 0.08); padding: 8px; margin: 8px 0; }
.wiki-pending-ledger-adds, .wiki-pending-retracts { list-style: none; margin: 0 0 8px; padding: 0; display: flex; flex-direction: column; gap: 4px; font-size: 12px; }
.inspector__none { margin: 0 0 8px; font-size: 11px; color: var(--erya-text-muted); }
.inspector__field { display: flex; flex-direction: column; gap: 4px; font-size: 12px; color: var(--erya-text-secondary); margin: 8px 0; }
.inspector__field textarea { background: var(--erya-bg-inset); border: 1px solid var(--erya-border-strong); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 8px; resize: vertical; }
.inspector__actions { display: flex; gap: 8px; margin: 10px 0; }
.inspector__btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 14px; cursor: pointer; }
.inspector__btn:disabled { opacity: 0.45; cursor: not-allowed; }
.inspector__btn--approve:not(:disabled) { border-color: var(--erya-signal-sage); color: #a9d3c3; }
.inspector__btn--reject:not(:disabled), .inspector__btn--revoke:not(:disabled) { border-color: var(--erya-signal-crimson); color: #e4b6b8; }
.approval-queue__alert { margin: 10px 0 0; font-size: 12px; padding: 6px 8px; border: 1px solid var(--erya-border-strong); color: var(--erya-text-secondary); }
.approval-queue__alert--error { border-color: var(--erya-signal-crimson); color: #e4b6b8; }
@media (max-width: 1120px) { .approval-queue__body { overflow-x: auto; } }
</style>
