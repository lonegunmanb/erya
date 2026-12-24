<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { CatalogResp, RollbackBotResult, WikiApi } from '../../api/wiki'
import { HttpWikiApi, isApiError } from '../../api/wiki'
import { sessionState } from '../../api/session'

const props = withDefaults(
  defineProps<{
    api?: WikiApi
    spacePath?: string
    catalog?: CatalogResp | null
    canGovern?: boolean
    currentPrincipalKind?: string
    currentIdentityId?: string
  }>(),
  { canGovern: true },
)

const emit = defineEmits<{ (e: 'committed', result: RollbackBotResult): void }>()

const fallbackApi = new HttpWikiApi()
const apiClient = computed<WikiApi>(() => props.api ?? fallbackApi)
const spacePathInput = ref(props.spacePath ?? '')
const agentIdentity = ref('')
const batchId = ref('')
const fromRevId = ref('')
const toRevId = ref('')
const includeHumanApproved = ref(false)
const reason = ref('')
const busy = ref(false)
const previewResult = ref<RollbackBotResult | null>(null)
const committedResult = ref<RollbackBotResult | null>(null)
const errorMessage = ref('')
const successMessage = ref('')
let previewSnapshot: {
  spacePath: string
  agentIdentity: string
  batchId: string
  fromRevId: string
  toRevId: string
  includeHumanApproved: boolean
  signature: string
} | null = null
let previewToken = 0

const effectivePrincipalKind = computed(() =>
  (props.currentPrincipalKind ?? sessionState.principalKind).trim().toUpperCase(),
)
const isAgentPrincipal = computed(() => {
  const kind = effectivePrincipalKind.value
  return kind !== '' && kind !== 'USER' && kind !== 'HUMAN'
})
const guardMessage = computed(() => {
  if (!props.canGovern) return '仅人类目录管理员可执行批量回退。'
  if (isAgentPrincipal.value) return '仅人类目录管理员可执行批量回退，AI 助手不能操作。'
  return ''
})

const currentSignature = computed(() =>
  [
    spacePathInput.value.trim(),
    agentIdentity.value.trim(),
    batchId.value.trim(),
    fromRevId.value.trim(),
    toRevId.value.trim(),
    includeHumanApproved.value ? '1' : '0',
  ].join('|'),
)

const canPreview = computed(
  () =>
    guardMessage.value === '' &&
    !busy.value &&
    spacePathInput.value.trim() !== '' &&
    agentIdentity.value.trim() !== '',
)
const previewFresh = computed(
  () =>
    previewResult.value !== null &&
    previewSnapshot !== null &&
    previewSnapshot.signature === currentSignature.value,
)
const canCommit = computed(
  () =>
    guardMessage.value === '' &&
    !busy.value &&
    previewFresh.value &&
    reason.value.trim() !== '',
)

watch(
  () => props.spacePath,
  (next) => {
    if (next && next !== spacePathInput.value) {
      spacePathInput.value = next
    }
  },
)

function parseOptionalId(raw: string): number | undefined {
  const trimmed = raw.trim()
  if (trimmed === '') return undefined
  const parsed = Number(trimmed)
  return Number.isFinite(parsed) && parsed > 0 ? Math.trunc(parsed) : undefined
}

function snapshotSelector() {
  return {
    spacePath: spacePathInput.value.trim(),
    agentIdentity: agentIdentity.value.trim(),
    batchId: batchId.value.trim(),
    fromRevId: fromRevId.value.trim(),
    toRevId: toRevId.value.trim(),
    includeHumanApproved: includeHumanApproved.value,
  }
}

function signatureOf(snapshot: ReturnType<typeof snapshotSelector>): string {
  return [
    snapshot.spacePath,
    snapshot.agentIdentity,
    snapshot.batchId,
    snapshot.fromRevId,
    snapshot.toRevId,
    snapshot.includeHumanApproved ? '1' : '0',
  ].join('|')
}

function buildReq(
  snapshot: ReturnType<typeof snapshotSelector>,
  dryRun: boolean,
  reasonOverride?: string,
) {
  return {
    agent_identity: snapshot.agentIdentity,
    batch_id: snapshot.batchId || undefined,
    from_rev_id: parseOptionalId(snapshot.fromRevId),
    to_rev_id: parseOptionalId(snapshot.toRevId),
    reason: reasonOverride ?? (reason.value.trim() || '预览回退范围'),
    include_human_approved: snapshot.includeHumanApproved,
    dry_run: dryRun,
  }
}

