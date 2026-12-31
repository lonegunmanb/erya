<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { ApiError } from '../../api/client'
import type { OverlayApi, OverlayMeta } from '../../api/overlay'
import { HttpOverlayApi } from '../../api/overlay'
import { openCreateOverlayModal } from '../../stores/overlay'
import OverlayContextBanner from './OverlayContextBanner.vue'
import OverlayDiffPane from './OverlayDiffPane.vue'
import { diffInlineTokens, diffOverlayText, restoreParagraph } from './overlayTextDiff'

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

const api = computed(() => props.api ?? new HttpOverlayApi())
const overlayId = computed(() => props.overlayId || props.overlay?.overlay_id || '')
const entityId = computed(() => props.entityId || '')
const entity = ref<OverlayEntity>({})
const previous = ref<OverlayEntity | null>(null)
const mode = ref<'live' | 'diff' | 'source'>('live')
const baseline = ref<'base' | 'previous'>('base')
const hideOld = ref(false)
const deletedExpanded = ref(true)
const deletedParagraphs = ref<string[]>([])
const deletedPositions = ref<number[]>([])
const editableMarkdown = ref('')
const statusText = ref('● 暂存中 · Working Buffer 未生成 Checkpoint')
const hydrated = ref(false)
const errorText = ref('')
const loading = ref(false)
let debounceTimer: ReturnType<typeof setTimeout> | undefined

const currentRevision = computed(() => Number(props.overlay?.current_rev ?? 0))
const previousDisabled = computed(() => currentRevision.value <= 1 || !overlayId.value || !entityId.value)
const terminal = computed(() => ['APPLIED', 'DISCARDED', 'MERGED'].includes(String(props.overlay?.status ?? '').toUpperCase()) || ['APPLIED', 'DISCARDED', 'MERGED'].includes(String(entity.value.overlay_status ?? '').toUpperCase()))
const readOnly = computed(() => terminal.value || entity.value.in_overlay_space === false)
const addedEntity = computed(() => String(entity.value.overlay_status ?? '').toUpperCase() === 'ADDED')
const canRevert = computed(() => !readOnly.value && !addedEntity.value)
const baselineText = computed(() => baseline.value === 'previous' && previous.value ? previous.value.content_markdown ?? '' : entity.value.base_markdown ?? '')
const currentText = computed(() => editableMarkdown.value)
const inlineDiff = computed(() => diffInlineTokens(baselineText.value, currentText.value))
const baseLabel = computed(() => baseline.value === 'previous' ? `改前 (上一版本 v${Math.max(currentRevision.value - 1, 1)})` : `改前 (底图 v${entity.value.base_version ?? 0})`)

async function loadEntity(): Promise<void> {
  if (!overlayId.value || !entityId.value) return
  loading.value = true
  errorText.value = ''
  try {
    entity.value = await api.value.getOverlayEntity(overlayId.value, entityId.value, { rev: 0, include_working: true }) as OverlayEntity
    editableMarkdown.value = entity.value.content_markdown ?? ''
    deletedParagraphs.value = diffOverlayText(entity.value.base_markdown ?? '', entity.value.content_markdown ?? '')
      .filter((item) => item.kind === 'deleted')
      .map((item) => item.before)
    deletedPositions.value = diffOverlayText(entity.value.base_markdown ?? '', entity.value.content_markdown ?? '')
      .filter((item) => item.kind === 'deleted')
      .map((item) => item.index)
    if (currentRevision.value > 1) {
      previous.value = await api.value.getOverlayEntity(overlayId.value, entityId.value, { rev: currentRevision.value - 1, include_working: false }) as OverlayEntity
    } else {
      previous.value = null
      baseline.value = 'base'
    }
  } catch (error) {
    errorText.value = error instanceof Error ? error.message : '加载描图词条失败'
  } finally {
    hydrated.value = true
    loading.value = false
  }
}

async function selectPrevious(): Promise<void> {
  if (previousDisabled.value) return
  baseline.value = 'previous'
  if (!previous.value) await loadEntity()
}

