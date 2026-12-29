<script setup lang="ts">
import { computed, ref } from 'vue'
import type { WikiHeading } from '../../api/wiki'
import type { ScopeMode } from '../../api/wiki'

const props = defineProps<{
  headings: WikiHeading[]
  historical: boolean
  asOfSeq: number | null
  evalBusy: boolean
  evalError?: string
  activeHeadingId?: string
}>()

const emit = defineEmits<{
  (e: 'select-heading', id: string): void
  (e: 'apply-as-of', seq: number): void
  (e: 'back-to-latest'): void
  (e: 'run-eval', payload: { mode: ScopeMode; maxHops: number }): void
  (e: 'expand-graph'): void
}>()

const h2Headings = computed(() => props.headings.filter((heading) => heading.level === 2))
const asOfInput = ref<string | number>('')
const evalMode = ref<ScopeMode>('ROOTS')
const evalHops = ref(3)

function applyAsOf(): void {
  const parsed = Number.parseInt(String(asOfInput.value ?? '').trim(), 10)
  if (!Number.isFinite(parsed) || parsed < 0) {
    return
  }
  emit('apply-as-of', parsed)
}

function runEval(): void {
  if (props.historical || props.evalBusy) {
    return
  }
  const hops = Number.isFinite(Number(evalHops.value))
    ? Math.min(6, Math.max(0, Math.trunc(Number(evalHops.value))))
    : 3
  emit('run-eval', { mode: evalMode.value, maxHops: hops })
}
</script>

<template>
  <aside class="wiki-toc" aria-label="词条目录与推演控制">
    <section class="wiki-toc__section">
      <button
        type="button"
        class="wiki-toc__button wiki-toc__button--primary"
        data-testid="toc-expand-graph"
        @click="emit('expand-graph')"
      >
        ⬡ 在关联图谱中展开
      </button>
    </section>

    <section class="wiki-toc__section">
      <h2 class="wiki-toc__title">目录</h2>
      <nav v-if="h2Headings.length > 0" class="wiki-toc__nav">
        <button
          v-for="heading in h2Headings"
          :key="heading.id"
          type="button"
          class="wiki-toc__link"
          :class="{ 'is-active': activeHeadingId === heading.id }"
          :data-heading-id="heading.id"
          @click="emit('select-heading', heading.id)"
        >
          {{ heading.text }}
        </button>
      </nav>
      <p v-else class="wiki-toc__hint">暂无二级标题</p>
    </section>

    <section class="wiki-toc__section">
      <h2 class="wiki-toc__title">历史回看（版本序号）</h2>
      <p v-if="historical" class="wiki-toc__asof-active">
        正在查看历史序号 #{{ asOfSeq }}，仅覆盖本目录。
      </p>
      <form class="wiki-toc__asof-form" @submit.prevent="applyAsOf">
        <input
          v-model="asOfInput"
          type="number"
          min="0"
          class="wiki-toc__input"
          data-testid="as-of-seq"
          placeholder="输入历史序号"
          aria-label="历史序号"
        />
        <button type="submit" class="wiki-toc__button" data-testid="apply-as-of">
          查看此历史版本
        </button>
      </form>
      <button
        v-if="historical"
        type="button"
        class="wiki-toc__button wiki-toc__button--ghost"
        data-testid="back-to-latest"
        @click="emit('back-to-latest')"
      >
        切回最新
      </button>
      <p v-if="historical" class="wiki-toc__lock">
        历史回看仅覆盖本目录，切回“最新”即可恢复跨目录关联推演
      </p>
    </section>

    <section class="wiki-toc__section">
      <h2 class="wiki-toc__title">关联推演</h2>
      <label class="wiki-toc__field">
        <span>范围</span>
        <select v-model="evalMode" class="wiki-toc__input" data-testid="eval-mode">
          <option value="ROOTS">以本词条为中心</option>
          <option value="DIRECTORY">本目录范围</option>
        </select>
      </label>
      <label class="wiki-toc__field">
        <span>扩展跳数（0–6）</span>
        <input
          v-model.number="evalHops"
          type="number"
          min="0"
          max="6"
          class="wiki-toc__input"
          data-testid="eval-hops"
        />
      </label>
      <p class="wiki-toc__budget">预算上限：2000 事实 / 256 实体 / 5 秒</p>
      <button
        type="button"
        class="wiki-toc__button wiki-toc__button--primary"
        data-testid="eval-run"
        :disabled="historical || evalBusy"
        :title="historical ? '历史回看状态下不可跨目录推演' : '在预算范围内推演关联结论'"
        @click="runEval"
      >
        {{ evalBusy ? '推演中…' : '推演关联' }}
      </button>
      <p v-if="evalError" class="wiki-toc__error">{{ evalError }}</p>
    </section>
  </aside>
</template>

<style scoped>
.wiki-toc {
  width: 196px;
  flex: 0 0 196px;
  border-right: 1px solid var(--erya-border-subtle);
  padding: 14px 12px;
  display: flex;
  flex-direction: column;
  gap: 18px;
  overflow-y: auto;
  background: var(--erya-bg-surface);
}

.wiki-toc__section {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.wiki-toc__title {
  margin: 0;
  font-family: var(--erya-font-display);
  font-size: 11px;
  letter-spacing: 0.12em;
  text-transform: uppercase;
  color: var(--erya-text-muted);
  font-weight: 600;
}

.wiki-toc__nav {
  display: flex;
  flex-direction: column;
  border-left: 1px solid var(--erya-border-subtle);
}

.wiki-toc__link {
  border: 0;
  border-left: 2px solid transparent;
  background: transparent;
  color: var(--erya-text-secondary);
  font-family: var(--erya-font-body);
  font-size: 12px;
  text-align: left;
  padding: 5px 8px;
  margin-left: -1px;
  cursor: pointer;
  line-height: 1.4;
}

.wiki-toc__link:hover {
  color: var(--erya-text-primary);
}

.wiki-toc__link.is-active {
  border-left-color: var(--erya-signal-ice);
  color: var(--erya-text-primary);
}

.wiki-toc__hint {
  margin: 0;
  font-size: 12px;
  color: var(--erya-text-muted);
}

.wiki-toc__asof-form {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.wiki-toc__field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 12px;
  color: var(--erya-text-secondary);
}

.wiki-toc__input {
  background: var(--erya-bg-inset);
  border: 1px solid var(--erya-border-subtle);
  color: var(--erya-text-primary);
  font-family: var(--erya-font-body);
  font-size: 12px;
  padding: 5px 7px;
}

.wiki-toc__button {
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  font-family: var(--erya-font-body);
  font-size: 12px;
  padding: 6px 8px;
  cursor: pointer;
}

.wiki-toc__button:hover:not(:disabled) {
  border-color: var(--erya-signal-ice);
}

.wiki-toc__button:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}

.wiki-toc__button--primary {
  border-color: var(--erya-signal-ice);
  color: #dbe7f3;
}

.wiki-toc__button--ghost {
  background: transparent;
}

.wiki-toc__budget {
  margin: 0;
  font-size: 11px;
  color: var(--erya-text-muted);
  line-height: 1.5;
}

.wiki-toc__lock {
  margin: 0;
  border-left: 2px solid var(--erya-signal-amber);
  padding-left: 8px;
  font-size: 11px;
  line-height: 1.5;
  color: #d9c18e;
}

.wiki-toc__asof-active {
  margin: 0;
  font-size: 11px;
  color: #d9c18e;
}

.wiki-toc__error {
  margin: 0;
  font-size: 11px;
  color: #d9a0a3;
}
</style>
