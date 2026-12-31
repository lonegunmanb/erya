<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, provide, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import CommandSearchModal from './components/CommandSearchModal.vue'
import CreateObjectModal from './components/common/CreateObjectModal.vue'
import DelegationDrawer from './components/common/DelegationDrawer.vue'
import DirectoryNavSidebar from './components/common/DirectoryNavSidebar.vue'
import EventTelemetryDrawer from './components/EventTelemetryDrawer.vue'
import GlobalTopHud from './components/GlobalTopHud.vue'
import CreateOverlayModal from './components/overlay/CreateOverlayModal.vue'
import type { OverlayMeta } from './api/overlay'
import { sessionState } from './api/session'
import { HttpSpaceApi, normalizeErrorMessage } from './api/spaceApi'
import type { CreatedObjectResult } from './api/stage7'
import { refreshSharedCatalog, sharedCatalogState } from './stores/catalog'
import {
  activateOverlay,
  clearActiveOverlay,
  closeCreateOverlayModal,
  invalidateSpaceOverlays,
  loadSpaceOverlays,
  overlayState,
  resolveOverlaySpacePath,
  routeOverlayId,
  setActiveOverlay,
} from './stores/overlay'
import { telemetryState } from './stores/telemetry'
import {
  ERYA_SHELL_SIDEBAR_KEY,
  recordRouteNavigation,
  setSelectedSpacePath,
  workspaceState,
} from './stores/workspace'

interface OverlayCreatedInPayload {
  overlay_id: string
  entity_id: string
  name: string
  object_kind: string
  space_path: string
}

provide(ERYA_SHELL_SIDEBAR_KEY, true)

const route = useRoute()
const router = useRouter()
const spaceApi = new HttpSpaceApi()
const searchOpen = ref(false)
const createModalOpen = ref(false)
const delegationDrawerOpen = ref(false)
const overlayToast = ref<{ entityId: string; overlayId: string; name: string } | null>(null)
const drawerRef = ref<{ toggle: () => void } | null>(null)
const shellCreatingSpace = ref(false)
const shellCreateSpaceError = ref('')
const overlayRouteError = ref('')
let activatingOverlayId: string | null = null
let overlayActivationSeq = 0

const routeOverlayIdValue = computed(() => routeOverlayId(route.query))
const activeOverlayMatchesRoute = computed(
  () => !routeOverlayIdValue.value || overlayState.activeOverlay?.overlay_id === routeOverlayIdValue.value,
)
const overlayRouteResolving = computed(
  () => Boolean(routeOverlayIdValue.value) && !activeOverlayMatchesRoute.value && !overlayRouteError.value,
)

const overlaySpaces = computed(() =>
  Object.keys(sharedCatalogState.catalog?.catalog?.spaces ?? {}),
)

const defaultOverlaySpace = computed(() => {
  if (overlayState.activeOverlay?.space_path) {
    return overlayState.activeOverlay.space_path
  }
  const querySpace = typeof route.query.space === 'string' ? route.query.space.trim() : ''
  if (querySpace) return querySpace
  return workspaceState.selectedSpacePath || '/'
})

const routeSpacePath = computed(() => {
  const raw = route.query.space
  const value = Array.isArray(raw) ? raw[0] : raw
  return typeof value === 'string' ? value.trim() : ''
})

const overlayListSpace = computed(() => resolveOverlaySpacePath(routeSpacePath.value))

const shouldLoadOverlayList = computed(() => {
  if (routeSpacePath.value || overlayState.activeOverlay?.space_path) return true
  if (workspaceState.selectedSpacePath !== '/') return true
  return route.name !== 'wiki'
})

const overlaySessionKey = computed(() =>
  [
    sessionState.generation,
    sessionState.epoch,
    sessionState.authenticated ? 'auth' : 'anon',
    sessionState.signOutUnconfirmed ? 'signout' : '',
    sessionState.suspended ? 'suspended' : '',
    sessionState.identityId,
    sessionState.principalKind,
  ].join('|'),
)

