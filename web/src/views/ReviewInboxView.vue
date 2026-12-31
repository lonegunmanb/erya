<script setup lang="ts">
import { computed, inject, onMounted, ref, watch } from 'vue'
import { routerKey } from 'vue-router'
import type {
  CatalogResp,
  CatalogSpaceNode,
  InboxItem,
  RollbackBotResult,
  WikiApi,
  WikiReviewReq,
} from '../api/wiki'
import { HttpWikiApi, isApiError } from '../api/wiki'
import { HttpOverlayApi, type OverlayApi } from '../api/overlay'
import { maskHasGovern } from '../api/spaceApi'
import {
  parseSpawnDriftDetails,
  type SemanticManifestSummary,
  type SpawnProposalDriftDetails,
  type SpawnProposalPreviewResp,
  type SpawnProposalSummary,
} from '../api/stage7'
import { sessionState } from '../api/session'
import ApprovalQueuePane from '../components/review/ApprovalQueuePane.vue'
import DraftsPane from '../components/review/DraftsPane.vue'
import RevokedLinksPane from '../components/review/RevokedLinksPane.vue'
import BotRollbackPane from '../components/review/BotRollbackPane.vue'
import SpaceSettingsPanel from '../components/space/SpaceSettingsPanel.vue'
import SpawnDriftReviewCard from '../components/inbox/SpawnDriftReviewCard.vue'
import OverlayReviewDetailPane from '../components/inbox/OverlayReviewDetailPane.vue'

type InboxTab = 'pending' | 'drafts' | 'revoked' | 'rollback' | 'settings'

const props = defineProps<{
  api?: WikiApi
  spacePath?: string
  entityId?: string
  initialTab?: string
  spawnProposalId?: string
  spawnPreview?: SpawnProposalPreviewResp | null
  manifestSummary?: SemanticManifestSummary | null
  overlayApi?: OverlayApi
  initialKind?: string
}>()

const fallbackApi = new HttpWikiApi()
const apiClient = computed<WikiApi>(() => props.api ?? fallbackApi)
const router = inject(routerKey, null)
const fallbackOverlayApi = new HttpOverlayApi()
const overlayApiClient = computed<OverlayApi>(() => props.overlayApi ?? fallbackOverlayApi)
const overlayDiscardFocusToken = ref(0)
function routeKindSnapshot(): string {
  const raw = router?.currentRoute.value.query.kind
  if (Array.isArray(raw)) return (raw[0] ?? '').trim()
  return typeof raw === 'string' ? raw.trim() : ''
}
const initialRouteKind = routeKindSnapshot()
const initialOverlayKind = computed(() => (props.initialKind ?? initialRouteKind).trim())

const scopeSpace = ref((props.spacePath ?? '').trim())
const scopeEntity = ref((props.entityId ?? '').trim())
const draftSpaceInput = ref(scopeSpace.value)
const draftEntityInput = ref(scopeEntity.value)

function normalizeTab(raw?: string): InboxTab {
  switch (raw) {
    case 'drafts':
    case 'revoked':
    case 'rollback':
    case 'settings':
    case 'pending':
      return raw
    default:
      return 'pending'
  }
}

const activeTab = ref<InboxTab>(normalizeTab(props.initialTab))
const approvalQueueRef = ref<InstanceType<typeof ApprovalQueuePane> | null>(null)
const pendingCount = ref(0)
const draftsCount = ref(0)
const revokedCount = ref(0)
const eventsExpanded = ref(false)
const catalog = ref<CatalogResp | null>(null)
const lastDecision = ref('')
const lastRollback = ref<RollbackBotResult | null>(null)
const selectedInboxItem = ref<InboxItem | null>(null)
const driftedProposals = ref<Record<string, SpawnProposalDriftDetails>>({})
const driftProposalId = ref('')
const driftComment = ref('')
const driftBusy = ref(false)
const driftError = ref('')
const loadedSpawnPreview = ref<SpawnProposalPreviewResp | null>(null)
const repreviewedDigest = ref('')
const spawnCardDismissed = ref(false)
let catalogToken = 0
let accountEpoch = 0
let previewToken = 0
let repreviewToken = 0
let lastPreviewFetchKey = ''

