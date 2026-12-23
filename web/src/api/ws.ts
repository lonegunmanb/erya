import type { StreamFrame } from './types'

export interface WebSocketLike {
  readonly url: string
  readonly readyState: number
  onopen: ((event: Event) => void) | null
  onclose: ((event: CloseEvent) => void) | null
  onerror: ((event: Event) => void) | null
  onmessage: ((event: MessageEvent) => void) | null
  close(code?: number, reason?: string): void
}

export type WebSocketCtor = new (url: string) => WebSocketLike

export type TelemetryStatus = 'idle' | 'connecting' | 'connected' | 'reconnecting' | 'disconnected'

export interface BuildWebSocketUrlOptions {
  path?: string
  afterCursor?: number | null
  expectedEpoch?: number | null
  location?: Pick<Location, 'protocol' | 'host'>
}

export interface EryaEventSocketOptions {
  path?: string
  webSocketCtor?: WebSocketCtor
  onFrame?: (frame: StreamFrame) => void
  onStatus?: (status: TelemetryStatus) => void
  onError?: (error: Error) => void
  baseDelayMs?: number
  maxDelayMs?: number
  location?: Pick<Location, 'protocol' | 'host'>
}

const DEFAULT_BASE_DELAY_MS = 1000
const DEFAULT_MAX_DELAY_MS = 30000

export function buildWebSocketUrl(options: BuildWebSocketUrlOptions = {}): string {
  const loc: Pick<Location, 'protocol' | 'host'> = options.location ?? globalThis.location
  const protocol = loc.protocol === 'https:' ? 'wss:' : 'ws:'
  const requestedPath = options.path ?? '/api/v1/ws'
  const pathOnly = (requestedPath.split('?')[0] ?? '/api/v1/ws').split('#')[0] ?? '/api/v1/ws'
  const normalizedPath = pathOnly.startsWith('/') ? pathOnly : `/${pathOnly}`
  const params = new URLSearchParams()
  if (
    options.afterCursor !== undefined &&
    options.afterCursor !== null &&
    Number.isFinite(options.afterCursor)
  ) {
    params.set('after_cursor', String(Math.trunc(options.afterCursor)))
  }
  if (
    options.expectedEpoch !== undefined &&
    options.expectedEpoch !== null &&
    Number.isFinite(options.expectedEpoch)
  ) {
    params.set('expected_epoch', String(Math.trunc(options.expectedEpoch)))
  }
  const query = params.toString()
  return `${protocol}//${loc.host}${normalizedPath}${query ? `?${query}` : ''}`
}

export class EryaEventSocket {
  private readonly options: EryaEventSocketOptions
  private socket: WebSocketLike | null = null
  private status: TelemetryStatus = 'idle'
  private cursor: number | null = null
  private epoch: number | null = null
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null
  private attempt = 0
  private disposed = false
  private manuallyClosed = false

  constructor(options: EryaEventSocketOptions = {}) {
    this.options = options
  }

  get currentStatus(): TelemetryStatus {
    return this.status
  }

  get currentCursor(): number | null {
    return this.cursor
  }

  get currentEpoch(): number | null {
    return this.epoch
  }

  connect(): void {
    this.disposed = false
    this.manuallyClosed = false
    this.openSocket('connecting')
  }

  reconnectNow(): void {
    if (this.disposed) {
      return
    }
    this.manuallyClosed = false
    this.openSocket('connecting')
  }

  disconnect(): void {
    this.disposed = true
    this.manuallyClosed = true
    this.clearReconnectTimer()
    this.closeCurrentSocket()
    this.setStatus('disconnected')
  }

  private openSocket(nextStatus: TelemetryStatus): void {
    if (this.disposed) {
      return
    }
    this.clearReconnectTimer()
    this.closeCurrentSocket()
    const ctor = this.options.webSocketCtor ?? (globalThis.WebSocket as unknown as WebSocketCtor | undefined)
    if (!ctor) {
      this.setStatus('disconnected')
      this.options.onError?.(new Error('实时连接不可用'))
      return
    }
    const url = buildWebSocketUrl({
      path: this.options.path ?? '/api/v1/ws',
      afterCursor: this.cursor,
      expectedEpoch: this.epoch,
      location: this.options.location,
    })
    this.setStatus(nextStatus)
    let ws: WebSocketLike
    try {
      ws = new ctor(url)
    } catch {
      this.options.onError?.(new Error('无法建立实时连接'))
      this.scheduleReconnect()
      return
    }
    this.socket = ws
    ws.onopen = () => {
      if (this.socket !== ws || this.disposed) {
        return
      }
      this.attempt = 0
      this.setStatus('connected')
    }
    ws.onmessage = (event) => {
      if (this.socket !== ws || this.disposed) {
        return
      }
      this.handleMessage(event.data)
    }
    ws.onerror = () => {
      if (this.socket !== ws || this.disposed) {
        return
      }
      this.options.onError?.(new Error('实时事件连接发生错误'))
    }
    ws.onclose = () => {
      if (this.socket !== ws) {
        return
      }
      this.socket = null
      if (this.disposed || this.manuallyClosed) {
        this.setStatus('disconnected')
        return
      }
      this.scheduleReconnect()
    }
  }

  private handleMessage(data: unknown): void {
    if (typeof data !== 'string') {
      return
    }
    let frame: StreamFrame
    try {
      const parsed = JSON.parse(data) as Partial<StreamFrame>
      if (!parsed || typeof parsed !== 'object' || typeof parsed.kind !== 'string') {
        return
      }
      frame = parsed as StreamFrame
    } catch {
      this.options.onError?.(new Error('忽略无法解析的实时帧'))
      return
    }
    if (typeof frame.next_cursor === 'number' && Number.isFinite(frame.next_cursor)) {
      this.cursor = frame.next_cursor
    }
    if (typeof frame.journal_epoch === 'number' && Number.isFinite(frame.journal_epoch)) {
      this.epoch = frame.journal_epoch
    }
    this.options.onFrame?.(frame)
  }

  private scheduleReconnect(): void {
    if (this.disposed) {
      return
    }
    this.clearReconnectTimer()
    this.setStatus('reconnecting')
    const base = this.options.baseDelayMs ?? DEFAULT_BASE_DELAY_MS
    const max = this.options.maxDelayMs ?? DEFAULT_MAX_DELAY_MS
    const delay = Math.min(max, base * 2 ** Math.min(this.attempt, 10))
    this.attempt += 1
    this.reconnectTimer = globalThis.setTimeout(() => {
      this.reconnectTimer = null
      this.openSocket('reconnecting')
    }, delay)
  }

  private closeCurrentSocket(): void {
    const ws = this.socket
    this.socket = null
    if (!ws) {
      return
    }
    ws.onopen = null
    ws.onclose = null
    ws.onerror = null
    ws.onmessage = null
    try {
      if (ws.readyState === 0 || ws.readyState === 1) {
        ws.close()
      }
    } catch {
      // Ignore close errors from a socket that is already shutting down.
    }
  }

  private clearReconnectTimer(): void {
    if (this.reconnectTimer !== null) {
      globalThis.clearTimeout(this.reconnectTimer)
      this.reconnectTimer = null
    }
  }

  private setStatus(status: TelemetryStatus): void {
    if (this.status === status) {
      return
    }
    this.status = status
    this.options.onStatus?.(status)
  }
}
