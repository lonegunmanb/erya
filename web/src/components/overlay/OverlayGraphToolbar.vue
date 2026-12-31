<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ApiError } from '../../api/client'
import { HttpOverlayApi, type OverlayApi, type OverlayItemOp, type OverlayMeta, type OverlayRevision } from '../../api/overlay'
import { OverlayUndoStack, buildEntityRegOp, getOverlayControlSession, reactiveStack } from './overlayUndoStack'

const props = withDefaults(defineProps<{
  overlay?: OverlayMeta | null
  selectedNodeId?: string | null
  pendingGraphAction?: string | null
  api?: OverlayApi
  stack?: OverlayUndoStack
}>(), { overlay: null, selectedNodeId: null, pendingGraphAction: null })

const emit = defineEmits<{
  'focus-entity': [entityId: string]
  'reload-graph-diff': []
}>()

const objectKindOptions = ['entity', 'type', 'event', 'process_definition', 'process_instance']
const entityKindOptions = ['Organization', 'Person', 'Product', 'Event', 'Concept', 'Claim', 'Rule']

const session = computed(() => {
  const id = props.overlay?.overlay_id
  if (!id) return null
  return getOverlayControlSession(id, { api: props.api, stack: props.stack })
})
const api = computed<OverlayApi>(() => props.api ?? session.value?.api ?? new HttpOverlayApi())
const stack = computed<OverlayUndoStack | null>(() => {
  if (props.stack) return reactiveStack(props.stack)
  return session.value?.stack ?? null
})

const overlayId = computed(() => props.overlay?.overlay_id ?? '')
const overlayTitle = computed(() => props.overlay?.title ?? '')
const overlaySpacePath = computed(() => props.overlay?.space_path ?? '')

const workingCount = computed(() => stack.value?.workingCount ?? 0)
const canUndo = computed(() => (stack.value?.undoStack.length ?? 0) > 0)
const canRedo = computed(() => (stack.value?.redoStack.length ?? 0) > 0)
const syncPending = computed(() => stack.value?.syncPending ?? false)

watch(
  () => [
    props.overlay?.overlay_id,
    props.overlay?.space_path,
    props.overlay?.working_item_count,
    props.overlay?.working_count,
    props.overlay?.has_working_changes,
    stack.value,
  ] as const,
  () => {
    if (props.overlay && stack.value) stack.value.hydrateFromMeta(props.overlay)
  },
  { immediate: true },
)

const maxRevisionRev = computed(() => {
  const revisions = session.value?.revisions ?? []
  return revisions.reduce((max, revision) => {
    const rev = Number((revision as Record<string, unknown>).rev ?? 0)
    return Number.isFinite(rev) ? Math.max(max, rev) : max
  }, 0)
})
const currentRev = computed(() => Math.max(Number(props.overlay?.current_rev ?? 0), maxRevisionRev.value))
const nextCheckpointRev = computed(() => currentRev.value + 1)
const workingStatusText = computed(() => {
  if (workingCount.value === 0) return `✓ 已存档 · 与 v${currentRev.value} 一致`
  if (syncPending.value) return `● 有 ${workingCount.value} 项暂存改动 · 尚未同步`
  return `● 有 ${workingCount.value} 项暂存改动 · 未存档`
})

interface ToolbarError {
  code: string
  message: string
  guidance: string
  conflicts: string[]
  canRefresh: boolean
  canSubmitReview: boolean
}

const errorState = ref<ToolbarError | null>(null)
const statusMessage = ref('')
let statusTimer: ReturnType<typeof setTimeout> | null = null

function flashStatus(message: string): void {
  statusMessage.value = message
  if (statusTimer) clearTimeout(statusTimer)
  statusTimer = setTimeout(() => {
    statusMessage.value = ''
    statusTimer = null
  }, 3200)
}

function conflictList(details: unknown): string[] {
  const record = details && typeof details === 'object' ? details as Record<string, unknown> : null
  const raw = record?.conflicts ?? details
  if (!Array.isArray(raw)) return []
  return raw.map((item) => {
    if (typeof item === 'string') return item
    if (item && typeof item === 'object') {
      const entry = item as Record<string, unknown>
      const identity = entry.entity_id ?? entry.item_key ?? entry.id ?? ''
      const reason = entry.kind ?? entry.code ?? entry.reason ?? entry.message ?? ''
      const text = [identity, reason].filter((part) => String(part).trim() !== '').join(' · ')
      return text || JSON.stringify(entry)
    }
    return String(item)
  })
}

