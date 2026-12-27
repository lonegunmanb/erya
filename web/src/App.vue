<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, provide, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import CommandSearchModal from './components/CommandSearchModal.vue'
import CreateObjectModal from './components/common/CreateObjectModal.vue'
import DelegationDrawer from './components/common/DelegationDrawer.vue'
import DirectoryNavSidebar from './components/common/DirectoryNavSidebar.vue'
import EventTelemetryDrawer from './components/EventTelemetryDrawer.vue'
import GlobalTopHud from './components/GlobalTopHud.vue'
import { sessionState } from './api/session'
import { HttpSpaceApi, normalizeErrorMessage } from './api/spaceApi'
import type { CreatedObjectResult } from './api/stage7'
import { refreshSharedCatalog, sharedCatalogState } from './stores/catalog'
import { telemetryState } from './stores/telemetry'
import {
  ERYA_SHELL_SIDEBAR_KEY,
  recordRouteNavigation,
  setSelectedSpacePath,
  workspaceState,
} from './stores/workspace'

provide(ERYA_SHELL_SIDEBAR_KEY, true)

const route = useRoute()
const router = useRouter()
const spaceApi = new HttpSpaceApi()
const searchOpen = ref(false)
const createModalOpen = ref(false)
const delegationDrawerOpen = ref(false)
const drawerRef = ref<{ toggle: () => void } | null>(null)
const shellCreatingSpace = ref(false)
const shellCreateSpaceError = ref('')

const activeRouteEntityId = computed(() => {
  const raw = route.params.entityId
  if (Array.isArray(raw)) return raw[0] ?? ''
  return typeof raw === 'string' ? raw : ''
})

function handleShellSelectSpace(spacePath: string): void {
  if (!spacePath) return
  setSelectedSpacePath(spacePath)
  if (route.name === 'graph') {
    void router.push({ name: 'graph', query: { space: spacePath } })
  } else if (route.name === 'inbox') {
    void router.push({ name: 'inbox', query: { ...route.query, space: spacePath } })
  } else if (route.name === 'wiki' || route.name === 'object' || route.name === 'wiki-pending') {
    // Windows Explorer behavior: clicking a folder switches right pane to directory view.
    void router.push({ name: 'spaces' })
  }
}

function handleShellSelectEntity(entityId: string): void {
  if (!entityId) return
  if (route.name === 'graph') {
    void router.push({ name: 'graph', params: { entityId } })
  } else {
    void router.push({ name: 'wiki', params: { entityId } })
  }
}

async function handleShellCreateSpace(payload: {
  space_path: string
  explicit_mode?: string
  vault_fence?: boolean
}): Promise<void> {
  if (shellCreatingSpace.value) return
  shellCreatingSpace.value = true
  shellCreateSpaceError.value = ''
  try {
    await spaceApi.createSpace(payload)
    await refreshSharedCatalog()
    handleShellSelectSpace(payload.space_path)
  } catch (err) {
    shellCreateSpaceError.value = normalizeErrorMessage(err)
  } finally {
    shellCreatingSpace.value = false
  }
}

function handleShellRefreshCatalog(): void {
  void refreshSharedCatalog()
}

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

let unregisterAfterEach: (() => void) | null = null

onMounted(() => {
  recordRouteNavigation(route.fullPath)
  unregisterAfterEach = router.afterEach((to) => {
    recordRouteNavigation(to.fullPath)
  })
  window.addEventListener('keydown', handleGlobalKeydown)
  window.addEventListener('erya:open-create-modal', handleOpenCreateEvent)
  window.addEventListener('erya:open-delegation-drawer', handleOpenDelegationEvent)
})

onBeforeUnmount(() => {
  unregisterAfterEach?.()
  unregisterAfterEach = null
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
    <div class="erya-shell__workspace erya-shell__workspace--split">
      <DirectoryNavSidebar
        mode="shell"
        title="目录空间"
        subtitle="SPACES"
        :spaces="sharedCatalogState.catalog?.catalog?.spaces ?? null"
        :entity-registry="sharedCatalogState.catalog?.catalog?.entity_registry ?? null"
        :active-entity-id="activeRouteEntityId"
        :active-space-path="workspaceState.selectedSpacePath"
        :loading="sharedCatalogState.loading"
        :allow-create-space="sessionState.authenticated"
        :creating-space="shellCreatingSpace"
        :create-space-error="shellCreateSpaceError"
        @select-space="handleShellSelectSpace"
        @select-entity="handleShellSelectEntity"
        @refresh-catalog="handleShellRefreshCatalog"
        @create-space="handleShellCreateSpace"
      />
      <div class="erya-shell__main">
        <RouterView />
      </div>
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

<style scoped>
.erya-shell__workspace--split {
  display: flex;
  flex-direction: row;
  flex: 1 1 auto;
  min-height: 0;
  overflow: hidden;
}

.erya-shell__main {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
}
</style>
