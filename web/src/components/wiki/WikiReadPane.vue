<script setup lang="ts">
import { computed, defineComponent, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { EvalResponse, EvalSnapshot, GroundedFact, WikiHeading, WikiReadResp } from '../../api/wiki'
import { epistemicStatusLabel } from '../../api/wiki'
import { renderWikiMarkdown, type WikiSelection } from './markdown'

const props = defineProps<{
  markdown: string
  hydration: Pick<WikiReadResp, 'entities' | 'claims' | 'links' | 'observations'>
  currentEntityId: string
  version: number
  historical: boolean
  asOfSeq: number | null
  asOfError?: string
  asOfSnapshot?: EvalSnapshot | null
  headings?: WikiHeading[]
  evalResult: EvalResponse | null
  evalBusy: boolean
  evalError?: string
  conflict?: boolean
  revalidationMessage?: string
  revalidationNeedsRetry?: boolean
}>()

const emit = defineEmits<{
  (e: 'select', selection: WikiSelection): void
  (e: 'retry-eval'): void
  (e: 'heading-active', id: string): void
}>()

const rootEl = ref<HTMLElement | null>(null)
let headingEls: HTMLElement[] = []

const ProseRenderer = defineComponent({
  name: 'WikiProseRenderer',
  setup() {
    return () =>
      renderWikiMarkdown(props.markdown, {
        hydration: props.hydration,
        currentEntityId: props.currentEntityId,
        headings: props.headings,
        onSelect: (selection) => emit('select', selection),
      })
  },
})

const facts = computed<GroundedFact[]>(() => {
  const snapshot = props.evalResult?.snapshot
  if (!snapshot) {
    return []
  }
  if (Array.isArray(snapshot.ordered_facts) && snapshot.ordered_facts.length > 0) {
    return snapshot.ordered_facts
  }
  return Object.values(snapshot.facts ?? {})
})

const historicalFacts = computed<GroundedFact[]>(() => {
  const snapshot = props.asOfSnapshot
  if (!snapshot) {
    return []
  }
  if (Array.isArray(snapshot.ordered_facts) && snapshot.ordered_facts.length > 0) {
    return snapshot.ordered_facts
  }
  return Object.values(snapshot.facts ?? {})
})

const historicalFactRows = computed(() =>
  historicalFacts.value.map((fact) => ({
    key: fact.fact_key,
    statement: `${fact.predicate}(${(fact.args ?? []).join(', ')})`,
    status: fact.status,
    statusLabel: epistemicStatusLabel(fact.status),
    supporting: new Set(fact.supporting_root_obs_ids ?? []).size,
    refuting: new Set(fact.refuting_root_obs_ids ?? []).size,
  })),
)

const HEADING_SELECTOR =
  '.wiki-prose h1[id], .wiki-prose h2[id], .wiki-prose h3[id], .wiki-prose h4[id], .wiki-prose h5[id], .wiki-prose h6[id]'

function collectHeadings(): void {
  if (!rootEl.value) {
    headingEls = []
    return
  }
  const all = Array.from(rootEl.value.querySelectorAll<HTMLElement>(HEADING_SELECTOR))
  if (Array.isArray(props.headings)) {
    const allowed = new Set(
      props.headings.filter((heading) => heading.level === 2).map((heading) => heading.id),
    )
    headingEls = all.filter((el) => allowed.has(el.id))
  } else {
    headingEls = all
  }
}

function scrollToHeading(headingId: string): boolean {
  if (headingId === '') {
    return false
  }
  if (headingEls.length === 0) {
    collectHeadings()
  }
  let target = headingEls.find((el) => el.id === headingId)
  if (
    !target &&
    Array.isArray(props.headings) &&
    props.headings.some((heading) => heading.id === headingId)
  ) {
    target = Array.from(
      rootEl.value?.querySelectorAll<HTMLElement>(HEADING_SELECTOR) ?? [],
    ).find((el) => el.id === headingId)
  }
  if (!target) {
    return false
  }
  if (typeof target.scrollIntoView === 'function') {
    target.scrollIntoView({ behavior: 'smooth', block: 'start' })
  }
  emit('heading-active', target.id)
  return true
}

defineExpose({ scrollToHeading })

function updateActiveHeading(): void {
  if (!rootEl.value) {
    return
  }
  if (headingEls.length === 0) {
    collectHeadings()
  }
  if (headingEls.length === 0) {
    return
  }
  const rootRect = rootEl.value.getBoundingClientRect()
  const rects = headingEls.map((el) => ({ el, rect: el.getBoundingClientRect() }))
  const hasLayout = rects.some(
    ({ rect }) => rect.top !== 0 || rect.bottom !== 0 || rect.height !== 0,
  )
  let active = headingEls[0]
  if (hasLayout) {
    const threshold = rootRect.top + 48
    for (const { el, rect } of rects) {
      if (rect.top <= threshold) {
        active = el
      } else {
        break
      }
    }
  } else {
    const anyOffset = headingEls.some((el) => el.offsetTop !== 0)
    if (anyOffset) {
      const scrollTop = rootEl.value.scrollTop
      for (const el of headingEls) {
        if (el.offsetTop <= scrollTop + 48) {
          active = el
        } else {
          break
        }
      }
    }
  }
  emit('heading-active', active.id)
}

function onScroll(): void {
  updateActiveHeading()
}

onMounted(() => {
  collectHeadings()
  rootEl.value?.addEventListener('scroll', onScroll, { passive: true })
  void nextTick(() => {
    collectHeadings()
    updateActiveHeading()
  })
})

onBeforeUnmount(() => {
  rootEl.value?.removeEventListener('scroll', onScroll)
})

watch(
  () => [props.markdown, props.hydration, props.headings],
  async () => {
    await nextTick()
    collectHeadings()
    updateActiveHeading()
  },
)

const factRows = computed(() =>
  facts.value.map((fact) => ({
    key: fact.fact_key,
    statement: `${fact.predicate}(${(fact.args ?? []).join(', ')})`,
    status: fact.status,
    statusLabel: epistemicStatusLabel(fact.status),
    supporting: new Set(fact.supporting_root_obs_ids ?? []).size,
    refuting: new Set(fact.refuting_root_obs_ids ?? []).size,
  })),
)

const statusCounts = computed(() => {
  const counts = { supported: 0, refuted: 0, contested: 0, unknown: 0 }
  for (const fact of facts.value) {
    switch (fact.status) {
      case 'SUPPORTED':
        counts.supported++
        break
      case 'REFUTED':
        counts.refuted++
        break
      case 'CONTESTED':
        counts.contested++
        break
      default:
        counts.unknown++
        break
    }
  }
  return counts
})
</script>

<template>
  <article ref="rootEl" class="wiki-read" data-testid="wiki-read-pane">
    <div class="wiki-read__version-bar">
      <span v-if="historical" class="wiki-read__version is-historical">
        历史回看 · 序号 #{{ asOfSeq }}（仅覆盖本目录）
      </span>
      <span v-else class="wiki-read__version">当前最新版本 · 版本号 {{ version }}</span>
    </div>

    <p v-if="historical" class="wiki-banner wiki-banner--lock" data-testid="as-of-lock-banner">
      历史回看仅覆盖本目录，切回“最新”即可恢复跨目录关联推演
    </p>
    <p v-if="asOfError" class="wiki-banner wiki-banner--error" role="alert">
      {{ asOfError }}
    </p>

    <section
      v-if="historical && asOfSnapshot"
      class="wiki-banner wiki-banner--neutral"
      data-testid="as-of-snapshot"
    >
      <header class="wiki-banner__header">
        <strong>历史序号 #{{ asOfSnapshot.as_of_seq }} · 本目录推演快照</strong>
        <span class="wiki-banner__counts">共 {{ historicalFactRows.length }} 条事实</span>
      </header>
      <ul v-if="historicalFactRows.length > 0" class="wiki-eval-facts">
        <li
          v-for="row in historicalFactRows"
          :key="row.key"
          class="wiki-eval-facts__item"
        >
          <span class="wiki-eval-facts__statement">{{ row.statement }}</span>
          <span class="wiki-eval-facts__status" :data-status="row.status">
            {{ row.statusLabel }} · 支持根证据 ×{{ row.supporting }} · 反证根证据 ×{{ row.refuting }}
          </span>
        </li>
      </ul>
      <p v-else class="wiki-eval-facts__empty">该历史序号下本目录暂无可判定结论</p>
    </section>

    <div v-if="!historical && evalBusy" class="wiki-banner wiki-banner--neutral" data-testid="eval-busy">
      正在推演关联结论…
    </div>

    <template v-if="!historical && evalResult">
      <section
        v-if="evalResult.status === 'COMPLETE'"
        class="wiki-banner wiki-banner--complete"
        data-testid="eval-complete"
      >
        <header class="wiki-banner__header">
          <strong>关联推演完成</strong>
          <span class="wiki-banner__counts">
            已证实 {{ statusCounts.supported }} · 已证伪 {{ statusCounts.refuted }} · 存在争议
            {{ statusCounts.contested }} · 待确认 {{ statusCounts.unknown }}
          </span>
        </header>
        <ul v-if="factRows.length > 0" class="wiki-eval-facts">
          <li v-for="row in factRows" :key="row.key" class="wiki-eval-facts__item">
            <span class="wiki-eval-facts__statement">{{ row.statement }}</span>
            <span class="wiki-eval-facts__status" :data-status="row.status">
              {{ row.statusLabel }} · 支持根证据 ×{{ row.supporting }} · 反证根证据 ×{{ row.refuting }}
            </span>
          </li>
        </ul>
        <p v-else class="wiki-eval-facts__empty">本次范围内暂无可判定结论</p>
      </section>

      <section
        v-else-if="evalResult.status === 'INCOMPLETE_BUDGET_EXCEEDED'"
        class="wiki-banner wiki-banner--warning"
        data-testid="eval-incomplete"
      >
        当前关联范围超出单次快速推演上限（2000 事实 / 256 实体 / 5 秒），结果可能不完整（未查全所有反证）
      </section>

      <section
        v-else-if="evalResult.status === 'DELEGATED_TO_NIB'"
        class="wiki-banner wiki-banner--neutral"
        data-testid="eval-delegated"
      >
        已交由后台深度推演（任务号 #{{ evalResult.delegation_task_id || '处理中' }}），完成后将自动校验权限与最新数据并刷新
      </section>

      <section v-else class="wiki-banner wiki-banner--neutral" data-testid="eval-unknown">
        推演状态已更新，请稍后查看结果
      </section>
    </template>

    <section
      v-if="!historical && conflict"
      class="wiki-banner wiki-banner--warning"
      data-testid="eval-conflict"
    >
      <span>内容刚刚更新，请重新推演以获取最新结论。</span>
      <button type="button" class="wiki-banner__action" data-testid="eval-retry" @click="emit('retry-eval')">
        重新推演
      </button>
    </section>

    <section
      v-if="!historical && evalError"
      class="wiki-banner wiki-banner--error"
      data-testid="eval-error"
      role="alert"
    >
      {{ evalError }}
    </section>

    <section
      v-if="!historical && revalidationMessage"
      class="wiki-banner wiki-banner--neutral"
      data-testid="eval-revalidation"
    >
      <span>{{ revalidationMessage }}</span>
      <button
        v-if="revalidationNeedsRetry"
        type="button"
        class="wiki-banner__action"
        data-testid="eval-retry"
        @click="emit('retry-eval')"
      >
        重新计算
      </button>
    </section>

    <p
      v-if="historical && markdown.trim() !== ''"
      class="wiki-banner wiki-banner--lock"
      data-testid="historical-prose-context"
    >
      当前上下文：以下正文为最新版本内容，不代表所选历史序号 #{{ asOfSeq }} 的历史正文；历史结论以上方本目录快照为准。
    </p>
    <div class="wiki-read__prose-frame">
      <ProseRenderer />
    </div>
  </article>
</template>

<style scoped>
.wiki-read {
  min-width: 0;
  padding: 20px 32px 48px;
  display: flex;
  flex-direction: column;
  gap: 12px;
  overflow-y: auto;
  background: var(--erya-bg-void);
}

.wiki-read__version-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 11px;
  color: var(--erya-text-muted);
  border-bottom: 1px solid var(--erya-border-subtle);
  padding-bottom: 8px;
}

