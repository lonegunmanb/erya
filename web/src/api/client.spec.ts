import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ApiError,
  EryaApiClient,
  buildAuthHeaders,
  buildRestUrl,
  buildSearchParams,
  parseApiError,
} from './client'
import {
  activeCredentials,
  clearBrowserSession,
  establishBrowserSession,
  hydrateBrowserSession,
  resetSessionState,
  sessionErrorMessage,
  sessionState,
} from './session'
import type { AuthCredentials } from './types'
import { buildWebSocketUrl } from './ws'
import { applyStreamFrame, resetTelemetryState, telemetryState } from '../stores/telemetry'

const TOKEN = ['slice046', 'token'].join('-')
const BEARER = ['Bearer', TOKEN].join(' ')

function mockResponse(init: { ok?: boolean; status?: number; body?: string } = {}): Response {
  const status = init.status ?? 200
  const body = init.body ?? ''
  return {
    ok: init.ok ?? (status >= 200 && status < 300),
    status,
    text: async () => body,
  } as unknown as Response
}

function makeFetch(response: Response): { fetchImpl: typeof fetch; calls: Array<[RequestInfo | URL, RequestInit | undefined]> } {
  const calls: Array<[RequestInfo | URL, RequestInit | undefined]> = []
  const fetchImpl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    calls.push([input, init])
    return response
  }) as unknown as typeof fetch
  return { fetchImpl, calls }
}

function headerValue(init: RequestInit | undefined, name: string): string | undefined {
  const headers = init?.headers as Record<string, string> | undefined
  return headers?.[name]
}

function jsonError(status: number, code: string, message: string, details?: unknown): Response {
  const payload: Record<string, unknown> = { code, message }
  if (details !== undefined) {
    payload.details = details
  }
  return mockResponse({ status, ok: false, body: JSON.stringify(payload) })
}

describe('client helpers', () => {
  it('builds auth headers with trimmed identity metadata only', () => {
    const headers = buildAuthHeaders({
      token: `  ${TOKEN}  `,
      principalKind: ' USER ',
      identityId: ' user:admin ',
      onBehalfOf: ' agent:bot ',
      batchId: ' batch-1 ',
    })
    expect(headers).toEqual({
      Authorization: BEARER,
      'X-Erya-Principal-Kind': 'USER',
      'X-Erya-Identity-ID': 'user:admin',
      'X-Erya-On-Behalf-Of': 'agent:bot',
      'X-Erya-Batch-ID': 'batch-1',
    })
    expect(headers.Cookie).toBeUndefined()
  })

  it('omits empty auth fields and returns empty object without credentials', () => {
    expect(buildAuthHeaders(undefined)).toEqual({})
    expect(
      buildAuthHeaders({
        token: '   ',
        principalKind: '',
        identityId: '  ',
        onBehalfOf: '  ',
        batchId: '',
      }),
    ).toEqual({})
  })

  it('encodes search params with a single comma-joined kind parameter', () => {
    const params = buildSearchParams({
      query: ' 尔雅 ',
      spacePrefix: ' /wiki ',
      kinds: ['ENTITY', 'TERM'],
      limit: 20.9,
    })
    expect(params.get('q')).toBe('尔雅')
    expect(params.get('space')).toBe('/wiki')
    expect(params.get('kind')).toBe('ENTITY,TERM')
    expect(params.get('limit')).toBe('20')
    expect(params.getAll('kind')).toHaveLength(1)
    expect([...params.keys()]).not.toContain('token')
  })

  it('skips empty search params', () => {
    const params = buildSearchParams({
      query: '   ',
      spacePrefix: '  ',
      kinds: [],
    })
    expect(params.toString()).toBe('')
    expect(buildSearchParams({ query: 'x', limit: Number.NaN }).toString()).toBe('q=x')
  })

  it('strips sensitive query parameters case-insensitively from REST URLs', () => {
    const params = new URLSearchParams()
    params.set('q', 'hello')
    params.set('kind', 'ENTITY,TERM')
    for (const key of ['token', 'access_token', 'Access_Token', 'authorization', 'BEARER', 'cookie', 'session']) {
      params.set(key, 'leaky-secret')
    }
    const url = buildRestUrl('/api/v1/search', 'https://erya.example///', params)
    expect(url).toBe('https://erya.example/api/v1/search?q=hello&kind=ENTITY%2CTERM')
    expect(url).not.toContain('leaky-secret')
  })

  it('normalizes relative paths and removes the query separator when all params are stripped', () => {
    const params = new URLSearchParams({ token: 'secret-only' })
    expect(buildRestUrl('api/v1/health', '', params)).toBe('/api/v1/health')
    expect(buildRestUrl('/api/v1/health')).toBe('/api/v1/health')
  })

  it('builds same-origin websocket URLs without plaintext tokens', () => {
    expect(
      buildWebSocketUrl({
        location: { protocol: 'https:', host: 'erya.example' },
        afterCursor: 12,
        expectedEpoch: 3,
      }),
    ).toBe('wss://erya.example/api/v1/ws?after_cursor=12&expected_epoch=3')

    const stripped = buildWebSocketUrl({
      location: { protocol: 'http:', host: 'localhost:8080' },
      path: '/api/v1/ws?token=leaky-secret&access_token=another#frag',
      afterCursor: 7,
      expectedEpoch: 2,
    })
    expect(stripped).toBe('ws://localhost:8080/api/v1/ws?after_cursor=7&expected_epoch=2')
    expect(stripped).not.toContain('leaky-secret')
    expect(stripped).not.toContain('another')
    expect(stripped).not.toContain('token=')
  })

  it('ignores non-finite cursor/epoch values in websocket URLs', () => {
    expect(
      buildWebSocketUrl({
        location: { protocol: 'http:', host: 'localhost:8080' },
        afterCursor: Number.NaN,
        expectedEpoch: Number.POSITIVE_INFINITY,
      }),
    ).toBe('ws://localhost:8080/api/v1/ws')
  })
})

