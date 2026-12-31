<script setup lang="ts">
import { computed } from 'vue'
import { diffOverlayText, type OverlayDiffToken, type ParagraphDiff } from './overlayTextDiff'

const props = withDefaults(defineProps<{
  baselineMarkdown?: string
  currentMarkdown?: string
  baselineLabel?: string
  currentLabel?: string
  deletedParagraphs?: string[]
  deletedExpanded?: boolean
}>(), {
  baselineMarkdown: '',
  currentMarkdown: '',
  baselineLabel: '改前 (底图)',
  currentLabel: '改后 (描图)',
  deletedParagraphs: () => [],
  deletedExpanded: true,
})

const emit = defineEmits<{
  (event: 'restore-deleted', paragraph: string, index: number): void
  (event: 'toggle-deleted'): void
}>()

const paragraphs = computed<ParagraphDiff[]>(() => diffOverlayText(props.baselineMarkdown, props.currentMarkdown))

function tokenClass(token: OverlayDiffToken): string[] {
  return [`diff-token--${token.state}`, token.kind === 'capsule' ? 'diff-token--capsule' : '']
}

function renderTokens(tokens: OverlayDiffToken[]): string {
  return tokens.map((token) => token.value).join('')
}
</script>

<template>
  <section class="overlay-diff-pane" data-testid="overlay-diff-pane">
    <div class="diff-summary">段落级差异 · {{ paragraphs.filter((item) => item.kind !== 'unchanged').length }} 处变更</div>
    <div v-for="paragraph in paragraphs" :key="paragraph.index" class="diff-block" :class="`diff-block--${paragraph.kind}`">
      <template v-if="paragraph.kind === 'modified'">
        <div class="diff-split">
          <article class="diff-pane diff-pane-before">
            <strong>{{ baselineLabel }}</strong>
            <span>
              <template v-for="(token, tokenIndex) in paragraph.inline.before" :key="`before-${paragraph.index}-${tokenIndex}`">
                <mark :class="tokenClass(token)">{{ token.value }}</mark>
              </template>
            </span>
          </article>
          <article class="diff-pane diff-pane-after">
            <strong>{{ currentLabel }}</strong>
            <span>
              <template v-for="(token, tokenIndex) in paragraph.inline.after" :key="`after-${paragraph.index}-${tokenIndex}`">
                <mark :class="tokenClass(token)">{{ token.value }}</mark>
              </template>
            </span>
          </article>
        </div>
      </template>
      <div v-else-if="paragraph.kind === 'added'" class="diff-line-add">+ {{ renderTokens(paragraph.inline.after) }}</div>
      <div v-else-if="paragraph.kind === 'deleted'" class="diff-line-del">- {{ renderTokens(paragraph.inline.before) }}</div>
    </div>
    <div v-if="deletedParagraphs.length" class="deleted-ghosts">
      <div class="del-marker">⊘ 已删除 {{ deletedParagraphs.length }} 段 <button type="button" class="toggle-deleted" @click="emit('toggle-deleted')">[{{ deletedExpanded ? '收起' : '展开查看' }}]</button></div>
      <template v-if="deletedExpanded"><div v-for="(paragraph, index) in deletedParagraphs" :key="`deleted-${index}`" class="del-ghost-block">
        <span>{{ paragraph }}</span>
        <button type="button" class="restore-deleted" @click="emit('restore-deleted', paragraph, index)">[恢复此段]</button>
      </div></template>
    </div>
  </section>
</template>

<style scoped>
.overlay-diff-pane { display: flex; flex-direction: column; gap: 12px; }
.diff-summary { color: #dfb564; font: 700 11px/1.4 'JetBrains Mono', monospace; }
.diff-block { display: flex; flex-direction: column; gap: 6px; }
.diff-split { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
.diff-pane { padding: 10px 12px; display: flex; flex-direction: column; gap: 7px; color: #e6eef8; background: rgba(25, 48, 68, .32); border: 1px solid rgba(130, 180, 220, .32); line-height: 1.65; }
.diff-pane-before { border-top: 2px solid #df7b7e; }
.diff-pane-after { border-top: 2px solid #8ee0be; }
.diff-token--removed { background: rgba(158, 62, 66, .36); color: #fadcdf; text-decoration: line-through; }
.diff-token--added { background: rgba(66, 117, 98, .36); color: #e0f7ee; border-bottom: 1.5px solid #8ee0be; }
.diff-token--capsule { padding: 1px 4px; }
.diff-line-del, .del-ghost-block { background: rgba(158, 62, 66, .18); border: 1px solid rgba(223, 123, 126, .5); border-left: 3px solid #df7b7e; color: #f7d4d6; padding: 8px 12px; }
.diff-line-add { background: rgba(66, 117, 98, .18); border: 1px solid rgba(126, 196, 167, .45); border-left: 3px solid #7ec4a7; color: #e0f7ee; padding: 8px 12px; }
.deleted-ghosts { display: flex; flex-direction: column; gap: 6px; }
.del-marker { padding: 6px 12px; background: rgba(158, 62, 66, .18); border: 1px dashed #df7b7e; color: #fadcdf; }
.restore-deleted { margin-left: 8px; color: #fadcdf; background: transparent; border: 1px solid #df7b7e; cursor: pointer; }
</style>
