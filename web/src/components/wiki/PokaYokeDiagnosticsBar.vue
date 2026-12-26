<script setup lang="ts">
import { computed } from 'vue'
import type { PokaYokeDiagnostic } from './ProcessStateMachineSvg.vue'

export interface DiagnosticJumpPayload {
  line: number
  col: number
  utf16_offset: number
  diagnostic: PokaYokeDiagnostic
}

const props = withDefaults(
  defineProps<{
    diagnostics: PokaYokeDiagnostic[]
    publishable?: boolean | null
    activeIndex?: number | null
  }>(),
  {
    publishable: null,
    activeIndex: null,
  },
)

const emit = defineEmits<{
  (e: 'jump', payload: DiagnosticJumpPayload): void
}>()

const AXIS_LABELS: Record<number, string> = {
  1: '轴 1 · 语法闭合',
  2: '轴 2 · 引用完整',
  3: '轴 3 · 拓扑完备',
  4: '轴 4 · 守卫竞争防呆',
}

const axisSummaries = computed(() => {
  return [1, 2, 3, 4].map((axis) => {
    const items = props.diagnostics.filter((d) => d.axis === axis)
    const errors = items.filter((d) => d.severity === 'error').length
    const warnings = items.length - errors
    return {
      axis,
      label: AXIS_LABELS[axis],
      total: items.length,
      errors,
      warnings,
      status: errors > 0 ? 'error' : warnings > 0 ? 'warning' : 'ok',
    }
  })
})

const publishableState = computed<'true' | 'false' | 'unknown'>(() => {
  if (props.diagnostics.some((d) => d.severity === 'error') || props.publishable === false) {
    return 'false'
  }
  if (props.publishable === true) {
    return 'true'
  }
  return 'unknown'
})

const hasBlockingError = computed(() => publishableState.value === 'false')

const verdictLabel = computed(() => {
  if (publishableState.value === 'false') {
    return '存在阻断诊断'
  }
  if (publishableState.value === 'true') {
    return '四轴防呆通过 · 可发布'
  }
  return '诊断状态同步中'
})

function jumpToDiagnostic(diag: PokaYokeDiagnostic): void {
  const pos = diag.position ?? { line: 1, col: 1, utf16_offset: 0 }
  emit('jump', {
    line: Math.max(1, pos.line || 1),
    col: Math.max(1, pos.col || 1),
    utf16_offset: Math.max(0, pos.utf16_offset || 0),
    diagnostic: diag,
  })
}
</script>

