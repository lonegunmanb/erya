<script setup lang="ts">
import { computed, inject, onBeforeUnmount, ref, watch } from 'vue'
import { routerKey } from 'vue-router'
import type { OverlayApi } from '../../api/overlay'
import { HttpOverlayApi } from '../../api/overlay'
import type {
  IngestApi,
  IngestMode,
  IngestSourceInput,
  IngestTaskStatus,
  SubmitOverlayIngestInput,
} from '../../api/ingest'
import {
  HttpIngestApi,
  formatIngestError,
  isIngestSuccessStatus,
  isTerminalIngestStatus,
  normalizeIngestStatus,
} from '../../api/ingest'
import type { BlobMeta, BlobUploadOptions } from '../../api/wiki'
import { HttpWikiApi } from '../../api/wiki'
import * as overlayStore from '../../stores/overlay'

interface BlobUploader {
  uploadBlob?: (file: File | Blob, options: BlobUploadOptions) => Promise<BlobMeta>
}

interface UploadEntry {
  id: string
  file: File
  filename: string
  status: 'uploading' | 'uploaded' | 'failed'
  blobId: string
  error: string
}

const props = withDefaults(
  defineProps<{
    open?: boolean
    spacePath: string
    overlayApi?: OverlayApi | null
    wikiApi?: BlobUploader | null
    ingestApi?: IngestApi | null
    pollIntervalMs?: number
  }>(),
  {
    open: true,
    overlayApi: null,
    wikiApi: null,
    ingestApi: null,
    pollIntervalMs: 2000,
  },
)

const emit = defineEmits<{
  (event: 'close'): void
  (event: 'open-graph', payload: { spacePath: string; overlayId: string }): void
  (event: 'completed', payload: { spacePath: string; overlayId: string; taskId: string }): void
  (event: 'overlays-refreshed', payload: { spacePath: string; overlays: unknown[] }): void
}>()

const router = inject(routerKey, null)
const injectedOverlayApi = inject<OverlayApi | null>('overlayApi', null)
const injectedWikiApi = inject<BlobUploader | null>('wikiApi', null)
const injectedIngestApi = inject<IngestApi | null>('ingestApi', null)

const fallbackOverlayApi = new HttpOverlayApi()
const fallbackWikiApi = new HttpWikiApi()
const fallbackIngestApi = new HttpIngestApi()

const resolvedOverlayApi = computed<OverlayApi>(
  () => props.overlayApi ?? injectedOverlayApi ?? fallbackOverlayApi,
)
const resolvedWikiApi = computed<BlobUploader>(
  () => props.wikiApi ?? injectedWikiApi ?? fallbackWikiApi,
)
const resolvedIngestApi = computed<IngestApi>(
  () => props.ingestApi ?? injectedIngestApi ?? fallbackIngestApi,
)

const mode = ref<IngestMode>('SINGLE_DOC')
const batchTitle = ref('')
const externalUrlsText = ref('')
const fileEntries = ref<UploadEntry[]>([])
const fileInputEl = ref<HTMLInputElement | null>(null)
const formError = ref('')
const submitting = ref(false)
const cancelling = ref(false)
const taskId = ref('')
const taskStatus = ref('')
const taskStage = ref('')
const taskError = ref('')
const taskOverlayId = ref('')
const resultLookupPending = ref(false)

let pollTimer: ReturnType<typeof setTimeout> | null = null
let pollGeneration = 0
let activeController: AbortController | null = null
let unmounted = false
let resultLookupAttempts = 0

const MAX_RESULT_LOOKUP_RETRIES = 5

const parsedUrls = computed(() =>
  externalUrlsText.value
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line !== ''),
)

const totalSourceCount = computed(() => fileEntries.value.length + parsedUrls.value.length)
const uploadingCount = computed(() => fileEntries.value.filter((entry) => entry.status === 'uploading').length)
const failedCount = computed(() => fileEntries.value.filter((entry) => entry.status === 'failed').length)
const activeTask = computed(() => taskId.value !== '' && !isTerminalIngestStatus(taskStatus.value))
const successStatus = computed(() => isIngestSuccessStatus(taskStatus.value))
const canSubmit = computed(() => !submitting.value && !activeTask.value && !successStatus.value)
const sourceCountExceeded = computed(() => totalSourceCount.value > 20)
const displayError = computed(() =>
  sourceCountExceeded.value ? '单次最多投递 20 份来源，请删减后再提交。' : formError.value,
)