const selectedProposalId = computed(() =>
  selectedInboxItem.value?.kind === 'WIKI_PROPOSAL'
    ? (selectedInboxItem.value.proposal_id ?? '').trim()
    : '',
)

const activeSpawnProposalId = computed(
  () => selectedProposalId.value || driftProposalId.value || props.spawnProposalId || '',
)

const activeDrift = computed<SpawnProposalDriftDetails | null>(() => {
  const pid = activeSpawnProposalId.value
  return pid ? (driftedProposals.value[pid] ?? null) : null
})

const driftedProposalIds = computed<string[]>(() => Object.keys(driftedProposals.value))

const effectiveSpawnPreview = computed<SpawnProposalPreviewResp | null>(() => {
  if (selectedInboxItem.value) {
    return loadedSpawnPreview.value
  }
  return loadedSpawnPreview.value ?? props.spawnPreview ?? null
})

const showSpawnCard = computed(
  () =>
    !spawnCardDismissed.value &&
    activeTab.value === 'pending' &&
    Boolean(activeDrift.value || effectiveSpawnPreview.value || props.manifestSummary),
)

function isAccountCurrent(capturedSession: string, capturedEpoch: number): boolean {
  return capturedSession === sessionKey.value && capturedEpoch === accountEpoch
}

function clearDriftForProposal(proposalId: string): void {
  if (!proposalId || !(proposalId in driftedProposals.value)) return
  const next = { ...driftedProposals.value }
  delete next[proposalId]
  driftedProposals.value = next
  if (driftProposalId.value === proposalId) {
    driftProposalId.value = ''
    driftComment.value = ''
    repreviewedDigest.value = ''
    driftError.value = ''
  }
}

function isEventProposal(item: InboxItem | null): boolean {
  if (!item || item.kind !== 'WIKI_PROPOSAL') return false
  const proposalId = (item.proposal_id ?? '').trim()
  if (!proposalId) return false
  const eid = (item.entity_id ?? '').trim()
  const reg = eid ? catalog.value?.catalog?.entity_registry?.[eid] : undefined
  if (reg && typeof reg.object_kind === 'string' && reg.object_kind.trim() !== '') {
    return reg.object_kind.trim().toLowerCase() === 'event'
  }
  return eid.toLowerCase().startsWith('event:')
}

async function loadSelectedSpawnPreview(): Promise<void> {
  const item = selectedInboxItem.value
  if (!isEventProposal(item)) return
  const proposalId = (item!.proposal_id ?? '').trim()
  const getter = apiClient.value.getProposalSpawnPreview
  if (!proposalId || !getter) return
  const fetchKey = `${sessionKey.value}|${accountEpoch}|${proposalId}`
  if (lastPreviewFetchKey === fetchKey) return
  lastPreviewFetchKey = fetchKey
  const token = ++previewToken
  const capturedSession = sessionKey.value
  const capturedEpoch = accountEpoch
  try {
    const resp = await getter.call(apiClient.value, proposalId)
    if (
      token !== previewToken ||
      !isAccountCurrent(capturedSession, capturedEpoch) ||
      selectedProposalId.value !== proposalId
    ) {
      return
    }
    loadedSpawnPreview.value = resp ?? null
  } catch {
    if (
      token !== previewToken ||
      !isAccountCurrent(capturedSession, capturedEpoch) ||
      selectedProposalId.value !== proposalId
    ) {
      return
    }
    loadedSpawnPreview.value = null
  }
}

function handleSelectedInboxItem(item: InboxItem | null): void {
  const prevId = selectedProposalId.value
  const nextId = item?.kind === 'WIKI_PROPOSAL' ? (item.proposal_id ?? '').trim() : ''
  selectedInboxItem.value = item
  if (prevId !== nextId) {
    previewToken += 1
    repreviewToken += 1
    lastPreviewFetchKey = ''
    loadedSpawnPreview.value = null
    repreviewedDigest.value = ''
    driftError.value = ''
    spawnCardDismissed.value = false
  }
  void loadSelectedSpawnPreview()
}

