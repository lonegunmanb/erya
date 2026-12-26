<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  delegationScopeLabel,
  HttpStage7Api,
  isDelegationCredentialActive,
  type DelegationApi,
  type DelegationCreateReq,
  type DelegationCredential,
  type DelegationScope,
  type IssuedDelegation,
} from '../../api/stage7'

const props = withDefaults(
  defineProps<{
    open: boolean
    ownerUserId?: string
    activeDraftId?: string
    activeSpacePath?: string
    availableAgents?: string[]
    api?: DelegationApi
  }>(),
  {
    ownerUserId: '',
    activeDraftId: '',
    activeSpacePath: '/china/shanghai/sales',
    availableAgents: () => ['agent:claude-desktop', 'agent:codex-cli'],
  },
)

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'issued', issued: IssuedDelegation): void
  (e: 'revoked', credential: DelegationCredential): void
}>()

const fallbackApi = new HttpStage7Api()
const apiClient = computed<DelegationApi>(() => props.api ?? fallbackApi)

const delegations = ref<DelegationCredential[]>([])
const loading = ref(false)
const loadError = ref('')

const agentId = ref(props.availableAgents[0] ?? 'agent:claude-desktop')
const scopeTargetMode = ref<'draft' | 'space'>(props.activeDraftId ? 'draft' : 'space')
const draftIdInput = ref(props.activeDraftId)
const spacePrefixInput = ref(props.activeSpacePath || '/')
const scopeRead = ref(true)
const scopeWrite = ref(true)
const scopePublish = ref(false)
const ttlSeconds = ref(86400)

const issuing = ref(false)
const issueError = ref('')
const issuedOnce = ref<IssuedDelegation | null>(null)
const tokenCopied = ref(false)

const revokingIds = ref<Record<string, boolean>>({})
const revokeError = ref('')

// Monotonic drawer session token guards all async completions against close/reopen/owner switch (QC-009).
let drawerSessionToken = 0
// Monotonic list read generation invalidated by every successful mutation (QC-010).
let listRun = 0
let listController: AbortController | null = null
let issueController: AbortController | null = null
// Reconciles completed mutations so older reads can never erase an issued row or undo a revoke (QC-010).
const completedMutations = new Map<string, DelegationCredential>()

function isCredActive(cred: DelegationCredential): boolean {
  return isDelegationCredentialActive(cred, Date.now())
}

function isCredExpired(cred: DelegationCredential): boolean {
  return !cred.revoked_at && !isCredActive(cred)
}

const activeCount = computed(
  () => delegations.value.filter((item) => isCredActive(item)).length,
)

function clearEphemeralSecret(): void {
  issuedOnce.value = null
  tokenCopied.value = false
}

function resetDrawerSession(): void {
  drawerSessionToken += 1
  listRun += 1
  listController?.abort()
  listController = null
  issueController?.abort()
  issueController = null
  issuing.value = false
  revokingIds.value = {}
  completedMutations.clear()
  clearEphemeralSecret()
}

function reconcileWithCompletedMutations(rows: DelegationCredential[]): DelegationCredential[] {
  if (completedMutations.size === 0) {
    return rows
  }
  const merged = new Map<string, DelegationCredential>()
  for (const row of rows) {
    merged.set(row.delegation_id, row)
  }
  for (const [id, mutated] of completedMutations.entries()) {
    const existing = merged.get(id)
    if (!existing) {
      merged.set(id, mutated)
    } else if (mutated.revoked_at && !existing.revoked_at) {
      merged.set(id, { ...existing, ...mutated, revoked_at: mutated.revoked_at })
    }
  }
  return Array.from(merged.values())
}

function syncScopeDefaults(): void {
  if (props.activeDraftId) {
    draftIdInput.value = props.activeDraftId
    scopeTargetMode.value = 'draft'
  }
  if (props.activeSpacePath) {
    spacePrefixInput.value = props.activeSpacePath
  }
}

async function loadDelegations(): Promise<void> {
  listController?.abort()
  const controller = new AbortController()
  listController = controller
  const run = ++listRun
  const session = drawerSessionToken
  const owner = props.ownerUserId
  loading.value = true
  loadError.value = ''
  try {
    const resp = await apiClient.value.listDelegations({ signal: controller.signal })
    if (
      !props.open ||
      session !== drawerSessionToken ||
      owner !== props.ownerUserId ||
      run !== listRun ||
      controller.signal.aborted
    ) {
      return
    }
    const incoming = Array.isArray(resp?.delegations) ? resp.delegations : []
    delegations.value = reconcileWithCompletedMutations(incoming)
  } catch (error) {
    if (
      (error as { name?: string } | null)?.name === 'AbortError' ||
      !props.open ||
      session !== drawerSessionToken ||
      run !== listRun
    ) {
      return
    }
    loadError.value =
      error instanceof Error && error.message ? error.message : '加载委托凭据列表失败'
  } finally {
    if (session === drawerSessionToken && run === listRun) {
      loading.value = false
      if (listController === controller) {
        listController = null
      }
    }
  }
}

