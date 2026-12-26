<script setup lang="ts">
import type { ObjectKind } from '../../api/stage7'

export type ObjectKindFilterValue = 'all' | ObjectKind

interface KindPillSpec {
  value: ObjectKindFilterValue
  symbol: string
  label: string
}

const KIND_PILLS: readonly KindPillSpec[] = [
  { value: 'all', symbol: '◈', label: '全部' },
  { value: 'entity', symbol: '⬡', label: '实体' },
  { value: 'event', symbol: '⚡', label: '事件' },
  { value: 'type', symbol: '⊞', label: '类型' },
  { value: 'process_definition', symbol: '▣', label: '过程定义' },
  { value: 'process_instance', symbol: '▤', label: '过程实例' },
] as const

const props = withDefaults(
  defineProps<{
    modelValue: ObjectKindFilterValue
    counts?: Partial<Record<ObjectKindFilterValue, number>>
  }>(),
  {
    modelValue: 'all',
    counts: () => ({}),
  },
)

const emit = defineEmits<{
  'update:modelValue': [value: ObjectKindFilterValue]
}>()

function countFor(kind: ObjectKindFilterValue): number | null {
  const value = props.counts?.[kind]
  return typeof value === 'number' && Number.isFinite(value) ? value : null
}

function selectKind(kind: ObjectKindFilterValue): void {
  emit('update:modelValue', kind)
}
</script>

<template>
  <div
    class="space-kind-filter"
    data-testid="space-object-kind-filter"
    role="group"
    aria-label="按对象种类筛选"
  >
    <button
      v-for="pill in KIND_PILLS"
      :key="pill.value"
      type="button"
      class="space-kind-pill"
      :class="{ 'is-active': modelValue === pill.value }"
      :data-testid="`space-kind-pill-${pill.value}`"
      :aria-pressed="modelValue === pill.value"
      @click="selectKind(pill.value)"
    >
      <span class="space-kind-pill__sym" aria-hidden="true">{{ pill.symbol }}</span>
      <span class="space-kind-pill__label">{{ pill.label }}</span>
      <span
        v-if="countFor(pill.value) !== null"
        class="space-kind-pill__count"
        :data-testid="`space-kind-count-${pill.value}`"
      >
        {{ countFor(pill.value) }}
      </span>
    </button>
  </div>
</template>

<style scoped>
.space-kind-filter {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  padding: 8px 12px 0;
}

.space-kind-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  border: 1px solid var(--erya-border-strong, #2f3f57);
  background: var(--erya-bg-inset, #121a26);
  color: var(--erya-text-secondary, #8c9bae);
  font-family: var(--erya-font-body, sans-serif);
  font-size: 12px;
  font-weight: 500;
  padding: 4px 10px;
  cursor: pointer;
}

.space-kind-pill:hover {
  background: var(--erya-bg-elevated, #1b2638);
  color: var(--erya-text-primary, #c2ccd9);
}

.space-kind-pill.is-active {
  border-color: var(--erya-signal-ice, #4d7396);
  background: rgba(77, 115, 150, 0.16);
  color: var(--erya-text-primary, #c2ccd9);
  font-weight: 600;
}

.space-kind-pill__count {
  font-family: var(--erya-font-mono, monospace);
  font-variant-numeric: tabular-nums;
  font-size: 11px;
  color: var(--erya-text-muted, #8394a9);
}
</style>
