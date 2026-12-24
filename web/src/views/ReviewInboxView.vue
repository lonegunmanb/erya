<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import type { CatalogResp, InboxItem, RollbackBotResult, WikiApi } from '../api/wiki'
import { HttpWikiApi } from '../api/wiki'
import { sessionState } from '../api/session'
import ApprovalQueuePane from '../components/review/ApprovalQueuePane.vue'
import DraftsPane from '../components/review/DraftsPane.vue'
import RevokedLinksPane from '../components/review/RevokedLinksPane.vue'
import BotRollbackPane from '../components/review/BotRollbackPane.vue'
import SpaceSettingsPanel from '../components/space/SpaceSettingsPanel.vue'

type InboxTab = 'pending' | 'drafts' | 'revoked' | 'rollback' | 'settings'

const props = defineProps<{
  api?: WikiApi
  spacePath?: string
  entityId?: string
  initialTab?: string
}>()

const fallbackApi = new HttpWikiApi()
const apiClient = computed<WikiApi>(() => props.api ?? fallbackApi)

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
const pendingCount = ref(0)
const draftsCount = ref(0)
const revokedCount = ref(0)
const eventsExpanded = ref(false)
const catalog = ref<CatalogResp | null>(null)
const lastDecision = ref('')
const lastRollback = ref<RollbackBotResult | null>(null)
let catalogToken = 0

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
  lastDecision.value =
    item.kind === 'WIKI_PROPOSAL'
      ? '已处理词条修改建议。'
      : item.kind === 'PEER_LINK_SOURCE' || item.kind === 'PEER_LINK_TARGET'
        ? '已处理外部关联申请。'
        : '已处理目录待审项。'
}

function handleRollbackCommitted(result: RollbackBotResult): void {
  lastRollback.value = result
}

function resetAccountState(): void {
  catalogToken += 1
  catalog.value = null
  pendingCount.value = 0
  draftsCount.value = 0
  revokedCount.value = 0
  lastDecision.value = ''
  lastRollback.value = null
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

    <div class="review-inbox__body">
      <ApprovalQueuePane
        v-if="activeTab === 'pending'"
        :key="`pending-${sessionKey}`"
        :api="apiClient"
        :space-path="scopeSpace"
        :entity-id="scopeEntity"
        @count="pendingCount = $event"
        @decided="handleDecided"
        @clear-scope="clearAllScope"
      />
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
