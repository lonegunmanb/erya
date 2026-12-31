<script setup lang="ts">
import { computed, getCurrentInstance, onMounted, onUnmounted, ref, watch } from 'vue'
import type { RouteLocationNormalizedLoaded, Router } from 'vue-router'
import { ApiError } from '../../api/client'
import type { OverlayApi, OverlayMeta } from '../../api/overlay'
import { HttpOverlayApi } from '../../api/overlay'
import { openCreateOverlayModal } from '../../stores/overlay'
import OverlayContextBanner from './OverlayContextBanner.vue'
import OverlayDiffPane from './OverlayDiffPane.vue'
import {
  deletedParagraphGhosts,
  diffInlineTokens,
  diffOverlayText,
  mergeDeletedParagraphGhosts,
  restoreParagraph,
  splitOverlayParagraphs,
  type OverlayDiffToken,
} from './overlayTextDiff'

interface OverlayEntity {
  content_markdown?: string
  base_markdown?: string
  base_version?: number
  in_overlay_space?: boolean
  owner_space_path?: string
  overlay_status?: string
  title?: string
  deleted?: boolean
  [key: string]: unknown
}

const props = withDefaults(defineProps<{
  overlay?: OverlayMeta | null
  overlayId?: string
  entityId?: string
  api?: OverlayApi
}>(), {
  overlay: null,
  overlayId: '',
  entityId: '',
})

const emit = defineEmits<{
  (event: 'exit'): void
  (event: 'back-to-graph'): void
  (event: 'checkpointed', revision: unknown): void
}>()

const api = computed(() => props.api ?? new HttpOverlayApi())
const overlayId = computed(() => props.overlayId || props.overlay?.overlay_id || '')
const entityId = computed(() => props.entityId || '')

const entity = ref<OverlayEntity>({})
const previous = ref<OverlayEntity | null>(null)
const previousRevision = ref<number | null>(null)
const mode = ref<'live' | 'diff' | 'source'>('live')
const baseline = ref<'base' | 'previous'>('base')
const hideOld = ref(false)
const deletedExpanded = ref(true)
const editableMarkdown = ref('')
const lastSavedMarkdown = ref('')
const statusText = ref('● 暂存中 · Working Buffer 未生成 Checkpoint')
const hydrated = ref(false)
const errorText = ref('')
const loading = ref(false)
const loadedRevision = ref(Number(props.overlay?.current_rev ?? 0))
const localRevision = ref<number | null>(null)
let debounceTimer: ReturnType<typeof setTimeout> | undefined
let workingGeneration = 0
let activeWorkingSave: { promise: Promise<boolean>; generation: number } | null = null
let activeRevert: Promise<void> | null = null
let workingWriteChain: Promise<void> = Promise.resolve()
let loadEpoch = 0

const instance = getCurrentInstance()

function injectedRouter(): Router | undefined {
  return instance?.appContext.config.globalProperties.$router as Router | undefined
}

function injectedRoute(): RouteLocationNormalizedLoaded | undefined {
  return instance?.appContext.config.globalProperties.$route as RouteLocationNormalizedLoaded | undefined
}

const currentRevision = computed(() => localRevision.value ?? loadedRevision.value)
const previousDisabled = computed(() => currentRevision.value <= 1 || !overlayId.value || !entityId.value)
const terminalStatuses = ['APPLIED', 'DISCARDED', 'MERGED']
const terminal = computed(() => (
  terminalStatuses.includes(String(props.overlay?.status ?? '').toUpperCase())
  || terminalStatuses.includes(String(entity.value.overlay_status ?? '').toUpperCase())
))
const readOnly = computed(() => terminal.value || entity.value.in_overlay_space === false)
const addedEntity = computed(() => String(entity.value.overlay_status ?? '').toUpperCase() === 'ADDED')
const canRevert = computed(() => !readOnly.value && !addedEntity.value)
const revertDisabledTitle = computed(() => {
  if (addedEntity.value) return '描图新建词条无底图版本可还原'
  if (terminal.value) return '描图终态只读，无法还原词条'
  if (entity.value.in_overlay_space === false) return '跨目录参照词条只读，无法还原词条'
  return ''
})

const baselineText = computed(() => (
  baseline.value === 'previous' && previous.value
    ? previous.value.content_markdown ?? ''
    : entity.value.base_markdown ?? ''
))
const currentText = computed(() => editableMarkdown.value)
const baseDeletedGhosts = computed(() => deletedParagraphGhosts(entity.value.base_markdown ?? '', editableMarkdown.value))
const activeDeletedGhosts = computed(() => (
  baseline.value === 'previous'
    ? deletedParagraphGhosts(baselineText.value, editableMarkdown.value)
    : baseDeletedGhosts.value
))
const deletedGhosts = computed(() => (
  baseline.value === 'previous'
    ? mergeDeletedParagraphGhosts(activeDeletedGhosts.value, baseDeletedGhosts.value)
    : baseDeletedGhosts.value
))
const deletedParagraphs = computed(() => deletedGhosts.value.map((ghost) => ghost.paragraph))
const inlineDiff = computed(() => diffInlineTokens(baselineText.value, currentText.value))
const paragraphDiff = computed(() => diffOverlayText(baselineText.value, currentText.value))
const addedParagraphs = computed(() => paragraphDiff.value.filter((item) => item.kind === 'added').map((item) => item.after))
const hasChanges = computed(() => paragraphDiff.value.some((item) => item.kind !== 'unchanged') || deletedGhosts.value.length > 0)
const baseLabel = computed(() => (
  baseline.value === 'previous'
    ? `改前 (上一版本 v${Math.max(currentRevision.value - 1, 1)})`
    : `改前 (底图 v${entity.value.base_version ?? 0})`
))
const currentLabel = computed(() => `改后 (描图 v${currentRevision.value})`)
const overlaySpacePath = computed(() => props.overlay?.space_path || entity.value.owner_space_path || '')
const entityStatus = computed(() => String(entity.value.overlay_status ?? 'MODIFIED').toUpperCase())
const entityBadgeClass = computed(() => {
  switch (entityStatus.value) {
    case 'ADDED':
      return 'b-sage'
    case 'REMOVED':
      return 'b-crimson'
    case 'MODIFIED':
      return 'b-amber'
    default:
      return 'b-ice'
  }
})
const entityBadgeText = computed(() => {
  switch (entityStatus.value) {
    case 'ADDED':
      return '+ 描图新建'
    case 'REMOVED':
      return '- 描图待撤回'
    case 'MODIFIED':
      return `描图已修改 (基于底图 v${entity.value.base_version ?? 0})`
    default:
      return entityStatus.value
  }
})

