<script setup lang="ts">
import type { OverlayApi } from '../../api/overlay'

defineProps<{
  overlayId: string
  spacePath?: string
  api: OverlayApi
  canApprove?: boolean
}>()

defineEmits<{
  (event: 'open-graph', spacePath: string, overlayId: string, drawerTab?: string): void
  (event: 'decided', status: 'APPLIED' | 'DISCARDED'): void
}>()
</script>

<template>
  <section class="overlay-review-detail-pane" data-testid="overlay-review-detail-pane" aria-live="polite">
    <p>描图纸审批详情</p>
  </section>
</template>
