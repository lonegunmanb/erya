import { reactive } from 'vue'
import { ApiError, buildAuthHeaders, parseApiError } from './client'
import type { AuthCredentials, SessionResponse } from './types'

export interface SessionState {
  authenticated: boolean
  identityId: string
  principalKind: string
  expiresAt: string
  error: string
  pending: boolean
  signOutUnconfirmed: boolean
  suspended: boolean
  generation: number
  epoch: number
}

export const sessionState = reactive<SessionState>({
  authenticated: false,
  identityId: '',
  principalKind: '',
  expiresAt: '',
  error: '',
  pending: false,
  signOutUnconfirmed: false,
  suspended: false,
  generation: 0,
  epoch: 0,
})

// Credentials are kept in module memory + tab-scoped sessionStorage (cleared
// when the tab closes) and synced across same-origin tabs via BroadcastChannel.
// Never persisted to localStorage, non-HttpOnly cookies, or URL query strings.
const SESSION_STORAGE_KEY = 'erya:session:v1'
const AUTH_SYNC_CHANNEL = 'erya-auth-sync'

interface PersistedSessionSnapshot {
  credentials: AuthCredentials
  expiresAt: string
}

type AuthSyncMessage =
  | { type: 'REQUEST_SESSION'; senderId: string }
  | {
      type: 'SYNC_SESSION'
      senderId: string
      credentials: AuthCredentials
      expiresAt: string
    }
  | { type: 'LOGOUT'; senderId: string }

const tabInstanceId =
  typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function'
    ? crypto.randomUUID()
    : `tab-${Math.random().toString(36).slice(2)}`

let activeSessionCredentials: AuthCredentials | undefined
let authChannel: BroadcastChannel | null = null
let cookieRefreshInFlight: Promise<boolean> | null = null
let lastCookieRefreshAt = 0

export async function refreshBrowserSessionCookie(
  fetchImpl?: typeof fetch,
): Promise<boolean> {
  const creds = activeCredentials()
  if (!creds) {
    return false
  }
  const now = Date.now()
  if (cookieRefreshInFlight) {
    return cookieRefreshInFlight
  }
  if (now - lastCookieRefreshAt < 2000) {
    return false
  }
  lastCookieRefreshAt = now
  const doFetch = fetchImpl ?? globalThis.fetch?.bind(globalThis)
  if (!doFetch) {
    return false
  }
  cookieRefreshInFlight = (async () => {
    try {
      const response = await doFetch('/api/v1/auth/session', {
        method: 'POST',
        headers: {
          Accept: 'application/json',
          ...buildAuthHeaders(creds),
        },
        credentials: 'same-origin',
      })
      if (!response.ok) {
        return false
      }
      try {
        const raw = await response.text()
        if (raw.trim() !== '') {
          const parsed = JSON.parse(raw) as Partial<SessionResponse>
          if (typeof parsed.expires_at === 'string' && parsed.expires_at !== '') {
            sessionState.expiresAt = parsed.expires_at
            persistSessionSnapshot(creds, parsed.expires_at)
          }
        }
      } catch {
        // Ignore optional body parse errors.
      }
      return true
    } catch {
      return false
    } finally {
      cookieRefreshInFlight = null
    }
  })()
  return cookieRefreshInFlight
}

function persistSessionSnapshot(credentials: AuthCredentials, expiresAt: string): void {
  try {
    if (typeof window === 'undefined' || !window.sessionStorage) {
      return
    }
    const payload: PersistedSessionSnapshot = { credentials, expiresAt }
    window.sessionStorage.setItem(SESSION_STORAGE_KEY, JSON.stringify(payload))
  } catch {
    // Ignore storage quota / privacy mode errors; in-memory session remains active.
  }
}

function clearPersistedSessionSnapshot(): void {
  try {
    if (typeof window === 'undefined' || !window.sessionStorage) {
      return
    }
    window.sessionStorage.removeItem(SESSION_STORAGE_KEY)
  } catch {
    // Ignore storage errors.
  }
}

