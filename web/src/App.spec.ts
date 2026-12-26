import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { activeCredentials, resetSessionState, sessionState } from './api/session'
import App from './App.vue'
import { createEryaRouter } from './router'
import { resetTelemetryState, telemetryState } from './stores/telemetry'

const mounted: Array<{ unmount: () => void }> = []
const TOKEN = ['slice046', 'app', 'token'].join('-')

class StubWebSocket {
  static instances: StubWebSocket[] = []
  readonly url: string
  readyState = 0
  onopen: ((event: Event) => void) | null = null
  onclose: ((event: CloseEvent) => void) | null = null
  onerror: ((event: Event) => void) | null = null
  onmessage: ((event: MessageEvent) => void) | null = null
  closeCalls = 0

  constructor(url: string) {
    this.url = url
    StubWebSocket.instances.push(this)
  }

  close(): void {
    this.closeCalls += 1
    this.readyState = 3
  }

  emitFrame(frame: unknown): void {
    this.onmessage?.({ data: JSON.stringify(frame) } as MessageEvent)
  }
}

async function mountApp(initial = '/wiki') {
  const router = createEryaRouter(createMemoryHistory())
  await router.push(initial)
  await router.isReady()
  const wrapper = mount(App, {
    global: { plugins: [router] },
    attachTo: document.body,
  })
  mounted.push(wrapper)
  await flushPromises()
  return { wrapper, router }
}

beforeEach(() => {
  resetSessionState()
  resetTelemetryState()
  StubWebSocket.instances = []
  window.localStorage.clear()
  window.sessionStorage.clear()
})

afterEach(() => {
  for (const wrapper of mounted.splice(0)) {
    wrapper.unmount()
  }
  document.body.innerHTML = ''
  resetSessionState()
  resetTelemetryState()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('App HUD shell', () => {
  it('renders the brand, 4 workspace routes, and placeholder workspaces', async () => {
    const { wrapper, router } = await mountApp('/wiki')
    expect(wrapper.find('.hud-brand__mark').text()).toBe('▲')
    expect(wrapper.find('.hud-brand__text').text()).toBe('ERYA // 尔雅')
    expect(wrapper.find('.hud-search').text()).toContain('⌘K')

    const tabs = wrapper.findAll('.hud-nav__tab').map((tab) => tab.text())
    expect(tabs).toEqual(['词条百科', '审查与待办', '关联图谱', '目录管理'])
    expect(wrapper.find('[data-testid="wiki-no-selection"]').text()).toContain('选择词条开始阅读')

    await wrapper.find('.hud-nav__tab[href="/inbox"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/inbox')
    expect(wrapper.find('[data-testid="review-inbox-view"]').exists()).toBe(true)
    expect(wrapper.find('.review-inbox__title h1').text()).toBe('审查与待办')

    await wrapper.find('.hud-nav__tab[href="/graph"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('.workspace-placeholder__title').text()).toBe('关联图谱')

    await wrapper.find('.hud-nav__tab[href="/spaces"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="space-explorer"]').exists()).toBe(true)

    expect(StubWebSocket.instances).toHaveLength(0)
  })

  it('toggles the telemetry drawer through the HUD status pill', async () => {
    const { wrapper } = await mountApp('/wiki')
    const aside = wrapper.find('aside.telemetry-drawer')
    expect(aside.attributes('data-expanded')).toBe('false')
    expect(aside.attributes('style')).toContain('height: 34px')
    expect(wrapper.find('.hud-status').text()).toContain('未连接')

    await wrapper.find('.hud-status').trigger('click')
    await nextTick()
    expect(aside.attributes('data-expanded')).toBe('true')
    expect(aside.attributes('style')).toContain('height: 176px')

    await wrapper.find('.hud-status').trigger('click')
    await nextTick()
    expect(aside.attributes('data-expanded')).toBe('false')
    expect(aside.attributes('style')).toContain('height: 34px')
  })

  it('opens the command palette with Cmd+K, Ctrl+K, and HUD trigger; closes with Escape', async () => {
    const { wrapper } = await mountApp('/wiki')
    expect(wrapper.find('[role="dialog"][aria-label="全局检索"]').exists()).toBe(false)

    window.dispatchEvent(
      new KeyboardEvent('keydown', {
        key: 'k',
        metaKey: true,
        bubbles: true,
        cancelable: true,
      }),
    )
    await nextTick()
    expect(wrapper.find('[role="dialog"][aria-label="全局检索"]').exists()).toBe(true)

    await wrapper.find('[role="dialog"]').trigger('keydown', { key: 'Escape' })
    await nextTick()
    expect(wrapper.find('[role="dialog"][aria-label="全局检索"]').exists()).toBe(false)

    window.dispatchEvent(
      new KeyboardEvent('keydown', {
        key: 'K',
        ctrlKey: true,
        bubbles: true,
        cancelable: true,
      }),
    )
    await nextTick()
    expect(wrapper.find('[role="dialog"][aria-label="全局检索"]').exists()).toBe(true)

    await wrapper.find('.command-modal__close').trigger('click')
    await nextTick()
    expect(wrapper.find('[role="dialog"][aria-label="全局检索"]').exists()).toBe(false)

    await wrapper.find('.hud-search').trigger('click')
    await nextTick()
    expect(wrapper.find('[role="dialog"][aria-label="全局检索"]').exists()).toBe(true)

    // Unrelated shortcuts must not open the palette.
    await wrapper.find('.command-modal__close').trigger('click')
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', altKey: true, bubbles: true }))
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'j', ctrlKey: true, bubbles: true }))
    await nextTick()
    expect(wrapper.find('[role="dialog"][aria-label="全局检索"]').exists()).toBe(false)
  })

  it('removes its global keyboard listener on unmount', async () => {
    const { wrapper } = await mountApp('/wiki')
    wrapper.unmount()
    mounted.splice(0)
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', metaKey: true, bubbles: true }))
    await nextTick()
    expect(document.body.querySelector('[aria-label="全局检索"]')).toBeNull()
  })
})

