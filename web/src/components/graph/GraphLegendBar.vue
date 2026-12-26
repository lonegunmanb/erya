<script setup lang="ts">
import { computed } from 'vue'
import type { GraphGlyphKind } from './GraphCanvas.vue'

interface LegendItemSpec {
  kind: GraphGlyphKind
  symbol: string
  label: string
  summary: string
}

const LEGEND_ITEMS: readonly LegendItemSpec[] = [
  { kind: 'entity', symbol: '⬡', label: '实体', summary: '持久词条（⇄ 自动同意关联）' },
  { kind: 'event', symbol: '⚡', label: '事件', summary: '燕尾旗发生体事件' },
  { kind: 'type', symbol: '⊞', label: '类型', summary: 'UML «type» 同类隔离' },
  { kind: 'process_definition', symbol: '▣', label: '过程定义', summary: '双竖壁流程蓝图' },
  { kind: 'process_instance', symbol: '▤', label: '过程实例', summary: '状态条下划线实例卡' },
  { kind: 'claim', symbol: '◇', label: '声明/关系', summary: '已生效 / 待审 / 已断开' },
  { kind: 'observation', symbol: '◉', label: '原始依据', summary: '文档链接 / 音视频' },
] as const

const props = withDefaults(
  defineProps<{
    hiddenKinds?: ReadonlyArray<GraphGlyphKind>
  }>(),
  {
    hiddenKinds: () => [],
  },
)

const emit = defineEmits<{
  close: []
  'toggle-kind': [kind: GraphGlyphKind]
  'update:hiddenKinds': [hiddenKinds: GraphGlyphKind[]]
}>()

const hiddenSet = computed(() => new Set<GraphGlyphKind>(props.hiddenKinds ?? []))

function isVisible(kind: GraphGlyphKind): boolean {
  return !hiddenSet.value.has(kind)
}

function toggleKind(kind: GraphGlyphKind): void {
  const next = new Set<GraphGlyphKind>(hiddenSet.value)
  if (next.has(kind)) {
    next.delete(kind)
  } else {
    next.add(kind)
  }
  emit('toggle-kind', kind)
  emit('update:hiddenKinds', Array.from(next))
}
</script>

