<script setup lang="ts">
import type { OverlayMeta } from '../../api/overlay'

withDefaults(defineProps<{
  overlay?: OverlayMeta | null
  selectedNodeId?: string | null
  pendingGraphAction?: string | null
}>(), { overlay: null, selectedNodeId: null, pendingGraphAction: null })

defineEmits<{
  'focus-entity': [entityId: string]
  'reload-graph-diff': []
}>()
</script>
<template><aside class="overlay-control-drawer" data-testid="overlay-control-drawer" style="width: 390px"><slot /></aside></template>
