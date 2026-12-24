<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { blobStreamPath } from '../../api/wiki'
import type {
  CatalogResp,
  PackageImport,
  WikiApi,
  WikiObservation,
} from '../../api/wiki'
import type { SearchHit } from '../../api/types'
import {
  canSpaceReferenceObject,
  formatMention,
  formatRelation,
  importAliasMap,
  importSpacePaths,
  predicateMatchesEntities,
  predicatesFromQueryResponse,
  type PredicateOption,
} from './editor'

const props = withDefaults(
  defineProps<{
    api?: WikiApi
    keyword?: string
    spacePath: string
    imports?: PackageImport[]
    existingObservations?: Record<string, WikiObservation>
    currentEntityId?: string
    initialMode?: 'mention' | 'relation'
    anchor?: { top: number; left: number } | null
    editTargetId?: string
    editTargetName?: string
    editPredicate?: string
    editDirection?: '->' | '<-'
    editPhrase?: string
    editNegative?: boolean
    editObservationId?: string
  }>(),
  {
    keyword: '',
    imports: undefined,
    existingObservations: () => ({}),
    currentEntityId: '',
    initialMode: 'mention',
    anchor: null,
    editTargetId: '',
    editTargetName: '',
    editPredicate: '',
    editDirection: '->',
    editPhrase: '',
    editNegative: false,
    editObservationId: '',
  },
)

const emit = defineEmits<{
  (
    e: 'insert',
    markdown: string,
    meta?: {
      entityId?: string
      title?: string
      relation?: {
        predicate: string
        direction: '->' | '<-'
        targetId: string
        observationId?: string
        phrase?: string
        negative?: boolean
      }
    },
  ): void
  (e: 'close'): void
}>()

const query = ref(props.keyword.trim())
const loading = ref(false)
const errorMessage = ref('')
const hits = ref<SearchHit[]>([])
const selectedHit = ref<SearchHit | null>(
  props.editTargetId
    ? ({
        doc_id: props.editTargetId,
        entity_id: props.editTargetId,
        title: props.editTargetName || props.editTargetId,
        snippet: '',
        space_path: props.spacePath,
      } as SearchHit)
    : null,
)
const mode = ref<'mention' | 'relation'>(props.initialMode)
const searched = ref(false)
let searchSeq = 0

const searchInput = ref<HTMLInputElement | null>(null)
const rootRef = ref<HTMLElement | null>(null)
const popoverSize = ref({ width: 0, height: 0 })
const viewportSize = ref({
  width: typeof window !== 'undefined' ? window.innerWidth : 0,
  height: typeof window !== 'undefined' ? window.innerHeight : 0,
})
let popoverResizeObserver: ResizeObserver | null = null

function syncViewportSize(): void {
  if (typeof window === 'undefined') {
    return
  }
  viewportSize.value = { width: window.innerWidth, height: window.innerHeight }
}

watch(
  () => props.keyword,
  (next) => {
    query.value = (next ?? '').trim()
  },
)

watch(
  () => props.initialMode,
  (next) => {
    if (next) {
      mode.value = next
    }
  },
)

const anchorStyle = computed(() => {
  if (!props.anchor) {
    return {}
  }
  let top = props.anchor.top
  let left = props.anchor.left
  const margin = 8
  const viewportWidth =
    viewportSize.value.width ||
    (typeof window !== 'undefined' ? window.innerWidth : 0)
  const viewportHeight =
    viewportSize.value.height ||
    (typeof window !== 'undefined' ? window.innerHeight : 0)
  const maxHeight = Math.max(160, viewportHeight - margin * 2)
  const renderedHeight = Math.min(popoverSize.value.height || 0, maxHeight)
  if (viewportWidth > 0) {
    const maxLeft = Math.max(margin, viewportWidth - popoverSize.value.width - margin)
    left = Math.min(Math.max(margin, left), maxLeft)
  }
  if (viewportHeight > 0) {
    const maxTop = Math.max(margin, viewportHeight - renderedHeight - margin)
    top = Math.min(Math.max(margin, top), maxTop)
  }
  return {
    position: 'fixed' as const,
    top: `${top}px`,
    left: `${left}px`,
    maxHeight: `${maxHeight}px`,
    display: 'flex',
    flexDirection: 'column' as const,
    overflow: 'hidden',
  }
})

