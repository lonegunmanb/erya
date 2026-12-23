import { mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import type { WebSocketCtor, WebSocketLike } from '../api/ws'
import {
  MAX_TELEMETRY_EVENTS,
  applyStreamFrame,
  onEryaBroadcast,
  resetTelemetryState,
  telemetryState,
  type EryaBroadcast,
} from '../stores/telemetry'
import EventTelemetryDrawer from './EventTelemetryDrawer.vue'

class FakeWebSocket implements WebSocketLike {
  static instances: FakeWebSocket[] = []

  readonly url: string
  readyState = 0
  onopen: ((event: Event) => void) | null = null
  onclose: ((event: CloseEvent) => void) | null = null
  onerror: ((event: Event) => void) | null = null
  onmessage: ((event: MessageEvent) => void) | null = null
  closeCalls = 0

  constructor(url: string) {
    this.url = url
    FakeWebSocket.instances.push(this)
  }

  close(): void {
    this.closeCalls += 1
    this.readyState = 3
  }

  simulateOpen(): void {
    this.readyState = 1
    this.onopen?.({} as Event)
  }

  simulateServerClose(): void {
    this.readyState = 3
    this.onclose?.({} as CloseEvent)
  }

  simulateError(): void {
    this.onerror?.({} as Event)
  }

  emitFrame(frame: unknown): void {
    const data = typeof frame === 'string' ? frame : JSON.stringify(frame)
    this.onmessage?.({ data } as MessageEvent)
  }
}

const mounted: Array<{ unmount: () => void }> = []

function mountDrawer(options: { autoConnect?: boolean; sessionGeneration?: number; baseDelayMs?: number; maxDelayMs?: number } = {}) {
  const wrapper = mount(EventTelemetryDrawer, {
    props: {
      autoConnect: options.autoConnect ?? true,
      sessionGeneration: options.sessionGeneration ?? 0,
      webSocketCtor: FakeWebSocket as unknown as WebSocketCtor,
      baseDelayMs: options.baseDelayMs,
      maxDelayMs: options.maxDelayMs,
    },
    attachTo: document.body,
  })
  mounted.push(wrapper)
  return wrapper
}

const TOKEN = ['slice046', 'ws', 'token'].join('-')

function expectedWsUrl(query = ''): string {
  const base = window.location.origin.replace(/^http/, 'ws')
  return `${base}/api/v1/ws${query}`
}

beforeEach(() => {
  FakeWebSocket.instances = []
  resetTelemetryState()
})

afterEach(() => {
  for (const wrapper of mounted.splice(0)) {
    wrapper.unmount()
  }
  document.body.innerHTML = ''
  resetTelemetryState()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('EventTelemetryDrawer shell', () => {
  it('is collapsed by default at 34px and expands to 176px on toggle', async () => {
    const wrapper = mountDrawer({ autoConnect: false })
    await nextTick()
    const aside = wrapper.find('aside.telemetry-drawer')
    const toggle = wrapper.find('.telemetry-drawer__toggle')

    expect(aside.attributes('data-expanded')).toBe('false')
    expect(aside.attributes('style')).toContain('height: 34px')
    expect(toggle.attributes('aria-expanded')).toBe('false')
    expect(wrapper.find('#erya-telemetry-body').exists()).toBe(false)

    await toggle.trigger('click')
    expect(aside.attributes('data-expanded')).toBe('true')
    expect(aside.attributes('style')).toContain('height: 176px')
    expect(toggle.attributes('aria-expanded')).toBe('true')
    expect(wrapper.find('#erya-telemetry-body').exists()).toBe(true)
    expect(wrapper.find('.telemetry-drawer__empty').text()).toBe('等待实时事件…')

    await toggle.trigger('click')
    expect(aside.attributes('data-expanded')).toBe('false')
    expect(aside.attributes('style')).toContain('height: 34px')
  })

  it('connects to the same-origin websocket endpoint without a token in the URL', async () => {
    const wrapper = mountDrawer()
    await nextTick()

    expect(FakeWebSocket.instances).toHaveLength(1)
    const ws = FakeWebSocket.instances[0] as FakeWebSocket
    expect(ws.url).toBe(expectedWsUrl())
    expect(ws.url).not.toContain(TOKEN)
    expect(ws.url).not.toContain('token')
    expect(ws.url).not.toContain('authorization')
    expect(telemetryState.status).toBe('connecting')
    expect(wrapper.find('.telemetry-drawer__status').text()).toContain('连接中')

    ws.simulateOpen()
    await nextTick()
    expect(telemetryState.status).toBe('connected')
    expect(wrapper.find('.telemetry-drawer__status').text()).toContain('已连接')
  })

  it('reacts to autoConnect changes and disconnects on logout', async () => {
    const wrapper = mountDrawer({ autoConnect: false })
    await nextTick()
    expect(FakeWebSocket.instances).toHaveLength(0)
    expect(telemetryState.status).toBe('idle')

    await wrapper.setProps({ autoConnect: true })
    await nextTick()
    expect(FakeWebSocket.instances).toHaveLength(1)
    const ws = FakeWebSocket.instances[0] as FakeWebSocket
    ws.simulateOpen()

    await wrapper.setProps({ autoConnect: false })
    await nextTick()
    expect(ws.closeCalls).toBe(1)
    expect(telemetryState.status).toBe('disconnected')
  })
})

describe('EventTelemetryDrawer telemetry stream', () => {
  it('applies event frames, updates cursor/epoch, and broadcasts delegation completion', async () => {
    const broadcasts: EryaBroadcast[] = []
    const unsubscribe = onEryaBroadcast((message) => broadcasts.push(message))
    const wrapper = mountDrawer()
    await wrapper.find('.telemetry-drawer__toggle').trigger('click')
    const ws = FakeWebSocket.instances[0] as FakeWebSocket
    ws.simulateOpen()

    ws.emitFrame({
      kind: 'event',
      journal_epoch: 4,
      next_cursor: 11,
      record: {
        cursor: 11,
        journal_epoch: 4,
        idempotency_key: 'idem-1',
        event: {
          type: 'erya.eval.delegation_completed',
          space_path: '/wiki',
          summary: '委托评测完成',
        },
      },
    })
    await nextTick()

    expect(telemetryState.cursor).toBe(11)
    expect(telemetryState.epoch).toBe(4)
    expect(telemetryState.events).toHaveLength(1)
    expect(telemetryState.events[0]).toMatchObject({
      cursor: 11,
      epoch: 4,
      type: 'erya.eval.delegation_completed',
      spacePath: '/wiki',
      summary: '委托评测完成',
    })
    expect(telemetryState.delegationCompletions).toBe(1)
    expect(telemetryState.catalogChangeSeq).toBe(0)
    expect(broadcasts).toHaveLength(1)
    expect(broadcasts[0]).toMatchObject({
      kind: 'event',
      eventType: 'erya.eval.delegation_completed',
      delegationCompleted: true,
      catalogChanged: false,
    })
    expect(wrapper.find('.telemetry-drawer__meta').text()).toContain('游标 11')
    expect(wrapper.find('.telemetry-drawer__meta').text()).toContain('纪元 4')
    const row = wrapper.find('.telemetry-event')
    expect(row.find('.telemetry-event__cursor').text()).toBe('#11')
    expect(row.find('.telemetry-event__type').text()).toBe('erya.eval.delegation_completed')
    expect(row.find('.telemetry-event__space').text()).toBe('/wiki')
    expect(row.find('.telemetry-event__summary').text()).toBe('委托评测完成')
    unsubscribe()
  })

  it('broadcasts catalog-change events, uses fallback summaries, and orders newest first', async () => {
    const broadcasts: EryaBroadcast[] = []
    const unsubscribe = onEryaBroadcast((message) => broadcasts.push(message))
    const wrapper = mountDrawer()
    await wrapper.find('.telemetry-drawer__toggle').trigger('click')
    const ws = FakeWebSocket.instances[0] as FakeWebSocket
    ws.simulateOpen()

    ws.emitFrame({
      kind: 'event',
      journal_epoch: 4,
      next_cursor: 11,
      record: {
        cursor: 11,
        journal_epoch: 4,
        event: {
          type: 'erya.eval.delegation_completed',
          space_path: '/wiki',
          summary: '第一条',
        },
      },
    })
    ws.emitFrame({
      kind: 'event',
      journal_epoch: 4,
      next_cursor: 12,
      record: {
        cursor: 12,
        journal_epoch: 4,
        event: {
          type: 'erya.space.config_changed',
          space_path: '/wiki/docs',
        },
      },
    })
    await nextTick()

    expect(telemetryState.events).toHaveLength(2)
    expect(telemetryState.events[0]?.cursor).toBe(12)
    expect(telemetryState.events[1]?.cursor).toBe(11)
    expect(telemetryState.events[0]?.summary).toBe('erya.space.config_changed · /wiki/docs')
    expect(telemetryState.catalogChangeSeq).toBe(1)
    expect(telemetryState.lastCatalogChangeType).toBe('erya.space.config_changed')
    expect(telemetryState.delegationCompletions).toBe(1)
    expect(broadcasts[1]).toMatchObject({
      eventType: 'erya.space.config_changed',
      catalogChanged: true,
      delegationCompleted: false,
    })
    expect(wrapper.findAll('.telemetry-event')).toHaveLength(2)
    unsubscribe()
  })

  it('updates cursor/epoch from heartbeat frames without adding event rows', async () => {
    const wrapper = mountDrawer()
    await wrapper.find('.telemetry-drawer__toggle').trigger('click')
    const ws = FakeWebSocket.instances[0] as FakeWebSocket
    ws.simulateOpen()

    ws.emitFrame({ kind: 'heartbeat', journal_epoch: 3, next_cursor: 9 })
    await nextTick()

    expect(telemetryState.cursor).toBe(9)
    expect(telemetryState.epoch).toBe(3)
    expect(telemetryState.events).toHaveLength(0)
    expect(telemetryState.gapDetected).toBe(false)
    expect(wrapper.find('.telemetry-drawer__meta').text()).toContain('游标 9 / 纪元 3')
    expect(wrapper.find('.telemetry-drawer__empty').text()).toBe('等待实时事件…')
  })

  it('surfaces gap frames with cursor/epoch updates and a visible warning', async () => {
    const wrapper = mountDrawer()
    const ws = FakeWebSocket.instances[0] as FakeWebSocket
    ws.simulateOpen()

    ws.emitFrame({
      kind: 'gap',
      journal_epoch: 5,
      next_cursor: 20,
      gap_reason: '游标已过期',
    })
    await nextTick()

    expect(telemetryState.gapDetected).toBe(true)
    expect(telemetryState.gapReason).toBe('游标已过期')
    expect(telemetryState.cursor).toBe(20)
    expect(telemetryState.epoch).toBe(5)
    const gap = wrapper.find('.telemetry-drawer__gap')
    expect(gap.exists()).toBe(true)
    expect(gap.text()).toContain('事件间隙告警：游标已过期')
  })

  it('renders hostile event summaries as escaped text only', async () => {
    const alertSpy = vi.spyOn(window, 'alert').mockImplementation(() => undefined)
    const payload = '<img src=x onerror=alert(1)>'
    const wrapper = mountDrawer()
    await wrapper.find('.telemetry-drawer__toggle').trigger('click')
    const ws = FakeWebSocket.instances[0] as FakeWebSocket
    ws.simulateOpen()

    ws.emitFrame({
      kind: 'event',
      journal_epoch: 1,
      next_cursor: 1,
      record: {
        cursor: 1,
        journal_epoch: 1,
        event: {
          type: 'erya.eval.delegation_completed',
          space_path: '/wiki',
          summary: payload,
        },
      },
    })
    await nextTick()

    expect(wrapper.findAll('.telemetry-event')).toHaveLength(1)
    expect(wrapper.find('.telemetry-event__summary').text()).toBe(payload)
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.find('script').exists()).toBe(false)
    expect(wrapper.html()).toContain('&lt;img src=x onerror=alert(1)&gt;')
    expect(alertSpy).not.toHaveBeenCalled()
  })

  it('caps retained telemetry rows at MAX_TELEMETRY_EVENTS', () => {
    for (let cursor = 1; cursor <= MAX_TELEMETRY_EVENTS + 5; cursor += 1) {
      applyStreamFrame({
        kind: 'event',
        journal_epoch: 1,
        next_cursor: cursor,
        record: {
          cursor,
          journal_epoch: 1,
          event: { type: 'erya.space.config_changed', space_path: '/wiki' },
        },
      })
    }
    expect(telemetryState.events).toHaveLength(MAX_TELEMETRY_EVENTS)
    expect(telemetryState.events[0]?.cursor).toBe(MAX_TELEMETRY_EVENTS + 5)
    expect(telemetryState.events[MAX_TELEMETRY_EVENTS - 1]?.cursor).toBe(6)
  })
})

describe('EventTelemetryDrawer reconnect behavior', () => {
  it('reconnects with the latest after_cursor and expected_epoch without tokens', async () => {
    vi.useFakeTimers()
    const wrapper = mountDrawer({ baseDelayMs: 1000, maxDelayMs: 30000 })
    const ws = FakeWebSocket.instances[0] as FakeWebSocket
    ws.simulateOpen()
    ws.emitFrame({ kind: 'heartbeat', journal_epoch: 2, next_cursor: 15 })
    await nextTick()

    ws.simulateServerClose()
    await nextTick()
    expect(telemetryState.status).toBe('reconnecting')
    expect(wrapper.find('.telemetry-drawer__status').text()).toContain('重连中')
    expect(FakeWebSocket.instances).toHaveLength(1)

    await vi.advanceTimersByTimeAsync(1000)
    expect(FakeWebSocket.instances).toHaveLength(2)
    const second = FakeWebSocket.instances[1] as FakeWebSocket
    expect(second.url).toBe(expectedWsUrl('?after_cursor=15&expected_epoch=2'))
    expect(second.url).not.toContain(TOKEN)
    expect(second.url).not.toContain('token=')
    expect(second.url).not.toContain('authorization')

    second.simulateOpen()
    second.emitFrame({ kind: 'heartbeat', journal_epoch: 2, next_cursor: 16 })
    await nextTick()
    second.simulateServerClose()
    await vi.advanceTimersByTimeAsync(1000)
    expect(FakeWebSocket.instances).toHaveLength(3)
    expect(FakeWebSocket.instances[2]?.url).toBe(
      expectedWsUrl('?after_cursor=16&expected_epoch=2'),
    )
  })

  it('applies exponential backoff capped by maxDelayMs when sockets close before opening', async () => {
    vi.useFakeTimers()
    mountDrawer({ baseDelayMs: 10, maxDelayMs: 40 })
    expect(FakeWebSocket.instances).toHaveLength(1)
    const first = FakeWebSocket.instances[0] as FakeWebSocket
    first.simulateServerClose()
    expect(telemetryState.status).toBe('reconnecting')

    await vi.advanceTimersByTimeAsync(9)
    expect(FakeWebSocket.instances).toHaveLength(1)
    await vi.advanceTimersByTimeAsync(1)
    expect(FakeWebSocket.instances).toHaveLength(2)

    const second = FakeWebSocket.instances[1] as FakeWebSocket
    second.simulateServerClose()
    await vi.advanceTimersByTimeAsync(19)
    expect(FakeWebSocket.instances).toHaveLength(2)
    await vi.advanceTimersByTimeAsync(1)
    expect(FakeWebSocket.instances).toHaveLength(3)

    const third = FakeWebSocket.instances[2] as FakeWebSocket
    third.simulateServerClose()
    await vi.advanceTimersByTimeAsync(39)
    expect(FakeWebSocket.instances).toHaveLength(3)
    await vi.advanceTimersByTimeAsync(1)
    expect(FakeWebSocket.instances).toHaveLength(4)

    const fourth = FakeWebSocket.instances[3] as FakeWebSocket
    fourth.simulateServerClose()
    await vi.advanceTimersByTimeAsync(39)
    expect(FakeWebSocket.instances).toHaveLength(4)
    await vi.advanceTimersByTimeAsync(1)
    expect(FakeWebSocket.instances).toHaveLength(5)
  })

  it('manual reconnect closes the current socket and reopens with latest cursor and epoch', async () => {
    const wrapper = mountDrawer({ baseDelayMs: 5000, maxDelayMs: 30000 })
    await nextTick()
    const first = FakeWebSocket.instances[0] as FakeWebSocket
    first.simulateOpen()
    first.emitFrame({ kind: 'heartbeat', journal_epoch: 3, next_cursor: 12 })
    await nextTick()

    await wrapper.find('.telemetry-drawer__reconnect').trigger('click')
    await nextTick()

    expect(first.closeCalls).toBe(1)
    expect(FakeWebSocket.instances).toHaveLength(2)
    const second = FakeWebSocket.instances[1] as FakeWebSocket
    expect(second.url).toBe(expectedWsUrl('?after_cursor=12&expected_epoch=3'))
    expect(second.url).not.toContain(TOKEN)
    expect(telemetryState.status).toBe('connecting')
    second.simulateOpen()
    expect(telemetryState.status).toBe('connected')
  })

  it('does not connect or allow manual reconnect while signed out or unknown after reload', async () => {
    const wrapper = mountDrawer({ autoConnect: false, sessionGeneration: 0 })
    await nextTick()
    expect(FakeWebSocket.instances).toHaveLength(0)
    expect(telemetryState.status).toBe('idle')
    const button = wrapper.find('.telemetry-drawer__reconnect')
    expect(button.attributes('disabled')).toBeDefined()

    await button.trigger('click')
    await nextTick()
    expect(FakeWebSocket.instances).toHaveLength(0)
    expect(telemetryState.status).toBe('idle')
  })

  it('disposes the old socket and resets rows/cursor when session generation changes for a new identity', async () => {
    const wrapper = mountDrawer({ autoConnect: true, sessionGeneration: 1 })
    await nextTick()
    const first = FakeWebSocket.instances[0] as FakeWebSocket
    first.simulateOpen()
    first.emitFrame({ kind: 'heartbeat', journal_epoch: 4, next_cursor: 11 })
    first.emitFrame({
      kind: 'event',
      journal_epoch: 4,
      next_cursor: 12,
      record: {
        cursor: 12,
        journal_epoch: 4,
        event: {
          type: 'erya.eval.delegation_completed',
          space_path: '/wiki',
          summary: '身份 A 的事件',
        },
      },
    })
    await nextTick()
    expect(telemetryState.events).toHaveLength(1)
    expect(telemetryState.cursor).toBe(12)
    expect(telemetryState.epoch).toBe(4)

    await wrapper.setProps({ sessionGeneration: 2 })
    await nextTick()
    expect(first.closeCalls).toBe(1)
    expect(FakeWebSocket.instances).toHaveLength(2)
    const second = FakeWebSocket.instances[1] as FakeWebSocket
    expect(second.url).toBe(expectedWsUrl())
    expect(second.url).not.toContain(TOKEN)
    expect(telemetryState.events).toHaveLength(0)
    expect(telemetryState.cursor).toBeNull()
    expect(telemetryState.epoch).toBeNull()
    expect(telemetryState.delegationCompletions).toBe(0)
    expect(telemetryState.status).toBe('connecting')

    first.emitFrame({ kind: 'heartbeat', journal_epoch: 4, next_cursor: 99 })
    await nextTick()
    expect(telemetryState.cursor).toBeNull()
    second.simulateOpen()
    await nextTick()
    expect(telemetryState.status).toBe('connected')
  })

  it('closes and resets telemetry on logout generation and waits for a fresh session before reconnecting', async () => {
    const wrapper = mountDrawer({ autoConnect: true, sessionGeneration: 1 })
    await nextTick()
    const first = FakeWebSocket.instances[0] as FakeWebSocket
    first.simulateOpen()
    first.emitFrame({
      kind: 'event',
      journal_epoch: 2,
      next_cursor: 5,
      record: {
        cursor: 5,
        journal_epoch: 2,
        event: {
          type: 'erya.eval.delegation_completed',
          space_path: '/wiki',
          summary: '身份 A 的事件',
        },
      },
    })
    await nextTick()
    expect(telemetryState.events).toHaveLength(1)

    await wrapper.setProps({ sessionGeneration: 2, autoConnect: false })
    await nextTick()
    expect(first.closeCalls).toBe(1)
    expect(FakeWebSocket.instances).toHaveLength(1)
    expect(telemetryState.events).toHaveLength(0)
    expect(telemetryState.cursor).toBeNull()
    expect(telemetryState.epoch).toBeNull()
    expect(telemetryState.status).toBe('idle')
    const reconnect = wrapper.find('.telemetry-drawer__reconnect')
    expect(reconnect.attributes('disabled')).toBeDefined()
    await reconnect.trigger('click')
    await nextTick()
    expect(FakeWebSocket.instances).toHaveLength(1)

    await wrapper.setProps({ sessionGeneration: 3, autoConnect: true })
    await nextTick()
    expect(FakeWebSocket.instances).toHaveLength(2)
    expect(FakeWebSocket.instances[1]?.url).toBe(expectedWsUrl())
  })

  it('stops reconnecting after unmount and clears pending timers', async () => {
    vi.useFakeTimers()
    const wrapper = mountDrawer({ baseDelayMs: 10, maxDelayMs: 40 })
    const ws = FakeWebSocket.instances[0] as FakeWebSocket
    ws.simulateServerClose()
    expect(telemetryState.status).toBe('reconnecting')

    wrapper.unmount()
    mounted.splice(0)
    await vi.advanceTimersByTimeAsync(200)

    expect(FakeWebSocket.instances).toHaveLength(1)
    expect(telemetryState.status).toBe('disconnected')
  })

  it('closes an active socket on unmount without scheduling reconnects', async () => {
    vi.useFakeTimers()
    const wrapper = mountDrawer({ baseDelayMs: 10, maxDelayMs: 40 })
    const ws = FakeWebSocket.instances[0] as FakeWebSocket
    ws.simulateOpen()

    wrapper.unmount()
    mounted.splice(0)
    expect(ws.closeCalls).toBe(1)
    await vi.advanceTimersByTimeAsync(200)
    expect(FakeWebSocket.instances).toHaveLength(1)
    expect(telemetryState.status).toBe('disconnected')
  })
})

describe('EventTelemetryDrawer error handling', () => {
  it('ignores invalid JSON frames and reports a non-fatal error', async () => {
    const wrapper = mountDrawer()
    const ws = FakeWebSocket.instances[0] as FakeWebSocket
    ws.simulateOpen()

    ws.emitFrame('{not-json')
    await nextTick()
    expect(telemetryState.status).toBe('connected')
    expect(telemetryState.lastError).toBe('忽略无法解析的实时帧')
    expect(wrapper.find('.telemetry-drawer__error').text()).toBe('忽略无法解析的实时帧')
    expect(telemetryState.events).toHaveLength(0)
  })

  it('ignores malformed frames without a string kind and non-string payloads', async () => {
    mountDrawer()
    const ws = FakeWebSocket.instances[0] as FakeWebSocket
    ws.simulateOpen()

    ws.emitFrame({})
    ws.emitFrame(JSON.stringify({ next_cursor: 99 }))
    ws.onmessage?.({ data: { unexpected: true } } as MessageEvent)
    await nextTick()

    expect(telemetryState.cursor).toBeNull()
    expect(telemetryState.events).toHaveLength(0)
    expect(telemetryState.lastError).toBe('')
  })

  it('shows socket errors and clears the error once a connection succeeds', async () => {
    vi.useFakeTimers()
    const wrapper = mountDrawer({ baseDelayMs: 5, maxDelayMs: 40 })
    const ws = FakeWebSocket.instances[0] as FakeWebSocket
    ws.simulateOpen()
    ws.simulateError()
    await nextTick()

    expect(telemetryState.lastError).toBe('实时事件连接发生错误')
    expect(wrapper.find('.telemetry-drawer__error').text()).toBe('实时事件连接发生错误')

    ws.simulateServerClose()
    await nextTick()
    expect(telemetryState.status).toBe('reconnecting')
    await vi.advanceTimersByTimeAsync(5)
    expect(FakeWebSocket.instances).toHaveLength(2)
    const next = FakeWebSocket.instances[1] as FakeWebSocket
    next.simulateOpen()
    await nextTick()
    expect(telemetryState.status).toBe('connected')
    expect(telemetryState.lastError).toBe('')
  })
})
