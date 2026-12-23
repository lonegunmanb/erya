<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useRouter, type RouteLocationRaw } from 'vue-router'
import { ApiError, EryaApiClient } from '../api/client'
import { activeCredentials } from '../api/session'
import type { SearchApi, SearchHit } from '../api/types'
import ShapeIcon from './ShapeIcon.vue'
import type { ShapeName } from './shapes'

const props = withDefaults(
  defineProps<{
    open: boolean
    client?: SearchApi
    debounceMs?: number
    sessionGeneration?: number
  }>(),
  {
    debounceMs: 0,
    sessionGeneration: 0,
  },
)

const emit = defineEmits<{
  (e: 'close'): void
}>()

const router = useRouter()
const defaultClient = new EryaApiClient({ getCredentials: activeCredentials })
const searchClient = computed<SearchApi>(() => props.client ?? defaultClient)

const query = ref('')
const hits = ref<SearchHit[]>([])
const selectedIndex = ref(0)
const loading = ref(false)
const errorMessage = ref('')
const hasSearched = ref(false)
const resultsQuery = ref('')
const composing = ref(false)
const inputRef = ref<HTMLInputElement | null>(null)

let abortController: AbortController | null = null
let requestSeq = 0
let debounceTimer: ReturnType<typeof setTimeout> | null = null

const KIND_LABELS: Record<string, string> = {
  ENTITY: '实体',
  TERM: '词条',
  OBSERVATION: '原始依据',
  REVISION: '修订',
}

function kindLabel(kind: string): string {
  return KIND_LABELS[kind] ?? '记录'
}

function shapeForKind(kind: string): ShapeName {
  switch (kind) {
    case 'TERM':
      return 'term'
    case 'OBSERVATION':
      return 'observation'
    case 'REVISION':
      return 'claim'
    default:
      return 'entity'
  }
}

function searchErrorMessage(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.status === 401 || error.status === 403) {
      return '当前身份无权检索，或只读会话已失效'
    }
    if (error.status === 503) {
      return '检索服务暂不可用，请稍后重试'
    }
    return error.message || '检索失败'
  }
  return '无法连接 erya 服务，检索失败'
}

async function runSearch(raw: string): Promise<void> {
  const text = raw.trim()
  abortController?.abort()
  abortController = null
  const seq = ++requestSeq
  if (text === '') {
    hits.value = []
    selectedIndex.value = -1
    resultsQuery.value = ''
    loading.value = false
    errorMessage.value = ''
    hasSearched.value = false
    return
  }
  hits.value = []
  selectedIndex.value = -1
  resultsQuery.value = ''
  loading.value = true
  errorMessage.value = ''
  hasSearched.value = true
  const controller = new AbortController()
  abortController = controller
  try {
    const response = await searchClient.value.search(
      { query: text, limit: 20 },
      { signal: controller.signal },
    )
    if (seq !== requestSeq || !props.open) {
      return
    }
    hits.value = Array.isArray(response.hits) ? response.hits : []
    resultsQuery.value = text
    selectedIndex.value = hits.value.length > 0 ? 0 : -1
  } catch (error) {
    if (seq !== requestSeq || !props.open) {
      return
    }
    if (error instanceof DOMException && error.name === 'AbortError') {
      return
    }
    hits.value = []
    selectedIndex.value = -1
    resultsQuery.value = ''
    errorMessage.value = searchErrorMessage(error)
  } finally {
    if (seq === requestSeq) {
      loading.value = false
    }
  }
}

watch(
  () => props.sessionGeneration,
  () => {
    requestSeq += 1
    abortController?.abort()
    abortController = null
    if (debounceTimer !== null) {
      clearTimeout(debounceTimer)
      debounceTimer = null
    }
    query.value = ''
    hits.value = []
    selectedIndex.value = -1
    resultsQuery.value = ''
    loading.value = false
    errorMessage.value = ''
    hasSearched.value = false
    composing.value = false
  },
)

watch(
  () => props.open,
  async (isOpen) => {
    if (isOpen) {
      query.value = ''
      hits.value = []
      selectedIndex.value = -1
      resultsQuery.value = ''
      loading.value = false
      errorMessage.value = ''
      composing.value = false
      hasSearched.value = false
      requestSeq += 1
      abortController?.abort()
      abortController = null
      await nextTick()
      inputRef.value?.focus()
    } else {
      requestSeq += 1
      abortController?.abort()
      abortController = null
      loading.value = false
      composing.value = false
      if (debounceTimer !== null) {
        clearTimeout(debounceTimer)
        debounceTimer = null
      }
    }
  },
  { immediate: true },
)