function cleanText(value: unknown): string {
  return typeof value === 'string' ? value.trim() : ''
}

function taskStatusLabel(status: string): string {
  switch (normalizeIngestStatus(status)) {
    case 'PENDING':
      return '等待中'
    case 'QUEUED':
      return '排队中'
    case 'RUNNING':
      return '编译中'
    case 'SUCCEEDED':
      return '已完成'
    case 'FAILED':
      return '失败'
    case 'CANCELED':
    case 'CANCELLED':
    case 'ABORTED':
      return '已取消'
    default:
      return status === '' ? '排队中' : '处理中'
  }
}

function fileStatusLabel(status: UploadEntry['status']): string {
  switch (status) {
    case 'uploading':
      return '上传中'
    case 'uploaded':
      return '已上传'
    case 'failed':
      return '上传失败'
  }
}

function inactive(): boolean {
  return unmounted || !props.open
}

function clearPollTimer(): void {
  if (pollTimer !== null) {
    clearTimeout(pollTimer)
    pollTimer = null
  }
}

function stopPolling(): void {
  pollGeneration += 1
  clearPollTimer()
}

function abortActiveRequest(): void {
  if (activeController) {
    activeController.abort()
    activeController = null
  }
}

function resetTransientTaskState(): void {
  stopPolling()
  abortActiveRequest()
  submitting.value = false
  cancelling.value = false
  taskId.value = ''
  taskStatus.value = ''
  taskStage.value = ''
  taskError.value = ''
  taskOverlayId.value = ''
  resultLookupPending.value = false
  resultLookupAttempts = 0
  formError.value = ''
}

function resetForm(): void {
  resetTransientTaskState()
  mode.value = 'SINGLE_DOC'
  batchTitle.value = ''
  externalUrlsText.value = ''
  fileEntries.value = []
}

function applyStatus(status: IngestTaskStatus | null | undefined): void {
  if (!status || typeof status !== 'object') return
  const nextStatus = normalizeIngestStatus(status.status)
  if (nextStatus !== '') taskStatus.value = nextStatus
  const overlayId = cleanText(status.overlay_id)
  if (overlayId !== '') taskOverlayId.value = overlayId
  taskError.value = cleanText(status.error_summary)
  const stage = cleanText(status.stage) || cleanText(status.phase)
  if (stage !== '') taskStage.value = stage
}

async function refreshDirectoryOverlays(): Promise<void> {
  if (inactive()) return
  try {
    await overlayStore.loadSpaceOverlays(props.spacePath, resolvedOverlayApi.value)
  } catch {
    // The modal remains usable even if the directory refresh fails.
    return
  }
  if (inactive()) return
  const rows = Array.isArray(overlayStore.overlayState.spaceOverlays)
    ? [...overlayStore.overlayState.spaceOverlays]
    : []
  emit('overlays-refreshed', { spacePath: props.spacePath, overlays: rows })
}

async function handleSuccess(id: string, status: IngestTaskStatus | null | undefined): Promise<void> {
  if (inactive()) return
  const overlayId = cleanText(status?.overlay_id) || taskOverlayId.value
  if (overlayId === '') return
  taskOverlayId.value = overlayId
  resultLookupPending.value = false
  resultLookupAttempts = 0
  stopPolling()
  await refreshDirectoryOverlays()
  if (inactive()) return
  emit('completed', { spacePath: props.spacePath, overlayId, taskId: id })
}

function schedulePoll(id: string, generation: number): void {
  if (inactive() || generation !== pollGeneration) return
  clearPollTimer()
  pollTimer = setTimeout(() => {
    pollTimer = null
    void pollOnce(id, generation)
  }, Math.max(0, props.pollIntervalMs))
}