watch(
  () => props.open,
  (isOpen) => {
    resetDrawerSession()
    if (isOpen) {
      issueError.value = ''
      revokeError.value = ''
      loadError.value = ''
      syncScopeDefaults()
      void loadDelegations()
    }
  },
  { immediate: true },
)

watch(
  () => props.ownerUserId,
  () => {
    // Context / Principal Isolation: never leak previous user's delegations or plaintext token.
    resetDrawerSession()
    delegations.value = []
    loadError.value = ''
    issueError.value = ''
    revokeError.value = ''
    if (props.open) {
      void loadDelegations()
    }
  },
)

function selectedScopes(): DelegationScope[] {
  const scopes: DelegationScope[] = []
  if (scopeRead.value) {
    scopes.push('draft:read')
  }
  if (scopeWrite.value) {
    scopes.push('draft:write')
  }
  if (scopePublish.value) {
    scopes.push('wiki:publish')
  }
  return scopes
}

async function submitIssue(): Promise<void> {
  if (issuing.value || !props.open) {
    return
  }
  issueError.value = ''
  revokeError.value = ''
  clearEphemeralSecret()

  const cleanAgent = agentId.value.trim()
  if (!cleanAgent) {
    issueError.value = '请选择或输入目标 Agent 标识'
    return
  }
  const scopes = selectedScopes()
  if (scopes.length === 0) {
    issueError.value = '请至少勾选一项委托权限'
    return
  }
  const req: DelegationCreateReq = {
    agent_id: cleanAgent,
    scopes,
    ttl_seconds: ttlSeconds.value,
  }
  if (scopeTargetMode.value === 'draft') {
    const cleanDraft = draftIdInput.value.trim()
    if (!cleanDraft) {
      issueError.value = '请填写目标草稿标识（draft_id）'
      return
    }
    req.draft_id = cleanDraft
  } else {
    const cleanSpace = spacePrefixInput.value.trim()
    if (!cleanSpace || !cleanSpace.startsWith('/')) {
      issueError.value = '目录范围必须以 / 开头'
      return
    }
    req.space_prefix = cleanSpace
  }

  issueController?.abort()
  const controller = new AbortController()
  issueController = controller
  const sessionAtStart = drawerSessionToken
  const ownerAtStart = props.ownerUserId
  issuing.value = true
  try {
    const issued = await apiClient.value.createDelegation(req, { signal: controller.signal })
    if (
      !props.open ||
      sessionAtStart !== drawerSessionToken ||
      ownerAtStart !== props.ownerUserId ||
      controller.signal.aborted
    ) {
      return
    }
    // Invalidate any older in-flight GET /auth/delegations so it cannot overwrite the newly issued row.
    listRun += 1
    listController?.abort()
    listController = null
    loading.value = false

    const cred = issued.credential
    completedMutations.set(cred.delegation_id, cred)
    issuedOnce.value = issued
    delegations.value = [
      cred,
      ...delegations.value.filter((item) => item.delegation_id !== cred.delegation_id),
    ]
    emit('issued', issued)
  } catch (error) {
    if (
      (error as { name?: string } | null)?.name === 'AbortError' ||
      !props.open ||
      sessionAtStart !== drawerSessionToken ||
      ownerAtStart !== props.ownerUserId
    ) {
      return
    }
    issueError.value =
      error instanceof Error && error.message ? error.message : '签发委托凭据失败'
  } finally {
    if (issueController === controller) {
      issueController = null
    }
    if (sessionAtStart === drawerSessionToken) {
      issuing.value = false
    }
  }
}

