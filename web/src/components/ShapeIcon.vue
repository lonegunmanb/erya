<script setup lang="ts">
import type { ShapeName } from './shapes'

withDefaults(
  defineProps<{
    shape: ShapeName
    size?: number
    title?: string
  }>(),
  {
    size: 14,
    title: '',
  },
)
</script>

<template>
  <svg
    class="shape-icon"
    :width="size"
    :height="size"
    viewBox="0 0 16 16"
    fill="none"
    stroke="currentColor"
    stroke-width="1.4"
    stroke-linecap="square"
    stroke-linejoin="miter"
    :data-shape="shape"
    :aria-hidden="title ? undefined : 'true'"
    :role="title ? 'img' : undefined"
    :aria-label="title || undefined"
  >
    <title v-if="title">{{ title }}</title>
    <template v-if="shape === 'entity'">
      <polygon points="8,1.5 13.6,4.75 13.6,11.25 8,14.5 2.4,11.25 2.4,4.75" />
    </template>
    <template v-else-if="shape === 'opaque'">
      <polygon
        points="8,1.5 13.6,4.75 13.6,11.25 8,14.5 2.4,11.25 2.4,4.75"
        stroke-dasharray="2.2 2.2"
      />
      <line x1="5.4" y1="10.6" x2="10.6" y2="5.4" />
    </template>
    <template v-else-if="shape === 'claim'">
      <polygon points="8,1 15,8 8,15 1,8" />
    </template>
    <template v-else-if="shape === 'observation'">
      <circle cx="8" cy="8" r="5.6" />
      <circle cx="8" cy="8" r="1.4" fill="currentColor" stroke="none" />
    </template>
    <template v-else-if="shape === 'mention'">
      <rect x="1.5" y="5" width="13" height="6" rx="3" />
    </template>
    <template v-else-if="shape === 'package'">
      <rect x="2.5" y="2.5" width="11" height="11" />
      <line x1="2.5" y1="6" x2="13.5" y2="6" />
    </template>
    <template v-else-if="shape === 'case'">
      <rect x="2.5" y="2.5" width="11" height="11" stroke-dasharray="2.4 1.8" />
      <line x1="2.5" y1="2.5" x2="5.5" y2="2.5" />
      <line x1="10.5" y1="13.5" x2="13.5" y2="13.5" />
    </template>
    <template v-else-if="shape === 'agent'">
      <polygon points="8,2 14.5,13.5 1.5,13.5" />
    </template>
    <template v-else-if="shape === 'user'">
      <rect x="3" y="2.5" width="10" height="11" />
      <line x1="5.5" y1="6" x2="10.5" y2="6" />
      <line x1="5.5" y1="9.5" x2="10.5" y2="9.5" />
    </template>
    <template v-else-if="shape === 'change-request'">
      <polygon points="5,3 15,3 11,13 1,13" />
    </template>
    <template v-else-if="shape === 'term' || shape === 'rule'">
      <polygon points="3,3 13,3 15,13 1,13" />
      <line x1="5" y1="8" x2="11" y2="8" />
    </template>
    <template v-else>
      <polygon points="8,1.5 13.6,4.75 13.6,11.25 8,14.5 2.4,11.25 2.4,4.75" />
    </template>
  </svg>
</template>

<style scoped>
.shape-icon {
  display: inline-block;
  flex-shrink: 0;
  vertical-align: middle;
}
</style>