const overlayListLoadKey = computed(
  () => `${overlaySessionKey.value}|${overlayListSpace.value}|${shouldLoadOverlayList.value ? 'load' : 'skip'}`,
)

watch(
  overlayListLoadKey,
  (_key, previous) => {
    if (previous !== undefined) {
      invalidateSpaceOverlays()
    }
    if (!shouldLoadOverlayList.value) return
    void loadSpaceOverlays(overlayListSpace.value)
  },
  { immediate: true },
)

function syncOverlayFromRoute(): void {
  const overlayId = routeOverlayIdValue.value
  if (overlayId) {
    if (overlayState.activeOverlayId === overlayId) {
      overlayActivationSeq += 1
      activatingOverlayId = null
      overlayRouteError.value = ''
      return
    }
    if (activatingOverlayId === overlayId) {
      return
    }
    activatingOverlayId = overlayId
    const seq = ++overlayActivationSeq
    overlayRouteError.value = ''
    void activateOverlay(overlayId).then((overlay) => {
      if (seq !== overlayActivationSeq) return
      if (activatingOverlayId === overlayId) {
        activatingOverlayId = null
      }
      if (overlay) {
        if (routeOverlayIdValue.value === overlayId) {
          overlayRouteError.value = ''
        }
        return
      }
      if (routeOverlayIdValue.value === overlayId) {
        overlayRouteError.value = overlayState.error || '加载描图纸失败'
      }
    })
    return
  }
  overlayActivationSeq += 1
  activatingOverlayId = null
  overlayRouteError.value = ''
  if (route.name !== 'inbox') {
    clearActiveOverlay()
  }
}

function handleRetryOverlay(): void {
  overlayActivationSeq += 1
  activatingOverlayId = null
  overlayRouteError.value = ''
  syncOverlayFromRoute()
}

watch(
  overlaySessionKey,
  (key, previous) => {
    if (previous === undefined || previous === key) {
      return
    }
    overlayActivationSeq += 1
    activatingOverlayId = null
    overlayRouteError.value = ''
    createModalOpen.value = false
    overlayToast.value = null
    delegationDrawerOpen.value = false
    clearActiveOverlay()
    closeCreateOverlayModal()
    syncOverlayFromRoute()
  },
  { immediate: true },
)

watch(routeOverlayIdValue, (overlayId) => {
  if (overlayToast.value && overlayToast.value.overlayId !== overlayId) {
    overlayToast.value = null
  }
})

const activeRouteEntityId = computed(() => {
  const raw = route.params.entityId
  if (Array.isArray(raw)) return raw[0] ?? ''
  return typeof raw === 'string' ? raw : ''
})

function handleShellSelectSpace(spacePath: string): void {
  if (!spacePath) return
  setSelectedSpacePath(spacePath)
  const routeOverlay = routeOverlayId(route.query)
  const currentOverlayId = overlayState.activeOverlayId ?? routeOverlay
  const activeSpacePath = overlayState.activeOverlay?.space_path
    ?? (typeof route.query.space === 'string' ? route.query.space : '')
  const keepOverlay = Boolean(currentOverlayId) && activeSpacePath === spacePath
  if (!keepOverlay && overlayState.activeOverlayId) {
    clearActiveOverlay()
  }
  const overlayPart = keepOverlay && currentOverlayId ? { overlay: currentOverlayId } : {}
  if (route.name === 'graph') {
    void router.push({ name: 'graph', query: { space: spacePath, ...overlayPart } })
  } else if (route.name === 'inbox') {
    const query: Record<string, string> = {}
    for (const [key, value] of Object.entries(route.query)) {
      if (key !== 'overlay' && typeof value === 'string') {
        query[key] = value
      }
    }
    query.space = spacePath
    void router.push({ name: 'inbox', query })
  } else if (
    route.name === 'wiki' ||
    route.name === 'object' ||
    route.name === 'wiki-pending' ||
    route.name === 'spaces'
  ) {
    // Windows Explorer behavior: clicking a folder switches right pane to directory view.
    void router.push({ name: 'spaces', query: overlayPart })
  }
}