async function revokeOne(delegationId: string): Promise<void> {
  if (revokingIds.value[delegationId] || !props.open) {
    return
  }
  const sessionAtStart = drawerSessionToken
  const ownerAtStart = props.ownerUserId
  revokeError.value = ''
  revokingIds.value = { ...revokingIds.value, [delegationId]: true }
  try {
    const updated = await apiClient.value.revokeDelegation(delegationId)
    if (
      !props.open ||
      sessionAtStart !== drawerSessionToken ||
      ownerAtStart !== props.ownerUserId
    ) {
      return
    }
    // Invalidate any older in-flight GET /auth/delegations so it cannot revert the revoked status.
    listRun += 1
    listController?.abort()
    listController = null
    loading.value = false

    const revokedAt = updated.revoked_at ?? new Date().toISOString()
    const existing = delegations.value.find((item) => item.delegation_id === delegationId)
    const merged: DelegationCredential = {
      ...(existing ?? updated),
      ...updated,
      revoked_at: revokedAt,
    }
    completedMutations.set(delegationId, merged)
    delegations.value = delegations.value.map((item) =>
      item.delegation_id === delegationId ? merged : item,
    )
    emit('revoked', merged)
  } catch (error) {
    if (!props.open || sessionAtStart !== drawerSessionToken || ownerAtStart !== props.ownerUserId) {
      return
    }
    revokeError.value =
      error instanceof Error && error.message ? error.message : '吊销委托凭据失败'
  } finally {
    if (sessionAtStart === drawerSessionToken) {
      const next = { ...revokingIds.value }
      delete next[delegationId]
      revokingIds.value = next
    }
  }
}

async function copyIssuedToken(): Promise<void> {
  const token = issuedOnce.value?.token
  if (!token || typeof navigator === 'undefined' || !navigator.clipboard?.writeText) {
    return
  }
  try {
    await navigator.clipboard.writeText(token)
    tokenCopied.value = true
  } catch {
    tokenCopied.value = false
  }
}

function handleKeydown(event: KeyboardEvent): void {
  if (props.open && event.key === 'Escape') {
    event.preventDefault()
    emit('close')
  }
}

onMounted(() => {
  window.addEventListener('keydown', handleKeydown)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', handleKeydown)
  resetDrawerSession()
})
</script>