describe('parseApiError', () => {
  it.each([
    {
      name: 'PREDICATE_CONFLICT with conflict details',
      status: 409,
      code: 'PREDICATE_CONFLICT',
      message: '谓词在多个空间冲突',
      details: { conflicts: [{ predicate: 'erya:rel', spaces: ['/wiki/a', '/wiki/b'] }] },
    },
    {
      name: 'SNAPSHOT_CONFLICT',
      status: 409,
      code: 'SNAPSHOT_CONFLICT',
      message: '快照版本冲突',
      details: { expected_rev: 'rev-1', actual_rev: 'rev-2' },
    },
    {
      name: 'STALE_LINK_VERSION',
      status: 409,
      code: 'STALE_LINK_VERSION',
      message: '链接版本已过期',
    },
    {
      name: 'STALE_WIKI_VERSION',
      status: 409,
      code: 'STALE_WIKI_VERSION',
      message: '百科版本已过期',
    },
    {
      name: 'PATH_CONFLICT',
      status: 409,
      code: 'PATH_CONFLICT',
      message: '目标路径已存在',
    },
  ])('parses $name error envelopes', ({ status, code, message, details }) => {
    const raw = JSON.stringify(details === undefined ? { code, message } : { code, message, details })
    const error = parseApiError(status, raw)
    expect(error).toBeInstanceOf(ApiError)
    expect(error.status).toBe(status)
    expect(error.code).toBe(code)
    expect(error.message).toBe(message)
    expect(error.details).toEqual(details)
  })

  it('falls back to HTTP status for non-JSON bodies', () => {
    const error = parseApiError(502, '<html>bad gateway</html>')
    expect(error.status).toBe(502)
    expect(error.code).toBe('HTTP_502')
    expect(error.message).toBe('请求失败（HTTP 502）')
    expect(error.details).toEqual({ body: '<html>bad gateway</html>' })
  })

  it('falls back for empty, malformed, and schema-less JSON bodies', () => {
    const empty = parseApiError(503, '   ')
    expect(empty.code).toBe('HTTP_503')
    expect(empty.details).toBeUndefined()

    const malformed = parseApiError(500, '{not-json')
    expect(malformed.code).toBe('HTTP_500')
    expect(malformed.details).toEqual({ body: '{not-json' })

    const schemaLess = parseApiError(400, JSON.stringify({ code: '', message: 'x' }))
    expect(schemaLess.code).toBe('HTTP_400')
    expect(schemaLess.details).toEqual({ body: JSON.stringify({ code: '', message: 'x' }) })
  })
})