const approvalApiClient = computed<WikiApi>(() => {
  const base = apiClient.value
  if (!base.reviewWikiProposal) return base
  return new Proxy(base, {
    get(target, prop, receiver) {
      if (prop === 'reviewWikiProposal') {
        return async (proposalId: string, req: WikiReviewReq) => {
          const capturedSession = sessionKey.value
          const capturedEpoch = accountEpoch
          if (req.approve && !req.preview_digest && driftedProposals.value[proposalId]) {
            throw new Error(
              '该提案的建单目标已漂移，请先在上方漂移核验卡片中重新预览并确认后再批准。',
            )
          }
          try {
            const resp = await target.reviewWikiProposal!.call(target, proposalId, req)
            if (!isAccountCurrent(capturedSession, capturedEpoch)) return resp
            clearDriftForProposal(proposalId)
            return resp
          } catch (error) {
            if (!isAccountCurrent(capturedSession, capturedEpoch)) {
              throw error
            }
            if (isApiError(error, 409, 'SPAWN_PROPOSAL_DRIFTED')) {
              const parsed = parseSpawnDriftDetails(error.details)
              if (parsed) {
                driftedProposals.value = {
                  ...driftedProposals.value,
                  [proposalId]: parsed,
                }
                driftProposalId.value = proposalId
                driftComment.value = req.comment
                repreviewedDigest.value = ''
                driftError.value = ''
                spawnCardDismissed.value = false
              }
            }
            throw error
          }
        }
      }
      const value = Reflect.get(target, prop, receiver)
      return typeof value === 'function' ? value.bind(target) : value
    },
  })
})

const sessionKey = computed(() =>
  [
    String(sessionState.generation),
    String(sessionState.epoch),
    sessionState.authenticated ? 'auth' : 'anon',
    sessionState.signOutUnconfirmed ? 'signout' : '',
    sessionState.suspended ? 'suspended' : '',
    sessionState.identityId,
    sessionState.principalKind,
  ].join('|'),
)

const hasScope = computed(() => scopeSpace.value !== '' || scopeEntity.value !== '')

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

function resolveGrantAlongTree(
  subject: string,
  basePath: string,
  spaces: Record<string, CatalogSpaceNode>,
): number {
  if (!subject || !basePath) return 0
  let mask = 0
  for (const path of ancestorPaths(basePath)) {
    const node = spaces[path]
    if (!node) continue
    if (path !== '/' && node.vault_fence === true) mask = 0
    mask |= Number(node.user_grants?.[subject] ?? 0)
  }
  return mask
}

function canGovernOverlaySpace(spacePath: string): boolean {
  const kind = (sessionState.principalKind ?? '').trim().toUpperCase()
  const identity = (sessionState.identityId ?? '').trim()
  if ((kind !== 'USER' && kind !== 'HUMAN') || identity === '') return false
  const spaces = catalog.value?.catalog?.spaces ?? {}
  return maskHasGovern(resolveGrantAlongTree(identity, spacePath.trim(), spaces))
}

function canApproveOverlayItem(item: InboxItem | null | undefined): boolean {
  if (!item || item.kind !== 'OVERLAY') return false
  return canGovernOverlaySpace(item.space_path ?? '')
}

const tabs = computed(() => [
  { key: 'pending' as InboxTab, label: '⏳ 待我审批', badge: pendingCount.value, badgeKind: 'amber' },
  { key: 'drafts' as InboxTab, label: '✎ 我的草稿', badge: draftsCount.value, badgeKind: 'ice' },
  { key: 'revoked' as InboxTab, label: '⊘ 单方撤回记录', badge: revokedCount.value, badgeKind: 'muted' },
  { key: 'rollback' as InboxTab, label: '▲ 故障 Bot 批量回退', badge: 0, badgeKind: 'crimson' },
  { key: 'settings' as InboxTab, label: '⚙ 目录设置', badge: 0, badgeKind: 'muted' },
])