async function pollOnce(id: string, generation: number): Promise<void> {
  if (inactive() || generation !== pollGeneration) return
  const controller = new AbortController()
  activeController = controller
  try {
    const status = await resolvedIngestApi.value.getOverlayIngestStatus(id, { signal: controller.signal })
    if (inactive() || generation !== pollGeneration) return
    applyStatus(status)
    const nextStatus = normalizeIngestStatus(status?.status)
    if (isIngestSuccessStatus(nextStatus)) {
      const overlayId = cleanText(status?.overlay_id) || taskOverlayId.value
      if (overlayId !== '') {
        await handleSuccess(id, status)
        return
      }
      resultLookupPending.value = true
      resultLookupAttempts += 1
      if (resultLookupAttempts <= MAX_RESULT_LOOKUP_RETRIES) {
        schedulePoll(id, generation)
      } else {
        resultLookupPending.value = false
        stopPolling()
        taskError.value = '知识编译已完成，但未能获取结果描图 ID，请稍后刷新目录列表重试。'
        await refreshDirectoryOverlays()
        if (!inactive()) {
          emit('completed', { spacePath: props.spacePath, overlayId: '', taskId: id })
        }
      }
      return
    }
    if (isTerminalIngestStatus(nextStatus)) {
      stopPolling()
      return
    }
    schedulePoll(id, generation)
  } catch (caught) {
    if (inactive() || generation !== pollGeneration) return
    if (caught instanceof DOMException && caught.name === 'AbortError') return
    taskError.value = formatIngestError(caught)
    schedulePoll(id, generation)
  } finally {
    if (activeController === controller) activeController = null
  }
}

function startPolling(id: string): void {
  stopPolling()
  const generation = pollGeneration
  void pollOnce(id, generation)
}

function entryId(file: File): string {
  return `file-${Date.now()}-${Math.random().toString(36).slice(2, 9)}-${file.name}`
}

async function uploadEntry(entry: UploadEntry): Promise<void> {
  const current = fileEntries.value.find((item) => item.id === entry.id)
  if (!current) return
  const wikiApi = resolvedWikiApi.value
  if (typeof wikiApi.uploadBlob !== 'function') {
    current.status = 'failed'
    current.error = '文件上传接口不可用'
    return
  }
  try {
    const meta = await wikiApi.uploadBlob(current.file, { spacePath: props.spacePath })
    if (inactive()) return
    const target = fileEntries.value.find((item) => item.id === entry.id)
    if (!target) return
    const blobId = cleanText(meta?.blob_id)
    if (blobId === '') {
      target.status = 'failed'
      target.error = '上传响应缺少 blob_id'
      return
    }
    target.blobId = blobId
    target.status = 'uploaded'
    target.error = ''
  } catch (caught) {
    if (inactive()) return
    if (caught instanceof DOMException && caught.name === 'AbortError') return
    const target = fileEntries.value.find((item) => item.id === entry.id)
    if (!target) return
    target.status = 'failed'
    target.error = formatIngestError(caught)
  }
}

function addFiles(files: File[]): void {
  if (files.length === 0) return
  formError.value = ''
  if (totalSourceCount.value + files.length > 20) {
    formError.value = '单次最多投递 20 份来源，请删减后再提交。'
    return
  }
  for (const file of files) {
    const entry: UploadEntry = {
      id: entryId(file),
      file,
      filename: file.name || '未命名文件',
      status: 'uploading',
      blobId: '',
      error: '',
    }
    fileEntries.value.push(entry)
    void uploadEntry(entry)
  }
}

function onFileInputChange(event: Event): void {
  const input = event.target as HTMLInputElement | null
  const files = Array.from(input?.files ?? [])
  addFiles(files)
  if (input) input.value = ''
}

function onDrop(event: DragEvent): void {
  if (submitting.value || activeTask.value) return
  const files = Array.from(event.dataTransfer?.files ?? [])
  addFiles(files)
}

function removeFile(id: string): void {
  fileEntries.value = fileEntries.value.filter((entry) => entry.id !== id)
  formError.value = ''
}

function validateBeforeSubmit(): string | null {
  if (uploadingCount.value > 0) return '文件仍在上传，请稍候再提交。'
  if (failedCount.value > 0) return '存在上传失败的文件，请移除后重试。'
  const urls = parsedUrls.value
  for (const url of urls) {
    if (!/^https?:\/\//i.test(url)) {
      return '外部链接必须以 http:// 或 https:// 开头。'
    }
  }
  const count = fileEntries.value.length + urls.length
  if (count < 1) return '请至少添加 1 份文档或外部链接。'
  if (count > 20) return '单次最多投递 20 份来源，请删减后再提交。'
  return null
}