function setMode(next: 'live' | 'diff' | 'source'): void {
  mode.value = next
}

function scheduleWorkingSave(): void {
  if (readOnly.value || !overlayId.value || !entityId.value) return
  statusText.value = '● 暂存中 · Working Buffer 未生成 Checkpoint'
  if (debounceTimer) clearTimeout(debounceTimer)
  debounceTimer = setTimeout(async () => {
    await api.value.putOverlayWorking(overlayId.value, [{
      op: 'UPSERT',
      key: `wiki:${entityId.value}`,
      item_key: `wiki:${entityId.value}`,
      item: { kind: 'ItemWikiDoc', entity_id: entityId.value, content_markdown: editableMarkdown.value, deleted: false },
    }])
    statusText.value = '● 已自动暂存至描图纸 · 未合入底图'
  }, 600)
}

async function checkpoint(): Promise<void> {
  if (readOnly.value || !overlayId.value) return
  errorText.value = ''
  try {
    const revision = await api.value.checkpointOverlay(overlayId.value, { expected_overlay_rev: currentRevision.value })
    const rev = Number((revision as Record<string, unknown>)?.rev ?? currentRevision.value + 1)
    statusText.value = `✓ 已保存描图版本 v${rev} · 未合入底图`
  } catch (error) {
    if (error instanceof ApiError && error.code === 'STALE_OVERLAY_REVISION') {
      errorText.value = '描图版本已变化，编辑内容已保留，请刷新后重试'
    } else if ((error instanceof ApiError && error.code === 'OVERLAY_EMPTY') || (error instanceof Error && error.message.includes('ErrOverlayEmpty'))) {
      errorText.value = '暂无净改动，无需生成 Checkpoint'
    } else {
      errorText.value = error instanceof Error ? error.message : '保存描图版本失败'
    }
  }
}

async function revertEntity(): Promise<void> {
  if (!canRevert.value || !overlayId.value || !entityId.value) return
  await api.value.putOverlayWorking(overlayId.value, [{
    op: 'DELETE',
    key: `wiki:${entityId.value}`,
    item_key: `wiki:${entityId.value}`,
    item: { kind: 'ItemWikiDoc', entity_id: entityId.value, deleted: true },
  }])
  editableMarkdown.value = entity.value.base_markdown ?? ''
  statusText.value = `↺ 已还原此词条至底图 v${entity.value.base_version ?? 0}`
}

function restoreDeleted(paragraph: string, index: number): void {
  if (readOnly.value) return
  const paragraphs = editableMarkdown.value.split(/\n\s*\n/).filter(Boolean)
  const restored = restoreParagraph('', paragraph)
  const insertion = Math.min(deletedPositions.value[index] ?? paragraphs.length, paragraphs.length)
  paragraphs.splice(insertion, 0, restored)
  editableMarkdown.value = paragraphs.join('\n\n')
  deletedParagraphs.value.splice(index, 1)
  deletedPositions.value.splice(index, 1)
  scheduleWorkingSave()
}

function openExternalOverlay(): void {
  openCreateOverlayModal(entity.value.owner_space_path as string ?? '')
}

watch(editableMarkdown, () => {
  if (hydrated.value && mode.value === 'live') scheduleWorkingSave()
})
onMounted(loadEntity)
onUnmounted(() => { if (debounceTimer) clearTimeout(debounceTimer) })
</script>