watch(
  () => props.spacePath,
  (next) => {
    const value = (next ?? '').trim()
    if (value !== scopeSpace.value) {
      scopeSpace.value = value
      draftSpaceInput.value = value
    }
  },
)

watch(
  () => props.entityId,
  (next) => {
    const value = (next ?? '').trim()
    if (value !== scopeEntity.value) {
      scopeEntity.value = value
      draftEntityInput.value = value
    }
  },
)

watch(
  () => props.initialTab,
  (next) => {
    if (next) activeTab.value = normalizeTab(next)
  },
)

function applyScope(): void {
  scopeSpace.value = draftSpaceInput.value.trim()
  scopeEntity.value = draftEntityInput.value.trim()
}

function clearSpaceScope(): void {
  scopeSpace.value = ''
  draftSpaceInput.value = ''
}

function clearEntityScope(): void {
  scopeEntity.value = ''
  draftEntityInput.value = ''
}

function clearAllScope(): void {
  clearSpaceScope()
  clearEntityScope()
}

function handleDecided(item: InboxItem): void {
  if (item.kind === 'WIKI_PROPOSAL' && item.proposal_id) {
    clearDriftForProposal(item.proposal_id)
  }
  lastDecision.value =
    item.kind === 'WIKI_PROPOSAL'
      ? '已处理词条修改建议。'
      : item.kind === 'PEER_LINK_SOURCE' || item.kind === 'PEER_LINK_TARGET'
        ? '已处理外部关联申请。'
        : item.kind === 'OVERLAY'
          ? '已处理描图纸待审项。'
          : '已处理目录待审项。'
}

function handleOverlayOpenGraph(spacePath: string, overlayId: string, drawerTab?: string): void {
  const targetOverlay = (overlayId ?? '').trim()
  if (targetOverlay === '') return
  const targetSpace = (spacePath || scopeSpace.value || '').trim()
  const query: Record<string, string> = { overlay: targetOverlay }
  if (targetSpace !== '') query.space = targetSpace
  if (drawerTab) query.drawer = drawerTab
  if (router) void router.push({ path: '/graph', query })
}

function handleOverlayDecided(status: 'APPLIED' | 'DISCARDED', item: InboxItem | null): void {
  const label = (item?.title || item?.overlay_id || '').trim()
  lastDecision.value =
    status === 'APPLIED'
      ? `已批准并 Apply 合入描图纸${label ? `「${label}」` : ''}。`
      : `已撤销描图纸${label ? `「${label}」` : ''}。`
  selectedInboxItem.value = null
  void approvalQueueRef.value?.reload()
}

function handleOverlayRequestDiscard(): void {
  overlayDiscardFocusToken.value += 1
}

function handleRollbackCommitted(result: RollbackBotResult): void {
  lastRollback.value = result
}

async function handleSpawnDirectApprove(payload: {
  proposalId: string
  previewDigest?: string
}): Promise<void> {
  const reviewer = apiClient.value.reviewWikiProposal
  if (!reviewer || !payload.proposalId) return
  if (driftedProposals.value[payload.proposalId]) return
  const capturedSession = sessionKey.value
  const capturedEpoch = accountEpoch
  driftBusy.value = true
  driftError.value = ''
  try {
    await reviewer.call(apiClient.value, payload.proposalId, {
      approve: true,
      comment: driftComment.value || '核对建单预览无误后批准',
      preview_digest: payload.previewDigest,
    })
    if (!isAccountCurrent(capturedSession, capturedEpoch)) return
    clearDriftForProposal(payload.proposalId)
    loadedSpawnPreview.value = null
    lastPreviewFetchKey = ''
    lastDecision.value = '已按当前建单预览完成审批。'
    await approvalQueueRef.value?.reload()
  } catch (error) {
    if (!isAccountCurrent(capturedSession, capturedEpoch)) return
    if (isApiError(error, 409, 'SPAWN_PROPOSAL_DRIFTED')) {
      const parsed = parseSpawnDriftDetails(error.details)
      if (parsed) {
        driftedProposals.value = {
          ...driftedProposals.value,
          [payload.proposalId]: parsed,
        }
        driftProposalId.value = payload.proposalId
        repreviewedDigest.value = ''
        spawnCardDismissed.value = false
        return
      }
    }
    driftError.value = error instanceof Error ? error.message : '审批提交失败，请稍后重试。'
  } finally {
    if (isAccountCurrent(capturedSession, capturedEpoch)) {
      driftBusy.value = false
    }
  }
}