function toToolbarError(caught: unknown): ToolbarError {
  const code = caught instanceof ApiError
    ? caught.code
    : caught && typeof caught === 'object' && 'code' in caught
      ? String((caught as { code?: unknown }).code)
      : 'UNKNOWN_ERROR'
  const message = caught instanceof Error ? caught.message : '操作失败'
  const details = caught instanceof ApiError ? caught.details : undefined
  switch (code) {
    case 'OVERLAY_HAS_UNCOMMITTED_WORKING':
      return {
        code,
        message,
        guidance: '请先点击「保存描图版本」提交 Working Buffer 暂存改动，再执行 Apply 合入底图。',
        conflicts: [],
        canRefresh: false,
        canSubmitReview: false,
      }
    case 'STALE_OVERLAY_REVISION':
      return {
        code,
        message,
        guidance: '描图纸版本已更新，请点击「刷新最新版」重新加载后再合入。',
        conflicts: [],
        canRefresh: true,
        canSubmitReview: false,
      }
    case 'OVERLAY_CONFLICT':
      return {
        code,
        message,
        guidance: '合入发生同对象冲突，请先解决以下冲突清单后重试：',
        conflicts: conflictList(details),
        canRefresh: false,
        canSubmitReview: false,
      }
    case 'OVERLAY_TERMINAL':
      return {
        code,
        message,
        guidance: '描图纸已结束（已合入或已撤销），无法继续操作。',
        conflicts: [],
        canRefresh: false,
        canSubmitReview: false,
      }
    case 'OVERLAY_REVIEW_REQUIRED':
      return {
        code,
        message,
        guidance: '当前空间需要 Owner 审批，请点击「提交审批」将描图纸提交至审查与待办。',
        conflicts: [],
        canRefresh: false,
        canSubmitReview: true,
      }
    case 'OVERLAY_WORKING_NOT_HYDRATED':
      return {
        code,
        message,
        guidance: '当前暂存改动尚未载入，请先刷新描图纸或放弃暂存后再编辑。',
        conflicts: [],
        canRefresh: true,
        canSubmitReview: false,
      }
    case 'OVERLAY_WORKING_SYNC_PENDING':
      return {
        code,
        message,
        guidance: '上一次暂存同步失败，请先点击「重试同步暂存」或放弃暂存，再执行保存版本或合入底图。',
        conflicts: [],
        canRefresh: true,
        canSubmitReview: false,
      }
    case 'PRINCIPLE_CARD_APPLY_UNSUPPORTED':
      return {
        code,
        message,
        guidance: '当前版本不支持 PrincipleCard 直接合入底图，请调整描图内容后重试。',
        conflicts: [],
        canRefresh: false,
        canSubmitReview: false,
      }
    default:
      return {
        code,
        message,
        guidance: message || '操作失败',
        conflicts: conflictList(details),
        canRefresh: false,
        canSubmitReview: false,
      }
  }
}

function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  const tag = target.tagName
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true
  if (target.isContentEditable) return true
  const editable = target.getAttribute('contenteditable')
  return editable === '' || editable === 'true' || editable === 'plaintext-only'
}

async function handleUndo(): Promise<void> {
  const target = stack.value
  if (!target || target.undoStack.length === 0) return
  try {
    const op = await target.undo()
    if (op) {
      flashStatus('↶ 已撤销上一步')
      emit('reload-graph-diff')
    }
  } catch (caught) {
    errorState.value = toToolbarError(caught)
  }
}

async function handleRedo(): Promise<void> {
  const target = stack.value
  if (!target || target.redoStack.length === 0) return
  try {
    const op = await target.redo()
    if (op) {
      flashStatus('↷ 已重做')
      emit('reload-graph-diff')
    }
  } catch (caught) {
    errorState.value = toToolbarError(caught)
  }
}

function onKeydown(event: KeyboardEvent): void {
  if (isEditableTarget(event.target)) return
  const modifier = event.ctrlKey || event.metaKey
  if (!modifier) return
  const key = event.key.toLowerCase()
  if (key === 'z' && !event.shiftKey) {
    event.preventDefault()
    void handleUndo()
  } else if (key === 'y' || (key === 'z' && event.shiftKey)) {
    event.preventDefault()
    void handleRedo()
  }
}