watch(currentSignature, () => {
  if (!previewFresh.value) {
    previewResult.value = null
    previewSnapshot = null
  }
})

async function preview(): Promise<void> {
  if (!canPreview.value) {
    errorMessage.value =
      guardMessage.value || '请填写目录与故障 AI 助手身份后再预览回退范围。'
    return
  }
  const caller = apiClient.value.rollbackBot
  if (!caller) {
    errorMessage.value = '当前环境暂不支持批量回退。'
    return
  }
  const selector = snapshotSelector()
  const signature = signatureOf(selector)
  const token = ++previewToken
  busy.value = true
  errorMessage.value = ''
  successMessage.value = ''
  committedResult.value = null
  previewResult.value = null
  previewSnapshot = null
  try {
    const response = await caller.call(apiClient.value, {
      space_path: selector.spacePath,
      req: buildReq(selector, true),
    })
    if (token !== previewToken || signature !== currentSignature.value) {
      return
    }
    previewResult.value = response?.result ?? null
    previewSnapshot = { ...selector, signature }
  } catch (error) {
    if (token !== previewToken) return
    previewResult.value = null
    previewSnapshot = null
    if (signature === currentSignature.value) {
      errorMessage.value = humanize(error, '预览回退范围失败，请稍后重试。')
    }
  } finally {
    if (token === previewToken) {
      busy.value = false
    }
  }
}

async function commit(): Promise<void> {
  const snapshot = previewSnapshot
  if (!canCommit.value || !snapshot || snapshot.signature !== currentSignature.value) {
    errorMessage.value =
      guardMessage.value ||
      (previewFresh.value ? '请填写回退原因后再执行回退。' : '请先预览回退范围，再填写理由执行回退。')
    return
  }
  const caller = apiClient.value.rollbackBot
  if (!caller) {
    errorMessage.value = '当前环境暂不支持批量回退。'
    return
  }
  busy.value = true
  previewToken += 1
  errorMessage.value = ''
  successMessage.value = ''
  try {
    const response = await caller.call(apiClient.value, {
      space_path: snapshot.spacePath,
      req: buildReq(snapshot, false, reason.value.trim()),
    })
    committedResult.value = response?.result ?? null
    successMessage.value = '已完成故障 Bot 批量回退。'
    previewResult.value = null
    previewSnapshot = null
    if (response?.result) {
      emit('committed', response.result)
    }
  } catch (error) {
    errorMessage.value = humanize(error, '执行批量回退失败，请稍后重试。')
  } finally {
    busy.value = false
  }
}

function humanize(error: unknown, fallback: string): string {
  if (isApiError(error)) {
    if (error.status === 403) return '仅人类目录管理员可执行批量回退。'
    if (error.message && !/^HTTP \d+$/.test(error.message)) return error.message
  }
  return fallback
}
</script>