const groupedHits = computed(() => {
  const buckets = new Map<string, SearchHit[]>()
  for (const hit of hits.value) {
    const directory = (hit.space_path ?? '').trim() || '未知目录'
    const list = buckets.get(directory) ?? []
    list.push(hit)
    buckets.set(directory, list)
  }
  return Array.from(buckets.entries())
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([path, groupHits]) => ({
      path,
      label: path,
      hits: groupHits,
    }))
})

function hitEntityId(hit: SearchHit): string {
  if (hit.entity_id && hit.entity_id.trim() !== '') {
    return hit.entity_id.trim()
  }
  return hit.doc_id
}

async function runSearch(): Promise<void> {
  const keyword = query.value.trim()
  if (keyword === '') {
    errorMessage.value = '请输入要检索的对象关键词'
    hits.value = []
    searched.value = true
    return
  }
  const api = props.api
  if (!api?.search) {
    errorMessage.value = '当前环境暂不支持对象检索'
    hits.value = []
    searched.value = true
    return
  }
  const seq = ++searchSeq
  loading.value = true
  errorMessage.value = ''
  searched.value = true
  try {
    const resp = await api.search({
      query: keyword,
      kinds: ['ENTITY'],
      limit: 20,
    })
    if (seq !== searchSeq) {
      return
    }
    hits.value = Array.isArray(resp?.hits) ? resp.hits : []
    selectedHit.value = null
  } catch (error) {
    if (seq !== searchSeq) {
      return
    }
    hits.value = []
    errorMessage.value =
      error instanceof Error && error.message
        ? `检索失败：${error.message}`
        : '检索失败，请稍后重试'
  } finally {
    if (seq === searchSeq) {
      loading.value = false
    }
  }
}

onMounted(async () => {
  await nextTick()
  syncViewportSize()
  measurePopover()
  if (typeof window !== 'undefined') {
    window.addEventListener('resize', handleViewportResize)
  }
  if (typeof ResizeObserver !== 'undefined' && rootRef.value) {
    popoverResizeObserver = new ResizeObserver(() => measurePopover())
    popoverResizeObserver.observe(rootRef.value)
  }
  searchInput.value?.focus()
  if (query.value !== '' && !props.editTargetId) {
    void runSearch()
  }
})

onBeforeUnmount(() => {
  if (typeof window !== 'undefined') {
    window.removeEventListener('resize', handleViewportResize)
  }
  popoverResizeObserver?.disconnect()
  popoverResizeObserver = null
})

function handleViewportResize(): void {
  syncViewportSize()
  measurePopover()
}

function measurePopover(): void {
  const el = rootRef.value
  if (!el) {
    return
  }
  const rect = typeof el.getBoundingClientRect === 'function' ? el.getBoundingClientRect() : null
  const width = rect && rect.width ? rect.width : el.offsetWidth || 0
  const height = rect && rect.height ? rect.height : el.offsetHeight || 0
  if (width !== popoverSize.value.width || height !== popoverSize.value.height) {
    popoverSize.value = { width, height }
  }
}

function chooseHit(hit: SearchHit): void {
  selectedHit.value = hit
}

const predicates = ref<PredicateOption[]>([])
const predicatesLoaded = ref(false)
const predicatesLoading = ref(false)
const predicatesError = ref('')
let predicatesPromise: Promise<void> | null = null

let catalogSpaces: Record<string, any> = {}
let catalogLoaded = false

async function loadCatalogSafe(): Promise<void> {
  if (catalogLoaded) {
    return
  }
  const api = props.api
  if (!api?.getCatalog) {
    catalogLoaded = true
    return
  }
  try {
    const catalog: CatalogResp = await api.getCatalog()
    catalogSpaces = catalog.catalog?.spaces ?? {}
  } catch {
    catalogSpaces = {}
  } finally {
    catalogLoaded = true
  }
}