const dryrunResult = ref<Record<string, unknown> | null>(null)
const dryrunLoading = ref(false)
const dryrunSummary = computed(() => {
  const result = dryrunResult.value
  if (!result) return ''
  const diffs = Array.isArray(result.fact_status_diff)
    ? result.fact_status_diff as Array<Record<string, unknown>>
    : []
  let added = 0
  let removed = 0
  let changed = 0
  for (const item of diffs) {
    const status = String(item.status ?? item.diff_status ?? '').toUpperCase()
    if (status.includes('ADD') || status.includes('NEW') || status.includes('CREATE')) added += 1
    else if (status.includes('REMOV') || status.includes('DEL') || status.includes('RETRACT')) removed += 1
    else changed += 1
  }
  const warnings = Array.isArray(result.warnings) ? result.warnings.length : 0
  const diagnostics = Array.isArray(result.static_diagnostics) ? result.static_diagnostics.length : 0
  const parts: string[] = []
  if (diffs.length > 0) {
    parts.push(`FactStatusDiff：新增 ${added} 条 · 撤回 ${removed} 条${changed > 0 ? ` · 变更 ${changed} 条` : ''}`)
  } else {
    parts.push('FactStatusDiff 无变化')
  }
  if (warnings > 0) parts.push(`${warnings} 条警告`)
  if (diagnostics > 0) parts.push(`${diagnostics} 条静态诊断`)
  if (result.truncated === true) {
    const reason = result.truncation_reason ? `（${String(result.truncation_reason)}）` : ''
    parts.push(`结果已截断${reason}`)
  }
  return parts.join(' · ')
})

async function runDryRun(): Promise<void> {
  const id = overlayId.value
  if (!id || dryrunLoading.value) return
  dryrunLoading.value = true
  errorState.value = null
  try {
    const result = await api.value.evalOverlay(id, { include_working: true })
    dryrunResult.value = (result && typeof result === 'object' ? result : {}) as Record<string, unknown>
  } catch (caught) {
    errorState.value = toToolbarError(caught)
  } finally {
    dryrunLoading.value = false
  }
}

const createNodeOpen = ref(false)
const newNodeName = ref('')
const newNodeObjectKind = ref('entity')
const newNodeEntityKind = ref('Organization')

function openCreateNodeModal(): void {
  newNodeName.value = ''
  newNodeObjectKind.value = 'entity'
  newNodeEntityKind.value = 'Organization'
  errorState.value = null
  createNodeOpen.value = true
}

async function confirmCreateNode(): Promise<void> {
  const id = overlayId.value
  const name = newNodeName.value.trim()
  if (!id) return
  if (!name) {
    errorState.value = {
      code: 'INVALID_INPUT',
      message: '请输入词条名称',
      guidance: '请输入词条名称',
      conflicts: [],
      canRefresh: false,
      canSubmitReview: false,
    }
    return
  }
  const entityId = `ent-${Date.now().toString(36)}`
  const op: OverlayItemOp = buildEntityRegOp({
    entityId,
    label: name,
    name,
    objectKind: newNodeObjectKind.value,
    entityKind: newNodeEntityKind.value,
    ownerSpacePath: overlaySpacePath.value,
  })
  try {
    const target = stack.value
    if (target) {
      await target.pushOp(op)
    } else {
      await api.value.putOverlayWorking(id, [op])
    }
    createNodeOpen.value = false
    flashStatus(`✓ 已在描图纸中新建词条：${name}`)
    emit('focus-entity', entityId)
    emit('reload-graph-diff')
  } catch (caught) {
    errorState.value = toToolbarError(caught)
  }
}

const checkpointOpen = ref(false)
const checkpointSummary = ref('')
const checkpointBusy = ref(false)

function openCheckpointModal(): void {
  if (syncPending.value) {
    errorState.value = {
      code: 'OVERLAY_WORKING_SYNC_PENDING',
      message: '暂存改动尚未同步到服务端',
      guidance: '请先点击「重试同步暂存」或放弃暂存，再保存描图版本。',
      conflicts: [],
      canRefresh: false,
      canSubmitReview: false,
    }
    return
  }
  checkpointSummary.value = '核查描图暂存改动并保存为版本'
  errorState.value = null
  checkpointOpen.value = true
}