<template>
  <section class="overlay-wiki-workspace" data-testid="overlay-wiki-workspace" :class="{ 'is-readonly': readOnly }">
    <OverlayContextBanner :overlay="overlay" />
    <div v-if="entity.in_overlay_space === false" class="readonly-banner" role="status">
      该词条归属目录 {{ entity.owner_space_path }}，当前描图纸仅提供只读参照。
      <button type="button" data-testid="create-related-overlay" @click="openExternalOverlay">在目标目录新建关联描图纸</button>
    </div>
    <div class="wiki-workspace-columns">
      <section class="editor-col">
        <header class="editor-toolbar">
          <div class="mode-group">
            <button type="button" :class="{ active: mode === 'live' }" @click="setMode('live')">实时编辑</button>
            <button type="button" :class="{ active: mode === 'diff' }" @click="setMode('diff')">对比底图 Diff</button>
            <button type="button" :class="{ active: mode === 'source' }" @click="setMode('source')">查看源码</button>
          </div>
          <div class="baseline-wrap">
            <span>对比基线：</span>
            <button type="button" :class="{ active: baseline === 'base' }" @click="baseline = 'base'">底图 v{{ entity.base_version ?? 0 }}</button>
            <button type="button" :disabled="previousDisabled" :title="previousDisabled ? '暂无上一描图版本' : ''" :class="{ active: baseline === 'previous' }" @click="selectPrevious">上一版本 v{{ Math.max(currentRevision - 1, 1) }}</button>
          </div>
        </header>
        <div class="tracing-workspace">
          <div class="tracing-frame" aria-hidden="true"></div>
          <div v-if="mode === 'live'" class="editor-body" :class="{ 'hide-old': hideOld }">
            <div class="para-block modified">
              <div class="inline-track-changes" aria-label="逐词与胶囊改动"><template v-for="(token, tokenIndex) in inlineDiff.before" :key="`old-${tokenIndex}`"><span v-if="token.state === 'removed'" class="tc-old">{{ token.value }}</span></template><template v-for="(token, tokenIndex) in inlineDiff.after" :key="`new-${tokenIndex}`"><span v-if="token.state === 'added'" class="tc-new">{{ token.value }}</span></template></div>
              <div class="mod-bar">✎ 本段已修改
                <span><button type="button" @click="hideOld = !hideOld">[{{ hideOld ? '显示改前对比' : '隐藏改前对比' }}]</button>
                  <button type="button" :disabled="readOnly" @click="editableMarkdown = baselineText">[还原此段]</button></span>
              </div>
              <textarea v-model="editableMarkdown" :readonly="readOnly" data-testid="overlay-editor" />
            </div>
            <div class="para-block added">描图新增段 · 仅写入当前描图纸</div>
            <div v-if="deletedParagraphs.length" class="del-section-wrap">
              <div class="del-marker">⊘ 已删除 {{ deletedParagraphs.length }} 段
                <span><button type="button" @click="deletedExpanded = !deletedExpanded">[{{ deletedExpanded ? '收起' : '展开查看' }}]</button></span>
              </div>
              <template v-if="deletedExpanded"><div v-for="(paragraph, index) in deletedParagraphs" :key="`live-deleted-${index}`" class="del-ghost-block">
                <span>{{ paragraph }}</span><button type="button" @click="restoreDeleted(paragraph, index)">[恢复此段]</button>
              </div></template>
            </div>
          </div>
          <OverlayDiffPane v-else-if="mode === 'diff'" :baseline-markdown="baselineText" :current-markdown="currentText" :baseline-label="baseLabel" :current-label="`改后 (描图 v${currentRevision})`" :deleted-paragraphs="deletedParagraphs" :deleted-expanded="deletedExpanded" @toggle-deleted="deletedExpanded = !deletedExpanded" @restore-deleted="restoreDeleted" />
          <textarea v-else v-model="editableMarkdown" class="source-editor" :readonly="readOnly" data-testid="overlay-source" />
          <div class="tracing-watermark">TRACING OVERLAY · {{ overlayId }} · v{{ currentRevision }} · 不影响底图</div>
        </div>
        <footer class="editor-foot">
          <span data-testid="buffer-status">{{ statusText }}</span>
          <span><button type="button" :disabled="!canRevert" :title="addedEntity ? '描图新建词条无底图版本可还原' : ''" @click="revertEntity">↺ 还原此词条</button>
            <button type="button" class="btn-save" :disabled="readOnly" @click="checkpoint">✓ 保存描图版本 (Checkpoint)</button></span>
        </footer>
        <p v-if="errorText" class="error-text" role="alert">{{ errorText }}</p>
      </section>
      <aside class="insp-col" data-testid="overlay-inspector"><header>描图改动与依据检视</header><div>词条版本基线 · 底图 v{{ entity.base_version ?? 0 }}</div><div>叠影状态 · {{ entity.overlay_status ?? 'MODIFIED' }}</div><div v-if="entity.in_overlay_space === false" class="inspector-readonly">只读提示：词条不在当前描图空间，当前仅提供只读参照。</div></aside>
    </div>
  </section>
