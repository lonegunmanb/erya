import type {
  ApiErrorEnvelope,
  AuthCredentials,
  HealthResponse,
  SearchQuery,
  SearchResponse,
} from './types'

export class ApiError extends Error {
  readonly status: number
  readonly code: string
  readonly details?: unknown

  constructor(status: number, code: string, message: string, details?: unknown) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.details = details
  }
}

export interface ApiClientOptions {
  baseUrl?: string
  fetchImpl?: typeof fetch
  getCredentials?: () => AuthCredentials | undefined
}

const SENSITIVE_QUERY_KEYS = new Set([
  'token',
  'access_token',
  'authorization',
  'bearer',
  'cookie',
  'session',
])

export function buildAuthHeaders(credentials?: AuthCredentials): Record<string, string> {
  const headers: Record<string, string> = {}
  if (!credentials) {
    return headers
  }
  const token = credentials.token.trim()
  if (token !== '') {
    headers.Authorization = `Bearer ${token}`
  }
  const principalKind = credentials.principalKind.trim()
  if (principalKind !== '') {
    headers['X-Erya-Principal-Kind'] = principalKind
  }
  const identityId = credentials.identityId.trim()
  if (identityId !== '') {
    headers['X-Erya-Identity-ID'] = identityId
  }
  const onBehalfOf = credentials.onBehalfOf?.trim()
  if (onBehalfOf) {
    headers['X-Erya-On-Behalf-Of'] = onBehalfOf
  }
  const batchId = credentials.batchId?.trim()
  if (batchId) {
    headers['X-Erya-Batch-ID'] = batchId
  }
  const delegationToken = credentials.delegationToken?.trim()
  if (delegationToken) {
    headers['X-Erya-Delegation-Token'] = delegationToken
  }
  return headers
}

export function buildSearchParams(query: SearchQuery): URLSearchParams {
  const params = new URLSearchParams()
  const text = query.query.trim()
  if (text !== '') {
    params.set('q', text)
  }
  const spacePrefix = query.spacePrefix?.trim()
  if (spacePrefix) {
    params.set('space', spacePrefix)
  }
  const kinds = (query.kinds ?? []).map((kind) => kind.trim()).filter((kind) => kind !== '')
  if (kinds.length > 0) {
    params.set('kind', kinds.join(','))
  }
  if (query.limit !== undefined && Number.isFinite(query.limit)) {
    params.set('limit', String(Math.trunc(query.limit)))
  }
  return params
}

export function buildRestUrl(path: string, baseUrl = '', params?: URLSearchParams): string {
  const base = baseUrl.replace(/\/+$/, '')
  const normalizedPath = path.startsWith('/') ? path : `/${path}`
  const safeParams = new URLSearchParams()
  params?.forEach((value, key) => {
    if (!SENSITIVE_QUERY_KEYS.has(key.toLowerCase())) {
      safeParams.append(key, value)
    }
  })
  const query = safeParams.toString()
  return `${base}${normalizedPath}${query ? `?${query}` : ''}`
}

export function parseApiError(status: number, rawBody: string): ApiError {
  const fallbackCode = status > 0 ? `HTTP_${status}` : 'NETWORK_ERROR'
  const fallbackMessage = status > 0 ? `请求失败（HTTP ${status}）` : '网络请求失败'
  if (rawBody.trim() === '') {
    return new ApiError(status, fallbackCode, fallbackMessage)
  }
  try {
    const parsed = JSON.parse(rawBody) as Partial<ApiErrorEnvelope>
    if (
      parsed &&
      typeof parsed === 'object' &&
      typeof parsed.code === 'string' &&
      parsed.code !== '' &&
      typeof parsed.message === 'string'
    ) {
      return new ApiError(status, parsed.code, parsed.message, parsed.details)
    }
  } catch {
    // Non-JSON error bodies fall back to a generic HTTP error.
  }
  return new ApiError(status, fallbackCode, fallbackMessage, { body: rawBody })
}