async function confirmCheckpoint(): Promise<void> {
  const id = overlayId.value
  if (!id || checkpointBusy.value) return
  if (syncPending.value) {
    errorState.value = {
      code: 'OVERLAY_WORKING_SYNC_PENDING',
      message: '暂存改动尚未同步到服务端',
      guidance: '请先点击「重试同步暂存」或放弃暂存，再保存描图版本。',
      conflicts: [],
      canRefresh: false,
      canSubmitReview: false,
    }
    return
  }
  checkpointBusy.value = true
  errorState.value = null
  const expectedRev = currentRev.value
  const summary = checkpointSummary.value.trim() || 'Working Buffer 版本存档'
  try {
    const response = await api.value.checkpointOverlay(id, {
      expected_overlay_rev: expectedRev,
      summary,
    })
    const responseRecord = (response && typeof response === 'object' ? response : {}) as Record<string, unknown>
    const newRev = Number(responseRecord.rev) || expectedRev + 1
    const revision: OverlayRevision = {
      ...responseRecord,
      rev: newRev,
      parent_rev: expectedRev,
      summary: String(responseRecord.summary ?? summary),
      author_principal: responseRecord.author_principal ?? props.overlay?.author_principal ?? { display_name: '当前用户', kind: 'HUMAN' },
      created_at: String(responseRecord.created_at ?? new Date().toISOString()),
    }
    if (session.value) {
      const others = session.value.revisions.filter((item) => Number((item as Record<string, unknown>).rev ?? 0) !== newRev)
      session.value.revisions = [revision, ...others].sort((left, right) => (
        Number((right as Record<string, unknown>).rev ?? 0) - Number((left as Record<string, unknown>).rev ?? 0)
      ))
      session.value.activeTab = 'versions'
    }
    stack.value?.reset()
    checkpointOpen.value = false
    flashStatus(`✓ 已保存描图版本 v${newRev}（Working Buffer 已清零）`)
    emit('reload-graph-diff')
  } catch (caught) {
    errorState.value = toToolbarError(caught)
  } finally {
    checkpointBusy.value = false
  }
}

const applyOpen = ref(false)
const applySummary = ref('')
const applyBusy = ref(false)

function openApplyModal(): void {
  if (syncPending.value) {
    errorState.value = {
      code: 'OVERLAY_WORKING_SYNC_PENDING',
      message: '暂存改动尚未同步到服务端',
      guidance: '请先点击「重试同步暂存」或放弃暂存，再执行 Apply 合入底图。',
      conflicts: [],
      canRefresh: false,
      canSubmitReview: false,
    }
    return
  }
  applySummary.value = ''
  errorState.value = null
  applyOpen.value = true
}

async function confirmApply(): Promise<void> {
  const id = overlayId.value
  if (!id || applyBusy.value) return
  if (syncPending.value) {
    applyOpen.value = false
    errorState.value = {
      code: 'OVERLAY_WORKING_SYNC_PENDING',
      message: '暂存改动尚未同步到服务端',
      guidance: '请先点击「重试同步暂存」或放弃暂存，再执行 Apply 合入底图。',
      conflicts: [],
      canRefresh: false,
      canSubmitReview: false,
    }
    return
  }
  applyBusy.value = true
  errorState.value = null
  try {
    const summary = applySummary.value.trim()
    await api.value.applyOverlay(id, {
      expected_overlay_rev: currentRev.value,
      ...(summary ? { apply_summary: summary } : {}),
    })
    stack.value?.reset()
    applyOpen.value = false
    flashStatus('✓ 已 Apply 合入底图')
    emit('reload-graph-diff')
  } catch (caught) {
    applyOpen.value = false
    errorState.value = toToolbarError(caught)
  } finally {
    applyBusy.value = false
  }
}

async function submitReview(): Promise<void> {
  const id = overlayId.value
  if (!id) return
  try {
    await api.value.submitOverlayReview(id, { expected_overlay_rev: currentRev.value })
    errorState.value = null
    flashStatus('✓ 已提交审批')
    emit('reload-graph-diff')
  } catch (caught) {
    errorState.value = toToolbarError(caught)
  }
}

function refreshLatest(): void {
  errorState.value = null
  emit('reload-graph-diff')
}

const discardOpen = ref(false)

function openDiscardModal(): void {
  errorState.value = null
  discardOpen.value = true
}

async function confirmDiscard(): Promise<void> {
  const id = overlayId.value
  if (!id) return
  try {
    await api.value.discardOverlay(id)
    stack.value?.reset()
    discardOpen.value = false
    flashStatus('已撤销描图纸')
    emit('reload-graph-diff')
  } catch (caught) {
    discardOpen.value = false
    errorState.value = toToolbarError(caught)
  }
}

async function discardWorking(): Promise<void> {
  const id = overlayId.value
  if (!id || workingCount.value === 0) return
  try {
    await api.value.discardOverlayWorking(id)
    stack.value?.reset()
    flashStatus(`已放弃暂存改动，恢复至 v${currentRev.value} 基线`)
    emit('reload-graph-diff')
  } catch (caught) {
    errorState.value = toToolbarError(caught)
  }
}

