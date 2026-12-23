<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import CommandSearchModal from './components/CommandSearchModal.vue'
import EventTelemetryDrawer from './components/EventTelemetryDrawer.vue'
import GlobalTopHud from './components/GlobalTopHud.vue'
import { sessionState } from './api/session'
import { telemetryState } from './stores/telemetry'

const searchOpen = ref(false)
const drawerRef = ref<{ toggle: () => void } | null>(null)

function openSearch(): void {
  searchOpen.value = true
}

function closeSearch(): void {
  searchOpen.value = false
}

function toggleTelemetry(): void {
  drawerRef.value?.toggle()
}

function handleGlobalKeydown(event: KeyboardEvent): void {
  if (
    (event.metaKey || event.ctrlKey) &&
    !event.altKey &&
    event.key.toLowerCase() === 'k'
  ) {
    event.preventDefault()
    openSearch()
  }
}

onMounted(() => {
  window.addEventListener('keydown', handleGlobalKeydown)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', handleGlobalKeydown)
})
</script>

<template>
  <div class="erya-shell">
    <GlobalTopHud
      :ws-status="telemetryState.status"
      @open-search="openSearch"
      @toggle-telemetry="toggleTelemetry"
    />
    <div class="erya-shell__workspace">
      <RouterView />
    </div>
    <EventTelemetryDrawer
      ref="drawerRef"
      :auto-connect="sessionState.authenticated"
      :session-generation="sessionState.generation"
    />
    <CommandSearchModal
      :open="searchOpen"
      :session-generation="sessionState.generation"
      @close="closeSearch"
    />
  </div>
</template>
