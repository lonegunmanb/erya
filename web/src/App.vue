<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import CommandSearchModal from './components/CommandSearchModal.vue'
import CreateObjectModal from './components/common/CreateObjectModal.vue'
import DelegationDrawer from './components/common/DelegationDrawer.vue'
import EventTelemetryDrawer from './components/EventTelemetryDrawer.vue'
import GlobalTopHud from './components/GlobalTopHud.vue'
import { sessionState } from './api/session'
import type { CreatedObjectResult } from './api/stage7'
import { telemetryState } from './stores/telemetry'

const router = useRouter()
const searchOpen = ref(false)
const createModalOpen = ref(false)
const delegationDrawerOpen = ref(false)
const drawerRef = ref<{ toggle: () => void } | null>(null)

function openSearch(): void {
  searchOpen.value = true
}

function closeSearch(): void {
  searchOpen.value = false
}

function openCreateModal(): void {
  createModalOpen.value = true
}

function closeCreateModal(): void {
  createModalOpen.value = false
}

function toggleDelegationDrawer(): void {
  delegationDrawerOpen.value = !delegationDrawerOpen.value
}

function closeDelegationDrawer(): void {
  delegationDrawerOpen.value = false
}

function handleObjectCreated(result: CreatedObjectResult): void {
  createModalOpen.value = false
  void router.push({
    name: 'wiki',
    params: { entityId: result.entity_id },
    query: { tab: 'edit', draft_id: result.draft_id },
  })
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

function handleOpenCreateEvent(): void {
  openCreateModal()
}

function handleOpenDelegationEvent(): void {
  delegationDrawerOpen.value = true
}

onMounted(() => {
  window.addEventListener('keydown', handleGlobalKeydown)
  window.addEventListener('erya:open-create-modal', handleOpenCreateEvent)
  window.addEventListener('erya:open-delegation-drawer', handleOpenDelegationEvent)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', handleGlobalKeydown)
  window.removeEventListener('erya:open-create-modal', handleOpenCreateEvent)
  window.removeEventListener('erya:open-delegation-drawer', handleOpenDelegationEvent)
})
</script>

<template>
  <div class="erya-shell">
    <GlobalTopHud
      :ws-status="telemetryState.status"
      :delegation-open="delegationDrawerOpen"
      @open-search="openSearch"
      @toggle-telemetry="toggleTelemetry"
      @open-create="openCreateModal"
      @toggle-delegation="toggleDelegationDrawer"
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
    <CreateObjectModal
      :open="createModalOpen"
      @close="closeCreateModal"
      @created="handleObjectCreated"
    />
    <DelegationDrawer
      :open="delegationDrawerOpen"
      :owner-user-id="sessionState.identityId"
      @close="closeDelegationDrawer"
    />
  </div>
</template>