async function retryWorkingSync(): Promise<void> {
  const target = stack.value
  if (!target || !target.syncPending) return
  try {
    await target.retryWorkingSync()
    errorState.value = null
    flashStatus('✓ 暂存改动已重新同步')
    emit('reload-graph-diff')
  } catch (caught) {
    errorState.value = toToolbarError(caught)
  }
}

onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeydown)
  if (statusTimer) {
    clearTimeout(statusTimer)
    statusTimer = null
  }
})
</script>
<template>
  <div class="overlay-graph-toolbar" data-testid="overlay-graph-toolbar">
    <div v-if="props.overlay" class="overlay-graph-toolbar__actions" role="toolbar" aria-label="描图纸图谱控制">
      <button
        type="button"
        class="btn btn-sm"
        data-testid="overlay-undo"
        :disabled="!canUndo"
        title="撤销上一步 (Ctrl+Z)"
        @click="handleUndo"
      >
        ↶ 撤销上一步 <span class="keycap-xs">Ctrl+Z</span>
      </button>
      <button
        type="button"
        class="btn btn-sm"
        data-testid="overlay-redo"
        :disabled="!canRedo"
        title="重做 (Ctrl+Y)"
        @click="handleRedo"
      >
        ↷ 重做 <span class="keycap-xs">Ctrl+Y</span>
      </button>
      <button type="button" class="btn btn-sm" data-testid="overlay-create-node" @click="openCreateNodeModal">
        + 在描图中新建词条
      </button>
      <button
        type="button"
        class="btn btn-sm btn-ice"
        data-testid="overlay-dryrun"
        :disabled="dryrunLoading"
        @click="runDryRun"
      >
        ⚡ {{ dryrunLoading ? '试跑中…' : '试跑推理 (Dry-Run)' }}
      </button>
      <button
        type="button"
        class="btn btn-sm btn-sage-solid"
        data-testid="overlay-apply"
        :disabled="syncPending"
        @click="openApplyModal"
      >
        ✓ Apply 合入底图
      </button>
      <button type="button" class="btn btn-sm btn-crimson" data-testid="overlay-discard" @click="openDiscardModal">
        ✕ Discard 撤销
      </button>
      <span v-if="props.pendingGraphAction" class="badge b-ice" data-testid="overlay-pending-action">
        待处理：{{ props.pendingGraphAction }}
      </span>
    </div>

    <div v-if="props.overlay && errorState" class="overlay-graph-toolbar__error" data-testid="overlay-apply-error" role="alert">
      <div class="overlay-graph-toolbar__error-head">
        <strong>{{ errorState.code }}</strong>
        <span>{{ errorState.message }}</span>
      </div>
      <p class="overlay-graph-toolbar__error-guidance">{{ errorState.guidance }}</p>
      <ul v-if="errorState.conflicts.length" class="overlay-graph-toolbar__conflicts" data-testid="overlay-conflict-list">
        <li v-for="(conflict, index) in errorState.conflicts" :key="index">{{ conflict }}</li>
      </ul>
      <div class="overlay-graph-toolbar__error-actions">
        <button
          v-if="errorState.canRefresh"
          type="button"
          class="btn btn-sm"
          data-testid="overlay-refresh-latest"
          @click="refreshLatest"
        >
          刷新最新版
        </button>
        <button
          v-if="errorState.canSubmitReview"
          type="button"
          class="btn btn-sm btn-ice"
          data-testid="overlay-submit-review"
          @click="submitReview"
        >
          提交审批
        </button>
        <button type="button" class="btn btn-sm" data-testid="overlay-error-dismiss" @click="errorState = null">
          关闭
        </button>
      </div>
    </div>

    <div v-if="props.overlay && dryrunResult" class="dryrun-banner" data-testid="overlay-dryrun-banner">
      <div class="dryrun-banner__body">
        <span class="badge b-sage">✓ Dry-Run 推理试跑完成</span>
        <span class="dryrun-banner__summary">{{ dryrunSummary }}</span>
      </div>
      <button type="button" class="btn btn-sm" data-testid="overlay-dryrun-dismiss" @click="dryrunResult = null">
        收起
      </button>
    </div>

    <div v-if="props.overlay" class="wb-bar" data-testid="overlay-wb-bar">
      <div class="wb-left">
        <span class="badge" :class="workingCount > 0 ? 'b-amber' : 'b-sage'" data-testid="overlay-wb-status">
          {{ workingStatusText }}
        </span>
        <span class="wb-desc">Working Buffer 独立隔离，支持 ↶ 撤销 / ↷ 重做，存档前不写入版本历史</span>
        <span v-if="statusMessage" class="wb-status" data-testid="overlay-toolbar-status">{{ statusMessage }}</span>
      </div>
      <div class="wb-right">
        <button
          v-if="syncPending"
          type="button"
          class="btn btn-sm btn-amber"
          data-testid="overlay-retry-working-sync"
          @click="retryWorkingSync"
        >
          ↻ 重试同步暂存
        </button>
        <button
          type="button"
          class="btn btn-sm"
          data-testid="overlay-discard-working"
          :disabled="workingCount === 0"
          @click="discardWorking"
        >
          放弃暂存
        </button>
        <button
          type="button"
          class="btn btn-sm btn-sage-solid"
          data-testid="overlay-checkpoint"
          :disabled="syncPending"
          @click="openCheckpointModal"
        >
          ✓ 保存描图版本 (Checkpoint)
        </button>
      </div>
    </div>

    <div
      v-if="createNodeOpen"
      class="overlay-action-modal"
      data-testid="overlay-create-node-modal"
      @click.self="createNodeOpen = false"
    >
      <div class="overlay-action-modal__card" role="dialog" aria-modal="true">
        <header class="overlay-action-modal__head">
          <strong>+ 在描图纸中新建词条</strong>
          <button type="button" class="btn btn-sm" @click="createNodeOpen = false">✕</button>
        </header>
        <div class="overlay-action-modal__body">
          <div class="overlay-action-modal__info">
            写入目标：描图纸 [{{ overlayTitle }}] · 目录已锁定 <code>{{ overlaySpacePath }}</code>（不修改底图）
          </div>
          <label class="overlay-field">
            <span>词条名称</span>
            <input v-model="newNodeName" type="text" data-testid="overlay-new-node-name" placeholder="输入新词条名称" />
          </label>
          <div class="overlay-field-row">
            <label class="overlay-field">
              <span>ObjectKind</span>
              <select v-model="newNodeObjectKind" data-testid="overlay-new-node-object-kind">
                <option v-for="kind in objectKindOptions" :key="kind" :value="kind">{{ kind }}</option>
              </select>
            </label>
            <label class="overlay-field">
              <span>EntityKind</span>
              <select v-model="newNodeEntityKind" data-testid="overlay-new-node-entity-kind">
                <option v-for="kind in entityKindOptions" :key="kind" :value="kind">{{ kind }}</option>
              </select>
            </label>
          </div>
          <div class="overlay-action-modal__actions">
            <button type="button" class="btn" @click="createNodeOpen = false">取消</button>
            <button type="button" class="btn btn-sage-solid" data-testid="overlay-new-node-submit" @click="confirmCreateNode">
              ✓ 创建至描图纸
            </button>
          </div>
        </div>
      </div>
    </div>

    <div
      v-if="checkpointOpen"
      class="overlay-action-modal"
      data-testid="overlay-checkpoint-modal"
      @click.self="checkpointOpen = false"
    >
      <div class="overlay-action-modal__card" role="dialog" aria-modal="true">
        <header class="overlay-action-modal__head">
          <strong>保存描图版本 (Checkpoint · v{{ currentRev }} → v{{ nextCheckpointRev }})</strong>
          <button type="button" class="btn btn-sm" @click="checkpointOpen = false">✕</button>
        </header>
        <div class="overlay-action-modal__body">
          <div class="overlay-action-modal__info overlay-action-modal__info--sage">
            将 Working Buffer 中 <strong>{{ workingCount }} 项暂存改动</strong> 提交为不可变版本
            <strong>v{{ nextCheckpointRev }}</strong>（不触发底图合入）。
          </div>
          <label class="overlay-field">
            <span>版本变更摘要</span>
            <input v-model="checkpointSummary" type="text" data-testid="overlay-checkpoint-summary" />
          </label>
          <div class="overlay-action-modal__actions">
            <button type="button" class="btn" @click="checkpointOpen = false">取消</button>
            <button
              type="button"
              class="btn btn-sage-solid"
              data-testid="overlay-checkpoint-confirm"
              :disabled="checkpointBusy"
              @click="confirmCheckpoint"
            >
              ✓ 确认保存 (v{{ nextCheckpointRev }})
            </button>
          </div>
        </div>
      </div>
    </div>

    <div v-if="applyOpen" class="overlay-action-modal" data-testid="overlay-apply-modal" @click.self="applyOpen = false">
      <div class="overlay-action-modal__card" role="dialog" aria-modal="true">
        <header class="overlay-action-modal__head">
          <strong>确认合入底图 (Apply · v{{ currentRev }})</strong>
          <button type="button" class="btn btn-sm" @click="applyOpen = false">✕</button>
        </header>
        <div class="overlay-action-modal__body">
          <div class="overlay-action-modal__info overlay-action-modal__info--sage">
            将描图纸 <strong>{{ overlayTitle }}</strong>（v{{ currentRev }}）的改动合入底图目录
            <code>{{ overlaySpacePath }}</code>。
          </div>
          <div v-if="workingCount > 0" class="overlay-action-modal__warning" data-testid="overlay-apply-working-warning">
            ⚠ 当前仍有 {{ workingCount }} 项未存档 Working Buffer 改动，请先保存描图版本 (Checkpoint)，
            否则后端将返回 OVERLAY_HAS_UNCOMMITTED_WORKING。
          </div>
          <label class="overlay-field">
            <span>合入摘要（可选）</span>
            <input v-model="applySummary" type="text" data-testid="overlay-apply-summary" />
          </label>
          <div class="overlay-action-modal__actions">
            <button type="button" class="btn" @click="applyOpen = false">取消</button>
            <button
              type="button"
              class="btn btn-sage-solid"
              data-testid="overlay-apply-confirm"
              :disabled="applyBusy"
              @click="confirmApply"
            >
              ✓ 确认合入底图
            </button>
          </div>
        </div>
      </div>
    </div>

    <div v-if="discardOpen" class="overlay-action-modal" data-testid="overlay-discard-modal" @click.self="discardOpen = false">
      <div class="overlay-action-modal__card" role="dialog" aria-modal="true">
        <header class="overlay-action-modal__head">
          <strong>确认撤销描图纸 (Discard)</strong>
          <button type="button" class="btn btn-sm" @click="discardOpen = false">✕</button>
        </header>
        <div class="overlay-action-modal__body">
          <div class="overlay-action-modal__warning">
            ⚠ 撤销后描图纸 <strong>{{ overlayTitle }}</strong> 将进入已撤销终态，不再可编辑或合入。
          </div>
          <div class="overlay-action-modal__actions">
            <button type="button" class="btn" @click="discardOpen = false">取消</button>
            <button type="button" class="btn btn-crimson" data-testid="overlay-discard-confirm" @click="confirmDiscard">
              确认撤销
            </button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