async function handleSubmit(): Promise<void> {
  if (!canSubmit.value) return
  formError.value = ''
  const validation = validateBeforeSubmit()
  if (validation !== null) {
    formError.value = validation
    return
  }
  const sources: IngestSourceInput[] = [
    ...fileEntries.value.map((entry) => ({ blob_id: entry.blobId, filename: entry.filename })),
    ...parsedUrls.value.map((url) => ({ external_url: url })),
  ]
  const payload: SubmitOverlayIngestInput = {
    space_path: props.spacePath,
    mode: mode.value,
    sources,
  }
  const title = batchTitle.value.trim()
  if (title !== '') payload.batch_title = title

  stopPolling()
  abortActiveRequest()
  taskId.value = ''
  taskStatus.value = ''
  taskStage.value = ''
  taskError.value = ''
  taskOverlayId.value = ''
  resultLookupPending.value = false
  resultLookupAttempts = 0
  submitting.value = true
  try {
    const response = await resolvedIngestApi.value.submitOverlayIngest(payload)
    if (inactive()) return
    const id = cleanText(response?.task_id)
    if (id === '') {
      formError.value = '投递响应缺少 task_id，请稍后重试。'
      return
    }
    const responseStatus = normalizeIngestStatus(response?.status) || 'QUEUED'
    taskId.value = id
    taskStatus.value = responseStatus
    if (isIngestSuccessStatus(responseStatus)) {
      const overlayId = cleanText((response as IngestTaskStatus)?.overlay_id)
      if (overlayId !== '') {
        taskOverlayId.value = overlayId
        await handleSuccess(id, response as IngestTaskStatus)
      } else {
        resultLookupPending.value = true
        resultLookupAttempts = 0
        startPolling(id)
      }
    } else if (isTerminalIngestStatus(responseStatus)) {
      stopPolling()
    } else {
      startPolling(id)
    }
  } catch (caught) {
    if (inactive()) return
    if (caught instanceof DOMException && caught.name === 'AbortError') return
    formError.value = formatIngestError(caught)
  } finally {
    submitting.value = false
  }
}

async function cancelTask(): Promise<void> {
  const id = taskId.value
  if (id === '' || cancelling.value) return
  if (isTerminalIngestStatus(taskStatus.value)) return
  cancelling.value = true
  taskError.value = ''
  stopPolling()
  abortActiveRequest()
  try {
    const status = await resolvedIngestApi.value.cancelOverlayIngest(id)
    if (inactive()) return
    if (status && typeof status === 'object') {
      applyStatus(status)
    }
    const currentStatus = normalizeIngestStatus(taskStatus.value)
    if (isIngestSuccessStatus(currentStatus)) {
      const overlayId = cleanText(status?.overlay_id) || taskOverlayId.value
      if (overlayId !== '') {
        await handleSuccess(id, status)
      } else {
        resultLookupPending.value = true
        resultLookupAttempts = 0
        startPolling(id)
      }
      return
    }
    if (isTerminalIngestStatus(currentStatus)) {
      stopPolling()
      return
    }
    startPolling(id)
  } catch (caught) {
    if (inactive()) return
    if (caught instanceof DOMException && caught.name === 'AbortError') return
    taskError.value = formatIngestError(caught)
    if (!isTerminalIngestStatus(taskStatus.value)) {
      startPolling(id)
    }
  } finally {
    cancelling.value = false
  }
}

function openGraph(): void {
  const overlayId = taskOverlayId.value
  if (overlayId === '') return
  const spacePath = props.spacePath
  emit('open-graph', { spacePath, overlayId })
  if (router) {
    void router.push(
      `/graph?space=${encodeURIComponent(spacePath)}&overlay=${encodeURIComponent(overlayId)}`,
    )
  }
}

function close(): void {
  stopPolling()
  abortActiveRequest()
  emit('close')
}

watch(
  () => props.open,
  (next, prev) => {
    if (!next) {
      stopPolling()
      abortActiveRequest()
      return
    }
    if (prev === false) resetForm()
  },
)