function spaceNode(path: string): Record<string, any> | undefined {
  return (
    catalogSpaces[path] ??
    Object.values(catalogSpaces).find((item: any) => item?.path === path)
  )
}

async function fetchImportsFromCatalog(): Promise<PackageImport[]> {
  if (props.imports !== undefined && props.imports.length > 0) {
    return props.imports
  }
  await loadCatalogSafe()
  const node = spaceNode(props.spacePath)
  if (Array.isArray(node?.imports)) {
    return node.imports as PackageImport[]
  }
  return props.imports ?? []
}

async function loadPredicates(): Promise<void> {
  if (predicatesLoaded.value) {
    return
  }
  if (predicatesPromise) {
    return predicatesPromise
  }
  const api = props.api
  if (!api?.querySpace) {
    predicatesLoaded.value = true
    return
  }
  predicatesPromise = (async () => {
    predicatesLoading.value = true
    predicatesError.value = ''
    try {
      await loadCatalogSafe()
      const imports = await fetchImportsFromCatalog()
      const paths = importSpacePaths(props.spacePath, imports)
      const importByPath = new Map<string, PackageImport>()
      for (const imp of imports) {
        if (imp?.space_path) {
          importByPath.set(imp.space_path, imp)
        }
      }
      const collected: PredicateOption[] = []
      const seenPredicate = new Set<string>()
      for (const path of paths) {
        try {
          const isSelf = path === props.spacePath
          const node = spaceNode(path)
          // Imported packages must be known, readable and live in the caller's
          // permission-filtered catalog; absent/archived imports are ignored.
          if (!isSelf && (!node || node.archived === true)) {
            continue
          }
          const resp = await api.querySpace({ space_path: path, kind: 'RAW_STATE' })
          const aliasMap = isSelf ? {} : importAliasMap(importByPath.get(path))
          const packageVisibility = node?.package_visibility
          const options = predicatesFromQueryResponse(path, resp, {
            aliasMap,
            canReference: (raw) => {
              if (isSelf) {
                return true
              }
              // Production MergeImportedOntologies passes the stored term
              // visibility directly; an empty/omitted value means INTERNAL.
              const termVisibility =
                typeof raw.visibility === 'string' && raw.visibility.trim() !== ''
                  ? raw.visibility
                  : 'INTERNAL'
              return canSpaceReferenceObject(
                props.spacePath,
                path,
                packageVisibility,
                termVisibility,
              )
            },
          })
          for (const option of options) {
            if (seenPredicate.has(option.name)) {
              continue
            }
            seenPredicate.add(option.name)
            collected.push(option)
          }
        } catch {
          // One inaccessible imported package must not leak or break the dictionary.
        }
      }
      collected.sort(
        (a, b) => a.name.localeCompare(b.name) || a.definitionSpace.localeCompare(b.definitionSpace),
      )
      predicates.value = collected
      predicatesLoaded.value = true
      if (collected.length === 0) {
        predicatesError.value = '本目录及显式引入的 Ontology 包内暂无可用关系定义'
      }
    } finally {
      predicatesLoading.value = false
      predicatesPromise = null
    }
  })()
  return predicatesPromise
}

watch(
  mode,
  (next) => {
    if (next === 'relation') {
      void loadPredicates()
    }
  },
  { immediate: true },
)

const predicate = ref(props.editPredicate ?? '')
const direction = ref<'->' | '<-'>(props.editDirection === '<-' ? '<-' : '->')
const phrase = ref(props.editPhrase ?? '')
const negative = ref(props.editNegative === true)
const selectedObsId = ref(props.editObservationId ?? '')
const uploadedBlobId = ref('')
const uploadedTitle = ref('')
const uploadBusy = ref(false)
const uploadError = ref('')
const externalUrl = ref('')

const observationEntries = computed(() =>
  Object.entries(props.existingObservations ?? {}).map(([id, obs]) => ({
    id,
    label: `${obs.title || id}${obs.media_category ? ` · ${obs.media_category}` : ''}`,
  })),
)