function broadcastAuthMessage(message: AuthSyncMessage): void {
  if (!authChannel) {
    return
  }
  try {
    authChannel.postMessage(message)
  } catch {
    // Ignore closed channel errors.
  }
}

function applySyncedSession(credentials: AuthCredentials, expiresAt: string): void {
  const normalized = normalizeCredentials(credentials)
  if (!normalized.token || !normalized.principalKind || !normalized.identityId) {
    return
  }
  const unchanged =
    sessionState.authenticated &&
    activeSessionCredentials?.token === normalized.token &&
    activeSessionCredentials?.identityId === normalized.identityId &&
    activeSessionCredentials?.principalKind === normalized.principalKind &&
    sessionState.expiresAt === expiresAt
  if (unchanged) {
    return
  }
  activeSessionCredentials = normalized
  sessionState.authenticated = true
  sessionState.signOutUnconfirmed = false
  sessionState.suspended = false
  sessionState.identityId = normalized.identityId
  sessionState.principalKind = normalized.principalKind
  sessionState.expiresAt = expiresAt
  sessionState.error = ''
  sessionState.generation += 1
  sessionState.epoch += 1
  persistSessionSnapshot(normalized, expiresAt)
}

export function hydrateBrowserSession(): boolean {
  try {
    if (typeof window === 'undefined' || !window.sessionStorage) {
      return false
    }
    const raw = window.sessionStorage.getItem(SESSION_STORAGE_KEY)
    if (!raw) {
      return false
    }
    const parsed = JSON.parse(raw) as Partial<PersistedSessionSnapshot>
    if (
      !parsed ||
      typeof parsed !== 'object' ||
      !parsed.credentials ||
      typeof parsed.credentials.token !== 'string' ||
      typeof parsed.credentials.principalKind !== 'string' ||
      typeof parsed.credentials.identityId !== 'string'
    ) {
      clearPersistedSessionSnapshot()
      return false
    }
    const expiresAt = typeof parsed.expiresAt === 'string' ? parsed.expiresAt : ''
    if (expiresAt) {
      const expiresMs = Date.parse(expiresAt)
      if (Number.isFinite(expiresMs) && expiresMs <= Date.now()) {
        clearPersistedSessionSnapshot()
        return false
      }
    }
    applySyncedSession(parsed.credentials, expiresAt)
    return sessionState.authenticated
  } catch {
    clearPersistedSessionSnapshot()
    return false
  }
}

export function initSessionSync(): void {
  if (authChannel || typeof BroadcastChannel === 'undefined') {
    return
  }
  try {
    const channel = new BroadcastChannel(AUTH_SYNC_CHANNEL)
    channel.onmessage = (event: MessageEvent<AuthSyncMessage>) => {
      const data = event.data
      if (!data || typeof data !== 'object' || data.senderId === tabInstanceId) {
        return
      }
      if (data.type === 'REQUEST_SESSION') {
        const creds = activeCredentials()
        if (creds) {
          broadcastAuthMessage({
            type: 'SYNC_SESSION',
            senderId: tabInstanceId,
            credentials: creds,
            expiresAt: sessionState.expiresAt,
          })
        }
        return
      }
      if (data.type === 'SYNC_SESSION') {
        applySyncedSession(data.credentials, data.expiresAt || '')
        void refreshBrowserSessionCookie()
        return
      }
      if (data.type === 'LOGOUT') {
        const wasActive = sessionState.authenticated || activeSessionCredentials !== undefined
        clearLocalSession()
        clearPersistedSessionSnapshot()
        if (wasActive) {
          sessionState.generation += 1
          sessionState.epoch += 1
        }
      }
    }
    authChannel = channel
    if (!sessionState.authenticated) {
      broadcastAuthMessage({ type: 'REQUEST_SESSION', senderId: tabInstanceId })
    }
  } catch {
    authChannel = null
  }
}

export function activeCredentials(): AuthCredentials | undefined {
  if (!sessionState.authenticated || sessionState.signOutUnconfirmed || sessionState.suspended) {
    return undefined
  }
  return activeSessionCredentials
}