const CAPSULE_GLYPHS: Record<string, string> = {
  entity: '⬡',
  rel: '⇄',
  event: '⚡',
  claim: '◇',
  obs: '◉',
  role: '▷',
  prop: '▤',
  type_meta: '⊞',
  process_meta: '▣',
  process_bind: '▣',
  state: '▸',
  transition: '→',
  spawn: '⚡',
}

function tokenDisplay(token: OverlayDiffToken): string {
  if (token.kind !== 'capsule') return token.value
  const inner = token.value.startsWith('[[') && token.value.endsWith(']]') ? token.value.slice(2, -2) : token.value
  const separator = inner.indexOf('|')
  const head = separator >= 0 ? inner.slice(0, separator) : inner
  const label = (separator >= 0 ? inner.slice(separator + 1) : head).trim()
  const kind = (head.split(':')[0] ?? '').trim().toLowerCase()
  const glyph = CAPSULE_GLYPHS[kind] ?? '◈'
  return label.startsWith(glyph) ? label : `${glyph} ${label}`
}

function liveTokenClasses(token: OverlayDiffToken): string[] {
  const classes: string[] = []
  if (token.kind === 'capsule') classes.push('cap')
  if (token.state === 'removed') {
    classes.push('tc-old')
    if (token.kind === 'capsule') classes.push('cap-tc-old')
  }
  if (token.state === 'added') {
    classes.push('tc-new')
    if (token.kind === 'capsule') classes.push('cap-tc-new')
  }
  return classes
}

async function loadPrevious(epoch = loadEpoch): Promise<void> {
  if (!overlayId.value || !entityId.value || currentRevision.value <= 1) return
  const target = currentRevision.value - 1
  try {
    const data = await api.value.getOverlayEntity(overlayId.value, entityId.value, {
      rev: target,
      include_working: false,
    }) as OverlayEntity
    if (epoch !== loadEpoch) return
    previous.value = data
    previousRevision.value = target
  } catch (error) {
    if (epoch !== loadEpoch) return
    previous.value = null
    previousRevision.value = null
    errorText.value = error instanceof Error ? error.message : '加载上一描图版本失败'
  }
}

async function loadEntity(): Promise<void> {
  const epoch = ++loadEpoch
  workingGeneration += 1
  cancelPendingWorkingSave()
  if (!overlayId.value || !entityId.value) {
    hydrated.value = true
    loading.value = false
    return
  }
  loading.value = true
  hydrated.value = false
  errorText.value = ''
  baseline.value = 'base'
  previous.value = null
  previousRevision.value = null
  localRevision.value = null
  loadedRevision.value = Number(props.overlay?.current_rev ?? 0)
  try {
    const current = await api.value.getOverlayEntity(overlayId.value, entityId.value, {
      rev: 0,
      include_working: true,
    }) as OverlayEntity
    if (epoch !== loadEpoch) return
    entity.value = current
    const markdown = current.content_markdown ?? ''
    editableMarkdown.value = markdown
    lastSavedMarkdown.value = markdown
    deletedExpanded.value = true
    if (currentRevision.value > 1) {
      await loadPrevious(epoch)
    }
  } catch (error) {
    if (epoch === loadEpoch) {
      errorText.value = error instanceof Error ? error.message : '加载描图词条失败'
    }
  } finally {
    if (epoch === loadEpoch) {
      hydrated.value = true
      loading.value = false
    }
  }
}

async function selectPrevious(): Promise<void> {
  if (previousDisabled.value) return
  const target = currentRevision.value - 1
  if (!previous.value || previousRevision.value !== target) {
    await loadPrevious()
  }
  if (previous.value) baseline.value = 'previous'
}

function selectBaseline(next: 'base' | 'previous'): void {
  if (next === 'base') {
    baseline.value = 'base'
    return
  }
  void selectPrevious()
}

function setMode(next: 'live' | 'diff' | 'source'): void {
  mode.value = next
}

function cancelPendingWorkingSave(): void {
  if (!debounceTimer) return
  clearTimeout(debounceTimer)
  debounceTimer = undefined
}

function queueWorkingWrite(operation: () => Promise<void>): Promise<void> {
  const next = workingWriteChain.then(operation)
  workingWriteChain = next.then(() => undefined, () => undefined)
  return next
}