const evidenceId = computed(() => selectedObsId.value)

const availablePredicates = computed(() => {
  if (!selectedHit.value) {
    return predicates.value
  }
  const targetId = hitEntityId(selectedHit.value)
  const selfId = props.currentEntityId.trim()
  const filtered = !selfId
    ? predicates.value
    : predicates.value.filter((option) =>
        predicateMatchesEntities(option, selfId, targetId, direction.value),
      )
  const initialDirection = props.editDirection === '<-' ? '<-' : '->'
  const originalTarget = props.editTargetId.trim()
  // Preserve the original relation's predicate only while the original target
  // and direction are unchanged; once a different entity is chosen, only
  // predicates compatible with the actual selection remain available.
  if (
    originalTarget !== '' &&
    targetId === originalTarget &&
    props.editPredicate &&
    direction.value === initialDirection &&
    !filtered.some((item) => item.name === props.editPredicate)
  ) {
    const existing = predicates.value.find((item) => item.name === props.editPredicate)
    if (existing) {
      return [existing, ...filtered]
    }
  }
  return filtered
})

const editingLegacyPredicateUnavailable = computed(() => {
  if (!props.editTargetId || !props.editPredicate || !selectedHit.value) {
    return false
  }
  return !availablePredicates.value.some((item) => item.name === props.editPredicate)
})

function currentPredicate(): string {
  return typeof predicate.value === 'string' ? predicate.value : ''
}

watch([selectedHit, direction], () => {
  if (props.editTargetId.trim() === '') {
    return
  }
  const targetId = selectedHit.value ? hitEntityId(selectedHit.value) : ''
  const originalDirection = props.editDirection === '<-' ? '<-' : '->'
  if (targetId !== props.editTargetId.trim() || direction.value !== originalDirection) {
    selectedObsId.value = ''
  }
})

watch([availablePredicates, direction, selectedHit], () => {
  const current = currentPredicate()
  if (
    current.trim() !== '' &&
    !availablePredicates.value.some((item) => item.name === current)
  ) {
    predicate.value = ''
  } else if (typeof predicate.value !== 'string') {
    predicate.value = ''
  }
})

const canInsertMention = computed(
  () => selectedHit.value !== null && hitEntityId(selectedHit.value).trim() !== '',
)

const canInsertRelation = computed(
  () =>
    selectedHit.value !== null &&
    currentPredicate().trim() !== '' &&
    hitEntityId(selectedHit.value).trim() !== '',
)

function escapeMarkdownLabel(raw: string): string {
  return raw.replace(/([\\\[\]])/g, '\\$1').replace(/\r?\n/g, ' ')
}

function escapeMarkdownDestination(raw: string): string {
  const trimmed = raw.trim()
  if (trimmed === '') {
    return ''
  }
  return trimmed
    .replace(/ /g, '%20')
    .replace(/\(/g, '%28')
    .replace(/\)/g, '%29')
    .replace(/</g, '%3C')
    .replace(/>/g, '%3E')
}

function markdownLink(label: string, destination: string): string {
  const dest = escapeMarkdownDestination(destination)
  if (dest === '') {
    return ''
  }
  return `[${escapeMarkdownLabel(label || '附件')}](${dest})`
}

function buildRelationMarkdown(): string {
  if (!selectedHit.value || currentPredicate().trim() === '') {
    return ''
  }
  let markdown = formatRelation({
    predicate: currentPredicate(),
    targetId: hitEntityId(selectedHit.value),
    direction: direction.value,
    observationId: selectedObsId.value || undefined,
    phrase: phrase.value || undefined,
    negative: negative.value,
  })
  if (uploadedBlobId.value) {
    const link = markdownLink(
      uploadedTitle.value || '附件',
      blobStreamPath(uploadedBlobId.value),
    )
    if (link !== '') {
      markdown += ` ${link}`
    }
  } else {
    const url = externalUrl.value.trim()
    if (url !== '' && selectedObsId.value === '') {
      const link = markdownLink('原始依据', url)
      if (link !== '') {
        markdown += ` ${link}`
      }
    }
  }
  return markdown
}