export function resetSessionState(): void {
  activeSessionCredentials = undefined
  cookieRefreshInFlight = null
  lastCookieRefreshAt = 0
  clearPersistedSessionSnapshot()
  if (authChannel) {
    try {
      authChannel.close()
    } catch {
      // Ignore close errors.
    }
    authChannel = null
  }
  sessionState.authenticated = false
  sessionState.identityId = ''
  sessionState.principalKind = ''
  sessionState.expiresAt = ''
  sessionState.error = ''
  sessionState.pending = false
  sessionState.signOutUnconfirmed = false
  sessionState.suspended = false
  sessionState.generation = 0
  sessionState.epoch += 1
}

function normalizeCredentials(credentials: AuthCredentials): AuthCredentials {
  return {
    ...credentials,
    token: credentials.token.trim(),
    principalKind: credentials.principalKind.trim(),
    identityId: credentials.identityId.trim(),
    onBehalfOf: credentials.onBehalfOf?.trim() || undefined,
    batchId: credentials.batchId?.trim() || undefined,
  }
}

function validateCredentials(credentials: AuthCredentials): void {
  if (credentials.token.trim() === '') {
    throw new ApiError(400, 'INVALID_CREDENTIALS', '请输入只读会话所需的访问令牌')
  }
  if (credentials.principalKind.trim() === '') {
    throw new ApiError(400, 'INVALID_CREDENTIALS', '请选择主体类型')
  }
  if (credentials.identityId.trim() === '') {
    throw new ApiError(400, 'INVALID_CREDENTIALS', '请输入主体标识')
  }
}

export function sessionErrorMessage(
  error: unknown,
  context: 'login' | 'logout' | 'replacement' = 'login',
): string {
  if (context === 'logout') {
    if (error instanceof ApiError) {
      if (error.status === 401 || error.status === 403) {
        return '服务端未确认注销，请重试或重新建立会话'
      }
      return error.message || '退出会话未确认，请重试'
    }
    return '无法连接 erya 服务，退出会话未确认'
  }
  if (context === 'replacement') {
    if (error instanceof ApiError) {
      return sessionErrorMessage(error, 'login')
    }
    return '无法连接 erya 服务，会话状态待确认，请重试'
  }
  if (error instanceof ApiError) {
    if (error.status === 401 || error.status === 403) {
      return '身份或访问令牌校验失败，只读会话未建立'
    }
    if (error.status === 400) {
      return error.message
    }
    return error.message || '建立只读会话失败'
  }
  return '无法连接 erya 服务，只读会话未建立'
}

function clearLocalSession(): void {
  activeSessionCredentials = undefined
  sessionState.authenticated = false
  sessionState.signOutUnconfirmed = false
  sessionState.suspended = false
  sessionState.identityId = ''
  sessionState.principalKind = ''
  sessionState.expiresAt = ''
}