function queueUpsertWorking(markdown: string, generation = workingGeneration): Promise<boolean> {
  const targetOverlayId = overlayId.value
  const targetEntityId = entityId.value
  const baseVersion = Number(entity.value.base_version ?? 0)
  const operation = queueWorkingWrite(async () => {
    if (generation !== workingGeneration || !targetOverlayId || !targetEntityId) return
    if (markdown === lastSavedMarkdown.value) return
    await api.value.putOverlayWorking(targetOverlayId, [{
      op: 'UPSERT',
      item_key: `WIKI_DOC:${targetEntityId}`,
      item: {
        kind: 'WIKI_DOC',
        wiki_doc: {
          entity_id: targetEntityId,
          base_version: baseVersion,
          content_markdown: markdown,
          deleted: false,
        },
      },
    }])
    if (generation === workingGeneration) {
      lastSavedMarkdown.value = markdown
    }
  })
  const tracked = operation.then(
    () => true,
    (error) => {
      if (generation === workingGeneration) {
        errorText.value = error instanceof Error ? error.message : '自动暂存描图纸失败'
      }
      return false
    },
  )
  let entry!: { promise: Promise<boolean>; generation: number }
  const promise = tracked.then((saved) => {
    if (activeWorkingSave === entry) activeWorkingSave = null
    return saved
  })
  entry = { promise, generation }
  activeWorkingSave = entry
  return promise
}

function scheduleWorkingSave(): void {
  if (readOnly.value || !overlayId.value || !entityId.value) return
  statusText.value = '● 暂存中 · Working Buffer 未生成 Checkpoint'
  cancelPendingWorkingSave()
  const generation = workingGeneration
  debounceTimer = setTimeout(() => {
    debounceTimer = undefined
    if (generation !== workingGeneration) return
    const markdown = editableMarkdown.value
    void queueUpsertWorking(markdown, generation).then((saved) => {
      if (
        saved
        && generation === workingGeneration
        && activeWorkingSave === null
        && editableMarkdown.value === markdown
        && lastSavedMarkdown.value === markdown
      ) {
        statusText.value = '● 已自动暂存至描图纸 · 未合入底图'
      }
    })
  }, 600)
}

async function flushPendingWorking(): Promise<boolean> {
  if (readOnly.value || !overlayId.value || !entityId.value) return true
  const flushGeneration = workingGeneration
  for (;;) {
    if (workingGeneration !== flushGeneration) return false
    cancelPendingWorkingSave()
    if (activeWorkingSave) {
      const pending = activeWorkingSave
      if (pending.generation !== flushGeneration) {
        if (activeWorkingSave === pending) activeWorkingSave = null
        continue
      }
      const saved = await pending.promise
      if (!saved) return false
      if (activeWorkingSave === pending) activeWorkingSave = null
      continue
    }
    const markdown = editableMarkdown.value
    if (markdown === lastSavedMarkdown.value) return true
    const saved = await queueUpsertWorking(markdown, flushGeneration)
    if (!saved || workingGeneration !== flushGeneration) return false
    if (editableMarkdown.value === markdown && lastSavedMarkdown.value === markdown) {
      statusText.value = '● 已自动暂存至描图纸 · 未合入底图'
    }
  }
}

async function checkpoint(): Promise<void> {
  if (readOnly.value || !overlayId.value) return
  const targetOverlayId = overlayId.value
  const targetEntityId = entityId.value
  const targetRevision = currentRevision.value
  const targetGeneration = workingGeneration
  const targetLoadEpoch = loadEpoch
  const isCurrentContext = () => (
    overlayId.value === targetOverlayId
    && entityId.value === targetEntityId
    && workingGeneration === targetGeneration
    && loadEpoch === targetLoadEpoch
    && !readOnly.value
  )
  errorText.value = ''
  while (activeRevert) {
    const pendingRevert = activeRevert
    await pendingRevert
    if (!isCurrentContext()) return
  }
  const persisted = await flushPendingWorking()
  if (!persisted || !isCurrentContext()) return
  try {
    const revision = await api.value.checkpointOverlay(targetOverlayId, {
      expected_overlay_rev: targetRevision,
    })
    if (!isCurrentContext()) return
    const rawRev = (revision as Record<string, unknown> | null)?.rev
    const nextRevision = typeof rawRev === 'number' ? rawRev : Number(rawRev ?? targetRevision + 1)
    const safeRevision = Number.isFinite(nextRevision) ? nextRevision : targetRevision + 1
    localRevision.value = safeRevision
    previous.value = null
    previousRevision.value = null
    baseline.value = 'base'
    statusText.value = `✓ 已保存描图版本 v${safeRevision} · 未合入底图`
    emit('checkpointed', revision)
  } catch (error) {
    if (!isCurrentContext()) return
    if (error instanceof ApiError && error.code === 'STALE_OVERLAY_REVISION') {
      errorText.value = '描图版本已变化，编辑内容已保留，请刷新后重试'
    } else if (
      (error instanceof ApiError && error.code === 'OVERLAY_EMPTY')
      || (error instanceof Error && /(ErrOverlayEmpty|no changes|no net changes)/i.test(error.message))
    ) {
      errorText.value = '暂无净改动，无需生成 Checkpoint'
    } else {
      errorText.value = error instanceof Error ? error.message : '保存描图版本失败'
    }
  }
}

