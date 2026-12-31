<script setup lang="ts">
defineProps<{
  spacePath: string
  defaultEntityId?: string
}>()
</script>

<template>
  <section class="space-overlays-pane" aria-label="描图纸">
    <slot />
  </section>
</template>
