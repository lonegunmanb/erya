import { reactive, type InjectionKey } from 'vue'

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
  try {
    if (typeof window !== 'undefined' && window.sessionStorage) {
      window.sessionStorage.removeItem(SPACE_STORAGE_KEY)
    }
  } catch {
    // Ignore storage errors.
  }
}