function handleShellSelectEntity(entityId: string): void {
  if (!entityId) return
  const overlayId = routeOverlayId(route.query) ?? overlayState.activeOverlayId
  const query = overlayId ? { overlay: overlayId } : {}
  if (route.name === 'graph') {
    void router.push({ name: 'graph', params: { entityId }, query })
  } else {
    void router.push({ name: 'wiki', params: { entityId }, query })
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
  overlayToast.value = null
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

function handleOverlayDropdownOpen(): void {
  delegationDrawerOpen.value = false
}

function handleOverlayCreated(overlay: OverlayMeta): void {
  setActiveOverlay(overlay)
  closeCreateOverlayModal()
}

function handleObjectCreated(result: CreatedObjectResult): void {
  createModalOpen.value = false
  overlayToast.value = null
  void router.push({
    name: 'wiki',
    params: { entityId: result.entity_id },
    query: { tab: 'edit', draft_id: result.draft_id },
  })
}

function handleCreatedInOverlay(payload: OverlayCreatedInPayload): void {
  createModalOpen.value = false
  overlayToast.value = null
  if (route.name === 'graph') {
    const query = { ...route.query }
    void router.replace({ name: 'graph', params: { entityId: payload.entity_id }, query })
    overlayToast.value = {
      entityId: payload.entity_id,
      overlayId: payload.overlay_id,
      name: payload.name,
    }
    return
  }
  void router.push({
    name: 'wiki',
    params: { entityId: payload.entity_id },
    query: { overlay: payload.overlay_id },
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
  syncOverlayFromRoute()
  unregisterAfterEach = router.afterEach((to) => {
    recordRouteNavigation(to.fullPath)
    syncOverlayFromRoute()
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
      @open-overlay-dropdown="handleOverlayDropdownOpen"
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
        @open-create-object="openCreateModal"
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
      :active-overlay="overlayState.activeOverlay"
      :overlay-route-id="routeOverlayIdValue"
      :overlay-resolving="overlayRouteResolving"
      :overlay-load-error="overlayRouteError"
      @close="closeCreateModal"
      @created="handleObjectCreated"
      @created-in-overlay="handleCreatedInOverlay"
      @retry-overlay="handleRetryOverlay"
    />
    <CreateOverlayModal
      :open="overlayState.createModalOpen"
      :space-path="overlayState.createSpacePath || defaultOverlaySpace"
      :spaces="overlaySpaces"
      @close="closeCreateOverlayModal"
      @created="handleOverlayCreated"
    />
    <DelegationDrawer
      :open="delegationDrawerOpen"
      :owner-user-id="sessionState.identityId"
      @close="closeDelegationDrawer"
    />
    <div
      v-if="overlayToast"
      class="erya-overlay-toast"
      data-testid="overlay-create-toast"
      role="status"
    >
      <span>✓ 已在描图纸新建词条：{{ overlayToast.name }}</span>
      <a :href="`/wiki/${overlayToast.entityId}?overlay=${overlayToast.overlayId}`">打开词条编辑器</a>
    </div>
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

.erya-overlay-toast {
  position: fixed;
  right: 16px;
  bottom: 48px;
  z-index: 70;
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 9px 12px;
  border: 1px solid #7ec4a7;
  background: #151e2c;
  color: #ecf6f2;
  font-size: 12px;
  box-shadow: 0 12px 30px rgba(0, 0, 0, 0.55);
}

.erya-overlay-toast a {
  color: #8db4d6;
  font-weight: 700;
  text-decoration: underline;
}
</style>
