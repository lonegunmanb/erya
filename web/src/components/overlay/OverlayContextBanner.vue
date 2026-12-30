<script setup lang="ts">
import type { OverlayMeta } from '../../api/overlay'
withDefaults(defineProps<{ overlay?: OverlayMeta | null }>(), { overlay: null })
defineEmits<{ (event: 'exit'): void }>()
</script>
<template>
  <div v-if="overlay" class="overlay-context-banner" data-testid="overlay-context-banner" style="min-height: 44px; background: linear-gradient(90deg, rgba(77, 115, 150, 0.16), rgba(66, 117, 98, 0.12)); border-bottom: 1px solid #4D7396;">
    <div><strong>描图纸模式 · {{ overlay.title }}</strong><span class="badge">{{ overlay.status }}</span><span class="badge">目录 {{ overlay.space_path }}</span><span v-if="overlay.soft_drift" class="badge">软漂移</span></div>
    <div class="overlay-context-actions"><slot name="actions" /><button type="button" @click="$emit('exit')">退出描图</button></div>
  </div>
</template>
<style scoped>
.overlay-context-banner { min-height: 44px; box-sizing: border-box; display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 0 14px; background: linear-gradient(90deg, rgba(77,115,150,.16), rgba(66,117,98,.12)); border-bottom: 1px solid #4d7396; color: #dce5f0; font-size: 12px; }
.overlay-context-banner > div { display: flex; align-items: center; gap: 8px; } .badge { border: 1px solid #4d7396; color: #8db4d6; padding: 2px 5px; } .overlay-context-actions button { padding: 5px 9px; }
</style>