async function revertEntity(): Promise<void> {
  if (!canRevert.value || !overlayId.value || !entityId.value) return
  errorText.value = ''
  cancelPendingWorkingSave()
  workingGeneration += 1
  const generation = workingGeneration
  const markdownAtRevert = editableMarkdown.value
  const targetOverlayId = overlayId.value
  const targetEntityId = entityId.value
  const revert = (async () => {
    await queueWorkingWrite(async () => {
      await api.value.putOverlayWorking(targetOverlayId, [{
        op: 'DELETE',
        item_key: `WIKI_DOC:${targetEntityId}`,
      }])
    })
    if (generation !== workingGeneration || editableMarkdown.value !== markdownAtRevert) return
    cancelPendingWorkingSave()
    const base = entity.value.base_markdown ?? ''
    editableMarkdown.value = base
    lastSavedMarkdown.value = base
    baseline.value = 'base'
    statusText.value = `↺ 已还原此词条至底图 v${entity.value.base_version ?? 0}`
  })()
  activeRevert = revert
  try {
    await revert
  } catch (error) {
    if (targetOverlayId !== overlayId.value || targetEntityId !== entityId.value || generation !== workingGeneration) return
    errorText.value = error instanceof Error ? error.message : '还原此词条失败'
    if (!readOnly.value && editableMarkdown.value !== lastSavedMarkdown.value) {
      scheduleWorkingSave()
    }
  } finally {
    if (activeRevert === revert) activeRevert = null
  }
}

function restoreDeleted(paragraph: string, insertionIndex: number): void {
  if (readOnly.value) return
  const paragraphs = splitOverlayParagraphs(editableMarkdown.value)
  const restored = restoreParagraph('', paragraph)
  const insertion = Math.max(0, Math.min(insertionIndex, paragraphs.length))
  paragraphs.splice(insertion, 0, restored)
  editableMarkdown.value = paragraphs.join('\n\n')
  scheduleWorkingSave()
}

function restoreModifiedParagraph(): void {
  if (readOnly.value) return
  const target = paragraphDiff.value.find((item) => item.kind === 'modified' && item.afterIndex !== undefined)
  if (!target || target.afterIndex === undefined) return
  const paragraphs = splitOverlayParagraphs(editableMarkdown.value)
  if (target.afterIndex < paragraphs.length) {
    paragraphs[target.afterIndex] = target.before
  }
  editableMarkdown.value = paragraphs.join('\n\n')
  scheduleWorkingSave()
}

function openExternalOverlay(): void {
  openCreateOverlayModal(String(entity.value.owner_space_path ?? ''))
}

function openCreateInOverlay(): void {
  if (typeof window !== 'undefined') {
    window.dispatchEvent(new CustomEvent('erya:open-create-modal'))
  }
}

function goToGraphOverlay(): void {
  emit('back-to-graph')
  const router = injectedRouter()
  if (!router) return
  const route = injectedRoute()
  const query: Record<string, string> = {}
  const spacePath = props.overlay?.space_path || (typeof route?.query.space === 'string' ? route.query.space : '')
  if (spacePath) query.space = spacePath
  if (overlayId.value) query.overlay = overlayId.value
  void router.push({ name: 'graph', query })
}

function exitOverlay(): void {
  emit('exit')
  const router = injectedRouter()
  const route = injectedRoute()
  if (!router || !route) return
  const nextQuery: Record<string, string | string[]> = {}
  for (const [key, value] of Object.entries(route.query)) {
    if (key === 'overlay') continue
    if (typeof value === 'string') nextQuery[key] = value
    else if (Array.isArray(value)) nextQuery[key] = value.filter((item): item is string => typeof item === 'string')
  }
  void router.replace({ path: route.path, query: nextQuery, hash: route.hash })
}

watch(
  () => props.overlay?.current_rev,
  (value) => {
    if (value === undefined) return
    const next = Number(value)
    if (next === loadedRevision.value) return
    loadedRevision.value = next
    localRevision.value = null
    previous.value = null
    previousRevision.value = null
    if (baseline.value === 'previous' && next <= 1) baseline.value = 'base'
    if (next > 1 && entityId.value && overlayId.value) {
      void loadPrevious()
    }
  },
)

watch(
  [overlayId, entityId],
  ([nextOverlay, nextEntity], [prevOverlay, prevEntity]) => {
    if (nextOverlay === prevOverlay && nextEntity === prevEntity) return
    void loadEntity()
  },
)

watch(editableMarkdown, (next) => {
  if (!hydrated.value || readOnly.value) return
  if (next === lastSavedMarkdown.value) {
    if (activeWorkingSave && activeWorkingSave.generation === workingGeneration) {
      scheduleWorkingSave()
      return
    }
    cancelPendingWorkingSave()
    if (statusText.value === '● 暂存中 · Working Buffer 未生成 Checkpoint') {
      statusText.value = '● 已自动暂存至描图纸 · 未合入底图'
    }
    return
  }
  scheduleWorkingSave()
})

onMounted(() => {
  void loadEntity()
})

onUnmounted(() => {
  loadEpoch += 1
  workingGeneration += 1
  cancelPendingWorkingSave()
})
</script>

