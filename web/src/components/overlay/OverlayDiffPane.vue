<script setup lang="ts">
import { computed } from 'vue'
import {
  deletedParagraphGhosts,
  diffOverlayText,
  mergeDeletedParagraphGhosts,
  splitOverlayParagraphs,
  type DeletedParagraphGhost,
  type OverlayDiffToken,
  type ParagraphDiff,
} from './overlayTextDiff'

const props = withDefaults(defineProps<{
  baselineMarkdown?: string
  currentMarkdown?: string
  baselineLabel?: string
  currentLabel?: string
  deletedParagraphs?: string[]
  deletedGhosts?: DeletedParagraphGhost[]
  deletedExpanded?: boolean
}>(), {
  baselineMarkdown: '',
  currentMarkdown: '',
  baselineLabel: '改前 (底图)',
  currentLabel: '改后 (描图)',
  deletedParagraphs: () => [],
  deletedGhosts: () => [],
  deletedExpanded: true,
})

const emit = defineEmits<{
  (event: 'restore-deleted', paragraph: string, insertionIndex: number): void
  (event: 'toggle-deleted'): void
}>()

const paragraphs = computed<ParagraphDiff[]>(() => diffOverlayText(props.baselineMarkdown, props.currentMarkdown))
const modifiedOrAdded = computed(() => paragraphs.value.filter((item) => item.kind === 'modified' || item.kind === 'added'))
const activeDeletedGhosts = computed(() => deletedParagraphGhosts(props.baselineMarkdown, props.currentMarkdown))
const providedDeletedGhosts = computed<DeletedParagraphGhost[]>(() => {
  if (props.deletedGhosts.length) return props.deletedGhosts
  const fallbackInsertion = splitOverlayParagraphs(props.currentMarkdown).length
  return props.deletedParagraphs.map((paragraph) => (
    activeDeletedGhosts.value.find((ghost) => ghost.paragraph === paragraph)
    ?? { paragraph, beforeIndex: -1, insertionIndex: fallbackInsertion }
  ))
})
const effectiveDeleted = computed(() => mergeDeletedParagraphGhosts(providedDeletedGhosts.value, activeDeletedGhosts.value))
const changedCount = computed(() => {
  const changed = new Set<string>()
  for (const paragraph of modifiedOrAdded.value) changed.add(`${paragraph.index}:${paragraph.kind}`)
  for (const ghost of effectiveDeleted.value) changed.add(`deleted:${ghost.paragraph}`)
  return changed.size
})
const diffTitle = computed(() => `${props.baselineLabel} → ${props.currentLabel} 段落级差异`)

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

const CAPSULE_CLASSES: Record<string, string> = {
  entity: 'cap-ent',
  rel: 'cap-ent',
  event: 'cap-evt',
  spawn: 'cap-evt',
  claim: 'cap-clm',
  obs: 'cap-obs',
  role: 'cap-ent',
  prop: 'cap-ent',
  type_meta: 'cap-ent',
  process_meta: 'cap-ent',
  process_bind: 'cap-ent',
  state: 'cap-clm',
  transition: 'cap-evt',
}

function capsuleParts(raw: string): { kind: string; glyph: string; label: string; className: string } {
  const inner = raw.startsWith('[[') && raw.endsWith(']]') ? raw.slice(2, -2) : raw
  const separator = inner.indexOf('|')
  const head = separator >= 0 ? inner.slice(0, separator) : inner
  const label = (separator >= 0 ? inner.slice(separator + 1) : head).trim()
  const kind = (head.split(':')[0] ?? '').trim().toLowerCase()
  return {
    kind,
    glyph: CAPSULE_GLYPHS[kind] ?? '◈',
    label,
    className: CAPSULE_CLASSES[kind] ?? 'cap-ent',
  }
}

function tokenText(token: OverlayDiffToken): string {
  if (token.kind !== 'capsule') return token.value
  const parsed = capsuleParts(token.value)
  return parsed.label.startsWith(parsed.glyph) ? parsed.label : `${parsed.glyph} ${parsed.label}`
}

function capsuleClass(token: OverlayDiffToken): string {
  return token.kind === 'capsule' ? capsuleParts(token.value).className : ''
}

function beforeTokenClasses(token: OverlayDiffToken): string[] {
  const classes: string[] = []
  if (token.kind === 'capsule') classes.push('cap', capsuleClass(token))
  if (token.state === 'removed') {
    classes.push('tc-old')
    if (token.kind === 'capsule') classes.push('cap-tc-old')
  }
  return classes
}

