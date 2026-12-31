<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ApiError } from '../../api/client'
import { HttpOverlayApi, type OverlayApi, type OverlayComment, type OverlayMeta } from '../../api/overlay'
import type { InboxItem } from '../../api/wiki'

const props = withDefaults(
  defineProps<{
    overlayId: string
    spacePath?: string
    api?: OverlayApi
    canApprove?: boolean
    item?: InboxItem | null
    focusDiscardToken?: number
  }>(),
  {
    spacePath: '',
    canApprove: false,
    item: null,
    focusDiscardToken: 0,
  },
)

const emit = defineEmits<{
  (event: 'open-graph', spacePath: string, overlayId: string, drawerTab?: string): void
  (event: 'decided', status: 'APPLIED' | 'DISCARDED'): void
}>()

const fallbackApi = new HttpOverlayApi()
const client = computed<OverlayApi>(() => props.api ?? fallbackApi)

const detail = ref<OverlayMeta | null>(null)
const comments = ref<OverlayComment[]>([])
const loading = ref(false)
const detailError = ref('')
const commentsError = ref('')
const actionError = ref('')
const validationError = ref('')
const successMessage = ref('')
const busy = ref(false)
const readOnlyFallback = ref(false)
const versionBanner = ref<{ from: number; to: number } | null>(null)
const conflicts = ref<Array<Record<string, unknown>>>([])
const graphReviewHighlighted = ref(false)
const commentInput = ref('')
const commentInputEl = ref<HTMLInputElement | null>(null)

const seenRevisions = new Map<string, number>()
let requestSeq = 0

function normalizeRev(value: unknown): number | null {
  const parsed = typeof value === 'number' ? value : Number(value)
  return Number.isFinite(parsed) && parsed >= 0 ? parsed : null
}

function recordOf(value: unknown): Record<string, unknown> {
  return value && typeof value === 'object' ? (value as Record<string, unknown>) : {}
}

function cleanText(value: unknown): string {
  return typeof value === 'string' ? value.trim() : ''
}

function statusLabel(status: string): string {
  switch (status.toUpperCase()) {
    case 'DRAFT':
      return '草稿'
    case 'PENDING_REVIEW':
      return '待审'
    case 'APPLIED':
      return '已合入'
    case 'DISCARDED':
      return '已撤销'
    default:
      return status || '待审'
  }
}

function formatTime(value: unknown): string {
  const text = cleanText(value)
  if (text === '') return ''
  if (/^\d{4}-\d{2}-\d{2}T/.test(text)) {
    return text.replace('T', ' ').replace(/:\d{2}(\.\d+)?(Z|[+-]\d{2}:?\d{2})?$/, '')
  }
  return text
}

function principalLabel(value: unknown): string {
  if (typeof value === 'string' && value.trim() !== '') return value.trim()
  if (!value || typeof value !== 'object') return '当前用户'
  const record = value as Record<string, unknown>
  const kind = cleanText(record.kind ?? record.principal_kind ?? record.type).toUpperCase()
  const name = cleanText(
    record.display_name ?? record.name ?? record.identity_id ?? record.principal_id ?? record.id,
  )
  const isBot = kind === 'AGENT' || kind === 'BOT' || /agent|bot/i.test(name)
  if (name !== '') return `${isBot ? '▲' : '■'} ${name}${isBot ? ' [BOT]' : ''}`
  if (kind !== '') return `${isBot ? '▲' : '■'} ${kind}${isBot ? ' [BOT]' : ''}`
  return '当前用户'
}

function commentRecord(comment: OverlayComment): Record<string, unknown> {
  return recordOf(comment)
}

function commentId(comment: OverlayComment): string {
  const record = commentRecord(comment)
  return cleanText(record.comment_id ?? record.id)
}

function commentBody(comment: OverlayComment): string {
  const record = commentRecord(comment)
  return String(record.body ?? record.content ?? record.text ?? '')
}

function commentAuthor(comment: OverlayComment): string {
  const record = commentRecord(comment)
  return principalLabel(
    record.author_principal ?? record.author ?? record.created_by ?? record.principal,
  )
}