<template>
  <section class="overlay-wiki-workspace" data-testid="overlay-wiki-workspace" :class="{ 'is-readonly': readOnly }">
    <div class="overlay-strip">
      <button type="button" class="btn btn-sm btn-ice return-to-graph" data-testid="back-to-graph-overlay" @click="goToGraphOverlay">← 返回图谱看叠影</button>
      <OverlayContextBanner :overlay="overlay" @exit="exitOverlay">
        <template #actions>
          <button type="button" class="btn btn-sm" @click="openCreateInOverlay">+ 在描图中新建词条</button>
        </template>
      </OverlayContextBanner>
    </div>

    <div v-if="entity.in_overlay_space === false" class="readonly-banner" role="status">
      该词条归属目录 {{ entity.owner_space_path }}，当前描图纸仅提供只读参照。
      <button type="button" data-testid="create-related-overlay" @click="openExternalOverlay">在目标目录新建关联描图纸</button>
    </div>
    <div v-if="terminal" class="readonly-banner" role="status">
      该描图纸已处于终态（{{ props.overlay?.status }}），当前仅可只读查看。
    </div>

    <div class="wiki-workspace-columns">
      <section class="editor-col">
        <div class="entry-head">
          <div class="entry-head__left">
            <h1 class="entry-title">⬡ {{ entity.title || entityId }}</h1>
            <span class="badge" :class="entityBadgeClass">{{ entityBadgeText }}</span>
          </div>
        </div>

        <header class="editor-toolbar">
          <div class="mode-group">
            <button type="button" class="mode-btn" :class="{ active: mode === 'live' }" @click="setMode('live')">实时编辑</button>
            <button type="button" class="mode-btn" :class="{ active: mode === 'diff' }" @click="setMode('diff')">对比底图 Diff</button>
            <button type="button" class="mode-btn" :class="{ active: mode === 'source' }" @click="setMode('source')">查看源码</button>
          </div>
          <div class="baseline-wrap">
            <span class="baseline-label">对比基线：</span>
            <div class="baseline-group">
              <button type="button" class="mode-btn" :class="{ active: baseline === 'base' }" @click="selectBaseline('base')">底图 v{{ entity.base_version ?? 0 }}</button>
              <button type="button" class="mode-btn" :disabled="previousDisabled" :title="previousDisabled ? '暂无上一描图版本' : ''" :class="{ active: baseline === 'previous' }" @click="selectPrevious">上一版本 v{{ Math.max(currentRevision - 1, 1) }}</button>
            </div>
          </div>
        </header>

        <div class="tracing-workspace">
          <div class="tracing-frame" aria-hidden="true">
            <span class="tracing-corner tc-tl"></span>
            <span class="tracing-corner tc-tr"></span>
            <span class="tracing-corner tc-bl"></span>
            <span class="tracing-corner tc-br"></span>
            <div class="tracing-watermark">TRACING OVERLAY · {{ overlayId }} · v{{ currentRevision }} · 不影响底图</div>
          </div>

          <div v-if="mode === 'live'" class="editor-body" :class="{ 'hide-old': hideOld }">
            <div class="para-block" :class="{ modified: hasChanges }">
              <div v-if="hasChanges" class="mod-bar">
                <span class="mod-bar__title">✎ 本段已修改（相对{{ baseline === 'previous' ? `上一版本 v${Math.max(currentRevision - 1, 1)}` : `底图 v${entity.base_version ?? 0}` }}）</span>
                <div class="mod-bar__actions">
                  <button type="button" class="btn btn-sm" @click="hideOld = !hideOld">[{{ hideOld ? '显示改前对比' : '隐藏改前对比' }}]</button>
                  <button type="button" class="btn btn-sm btn-amber" :disabled="readOnly" @click="restoreModifiedParagraph">[还原此段]</button>
                </div>
              </div>
              <div v-else class="unchanged-bar">底图未改动 · 基于底图 v{{ entity.base_version ?? 0 }}</div>
              <div class="inline-track-changes" aria-label="逐词与胶囊改动">
                <template v-for="(token, tokenIndex) in inlineDiff.merged" :key="`live-token-${tokenIndex}`">
                  <span v-if="token.kind === 'capsule'" :class="liveTokenClasses(token)" :title="token.value" :data-raw="token.value">{{ tokenDisplay(token) }}</span>
                  <span v-else :class="liveTokenClasses(token)">{{ token.value }}</span>
                </template>
              </div>
              <textarea v-model="editableMarkdown" :readonly="readOnly" data-testid="overlay-editor" />
            </div>

            <div v-if="addedParagraphs.length" class="added-stack">
              <div v-for="(paragraph, index) in addedParagraphs" :key="`added-${index}`" class="para-block added">
                <div class="added-head">
                  <h2>## 描图新增段落</h2>
                  <span class="badge b-sage">+ 描图新增段</span>
                </div>
                <div class="added-content">{{ paragraph }}</div>
              </div>
            </div>
            <div v-else class="para-block added">
              <div class="added-head">
                <h2>## 描图新增段</h2>
                <span class="badge b-sage">+ 描图新增段</span>
              </div>
              <div class="added-content muted">描图新增段 · 仅写入当前描图纸，不影响底图</div>
            </div>

            <div v-if="deletedGhosts.length" class="del-section-wrap">
              <div class="del-marker">
                <span>⊘ 已删除 {{ deletedGhosts.length }} 段</span>
                <div class="del-actions">
                  <button type="button" class="toggle-deleted" @click="deletedExpanded = !deletedExpanded">[{{ deletedExpanded ? '收起' : '展开查看' }}]</button>
                </div>
              </div>
              <template v-if="deletedExpanded">
                <div v-for="(ghost, index) in deletedGhosts" :key="`live-deleted-${index}`" class="del-ghost-block">
                  <span class="del-strike">{{ ghost.paragraph }}</span>
                  <button type="button" class="restore-deleted" :disabled="readOnly" @click="restoreDeleted(ghost.paragraph, ghost.insertionIndex)">[恢复此段]</button>
                </div>
              </template>
            </div>
          </div>

          <div v-else-if="mode === 'diff'" class="editor-body diff-editor-body">
            <OverlayDiffPane
              :baseline-markdown="baselineText"
              :current-markdown="currentText"
              :baseline-label="baseLabel"
              :current-label="currentLabel"
              :deleted-paragraphs="deletedParagraphs"
              :deleted-ghosts="deletedGhosts"
              :deleted-expanded="deletedExpanded"
              @toggle-deleted="deletedExpanded = !deletedExpanded"
              @restore-deleted="restoreDeleted"
            />
          </div>

          <div v-else class="editor-body source-body">
            <textarea v-model="editableMarkdown" class="source-editor" :readonly="readOnly" data-testid="overlay-source" />
          </div>
        </div>

        <footer class="editor-foot">
          <div class="editor-foot__left">
            <span class="badge b-ice" data-testid="buffer-status">{{ statusText }}</span>
            <span class="foot-hint">Working Buffer 独立隔离，不触发全空间重算</span>
          </div>
          <div class="editor-foot__right">
            <button type="button" class="btn-revert" :disabled="!canRevert" :title="revertDisabledTitle" @click="revertEntity">↺ 还原此词条</button>
            <button type="button" class="btn-save" :disabled="readOnly" @click="checkpoint">✓ 保存描图版本 (Checkpoint)</button>
          </div>
        </footer>
        <p v-if="errorText" class="error-text" role="alert">{{ errorText }}</p>
      </section>

      <aside class="insp-col" data-testid="overlay-inspector">
        <div class="insp-head">
          <strong>描图改动与依据检视</strong>
          <button type="button" class="btn btn-sm btn-ice" @click="openCreateInOverlay">+ 新建词条演示</button>
        </div>
        <div class="insp-scroll">
          <div class="box">
            <div class="box-head">
              <span>词条版本基线</span>
              <span class="badge" :class="entityBadgeClass">~ 描图已改</span>
            </div>
            <div class="box-body">
              <div><strong>底图基线：</strong>底图 v{{ entity.base_version ?? 0 }}</div>
              <div><strong>描图暂存：</strong>v{{ currentRevision }} (未合入底图)</div>
              <div>叠影状态 · {{ entity.overlay_status ?? 'MODIFIED' }}</div>
            </div>
          </div>
          <div class="box">
            <div class="box-head">
              <span>描图模式提示</span>
              <span class="badge b-ice">只读检视</span>
            </div>
            <div class="box-body">
              在描图模式中新建或编辑词条会写入当前描图纸 <code>{{ overlayId }}</code>，目录锁定为 <code>{{ overlaySpacePath || '/' }}</code>，审批 Apply 前不会污染主图。
            </div>
          </div>
          <div v-if="entity.in_overlay_space === false" class="inspector-readonly inspector-card">
            <strong>只读提示：</strong>词条归属目录 {{ entity.owner_space_path }}，当前描图纸仅提供只读参照。
            <button type="button" data-testid="create-related-overlay-inspector" @click="openExternalOverlay">在目标目录新建关联描图纸</button>
          </div>
          <div v-if="terminal" class="inspector-readonly inspector-card">
            <strong>只读提示：</strong>该描图纸已处于终态（{{ props.overlay?.status }}），当前仅可只读查看。
          </div>
        </div>
      </aside>
    </div>
  </section>