describe('EryaApiClient', () => {
  const credentials: AuthCredentials = {
    token: TOKEN,
    principalKind: 'USER',
    identityId: 'user:admin',
  }

  it('searches with auth headers, same-origin credentials, and no token in URL', async () => {
    const hit = {
      doc_id: 'entity:1',
      space_path: '/wiki',
      kind: 'ENTITY',
      entity_id: 'ent:1',
      title: '尔雅',
      snippet: '摘要',
      score: 0.9,
    }
    const { fetchImpl, calls } = makeFetch(
      mockResponse({ status: 200, body: JSON.stringify({ hits: [hit] }) }),
    )
    const client = new EryaApiClient({
      fetchImpl,
      getCredentials: () => credentials,
    })

    const result = await client.search({
      query: ' 尔雅 ',
      spacePrefix: '/wiki',
      kinds: ['ENTITY', 'TERM'],
      limit: 20,
    })

    expect(result.hits).toEqual([hit])
    expect(calls).toHaveLength(1)
    const [url, init] = calls[0]
    const urlText = String(url)
    expect(urlText.startsWith('/api/v1/search?')).toBe(true)
    expect(urlText).not.toContain(TOKEN)
    expect(urlText).not.toContain('Bearer')
    const params = new URLSearchParams(urlText.split('?')[1])
    expect(params.get('q')).toBe('尔雅')
    expect(params.get('space')).toBe('/wiki')
    expect(params.get('kind')).toBe('ENTITY,TERM')
    expect(params.get('limit')).toBe('20')
    expect(params.get('token')).toBeNull()

    expect(init?.method).toBe('GET')
    expect(init?.credentials).toBe('same-origin')
    expect(init?.body).toBeUndefined()
    expect(headerValue(init, 'Authorization')).toBe(BEARER)
    expect(headerValue(init, 'X-Erya-Principal-Kind')).toBe('USER')
    expect(headerValue(init, 'X-Erya-Identity-ID')).toBe('user:admin')
    expect(headerValue(init, 'Cookie')).toBeUndefined()
  })

  it('allows explicit request credentials to override the session accessor', async () => {
    const { fetchImpl, calls } = makeFetch(
      mockResponse({ status: 200, body: JSON.stringify({ hits: [] }) }),
    )
    const client = new EryaApiClient({
      fetchImpl,
      getCredentials: () => credentials,
    })
    await client.search(
      { query: 'x' },
      {
        credentials: {
          token: ['override', 'token'].join('-'),
          principalKind: 'AGENT',
          identityId: 'agent:reader',
        },
      },
    )
    const [, init] = calls[0]
    expect(headerValue(init, 'Authorization')).toBe(`Bearer ${['override', 'token'].join('-')}`)
    expect(headerValue(init, 'X-Erya-Principal-Kind')).toBe('AGENT')
    expect(headerValue(init, 'X-Erya-Identity-ID')).toBe('agent:reader')
  })

  it('omits auth headers when no credentials are available', async () => {
    const { fetchImpl, calls } = makeFetch(
      mockResponse({ status: 200, body: JSON.stringify({ status: 'ok' }) }),
    )
    const client = new EryaApiClient({ fetchImpl })
    await expect(client.getHealth()).resolves.toEqual({ status: 'ok' })
    const [url, init] = calls[0]
    expect(String(url)).toBe('/healthz')
    expect(headerValue(init, 'Authorization')).toBeUndefined()
    expect(headerValue(init, 'X-Erya-Identity-ID')).toBeUndefined()
  })

  it('returns undefined for 204 and empty 200 bodies', async () => {
    const noContent = makeFetch(mockResponse({ status: 204 }))
    const client204 = new EryaApiClient({ fetchImpl: noContent.fetchImpl })
    await expect(client204.request<void>('DELETE', '/api/v1/auth/session')).resolves.toBeUndefined()

    const emptyBody = makeFetch(mockResponse({ status: 200, body: '   ' }))
    const clientEmpty = new EryaApiClient({ fetchImpl: emptyBody.fetchImpl })
    await expect(clientEmpty.request<void>('PUT', '/api/v1/x')).resolves.toBeUndefined()
  })

  it('rejects invalid JSON success responses with INVALID_RESPONSE', async () => {
    const { fetchImpl } = makeFetch(mockResponse({ status: 200, body: '<html>not json</html>' }))
    const client = new EryaApiClient({ fetchImpl })
    await expect(client.getHealth()).rejects.toMatchObject({
      status: 200,
      code: 'INVALID_RESPONSE',
    })
  })

  it.each([
    {
      status: 409,
      code: 'PREDICATE_CONFLICT',
      message: '谓词在多个空间冲突',
      details: { conflicts: [{ predicate: 'erya:rel', spaces: ['/wiki/a', '/wiki/b'] }] },
    },
    {
      status: 409,
      code: 'SNAPSHOT_CONFLICT',
      message: '快照版本冲突',
      details: { expected_rev: 'rev-1' },
    },
    {
      status: 409,
      code: 'STALE_LINK_VERSION',
      message: '链接版本已过期',
    },
    {
      status: 409,
      code: 'STALE_WIKI_VERSION',
      message: '百科版本已过期',
    },
    {
      status: 409,
      code: 'PATH_CONFLICT',
      message: '目标路径已存在',
    },
  ])('surfaces $code API errors with code, message, and details', async ({ status, code, message, details }) => {
    const { fetchImpl } = makeFetch(jsonError(status, code, message, details))
    const client = new EryaApiClient({ fetchImpl })
    let caught: unknown
    try {
      await client.request('POST', '/api/v1/write', { body: { value: 1 } })
    } catch (error) {
      caught = error
    }
    expect(caught).toBeInstanceOf(ApiError)
    const apiError = caught as ApiError
    expect(apiError.status).toBe(status)
    expect(apiError.code).toBe(code)
    expect(apiError.message).toBe(message)
    expect(apiError.details).toEqual(details)
  })

  it('sends JSON bodies with Content-Type on write requests', async () => {
    const { fetchImpl, calls } = makeFetch(
      mockResponse({ status: 200, body: JSON.stringify({ ok: true }) }),
    )
    const client = new EryaApiClient({ fetchImpl, getCredentials: () => credentials })
    await client.request('POST', '/api/v1/write', { body: { value: 1 } })
    const [, init] = calls[0]
    expect(headerValue(init, 'Content-Type')).toBe('application/json')
    expect(init?.body).toBe(JSON.stringify({ value: 1 }))
  })

  it('maps network failures to NETWORK_ERROR and rethrows AbortError', async () => {
    const networkFetch = vi.fn(async () => {
      throw new TypeError('Failed to fetch')
    }) as unknown as typeof fetch
    const client = new EryaApiClient({ fetchImpl: networkFetch })
    await expect(client.getHealth()).rejects.toMatchObject({
      status: 0,
      code: 'NETWORK_ERROR',
    })

    const abortError = new DOMException('aborted', 'AbortError')
    const abortFetch = vi.fn(async () => {
      throw abortError
    }) as unknown as typeof fetch
    const abortClient = new EryaApiClient({ fetchImpl: abortFetch })
    await expect(abortClient.getHealth()).rejects.toBe(abortError)
  })

  it('passes through XSS payload strings unchanged so the renderer can escape them', async () => {
    const payload = '<img src=x onerror=alert(1)>'
    const { fetchImpl } = makeFetch(
      mockResponse({
        status: 200,
        body: JSON.stringify({
          hits: [
            {
              doc_id: 'doc-1',
              space_path: '/wiki',
              kind: 'ENTITY',
              entity_id: 'ent-1',
              title: payload,
              snippet: `<script>alert('${payload}')</script>`,
              score: 1,
            },
          ],
        }),
      }),
    )
    const client = new EryaApiClient({ fetchImpl })
    const response = await client.search({ query: 'x' })
    expect(response.hits[0]?.title).toBe(payload)
    expect(response.hits[0]?.snippet).toContain(payload)
  })

  it('preserves server wire shapes for numeric revision ids and CallerPrincipal actor fields', async () => {
    const wireHit = {
      doc_id: 'revision:doc-7',
      space_path: '/wiki',
      kind: 'REVISION',
      rev_id: 42,
      title: '修订 42',
      snippet: '新增事实',
      score: 0.88,
    }
    const first = makeFetch(mockResponse({ status: 200, body: JSON.stringify({ hits: [wireHit] }) }))
    const searchClient = new EryaApiClient({ fetchImpl: first.fetchImpl })
    const response = await searchClient.search({ query: '修订' })
    const hit = response.hits[0]
    expect(hit?.rev_id).toBe(42)
    expect(typeof hit?.rev_id).toBe('number')
    expect(hit?.entity_id).toBeUndefined()

    resetTelemetryState()
    applyStreamFrame({
      kind: 'event',
      journal_epoch: 3,
      next_cursor: 9,
      record: {
        cursor: 9,
        journal_epoch: 3,
        idempotency_key: 'idem-rev-42',
        event: {
          type: 'erya.revision.committed',
          space_path: '/wiki',
          rev_id: 42,
          actor: {
            kind: 'USER',
            identity_id: 'user:admin',
            on_behalf_of_user: 'agent:bot',
            batch_id: 'batch-1',
          },
          summary: '修订 42 已提交',
        },
      },
    })
    expect(telemetryState.events).toHaveLength(1)
    const record = telemetryState.events[0]?.record
    expect(record?.event.rev_id).toBe(42)
    expect(typeof record?.event.rev_id).toBe('number')
    expect(record?.event.actor).toEqual({
      kind: 'USER',
      identity_id: 'user:admin',
      on_behalf_of_user: 'agent:bot',
      batch_id: 'batch-1',
    })
    expect(JSON.stringify(telemetryState)).toContain('"rev_id":42')
    expect(JSON.stringify(telemetryState)).toContain('"identity_id":"user:admin"')
    resetTelemetryState()
  })
})