<template>
  <aside
    v-if="open"
    class="delegation-drawer erya-reticle"
    role="dialog"
    aria-label="个人委托凭据管理"
    data-testid="delegation-drawer"
  >
    <header class="drawer-hd">
      <div>
        <div class="drawer-title">🔑 个人委托凭据（Agent 访问我私有草稿的唯一凭证）</div>
        <div class="drawer-sub">
          锚定账号：■ {{ ownerUserId || '当前登录用户' }}
        </div>
      </div>
      <button
        type="button"
        class="btn-sm"
        aria-label="关闭委托凭据抽屉"
        data-testid="delegation-drawer-close"
        @click="emit('close')"
      >
        ✕ 关闭
      </button>
    </header>

    <div class="drawer-body">
      <div class="redline-note">
        <strong>安全红线：</strong>
        仅您本人可签发与吊销；有效权限 = 您的私有草稿 ∩ 凭据范围 ∩ Agent 上限；单草稿凭据绝不暴露其他草稿。
      </div>

      <!-- Issue Form -->
      <form class="issue-box" data-testid="delegation-issue-form" @submit.prevent="submitIssue">
        <div class="issue-box__title">+ 签发新委托凭据</div>

        <label class="field-row">
          <span class="field-lbl">绑定目标 Agent</span>
          <input
            v-model="agentId"
            list="erya-delegation-agents"
            class="t-input"
            type="text"
            placeholder="例如 agent:claude-desktop"
            data-testid="delegation-agent-input"
          />
          <datalist id="erya-delegation-agents">
            <option v-for="ag in availableAgents" :key="ag" :value="ag" />
          </datalist>
        </label>

        <div class="field-blk">
          <span class="field-lbl">授权范围（二选一）</span>
          <label class="radio-line">
            <input
              v-model="scopeTargetMode"
              type="radio"
              value="draft"
              name="delegation-scope-mode"
              data-testid="delegation-mode-draft"
            />
            <span>仅限单份草稿 (draft_id)</span>
          </label>
          <input
            v-if="scopeTargetMode === 'draft'"
            v-model="draftIdInput"
            class="t-input mono"
            type="text"
            placeholder="drf_..."
            data-testid="delegation-draft-id-input"
          />

          <label class="radio-line">
            <input
              v-model="scopeTargetMode"
              type="radio"
              value="space"
              name="delegation-scope-mode"
              data-testid="delegation-mode-space"
            />
            <span>指定目录范围 (space_prefix)</span>
          </label>
          <input
            v-if="scopeTargetMode === 'space'"
            v-model="spacePrefixInput"
            class="t-input mono"
            type="text"
            placeholder="/china/shanghai/sales"
            data-testid="delegation-space-prefix-input"
          />
        </div>

        <div class="field-blk">
          <span class="field-lbl">权限多选（草稿写与发布严格分离）</span>
          <div class="check-group">
            <label class="check-item">
              <input
                v-model="scopeRead"
                type="checkbox"
                data-testid="delegation-scope-read"
              />
              草稿只读 (draft:read)
            </label>
            <label class="check-item">
              <input
                v-model="scopeWrite"
                type="checkbox"
                data-testid="delegation-scope-write"
              />
              草稿可写 (draft:write)
            </label>
            <label class="check-item check-item--muted">
              <input
                v-model="scopePublish"
                type="checkbox"
                data-testid="delegation-scope-publish"
              />
              允许提交发布 (wiki:publish · 默认不勾选)
            </label>
          </div>
        </div>

        <div class="issue-ft">
          <label class="ttl-select">
            <span class="field-lbl">有效期</span>
            <select v-model.number="ttlSeconds" class="t-select" data-testid="delegation-ttl-select">
              <option :value="3600">1 小时</option>
              <option :value="28800">8 小时</option>
              <option :value="86400">24 小时</option>
              <option :value="604800">7 天</option>
            </select>
          </label>
          <button
            type="submit"
            class="btn-primary"
            :disabled="issuing"
            data-testid="delegation-issue-submit"
          >
            {{ issuing ? '签发中…' : '生成一次性凭据' }}
          </button>
        </div>

        <p v-if="issueError" class="err-box" role="alert" data-testid="delegation-issue-error">
          {{ issueError }}
        </p>
      </form>

      <!-- One-time plaintext token display -->
      <div
        v-if="issuedOnce"
        class="token-banner"
        data-testid="issued-delegation-banner"
      >
        <div class="token-banner__hd">
          <strong>✓ 已生成一次性委托凭据（仅展示一次）</strong>
          <button type="button" class="btn-sm" data-testid="copy-delegation-token" @click="copyIssuedToken">
            {{ tokenCopied ? '✓ 已复制' : '复制凭据' }}
          </button>
        </div>
        <code class="token-banner__code" data-testid="issued-delegation-token">
          {{ issuedOnce.token }}
        </code>
      </div>

      <!-- Credential List -->
      <section class="cred-list-sec">
        <div class="panel-kicker" data-testid="delegation-count-header">
          当前委托凭据列表（生效 {{ activeCount }} / 共 {{ delegations.length }}）
        </div>

        <p v-if="loadError" class="err-box" role="alert" data-testid="delegation-load-error">
          {{ loadError }}
        </p>
        <p v-if="revokeError" class="err-box" role="alert" data-testid="delegation-revoke-error">
          {{ revokeError }}
        </p>

        <div v-if="loading" class="empty-hint" data-testid="delegation-loading">
          正在加载个人委托凭据…
        </div>
        <div v-else-if="delegations.length === 0" class="empty-hint" data-testid="delegation-empty">
          暂无委托凭据。外部 Agent 在未获得您本人签发的有效凭据前，无法访问任何私有草稿。
        </div>

        <div v-else class="cred-list" data-testid="delegation-list">
          <article
            v-for="cred in delegations"
            :key="cred.delegation_id"
            class="cred-card"
            :class="{
              'is-revoked': Boolean(cred.revoked_at),
              'is-expired': isCredExpired(cred),
            }"
            :data-testid="`delegation-card-${cred.delegation_id}`"
          >
            <div class="cred-card__top">
              <strong class="cred-card__agent">▲ {{ cred.agent_id }}</strong>
              <span
                v-if="cred.revoked_at"
                class="cred-status cred-status--revoked"
                :data-testid="`delegation-status-${cred.delegation_id}`"
              >
                已吊销
              </span>
              <span
                v-else-if="isCredExpired(cred)"
                class="cred-status cred-status--expired"
                :data-testid="`delegation-status-${cred.delegation_id}`"
              >
                已过期
              </span>
              <button
                v-else
                type="button"
                class="btn-crimson"
                :disabled="Boolean(revokingIds[cred.delegation_id])"
                :data-testid="`delegation-revoke-${cred.delegation_id}`"
                @click="revokeOne(cred.delegation_id)"
              >
                {{ revokingIds[cred.delegation_id] ? '吊销中…' : '立即吊销' }}
              </button>
            </div>
            <div class="cred-card__meta mono">
              <span>
                范围：{{ cred.draft_id ? `仅 ${cred.draft_id}` : `目录 ${cred.space_prefix || '/'}` }}
              </span>
              <span>
                权限：{{ (cred.scopes ?? []).map(delegationScopeLabel).join(' + ') }}
              </span>
              <span class="tabular">到期：{{ cred.expires_at }}</span>
            </div>
          </article>
        </div>
      </section>
    </div>
  </aside>