watch(
  () => props.spacePath,
  () => {
    resetForm()
  },
)

onBeforeUnmount(() => {
  unmounted = true
  stopPolling()
  abortActiveRequest()
})
</script>

<template>
  <div
    v-if="open"
    class="ingest-modal-backdrop"
    data-testid="overlay-ingest-modal"
    role="dialog"
    aria-modal="true"
    aria-label="从文档/外链编译描图"
  >
    <section class="ingest-modal">
      <header class="ingest-modal__head">
        <div>
          <h2 class="ingest-modal__title">⬆ 从文档/外链编译描图</h2>
          <p class="ingest-modal__path">目标目录：<code>{{ spacePath }}</code></p>
        </div>
        <button
          type="button"
          class="ingest-btn ingest-btn--ghost"
          data-testid="overlay-ingest-close"
          aria-label="关闭导入弹窗"
          @click="close"
        >
          ✕
        </button>
      </header>

      <div class="ingest-field">
        <span class="ingest-label">编译粒度</span>
        <div class="ingest-mode-group" role="group" aria-label="编译粒度">
          <button
            type="button"
            class="ingest-mode-btn"
            :class="{ 'is-active': mode === 'SINGLE_DOC' }"
            data-testid="overlay-ingest-mode-single"
            :aria-pressed="mode === 'SINGLE_DOC'"
            @click="mode = 'SINGLE_DOC'"
          >
            单篇独立描图
          </button>
          <button
            type="button"
            class="ingest-mode-btn"
            :class="{ 'is-active': mode === 'TOPIC_BATCH' }"
            data-testid="overlay-ingest-mode-batch"
            :aria-pressed="mode === 'TOPIC_BATCH'"
            @click="mode = 'TOPIC_BATCH'"
          >
            专题批次合并为 1 张描图
          </button>
        </div>
      </div>

      <label class="ingest-field">
        <span class="ingest-label">专题批次标题（可选）</span>
        <input
          v-model="batchTitle"
          type="text"
          class="ingest-input"
          data-testid="overlay-ingest-batch-title"
          placeholder="例如：2026 Q4 半导体供应链专题"
          :disabled="submitting || activeTask"
        />
      </label>

      <div class="ingest-field">
        <span class="ingest-label">本地文档 / 音视频（多文件）</span>
        <div
          class="ingest-dropzone"
          data-testid="overlay-ingest-dropzone"
          @dragover.prevent
          @drop.prevent="onDrop"
        >
          <input
            ref="fileInputEl"
            type="file"
            multiple
            class="ingest-file-input"
            data-testid="overlay-ingest-file-input"
            :disabled="submitting || activeTask"
            @change="onFileInputChange"
          />
          <p class="ingest-dropzone__hint">拖拽文件到此处，或点击选择文件（单次最多 20 份）</p>
          <button
            type="button"
            class="ingest-btn"
            data-testid="overlay-ingest-pick-file"
            :disabled="submitting || activeTask"
            @click="fileInputEl?.click()"
          >
            选择文件
          </button>
        </div>
        <ul v-if="fileEntries.length > 0" class="ingest-file-list">
          <li
            v-for="entry in fileEntries"
            :key="entry.id"
            class="ingest-file-row"
            data-testid="overlay-ingest-file-row"
            :data-file-name="entry.filename"
          >
            <span class="ingest-file-row__name">{{ entry.filename }}</span>
            <span
              class="ingest-file-status"
              :class="`ingest-file-status--${entry.status}`"
              data-testid="overlay-ingest-file-status"
              :data-status="entry.status"
            >{{ fileStatusLabel(entry.status) }}</span>
            <code v-if="entry.blobId" class="ingest-file-row__blob" data-testid="overlay-ingest-file-blob-id">
              {{ entry.blobId }}
            </code>
            <span v-if="entry.error" class="ingest-file-row__error">{{ entry.error }}</span>
            <button
              type="button"
              class="ingest-btn ingest-btn--ghost ingest-btn--sm"
              data-testid="overlay-ingest-file-remove"
              :disabled="submitting || activeTask"
              @click="removeFile(entry.id)"
            >
              移除
            </button>
          </li>
        </ul>
      </div>

      <label class="ingest-field">
        <span class="ingest-label">外部链接（每行 1 条 https://...）</span>
        <textarea
          v-model="externalUrlsText"
          class="ingest-textarea"
          data-testid="overlay-ingest-urls"
          rows="3"
          placeholder="https://example.com/news"
          :disabled="submitting || activeTask"
        />
      </label>

      <div class="ingest-summary-row">
        <span
          class="ingest-source-count"
          :class="{ 'is-over': sourceCountExceeded }"
          data-testid="overlay-ingest-source-count"
        >{{ totalSourceCount }} / 20 份来源</span>
        <span v-if="uploadingCount > 0" class="ingest-muted">正在上传 {{ uploadingCount }} 份文件…</span>
      </div>

      <p v-if="displayError" class="ingest-error" data-testid="overlay-ingest-error" role="alert">
        {{ displayError }}
      </p>

      <div v-if="taskId" class="ingest-task" data-testid="overlay-ingest-task">
        <div class="ingest-task__row">
          <span>任务 ID：<code data-testid="overlay-ingest-task-id">{{ taskId }}</code></span>
          <strong
            data-testid="overlay-ingest-task-status"
            :data-status="taskStatus || 'QUEUED'"
          >{{ taskStatusLabel(taskStatus) }}</strong>
        </div>
        <div v-if="taskStage" class="ingest-muted">当前阶段：{{ taskStage }}</div>
        <p v-if="taskError" class="ingest-error" data-testid="overlay-ingest-task-error" role="alert">
          {{ taskError }}
        </p>
        <div class="ingest-task__actions">
          <button
            v-if="activeTask"
            type="button"
            class="ingest-btn ingest-btn--crimson"
            data-testid="overlay-ingest-cancel"
            :disabled="cancelling"
            @click="cancelTask"
          >
            {{ cancelling ? '取消中…' : '取消任务' }}
          </button>
          <span
            v-if="successStatus && resultLookupPending"
            class="ingest-muted"
            data-testid="overlay-ingest-result-lookup"
          >
            正在获取结果描图链接…
          </span>
          <span v-if="successStatus" class="ingest-success" data-testid="overlay-ingest-success">
            ✓ 知识编译完成
          </span>
          <button
            v-if="successStatus && taskOverlayId"
            type="button"
            class="ingest-btn ingest-btn--ice"
            data-testid="overlay-ingest-open-graph"
            @click="openGraph"
          >
            在图谱中叠影查看 →
          </button>
        </div>
      </div>

      <footer class="ingest-modal__foot">
        <button type="button" class="ingest-btn" data-testid="overlay-ingest-cancel-close" @click="close">
          关闭
        </button>
        <button
          type="button"
          class="ingest-btn ingest-btn--primary"
          data-testid="overlay-ingest-submit"
          :disabled="!canSubmit"
          @click="handleSubmit"
        >
          {{ submitting ? '投递中…' : '开始知识编译' }}
        </button>
      </footer>
    </section>
  </div>