<template>
  <section class="graph-legend" data-testid="graph-legend" aria-label="图元说明">
    <div class="graph-legend__header">
      <span class="graph-legend__title">ⓘ 图元说明（点击可按类型显隐）</span>
      <button
        type="button"
        class="graph-legend__close"
        data-testid="legend-close"
        aria-label="收起图例"
        @click="$emit('close')"
      >
        ✕
      </button>
    </div>

    <div class="graph-legend__grid" role="group" aria-label="按图元类型显隐">
      <button
        v-for="item in LEGEND_ITEMS"
        :key="item.kind"
        type="button"
        class="graph-legend__item"
        :class="{ 'is-hidden': !isVisible(item.kind) }"
        :data-testid="`legend-toggle-${item.kind}`"
        :data-legend-kind="item.kind"
        :data-active="isVisible(item.kind) ? 'true' : 'false'"
        :aria-pressed="isVisible(item.kind)"
        @click="toggleKind(item.kind)"
      >
        <svg
          class="graph-legend__glyph"
          :data-testid="`legend-svg-${item.kind}`"
          width="28"
          height="24"
          viewBox="-15 -12 30 24"
          aria-hidden="true"
        >
          <!-- 1. Entity: 6-edge hexagon -->
          <polygon
            v-if="item.kind === 'entity'"
            points="0,-10 8.7,-5 8.7,5 0,10 -8.7,5 -8.7,-5"
            fill="rgba(127,176,138,0.14)"
            stroke="var(--erya-signal-sage, #7fb08a)"
            stroke-width="1.6"
          />

          <!-- 2. Event: 5-edge swallowtail flag + lightning -->
          <template v-else-if="item.kind === 'event'">
            <polygon
              points="-11,-8 11,-8 6,0 11,8 -11,8"
              fill="rgba(214,168,75,0.14)"
              stroke="var(--erya-signal-amber, #d6a84b)"
              stroke-width="1.5"
            />
            <text x="-2" y="3.5" text-anchor="middle" font-size="9" fill="#d6a84b">⚡</text>
          </template>

          <!-- 3. Type: 4-edge UML compartment box -->
          <template v-else-if="item.kind === 'type'">
            <polygon
              points="-12,-9 12,-9 12,9 -12,9"
              fill="rgba(77,115,150,0.14)"
              stroke="var(--erya-signal-ice, #7aa7c7)"
              stroke-width="1.5"
            />
            <line x1="-12" y1="-2" x2="12" y2="-2" stroke="var(--erya-signal-ice, #7aa7c7)" stroke-width="1.1" />
          </template>

          <!-- 4. Process Definition: 4-edge double-wall blueprint -->
          <template v-else-if="item.kind === 'process_definition'">
            <polygon
              points="-12,-9 12,-9 12,9 -12,9"
              fill="rgba(77,115,150,0.14)"
              stroke="var(--erya-signal-ice, #7aa7c7)"
              stroke-width="1.5"
            />
            <line x1="-8" y1="-9" x2="-8" y2="9" stroke="var(--erya-signal-ice, #7aa7c7)" stroke-width="1.1" />
            <line x1="8" y1="-9" x2="8" y2="9" stroke="var(--erya-signal-ice, #7aa7c7)" stroke-width="1.1" />
          </template>

          <!-- 5. Process Instance: 4-edge status-bar underlined card -->
          <template v-else-if="item.kind === 'process_instance'">
            <polygon
              points="-12,-9 12,-9 12,9 -12,9"
              fill="rgba(66,117,98,0.16)"
              stroke="var(--erya-signal-sage, #7fb08a)"
              stroke-width="1.5"
            />
            <line x1="-10" y1="-8" x2="-10" y2="8" stroke="var(--erya-signal-sage, #7fb08a)" stroke-width="2.6" />
            <line x1="-5" y1="3" x2="8" y2="3" stroke="var(--erya-text-primary, #c2ccd9)" stroke-width="1.2" />
          </template>

          <!-- 6. Claim: 4-edge diamond -->
          <polygon
            v-else-if="item.kind === 'claim'"
            points="0,-9 9,0 0,9 -9,0"
            fill="rgba(127,176,138,0.14)"
            stroke="var(--erya-signal-sage, #7fb08a)"
            stroke-width="1.6"
          />

          <!-- 7. Observation: circle + center dot -->
          <template v-else>
            <circle
              r="7.5"
              fill="rgba(127,176,138,0.2)"
              stroke="var(--erya-signal-sage, #7fb08a)"
              stroke-width="1.5"
            />
            <circle r="2.4" fill="var(--erya-signal-sage, #7fb08a)" />
          </template>
        </svg>
        <span class="graph-legend__text">
          <strong>{{ item.symbol }} {{ item.label }}</strong>
          <small>{{ item.summary }}</small>
        </span>
      </button>
    </div>

    <p class="graph-legend__hint">
      <strong>+</strong> 增量展开（已有节点坐标冻结，类型节点遵守同类隔离不展开） · <strong>−</strong> 收起子树 · <strong>⬡⊘</strong> 无权查看哑对象 · 全直线无交叉拖拽
    </p>
  </section>
</template>

<style scoped>
.graph-legend {
  border: 1px solid var(--erya-border-subtle, #222f42);
  background: var(--erya-bg-surface, #151e2c);
  padding: 5px 10px;
  font-size: 11px;
  color: var(--erya-text-secondary, #8c9bae);
}

.graph-legend__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 4px;
}

.graph-legend__title {
  font-family: var(--erya-font-display, sans-serif);
  color: var(--erya-text-primary, #c2ccd9);
  font-size: 11.5px;
  letter-spacing: 0.04em;
  font-weight: 600;
}

.graph-legend__close {
  border: none;
  background: transparent;
  color: var(--erya-text-muted, #8394a9);
  cursor: pointer;
  font-size: 12px;
  padding: 0 4px;
}

.graph-legend__grid {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 5px 6px;
}

.graph-legend__item {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  text-align: left;
  border: 1px solid var(--erya-border-subtle, #222f42);
  background: var(--erya-bg-inset, #121a26);
  color: var(--erya-text-secondary, #8c9bae);
  padding: 2px 7px;
  cursor: pointer;
  line-height: 1.25;
  font-family: var(--erya-font-body, sans-serif);
}

.graph-legend__item:hover {
  border-color: var(--erya-border-strong, #2f3f57);
  background: var(--erya-bg-elevated, #1b2638);
}

.graph-legend__item.is-hidden {
  opacity: 0.42;
  border-style: dashed;
}

.graph-legend__glyph {
  flex: none;
  transform: scale(0.85);
}

.graph-legend__text {
  display: inline-flex;
  align-items: baseline;
  gap: 4px;
  min-width: 0;
}

.graph-legend__text strong {
  color: var(--erya-text-primary, #c2ccd9);
  font-weight: 600;
  font-size: 11px;
}

.graph-legend__text small {
  color: var(--erya-text-muted, #8394a9);
  font-size: 10px;
}

.graph-legend__hint {
  margin: 4px 0 0;
  padding-top: 4px;
  border-top: 1px solid var(--erya-border-subtle, #222f42);
  color: var(--erya-text-muted, #8394a9);
  font-size: 10.5px;
}
</style>