function commentResolved(comment: OverlayComment): boolean {
  const record = commentRecord(comment)
  return record.resolved === true || cleanText(record.status).toUpperCase() === 'RESOLVED'
}

function commentCreatedAt(comment: OverlayComment): string {
  const record = commentRecord(comment)
  return cleanText(record.created_at ?? record.createdAt)
}

function unresolvedCommentCount(item: InboxItem | null | undefined): number {
  const count = item?.unresolved_comment_count
  return typeof count === 'number' && Number.isFinite(count) && count > 0 ? count : 0
}

const resolvedSpacePath = computed(() =>
  (props.spacePath || cleanText(detail.value?.space_path) || props.item?.space_path || '').trim(),
)
const displayTitle = computed(
  () => cleanText(detail.value?.title) || cleanText(props.item?.title) || `描图纸 ${props.overlayId}`,
)
const displayStatus = computed(() => cleanText(detail.value?.status) || 'PENDING_REVIEW')
const terminal = computed(() =>
  ['APPLIED', 'DISCARDED', 'MERGED'].includes(displayStatus.value.toUpperCase()),
)
const currentRev = computed(
  () => normalizeRev(detail.value?.current_rev) ?? normalizeRev(props.item?.current_rev) ?? 0,
)
const descriptionText = computed(
  () =>
    cleanText(detail.value?.description_markdown) ||
    cleanText(props.item?.description_excerpt) ||
    cleanText(props.item?.summary),
)
const changeSummary = computed(() => cleanText(props.item?.change_summary))
const authorLabel = computed(() => {
  const meta = recordOf(detail.value)
  return principalLabel(
    meta.author_principal ?? meta.created_by ?? meta.owner_principal ?? meta.updated_by,
  )
})
const updatedTime = computed(() => {
  const meta = recordOf(detail.value)
  return formatTime(meta.updated_at ?? meta.created_at ?? props.item?.updated_at)
})
const softDrift = computed(() => detail.value?.soft_drift === true)
const itemCount = computed(() => normalizeRev(recordOf(detail.value).item_count))
const revisionCount = computed(() => normalizeRev(recordOf(detail.value).revision_count))
const workingItemCount = computed(() => normalizeRev(recordOf(detail.value).working_item_count))

const sortedComments = computed(() => {
  const list = [...comments.value]
  return list.sort((a, b) => {
    const left = commentCreatedAt(a)
    const right = commentCreatedAt(b)
    if (left === right) return 0
    if (left === '') return 1
    if (right === '') return -1
    return right.localeCompare(left)
  })
})
const recentComments = computed(() => sortedComments.value.slice(0, 2))
const unresolvedFromComments = computed(
  () => comments.value.filter((comment) => !commentResolved(comment)).length,
)
const unresolvedComments = computed(() => {
  if (comments.value.length > 0) return unresolvedFromComments.value
  return unresolvedCommentCount(props.item)
})
const totalComments = computed(() => Math.max(comments.value.length, unresolvedComments.value))

const canApproveNow = computed(
  () =>
    props.canApprove === true &&
    !readOnlyFallback.value &&
    !busy.value &&
    !terminal.value &&
    detail.value !== null,
)
const showReadOnlyNotice = computed(() => props.canApprove !== true || readOnlyFallback.value)
const applyButtonLabel = computed(() => `✓ 批准并 Apply 合入底图 (校验 v${currentRev.value})`)

function extractConflicts(details: unknown): Array<Record<string, unknown>> {
  const raw = Array.isArray(details) ? details : recordOf(details).conflicts
  if (!Array.isArray(raw)) return []
  return raw.map((entry) =>
    entry && typeof entry === 'object'
      ? { ...(entry as Record<string, unknown>) }
      : { detail: String(entry) },
  )
}

function formatConflict(conflict: Record<string, unknown>): string {
  const parts = Object.entries(conflict)
    .filter(([, value]) => value !== undefined && value !== null && String(value).trim() !== '')
    .map(([key, value]) => `${key}: ${typeof value === 'object' ? JSON.stringify(value) : String(value)}`)
  return parts.length > 0 ? parts.join(' · ') : JSON.stringify(conflict)
}