</template>

<style scoped>
.delegation-drawer {
  position: fixed;
  top: var(--erya-hud-height);
  right: 0;
  bottom: var(--erya-drawer-collapsed);
  z-index: 55;
  width: min(440px, 100vw);
  display: flex;
  flex-direction: column;
  background: var(--erya-bg-surface);
  border-left: 1px solid var(--erya-signal-ice);
  box-shadow: -12px 0 36px rgba(0, 0, 0, 0.55);
}

.drawer-hd {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 12px 14px;
  background: var(--erya-bg-elevated);
  border-bottom: 1px solid var(--erya-border-strong);
}

.drawer-title {
  font-size: 13px;
  font-weight: 700;
  color: var(--erya-text-primary);
}

.drawer-sub {
  margin-top: 2px;
  font-size: 11px;
  color: var(--erya-text-muted);
}

.drawer-body {
  flex: 1;
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 14px;
  overflow-y: auto;
}

.redline-note {
  padding: 8px 10px;
  border-left: 3px solid var(--erya-signal-amber);
  background: var(--erya-signal-amber-tint);
  color: var(--erya-text-secondary);
  font-size: 11.5px;
  line-height: 1.5;
}

.redline-note strong {
  color: #dfb564;
}

.issue-box {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-inset);
}

.issue-box__title {
  font-size: 12.5px;
  font-weight: 700;
  color: var(--erya-text-primary);
}

.field-row,
.field-blk {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.field-lbl {
  font-size: 11.5px;
  font-weight: 600;
  color: var(--erya-text-secondary);
}

.t-input,
.t-select {
  height: 28px;
  padding: 0 8px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-surface);
  color: var(--erya-text-primary);
  font-size: 12px;
}

.mono {
  font-family: var(--erya-font-mono);
}

.radio-line,
.check-item {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--erya-text-primary);
  cursor: pointer;
}

.check-group {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.check-item--muted {
  color: var(--erya-text-muted);
}

.issue-ft {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: 10px;
}

.ttl-select {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.token-banner {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 10px;
  border: 1px solid var(--erya-signal-sage);
  background: var(--erya-signal-sage-tint);
}

.token-banner__hd {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12px;
  color: #7ec4a7;
}

.token-banner__code {
  padding: 6px 8px;
  background: var(--erya-bg-void);
  border: 1px solid var(--erya-border-subtle);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  color: var(--erya-text-primary);
  word-break: break-all;
}

.panel-kicker {
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 700;
  color: var(--erya-text-muted);
  margin-bottom: 8px;
}

.cred-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.cred-card {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 10px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-elevated);
}

.cred-card.is-revoked,
.cred-card.is-expired {
  opacity: 0.65;
  border-style: dashed;
}

.cred-card__top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.cred-card__agent {
  color: #6ec4dc;
  font-size: 12.5px;
}

.cred-status--revoked {
  color: #df7b7e;
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 700;
}

.cred-status--expired {
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 700;
}

.cred-card__meta {
  display: flex;
  flex-direction: column;
  gap: 2px;
  font-size: 11px;
  color: var(--erya-text-secondary);
}

.empty-hint {
  padding: 10px;
  border: 1px dashed var(--erya-border-subtle);
  color: var(--erya-text-muted);
  font-size: 12px;
}

.err-box {
  margin: 0;
  padding: 7px 10px;
  border-left: 3px solid var(--erya-signal-crimson);
  background: var(--erya-signal-crimson-tint);
  color: #df7b7e;
  font-size: 12px;
}

.btn-sm {
  height: 26px;
  padding: 0 9px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-surface);
  color: var(--erya-text-primary);
  font-size: 11.5px;
  font-weight: 600;
}

.btn-primary {
  height: 28px;
  padding: 0 12px;
  border: 1px solid #7ec4a7;
  background: var(--erya-signal-sage);
  color: #ecfdf5;
  font-size: 12px;
  font-weight: 700;
}

.btn-crimson {
  height: 24px;
  padding: 0 9px;
  border: 1px solid var(--erya-signal-crimson);
  background: var(--erya-signal-crimson-tint);
  color: #df7b7e;
  font-size: 11px;
  font-weight: 700;
}
</style>
