import { reactive } from 'vue'
import type { OverlayApi, OverlayMeta } from '../api/overlay'
import { HttpOverlayApi } from '../api/overlay'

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
  overlayState.workingCount = Number(overlay?.working_count ?? (overlay?.has_working_changes ? 1 : 0)) || 0
  persistOverlayId(overlayState.activeOverlayId)
}

export function clearActiveOverlay(): void {
  setActiveOverlay(null)
  overlayState.workingOps = []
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

export async function loadSpaceOverlays(spacePath: string, api: OverlayApi = new HttpOverlayApi()): Promise<OverlayMeta[]> {
  overlayState.loading = true
  overlayState.error = ''
  try {
    const overlays = await api.listOverlays({ space_path: spacePath })
    overlayState.spaceOverlays = overlays
    return overlays
  } catch (error) {
    overlayState.error = error instanceof Error ? error.message : '加载描图纸失败'
    return []
  } finally {
    overlayState.loading = false
  }
}

export async function activateOverlay(overlayId: string, api: OverlayApi = new HttpOverlayApi()): Promise<OverlayMeta | null> {
  overlayState.loading = true
  overlayState.error = ''
  try {
    const overlay = await api.getOverlay(overlayId)
    setActiveOverlay(overlay)
    return overlay
  } catch (error) {
    overlayState.error = error instanceof Error ? error.message : '加载描图纸失败'
    return null
  } finally {
    overlayState.loading = false
  }
}

export function overlayQuery(id = overlayState.activeOverlayId): Record<string, string> {
  return id ? { overlay: id } : {}
}

export function routeOverlayId(query: Record<string, unknown>): string | null {
  const value = query.overlay
  return typeof value === 'string' && value.trim() ? value : null
}

export function resetOverlayState(): void {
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