function errorText(cause: unknown, fallback: string): string {
  if (cause instanceof ApiError) {
    if (cause.code === 'OVERLAY_TERMINAL') return '描图纸已处理，无法重复操作。'
    if (cause.code === 'OVERLAY_STORE_UNAVAILABLE') return '描图纸服务暂不可用，请稍后重试。'
    if (cause.status === 404 || cause.code === 'NOT_FOUND') return '描图纸不存在或已被删除。'
    if (cause.message && !/^HTTP \d+$/.test(cause.message)) return cause.message
  }
  return cause instanceof Error && cause.message.trim() !== '' ? cause.message : fallback
}

function resetForOverlay(): void {
  requestSeq += 1
  detail.value = null
  comments.value = []
  loading.value = false
  detailError.value = ''
  commentsError.value = ''
  actionError.value = ''
  validationError.value = ''
  successMessage.value = ''
  busy.value = false
  readOnlyFallback.value = false
  versionBanner.value = null
  conflicts.value = []
  graphReviewHighlighted.value = false
  commentInput.value = ''
}

async function loadDetail(): Promise<void> {
  const id = cleanText(props.overlayId)
  if (id === '') return
  const seq = ++requestSeq
  loading.value = true
  detailError.value = ''
  commentsError.value = ''
  const api = client.value
  try {
    const [detailResult, commentsResult] = await Promise.allSettled([
      api.getOverlay(id),
      api.listOverlayComments(id),
    ])
    if (seq !== requestSeq || cleanText(props.overlayId) !== id) return

    if (detailResult.status === 'fulfilled') {
      const meta = detailResult.value
      const nextRev = normalizeRev(meta?.current_rev)
      const previousRev = seenRevisions.get(id) ?? normalizeRev(props.item?.current_rev)
      if (previousRev !== null && nextRev !== null && nextRev > previousRev) {
        versionBanner.value = { from: previousRev, to: nextRev }
      }
      if (nextRev !== null) seenRevisions.set(id, nextRev)
      detail.value = meta ?? null
    } else {
      detailError.value = errorText(detailResult.reason, '描图纸详情加载失败，请稍后重试。')
    }

    if (commentsResult.status === 'fulfilled') {
      const response = commentsResult.value
      comments.value = Array.isArray(response?.comments) ? response.comments : []
    } else {
      comments.value = []
      commentsError.value = errorText(commentsResult.reason, '留言加载失败，请稍后重试。')
    }
  } finally {
    if (seq === requestSeq) loading.value = false
  }
}

function validateInput(action: 'apply' | 'discard'): string | null {
  const trimmed = commentInput.value.trim()
  if (trimmed === '') {
    validationError.value =
      action === 'apply'
        ? '请先填写审批批注再执行 Apply 合入'
        : '请先填写撤销理由再执行 Discard'
    void nextTick(() => commentInputEl.value?.focus())
    return null
  }
  validationError.value = ''
  return trimmed
}

async function handleActionFailure(cause: unknown, action: 'apply' | 'discard'): Promise<void> {
  const code = cause instanceof ApiError ? cause.code : ''
  if (cause instanceof ApiError && (cause.status === 403 || code === 'OVERLAY_REVIEW_REQUIRED')) {
    readOnlyFallback.value = true
    actionError.value = '当前账号没有审批权限，已切换为只读核查模式。'
    return
  }
  if (code === 'OVERLAY_CONFLICT') {
    conflicts.value = extractConflicts(cause instanceof ApiError ? cause.details : undefined)
    graphReviewHighlighted.value = true
    actionError.value = '底图已发生冲突，无法自动合入，请在图谱中叠影核查冲突项。'
    return
  }
  if (code === 'STALE_OVERLAY_REVISION' || (cause instanceof ApiError && cause.status === 409)) {
    actionError.value = '描图纸版本已更新，正在刷新最新版本，请重新核对后再批准。'
    await loadDetail()
    if (detailError.value === '') {
      actionError.value = '描图纸版本已更新，已刷新最新版本，请重新核对后再批准。'
    }
    return
  }
  actionError.value = errorText(
    cause,
    action === 'apply' ? 'Apply 合入失败，请稍后重试。' : '撤销描图纸失败，请稍后重试。',
  )
}