</template>

<style scoped>
.ingest-modal-backdrop {
  position: fixed;
  inset: 0;
  z-index: 80;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 20px;
  background: rgba(5, 10, 18, 0.74);
}

.ingest-modal {
  width: min(720px, 100%);
  max-height: calc(100vh - 40px);
  overflow: auto;
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 16px 18px;
  background: #1B2638;
  border: 1px solid #4D7396;
  border-radius: 0;
  color: #C2CCD9;
  font-family: var(--erya-font-body, 'IBM Plex Sans', 'Noto Sans SC', sans-serif);
  font-size: 12.5px;
  box-shadow: 0 18px 48px rgba(0, 0, 0, 0.5);
}

.ingest-modal__head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  padding-bottom: 10px;
  border-bottom: 1px solid #2F3F57;
}

.ingest-modal__title {
  margin: 0;
  font-size: 16px;
  color: #DCE5F0;
}

.ingest-modal__path {
  margin: 4px 0 0;
  color: #8C9BAE;
  font-size: 11.5px;
}

.ingest-modal__path code {
  color: #8DB4D6;
  font-family: var(--erya-font-mono, monospace);
}

.ingest-field {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.ingest-label {
  color: #8C9BAE;
  font-size: 11.5px;
  font-weight: 600;
}

.ingest-mode-group {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.ingest-mode-btn,
.ingest-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-height: 28px;
  padding: 0 10px;
  background: #151E2C;
  border: 1px solid #2F3F57;
  border-radius: 0;
  color: #C2CCD9;
  font-family: inherit;
  font-size: 11.5px;
  font-weight: 600;
  cursor: pointer;
  white-space: nowrap;
}

.ingest-mode-btn:hover:not(:disabled),
.ingest-btn:hover:not(:disabled) {
  border-color: #8DB4D6;
  color: #DCE5F0;
}

.ingest-mode-btn.is-active {
  background: rgba(77, 115, 150, 0.22);
  border-color: #8DB4D6;
  color: #F1F6FB;
}

.ingest-btn:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}