<template>
  <section
    class="pokayoke-bar"
    :class="{ 'is-blocking': hasBlockingError }"
    aria-label="四轴静态防呆诊断条"
    data-testid="pokayoke-diagnostics-bar"
  >
    <div class="pokayoke-bar__summary">
      <span
        class="pokayoke-bar__verdict"
        :data-publishable="publishableState"
        data-testid="pokayoke-publishable-badge"
      >
        {{ verdictLabel }}
      </span>
      <div class="pokayoke-bar__axes">
        <span
          v-for="item in axisSummaries"
          :key="`axis-${item.axis}`"
          class="pokayoke-axis-chip"
          :class="`is-${item.status}`"
          :data-testid="`pokayoke-axis-${item.axis}`"
          :data-axis-status="item.status"
        >
          <span>{{ item.label }}</span>
          <strong class="pokayoke-axis-chip__count">
            {{ item.total === 0 ? '✓' : item.total }}
          </strong>
        </span>
      </div>
    </div>

    <ul
      v-if="diagnostics.length > 0"
      class="pokayoke-bar__list"
      data-testid="pokayoke-diagnostics-list"
    >
      <li
        v-for="(diag, index) in diagnostics"
        :key="`${diag.axis}-${diag.code}-${diag.position?.line ?? 0}-${diag.position?.col ?? 0}-${index}`"
        class="pokayoke-bar__row"
      >
        <button
          type="button"
          class="pokayoke-diag-btn"
          :class="[
            `is-${diag.severity === 'error' ? 'error' : 'warning'}`,
            { 'is-active': activeIndex === index },
          ]"
          :data-testid="`pokayoke-diag-${index}`"
          :data-diag-axis="diag.axis"
          :data-diag-code="diag.code"
          :data-diag-severity="diag.severity"
          :data-diag-line="diag.position?.line ?? 1"
          :data-diag-col="diag.position?.col ?? 1"
          @click="jumpToDiagnostic(diag)"
        >
          <span class="pokayoke-diag-btn__axis">轴 {{ diag.axis }}</span>
          <span class="pokayoke-diag-btn__sev">
            {{ diag.severity === 'error' ? 'ERROR' : 'WARN' }}
          </span>
          <code class="pokayoke-diag-btn__code">{{ diag.code }}</code>
          <span class="pokayoke-diag-btn__msg">{{ diag.message }}</span>
          <span
            v-if="diag.counterexample"
            class="pokayoke-diag-btn__ce"
            data-testid="pokayoke-diag-counterexample"
          >
            反例: {{ diag.counterexample }}
          </span>
          <span class="pokayoke-diag-btn__loc">
            L{{ diag.position?.line ?? 1 }}:C{{ diag.position?.col ?? 1 }}
          </span>
        </button>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.pokayoke-bar {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 6px 10px;
  background: var(--erya-bg-surface, #151e2c);
  border: 1px solid var(--erya-border-subtle, #222f42);
  border-radius: 0;
  font-size: 12px;
  color: var(--erya-text-primary, #c2ccd9);
}

.pokayoke-bar.is-blocking {
  border-color: var(--erya-signal-crimson, #9e3e42);
}

.pokayoke-bar__summary {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.pokayoke-bar__verdict {
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
  font-weight: 700;
  padding: 2px 6px;
  border: 1px solid var(--erya-signal-sage, #427562);
  background: var(--erya-signal-sage-tint, rgba(66, 117, 98, 0.12));
  color: #6ec29e;
}

.pokayoke-bar__verdict[data-publishable='false'] {
  border-color: var(--erya-signal-crimson, #9e3e42);
  background: var(--erya-signal-crimson-tint, rgba(158, 62, 66, 0.14));
  color: #e07a7e;
}

.pokayoke-bar__verdict[data-publishable='unknown'] {
  border-color: var(--erya-border-strong, #2f3f57);
  background: var(--erya-bg-inset, #121a26);
  color: var(--erya-text-secondary, #8c9bae);
}

.pokayoke-bar__axes {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.pokayoke-axis-chip {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 2px 6px;
  border: 1px solid var(--erya-border-strong, #2f3f57);
  background: var(--erya-bg-inset, #121a26);
  color: var(--erya-text-secondary, #8c9bae);
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
}

.pokayoke-axis-chip.is-ok .pokayoke-axis-chip__count {
  color: #6ec29e;
}

.pokayoke-axis-chip.is-warning {
  border-color: var(--erya-signal-amber, #9a7838);
  color: #d9b266;
}

.pokayoke-axis-chip.is-error {
  border-color: var(--erya-signal-crimson, #9e3e42);
  color: #e07a7e;
}

.pokayoke-bar__list {
  margin: 0;
  padding: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: 4px;
  max-height: 150px;
  overflow-y: auto;
}

.pokayoke-bar__row {
  margin: 0;
}

.pokayoke-diag-btn {
  width: 100%;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  padding: 5px 8px;
  border: 1px solid var(--erya-border-subtle, #222f42);
  border-radius: 0;
  background: var(--erya-bg-inset, #121a26);
  color: var(--erya-text-primary, #c2ccd9);
  text-align: left;
  cursor: pointer;
  font-size: 12px;
}

.pokayoke-diag-btn:hover,
.pokayoke-diag-btn.is-active {
  border-color: var(--erya-signal-ice, #4d7396);
  background: rgba(77, 115, 150, 0.14);
}

.pokayoke-diag-btn.is-error {
  border-left: 3px solid var(--erya-signal-crimson, #9e3e42);
}

.pokayoke-diag-btn.is-warning {
  border-left: 3px solid var(--erya-signal-amber, #9a7838);
}

.pokayoke-diag-btn__axis,
.pokayoke-diag-btn__sev,
.pokayoke-diag-btn__code,
.pokayoke-diag-btn__loc {
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
}

.pokayoke-diag-btn__sev {
  font-weight: 700;
}

.pokayoke-diag-btn.is-error .pokayoke-diag-btn__sev {
  color: #e07a7e;
}

.pokayoke-diag-btn.is-warning .pokayoke-diag-btn__sev {
  color: #d9b266;
}

.pokayoke-diag-btn__msg {
  flex: 1 1 200px;
  color: var(--erya-text-primary, #c2ccd9);
}

.pokayoke-diag-btn__ce {
  padding: 1px 5px;
  border: 1px solid var(--erya-signal-amber, #9a7838);
  background: var(--erya-signal-amber-tint, rgba(154, 120, 56, 0.12));
  color: #d9b266;
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
}

.pokayoke-diag-btn__loc {
  margin-left: auto;
  color: var(--erya-text-secondary, #8c9bae);
}
</style>