async function handleSpawnRepreview(proposalId: string): Promise<void> {
  const repreview = apiClient.value.repreviewProposal
  if (!repreview || !proposalId) return
  const token = ++repreviewToken
  const capturedSession = sessionKey.value
  const capturedEpoch = accountEpoch
  repreviewedDigest.value = ''
  driftBusy.value = true
  driftError.value = ''
  try {
    const fresh = await repreview.call(apiClient.value, proposalId)
    if (
      token !== repreviewToken ||
      !isAccountCurrent(capturedSession, capturedEpoch) ||
      activeSpawnProposalId.value !== proposalId
    ) {
      return
    }
    loadedSpawnPreview.value = fresh
    const freshDigest = (fresh.preview_digest ?? '').trim()
    const currentDrift = driftedProposals.value[proposalId]
    if (currentDrift && freshDigest !== '') {
      driftedProposals.value = {
        ...driftedProposals.value,
        [proposalId]: {
          ...currentDrift,
          after: fresh.live_summary ?? fresh.spawn_summary,
          fresh_preview_digest: freshDigest,
        },
      }
      repreviewedDigest.value = freshDigest
    }
  } catch (error) {
    if (
      token !== repreviewToken ||
      !isAccountCurrent(capturedSession, capturedEpoch) ||
      activeSpawnProposalId.value !== proposalId
    ) {
      return
    }
    repreviewedDigest.value = ''
    driftError.value = error instanceof Error ? error.message : '重新预览失败，请稍后重试。'
  } finally {
    if (token === repreviewToken && isAccountCurrent(capturedSession, capturedEpoch)) {
      driftBusy.value = false
    }
  }
}

async function handleSpawnConfirmDrifted(payload: {
  proposalId: string
  previewDigest: string
  confirmedSummary: SpawnProposalSummary
}): Promise<void> {
  const reviewer = apiClient.value.reviewWikiProposal
  if (!reviewer || !payload.proposalId) return
  const expectedDigest = payload.previewDigest.trim()
  if (expectedDigest === '' || repreviewedDigest.value !== expectedDigest) {
    driftError.value = '请先成功重新预览最新建单效果后再确认批准。'
    return
  }
  const capturedSession = sessionKey.value
  const capturedEpoch = accountEpoch
  driftBusy.value = true
  driftError.value = ''
  try {
    await reviewer.call(apiClient.value, payload.proposalId, {
      approve: true,
      comment: driftComment.value || '已重新核对最新建单效果并确认批准',
      preview_digest: payload.previewDigest,
      confirmed_spawn_summary: payload.confirmedSummary,
    })
    if (!isAccountCurrent(capturedSession, capturedEpoch)) return
    clearDriftForProposal(payload.proposalId)
    loadedSpawnPreview.value = null
    lastPreviewFetchKey = ''
    repreviewedDigest.value = ''
    driftProposalId.value = ''
    driftComment.value = ''
    lastDecision.value = '已按最新建单效果完成审批。'
    await approvalQueueRef.value?.reload()
  } catch (error) {
    if (!isAccountCurrent(capturedSession, capturedEpoch)) return
    if (isApiError(error, 409, 'SPAWN_PROPOSAL_DRIFTED')) {
      const parsed = parseSpawnDriftDetails(error.details)
      if (parsed) {
        driftedProposals.value = {
          ...driftedProposals.value,
          [payload.proposalId]: parsed,
        }
        repreviewedDigest.value = ''
        driftError.value = '建单目标再次发生变化，请重新核对并确认。'
        return
      }
    }
    driftError.value = error instanceof Error ? error.message : '确认审批失败，请稍后重试。'
  } finally {
    if (isAccountCurrent(capturedSession, capturedEpoch)) {
      driftBusy.value = false
    }
  }
}