async function applyOverlay(): Promise<void> {
  if (busy.value) return
  if (!canApproveNow.value) {
    actionError.value = readOnlyFallback.value
      ? '当前账号没有审批权限，已切换为只读核查模式。'
      : '仅人类目录 Owner 可执行 Apply 审批。'
    return
  }
  const summary = validateInput('apply')
  if (summary === null) return
  busy.value = true
  actionError.value = ''
  successMessage.value = ''
  conflicts.value = []
  graphReviewHighlighted.value = false
  try {
    await client.value.applyOverlay(cleanText(props.overlayId), {
      expected_overlay_rev: currentRev.value,
      apply_summary: summary,
    })
    successMessage.value = `✓ 版本锁校验 (v${currentRev.value}) 通过，已批准并 Apply 合入底图`
    emit('decided', 'APPLIED')
  } catch (cause) {
    await handleActionFailure(cause, 'apply')
  } finally {
    busy.value = false
  }
}

async function discardOverlay(): Promise<void> {
  if (busy.value) return
  if (!canApproveNow.value) {
    actionError.value = readOnlyFallback.value
      ? '当前账号没有审批权限，已切换为只读核查模式。'
      : '仅人类目录 Owner 可执行 Discard 操作。'
    return
  }
  const reason = validateInput('discard')
  if (reason === null) return
  busy.value = true
  actionError.value = ''
  successMessage.value = ''
  try {
    await client.value.discardOverlay(cleanText(props.overlayId))
    successMessage.value = '已撤销描图纸，底图未受任何影响'
    emit('decided', 'DISCARDED')
  } catch (cause) {
    await handleActionFailure(cause, 'discard')
  } finally {
    busy.value = false
  }
}

function openGraph(drawerTab?: string): void {
  const id = cleanText(props.overlayId)
  if (id === '') return
  emit('open-graph', resolvedSpacePath.value, id, drawerTab)
}

watch(
  () => [cleanText(props.overlayId), props.api] as const,
  ([id]) => {
    resetForOverlay()
    if (id !== '') void loadDetail()
  },
  { immediate: true },
)

watch(
  () => normalizeRev(props.item?.current_rev),
  (next) => {
    if (next === null) return
    const current = normalizeRev(detail.value?.current_rev)
    if (current === null || next > current) void loadDetail()
  },
)

watch(
  () => props.focusDiscardToken,
  (next, prev) => {
    if (next === prev || next <= 0) return
    validationError.value = ''
    void nextTick(() => commentInputEl.value?.focus())
  },
)

onBeforeUnmount(() => {
  requestSeq += 1
})
</script>

