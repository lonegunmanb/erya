<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import ShapeIcon from '../components/ShapeIcon.vue'
import type { ShapeName } from '../components/shapes'

const route = useRoute()

const title = computed(() =>
  typeof route.meta.title === 'string' && route.meta.title !== '' ? route.meta.title : 'ERYA',
)

const description = computed(() =>
  typeof route.meta.description === 'string' ? route.meta.description : '',
)

const shape = computed<ShapeName>(() => {
  const raw = route.meta.shape
  switch (raw) {
    case 'entity':
    case 'opaque':
    case 'claim':
    case 'observation':
    case 'mention':
    case 'package':
    case 'case':
    case 'agent':
    case 'user':
    case 'change-request':
    case 'term':
    case 'rule':
      return raw
    default:
      return 'entity'
  }
})

const entityId = computed(() =>
  typeof route.params.entityId === 'string' && route.params.entityId !== ''
    ? route.params.entityId
    : '',
)

const selectedKind = computed(() => {
  const value = route.query.kind
  return typeof value === 'string' ? value : ''
})

const selectedRef = computed(() => {
  const value = route.query.ref
  return typeof value === 'string' ? value : ''
})

const selectedDoc = computed(() => {
  const value = route.query.doc
  return typeof value === 'string' ? value : ''
})

const selectedContext = computed(() => {
  const parts = [selectedKind.value || 'RECORD']
  if (selectedRef.value) {
    parts.push(selectedRef.value)
  }
  if (selectedDoc.value) {
    parts.push(selectedDoc.value)
  }
  return parts.join(' · ')
})
</script>

<template>
  <main class="workspace-placeholder">
    <section class="workspace-placeholder__frame erya-reticle">
      <div class="workspace-placeholder__eyebrow">
        <ShapeIcon :shape="shape" :size="16" />
        <span>ERYA WORKSPACE</span>
      </div>
      <h1 class="workspace-placeholder__title">{{ title }}</h1>
      <p class="workspace-placeholder__description">{{ description }}</p>
      <p class="workspace-placeholder__note">
        HUD 外壳与实时遥测已就绪；业务工作区将在后续切片中交付。
      </p>
      <p v-if="entityId" class="workspace-placeholder__context tabular">
        当前目标：{{ entityId }}
      </p>
      <p v-if="selectedKind || selectedRef" class="workspace-placeholder__context tabular">
        选中记录：{{ selectedContext }}
      </p>
    </section>
  </main>
</template>

<style scoped>
.workspace-placeholder {
  padding: 24px;
}

.workspace-placeholder__frame {
  max-width: 920px;
  padding: 28px 32px;
  background-color: var(--erya-bg-surface);
}

.workspace-placeholder__eyebrow {
  display: flex;
  align-items: center;
  gap: 8px;
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 700;
  letter-spacing: 0.08em;
}

.workspace-placeholder__title {
  margin: 12px 0 8px;
  color: var(--erya-text-primary);
  font-family: var(--erya-font-display);
  font-size: 24px;
  font-weight: 700;
  letter-spacing: 0.02em;
  line-height: 1.25;
}

.workspace-placeholder__description {
  margin: 0;
  color: var(--erya-text-secondary);
  font-size: 14px;
  line-height: 1.6;
}

.workspace-placeholder__note {
  margin: 18px 0 0;
  padding: 10px 12px;
  border-left: 2px solid var(--erya-signal-ice);
  background: var(--erya-signal-ice-tint);
  color: var(--erya-text-secondary);
  font-size: 13px;
}

.workspace-placeholder__context {
  margin: 12px 0 0;
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono);
  font-size: 12px;
  font-weight: 500;
}
</style>