function resetAccountState(): void {
  catalogToken += 1
  accountEpoch += 1
  previewToken += 1
  repreviewToken += 1
  lastPreviewFetchKey = ''
  catalog.value = null
  pendingCount.value = 0
  draftsCount.value = 0
  revokedCount.value = 0
  lastDecision.value = ''
  lastRollback.value = null
  selectedInboxItem.value = null
  driftedProposals.value = {}
  driftProposalId.value = ''
  driftComment.value = ''
  driftBusy.value = false
  driftError.value = ''
  loadedSpawnPreview.value = null
  repreviewedDigest.value = ''
  spawnCardDismissed.value = false
}

async function loadCatalog(): Promise<void> {
  const getter = apiClient.value.getCatalog
  if (!getter) return
  const token = ++catalogToken
  const key = sessionKey.value
  try {
    const response = await getter.call(apiClient.value)
    if (token !== catalogToken || key !== sessionKey.value) return
    catalog.value = response ?? null
    void loadSelectedSpawnPreview()
  } catch {
    if (token !== catalogToken || key !== sessionKey.value) return
    // Catalog is optional enrichment; panes degrade gracefully without it.
  }
}

watch(
  sessionKey,
  () => {
    resetAccountState()
    const hasSession = sessionState.authenticated || sessionState.identityId.trim() !== ''
    if (hasSession) {
      void loadCatalog()
    }
  },
  { flush: 'sync' },
)

onMounted(() => void loadCatalog())
</script>