<template>
  <section class="overlay-review-detail-pane" data-testid="overlay-review-detail-pane" aria-live="polite">
    <p v-if="loading && !detail" class="overlay-detail-state" data-testid="overlay-detail-loading">
      正在加载描图纸详情与留言…
    </p>
    <p v-else-if="detailError" class="overlay-detail-state overlay-detail-error" data-testid="overlay-detail-error" role="alert">
      {{ detailError }}
    </p>

    <template v-if="detail || (!loading && !detailError)">
      <div class="detail-box">
        <div class="overlay-detail-head">
          <div class="overlay-detail-head__main">
            <div class="overlay-detail-title-row">
              <h2 class="overlay-detail-title" data-testid="overlay-detail-title">{{ displayTitle }}</h2>
              <span v-if="overlayId" class="overlay-badge overlay-badge--ice" data-testid="overlay-detail-id">{{ overlayId }}</span>
              <span class="overlay-badge overlay-badge--sage" data-testid="overlay-detail-status">{{ statusLabel(displayStatus) }}</span>
              <span v-if="softDrift" class="overlay-badge overlay-badge--sage" data-testid="overlay-soft-drift">✓ 底图演进无冲突</span>
            </div>
            <div class="overlay-detail-meta" data-testid="overlay-detail-meta">
              <span>目标目录：<code>{{ resolvedSpacePath || '—' }}</code></span>
              <span>创建人：{{ authorLabel }}</span>
              <span>当前版本：<strong>v{{ currentRev }}</strong></span>
              <span v-if="updatedTime">更新：{{ updatedTime }}</span>
            </div>
          </div>
          <button
            type="button"
            class="overlay-btn overlay-btn--ice"
            data-testid="overlay-open-graph"
            @click="openGraph()"
          >
            在图谱中叠影核查 →
          </button>
        </div>

        <div
          v-if="versionBanner"
          class="overlay-version-banner"
          data-testid="overlay-version-banner"
          role="status"
        >
          ⚠ 审阅期间已更新 v{{ versionBanner.from }} → v{{ versionBanner.to }}
        </div>

        <div
          v-if="itemCount !== null || revisionCount !== null || workingItemCount !== null || changeSummary"
          class="overlay-meta-grid"
          data-testid="overlay-extra-meta"
        >
          <div v-if="itemCount !== null" class="overlay-meta-cell">
            <span>描图条目</span>
            <strong class="tabular">{{ itemCount }}</strong>
          </div>
          <div v-if="revisionCount !== null" class="overlay-meta-cell">
            <span>版本数</span>
            <strong class="tabular">{{ revisionCount }}</strong>
          </div>
          <div v-if="workingItemCount !== null" class="overlay-meta-cell">
            <span>暂存改动</span>
            <strong class="tabular">{{ workingItemCount }}</strong>
          </div>
          <div v-if="changeSummary" class="overlay-meta-cell overlay-meta-cell--wide">
            <span>变更摘要</span>
            <strong>{{ changeSummary }}</strong>
          </div>
        </div>
      </div>

      <div class="detail-box">
        <div class="overlay-section-head">
          <strong>作者 Markdown 说明</strong>
        </div>
        <div class="overlay-description" data-testid="overlay-description">
          {{ descriptionText || '暂无作者说明。' }}
        </div>
      </div>

      <div class="detail-box">
        <div class="overlay-section-head">
          <strong data-testid="overlay-comment-summary">
            最近留言预览 (共 {{ totalComments }} 条 · {{ unresolvedComments }} 条未解决)
          </strong>
          <button
            type="button"
            class="overlay-btn overlay-btn--sm"
            data-testid="overlay-view-all-comments"
            @click="openGraph('comments')"
          >
            查看全部留言 →
          </button>
        </div>
        <p v-if="commentsError" class="overlay-inline-error" data-testid="overlay-comments-error">
          {{ commentsError }}
        </p>
        <div v-if="recentComments.length > 0" class="overlay-comment-list">
          <div
            v-for="(comment, index) in recentComments"
            :key="commentId(comment) || `comment-${index}`"
            class="overlay-comment-card"
            :class="{ 'is-resolved': commentResolved(comment) }"
            :data-testid="`overlay-comment-preview-${index}`"
          >
            <div class="overlay-comment-card__head">
              <strong>{{ commentAuthor(comment) }}</strong>
              <span v-if="commentCreatedAt(comment)">· {{ formatTime(commentCreatedAt(comment)) }}</span>
              <span v-if="commentResolved(comment)" class="overlay-badge overlay-badge--sage">已解决</span>
            </div>
            <div class="overlay-comment-card__body">{{ commentBody(comment) }}</div>
          </div>
        </div>
        <p v-else class="overlay-muted" data-testid="overlay-comments-empty">暂无留言。</p>
      </div>

      <div class="detail-box">
        <strong data-testid="overlay-owner-decision">
          Owner 审批决策（强校验当前版本 v{{ currentRev }}）
        </strong>

        <div v-if="showReadOnlyNotice" class="overlay-readonly-notice" data-testid="overlay-readonly-notice">
          <span v-if="readOnlyFallback" data-testid="overlay-review-required">
            当前账号没有该描图纸的审批权限，已按 fail-closed 降级为只读核查模式。
          </span>
          <span v-else>当前为只读核查模式，仅人类目录 Owner 可执行 Apply 或 Discard。</span>
        </div>

        <label class="overlay-comment-field">
          <span>审批批注 / 撤销理由（必填）</span>
          <input
            ref="commentInputEl"
            v-model="commentInput"
            type="text"
            data-testid="overlay-approval-comment"
            placeholder="填写审批批注（必填，例如：已核查叠影图谱，准予合入）..."
            :disabled="busy"
          />
        </label>

        <p v-if="validationError" class="overlay-inline-error" data-testid="overlay-validation-error" role="alert">
          {{ validationError }}
        </p>
        <p v-if="actionError" class="overlay-inline-error" data-testid="overlay-action-error" role="alert">
          {{ actionError }}
        </p>
        <p v-if="successMessage" class="overlay-success" data-testid="overlay-success-message" role="status">
          {{ successMessage }}
        </p>

        <div v-if="conflicts.length > 0" class="overlay-conflicts" data-testid="overlay-conflicts">
          <strong>冲突清单（{{ conflicts.length }} 项）</strong>
          <ul>
            <li
              v-for="(conflict, index) in conflicts"
              :key="index"
              :data-testid="`overlay-conflict-${index}`"
            >
              <code>{{ formatConflict(conflict) }}</code>
            </li>
          </ul>
        </div>

        <div class="overlay-decision-actions">
          <button
            type="button"
            class="overlay-btn overlay-btn--crimson"
            data-testid="overlay-discard-button"
            :disabled="!canApproveNow"
            @click="discardOverlay"
          >
            ✕ Discard 撤销描图
          </button>
          <button
            type="button"
            class="overlay-btn overlay-btn--ice"
            :class="{ 'is-highlighted': graphReviewHighlighted }"
            :data-highlighted="graphReviewHighlighted ? 'true' : 'false'"
            data-testid="overlay-graph-review"
            @click="openGraph()"
          >
            在图谱中叠影核查
          </button>
          <button
            type="button"
            class="overlay-btn overlay-btn--sage"
            data-testid="overlay-apply-button"
            :disabled="!canApproveNow"
            @click="applyOverlay"
          >
            {{ applyButtonLabel }}
          </button>
        </div>
      </div>
    </template>
  </section>