</template>

<style scoped>
.overlay-wiki-workspace { color: #c2ccd9; background: #0f1722; min-height: 500px; }
.wiki-workspace-columns { display: grid; grid-template-columns: minmax(0, 1fr) 356px; min-height: 500px; }
.editor-col { display: flex; flex-direction: column; min-width: 0; }
.editor-toolbar, .editor-foot { display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 8px 12px; background: #121a26; border-bottom: 1px solid #2f3f57; }
.mode-group, .baseline-wrap { display: flex; gap: 4px; align-items: center; }
button { color: #c2ccd9; background: #1b2638; border: 1px solid #2f3f57; padding: 4px 8px; cursor: pointer; }
button:disabled { cursor: not-allowed; opacity: .5; }
button.active { color: #dce5f0; background: #2b3b52; }
.tracing-workspace { position: relative; min-height: 420px; padding: 16px; background-color: #1b3348; background-image: radial-gradient(circle at 50% 42%, rgba(34,64,90,.92), rgba(27,51,72,.85) 68%, #182d40), linear-gradient(to right, rgba(130,180,220,.28) 1px, transparent 1px), linear-gradient(to bottom, rgba(130,180,220,.28) 1px, transparent 1px); background-size: 100% 100%, 96px 96px, 96px 96px; }
.tracing-frame { position: absolute; inset: 8px; border: 1.5px dashed rgba(141,180,214,.65); pointer-events: none; }
.editor-body { position: relative; display: flex; flex-direction: column; gap: 12px; z-index: 1; }
.para-block { padding: 10px 14px; background: rgba(25,48,68,.25); border: 1px solid rgba(130,180,220,.3); color: #e6eef8; }
.para-block.modified { border-left: 3px solid #dfb564; background: rgba(154,120,56,.14); border-color: rgba(223,181,100,.38); }
.mod-bar { display: flex; justify-content: space-between; color: #dfb564; }
textarea { width: 100%; min-height: 180px; color: #e6eef8; background: transparent; border: 0; resize: vertical; line-height: 1.7; }
.inline-track-changes { color: #e6eef8; line-height: 1.7; margin-bottom: 6px; }
.tc-old { background: rgba(158,62,66,.36); color: #fadcdf; text-decoration: line-through; text-decoration-color: #f08a8d; padding: 1px 4px; }
.tc-new { background: rgba(66,117,98,.36); color: #e0f7ee; border-bottom: 1.5px solid #8ee0be; padding: 1px 4px; }
.hide-old .tc-old, .hide-old .cap-tc-old { display: none; }
.del-marker { background: rgba(158,62,66,.18); border: 1px dashed #df7b7e; color: #fadcdf; padding: 6px 12px; }
.del-ghost-block { display: flex; justify-content: space-between; padding: 10px 14px; background: rgba(158,62,66,.18); border: 1px solid rgba(223,123,126,.5); border-left: 3px solid #df7b7e; color: #f7d4d6; }
.source-editor { position: relative; z-index: 1; min-height: 380px; }
.tracing-watermark { position: absolute; right: 12px; bottom: 10px; color: rgba(185,216,242,.78); font: 10px 'JetBrains Mono', monospace; z-index: 2; }
.insp-col { background: #151e2c; border-left: 1px solid #2f3f57; padding: 12px; display: flex; flex-direction: column; gap: 12px; }
.readonly-banner { padding: 8px 12px; background: rgba(77,115,150,.15); border: 1px dashed #8db4d6; }
.error-text { color: #df7b7e; padding: 0 12px; }
</style>