<template>
  <section class="rollback-pane" data-testid="bot-rollback-pane">
    <header class="rollback-pane__header">
      <h3>故障 Bot 批量回退</h3>
      <p class="rollback-pane__hint">先预览回退范围，确认并填写必填理由后再执行真实回退。</p>
      <p class="rollback-pane__hint" data-testid="rollback-window-limitation">
        当前可按批次号或修订号区间限定范围；暂不支持按提交时间窗口筛选，修订记录仅提供序号。
      </p>
    </header>

    <div class="rollback-pane__form">
      <label>
        <span>目标目录</span>
        <input v-model="spacePathInput" data-testid="rollback-space" placeholder="例如 /org/research" />
      </label>
      <label>
        <span>故障 AI 助手身份</span>
        <input v-model="agentIdentity" data-testid="rollback-agent" placeholder="输入 Agent 身份标识" />
      </label>
      <label>
        <span>批次号（可选）</span>
        <input v-model="batchId" data-testid="rollback-batch" placeholder="输入批次号" />
      </label>
      <label>
        <span>起始修订号（可选）</span>
        <input v-model="fromRevId" data-testid="rollback-from" inputmode="numeric" placeholder="例如 10" />
      </label>
      <label>
        <span>结束修订号（可选）</span>
        <input v-model="toRevId" data-testid="rollback-to" inputmode="numeric" placeholder="例如 20" />
      </label>
      <label class="rollback-pane__check">
        <input v-model="includeHumanApproved" data-testid="rollback-include-approved" type="checkbox" />
        <span>同时回退已由人工批准的修订</span>
      </label>
      <label class="rollback-pane__reason">
        <span>回退原因（执行时必填）</span>
        <textarea v-model="reason" data-testid="rollback-reason" rows="3" placeholder="请填写执行批量回退的原因"></textarea>
      </label>
    </div>

    <p v-if="guardMessage" class="rollback-pane__guard" data-testid="rollback-guard">{{ guardMessage }}</p>

    <div class="rollback-pane__actions">
      <button type="button" class="rollback-pane__btn" data-testid="preview-button" :disabled="!canPreview" @click="preview">
        预览回退范围
      </button>
      <button type="button" class="rollback-pane__btn rollback-pane__btn--danger" data-testid="commit-button" :disabled="!canCommit" @click="commit">
        执行真实回退
      </button>
    </div>

    <p v-if="errorMessage" class="rollback-pane__alert rollback-pane__alert--error" data-testid="rollback-error">{{ errorMessage }}</p>
    <p v-if="successMessage" class="rollback-pane__alert" data-testid="rollback-success">{{ successMessage }}</p>

    <section v-if="previewResult" class="rollback-pane__result" data-testid="rollback-preview-result">
      <h4>回退预览（尚未执行）</h4>
      <p data-testid="preview-tombstone-count">将被撤回的账本记录数：{{ previewResult.tombstone_count }}（可能包含观察、声明与关联）</p>
      <p data-testid="preview-rolled-back-revs">
        受影响修订：{{ (previewResult.rolled_back_rev_ids ?? []).join('、') || '无' }}
      </p>
      <p data-testid="preview-skipped-approved">
        跳过已人工批准：{{ (previewResult.skipped_approved_ids ?? []).join('、') || '无' }}
      </p>
      <p data-testid="preview-flagged-receipts">
        下游波及（待复核回执）：{{ (previewResult.flagged_receipt_ids ?? []).join('、') || '无' }}
      </p>
      <p data-testid="preview-reopened-inquiries">
        需重新审查的查询：{{ (previewResult.reopened_inquiries ?? []).join('、') || '无' }}
      </p>
      <p class="rollback-pane__limitation" data-testid="preview-affected-entities-unavailable">
        受影响实体明细：当前预览接口尚未提供按权限裁剪的实体清单，请以上述修订与回执范围为准。
      </p>
    </section>

    <section v-if="committedResult" class="rollback-pane__result" data-testid="rollback-committed-result">
      <h4>回退结果</h4>
      <p>已撤回账本记录数：{{ committedResult.tombstone_count }}（可能包含观察、声明与关联）</p>
      <p>受影响修订：{{ (committedResult.rolled_back_rev_ids ?? []).join('、') || '无' }}</p>
    </section>
  </section>
</template>

<style scoped>
.rollback-pane { padding: 14px; color: var(--erya-text-primary); overflow-y: auto; flex: 1; }
.rollback-pane__header h3 { margin: 0 0 4px; font-family: var(--erya-font-display); font-size: 14px; font-weight: 600; }
.rollback-pane__hint { margin: 0 0 10px; font-size: 12px; color: var(--erya-text-secondary); }
.rollback-pane__form { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; max-width: 760px; }
.rollback-pane__form label { display: flex; flex-direction: column; gap: 4px; font-size: 12px; color: var(--erya-text-secondary); }
.rollback-pane__form input, .rollback-pane__form textarea { background: var(--erya-bg-inset); border: 1px solid var(--erya-border-strong); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 8px; }
.rollback-pane__check { flex-direction: row !important; align-items: center; gap: 6px !important; }
.rollback-pane__reason { grid-column: 1 / -1; }
.rollback-pane__guard { font-size: 12px; color: #e2cb9b; border: 1px solid var(--erya-signal-amber); background: rgba(154, 120, 56, 0.14); padding: 6px 8px; }
.rollback-pane__actions { display: flex; gap: 10px; margin: 12px 0; }
.rollback-pane__btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 14px; cursor: pointer; }
.rollback-pane__btn:disabled { opacity: 0.45; cursor: not-allowed; }
.rollback-pane__btn--danger:not(:disabled) { border-color: var(--erya-signal-crimson); color: #e4b6b8; }
.rollback-pane__alert { font-size: 12px; padding: 6px 8px; border: 1px solid var(--erya-border-strong); color: var(--erya-text-secondary); }
.rollback-pane__alert--error { border-color: var(--erya-signal-crimson); color: #e4b6b8; }
.rollback-pane__result { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-surface); padding: 10px; margin-top: 12px; max-width: 760px; }
.rollback-pane__result h4 { margin: 0 0 6px; font-size: 12px; font-weight: 600; }
.rollback-pane__result p { margin: 0 0 4px; font-size: 12px; color: var(--erya-text-secondary); }
</style>