</template>

<style scoped>
.overlay-review-detail-pane { display: flex; flex-direction: column; gap: 12px; color: var(--erya-text-primary); }
.overlay-detail-state { margin: 0; font-size: 12px; color: var(--erya-text-secondary); }
.overlay-detail-error, .overlay-inline-error { color: #e4b6b8; font-size: 12px; margin: 0; }
.overlay-success { color: #a9d3c3; font-size: 12px; margin: 0; }
.detail-box { background: var(--erya-bg-surface); border: 1px solid var(--erya-border-strong); padding: 12px 14px; display: flex; flex-direction: column; gap: 9px; }
.overlay-detail-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; }
.overlay-detail-head__main { min-width: 0; display: flex; flex-direction: column; gap: 5px; }
.overlay-detail-title-row { display: flex; align-items: center; flex-wrap: wrap; gap: 7px; }
.overlay-detail-title { margin: 0; font-family: var(--erya-font-display); font-size: 17px; color: #dce5f0; }
.overlay-badge { display: inline-flex; align-items: center; padding: 1px 6px; border: 1px solid var(--erya-border-strong); font-size: 10.5px; font-weight: 600; white-space: nowrap; }
.overlay-badge--ice { color: var(--erya-signal-ice); border-color: var(--erya-signal-ice); }
.overlay-badge--sage { color: var(--erya-signal-sage); border-color: var(--erya-signal-sage); }
.overlay-detail-meta { display: flex; flex-wrap: wrap; gap: 10px; font-size: 11.5px; color: var(--erya-text-secondary); }
.overlay-detail-meta code { font-family: var(--erya-font-mono, monospace); color: var(--erya-text-primary); }
.overlay-version-banner { padding: 7px 10px; background: rgba(154, 120, 56, 0.14); border: 1px solid var(--erya-signal-amber); color: #f2d59b; font-size: 12px; font-weight: 600; }
.overlay-meta-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(72px, 1fr)); gap: 7px; }
.overlay-meta-cell { background: var(--erya-bg-inset); border: 1px solid var(--erya-border-subtle); display: flex; flex-direction: column; gap: 2px; padding: 6px 8px; font-size: 11px; color: var(--erya-text-muted); }
.overlay-meta-cell strong { font-size: 12px; color: var(--erya-text-primary); }
.overlay-meta-cell--wide { grid-column: span 2; }
.overlay-section-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
.overlay-section-head strong { font-size: 12.5px; color: #dce5f0; }
.overlay-description { font-size: 12.5px; color: var(--erya-text-secondary); line-height: 1.65; white-space: pre-wrap; word-break: break-word; }
.overlay-comment-list { display: flex; flex-direction: column; gap: 7px; }
.overlay-comment-card { padding: 7px 9px; background: var(--erya-bg-inset); border-left: 2px solid var(--erya-signal-ice); font-size: 12px; }
.overlay-comment-card.is-resolved { opacity: 0.75; border-left-color: var(--erya-signal-sage); }
.overlay-comment-card__head { display: flex; align-items: center; flex-wrap: wrap; gap: 5px; color: var(--erya-text-secondary); font-size: 11px; }
.overlay-comment-card__head strong { color: var(--erya-signal-ice); }
.overlay-comment-card__body { margin-top: 3px; color: var(--erya-text-secondary); white-space: pre-wrap; word-break: break-word; }
.overlay-muted { margin: 0; font-size: 11.5px; color: var(--erya-text-muted); }
.overlay-readonly-notice { font-size: 12px; color: #e2cb9b; border: 1px solid var(--erya-signal-amber); background: rgba(154, 120, 56, 0.14); padding: 6px 8px; }
.overlay-comment-field { display: flex; flex-direction: column; gap: 4px; font-size: 12px; color: var(--erya-text-secondary); }
.overlay-comment-field input { height: 32px; padding: 0 9px; background: var(--erya-bg-inset); border: 1px solid var(--erya-border-strong); color: #dce5f0; font-family: var(--erya-font-body); font-size: 12px; }
.overlay-conflicts { border: 1px solid var(--erya-signal-crimson); background: rgba(158, 62, 66, 0.12); padding: 8px; font-size: 12px; color: #f0c8ca; }
.overlay-conflicts ul { margin: 6px 0 0; padding-left: 18px; display: flex; flex-direction: column; gap: 4px; }
.overlay-conflicts code { font-family: var(--erya-font-mono, monospace); font-size: 11px; white-space: pre-wrap; word-break: break-word; }
.overlay-decision-actions { display: flex; flex-wrap: wrap; gap: 8px; justify-content: flex-end; }
.overlay-btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 11.5px; font-weight: 600; padding: 6px 10px; cursor: pointer; white-space: nowrap; }
.overlay-btn:hover:not(:disabled) { border-color: var(--erya-signal-ice); }
.overlay-btn:disabled { opacity: 0.45; cursor: not-allowed; }
.overlay-btn--sm { padding: 3px 8px; font-size: 11px; }
.overlay-btn--sage { background: #366453; border-color: var(--erya-signal-sage); color: #ecf6f2; font-weight: 700; }
.overlay-btn--crimson { background: rgba(158, 62, 66, 0.14); border-color: var(--erya-signal-crimson); color: #df7b7e; }
.overlay-btn--ice { background: rgba(77, 115, 150, 0.15); border-color: var(--erya-signal-ice); color: var(--erya-signal-ice); }
.overlay-btn--ice.is-highlighted { border-color: #dfb564; box-shadow: 0 0 0 1px #dfb564; color: #f2d59b; }
.tabular { font-variant-numeric: tabular-nums; }
</style>