<template>
  <main class="review-inbox" data-testid="review-inbox-view">
    <header class="review-inbox__bar">
      <div class="review-inbox__title">
        <h1>审查与待办</h1>
        <p>集中处理待我审批、我的草稿、单方撤回记录、故障 Bot 回退与目录设置。</p>
      </div>
    </header>

    <section class="review-inbox__scope" data-testid="scope-bar">
      <div class="scope-inputs">
        <label>
          <span>目录筛选</span>
          <input
            v-model="draftSpaceInput"
            data-testid="scope-space-input"
            placeholder="留空表示全部目录"
          />
        </label>
        <label>
          <span>词条筛选</span>
          <input
            v-model="draftEntityInput"
            data-testid="scope-entity-input"
            placeholder="留空表示全部词条"
          />
        </label>
        <button type="button" class="scope-btn" data-testid="scope-apply" @click="applyScope">
          应用筛选
        </button>
        <button
          v-if="hasScope"
          type="button"
          class="scope-btn scope-btn--ghost"
          data-testid="scope-clear-all"
          @click="clearAllScope"
        >
          清除全部范围
        </button>
      </div>
      <div class="scope-capsules" data-testid="scope-capsules">
        <span v-if="!hasScope" class="scope-capsules__global" data-testid="scope-global">
          当前为全局维护者收件箱
        </span>
        <span v-if="scopeSpace" class="scope-capsule" data-testid="scope-space-capsule">
          目录 {{ scopeSpace }} ×
          <button
            type="button"
            class="scope-capsule__clear"
            data-testid="scope-space-clear"
            @click="clearSpaceScope"
          >
            清除
          </button>
        </span>
        <span v-if="scopeEntity" class="scope-capsule" data-testid="scope-entity-capsule">
          词条 {{ scopeEntity }} ×
          <button
            type="button"
            class="scope-capsule__clear"
            data-testid="scope-entity-clear"
            @click="clearEntityScope"
          >
            清除
          </button>
        </span>
      </div>
    </section>

    <nav class="review-inbox__tabs" role="tablist" aria-label="审查与待办分类">
      <button
        v-for="tab in tabs"
        :key="tab.key"
        type="button"
        role="tab"
        class="review-tab"
        :class="{ 'is-active': activeTab === tab.key }"
        :aria-selected="activeTab === tab.key"
        :data-testid="`inbox-tab-${tab.key}`"
        @click="activeTab = tab.key"
      >
        <span>{{ tab.label }}</span>
        <span
          v-if="tab.key !== 'settings' && tab.key !== 'rollback'"
          class="review-tab__badge"
          :class="`review-tab__badge--${tab.badgeKind}`"
          :data-testid="`inbox-badge-${tab.key}`"
        >
          {{ tab.badge }}
        </span>
      </button>
    </nav>

    <p v-if="lastDecision" class="review-inbox__notice" data-testid="inbox-decision-notice">
      {{ lastDecision }}
    </p>
    <p v-if="lastRollback" class="review-inbox__notice" data-testid="inbox-rollback-notice">
      已完成批量回退，共撤回 {{ lastRollback.tombstone_count }} 条账本记录（可能包含观察、声明与关联）。
    </p>

    <SpawnDriftReviewCard
      v-if="showSpawnCard"
      :proposal-id="activeSpawnProposalId"
      :preview="effectiveSpawnPreview"
      :drift="activeDrift"
      :manifest-summary="props.manifestSummary"
      :busy="driftBusy"
      :error="driftError"
      :repreviewed-digest="repreviewedDigest"
      @approve-direct="handleSpawnDirectApprove"
      @repreview="handleSpawnRepreview"
      @confirm-drifted="handleSpawnConfirmDrifted"
      @dismiss="spawnCardDismissed = true"
    />

    <div class="review-inbox__body">
      <ApprovalQueuePane
        v-if="activeTab === 'pending'"
        ref="approvalQueueRef"
        :key="`pending-${sessionKey}`"
        :api="approvalApiClient"
        :space-path="scopeSpace"
        :entity-id="scopeEntity"
        :drift-locked-proposal-ids="driftedProposalIds"
        :initial-kind="initialOverlayKind"
        :overlay-api="overlayApiClient"
        :can-approve-overlay="canApproveOverlayItem(selectedInboxItem)"
        @count="pendingCount = $event"
        @select="handleSelectedInboxItem"
        @decided="handleDecided"
        @open-graph="handleOverlayOpenGraph"
        @overlay-decided="handleOverlayDecided"
        @request-discard="handleOverlayRequestDiscard"
        @clear-scope="clearAllScope"
      >
        <template #overlay-inspector="slotProps">
          <OverlayReviewDetailPane
            :overlay-id="String(slotProps.item?.overlay_id ?? '')"
            :space-path="String(slotProps.item?.space_path ?? scopeSpace)"
            :api="overlayApiClient"
            :can-approve="canApproveOverlayItem(slotProps.item)"
            :item="slotProps.item"
            :focus-discard-token="overlayDiscardFocusToken"
            @open-graph="handleOverlayOpenGraph"
            @decided="(status) => handleOverlayDecided(status, slotProps.item)"
          />
        </template>
      </ApprovalQueuePane>
      <DraftsPane
        v-else-if="activeTab === 'drafts'"
        :key="`drafts-${sessionKey}`"
        :api="apiClient"
        :space-path="scopeSpace"
        :entity-id="scopeEntity"
        :catalog="catalog"
        @count="draftsCount = $event"
      />
      <RevokedLinksPane
        v-else-if="activeTab === 'revoked'"
        :key="`revoked-${sessionKey}`"
        :api="apiClient"
        :space-path="scopeSpace"
        :entity-id="scopeEntity"
        :catalog="catalog"
        @count="revokedCount = $event"
      />
      <BotRollbackPane
        v-else-if="activeTab === 'rollback'"
        :key="`rollback-${sessionKey}`"
        :api="apiClient"
        :space-path="scopeSpace"
        :catalog="catalog"
        @committed="handleRollbackCommitted"
      />
      <SpaceSettingsPanel
        v-else-if="activeTab === 'settings'"
        :key="`settings-${sessionKey}`"
        :api="apiClient"
        :space-path="scopeSpace"
        :catalog="catalog"
      />
    </div>

    <footer class="review-inbox__events" data-testid="inbox-event-footer">
      <button
        type="button"
        class="review-inbox__events-toggle"
        data-testid="inbox-events-toggle"
        :aria-expanded="eventsExpanded"
        @click="eventsExpanded = !eventsExpanded"
      >
        {{ eventsExpanded ? '收起事件流说明' : '查看事件流说明' }}
      </button>
      <p v-if="eventsExpanded" class="review-inbox__events-note" data-testid="inbox-events-note">
        实时事件流仅在顶部遥测抽屉中展示，此处不建立额外连接；审批与回退结果会同步显示在页面上。
      </p>
    </footer>
  </main>