watch(query, (value) => {
  if (!props.open) {
    return
  }
  if (debounceTimer !== null) {
    clearTimeout(debounceTimer)
    debounceTimer = null
  }
  abortController?.abort()
  abortController = null
  requestSeq += 1
  hits.value = []
  selectedIndex.value = -1
  resultsQuery.value = ''
  errorMessage.value = ''
  const text = value.trim()
  hasSearched.value = text !== ''
  loading.value = text !== ''
  if (text === '') {
    return
  }
  if (props.debounceMs > 0) {
    debounceTimer = setTimeout(() => {
      debounceTimer = null
      void runSearch(value)
    }, props.debounceMs)
    return
  }
  void runSearch(value)
})

function moveSelection(delta: number): void {
  if (loading.value || hits.value.length === 0) {
    return
  }
  if (selectedIndex.value < 0) {
    selectedIndex.value = 0
    return
  }
  selectedIndex.value = (selectedIndex.value + delta + hits.value.length) % hits.value.length
}

function destinationForHit(hit: SearchHit): RouteLocationRaw {
  const entityId = typeof hit.entity_id === 'string' ? hit.entity_id.trim() : ''
  const docId = typeof hit.doc_id === 'string' ? hit.doc_id.trim() : ''
  const kind = typeof hit.kind === 'string' ? hit.kind.trim() : ''
  if (kind === 'ENTITY' || kind === '') {
    const target = entityId || docId
    if (target !== '') {
      return `/wiki/${encodeURIComponent(target)}`
    }
    return { path: '/wiki', query: { kind: 'ENTITY' } }
  }
  if (entityId !== '') {
    return `/wiki/${encodeURIComponent(entityId)}`
  }
  const revId =
    hit.rev_id === null || hit.rev_id === undefined ? '' : String(hit.rev_id).trim()
  const reference = kind === 'REVISION' && revId !== '' ? revId : docId
  const query: Record<string, string> = { kind }
  if (reference !== '') {
    query.ref = reference
  }
  if (kind === 'REVISION' && docId !== '') {
    query.doc = docId
  }
  return { path: '/wiki', query }
}

function canSelectResults(): boolean {
  if (!props.open || loading.value || !hasSearched.value) {
    return false
  }
  return resultsQuery.value !== '' && resultsQuery.value === query.value.trim()
}

async function selectHit(hit: SearchHit): Promise<void> {
  if (!canSelectResults()) {
    return
  }
  emit('close')
  await router.push(destinationForHit(hit))
}

function selectCurrent(): void {
  if (!canSelectResults()) {
    return
  }
  const hit = hits.value[selectedIndex.value]
  if (!hit) {
    return
  }
  void selectHit(hit)
}

function onCompositionStart(): void {
  composing.value = true
}

function onCompositionEnd(): void {
  composing.value = false
}

function onKeydown(event: KeyboardEvent): void {
  if (composing.value || event.isComposing || event.keyCode === 229) {
    return
  }
  switch (event.key) {
    case 'Escape':
      event.preventDefault()
      emit('close')
      break
    case 'ArrowDown':
      event.preventDefault()
      moveSelection(1)
      break
    case 'ArrowUp':
      event.preventDefault()
      moveSelection(-1)
      break
    case 'Enter':
      event.preventDefault()
      selectCurrent()
      break
    default:
      break
  }
}

onBeforeUnmount(() => {
  if (debounceTimer !== null) {
    clearTimeout(debounceTimer)
    debounceTimer = null
  }
  abortController?.abort()
  abortController = null
  requestSeq += 1
})
</script>

<template>
  <div v-if="open" class="command-modal-backdrop" @click.self="emit('close')">
    <section
      class="command-modal erya-reticle"
      role="dialog"
      aria-modal="true"
      aria-label="全局检索"
      @keydown="onKeydown"
    >
      <header class="command-modal__header">
        <span class="command-modal__label">全局检索</span>
        <span class="command-modal__hint">⌘K / Ctrl+K</span>
        <button
          type="button"
          class="command-modal__close"
          aria-label="关闭检索"
          @click="emit('close')"
        >
          Esc
        </button>
      </header>

      <div class="command-modal__input-row">
        <ShapeIcon shape="claim" :size="14" />
        <input
          ref="inputRef"
          v-model="query"
          class="command-modal__input"
          type="search"
          placeholder="检索实体、词条、原始依据或修订…"
          aria-label="检索关键词"
          autocomplete="off"
          spellcheck="false"
          @compositionstart="onCompositionStart"
          @compositionend="onCompositionEnd"
        />
        <span v-if="loading" class="command-modal__loading" role="status">检索中…</span>
      </div>

      <div class="command-modal__body" role="listbox" aria-label="检索结果">
        <p v-if="errorMessage" class="command-modal__alert" role="alert">{{ errorMessage }}</p>
        <p v-else-if="!hasSearched" class="command-modal__empty">
          输入关键词检索；结果按当前身份权限实时裁剪。
        </p>
        <p v-else-if="loading && hits.length === 0" class="command-modal__empty">正在检索…</p>
        <p v-else-if="hits.length === 0" class="command-modal__empty">
          未找到匹配结果，或当前身份无权查看。
        </p>
        <ul v-else class="command-modal__results">
          <li
            v-for="(hit, index) in hits"
            :key="`${hit.doc_id}:${hit.rev_id ?? ''}:${index}`"
            class="command-result"
            :class="{ 'is-selected': index === selectedIndex }"
            role="option"
            :aria-selected="index === selectedIndex"
            @mouseenter="selectedIndex = index"
            @click="selectHit(hit)"
          >
            <ShapeIcon :shape="shapeForKind(hit.kind)" :size="14" class="command-result__icon" />
            <div class="command-result__content">
              <div class="command-result__title">{{ hit.title }}</div>
              <div class="command-result__snippet">{{ hit.snippet }}</div>
              <div class="command-result__meta">
                <span>{{ kindLabel(hit.kind) }}</span>
                <span class="tabular">{{ hit.space_path }}</span>
              </div>
            </div>
          </li>
        </ul>
      </div>

      <footer class="command-modal__footer">
        <span>↑ ↓ 选择</span>
        <span>Enter 打开</span>
        <span>Esc 关闭</span>
      </footer>
    </section>
  </div>