.wiki-read__version {
  font-family: var(--erya-font-mono);
  letter-spacing: 0.04em;
}

.wiki-read__version.is-historical {
  color: #d9c18e;
}

.wiki-banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 12px;
  font-size: 12px;
  line-height: 1.55;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-surface);
  color: var(--erya-text-primary);
}

.wiki-banner--lock {
  border-color: var(--erya-signal-amber);
  background: rgba(154, 120, 56, 0.14);
  color: #e2cb9b;
  flex-direction: column;
  align-items: flex-start;
}

.wiki-banner--warning {
  border-color: var(--erya-signal-amber);
  background: rgba(154, 120, 56, 0.16);
  color: #e2cb9b;
}

.wiki-banner--error {
  border-color: var(--erya-signal-crimson);
  background: rgba(158, 62, 66, 0.16);
  color: #e4b6b8;
}

.wiki-banner--complete {
  border-color: var(--erya-signal-sage);
  background: rgba(66, 117, 98, 0.14);
  flex-direction: column;
  align-items: stretch;
  gap: 8px;
}

.wiki-banner--neutral {
  border-color: var(--erya-border-strong);
  color: var(--erya-text-secondary);
}

.wiki-banner__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.wiki-banner__counts {
  font-size: 11px;
  color: var(--erya-text-secondary);
}