.ingest-btn--sm {
  min-height: 24px;
  padding: 0 7px;
  font-size: 11px;
}

.ingest-btn--primary {
  background: #4D7396;
  border-color: #8DB4D6;
  color: #F1F6FB;
  font-weight: 700;
}

.ingest-btn--ice {
  background: rgba(77, 115, 150, 0.18);
  border-color: #8DB4D6;
  color: #8DB4D6;
  font-weight: 700;
}

.ingest-btn--crimson {
  background: rgba(158, 62, 66, 0.14);
  border-color: #9E3E42;
  color: #DF7B7E;
}

.ingest-btn--ghost {
  background: transparent;
}

.ingest-input,
.ingest-textarea {
  width: 100%;
  box-sizing: border-box;
  padding: 7px 9px;
  background: #121A26;
  border: 1px solid #2F3F57;
  border-radius: 0;
  color: #DCE5F0;
  font-family: inherit;
  font-size: 12px;
}

.ingest-textarea {
  resize: vertical;
  min-height: 68px;
}

.ingest-dropzone {
  position: relative;
  padding: 14px 12px;
  background: #121A26;
  border: 1px dashed #4D7396;
  border-radius: 0;
  text-align: center;
}

.ingest-file-input {
  max-width: 100%;
  color: #8C9BAE;
  font-size: 11.5px;
}

.ingest-dropzone__hint {
  margin: 6px 0 0;
  color: #8C9BAE;
  font-size: 11px;
}

.ingest-file-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.ingest-file-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 7px;
  padding: 6px 8px;
  background: #151E2C;
  border: 1px solid #2F3F57;
}

.ingest-file-row__name {
  color: #DCE5F0;
  font-weight: 600;
  word-break: break-all;
}

.ingest-file-status {
  padding: 1px 5px;
  border: 1px solid #2F3F57;
  font-size: 10.5px;
  text-transform: uppercase;
}

.ingest-file-status--uploading { color: #DFB564; border-color: #DFB564; }
.ingest-file-status--uploaded { color: #7EC4A7; border-color: #7EC4A7; }
.ingest-file-status--failed { color: #DF7B7E; border-color: #9E3E42; }

.ingest-file-row__blob {
  color: #8DB4D6;
  font-family: var(--erya-font-mono, monospace);
  font-size: 10.5px;
}

.ingest-file-row__error {
  color: #E4B6B8;
  font-size: 11px;
}

.ingest-summary-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  font-size: 11.5px;
  color: #8C9BAE;
}

.ingest-source-count.is-over {
  color: #DF7B7E;
  font-weight: 700;
}

.ingest-error {
  margin: 0;
  color: #E4B6B8;
  font-size: 12px;
}

.ingest-muted {
  color: #8C9BAE;
  font-size: 11.5px;
}

.ingest-success {
  color: #A9D3C3;
  font-size: 12px;
  font-weight: 600;
}

.ingest-task {
  display: flex;
  flex-direction: column;
  gap: 7px;
  padding: 9px 10px;
  background: #121A26;
  border: 1px solid #2F3F57;
}

.ingest-task__row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}

.ingest-task__row code {
  color: #8DB4D6;
  font-family: var(--erya-font-mono, monospace);
}

.ingest-task__actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  flex-wrap: wrap;
  gap: 8px;
}

.ingest-modal__foot {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  padding-top: 10px;
  border-top: 1px solid #2F3F57;
}
</style>
