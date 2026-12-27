import { computed, reactive, type InjectionKey } from 'vue'
import type { Router } from 'vue-router'

export const ERYA_SHELL_SIDEBAR_KEY: InjectionKey<boolean> = Symbol('erya-shell-sidebar')

const SPACE_STORAGE_KEY = 'erya:selected-space:v1'

function readPersistedSpace(): string {
  try {
    if (typeof window === 'undefined' || !window.sessionStorage) {
      return '/'
    }
    const raw = window.sessionStorage.getItem(SPACE_STORAGE_KEY)
    if (raw && raw.startsWith('/')) {
      return raw
    }
  } catch {
    // Ignore storage errors.
  }
  return '/'
}

export const workspaceState = reactive<{
  selectedSpacePath: string
}>({
  selectedSpacePath: readPersistedSpace(),
})

export const navHistoryState = reactive<{
  stack: string[]
  index: number
  navigatingDirection: 'back' | 'forward' | null
}>({
  stack: [],
  index: -1,
  navigatingDirection: null,
})

export const canGoBack = computed(() => navHistoryState.index > 0)
export const canGoForward = computed(
  () => navHistoryState.index >= 0 && navHistoryState.index < navHistoryState.stack.length - 1,
)

export function recordRouteNavigation(fullPath: string): void {
  if (!fullPath) return
  if (navHistoryState.navigatingDirection === 'back') {
    navHistoryState.navigatingDirection = null
    if (navHistoryState.index > 0) {
      navHistoryState.index -= 1
      navHistoryState.stack[navHistoryState.index] = fullPath
    }
    return
  }
  if (navHistoryState.navigatingDirection === 'forward') {
    navHistoryState.navigatingDirection = null
    if (navHistoryState.index < navHistoryState.stack.length - 1) {
      navHistoryState.index += 1
      navHistoryState.stack[navHistoryState.index] = fullPath
    }
    return
  }
  if (navHistoryState.stack[navHistoryState.index] === fullPath) {
    return
  }
  navHistoryState.stack = navHistoryState.stack.slice(0, navHistoryState.index + 1)
  navHistoryState.stack.push(fullPath)
  if (navHistoryState.stack.length > 100) {
    navHistoryState.stack.shift()
  }
  navHistoryState.index = navHistoryState.stack.length - 1
}

export function navigateBack(router: Router, fallbackPath?: string): void {
  if (navHistoryState.index > 0) {
    navHistoryState.navigatingDirection = 'back'
    router.back()
    return
  }
  if (fallbackPath) {
    void router.push(fallbackPath)
  }
}

export function navigateForward(router: Router): void {
  if (navHistoryState.index < navHistoryState.stack.length - 1) {
    navHistoryState.navigatingDirection = 'forward'
    router.forward()
  }
}

export function setSelectedSpacePath(path: string): void {
  const trimmed = path.trim()
  if (!trimmed || !trimmed.startsWith('/')) {
    return
  }
  const normalized = trimmed.replace(/\/+/g, '/').replace(/\/+$/, '') || '/'
  if (workspaceState.selectedSpacePath === normalized) {
    return
  }
  workspaceState.selectedSpacePath = normalized
  try {
    if (typeof window !== 'undefined' && window.sessionStorage) {
      window.sessionStorage.setItem(SPACE_STORAGE_KEY, normalized)
    }
  } catch {
    // Ignore storage errors.
  }
}

export function resetWorkspaceState(): void {
  workspaceState.selectedSpacePath = '/'
  navHistoryState.stack = []
  navHistoryState.index = -1
  navHistoryState.navigatingDirection = null
  try {
    if (typeof window !== 'undefined' && window.sessionStorage) {
      window.sessionStorage.removeItem(SPACE_STORAGE_KEY)
    }
  } catch {
    // Ignore storage errors.
  }
}