const relationPreview = computed(() => buildRelationMarkdown())

const directionLabel = computed(() =>
  direction.value === '->' ? '当前词条 → 选中对象' : '选中对象 → 当前词条',
)

function swapDirection(): void {
  direction.value = direction.value === '->' ? '<-' : '->'
}

async function onEvidenceFile(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement | null
  const file = input?.files?.[0]
  uploadError.value = ''
  if (!file) {
    return
  }
  const api = props.api
  if (!api?.uploadBlob) {
    uploadError.value = '当前环境暂不支持上传依据文件'
    return
  }
  uploadBusy.value = true
  try {
    const meta = await api.uploadBlob(file, {
      spacePath: props.spacePath,
      title: file.name,
      filename: file.name,
    })
    uploadedBlobId.value = meta.blob_id
    uploadedTitle.value = meta.title || meta.filename || file.name
    selectedObsId.value = ''
  } catch (error) {
    uploadError.value =
      error instanceof Error && error.message
        ? `上传失败：${error.message}`
        : '上传失败，请稍后重试'
  } finally {
    uploadBusy.value = false
  }
}

function clearUploaded(): void {
  uploadedBlobId.value = ''
  uploadedTitle.value = ''
  uploadError.value = ''
}

function insertMention(): void {
  if (!canInsertMention.value || !selectedHit.value) {
    return
  }
  const entityId = hitEntityId(selectedHit.value)
  emit('insert', formatMention(entityId), {
    entityId,
    title: selectedHit.value.title || entityId,
  })
}

function insertRelation(): void {
  if (!canInsertRelation.value || !selectedHit.value) {
    return
  }
  const markdown = buildRelationMarkdown()
  if (markdown === '') {
    return
  }
  const targetId = hitEntityId(selectedHit.value)
  emit('insert', markdown, {
    entityId: targetId,
    title: selectedHit.value.title || targetId,
    relation: {
      predicate: currentPredicate().trim(),
      direction: direction.value,
      targetId,
      observationId: selectedObsId.value || undefined,
      phrase: phrase.value || undefined,
      negative: negative.value,
    },
  })
}

function requestClose(): void {
  emit('close')
}
</script>