function afterTokenClasses(token: OverlayDiffToken): string[] {
  const classes: string[] = []
  if (token.kind === 'capsule') classes.push('cap', capsuleClass(token))
  if (token.state === 'added') {
    classes.push('tc-new')
    if (token.kind === 'capsule') classes.push('cap-tc-new')
  }
  return classes
}

function addedTokenClasses(token: OverlayDiffToken): string[] {
  return token.kind === 'capsule' ? ['cap', capsuleClass(token)] : []
}

function renderParagraphText(paragraph: ParagraphDiff): string {
  return paragraph.inline.after.map((token) => tokenText(token)).join('')
}
</script>

<template>
  <section class="overlay-diff-pane" data-testid="overlay-diff-pane">
    <div class="box">
      <div class="box-head">
        <span>{{ diffTitle }}</span>
        <span class="badge b-amber">{{ changedCount }} 处变更</span>
      </div>
      <div class="diff-body">
        <div v-if="effectiveDeleted.length" class="deleted-ghosts del-section-wrap">
          <div class="del-marker">
            <span>⊘ 已删除 {{ effectiveDeleted.length }} 段</span>
            <div class="del-actions">
              <button type="button" class="toggle-deleted" @click="emit('toggle-deleted')">[{{ deletedExpanded ? '收起' : '展开查看' }}]</button>
            </div>
          </div>
          <template v-if="deletedExpanded">
            <div v-for="(ghost, index) in effectiveDeleted" :key="`deleted-${index}-${ghost.paragraph.slice(0, 16)}`" class="del-ghost-block">
              <span class="diff-line-del del-strike">{{ ghost.paragraph }}</span>
              <button type="button" class="restore-deleted" @click="emit('restore-deleted', ghost.paragraph, ghost.insertionIndex)">[恢复此段]</button>
            </div>
          </template>
        </div>

        <div v-for="paragraph in modifiedOrAdded" :key="`${paragraph.index}-${paragraph.kind}`" class="diff-block" :class="`diff-block--${paragraph.kind}`">
          <template v-if="paragraph.kind === 'modified'">
            <div class="diff-block-head">[已修改段落 · 逐词/胶囊对比] {{ renderParagraphText(paragraph).split('\n')[0] }}</div>
            <div class="diff-split">
              <article class="diff-pane diff-pane-before">
                <div class="diff-pane-label">{{ baselineLabel }}</div>
                <div class="diff-text">
                  <template v-for="(token, tokenIndex) in paragraph.inline.before" :key="`before-${paragraph.index}-${tokenIndex}`">
                    <span v-if="token.kind === 'capsule'" :class="beforeTokenClasses(token)" :title="token.value" :data-raw="token.value">{{ tokenText(token) }}</span>
                    <span v-else :class="beforeTokenClasses(token)">{{ token.value }}</span>
                  </template>
                </div>
              </article>
              <article class="diff-pane diff-pane-after">
                <div class="diff-pane-label">{{ currentLabel }}</div>
                <div class="diff-text">
                  <template v-for="(token, tokenIndex) in paragraph.inline.after" :key="`after-${paragraph.index}-${tokenIndex}`">
                    <span v-if="token.kind === 'capsule'" :class="afterTokenClasses(token)" :title="token.value" :data-raw="token.value">{{ tokenText(token) }}</span>
                    <span v-else :class="afterTokenClasses(token)">{{ token.value }}</span>
                  </template>
                </div>
              </article>
            </div>
          </template>
          <template v-else>
            <div class="diff-block-head">[新增段落]</div>
            <div class="diff-line-add">
              + <template v-for="(token, tokenIndex) in paragraph.inline.after" :key="`added-${paragraph.index}-${tokenIndex}`"><span v-if="token.kind === 'capsule'" :class="addedTokenClasses(token)" :title="token.value" :data-raw="token.value">{{ tokenText(token) }}</span><span v-else>{{ token.value }}</span></template>
            </div>
          </template>
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.overlay-diff-pane { display: flex; flex-direction: column; gap: 12px; position: relative; z-index: 2; }
.box { background: #121a26; border: 1px solid #2f3f57; display: flex; flex-direction: column; }
.box-head { padding: 6px 10px; background: #1b2638; border-bottom: 1px solid #222f42; display: flex; align-items: center; justify-content: space-between; gap: 8px; font: 700 10.5px/1.4 'JetBrains Mono', monospace; color: #c2ccd9; }
.badge { display: inline-flex; align-items: center; padding: 2px 6px; border: 1px solid #9a7838; background: rgba(154, 120, 56, .16); color: #dfb564; font: 700 10px/1.25 'JetBrains Mono', monospace; white-space: nowrap; }
.diff-body { padding: 12px; display: flex; flex-direction: column; gap: 12px; }
.diff-block { display: flex; flex-direction: column; gap: 6px; }
.diff-block-head { font: 700 11px/1.4 'JetBrains Mono', monospace; color: #dfb564; }
.diff-block--added .diff-block-head { color: #7ec4a7; }
.diff-split { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
.diff-pane { background: rgba(25, 48, 68, 0.32); border: 1px solid rgba(130, 180, 220, 0.32); padding: 10px 12px; display: flex; flex-direction: column; gap: 6px; font-size: 13px; line-height: 1.65; color: #E6EEF8; min-width: 0; }
.diff-pane-before { border-top: 2px solid #DF7B7E; }
.diff-pane-after { border-top: 2px solid #8EE0BE; }
.diff-pane-label { font: 700 10.5px/1.4 'JetBrains Mono', monospace; color: #DF7B7E; }
.diff-pane-after .diff-pane-label { color: #7EC4A7; }
.diff-text { white-space: pre-wrap; overflow-wrap: anywhere; }
.tc-old { background: rgba(158, 62, 66, 0.36); color: #FADCDF; text-decoration: line-through; text-decoration-color: #F08A8D; padding: 1px 4px; margin: 0 2px; }
.tc-new { background: rgba(66, 117, 98, 0.36); color: #E0F7EE; border-bottom: 1.5px solid #8EE0BE; padding: 1px 4px; margin: 0 2px; }
.cap { display: inline-flex; align-items: center; gap: 4px; padding: 1px 7px; margin: 0 2px; font-size: 12.5px; font-weight: 600; border: 1px solid #2f3f57; background: rgba(18, 34, 48, .72); vertical-align: baseline; }
.cap-ent { border-color: #4d7396; color: #b4d4f4; background: rgba(24, 52, 78, .65); }
.cap-evt { border-color: #9a7838; color: #f2cf82; background: rgba(110, 84, 34, .45); }
.cap-clm { border-color: #427562; color: #96e4c4; background: rgba(42, 86, 70, .5); }
.cap-obs { border-color: #64748b; color: #d4dfec; background: rgba(34, 48, 66, .68); }
.cap-tc-old { border-color: #DF7B7E; color: #FADCDF; background: rgba(138, 48, 52, 0.52); text-decoration: line-through; }
.cap-tc-new { border-color: #8EE0BE; color: #E0F7EE; background: rgba(46, 94, 76, 0.55); border-bottom: 2px solid #8EE0BE; }
.diff-line-add { padding: 8px 12px; background: rgba(66, 117, 98, 0.18); border: 1px solid rgba(126, 196, 167, 0.45); border-left: 3px solid #7EC4A7; color: #E0F7EE; font-size: 13px; line-height: 1.6; white-space: pre-wrap; }
.deleted-ghosts { display: flex; flex-direction: column; gap: 6px; }
.del-marker { padding: 6px 12px; background: rgba(158, 62, 66, 0.18); border: 1px dashed #DF7B7E; color: #FADCDF; display: flex; align-items: center; justify-content: space-between; gap: 8px; font-size: 12px; }
.del-actions { display: flex; align-items: center; gap: 6px; }
.del-ghost-block { padding: 10px 14px; background: rgba(158, 62, 66, 0.18); border: 1px solid rgba(223, 123, 126, 0.50); border-left: 3px solid #DF7B7E; color: #F7D4D6; font-size: 13.5px; line-height: 1.7; display: flex; align-items: flex-start; justify-content: space-between; gap: 10px; }
.del-ghost-block .diff-line-del { padding: 0; background: transparent; border: 0; color: inherit; line-height: inherit; flex: 1; white-space: pre-wrap; overflow-wrap: anywhere; }
.del-strike { text-decoration: line-through; text-decoration-color: #f08a8d; }
.toggle-deleted, .restore-deleted { color: #fadcdf; background: transparent; border: 1px solid #df7b7e; padding: 2px 6px; font-size: 11px; cursor: pointer; white-space: nowrap; }
.toggle-deleted:hover, .restore-deleted:hover { background: rgba(158, 62, 66, .25); }
</style>