<style scoped>
.overlay-graph-toolbar {
  position: absolute;
  inset: 0;
  z-index: 30;
  pointer-events: none;
  color: var(--erya-text-primary, #c2ccd9);
  font-family: var(--erya-font-body, 'IBM Plex Sans', 'Noto Sans SC', sans-serif);
}

.overlay-graph-toolbar__actions {
  position: absolute;
  top: 8px;
  left: 12px;
  right: 12px;
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  align-items: center;
  gap: 6px;
  pointer-events: none;
}

.overlay-graph-toolbar__actions > * {
  pointer-events: auto;
}

.btn {
  height: 28px;
  padding: 0 10px;
  display: inline-flex;
  align-items: center;
  gap: 5px;
  background: var(--erya-bg-elevated, #1b2638);
  border: 1px solid var(--erya-border-strong, #2f3f57);
  border-radius: 0;
  color: var(--erya-text-primary, #c2ccd9);
  font-size: 11.5px;
  font-weight: 600;
  cursor: pointer;
  white-space: nowrap;
}

.btn:hover:not(:disabled) {
  border-color: #8db4d6;
}

.btn:disabled {
  background: #121a26;
  border-color: #222f42;
  color: #7c8ca1;
  cursor: not-allowed;
}

.btn-sm {
  height: 24px;
  padding: 0 8px;
  font-size: 11px;
}

.btn-ice {
  background: rgba(77, 115, 150, 0.15);
  border-color: #4d7396;
  color: #8db4d6;
}

.btn-sage-solid {
  background: #366453;
  border-color: #7ec4a7;
  color: #ecf6f2;
  font-weight: 700;
}

.btn-sage-solid:hover:not(:disabled) {
  background: #427562;
}

.btn-crimson {
  background: rgba(158, 62, 66, 0.14);
  border-color: #9e3e42;
  color: #df7b7e;
}

.keycap-xs {
  font-family: var(--erya-font-mono, 'JetBrains Mono', monospace);
  font-size: 9.5px;
  font-weight: 700;
  color: #8c9bae;
  background: #121a26;
  border: 1px solid #2f3f57;
  padding: 0 4px;
  line-height: 1.35;
}

.btn:disabled .keycap-xs {
  color: #7c8ca1;
  border-color: #222f42;
}

.badge {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 6px;
  border: 1px solid transparent;
  border-radius: 0;
  font-family: var(--erya-font-mono, 'JetBrains Mono', monospace);
  font-size: 10px;
  font-weight: 700;
  line-height: 1.25;
  white-space: nowrap;
}

.b-sage {
  color: #7ec4a7;
  background: rgba(66, 117, 98, 0.15);
  border-color: #427562;
}

.b-amber {
  color: #dfb564;
  background: rgba(154, 120, 56, 0.14);
  border-color: #9a7838;
}

.b-ice {
  color: #8db4d6;
  background: rgba(77, 115, 150, 0.15);
  border-color: #4d7396;
}

.overlay-graph-toolbar__error {
  position: absolute;
  top: 44px;
  left: 12px;
  right: 12px;
  z-index: 35;
  padding: 8px 12px;
  background: rgba(21, 30, 44, 0.97);
  border: 1px solid #9e3e42;
  border-left: 3px solid #df7b7e;
  pointer-events: auto;
  font-size: 12px;
}

.overlay-graph-toolbar__error-head {
  display: flex;
  align-items: center;
  gap: 8px;
  color: #df7b7e;
}

.overlay-graph-toolbar__error-guidance {
  margin: 4px 0 0;
  color: #dce5f0;
}

.overlay-graph-toolbar__conflicts {
  margin: 4px 0 0 18px;
  padding: 0;
  color: #dfb564;
  font-family: var(--erya-font-mono, 'JetBrains Mono', monospace);
  font-size: 11px;
}

.overlay-graph-toolbar__error-actions {
  display: flex;
  justify-content: flex-end;
  gap: 6px;
  margin-top: 6px;
}

.dryrun-banner {
  position: absolute;
  bottom: 48px;
  left: 14px;
  right: 14px;
  z-index: 34;
  background: rgba(21, 30, 44, 0.96);
  border: 1px solid #427562;
  border-left: 3px solid #7ec4a7;
  padding: 8px 12px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  font-size: 12px;
  pointer-events: auto;
}

.dryrun-banner__body {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.dryrun-banner__summary {
  color: #dce5f0;
}

.wb-bar {
  position: absolute;
  bottom: 0;
  left: 0;
  right: 0;
  height: 38px;
  z-index: 36;
  background: rgba(18, 26, 38, 0.96);
  border-top: 1px solid #2f3f57;
  padding: 0 12px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  pointer-events: auto;
}

.wb-left,
.wb-right {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.wb-desc {
  font-size: 11.5px;
  color: #8c9bae;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.wb-status {
  font-size: 11px;
  color: #7ec4a7;
  white-space: nowrap;
}

.overlay-action-modal {
  position: absolute;
  inset: 0;
  z-index: 60;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(9, 14, 21, 0.76);
  pointer-events: auto;
}

.overlay-action-modal__card {
  width: 520px;
  max-width: calc(100% - 24px);
  background: #1b2638;
  border: 1px solid #4d7396;
  box-shadow: 0 16px 40px rgba(0, 0, 0, 0.6);
  display: flex;
  flex-direction: column;
}

.overlay-action-modal__head {
  padding: 10px 14px;
  background: #151e2c;
  border-bottom: 1px solid #2f3f57;
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.overlay-action-modal__head strong {
  font-family: var(--erya-font-display, 'Chakra Petch', 'Noto Sans SC', sans-serif);
  font-size: 14px;
  color: #dce5f0;
}

.overlay-action-modal__body {
  padding: 14px;
  display: flex;
  flex-direction: column;
  gap: 10px;
  font-size: 12.5px;
}

.overlay-action-modal__info {
  padding: 8px 10px;
  background: rgba(77, 115, 150, 0.15);
  border: 1px solid #4d7396;
  color: #8db4d6;
  font-size: 11.5px;
}

.overlay-action-modal__info--sage {
  background: rgba(66, 117, 98, 0.15);
  border-color: #427562;
  color: #7ec4a7;
}

.overlay-action-modal__warning {
  padding: 8px 10px;
  background: rgba(154, 120, 56, 0.14);
  border: 1px solid #9a7838;
  color: #dfb564;
  font-size: 11.5px;
}

.overlay-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 11.5px;
  color: #8c9bae;
}

.overlay-field input,
.overlay-field select {
  height: 30px;
  padding: 0 8px;
  background: #121a26;
  border: 1px solid #2f3f57;
  border-radius: 0;
  color: #dce5f0;
  font-family: inherit;
  font-size: 12px;
}

.overlay-field-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
}

.overlay-action-modal__actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}
</style>