<template>
  <div
    ref="rootRef"
    class="insert-popover"
    role="dialog"
    aria-label="插入对象"
    data-testid="insert-object-popover"
    :style="anchorStyle"
    @keydown.esc.stop.prevent="requestClose"
  >
    <header class="popover-head">
      <div>
        <strong class="popover-title">插入对象</strong>
        <p class="popover-subtitle">
          在整个知识图谱中检索你有权查看的词条，按目录分组；插入时不会立即改动关系账本。
        </p>
      </div>
      <button type="button" class="close-button" data-testid="popover-close" @click="requestClose">
        ×
      </button>
    </header>

    <div class="popover-body">
    <div class="search-row">
      <input
        ref="searchInput"
        v-model="query"
        type="search"
        class="text-input"
        placeholder="搜索全图谱可读词条…"
        data-testid="object-search-input"
        @keydown.enter.prevent="runSearch"
        @keydown.esc.stop.prevent="requestClose"
      />
      <button
        type="button"
        class="secondary-button"
        :disabled="loading"
        data-testid="object-search-submit"
        @click="runSearch"
      >
        {{ loading ? '检索中…' : '搜索' }}
      </button>
    </div>

    <p v-if="errorMessage" class="error-text" role="alert" data-testid="object-search-error">
      {{ errorMessage }}
    </p>

    <div v-if="loading" class="loading-text" data-testid="object-search-loading">
      正在检索对象…
    </div>

    <div v-else-if="searched && hits.length === 0 && !errorMessage" class="empty-text" data-testid="object-search-empty">
      没有找到匹配的对象。可换个关键词再试。
    </div>

    <div v-if="hits.length > 0" class="result-groups" data-testid="object-search-results">
      <section
        v-for="group in groupedHits"
        :key="group.path"
        class="result-group"
        :data-testid="`object-group-${group.path}`"
      >
        <h4 class="group-title">{{ group.label }}（{{ group.hits.length }}）</h4>
        <ul class="result-list">
          <li v-for="hit in group.hits" :key="hit.doc_id">
            <button
              type="button"
              class="result-item"
              :class="{ selected: selectedHit?.doc_id === hit.doc_id }"
              :data-testid="`object-result-${hit.doc_id}`"
              @click="chooseHit(hit)"
            >
              <span class="result-title">{{ hit.title || hitEntityId(hit) }}</span>
              <span class="result-snippet">{{ hit.snippet }}</span>
              <span class="result-space">{{ hit.space_path }}</span>
            </button>
          </li>
        </ul>
      </section>
    </div>

    <section v-if="selectedHit" class="selection-section">
      <div class="selected-entity" data-testid="selected-object">
        <span class="selected-label">已选对象</span>
        <strong>{{ selectedHit.title || hitEntityId(selectedHit) }}</strong>
        <code>{{ hitEntityId(selectedHit) }}</code>
      </div>

      <div class="mode-row" role="radiogroup" aria-label="插入方式">
        <button
          type="button"
          class="mode-button"
          :class="{ active: mode === 'mention' }"
          role="radio"
          :aria-checked="mode === 'mention'"
          data-testid="mode-mention"
          @click="mode = 'mention'"
        >
          仅引用（Mention-Only）
        </button>
        <button
          type="button"
          class="mode-button"
          :class="{ active: mode === 'relation' }"
          role="radio"
          :aria-checked="mode === 'relation'"
          data-testid="mode-relation"
          @click="mode = 'relation'"
        >
          建立关系（Relation）
        </button>
      </div>

      <div v-if="mode === 'mention'" class="mention-panel" data-testid="mention-panel">
        <p class="hint-text">
          仅引用只写入词条指向，不请求任何关系建立，也不会在编辑阶段修改账本。
        </p>
        <button
          type="button"
          class="primary-button"
          :disabled="!canInsertMention"
          data-testid="insert-mention"
          @click="insertMention"
        >
          插入引用 {{ formatMention(hitEntityId(selectedHit)) }}
        </button>
      </div>

      <div v-else class="relation-panel" data-testid="relation-panel">
        <p class="hint-text">
          这里只插入 Markdown 关系语句；关系与依据会在发布或提交审查时原子生效。
        </p>

        <label class="field">
          <span class="field-label">关系谓词（仅限本目录与显式引入的 Ontology 包）</span>
          <select
            v-model="predicate"
            class="text-input"
            data-testid="relation-predicate-select"
            :disabled="predicatesLoading"
          >
            <option value="">请选择关系谓词…</option>
            <option
              v-for="item in availablePredicates"
              :key="`${item.spacePath}:${item.name}`"
              :value="item.name"
            >
              {{ item.name }} · 定义目录：{{ item.definitionSpace }}
            </option>
          </select>
        </label>
        <p v-if="predicatesLoading" class="hint-text" data-testid="predicate-loading">
          正在读取可用关系定义…
        </p>
        <p
          v-else-if="predicatesError || availablePredicates.length === 0"
          class="hint-text warn-text"
          data-testid="predicate-empty"
        >
          {{ predicatesError || '当前对象与方向下没有可用的二元实体关系谓词' }}
        </p>

        <div class="field">
          <span class="field-label">关系方向</span>
          <div class="direction-row">
            <span class="direction-text" data-testid="relation-direction">
              {{ directionLabel }}
            </span>
            <button
              type="button"
              class="secondary-button"
              data-testid="swap-direction"
              @click="swapDirection"
            >
              ⇄ 对调方向
            </button>
          </div>
        </div>

        <label class="field">
          <span class="field-label">关系短语（可留空，展示时回退谓词名）</span>
          <input
            v-model="phrase"
            type="text"
            class="text-input"
            placeholder="例如：共同毕业于"
            data-testid="relation-phrase-input"
          />
        </label>

        <label class="checkbox-row">
          <input v-model="negative" type="checkbox" data-testid="relation-negative" />
          <span>记为负向关系（反证）</span>
        </label>

        <fieldset class="evidence-box">
          <legend class="field-label">依据（可选，三选一）</legend>

          <label class="field">
            <span class="field-sub-label">复用已有依据</span>
            <select
              v-model="selectedObsId"
              class="text-input"
              data-testid="evidence-existing-select"
              :disabled="uploadedBlobId !== ''"
            >
              <option value="">暂不附加已有依据</option>
              <option v-for="obs in observationEntries" :key="obs.id" :value="obs.id">
                {{ obs.label }}
              </option>
            </select>
          </label>

          <div class="field">
            <span class="field-sub-label">或上传新文件</span>
            <input
              type="file"
              data-testid="evidence-file-input"
              :disabled="uploadBusy"
              @change="onEvidenceFile"
            />
            <p v-if="uploadBusy" class="hint-text">正在上传文件…</p>
            <p v-if="uploadedBlobId" class="hint-text upload-ok" data-testid="evidence-uploaded">
              已上传：{{ uploadedTitle || uploadedBlobId }}（凭据 {{ uploadedBlobId }}）
              <button type="button" class="link-button" @click="clearUploaded">移除</button>
            </p>
            <p
              v-if="uploadedBlobId"
              class="hint-text warn-text"
              data-testid="evidence-upload-disclosure"
            >
              上传文件仅作为可发布的附件链接写入正文，当前 Wiki 发布接口不会把它绑定为账本依据
              @obs；如需账本依据，请选择已有依据。
            </p>
            <p v-if="uploadError" class="error-text" data-testid="evidence-upload-error">
              {{ uploadError }}
            </p>
          </div>

          <label class="field">
            <span class="field-sub-label">或粘贴外部网页链接</span>
            <input
              v-model="externalUrl"
              type="url"
              class="text-input"
              placeholder="https://…"
              data-testid="evidence-url-input"
              :disabled="evidenceId !== '' || uploadedBlobId !== ''"
            />
          </label>
        </fieldset>

        <div v-if="relationPreview" class="preview-line" data-testid="relation-preview">
          <span class="field-label">将插入</span>
          <code>{{ relationPreview }}</code>
        </div>

        <div v-if="editingLegacyPredicateUnavailable" class="legacy-preserve" data-testid="legacy-preserve-box">
          <p class="hint-text warn-text">
            原有关系谓词「{{ editPredicate }}」不适用于当前选中的对象类型或方向；若直接插入将对关系做新的替换。
          </p>
          <button
            type="button"
            class="secondary-button"
            data-testid="preserve-legacy-relation"
            @click="requestClose"
          >
            保留原有关系文本（不创建/替换）
          </button>
        </div>

        <button
          type="button"
          class="primary-button"
          :disabled="!canInsertRelation"
          data-testid="insert-relation"
          @click="insertRelation"
        >
          插入关系语句
        </button>
      </div>
    </section>
    </div>
  </div>