describe('App read-only browser session login', () => {
  it('establishes and clears a read-only session without exposing the token in DOM or URLs', async () => {
    vi.stubGlobal('WebSocket', StubWebSocket)
    let authIndex = 0
    const authResponses = [
      {
        ok: true,
        status: 200,
        text: async () => JSON.stringify({ expires_at: '2026-11-01T00:00:00Z' }),
      },
      {
        ok: true,
        status: 204,
        text: async () => '',
      },
    ]
    const fetchMock = vi.fn(async (input: RequestInfo | URL, _init?: RequestInit) => {
      const url = String(input)
      if (url === '/api/v1/catalog') {
        return {
          ok: true,
          status: 200,
          text: async () => JSON.stringify({ catalog: { spaces: {}, entity_registry: {} } }),
        }
      }
      return authResponses[authIndex++]
    })
    vi.stubGlobal('fetch', fetchMock)

    const { wrapper } = await mountApp('/wiki')
    expect(wrapper.find('.hud-identity__label').text()).toBe('未登录只读会话')

    await wrapper.find('.hud-identity__trigger').trigger('click')
    const form = wrapper.find('form[role="dialog"]')
    expect(form.exists()).toBe(true)
    await form.find('select[aria-label="主体类型"]').setValue('USER')
    await form.find('input[aria-label="主体标识"]').setValue('user:admin')
    await form.find('input[aria-label="访问令牌"]').setValue(TOKEN)
    await form.trigger('submit')
    await flushPromises()

    const authCallsAfterLogin = fetchMock.mock.calls.filter(([u]) => String(u) === '/api/v1/auth/session')
    expect(authCallsAfterLogin).toHaveLength(1)
    const [url, init] = authCallsAfterLogin[0] as [string, RequestInit]
    expect(url).toBe('/api/v1/auth/session')
    expect(url).not.toContain(TOKEN)
    expect(init.method).toBe('POST')
    expect(init.credentials).toBe('same-origin')
    expect(init.body).toBeUndefined()
    const headers = init.headers as Record<string, string>
    expect(headers.Authorization).toBe(`Bearer ${TOKEN}`)
    expect(headers['X-Erya-Principal-Kind']).toBe('USER')
    expect(headers['X-Erya-Identity-ID']).toBe('user:admin')
    expect(sessionState.authenticated).toBe(true)
    expect(sessionState.identityId).toBe('user:admin')
    expect(wrapper.find('form[role="dialog"]').exists()).toBe(false)
    expect(wrapper.find('.hud-identity__label').text()).toBe('人类用户 · user:admin')
    expect(wrapper.html()).not.toContain(TOKEN)
    expect(window.location.href).not.toContain(TOKEN)
    expect(window.localStorage.length).toBe(0)
    expect(window.sessionStorage.getItem('erya:session:v1')).not.toBeNull()

    expect(StubWebSocket.instances).toHaveLength(1)
    const ws = StubWebSocket.instances[0] as StubWebSocket
    expect(ws.url.endsWith('/api/v1/ws')).toBe(true)
    expect(ws.url).not.toContain(TOKEN)
    expect(ws.url).not.toContain('token')

    await wrapper.find('.hud-identity__trigger').trigger('click')
    const logoutPanel = wrapper.find('form[role="dialog"]')
    const logoutButton = logoutPanel.findAll('button').find((button) => button.text() === '退出会话')
    expect(logoutButton).toBeDefined()
    await logoutButton?.trigger('click')
    await flushPromises()

    const authCallsAfterLogout = fetchMock.mock.calls.filter(([u]) => String(u) === '/api/v1/auth/session')
    expect(authCallsAfterLogout).toHaveLength(2)
    const [deleteUrl, deleteInit] = authCallsAfterLogout[1] as [string, RequestInit]
    expect(deleteUrl).toBe('/api/v1/auth/session')
    expect(deleteInit.method).toBe('DELETE')
    expect(deleteInit.credentials).toBe('same-origin')
    expect((deleteInit.headers as Record<string, string>).Authorization).toBe(`Bearer ${TOKEN}`)
    expect(sessionState.authenticated).toBe(false)
    expect(activeCredentials()).toBeUndefined()
    expect(wrapper.find('.hud-identity__label').text()).toBe('未登录只读会话')
    expect(wrapper.find('form[role="dialog"]').exists()).toBe(false)
    expect(ws.closeCalls).toBe(1)
  })

  it('preserves the active identity on a rejected replacement login and rotates telemetry only after success', async () => {
    vi.stubGlobal('WebSocket', StubWebSocket)
    const tokenB = ['slice046', 'identity', 'b'].join('-')
    let authIndex = 0
    const authResponses = [
      {
        ok: true,
        status: 200,
        text: async () => JSON.stringify({ expires_at: '2026-11-01T00:00:00Z' }),
      },
      {
        ok: false,
        status: 401,
        text: async () => JSON.stringify({ code: 'UNAUTHENTICATED', message: 'denied' }),
      },
      {
        ok: true,
        status: 200,
        text: async () => '{}',
      },
    ]
    const fetchMock = vi.fn(async (input: RequestInfo | URL, _init?: RequestInit) => {
      if (String(input) === '/api/v1/catalog') {
        return {
          ok: true,
          status: 200,
          text: async () => JSON.stringify({ catalog: { spaces: {}, entity_registry: {} } }),
        }
      }
      return authResponses[authIndex++]
    })
    vi.stubGlobal('fetch', fetchMock)
    const { wrapper } = await mountApp('/wiki')

    await wrapper.find('.hud-identity__trigger').trigger('click')
    let form = wrapper.find('form[role="dialog"]')
    await form.find('input[aria-label="主体标识"]').setValue('user:admin')
    await form.find('input[aria-label="访问令牌"]').setValue(TOKEN)
    await form.trigger('submit')
    await flushPromises()
    expect(sessionState.authenticated).toBe(true)
    expect(sessionState.generation).toBe(1)
    expect(StubWebSocket.instances).toHaveLength(1)
    const firstSocket = StubWebSocket.instances[0] as StubWebSocket
    firstSocket.readyState = 1
    firstSocket.emitFrame({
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

    await wrapper.find('.hud-identity__trigger').trigger('click')
    form = wrapper.find('form[role="dialog"]')
    await form.find('select[aria-label="主体类型"]').setValue('AGENT')
    await form.find('input[aria-label="主体标识"]').setValue('agent:beta')
    await form.find('input[aria-label="访问令牌"]').setValue(tokenB)
    await form.trigger('submit')
    await flushPromises()

    expect(fetchMock.mock.calls.filter(([u]) => String(u) === '/api/v1/auth/session')).toHaveLength(2)
    expect(sessionState.authenticated).toBe(true)
    expect(sessionState.identityId).toBe('user:admin')
    expect(activeCredentials()?.identityId).toBe('user:admin')
    expect(sessionState.generation).toBe(1)
    expect(wrapper.find('.hud-identity__error').text()).toBe('身份或访问令牌校验失败，只读会话未建立')
    expect(wrapper.find('form[role="dialog"]').exists()).toBe(true)
    expect(firstSocket.closeCalls).toBe(0)
    expect(StubWebSocket.instances).toHaveLength(1)
    expect(telemetryState.events).toHaveLength(1)
    expect(telemetryState.cursor).toBe(12)

    form = wrapper.find('form[role="dialog"]')
    await form.find('input[aria-label="访问令牌"]').setValue(tokenB)
    await form.trigger('submit')
    await flushPromises()

    const authCalls3 = fetchMock.mock.calls.filter(([u]) => String(u) === '/api/v1/auth/session')
    expect(authCalls3).toHaveLength(3)
    const thirdCall = authCalls3[2] as [string, RequestInit]
    expect(thirdCall[0]).toBe('/api/v1/auth/session')
    expect(thirdCall[0]).not.toContain(tokenB)
    expect((thirdCall[1].headers as Record<string, string>)['X-Erya-Identity-ID']).toBe('agent:beta')
    expect(sessionState.identityId).toBe('agent:beta')
    expect(sessionState.authenticated).toBe(true)
    expect(sessionState.generation).toBe(2)
    expect(wrapper.find('form[role="dialog"]').exists()).toBe(false)
    expect(wrapper.find('.hud-identity__label').text()).toBe('智能体 · agent:beta')
    expect(firstSocket.closeCalls).toBe(1)
    expect(StubWebSocket.instances).toHaveLength(2)
    const secondSocket = StubWebSocket.instances[1] as StubWebSocket
    expect(secondSocket.url.endsWith('/api/v1/ws')).toBe(true)
    expect(secondSocket.url).not.toContain(tokenB)
    expect(telemetryState.events).toHaveLength(0)
    expect(telemetryState.cursor).toBeNull()
    expect(telemetryState.epoch).toBeNull()
    expect(wrapper.html()).not.toContain(TOKEN)
    expect(wrapper.html()).not.toContain(tokenB)
    expect(window.localStorage.length).toBe(0)
    expect(window.sessionStorage.getItem('erya:session:v1')).not.toBeNull()
  })

  it('shows unconfirmed logout with retry after DELETE failure and clears only after server confirmation', async () => {
    vi.stubGlobal('WebSocket', StubWebSocket)
    let authIndex = 0
    const authResponses = [
      {
        ok: true,
        status: 200,
        text: async () => JSON.stringify({ expires_at: '2026-11-01T00:00:00Z' }),
      },
      {
        ok: false,
        status: 500,
        text: async () => JSON.stringify({ code: 'INTERNAL', message: '服务内部错误' }),
      },
      {
        ok: true,
        status: 204,
        text: async () => '',
      },
    ]
    const fetchMock = vi.fn(async (input: RequestInfo | URL, _init?: RequestInit) => {
      if (String(input) === '/api/v1/catalog') {
        return {
          ok: true,
          status: 200,
          text: async () => JSON.stringify({ catalog: { spaces: {}, entity_registry: {} } }),
        }
      }
      return authResponses[authIndex++]
    })
    vi.stubGlobal('fetch', fetchMock)
    const { wrapper } = await mountApp('/wiki')

    await wrapper.find('.hud-identity__trigger').trigger('click')
    let form = wrapper.find('form[role="dialog"]')
    await form.find('input[aria-label="主体标识"]').setValue('user:admin')
    await form.find('input[aria-label="访问令牌"]').setValue(TOKEN)
    await form.trigger('submit')
    await flushPromises()
    const firstSocket = StubWebSocket.instances[0] as StubWebSocket
    firstSocket.readyState = 1
    firstSocket.emitFrame({
      kind: 'event',
      journal_epoch: 1,
      next_cursor: 8,
      record: {
        cursor: 8,
        journal_epoch: 1,
        event: {
          type: 'erya.space.config_changed',
          space_path: '/wiki',
          summary: '配置变更',
        },
      },
    })
    await nextTick()
    expect(telemetryState.events).toHaveLength(1)

    await wrapper.find('.hud-identity__trigger').trigger('click')
    form = wrapper.find('form[role="dialog"]')
    const logoutButton = form.findAll('button').find((button) => button.text() === '退出会话')
    expect(logoutButton).toBeDefined()
    await logoutButton?.trigger('click')
    await flushPromises()

    expect(fetchMock.mock.calls.filter(([u]) => String(u) === '/api/v1/auth/session')).toHaveLength(2)
    expect(sessionState.authenticated).toBe(false)
    expect(sessionState.signOutUnconfirmed).toBe(true)
    expect(sessionState.suspended).toBe(true)
    expect(sessionState.identityId).toBe('user:admin')
    expect(activeCredentials()).toBeUndefined()
    expect(sessionState.generation).toBe(2)
    expect(wrapper.find('.hud-identity__label').text()).toBe('退出未确认 · user:admin')
    expect(wrapper.find('.hud-identity__hint').text()).toBe('退出未确认')
    expect(wrapper.find('.hud-identity__error').text()).toBe('服务内部错误')
    const retryButton = wrapper.findAll('button').find((button) => button.text() === '重试退出会话')
    expect(retryButton).toBeDefined()
    expect(firstSocket.closeCalls).toBe(1)
    expect(StubWebSocket.instances).toHaveLength(1)
    expect(telemetryState.events).toHaveLength(0)
    expect(telemetryState.cursor).toBeNull()
    expect(telemetryState.status).toBe('idle')

    await retryButton?.trigger('click')
    await flushPromises()

    const authCalls3 = fetchMock.mock.calls.filter(([u]) => String(u) === '/api/v1/auth/session')
    expect(authCalls3).toHaveLength(3)
    const thirdCall = authCalls3[2] as [string, RequestInit]
    expect(thirdCall[0]).toBe('/api/v1/auth/session')
    expect(thirdCall[1].method).toBe('DELETE')
    expect((thirdCall[1].headers as Record<string, string>).Authorization).toContain(TOKEN)
    expect(sessionState.authenticated).toBe(false)
    expect(sessionState.signOutUnconfirmed).toBe(false)
    expect(sessionState.identityId).toBe('')
    expect(activeCredentials()).toBeUndefined()
    expect(sessionState.generation).toBe(3)
    expect(wrapper.find('.hud-identity__label').text()).toBe('未登录只读会话')
    expect(wrapper.find('form[role="dialog"]').exists()).toBe(false)
    expect(StubWebSocket.instances).toHaveLength(1)
  })

  it('shows a Chinese validation error and never calls fetch for an empty token', async () => {
    const fetchMock = vi.fn()
    vi.stubGlobal('fetch', fetchMock)
    const { wrapper } = await mountApp('/wiki')
    await wrapper.find('.hud-identity__trigger').trigger('click')
    const form = wrapper.find('form[role="dialog"]')
    await form.find('input[aria-label="主体标识"]').setValue('user:admin')
    await form.trigger('submit')
    await flushPromises()

    expect(fetchMock).not.toHaveBeenCalled()
    expect(wrapper.find('.hud-identity__error').text()).toBe('请输入只读会话所需的访问令牌')
    expect(wrapper.find('form[role="dialog"]').exists()).toBe(true)
    expect(sessionState.authenticated).toBe(false)
  })

  it('shows a Chinese error for rejected credentials and keeps the panel open', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue({
        ok: false,
        status: 401,
        text: async () => JSON.stringify({ code: 'UNAUTHENTICATED', message: 'denied' }),
      }),
    )
    const { wrapper } = await mountApp('/wiki')
    await wrapper.find('.hud-identity__trigger').trigger('click')
    const form = wrapper.find('form[role="dialog"]')
    await form.find('select[aria-label="主体类型"]').setValue('AGENT')
    await form.find('input[aria-label="主体标识"]').setValue('agent:reader')
    await form.find('input[aria-label="访问令牌"]').setValue(TOKEN)
    await form.trigger('submit')
    await flushPromises()

    expect(wrapper.find('.hud-identity__error').text()).toBe(
      '身份或访问令牌校验失败，只读会话未建立',
    )
    expect(wrapper.find('form[role="dialog"]').exists()).toBe(true)
    expect(sessionState.authenticated).toBe(false)
    expect(wrapper.html()).not.toContain(TOKEN)
  })

  it('suspends telemetry and search on an indeterminate replacement login and rotates only after a retried success', async () => {
    vi.stubGlobal('WebSocket', StubWebSocket)
    const tokenB = ['slice046', 'indeterminate', 'b'].join('-')
    let replacementAttempts = 0
    const calls: Array<{ url: string; init: RequestInit }> = []
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      calls.push({ url, init: init ?? {} })
      if (url === '/api/v1/auth/session' && method === 'POST') {
        const identity = (init?.headers as Record<string, string>)['X-Erya-Identity-ID']
        if (identity === 'agent:beta' && replacementAttempts === 0) {
          replacementAttempts += 1
          throw new TypeError('connection reset before response')
        }
        return {
          ok: true,
          status: 200,
          text: async () => JSON.stringify({ expires_at: '2026-11-01T00:00:00Z' }),
        }
      }
      if (url.startsWith('/api/v1/search')) {
        return {
          ok: false,
          status: 401,
          text: async () => JSON.stringify({ code: 'UNAUTHENTICATED', message: 'denied' }),
        }
      }
      throw new Error(`unexpected request ${method} ${url}`)
    })
    vi.stubGlobal('fetch', fetchMock)
    const { wrapper } = await mountApp('/wiki')

    await wrapper.find('.hud-identity__trigger').trigger('click')
    let form = wrapper.find('form[role="dialog"]')
    await form.find('input[aria-label="主体标识"]').setValue('user:admin')
    await form.find('input[aria-label="访问令牌"]').setValue(TOKEN)
    await form.trigger('submit')
    await flushPromises()
    expect(sessionState.generation).toBe(1)
    const firstSocket = StubWebSocket.instances[0] as StubWebSocket
    firstSocket.readyState = 1
    firstSocket.emitFrame({
      kind: 'event',
      journal_epoch: 1,
      next_cursor: 3,
      record: {
        cursor: 3,
        journal_epoch: 1,
        event: {
          type: 'erya.space.config_changed',
          space_path: '/wiki',
          summary: '身份 A 的事件',
        },
      },
    })
    await nextTick()
    expect(telemetryState.events).toHaveLength(1)

    await wrapper.find('.hud-identity__trigger').trigger('click')
    form = wrapper.find('form[role="dialog"]')
    await form.find('select[aria-label="主体类型"]').setValue('AGENT')
    await form.find('input[aria-label="主体标识"]').setValue('agent:beta')
    await form.find('input[aria-label="访问令牌"]').setValue(tokenB)
    await form.trigger('submit')
    await flushPromises()

    expect(sessionState.authenticated).toBe(false)
    expect(sessionState.suspended).toBe(true)
    expect(sessionState.signOutUnconfirmed).toBe(false)
    expect(sessionState.identityId).toBe('user:admin')
    expect(sessionState.generation).toBe(2)
    expect(activeCredentials()).toBeUndefined()
    expect(wrapper.find('.hud-identity__label').text()).toBe('会话待确认 · user:admin')
    expect(wrapper.find('.hud-identity__hint').text()).toBe('会话待确认')
    expect(wrapper.find('.hud-identity__error').text()).toBe(
      '无法连接 erya 服务，会话状态待确认，请重试',
    )
    expect(firstSocket.closeCalls).toBe(1)
    expect(StubWebSocket.instances).toHaveLength(1)
    expect(telemetryState.events).toHaveLength(0)
    expect(telemetryState.cursor).toBeNull()
    expect(telemetryState.status).toBe('idle')

    window.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'k', metaKey: true, bubbles: true, cancelable: true }),
    )
    await nextTick()
    const searchInput = wrapper.find('input[aria-label="检索关键词"]')
    await searchInput.setValue('suspended')
    await flushPromises()
    const searchCall = calls.find((call) => call.url.startsWith('/api/v1/search'))
    expect(searchCall).toBeDefined()
    const searchHeaders = searchCall?.init.headers as Record<string, string>
    expect(searchHeaders.Authorization).toBeUndefined()
    expect(searchHeaders['X-Erya-Identity-ID']).toBeUndefined()
    expect(searchHeaders['X-Erya-Principal-Kind']).toBeUndefined()
    expect(wrapper.find('.command-modal__alert').text()).toBe(
      '当前身份无权检索，或只读会话已失效',
    )
    expect(wrapper.findAll('[role="option"]')).toHaveLength(0)

    await wrapper
      .find('[role="dialog"][aria-label="全局检索"]')
      .trigger('keydown', { key: 'Escape' })
    await nextTick()
    form = wrapper.find('form[role="dialog"]')
    expect(form.exists()).toBe(true)
    await form.find('input[aria-label="访问令牌"]').setValue(tokenB)
    await form.trigger('submit')
    await flushPromises()

    expect(sessionState.authenticated).toBe(true)
    expect(sessionState.suspended).toBe(false)
    expect(sessionState.identityId).toBe('agent:beta')
    expect(sessionState.generation).toBe(3)
    expect(activeCredentials()?.token).toBe(tokenB)
    expect(wrapper.find('.hud-identity__label').text()).toBe('智能体 · agent:beta')
    expect(StubWebSocket.instances).toHaveLength(2)
    const secondSocket = StubWebSocket.instances[1] as StubWebSocket
    expect(secondSocket.url.endsWith('/api/v1/ws')).toBe(true)
    expect(secondSocket.url).not.toContain(tokenB)
  })

  it('aborts in-flight search, strips auth headers after failed logout, and uses retained credentials for retry', async () => {
    vi.stubGlobal('WebSocket', StubWebSocket)
    let resolveSearch!: (value: unknown) => void
    const pendingSearch = new Promise((resolve) => {
      resolveSearch = resolve
    })
    let searchAttempts = 0
    let deleteAttempts = 0
    const calls: Array<{ url: string; init: RequestInit }> = []
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      calls.push({ url, init: init ?? {} })
      if (url === '/api/v1/auth/session' && method === 'POST') {
        return {
          ok: true,
          status: 200,
          text: async () => JSON.stringify({ expires_at: '2026-11-01T00:00:00Z' }),
        }
      }
      if (url.startsWith('/api/v1/search')) {
        searchAttempts += 1
        if (searchAttempts === 1) {
          return pendingSearch
        }
        return {
          ok: false,
          status: 401,
          text: async () => JSON.stringify({ code: 'UNAUTHENTICATED', message: 'denied' }),
        }
      }
      if (url === '/api/v1/auth/session' && method === 'DELETE') {
        deleteAttempts += 1
        if (deleteAttempts === 1) {
          return {
            ok: false,
            status: 500,
            text: async () => JSON.stringify({ code: 'INTERNAL', message: '服务内部错误' }),
          }
        }
        return { ok: true, status: 204, text: async () => '' }
      }
      throw new Error(`unexpected request ${method} ${url}`)
    })
    vi.stubGlobal('fetch', fetchMock)
    const { wrapper } = await mountApp('/wiki')

    await wrapper.find('.hud-identity__trigger').trigger('click')
    let form = wrapper.find('form[role="dialog"]')
    await form.find('input[aria-label="主体标识"]').setValue('user:admin')
    await form.find('input[aria-label="访问令牌"]').setValue(TOKEN)
    await form.trigger('submit')
    await flushPromises()
    expect(sessionState.generation).toBe(1)

    window.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'k', metaKey: true, bubbles: true, cancelable: true }),
    )
    await nextTick()
    const searchInput = wrapper.find('input[aria-label="检索关键词"]')
    await searchInput.setValue('alpha')
    await flushPromises()
    expect(searchAttempts).toBe(1)
    const firstSearch = calls.find((call) => call.url.startsWith('/api/v1/search'))
    const firstSearchHeaders = firstSearch?.init.headers as Record<string, string>
    expect(firstSearchHeaders.Authorization).toContain(TOKEN)
    const firstSignal = firstSearch?.init.signal as AbortSignal
    expect(firstSignal.aborted).toBe(false)

    await wrapper.find('.hud-identity__trigger').trigger('click')
    form = wrapper.find('form[role="dialog"]')
    const logoutButton = form.findAll('button').find((button) => button.text() === '退出会话')
    expect(logoutButton).toBeDefined()
    await logoutButton?.trigger('click')
    await flushPromises()

    expect(firstSignal.aborted).toBe(true)
    expect(sessionState.authenticated).toBe(false)
    expect(sessionState.suspended).toBe(true)
    expect(sessionState.signOutUnconfirmed).toBe(true)
    expect(sessionState.identityId).toBe('user:admin')
    expect(sessionState.generation).toBe(2)
    expect(activeCredentials()).toBeUndefined()
    expect(wrapper.find('.hud-identity__label').text()).toBe('退出未确认 · user:admin')

    resolveSearch({
      ok: true,
      status: 200,
      text: async () =>
        JSON.stringify({
          hits: [
            {
              doc_id: 'entity:1',
              space_path: '/wiki',
              kind: 'ENTITY',
              entity_id: 'ent-1',
              title: '身份 A 的迟到结果',
              snippet: '不应显示',
              score: 1,
            },
          ],
        }),
    })
    await flushPromises()
    expect((searchInput.element as HTMLInputElement).value).toBe('')
    expect(wrapper.find('.command-result').exists()).toBe(false)
    expect(wrapper.find('.command-modal__empty').text()).toContain('输入关键词检索')

    await searchInput.setValue('beta')
    await flushPromises()
    expect(searchAttempts).toBe(2)
    const searchCalls = calls.filter((call) => call.url.startsWith('/api/v1/search'))
    const secondSearchHeaders = searchCalls[1]?.init.headers as Record<string, string>
    expect(secondSearchHeaders.Authorization).toBeUndefined()
    expect(secondSearchHeaders['X-Erya-Identity-ID']).toBeUndefined()
    expect(secondSearchHeaders['X-Erya-Principal-Kind']).toBeUndefined()
    expect(wrapper.find('.command-modal__alert').text()).toBe(
      '当前身份无权检索，或只读会话已失效',
    )
    expect(wrapper.find('.command-result').exists()).toBe(false)

    await wrapper
      .find('[role="dialog"][aria-label="全局检索"]')
      .trigger('keydown', { key: 'Escape' })
    await nextTick()
    const retryButton = wrapper.findAll('button').find((button) => button.text() === '重试退出会话')
    expect(retryButton).toBeDefined()
    await retryButton?.trigger('click')
    await flushPromises()

    const deleteCalls = calls.filter(
      (call) =>
        call.url === '/api/v1/auth/session' &&
        (call.init.method ?? '').toUpperCase() === 'DELETE',
    )
    expect(deleteCalls).toHaveLength(2)
    const retryHeaders = deleteCalls[1]?.init.headers as Record<string, string>
    expect(retryHeaders.Authorization).toContain(TOKEN)
    expect(retryHeaders['X-Erya-Identity-ID']).toBe('user:admin')
    expect(sessionState.authenticated).toBe(false)
    expect(sessionState.signOutUnconfirmed).toBe(false)
    expect(sessionState.suspended).toBe(false)
    expect(sessionState.generation).toBe(3)
    expect(activeCredentials()).toBeUndefined()
    expect(wrapper.find('.hud-identity__label').text()).toBe('未登录只读会话')
  })
})
