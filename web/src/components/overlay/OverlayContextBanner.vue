<script setup lang="ts">
import { computed } from 'vue'
import type { OverlayMeta } from '../../api/overlay'
import { overlayStatusBadgeClass, overlayStatusLabel } from '../../stores/overlay'

const props = withDefaults(defineProps<{ overlay?: OverlayMeta | null }>(), { overlay: null })
defineEmits<{ (event: 'exit'): void }>()

const statusClass = computed(() => overlayStatusBadgeClass(props.overlay?.status))
const statusLabel = computed(() => overlayStatusLabel(props.overlay?.status))
</script>
<template>
  <section
    v-if="overlay"
    class="overlay-context-banner"
    data-testid="overlay-context-banner"
    aria-label="描图纸上下文条"
    :style="{
      minHeight: '44px',
      background: 'linear-gradient(90deg, rgba(77, 115, 150, 0.16) 0%, rgba(66, 117, 98, 0.12) 100%)',
      borderBottom: '1px solid #4D7396',
    }"
  >
    <div class="overlay-context-banner__left">
      <strong class="overlay-context-banner__title">描图纸模式 · {{ overlay.title }}</strong>
      <span class="badge" :class="statusClass">
        {{ statusLabel }} · {{ overlay.status }}<template v-if="overlay.current_rev"> v{{ overlay.current_rev }}</template>
      </span>
      <span class="badge badge--ice">目录 {{ overlay.space_path }}</span>
      <span v-if="overlay.soft_drift" class="badge badge--sage">软漂移</span>
    </div>
    <div class="overlay-context-banner__right">
      <slot name="actions" />
      <button type="button" class="banner-exit" @click="$emit('exit')">退出描图</button>
    </div>
  </section>
</template>
<style scoped>
.overlay-context-banner {
  box-sizing: border-box;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  min-height: 44px;
  height: 44px;
  padding: 0 14px;
  background: linear-gradient(90deg, rgba(77, 115, 150, 0.16) 0%, rgba(66, 117, 98, 0.12) 100%);
  border-bottom: 1px solid #4D7396;
  color: #DCE5F0;
  font-size: 12px;
}

.overlay-context-banner__left {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.overlay-context-banner__title {
  font-family: var(--erya-font-display, 'Chakra Petch', 'Noto Sans SC', sans-serif);
  font-size: 13.5px;
  font-weight: 700;
  color: #DCE5F0;
  white-space: nowrap;
}

.overlay-context-banner__right {
  display: flex;
  align-items: center;
  gap: 7px;
  flex-shrink: 0;
}

.badge {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 6px;
  border: 1px solid #4D7396;
  border-radius: 0;
  font-family: var(--erya-font-mono, 'JetBrains Mono', monospace);
  font-size: 10px;
  font-weight: 700;
  line-height: 1.25;
  white-space: nowrap;
}

.badge--ice,
.b-ice {
  color: #8DB4D6;
  background: rgba(77, 115, 150, 0.16);
  border-color: #4D7396;
}

.badge--sage,
.b-sage {
  color: #7EC4A7;
  background: rgba(66, 117, 98, 0.18);
  border-color: #427562;
}

.b-amber {
  color: #DFB564;
  background: rgba(154, 120, 56, 0.16);
  border-color: #9A7838;
}

.b-slate {
  color: #8C9BAE;
  background: rgba(100, 116, 139, 0.16);
  border-color: #64748B;
}

.banner-exit {
  height: 24px;
  padding: 0 8px;
  display: inline-flex;
  align-items: center;
  gap: 5px;
  background: #1B2638;
  border: 1px solid #2F3F57;
  border-radius: 0;
  color: #C2CCD9;
  font-size: 11px;
  font-weight: 600;
  white-space: nowrap;
  cursor: pointer;
}

.banner-exit:hover {
  border-color: #8DB4D6;
}
</style>