.wiki-banner__action {
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  font-size: 12px;
  padding: 4px 9px;
  cursor: pointer;
  white-space: nowrap;
}

.wiki-banner__action:hover {
  border-color: var(--erya-signal-ice);
}

.wiki-eval-facts {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.wiki-eval-facts__item {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding-top: 6px;
  border-top: 1px solid var(--erya-border-subtle);
  font-size: 12px;
}

.wiki-eval-facts__statement {
  color: var(--erya-text-primary);
  font-family: var(--erya-font-mono);
}

.wiki-eval-facts__status {
  color: var(--erya-text-secondary);
  font-size: 11px;
}

.wiki-eval-facts__empty {
  margin: 0;
  font-size: 12px;
  color: var(--erya-text-secondary);
}

.wiki-read__prose-frame {
  max-width: 760px;
  width: 100%;
}

.wiki-read :deep(.wiki-prose) {
  color: var(--erya-text-primary);
  font-family: var(--erya-font-body);
  font-size: 15px;
  line-height: 1.75;
  border: 0;
  outline: 0;
  background: transparent;
}

.wiki-read :deep(.wiki-prose h1),
.wiki-read :deep(.wiki-prose h2),
.wiki-read :deep(.wiki-prose h3) {
  font-family: var(--erya-font-display);
  color: var(--erya-text-primary);
  line-height: 1.3;
  scroll-margin-top: 12px;
}

.wiki-read :deep(.wiki-prose h1) {
  font-size: 26px;
  margin: 0 0 16px;
}

.wiki-read :deep(.wiki-prose h2) {
  font-size: 20px;
  margin: 28px 0 12px;
  padding-bottom: 6px;
  border-bottom: 1px solid var(--erya-border-subtle);
}

.wiki-read :deep(.wiki-prose h3) {
  font-size: 16px;
  margin: 20px 0 8px;
}

.wiki-read :deep(.wiki-prose p) {
  margin: 0 0 12px;
}

.wiki-read :deep(.wiki-prose blockquote) {
  margin: 12px 0;
  padding: 4px 14px;
  border-left: 2px solid var(--erya-border-strong);
  color: var(--erya-text-secondary);
}

.wiki-read :deep(.wiki-prose pre.wiki-code) {
  background: var(--erya-bg-inset);
  border: 1px solid var(--erya-border-subtle);
  padding: 12px;
  overflow-x: auto;
  font-family: var(--erya-font-mono);
  font-size: 12px;
  line-height: 1.6;
}

.wiki-read :deep(.wiki-inline-code) {
  background: var(--erya-bg-inset);
  border: 1px solid var(--erya-border-subtle);
  padding: 1px 4px;
  font-family: var(--erya-font-mono);
  font-size: 0.88em;
}

.wiki-read :deep(.wiki-capsule) {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  border: 1px solid var(--erya-border-strong);
  border-left: 3px solid var(--erya-sig-ice-hi);
  border-radius: 0;
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  font-family: var(--erya-font-body);
  font-size: 0.9em;
  font-weight: 500;
  line-height: 1.38;
  padding: 1px 7px;
  margin: 0 2px;
  cursor: pointer;
  vertical-align: baseline;
  transition: border-color 120ms ease, background-color 120ms ease;
}

.wiki-read :deep(.wiki-capsule:hover) {
  border-color: var(--erya-sig-ice-hi);
  background: rgba(77, 115, 150, 0.16);
}

.wiki-read :deep(.wiki-capsule.is-negative) {
  border-color: var(--erya-signal-crimson);
  border-left-color: var(--erya-sig-crimson-hi);
  background: var(--erya-signal-crimson-tint);
  color: var(--erya-sig-crimson-hi);
}

.wiki-read :deep(.wiki-capsule--redacted) {
  cursor: default;
  border-style: dashed;
  border-left: 3px dashed var(--erya-neutral-slate);
  background: rgba(100, 116, 139, 0.12);
  color: var(--erya-text-muted);
}

.wiki-read :deep(.wiki-capsule.is-supported) {
  border-color: #365e4f;
  border-left-color: var(--erya-sig-sage-hi);
  background: rgba(66, 117, 98, 0.14);
}

.wiki-read :deep(.wiki-capsule.is-contested) {
  border-color: var(--erya-signal-amber);
  border-left-color: var(--erya-sig-amber-hi);
  background: rgba(154, 120, 56, 0.14);
}

.wiki-read :deep(.wiki-capsule.is-refuted) {
  border-color: var(--erya-signal-crimson);
  border-left-color: var(--erya-sig-crimson-hi);
  background: var(--erya-signal-crimson-tint);
}

.wiki-read :deep(.wiki-capsule__status) {
  font-family: var(--erya-font-mono);
  font-size: 0.82em;
  color: var(--erya-text-secondary);
}

.wiki-read :deep(.wiki-glyph) {
  color: var(--erya-sig-ice-hi);
  font-weight: 700;
}

.wiki-read :deep(.wiki-capsule.is-negative .wiki-glyph) {
  color: var(--erya-sig-crimson-hi);
}

.wiki-read :deep(.wiki-obs-ref) {
  font-family: var(--erya-font-mono);
  font-size: 0.75em;
  vertical-align: super;
  line-height: 0;
}

.wiki-read :deep(.wiki-capsule--obs) {
  border: 0;
  background: transparent;
  color: var(--erya-signal-ice);
  padding: 0 2px;
}

.wiki-read :deep(.wiki-link) {
  color: var(--erya-signal-ice);
}

.wiki-read :deep(.wiki-link--blocked) {
  color: var(--erya-text-secondary);
}
</style>
