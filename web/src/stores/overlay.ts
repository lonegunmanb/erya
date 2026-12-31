import { reactive } from 'vue'
import type { OverlayApi, OverlayMeta } from '../api/overlay'
import { HttpOverlayApi } from '../api/overlay'
import { workspaceState } from './workspace'

export interface OverlayStoreState {
  activeOverlayId: string | null
  activeOverlay: OverlayMeta | null
  workingCount: number
  workingOps: unknown[]
  spaceOverlays: OverlayMeta[]
  loading: boolean
  error: string
  createModalOpen: boolean
  createSpacePath: string
}

const OVERLAY_STORAGE_KEY = 'erya:active-overlay:v1'
let activationEpoch = 0
let listEpoch = 0
let activationPending = false
let listPending = false

export const overlayState = reactive<OverlayStoreState>({
  activeOverlayId: null,
  activeOverlay: null,
  workingCount: 0,
  workingOps: [],
  spaceOverlays: [],
  loading: false,
  error: '',
  createModalOpen: false,
  createSpacePath: '',
})

export function persistedOverlayId(): string | null {
  try {
    if (typeof window === 'undefined') return null
    const raw = window.localStorage?.getItem?.(OVERLAY_STORAGE_KEY) ?? null
    return raw?.trim() || null
  } catch {
    return null
  }
}

export function resolveOverlaySpacePath(
  routeSpace: string,
  activeOverlay: OverlayMeta | null = overlayState.activeOverlay,
  selectedSpacePath: string = workspaceState.selectedSpacePath,
): string {
  const activeSpace = activeOverlay?.space_path?.trim()
  if (activeSpace) return activeSpace
  const querySpace = routeSpace.trim()
  if (querySpace) return querySpace
  return selectedSpacePath.trim() || '/'
}

function persistOverlayId(id: string | null): void {
  try {
    if (typeof window === 'undefined') return
    if (id) window.localStorage?.setItem?.(OVERLAY_STORAGE_KEY, id)
    else window.localStorage?.removeItem?.(OVERLAY_STORAGE_KEY)
  } catch {
    // Private browsing and quota errors must not break navigation.
  }
}

export function setActiveOverlay(overlay: OverlayMeta | null): void {
  overlayState.activeOverlay = overlay
  overlayState.activeOverlayId = overlay?.overlay_id ?? null
  const workingCount =
    overlay?.working_item_count ??
    overlay?.working_count ??
    (overlay?.has_working_changes ? 1 : 0)
  overlayState.workingCount = Number(workingCount) || 0
  persistOverlayId(overlayState.activeOverlayId)
}

function syncLoading(): void {
  overlayState.loading = activationPending || listPending
}

function clearActiveOverlayState(): void {
  setActiveOverlay(null)
  overlayState.workingOps = []
}

export function clearActiveOverlay(): void {
  activationEpoch += 1
  activationPending = false
  clearActiveOverlayState()
  syncLoading()
}

export function setOverlayWorking(ops: unknown[], count = ops.length): void {
  overlayState.workingOps = [...ops]
  overlayState.workingCount = count
}

export function openCreateOverlayModal(spacePath = ''): void {
  overlayState.createSpacePath = spacePath
  overlayState.createModalOpen = true
}

export function closeCreateOverlayModal(): void {
  overlayState.createModalOpen = false
}

export function invalidateSpaceOverlays(): void {
  listEpoch += 1
  listPending = false
  overlayState.spaceOverlays = []
  syncLoading()
}

export async function loadSpaceOverlays(spacePath: string, api: OverlayApi = new HttpOverlayApi()): Promise<OverlayMeta[]> {
  const epoch = ++listEpoch
  listPending = true
  syncLoading()
  overlayState.error = ''
  overlayState.spaceOverlays = []
  try {
    const overlays = await api.listOverlays({ space_path: spacePath })
    if (epoch !== listEpoch) {
      return []
    }
    const next = Array.isArray(overlays) ? overlays : []
    overlayState.spaceOverlays = next
    return next
  } catch (error) {
    if (epoch !== listEpoch) {
      return []
    }
    overlayState.error = error instanceof Error ? error.message : '加载描图纸失败'
    return []
  } finally {
    if (epoch === listEpoch) {
      listPending = false
      syncLoading()
    }
  }
}

export async function activateOverlay(overlayId: string, api: OverlayApi = new HttpOverlayApi()): Promise<OverlayMeta | null> {
  const epoch = ++activationEpoch
  activationPending = true
  syncLoading()
  overlayState.error = ''
  clearActiveOverlayState()
  try {
    const overlay = await api.getOverlay(overlayId)
    if (epoch !== activationEpoch) {
      return null
    }
    setActiveOverlay(overlay)
    return overlay
  } catch (error) {
    if (epoch !== activationEpoch) {
      return null
    }
    clearActiveOverlayState()
    overlayState.error = error instanceof Error ? error.message : '加载描图纸失败'
    return null
  } finally {
    if (epoch === activationEpoch) {
      activationPending = false
      syncLoading()
    }
  }
}

export function overlayQuery(id = overlayState.activeOverlayId): Record<string, string> {
  return id ? { overlay: id } : {}
}

export function routeOverlayId(query: Record<string, unknown>): string | null {
  const value = query.overlay
  const raw = Array.isArray(value) ? value[0] : value
  return typeof raw === 'string' && raw.trim() ? raw : null
}

export function isActiveOverlayStatus(status: string | undefined): boolean {
  const normalized = status?.toUpperCase()
  return normalized !== 'APPLIED' && normalized !== 'DISCARDED' && normalized !== 'MERGED'
}

export function overlayStatusLabel(status: string | undefined): string {
  switch (status?.toUpperCase()) {
    case 'DRAFT':
      return '草稿'
    case 'PENDING_REVIEW':
      return '待审批'
    case 'APPLIED':
      return '已合入'
    case 'DISCARDED':
      return '已撤销'
    default:
      return status || '草稿'
  }
}

export function overlayStatusBadgeClass(status: string | undefined): string {
  switch (status?.toUpperCase()) {
    case 'PENDING_REVIEW':
      return 'b-amber'
    case 'APPLIED':
      return 'b-sage'
    case 'DISCARDED':
      return 'b-slate'
    case 'DRAFT':
    default:
      return 'b-ice'
  }
}

export function resetOverlayState(): void {
  activationEpoch += 1
  listEpoch += 1
  activationPending = false
  listPending = false
  overlayState.activeOverlayId = null
  overlayState.activeOverlay = null
  overlayState.workingCount = 0
  overlayState.workingOps = []
  overlayState.spaceOverlays = []
  overlayState.loading = false
  overlayState.error = ''
  overlayState.createModalOpen = false
  overlayState.createSpacePath = ''
  persistOverlayId(null)
}