</template>

<style scoped>
.review-inbox { display: flex; flex-direction: column; flex: 1; min-height: 0; color: var(--erya-text-primary); background: var(--erya-bg-void); }
.review-inbox__bar { height: 44px; display: flex; align-items: center; padding: 0 16px; border-bottom: 1px solid var(--erya-border-subtle); background: var(--erya-bg-surface); }
.review-inbox__title { display: flex; align-items: baseline; gap: 10px; min-width: 0; }
.review-inbox__title h1 { margin: 0; font-family: var(--erya-font-display); font-size: 15px; font-weight: 600; }
.review-inbox__title p { margin: 0; font-size: 11px; color: var(--erya-text-muted); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.review-inbox__scope { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; padding: 10px 16px; border-bottom: 1px solid var(--erya-border-subtle); background: var(--erya-bg-surface); }
.scope-inputs { display: flex; flex-wrap: wrap; align-items: end; gap: 8px; }
.scope-inputs label { display: flex; flex-direction: column; gap: 3px; font-size: 11px; color: var(--erya-text-secondary); }
.scope-inputs input { background: var(--erya-bg-inset); border: 1px solid var(--erya-border-strong); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 5px 8px; width: 180px; }
.scope-btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 5px 12px; cursor: pointer; }
.scope-btn--ghost { background: transparent; color: var(--erya-text-secondary); }
.scope-capsules { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.scope-capsules__global { font-size: 11px; color: var(--erya-text-muted); }
.scope-capsule { display: inline-flex; align-items: center; gap: 6px; font-size: 11px; padding: 2px 8px; border: 1px solid var(--erya-signal-ice); color: var(--erya-signal-ice); }
.scope-capsule__clear { border: 0; background: transparent; color: inherit; cursor: pointer; font-size: 11px; padding: 0; text-decoration: underline; }
.review-inbox__tabs { display: flex; flex-wrap: wrap; gap: 2px; padding: 0 16px; border-bottom: 1px solid var(--erya-border-subtle); background: var(--erya-bg-surface); }
.review-tab { display: inline-flex; align-items: center; gap: 6px; border: 0; border-bottom: 2px solid transparent; background: transparent; color: var(--erya-text-secondary); font-family: var(--erya-font-body); font-size: 12px; padding: 8px 10px; cursor: pointer; }
.review-tab.is-active { color: var(--erya-text-primary); border-bottom-color: var(--erya-signal-ice); }
.review-tab__badge { font-variant-numeric: tabular-nums; font-size: 11px; padding: 0 5px; border: 1px solid var(--erya-border-strong); }
.review-tab__badge--amber { color: var(--erya-signal-amber); border-color: var(--erya-signal-amber); }
.review-tab__badge--ice { color: var(--erya-signal-ice); border-color: var(--erya-signal-ice); }
.review-tab__badge--crimson { color: var(--erya-signal-crimson); border-color: var(--erya-signal-crimson); }
.review-tab__badge--muted { color: var(--erya-text-muted); }
.review-inbox__notice { margin: 0; padding: 6px 16px; font-size: 12px; color: #a9d3c3; border-bottom: 1px solid var(--erya-border-subtle); background: var(--erya-bg-surface); }
.review-inbox__body { display: flex; flex: 1; min-height: 0; overflow: hidden; }
.review-inbox__events { border-top: 1px solid var(--erya-border-subtle); background: var(--erya-bg-surface); padding: 6px 16px; }
.review-inbox__events-toggle { border: 0; background: transparent; color: var(--erya-text-secondary); font-family: var(--erya-font-body); font-size: 11px; cursor: pointer; padding: 0; }
.review-inbox__events-note { margin: 6px 0 0; font-size: 11px; color: var(--erya-text-muted); }
</style>