describe('browser read-only session bridge', () => {
  beforeEach(() => {
    resetSessionState()
    window.localStorage.clear()
    window.sessionStorage.clear()
  })

  afterEach(() => {
    resetSessionState()
    window.localStorage.clear()
    window.sessionStorage.clear()
  })

  it('establishes a same-origin HttpOnly session without exposing credentials in storage, state, or URL', async () => {
    const expiresAt = '2026-11-01T00:00:00Z'
    const { fetchImpl, calls } = makeFetch(
      mockResponse({ status: 200, body: JSON.stringify({ expires_at: expiresAt }) }),
    )
    const credentials: AuthCredentials = {
      token: `  ${TOKEN}  `,
      principalKind: ' USER ',
      identityId: ' user:admin ',
      onBehalfOf: ' agent:bot ',
      batchId: ' batch-1 ',
    }

    const response = await establishBrowserSession(credentials, fetchImpl)

    expect(response).toEqual({ expires_at: expiresAt })
    expect(calls).toHaveLength(1)
    const [url, init] = calls[0]
    expect(String(url)).toBe('/api/v1/auth/session')
    expect(String(url)).not.toContain(TOKEN)
    expect(init?.method).toBe('POST')
    expect(init?.credentials).toBe('same-origin')
    expect(init?.body).toBeUndefined()
    expect(headerValue(init, 'Authorization')).toBe(BEARER)
    expect(headerValue(init, 'X-Erya-Principal-Kind')).toBe('USER')
    expect(headerValue(init, 'X-Erya-Identity-ID')).toBe('user:admin')
    expect(headerValue(init, 'X-Erya-On-Behalf-Of')).toBe('agent:bot')
    expect(headerValue(init, 'X-Erya-Batch-ID')).toBe('batch-1')

    expect(sessionState.authenticated).toBe(true)
    expect(sessionState.identityId).toBe('user:admin')
    expect(sessionState.principalKind).toBe('USER')
    expect(sessionState.expiresAt).toBe(expiresAt)
    expect(sessionState.error).toBe('')
    expect(sessionState.pending).toBe(false)
    expect(activeCredentials()).toEqual({
      token: TOKEN,
      principalKind: 'USER',
      identityId: 'user:admin',
      onBehalfOf: 'agent:bot',
      batchId: 'batch-1',
    })
    expect(JSON.stringify(sessionState)).not.toContain(TOKEN)
    expect(JSON.stringify(sessionState)).not.toContain('Bearer')
    expect(window.location.href).not.toContain(TOKEN)
    expect(window.localStorage.length).toBe(0)
    expect(window.sessionStorage.getItem('erya:session:v1')).not.toBeNull()

    // Simulating a page reload restores unexpired credentials from tab-scoped sessionStorage.
    const futureSnapshot = JSON.stringify({
      credentials: activeCredentials(),
      expiresAt: new Date(Date.now() + 3600_000).toISOString(),
    })
    resetSessionState()
    window.sessionStorage.setItem('erya:session:v1', futureSnapshot)
    expect(hydrateBrowserSession()).toBe(true)
    expect(sessionState.authenticated).toBe(true)
    expect(sessionState.identityId).toBe('user:admin')
    expect(activeCredentials()?.token).toBe(TOKEN)
  })

  it('accepts an empty session response body without failing', async () => {
    const { fetchImpl } = makeFetch(mockResponse({ status: 204 }))
    const response = await establishBrowserSession(
      { token: TOKEN, principalKind: 'USER', identityId: 'user:admin' },
      fetchImpl,
    )
    expect(response).toEqual({ expires_at: '' })
    expect(sessionState.authenticated).toBe(true)
    expect(sessionState.expiresAt).toBe('')
  })

  it.each([
    {
      name: 'blank token',
      credentials: { token: '   ', principalKind: 'USER', identityId: 'user:admin' },
      message: '请输入只读会话所需的访问令牌',
    },
    {
      name: 'blank principal kind',
      credentials: { token: TOKEN, principalKind: ' ', identityId: 'user:admin' },
      message: '请选择主体类型',
    },
    {
      name: 'blank identity',
      credentials: { token: TOKEN, principalKind: 'USER', identityId: '  ' },
      message: '请输入主体标识',
    },
  ])('rejects invalid credentials up front: $name', async ({ credentials, message }) => {
    const fetchImpl = vi.fn()
    let caught: unknown
    try {
      await establishBrowserSession(credentials, fetchImpl as unknown as typeof fetch)
    } catch (error) {
      caught = error
    }
    expect(fetchImpl).not.toHaveBeenCalled()
    expect(caught).toBeInstanceOf(ApiError)
    expect((caught as ApiError).status).toBe(400)
    expect((caught as ApiError).code).toBe('INVALID_CREDENTIALS')
    expect(sessionErrorMessage(caught)).toBe(message)
    expect(sessionState.authenticated).toBe(false)
    expect(sessionState.error).toBe('')
    expect(activeCredentials()).toBeUndefined()
  })

  it.each([401, 403])('clears and explains rejected session attempts (HTTP %i)', async (status) => {
    const { fetchImpl } = makeFetch(jsonError(status, 'UNAUTHENTICATED', 'denied'))
    const credentials: AuthCredentials = {
      token: TOKEN,
      principalKind: 'USER',
      identityId: 'user:admin',
    }
    let caught: unknown
    try {
      await establishBrowserSession(credentials, fetchImpl)
    } catch (error) {
      caught = error
    }
    expect(caught).toBeInstanceOf(ApiError)
    expect((caught as ApiError).status).toBe(status)
    expect(sessionState.authenticated).toBe(false)
    expect(sessionState.identityId).toBe('')
    expect(sessionState.principalKind).toBe('')
    expect(sessionState.expiresAt).toBe('')
    expect(sessionState.pending).toBe(false)
    expect(sessionState.error).toBe('身份或访问令牌校验失败，只读会话未建立')
    expect(sessionErrorMessage(caught)).toBe('身份或访问令牌校验失败，只读会话未建立')
    expect(activeCredentials()).toBeUndefined()
  })

  it.each([
    {
      name: '401 rejection',
      response: jsonError(401, 'UNAUTHENTICATED', 'denied'),
      expectedError: '身份或访问令牌校验失败，只读会话未建立',
    },
    {
      name: '500 server failure',
      response: jsonError(500, 'INTERNAL', '服务内部错误'),
      expectedError: '服务内部错误',
    },
  ])('preserves the active session when a replacement login is rejected ($name), and rotates only after success', async ({ response, expectedError }) => {
    const establishA = makeFetch(mockResponse({ status: 200, body: JSON.stringify({ expires_at: '2026-11-01T00:00:00Z' }) }))
    await establishBrowserSession(
      { token: TOKEN, principalKind: 'USER', identityId: 'user:admin' },
      establishA.fetchImpl,
    )
    const credentialsA = activeCredentials()
    expect(sessionState.generation).toBe(1)
    expect(sessionState.authenticated).toBe(true)

    const failedReplacement = makeFetch(response)
    await expect(
      establishBrowserSession(
        {
          token: ['slice046', 'other-token'].join('-'),
          principalKind: 'AGENT',
          identityId: 'agent:other',
        },
        failedReplacement.fetchImpl,
      ),
    ).rejects.toMatchObject({ status: response.status })
    expect(sessionState.authenticated).toBe(true)
    expect(sessionState.identityId).toBe('user:admin')
    expect(sessionState.principalKind).toBe('USER')
    expect(sessionState.expiresAt).toBe('2026-11-01T00:00:00Z')
    expect(sessionState.signOutUnconfirmed).toBe(false)
    expect(sessionState.suspended).toBe(false)
    expect(sessionState.error).toBe(expectedError)
    expect(sessionState.pending).toBe(false)
    expect(sessionState.generation).toBe(1)
    expect(activeCredentials()).toEqual(credentialsA)

    const replacementB = makeFetch(mockResponse({ status: 200, body: '{}' }))
    await establishBrowserSession(
      {
        token: ['slice046', 'other-token'].join('-'),
        principalKind: 'AGENT',
        identityId: 'agent:other',
      },
      replacementB.fetchImpl,
    )
    expect(sessionState.authenticated).toBe(true)
    expect(sessionState.identityId).toBe('agent:other')
    expect(sessionState.principalKind).toBe('AGENT')
    expect(sessionState.error).toBe('')
    expect(sessionState.generation).toBe(2)
    expect(activeCredentials()?.identityId).toBe('agent:other')
  })

  it('suspends an active session on an indeterminate replacement and rotates only after a successful retry', async () => {
    const establishA = makeFetch(
      mockResponse({ status: 200, body: JSON.stringify({ expires_at: '2026-11-01T00:00:00Z' }) }),
    )
    await establishBrowserSession(
      { token: TOKEN, principalKind: 'USER', identityId: 'user:admin' },
      establishA.fetchImpl,
    )
    expect(sessionState.authenticated).toBe(true)
    expect(sessionState.generation).toBe(1)

    const indeterminateFetch = vi.fn(async () => {
      throw new TypeError('connection reset before response')
    }) as unknown as typeof fetch
    const tokenB = ['slice046', 'other-token'].join('-')
    await expect(
      establishBrowserSession(
        { token: tokenB, principalKind: 'AGENT', identityId: 'agent:other' },
        indeterminateFetch,
      ),
    ).rejects.toBeInstanceOf(TypeError)
    expect(sessionState.authenticated).toBe(false)
    expect(sessionState.suspended).toBe(true)
    expect(sessionState.signOutUnconfirmed).toBe(false)
    expect(sessionState.identityId).toBe('user:admin')
    expect(sessionState.error).toBe('无法连接 erya 服务，会话状态待确认，请重试')
    expect(sessionState.generation).toBe(2)
    expect(activeCredentials()).toBeUndefined()
    expect(JSON.stringify(sessionState)).not.toContain(TOKEN)

    const retryB = makeFetch(mockResponse({ status: 200, body: '{}' }))
    await expect(
      establishBrowserSession(
        { token: tokenB, principalKind: 'AGENT', identityId: 'agent:other' },
        retryB.fetchImpl,
      ),
    ).resolves.toEqual({ expires_at: '' })
    expect(sessionState.authenticated).toBe(true)
    expect(sessionState.suspended).toBe(false)
    expect(sessionState.signOutUnconfirmed).toBe(false)
    expect(sessionState.identityId).toBe('agent:other')
    expect(sessionState.principalKind).toBe('AGENT')
    expect(sessionState.error).toBe('')
    expect(sessionState.generation).toBe(3)
    expect(activeCredentials()?.identityId).toBe('agent:other')
    expect(activeCredentials()?.token).toBe(tokenB)
  })

  it('rotates to a confirmed replacement even when the optional expiry body read fails', async () => {
    const establishA = makeFetch(mockResponse({ status: 200, body: '{}' }))
    await establishBrowserSession(
      { token: TOKEN, principalKind: 'USER', identityId: 'user:admin' },
      establishA.fetchImpl,
    )
    const tokenB = ['slice046', 'body-failure-token'].join('-')
    const bodyFailureFetch = vi.fn(async () => ({
      ok: true,
      status: 200,
      text: async () => {
        throw new TypeError('response body lost after Set-Cookie')
      },
    })) as unknown as typeof fetch
    await expect(
      establishBrowserSession(
        { token: tokenB, principalKind: 'AGENT', identityId: 'agent:body-lost' },
        bodyFailureFetch,
      ),
    ).resolves.toEqual({ expires_at: '' })
    expect(sessionState.authenticated).toBe(true)
    expect(sessionState.suspended).toBe(false)
    expect(sessionState.signOutUnconfirmed).toBe(false)
    expect(sessionState.identityId).toBe('agent:body-lost')
    expect(sessionState.principalKind).toBe('AGENT')
    expect(sessionState.expiresAt).toBe('')
    expect(sessionState.error).toBe('')
    expect(sessionState.generation).toBe(2)
    expect(activeCredentials()?.identityId).toBe('agent:body-lost')
    expect(activeCredentials()?.token).toBe(tokenB)
  })

  it('explains non-JSON server failures and network failures', async () => {
    const { fetchImpl } = makeFetch(mockResponse({ status: 500, ok: false, body: '<html>error</html>' }))
    await expect(
      establishBrowserSession(
        { token: TOKEN, principalKind: 'USER', identityId: 'user:admin' },
        fetchImpl,
      ),
    ).rejects.toMatchObject({ status: 500, code: 'HTTP_500' })
    expect(sessionState.error).toBe('请求失败（HTTP 500）')

    resetSessionState()
    const networkFetch = vi.fn(async () => {
      throw new TypeError('offline')
    }) as unknown as typeof fetch
    await expect(
      establishBrowserSession(
        { token: TOKEN, principalKind: 'USER', identityId: 'user:admin' },
        networkFetch,
      ),
    ).rejects.toBeInstanceOf(TypeError)
    expect(sessionState.error).toBe('无法连接 erya 服务，只读会话未建立')
    expect(sessionState.authenticated).toBe(false)
    expect(activeCredentials()).toBeUndefined()
    expect(sessionErrorMessage(new Error('unknown'))).toBe('无法连接 erya 服务，只读会话未建立')
  })

  it('clears an established session through DELETE /api/v1/auth/session', async () => {
    const establishFetch = makeFetch(
      mockResponse({ status: 200, body: JSON.stringify({ expires_at: '2026-11-01T00:00:00Z' }) }),
    ).fetchImpl
    await establishBrowserSession(
      { token: TOKEN, principalKind: 'USER', identityId: 'user:admin' },
      establishFetch,
    )
    expect(sessionState.authenticated).toBe(true)

    const { fetchImpl, calls } = makeFetch(mockResponse({ status: 204 }))
    await clearBrowserSession(undefined, fetchImpl)

    expect(calls).toHaveLength(1)
    const [url, init] = calls[0]
    expect(String(url)).toBe('/api/v1/auth/session')
    expect(String(url)).not.toContain(TOKEN)
    expect(init?.method).toBe('DELETE')
    expect(init?.credentials).toBe('same-origin')
    expect(init?.body).toBeUndefined()
    expect(headerValue(init, 'Authorization')).toBe(BEARER)
    expect(headerValue(init, 'X-Erya-Principal-Kind')).toBe('USER')
    expect(headerValue(init, 'X-Erya-Identity-ID')).toBe('user:admin')
    expect(sessionState.authenticated).toBe(false)
    expect(sessionState.identityId).toBe('')
    expect(sessionState.expiresAt).toBe('')
    expect(sessionState.error).toBe('')
    expect(sessionState.pending).toBe(false)
    expect(sessionState.signOutUnconfirmed).toBe(false)
    expect(sessionState.generation).toBe(2)
    expect(activeCredentials()).toBeUndefined()
  })

  it('does not call the server when clearing an already-empty session', async () => {
    const fetchImpl = vi.fn()
    await clearBrowserSession(undefined, fetchImpl as unknown as typeof fetch)
    expect(fetchImpl).not.toHaveBeenCalled()
    expect(sessionState.authenticated).toBe(false)
    expect(activeCredentials()).toBeUndefined()
  })

  it.each([
    {
      name: '401 unauthorized',
      response: jsonError(401, 'UNAUTHENTICATED', 'expired'),
      expectedError: '服务端未确认注销，请重试或重新建立会话',
    },
    {
      name: '403 forbidden',
      response: jsonError(403, 'FORBIDDEN', 'forbidden'),
      expectedError: '服务端未确认注销，请重试或重新建立会话',
    },
    {
      name: '500 internal error',
      response: jsonError(500, 'INTERNAL', '服务内部错误'),
      expectedError: '服务内部错误',
    },
  ])('marks sign-out unconfirmed and keeps credentials on DELETE failure ($name), then clears on retry', async ({ response, expectedError }) => {
    const establishFetch = makeFetch(mockResponse({ status: 200, body: '{}' })).fetchImpl
    await establishBrowserSession(
      { token: TOKEN, principalKind: 'USER', identityId: 'user:admin' },
      establishFetch,
    )
    const generationAfterLogin = sessionState.generation
    expect(generationAfterLogin).toBe(1)

    const failed = makeFetch(response)
    let caught: unknown
    try {
      await clearBrowserSession(undefined, failed.fetchImpl)
    } catch (error) {
      caught = error
    }
    expect(caught).toBeInstanceOf(ApiError)
    expect((caught as ApiError).status).toBe(response.status)
    expect(sessionState.authenticated).toBe(false)
    expect(sessionState.signOutUnconfirmed).toBe(true)
    expect(sessionState.identityId).toBe('user:admin')
    expect(sessionState.principalKind).toBe('USER')
    expect(sessionState.error).toBe(expectedError)
    expect(sessionErrorMessage(caught, 'logout')).toBe(expectedError)
    expect(sessionState.pending).toBe(false)
    expect(sessionState.suspended).toBe(true)
    expect(sessionState.generation).toBe(generationAfterLogin + 1)
    expect(activeCredentials()).toBeUndefined()
    expect(JSON.stringify(sessionState)).not.toContain(TOKEN)

    const retry = makeFetch(mockResponse({ status: 204 }))
    await expect(clearBrowserSession(undefined, retry.fetchImpl)).resolves.toBeUndefined()
    expect(retry.calls).toHaveLength(1)
    const [retryUrl, retryInit] = retry.calls[0]
    expect(String(retryUrl)).toBe('/api/v1/auth/session')
    expect(retryInit?.method).toBe('DELETE')
    expect(headerValue(retryInit, 'Authorization')).toBe(BEARER)
    expect(headerValue(retryInit, 'X-Erya-Principal-Kind')).toBe('USER')
    expect(headerValue(retryInit, 'X-Erya-Identity-ID')).toBe('user:admin')
    expect(sessionState.authenticated).toBe(false)
    expect(sessionState.signOutUnconfirmed).toBe(false)
    expect(sessionState.suspended).toBe(false)
    expect(sessionState.identityId).toBe('')
    expect(sessionState.principalKind).toBe('')
    expect(sessionState.expiresAt).toBe('')
    expect(sessionState.error).toBe('')
    expect(sessionState.generation).toBe(generationAfterLogin + 2)
    expect(activeCredentials()).toBeUndefined()
  })

  it('marks sign-out unconfirmed on network failure and retries with retained credentials', async () => {
    const establishFetch = makeFetch(mockResponse({ status: 200, body: '{}' })).fetchImpl
    await establishBrowserSession(
      { token: TOKEN, principalKind: 'AGENT', identityId: 'agent:reader' },
      establishFetch,
    )
    const networkFetch = vi.fn(async () => {
      throw new TypeError('offline')
    }) as unknown as typeof fetch
    await expect(clearBrowserSession(undefined, networkFetch)).rejects.toBeInstanceOf(TypeError)
    expect(sessionState.authenticated).toBe(false)
    expect(sessionState.signOutUnconfirmed).toBe(true)
    expect(sessionState.suspended).toBe(true)
    expect(sessionState.identityId).toBe('agent:reader')
    expect(sessionState.error).toBe('无法连接 erya 服务，退出会话未确认')
    expect(activeCredentials()).toBeUndefined()
    expect(JSON.stringify(sessionState)).not.toContain(TOKEN)

    const retry = makeFetch(mockResponse({ status: 204 }))
    await clearBrowserSession(undefined, retry.fetchImpl)
    expect(retry.calls).toHaveLength(1)
    const [, retryInit] = retry.calls[0]
    expect(headerValue(retryInit, 'Authorization')).toBe(BEARER)
    expect(headerValue(retryInit, 'X-Erya-Principal-Kind')).toBe('AGENT')
    expect(headerValue(retryInit, 'X-Erya-Identity-ID')).toBe('agent:reader')
    expect(sessionState.signOutUnconfirmed).toBe(false)
    expect(sessionState.suspended).toBe(false)
    expect(activeCredentials()).toBeUndefined()
  })
})