</template>

<style scoped>
.overlay-wiki-workspace { display: flex; flex-direction: column; flex: 1; min-height: 0; color: #c2ccd9; background: #0f1722; font: 500 13px/1.55 'IBM Plex Sans', 'Noto Sans SC', sans-serif; }
.overlay-strip { display: flex; align-items: center; gap: 8px; min-height: 44px; padding: 0 12px; background: linear-gradient(90deg, rgba(77, 115, 150, 0.16) 0%, rgba(66, 117, 98, 0.12) 100%); border-bottom: 1px solid #4d7396; }
.overlay-strip :deep(.overlay-context-banner) { flex: 1; min-width: 0; background: transparent !important; border-bottom: 0 !important; padding: 0; height: 44px; }
.btn { height: 26px; padding: 0 8px; display: inline-flex; align-items: center; gap: 4px; background: #1b2638; border: 1px solid #2f3f57; color: #c2ccd9; font-size: 11.5px; font-weight: 600; cursor: pointer; white-space: nowrap; }
.btn:hover:not(:disabled) { border-color: #8db4d6; }
.btn:disabled { cursor: not-allowed; opacity: .48; }
.btn-sm { height: 24px; font-size: 11px; }
.btn-ice { background: rgba(77, 115, 150, .16); border-color: #4d7396; color: #8db4d6; }
.btn-ice:hover:not(:disabled) { border-color: #8db4d6; color: #dce5f0; }
.btn-amber { border-color: #9a7838; color: #dfb564; }
.return-to-graph { flex-shrink: 0; }
.badge { display: inline-flex; align-items: center; gap: 4px; padding: 2px 6px; border: 1px solid #4d7396; background: rgba(77, 115, 150, .16); color: #8db4d6; font: 700 10px/1.25 'JetBrains Mono', monospace; white-space: nowrap; }
.badge.b-ice { color: #8db4d6; background: rgba(77, 115, 150, .16); border-color: #4d7396; }
.badge.b-amber { color: #dfb564; background: rgba(154, 120, 56, .16); border-color: #9a7838; }
.badge.b-sage { color: #7ec4a7; background: rgba(66, 117, 98, .18); border-color: #427562; }
.badge.b-crimson { color: #df7b7e; background: rgba(158, 62, 66, .16); border-color: #9e3e42; }
.badge.b-slate { color: #8c9bae; background: rgba(100, 116, 139, .16); border-color: #64748b; }
.wiki-workspace-columns { display: grid; grid-template-columns: minmax(0, 1fr) 356px; flex: 1; min-height: 0; }
.editor-col { display: flex; flex-direction: column; min-width: 0; min-height: 0; overflow: hidden; background: #0f1722; }
.entry-head { padding: 9px 16px; background: #151e2c; border-bottom: 1px solid #222f42; display: flex; align-items: center; justify-content: space-between; gap: 10px; }
.entry-head__left { display: flex; align-items: center; gap: 8px; min-width: 0; }
.entry-title { margin: 0; font: 700 17px/1.3 'Chakra Petch', 'Noto Sans SC', sans-serif; color: #dce5f0; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.editor-toolbar { padding: 6px 16px; background: #121a26; border-bottom: 1px solid #2f3f57; display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: nowrap; }
.mode-group, .baseline-group { display: flex; border: 1px solid #2f3f57; background: #151e2c; }
.mode-btn { height: 26px; padding: 0 10px; border: 0; background: transparent; color: #8c9bae; font-size: 11.5px; font-weight: 600; cursor: pointer; white-space: nowrap; }
.mode-btn:hover:not(:disabled) { color: #dce5f0; }
.mode-btn.active { background: #1b2638; color: #dce5f0; }
.mode-btn:disabled { cursor: not-allowed; opacity: .48; }
.baseline-wrap { display: flex; align-items: center; gap: 8px; white-space: nowrap; }
.baseline-label { font: 600 11px/1.4 'JetBrains Mono', monospace; color: #8c9bae; }
.tracing-workspace { position: relative; flex: 1; min-height: 0; display: flex; flex-direction: column; overflow: hidden; background-color: #1B3348; background-image: radial-gradient(circle at 50% 42%, rgba(34, 64, 90, 0.92) 0%, rgba(27, 51, 72, 0.85) 68%, #182D40 100%), linear-gradient(to right, rgba(130, 180, 220, 0.28) 1px, transparent 1px), linear-gradient(to bottom, rgba(130, 180, 220, 0.28) 1px, transparent 1px), linear-gradient(to right, rgba(130, 180, 220, 0.14) 1px, transparent 1px), linear-gradient(to bottom, rgba(130, 180, 220, 0.14) 1px, transparent 1px); background-size: 100% 100%, 96px 96px, 96px 96px, 24px 24px, 24px 24px; }
.tracing-frame { position: absolute; top: 8px; left: 8px; right: 8px; bottom: 8px; border: 1.5px dashed rgba(141, 180, 214, 0.65); pointer-events: none; z-index: 12; }
.tracing-corner { position: absolute; width: 10px; height: 10px; border-color: rgba(165, 206, 240, 0.88); border-style: solid; border-width: 0; }
.tc-tl { top: -1px; left: -1px; border-top-width: 2px; border-left-width: 2px; }
.tc-tr { top: -1px; right: -1px; border-top-width: 2px; border-right-width: 2px; }
.tc-bl { bottom: -1px; left: -1px; border-bottom-width: 2px; border-left-width: 2px; }
.tc-br { bottom: -1px; right: -1px; border-bottom-width: 2px; border-right-width: 2px; }
.tracing-watermark { position: absolute; right: 12px; bottom: 10px; font: 600 10px/1.4 'JetBrains Mono', monospace; letter-spacing: .08em; color: rgba(185, 216, 242, 0.78); background: rgba(18, 34, 48, 0.82); padding: 2px 6px; border: 1px solid rgba(130, 180, 220, 0.42); user-select: none; }
.editor-body { position: relative; z-index: 2; flex: 1; overflow-y: auto; padding: 18px 22px 38px 22px; display: flex; flex-direction: column; gap: 12px; }
.para-block { position: relative; padding: 10px 14px; background: rgba(25, 48, 68, 0.25); border: 1px solid rgba(130, 180, 220, 0.30); color: #E6EEF8; font-size: 14px; line-height: 1.75; }
.para-block.modified { border-left: 3px solid #DFB564; background: rgba(154, 120, 56, 0.14); border-color: rgba(223, 181, 100, 0.38); }
.para-block.added { border-left: 3px solid #7EC4A7; background: rgba(66, 117, 98, 0.16); border-color: rgba(126, 196, 167, 0.38); }
.mod-bar { padding: 5px 10px; margin: -10px -14px 10px -14px; background: rgba(154, 120, 56, 0.20); border-bottom: 1px solid rgba(223, 181, 100, 0.35); display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.mod-bar__title { font: 700 11.5px/1.4 'JetBrains Mono', monospace; color: #dfb564; }
.mod-bar__actions { display: flex; align-items: center; gap: 6px; }
.unchanged-bar { margin-bottom: 8px; font: 600 11px/1.4 'JetBrains Mono', monospace; color: #8c9bae; }
.inline-track-changes { color: #e6eef8; line-height: 1.75; margin-bottom: 6px; white-space: pre-wrap; overflow-wrap: anywhere; }
.tc-old { background: rgba(158, 62, 66, 0.36); color: #FADCDF; text-decoration: line-through; text-decoration-color: #F08A8D; padding: 1px 4px; margin: 0 2px; }
.tc-new { background: rgba(66, 117, 98, 0.36); color: #E0F7EE; border-bottom: 1.5px solid #8EE0BE; padding: 1px 4px; margin: 0 2px; }
.cap { display: inline-flex; align-items: center; gap: 4px; padding: 1px 7px; margin: 0 2px; font-size: 12.5px; font-weight: 600; border: 1px solid #2f3f57; background: rgba(18, 34, 48, .72); vertical-align: baseline; }
.cap-tc-old { border-color: #DF7B7E; color: #FADCDF; background: rgba(138, 48, 52, 0.52); text-decoration: line-through; }
.cap-tc-new { border-color: #8EE0BE; color: #E0F7EE; background: rgba(46, 94, 76, 0.55); border-bottom: 2px solid #8EE0BE; }
.hide-old .tc-old, .hide-old .cap-tc-old { display: none; }
textarea { width: 100%; min-height: 180px; color: #e6eef8; background: transparent; border: 0; resize: vertical; line-height: 1.7; font-family: inherit; }
textarea:focus { outline: 1px dashed rgba(141, 180, 214, .55); outline-offset: 2px; }
.source-body { min-height: 0; }
.source-editor { flex: 1; width: 100%; min-height: 380px; padding: 14px; background: rgba(20, 40, 58, .35); border: 1px solid rgba(130, 180, 220, .35); color: #e6eef8; font: 500 12.5px/1.65 'JetBrains Mono', monospace; resize: none; }
.added-head { display: flex; justify-content: space-between; align-items: center; margin-bottom: 6px; }
.added-head h2 { margin: 0; font-size: 15px; color: #7ec4a7; }
.added-content { font-size: 14px; line-height: 1.75; color: #e6eef8; white-space: pre-wrap; }
.added-content.muted { color: #8c9bae; }
.del-section-wrap { display: flex; flex-direction: column; gap: 6px; }
.del-marker { padding: 6px 12px; background: rgba(158, 62, 66, 0.18); border: 1px dashed #DF7B7E; display: flex; align-items: center; justify-content: space-between; gap: 8px; font-size: 12px; color: #FADCDF; }
.del-actions { display: flex; align-items: center; gap: 6px; }
.del-ghost-block { padding: 10px 14px; background: rgba(158, 62, 66, 0.18); border: 1px solid rgba(223, 123, 126, 0.50); border-left: 3px solid #DF7B7E; color: #F7D4D6; font-size: 13.5px; line-height: 1.7; display: flex; align-items: flex-start; justify-content: space-between; gap: 10px; }
.del-strike { text-decoration: line-through; text-decoration-color: #f08a8d; flex: 1; white-space: pre-wrap; overflow-wrap: anywhere; }
.toggle-deleted, .restore-deleted { color: #fadcdf; background: transparent; border: 1px solid #df7b7e; padding: 2px 6px; font-size: 11px; cursor: pointer; white-space: nowrap; }
.toggle-deleted:hover, .restore-deleted:hover { background: rgba(158, 62, 66, .25); }
.editor-foot { padding: 9px 16px; background: #151e2c; border-top: 1px solid #2f3f57; display: flex; align-items: center; justify-content: space-between; gap: 10px; }
.editor-foot__left, .editor-foot__right { display: flex; align-items: center; gap: 8px; }
.foot-hint { font-size: 11.5px; color: #8394a9; }
.btn-revert, .btn-save { height: 26px; padding: 0 10px; border: 1px solid #2f3f57; background: #1b2638; color: #c2ccd9; font-size: 11.5px; font-weight: 600; cursor: pointer; white-space: nowrap; }
.btn-revert { border-color: #9e3e42; color: #df7b7e; }
.btn-save { background: #366453; border-color: #7ec4a7; color: #ecf6f2; font-weight: 700; }
.btn-revert:disabled, .btn-save:disabled { cursor: not-allowed; opacity: .48; }
.error-text { color: #df7b7e; padding: 0 12px; margin: 6px 0; }
.insp-col { background: #151e2c; border-left: 1px solid #2f3f57; display: flex; flex-direction: column; min-height: 0; width: 356px; overflow: hidden; }
.insp-head { padding: 10px 13px; background: #1b2638; border-bottom: 1px solid #2f3f57; display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.insp-head strong { font: 700 13.5px/1.3 'Chakra Petch', 'Noto Sans SC', sans-serif; color: #dce5f0; }
.insp-scroll { flex: 1; overflow-y: auto; padding: 12px 13px; display: flex; flex-direction: column; gap: 11px; }
.box { background: #121a26; border: 1px solid #2f3f57; display: flex; flex-direction: column; }
.box-head { padding: 6px 10px; background: #1b2638; border-bottom: 1px solid #222f42; display: flex; align-items: center; justify-content: space-between; gap: 8px; font: 700 10.5px/1.4 'JetBrains Mono', monospace; color: #c2ccd9; }
.box-body { padding: 9px 11px; font-size: 12px; display: flex; flex-direction: column; gap: 5px; color: #c2ccd9; line-height: 1.55; }
.box-body code { color: #8db4d6; font-family: 'JetBrains Mono', monospace; font-size: 11px; }
.inspector-card { padding: 10px 11px; background: rgba(77, 115, 150, .12); border: 1px dashed #8db4d6; font-size: 11.5px; color: #c2ccd9; line-height: 1.55; display: flex; flex-direction: column; gap: 7px; }
.inspector-card button { align-self: flex-start; }
.readonly-banner { padding: 8px 12px; background: rgba(77, 115, 150, .15); border: 1px dashed #8db4d6; border-left: 3px solid #8db4d6; color: #dce5f0; display: flex; align-items: center; justify-content: space-between; gap: 10px; font-size: 12px; }
.readonly-banner button { height: 24px; padding: 0 8px; border: 1px solid #4d7396; background: rgba(77, 115, 150, .18); color: #8db4d6; font-size: 11px; font-weight: 600; cursor: pointer; white-space: nowrap; }
@media (prefers-reduced-motion: reduce) {
  *, *::before, *::after { animation: none !important; transition: none !important; }
}
</style>