</template>

<style scoped>
.command-modal-backdrop {
  position: fixed;
  inset: 0;
  z-index: 60;
  display: flex;
  justify-content: center;
  align-items: flex-start;
  padding: 68px 16px 24px;
  background: rgba(15, 23, 34, 0.76);
}

.command-modal {
  display: flex;
  flex-direction: column;
  width: min(680px, 100%);
  max-height: calc(100vh - 108px);
  background-color: var(--erya-bg-elevated);
  box-shadow: 0 20px 48px rgba(0, 0, 0, 0.45);
  animation: erya-panel-enter 140ms ease-out;
}

.command-modal__header {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 14px;
  border-bottom: 1px solid var(--erya-border-subtle);
}

.command-modal__label {
  font-family: var(--erya-font-display);
  font-size: 15px;
  font-weight: 700;
  letter-spacing: 0.03em;
  color: var(--erya-text-primary);
}

.command-modal__hint {
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 600;
  letter-spacing: 0.05em;
}

.command-modal__close {
  margin-left: auto;
  height: 24px;
  padding: 0 8px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  color: var(--erya-text-secondary);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 700;
  letter-spacing: 0.05em;
}

.command-modal__close:hover {
  border-color: var(--erya-border-strong);
  color: var(--erya-text-primary);
}

.command-modal__input-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 14px;
  border-bottom: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  color: var(--erya-text-secondary);
}

.command-modal__input {
  flex: 1 1 auto;
  min-width: 0;
  height: 30px;
  border: 0;
  background: transparent;
  color: var(--erya-text-primary);
  font-family: var(--erya-font-body);
  font-size: 14px;
  font-weight: 500;
  outline: none;
}

.command-modal__input::placeholder {
  color: var(--erya-text-muted);
}

.command-modal__input::-webkit-search-cancel-button {
  filter: invert(0.7);
}

.command-modal__loading {
  flex: 0 0 auto;
  color: var(--erya-signal-amber);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 600;
  letter-spacing: 0.05em;
}

.command-modal__body {
  flex: 1 1 auto;
  min-height: 84px;
  max-height: 380px;
  overflow-y: auto;
  padding: 8px;
}

.command-modal__empty {
  margin: 0;
  padding: 18px 10px;
  color: var(--erya-text-secondary);
  font-size: 13px;
  text-align: center;
}

.command-modal__alert {
  margin: 4px;
  padding: 10px 12px;
  border-left: 2px solid var(--erya-signal-crimson);
  background: var(--erya-signal-crimson-tint);
  color: var(--erya-text-primary);
  font-size: 13px;
}

.command-modal__results {
  display: flex;
  flex-direction: column;
  gap: 2px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.command-result {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 9px 10px;
  border-left: 2px solid transparent;
  color: var(--erya-text-secondary);
  cursor: pointer;
}

.command-result:hover {
  background: rgba(77, 115, 150, 0.06);
}

.command-result.is-selected {
  border-left-color: var(--erya-signal-ice);
  background: var(--erya-signal-ice-tint);
}

.command-result__icon {
  margin-top: 2px;
  color: var(--erya-signal-ice);
}

.command-result__content {
  min-width: 0;
  flex: 1 1 auto;
}

.command-result__title {
  color: var(--erya-text-primary);
  font-size: 14px;
  font-weight: 600;
  line-height: 1.4;
  overflow-wrap: anywhere;
}

.command-result__snippet {
  margin-top: 2px;
  color: var(--erya-text-secondary);
  font-size: 12px;
  line-height: 1.5;
  overflow-wrap: anywhere;
}

.command-result__meta {
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
  margin-top: 4px;
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 500;
}

.command-modal__footer {
  display: flex;
  justify-content: flex-end;
  gap: 14px;
  padding: 7px 14px;
  border-top: 1px solid var(--erya-border-subtle);
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 600;
  letter-spacing: 0.05em;
}
</style>