export class EryaApiClient {
  private readonly baseUrl: string
  private readonly fetchImpl: typeof fetch
  private readonly getCredentials?: () => AuthCredentials | undefined

  constructor(options: ApiClientOptions = {}) {
    this.baseUrl = options.baseUrl ?? ''
    this.fetchImpl = options.fetchImpl ?? ((input, init) => globalThis.fetch(input, init))
    this.getCredentials = options.getCredentials
  }

  async request<T>(
    method: string,
    path: string,
    options: {
      body?: unknown
      params?: URLSearchParams
      credentials?: AuthCredentials
      signal?: AbortSignal
      headers?: Record<string, string>
      delegationToken?: string
    } = {},
  ): Promise<T> {
    const url = buildRestUrl(path, this.baseUrl, options.params)
    const credentials = options.credentials ?? this.getCredentials?.()
    const headers: Record<string, string> = {
      Accept: 'application/json',
      ...buildAuthHeaders(credentials),
      ...(options.headers ?? {}),
    }
    if (options.delegationToken?.trim()) {
      headers['X-Erya-Delegation-Token'] = options.delegationToken.trim()
    }
    let body: string | undefined
    if (options.body !== undefined) {
      headers['Content-Type'] = 'application/json'
      body = JSON.stringify(options.body)
    }
    let response: Response
    try {
      response = await this.fetchImpl(url, {
        method,
        headers,
        body,
        credentials: 'same-origin',
        signal: options.signal,
      })
    } catch (error) {
      if (error instanceof DOMException && error.name === 'AbortError') {
        throw error
      }
      throw new ApiError(0, 'NETWORK_ERROR', '无法连接 erya 服务，请确认服务已启动')
    }
    if (!response.ok) {
      const raw = await response.text().catch(() => '')
      throw parseApiError(response.status, raw)
    }
    if (response.status === 204) {
      return undefined as T
    }
    const raw = await response.text()
    if (raw.trim() === '') {
      return undefined as T
    }
    try {
      return JSON.parse(raw) as T
    } catch {
      throw new ApiError(response.status, 'INVALID_RESPONSE', '服务返回了无法解析的响应')
    }
  }

  async uploadMultipart<T>(
    path: string,
    formData: FormData,
    options: { credentials?: AuthCredentials; signal?: AbortSignal } = {},
  ): Promise<T> {
    const url = buildRestUrl(path, this.baseUrl)
    const credentials = options.credentials ?? this.getCredentials?.()
    let response: Response
    try {
      response = await this.fetchImpl(url, {
        method: 'POST',
        headers: { Accept: 'application/json', ...buildAuthHeaders(credentials) },
        body: formData,
        credentials: 'same-origin',
        signal: options.signal,
      })
    } catch (error) {
      if (error instanceof DOMException && error.name === 'AbortError') {
        throw error
      }
      throw new ApiError(0, 'NETWORK_ERROR', '无法连接 erya 服务，请确认服务已启动')
    }
    if (!response.ok) {
      const raw = await response.text().catch(() => '')
      throw parseApiError(response.status, raw)
    }
    const raw = await response.text()
    if (raw.trim() === '') {
      return undefined as T
    }
    try {
      return JSON.parse(raw) as T
    } catch {
      throw new ApiError(response.status, 'INVALID_RESPONSE', '服务返回了无法解析的响应')
    }
  }

  search(
    query: SearchQuery,
    options: { signal?: AbortSignal; credentials?: AuthCredentials } = {},
  ): Promise<SearchResponse> {
    return this.request<SearchResponse>('GET', '/api/v1/search', {
      params: buildSearchParams(query),
      signal: options.signal,
      credentials: options.credentials,
    })
  }

  getHealth(): Promise<HealthResponse> {
    return this.request<HealthResponse>('GET', '/healthz')
  }
}