export async function establishBrowserSession(
  credentials: AuthCredentials,
  fetchImpl?: typeof fetch,
): Promise<SessionResponse> {
  validateCredentials(credentials)
  const normalized = normalizeCredentials(credentials)
  const doFetch = fetchImpl ?? globalThis.fetch.bind(globalThis)
  const hadExistingSession =
    activeSessionCredentials !== undefined ||
    sessionState.authenticated ||
    sessionState.signOutUnconfirmed ||
    sessionState.suspended
  const wasAuthenticated = sessionState.authenticated
  const previousSignOutUnconfirmed = sessionState.signOutUnconfirmed
  sessionState.pending = true
  sessionState.error = ''
  try {
    let response: Response
    try {
      response = await doFetch('/api/v1/auth/session', {
        method: 'POST',
        headers: {
          Accept: 'application/json',
          ...buildAuthHeaders(normalized),
        },
        credentials: 'same-origin',
      })
    } catch (error) {
      if (hadExistingSession) {
        sessionState.authenticated = false
        sessionState.suspended = true
        sessionState.signOutUnconfirmed = previousSignOutUnconfirmed
        if (wasAuthenticated) {
          sessionState.generation += 1
          sessionState.epoch += 1
        }
      } else {
        clearLocalSession()
      }
      sessionState.error = sessionErrorMessage(
        error,
        hadExistingSession ? 'replacement' : 'login',
      )
      throw error
    }

    if (!response.ok) {
      const raw = await response.text().catch(() => '')
      const apiError = parseApiError(response.status, raw)
      if (!hadExistingSession) {
        clearLocalSession()
      } else if (!sessionState.authenticated) {
        sessionState.suspended = true
      }
      sessionState.error = sessionErrorMessage(apiError)
      throw apiError
    }

    // A successful status means the issuer has already rotated the HttpOnly
    // cookie. Rotate local state before reading the optional expiry body.
    activeSessionCredentials = normalized
    sessionState.authenticated = true
    sessionState.signOutUnconfirmed = false
    sessionState.suspended = false
    sessionState.identityId = normalized.identityId
    sessionState.principalKind = normalized.principalKind
    sessionState.expiresAt = ''
    sessionState.error = ''
    sessionState.generation += 1
    sessionState.epoch += 1

    let expiresAt = ''
    try {
      const raw = await response.text()
      if (raw.trim() !== '') {
        try {
          const parsed = JSON.parse(raw) as Partial<SessionResponse>
          if (typeof parsed.expires_at === 'string') {
            expiresAt = parsed.expires_at
          }
        } catch {
          // The issuer may return an empty or non-JSON body after setting the cookie.
        }
      }
    } catch {
      // The cookie is already confirmed; a lost optional body must not undo rotation.
    }
    sessionState.expiresAt = expiresAt
    persistSessionSnapshot(normalized, expiresAt)
    broadcastAuthMessage({
      type: 'SYNC_SESSION',
      senderId: tabInstanceId,
      credentials: normalized,
      expiresAt,
    })
    return { expires_at: expiresAt }
  } finally {
    sessionState.pending = false
  }
}

export async function clearBrowserSession(
  credentials?: AuthCredentials,
  fetchImpl?: typeof fetch,
): Promise<void> {
  const auth = credentials ? normalizeCredentials(credentials) : activeSessionCredentials
  const doFetch = fetchImpl ?? globalThis.fetch.bind(globalThis)
  const hadExistingSession =
    auth !== undefined ||
    sessionState.authenticated ||
    sessionState.signOutUnconfirmed ||
    sessionState.suspended
  const wasAuthenticated = sessionState.authenticated
  sessionState.pending = true
  sessionState.error = ''
  try {
    if (auth) {
      const response = await doFetch('/api/v1/auth/session', {
        method: 'DELETE',
        headers: {
          Accept: 'application/json',
          ...buildAuthHeaders(auth),
        },
        credentials: 'same-origin',
      })
      if (!response.ok) {
        const raw = await response.text().catch(() => '')
        throw parseApiError(response.status, raw)
      }
    }
    activeSessionCredentials = undefined
    clearPersistedSessionSnapshot()
    sessionState.authenticated = false
    sessionState.signOutUnconfirmed = false
    sessionState.suspended = false
    sessionState.identityId = ''
    sessionState.principalKind = ''
    sessionState.expiresAt = ''
    sessionState.error = ''
    if (hadExistingSession) {
      sessionState.generation += 1
      sessionState.epoch += 1
      broadcastAuthMessage({ type: 'LOGOUT', senderId: tabInstanceId })
    }
  } catch (error) {
    clearPersistedSessionSnapshot()
    if (auth) {
      activeSessionCredentials = activeSessionCredentials ?? auth
    }
    sessionState.authenticated = false
    sessionState.signOutUnconfirmed = hadExistingSession
    sessionState.suspended = hadExistingSession
    sessionState.error = sessionErrorMessage(error, 'logout')
    if (wasAuthenticated) {
      sessionState.generation += 1
      sessionState.epoch += 1
    }
    throw error
  } finally {
    sessionState.pending = false
  }
}
