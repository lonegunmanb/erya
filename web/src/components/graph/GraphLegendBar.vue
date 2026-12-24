<script setup lang="ts">
defineEmits<{
  close: []
}>()
</script>

<template>
  <section class="graph-legend" data-testid="graph-legend" aria-label="图元说明">
    <div class="graph-legend__header">
      <span class="graph-legend__title">ⓘ 图元说明</span>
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
    <div class="graph-legend__grid">
      <div class="graph-legend__item">
        <svg width="26" height="26" viewBox="-14 -14 28 28" aria-hidden="true">
          <polygon
            points="0,-11 9.5,-5.5 9.5,5.5 0,11 -9.5,5.5 -9.5,-5.5"
            fill="rgba(127,176,138,0.14)"
            stroke="var(--erya-signal-sage, #7fb08a)"
            stroke-width="1.8"
          />
        </svg>
        <span><strong>⬡ 公有实体</strong>：公开目录中的词条实体</span>
      </div>
      <div class="graph-legend__item">
        <svg width="26" height="26" viewBox="-14 -14 28 28" aria-hidden="true">
          <polygon
            points="0,-11 9.5,-5.5 9.5,5.5 0,11 -9.5,5.5 -9.5,-5.5"
            fill="rgba(122,167,199,0.14)"
            stroke="var(--erya-signal-ice, #7aa7c7)"
            stroke-width="1.8"
          />
          <polygon
            points="0,-7.5 6.5,-3.8 6.5,3.8 0,7.5 -6.5,3.8 -6.5,-3.8"
            fill="none"
            stroke="var(--erya-signal-ice, #7aa7c7)"
            stroke-width="1"
          />
        </svg>
        <span><strong>⬡ 内部/焦点实体与超节点</strong>：跨目录、当前焦点或双层超节点</span>
      </div>
      <div class="graph-legend__item">
        <svg width="26" height="26" viewBox="-14 -14 28 28" aria-hidden="true">
          <polygon
            points="0,-10 8.5,-5 8.5,5 0,10 -8.5,5 -8.5,-5"
            fill="rgba(125,133,143,0.08)"
            stroke="var(--erya-neutral-ash, #7d858f)"
            stroke-width="1.4"
            stroke-dasharray="4 3"
          />
          <text x="0" y="3.5" text-anchor="middle" font-size="10" fill="#7d858f">⊘</text>
        </svg>
        <span><strong>⬡⊘ 不透明桩</strong>：无权查看，探索在此截断，不泄露名称</span>
      </div>
      <div class="graph-legend__item">
        <svg width="26" height="26" viewBox="-14 -14 28 28" aria-hidden="true">
          <polygon
            points="0,-10 10,0 0,10 -10,0"
            fill="rgba(127,176,138,0.14)"
            stroke="var(--erya-signal-sage, #7fb08a)"
            stroke-width="1.8"
          />
        </svg>
        <span><strong>◇ 事实/关系与单实体事实</strong>：已生效或已证实</span>
      </div>
      <div class="graph-legend__item">
        <svg width="26" height="26" viewBox="-14 -14 28 28" aria-hidden="true">
          <polygon
            points="0,-10 10,0 0,10 -10,0"
            fill="rgba(214,168,75,0.14)"
            stroke="var(--erya-signal-amber, #d6a84b)"
            stroke-width="1.8"
            stroke-dasharray="4 3"
          />
        </svg>
        <span><strong>◇ 待确认/争议</strong>：待审同伴关系或争议事实</span>
      </div>
      <div class="graph-legend__item">
        <svg width="26" height="26" viewBox="-14 -14 28 28" aria-hidden="true">
          <polygon
            points="0,-10 10,0 0,10 -10,0"
            fill="rgba(208,90,90,0.12)"
            stroke="var(--erya-signal-crimson, #d05a5a)"
            stroke-width="1.8"
            stroke-dasharray="4 3"
          />
        </svg>
        <span><strong>◇ 已断开/已撤回</strong>：已撤回或已否证</span>
      </div>
      <div class="graph-legend__item">
        <svg width="26" height="26" viewBox="-14 -14 28 28" aria-hidden="true">
          <circle r="8" fill="rgba(127,176,138,0.2)" stroke="var(--erya-signal-sage, #7fb08a)" stroke-width="1.6" />
          <circle r="2.6" fill="var(--erya-signal-sage, #7fb08a)" />
        </svg>
        <span><strong>◉ 观测证据（文档/链接）</strong>：松绿圆点</span>
      </div>
      <div class="graph-legend__item">
        <svg width="26" height="26" viewBox="-14 -14 28 28" aria-hidden="true">
          <circle r="8" fill="rgba(122,167,199,0.2)" stroke="var(--erya-signal-ice, #7aa7c7)" stroke-width="1.6" />
          <circle r="2.6" fill="var(--erya-signal-ice, #7aa7c7)" />
        </svg>
        <span><strong>◉ 观测证据（音视频）</strong>：冰蓝圆点</span>
      </div>
    </div>
    <p class="graph-legend__hint">
      <strong>+</strong> 增量展开相邻节点（已有节点坐标冻结） · <strong>−</strong> 递归收起子树 · 拖拽分支可跨扇区重新排序解交叉
    </p>
  </section>
</template>

<style scoped>
.graph-legend {
  border: 1px solid var(--erya-border-subtle, #2a2f36);
  background: var(--erya-bg-surface, #171a1f);
  padding: 10px 14px;
  font-size: 12px;
  color: var(--erya-text-secondary, #aab2bc);
}

.graph-legend__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 8px;
}

.graph-legend__title {
  font-family: var(--erya-font-display, sans-serif);
  color: var(--erya-text-primary, #e6e9ed);
  letter-spacing: 0.04em;
}

.graph-legend__close {
  border: none;
  background: transparent;
  color: var(--erya-text-muted, #7d858f);
  cursor: pointer;
  font-size: 13px;
  padding: 2px 6px;
}

.graph-legend__grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(250px, 1fr));
  gap: 6px 16px;
}

.graph-legend__item {
  display: flex;
  align-items: center;
  gap: 8px;
  line-height: 1.4;
}

.graph-legend__item svg {
  flex: none;
}

.graph-legend__item strong {
  color: var(--erya-text-primary, #e6e9ed);
  font-weight: 600;
}

.graph-legend__hint {
  margin: 8px 0 0;
  padding-top: 8px;
  border-top: 1px solid var(--erya-border-subtle, #2a2f36);
  color: var(--erya-text-muted, #7d858f);
  font-size: 11px;
}
</style>