</template>

<style scoped>
.insert-popover {
  border: 1px solid var(--erya-border-strong);
  border-radius: 12px;
  background: var(--erya-bg-elevated);
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.5);
  padding: 14px;
  max-width: 680px;
  font-size: 13px;
  box-sizing: border-box;
}
.popover-body {
  flex: 1 1 auto;
  min-height: 0;
  overflow-y: auto;
  overscroll-behavior: contain;
}
.popover-head {
  flex: 0 0 auto;
  display: flex;
  justify-content: space-between;
  align-items: flex-start;
  gap: 12px;
  margin-bottom: 10px;
}
.popover-title {
  font-size: 15px;
}
.popover-subtitle {
  margin: 2px 0 0;
  color: var(--erya-text-muted);
  font-size: 12px;
}
.close-button {
  border: none;
  background: none;
  font-size: 18px;
  cursor: pointer;
  color: var(--erya-text-muted);
}
.search-row,
.direction-row {
  display: flex;
  gap: 8px;
  align-items: center;
}
.text-input {
  width: 100%;
  box-sizing: border-box;
  border: 1px solid var(--erya-border-strong);
  border-radius: 7px;
  padding: 7px 9px;
  font-size: 13px;
  background: var(--erya-bg-surface);
}
.secondary-button {
  border: 1px solid var(--erya-border-strong);
  border-radius: 7px;
  background: var(--erya-bg-inset);
  padding: 7px 12px;
  cursor: pointer;
  white-space: nowrap;
}
.primary-button {
  border: none;
  border-radius: 7px;
  background: var(--erya-sig-tactical-ice);
  color: var(--erya-bg-void);
  padding: 8px 14px;
  cursor: pointer;
  font-size: 13px;
}
.primary-button:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}
.error-text {
  color: var(--erya-sig-crimson);
  margin: 6px 0;
  font-size: 12px;
}
.loading-text,
.empty-text,
.hint-text {
  color: var(--erya-text-muted);
  margin: 6px 0;
  font-size: 12px;
}
.warn-text {
  color: var(--erya-sig-amber);
}
.result-groups {
  margin-top: 10px;
  max-height: 240px;
  overflow-y: auto;
  border: 1px solid var(--erya-border-subtle);
  border-radius: 8px;
}
.result-group {
  padding: 6px 8px;
}
.group-title {
  margin: 4px 0;
  font-size: 12px;
  color: var(--erya-text-secondary);
}
.result-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
  gap: 4px;
}
.result-item {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 2px;
  width: 100%;
  text-align: left;
  border: 1px solid transparent;
  border-radius: 6px;
  background: var(--erya-bg-inset);
  padding: 6px 8px;
  cursor: pointer;
}
.result-item.selected {
  border-color: var(--erya-sig-tactical-ice);
  background: var(--erya-bg-elevated);
}
.result-title {
  font-weight: 600;
}
.result-snippet,
.result-space {
  color: var(--erya-text-muted);
  font-size: 11px;
}
.selection-section {
  margin-top: 12px;
  border-top: 1px solid var(--erya-border-subtle);
  padding-top: 10px;
  display: grid;
  gap: 10px;
}
.selected-entity {
  display: flex;
  gap: 8px;
  align-items: baseline;
  flex-wrap: wrap;
}
.selected-label {
  color: var(--erya-text-muted);
  font-size: 12px;
}
.mode-row {
  display: flex;
  gap: 8px;
}
.mode-button {
  border: 1px solid var(--erya-border-strong);
  border-radius: 7px;
  background: var(--erya-bg-surface);
  padding: 7px 12px;
  cursor: pointer;
}
.mode-button.active {
  border-color: var(--erya-sig-tactical-ice);
  background: var(--erya-bg-elevated);
  color: var(--erya-sig-tactical-ice);
  font-weight: 600;
}
.mention-panel,
.relation-panel {
  display: grid;
  gap: 10px;
}
.field,
.checkbox-row {
  display: grid;
  gap: 4px;
}
.field-label {
  font-size: 12px;
  color: var(--erya-text-secondary);
  font-weight: 600;
}
.field-sub-label {
  font-size: 11px;
  color: var(--erya-text-muted);
}
.checkbox-row {
  grid-template-columns: auto 1fr;
  align-items: center;
  gap: 6px;
}
.evidence-box {
  border: 1px solid var(--erya-border-subtle);
  border-radius: 8px;
  padding: 8px 10px;
  display: grid;
  gap: 8px;
  margin: 0;
}
.direction-text {
  flex: 1;
}
.upload-ok {
  color: var(--erya-sig-steel-sage);
}
.link-button {
  border: none;
  background: none;
  color: var(--erya-sig-tactical-ice);
  cursor: pointer;
  padding: 0 4px;
}
.preview-line {
  display: grid;
  gap: 4px;
}
.preview-line code {
  background: var(--erya-bg-inset);
  border-radius: 6px;
  padding: 6px 8px;
  word-break: break-all;
}
</style>
