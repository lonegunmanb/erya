import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { afterEach, describe, expect, it, vi, type Mock } from 'vitest'
import { nextTick } from 'vue'
import { ApiError } from '../api/client'
import type { SearchApi, SearchHit, SearchResponse } from '../api/types'
import { createEryaRouter } from '../router'
import CommandSearchModal from './CommandSearchModal.vue'
import WorkspacePlaceholder from '../views/WorkspacePlaceholder.vue'

const mounted: Array<{ unmount: () => void }> = []

function track<T extends { unmount: () => void }>(wrapper: T): T {
  mounted.push(wrapper)
  return wrapper
}

afterEach(() => {
  for (const wrapper of mounted.splice(0)) {
    wrapper.unmount()
  }
  document.body.innerHTML = ''
  vi.useRealTimers()
  vi.restoreAllMocks()
})

function makeHit(overrides: Partial<SearchHit> = {}): SearchHit {
  return {
    doc_id: 'doc-1',
    space_path: '/wiki',
    kind: 'ENTITY',
    entity_id: 'ent-1',
    title: '尔雅',
    snippet: '词条摘要',
    score: 0.9,
    ...overrides,
  }
}

function makeSearchClient(impl?: SearchApi['search']): { client: SearchApi; search: Mock<SearchApi['search']> } {
  const resolved: SearchApi['search'] = impl ?? (async () => ({ hits: [] }))
  const search = vi.fn(resolved) as unknown as Mock<SearchApi['search']>
  return { client: { search }, search }
}

async function makeRouter(initial = '/wiki') {
  const router = createEryaRouter(createMemoryHistory())
  await router.push(initial)
  await router.isReady()
  return router
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

async function mountModal(options: {
  open?: boolean
  client?: SearchApi
  debounceMs?: number
  sessionGeneration?: number
  router?: Awaited<ReturnType<typeof makeRouter>>
} = {}) {
  const router = options.router ?? (await makeRouter())
  const { client } = makeSearchClient()
  const wrapper = track(
    mount(CommandSearchModal, {
      props: {
        open: options.open ?? true,
        client: options.client ?? client,
        debounceMs: options.debounceMs ?? 0,
        sessionGeneration: options.sessionGeneration ?? 0,
      },
      global: { plugins: [router] },
      attachTo: document.body,
    }),
  )
  await flushPromises()
  return { wrapper, router }
}

describe('CommandSearchModal', () => {
  it('renders only when open and focuses the search input', async () => {
    const router = await makeRouter()
    const { client } = makeSearchClient()
    const wrapper = track(
      mount(CommandSearchModal, {
        props: { open: false, client },
        global: { plugins: [router] },
        attachTo: document.body,
      }),
    )
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)

    await wrapper.setProps({ open: true })
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
    expect(wrapper.find('.command-modal__label').text()).toBe('全局检索')
    const input = wrapper.find('input[aria-label="检索关键词"]')
    expect(input.exists()).toBe(true)
    expect(document.activeElement).toBe(input.element)
  })

  it('searches with the trimmed query and safely renders escaped hits', async () => {
    const alertSpy = vi.spyOn(window, 'alert').mockImplementation(() => undefined)
    const payload = '<img src=x onerror=alert(1)>'
    const hits = [
      makeHit({
        doc_id: 'entity:1',
        entity_id: 'ent-1',
        title: payload,
        snippet: `<script>alert('${payload}')</script>`,
      }),
      makeHit({
        doc_id: 'term:2',
        kind: 'TERM',
        entity_id: null,
        title: '终端词条',
        snippet: '普通摘要',
        space_path: '/wiki/术语',
      }),
    ]
    const { client, search } = makeSearchClient(async () => ({ hits }))
    const { wrapper } = await mountModal({ client })

    await wrapper.find('input[aria-label="检索关键词"]').setValue('  尔雅  ')
    await flushPromises()

    expect(search).toHaveBeenCalledTimes(1)
    expect(search.mock.calls[0]?.[0]).toEqual({ query: '尔雅', limit: 20 })
    expect(search.mock.calls[0]?.[1]?.signal).toBeInstanceOf(AbortSignal)

    const results = wrapper.findAll('[role="option"]')
    expect(results).toHaveLength(2)
    expect(results[0]?.find('.command-result__title').text()).toBe(payload)
    expect(results[0]?.find('.command-result__snippet').text()).toContain(payload)
    expect(results[0]?.find('.command-result__meta').text()).toContain('实体')
    expect(results[1]?.find('.command-result__meta').text()).toContain('词条')
    expect(results[1]?.find('.command-result__meta').text()).toContain('/wiki/术语')
    expect(results[0]?.attributes('aria-selected')).toBe('true')
    expect(results[1]?.attributes('aria-selected')).toBe('false')

    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.find('script').exists()).toBe(false)
    expect(wrapper.html()).toContain('&lt;img src=x onerror=alert(1)&gt;')
    expect(alertSpy).not.toHaveBeenCalled()
  })

  it('does not fetch for blank queries and explains how to search', async () => {
    const { client, search } = makeSearchClient()
    const { wrapper } = await mountModal({ client })

    await wrapper.find('input[aria-label="检索关键词"]').setValue('   ')
    await flushPromises()

    expect(search).not.toHaveBeenCalled()
    expect(wrapper.find('.command-modal__empty').text()).toContain('输入关键词检索')
  })

  it('shows an explicit empty state when there are no hits', async () => {
    const { client } = makeSearchClient(async () => ({ hits: [] }))
    const { wrapper } = await mountModal({ client })

    await wrapper.find('input[aria-label="检索关键词"]').setValue('不存在')
    await flushPromises()

    expect(wrapper.find('.command-modal__empty').text()).toContain('未找到匹配结果')
  })

  it('supports wrapping arrow navigation, Enter navigation, and closing', async () => {
    const { client } = makeSearchClient(async () => ({
      hits: [
        makeHit({ entity_id: 'ent-1', title: '第一条' }),
        makeHit({ entity_id: 'ent-2', title: '第二条' }),
      ],
    }))
    const router = await makeRouter('/wiki')
    const { wrapper } = await mountModal({ client, router })
    const input = wrapper.find('input[aria-label="检索关键词"]')
    await input.setValue('alpha')
    await flushPromises()

    const results = () => wrapper.findAll('[role="option"]')
    expect(results()[0]?.attributes('aria-selected')).toBe('true')

    await input.trigger('keydown', { key: 'ArrowDown' })
    expect(results()[1]?.attributes('aria-selected')).toBe('true')

    await input.trigger('keydown', { key: 'ArrowDown' })
    expect(results()[0]?.attributes('aria-selected')).toBe('true')

    await input.trigger('keydown', { key: 'ArrowUp' })
    expect(results()[1]?.attributes('aria-selected')).toBe('true')

    await input.trigger('keydown', { key: 'Enter' })
    await flushPromises()

    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(router.currentRoute.value.path).toBe('/wiki/ent-2')
    expect(router.currentRoute.value.params.entityId).toBe('ent-2')
  })

  it('navigates on click and uses doc_id fallback for entity hits without entity_id', async () => {
    const { client } = makeSearchClient(async () => ({
      hits: [
        makeHit({ entity_id: 'ent-1', kind: 'ENTITY', doc_id: 'doc-1' }),
        makeHit({ entity_id: null, kind: 'ENTITY', doc_id: 'doc-9', title: '仅文档标识' }),
      ],
    }))
    const router = await makeRouter('/wiki')
    const { wrapper } = await mountModal({ client, router })
    await wrapper.find('input[aria-label="检索关键词"]').setValue('x')
    await flushPromises()

    const options = wrapper.findAll('[role="option"]')
    await options[1]?.trigger('click')
    await flushPromises()
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(router.currentRoute.value.path).toBe('/wiki/doc-9')
  })

  it.each([
    {
      name: 'TERM without entity_id opened with Enter',
      hit: {
        doc_id: 'term:term-3',
        space_path: '/wiki/术语',
        kind: 'TERM',
        title: '仅词条',
        snippet: '词条摘要',
        score: 0.8,
      },
      expectedQuery: { kind: 'TERM', ref: 'term:term-3' },
      expectedContext: '选中记录：TERM · term:term-3',
      trigger: 'enter' as const,
    },
    {
      name: 'OBSERVATION without entity_id opened with click',
      hit: {
        doc_id: 'observation:obs-22',
        space_path: '/wiki/证据',
        kind: 'OBSERVATION',
        title: '原始依据',
        snippet: '原始摘录',
        score: 0.7,
      },
      expectedQuery: { kind: 'OBSERVATION', ref: 'observation:obs-22' },
      expectedContext: '选中记录：OBSERVATION · observation:obs-22',
      trigger: 'click' as const,
    },
    {
      name: 'REVISION with numeric rev_id opened with click',
      hit: {
        doc_id: 'revision:doc-7',
        space_path: '/wiki/修订',
        kind: 'REVISION',
        rev_id: 42,
        title: '修订 42',
        snippet: '新增事实',
        score: 0.6,
      },
      expectedQuery: { kind: 'REVISION', ref: '42', doc: 'revision:doc-7' },
      expectedContext: '选中记录：REVISION · 42 · revision:doc-7',
      trigger: 'click' as const,
    },
    {
      name: 'REVISION without rev_id falls back to doc_id',
      hit: {
        doc_id: 'revision:doc-8',
        space_path: '/wiki/修订',
        kind: 'REVISION',
        title: '旧修订',
        snippet: '历史内容',
        score: 0.5,
      },
      expectedQuery: { kind: 'REVISION', ref: 'revision:doc-8', doc: 'revision:doc-8' },
      expectedContext: '选中记录：REVISION · revision:doc-8 · revision:doc-8',
      trigger: 'enter' as const,
    },
  ])('routes $name to a distinguishable selected-record target', async ({ hit, expectedQuery, expectedContext, trigger }) => {
    const { client } = makeSearchClient(async () => ({ hits: [hit] }))
    const router = await makeRouter('/wiki')
    const { wrapper } = await mountModal({ client, router })
    const input = wrapper.find('input[aria-label="检索关键词"]')
    await input.setValue('target')
    await flushPromises()
    expect(wrapper.findAll('[role="option"]')).toHaveLength(1)

    if (trigger === 'enter') {
      await input.trigger('keydown', { key: 'Enter' })
    } else {
      await wrapper.find('[role="option"]').trigger('click')
    }
    await flushPromises()

    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(router.currentRoute.value.path).toBe('/wiki')
    expect(router.currentRoute.value.query).toEqual(expectedQuery)

    const placeholder = track(
      mount(WorkspacePlaceholder, {
        global: { plugins: [router] },
      }),
    )
    expect(placeholder.find('.workspace-placeholder__context').text()).toContain(expectedContext)
  })

  it('clears prior hits immediately on query change and ignores Enter/click while the replacement is pending', async () => {
    vi.useFakeTimers()
    const first = deferred<SearchResponse>()
    const second = deferred<SearchResponse>()
    const { client, search } = makeSearchClient((_query, options) => {
      void options
      return search.mock.calls.length === 1 ? first.promise : second.promise
    })
    const router = await makeRouter('/wiki')
    const wrapper = track(
      mount(CommandSearchModal, {
        props: { open: true, client, debounceMs: 50 },
        global: { plugins: [router] },
        attachTo: document.body,
      }),
    )
    await vi.advanceTimersByTimeAsync(0)
    const input = wrapper.find('input[aria-label="检索关键词"]')
    await input.setValue('alpha')
    await vi.advanceTimersByTimeAsync(50)
    expect(search).toHaveBeenCalledTimes(1)
    first.resolve({ hits: [makeHit({ entity_id: 'ent-old', title: '旧结果' })] })
    await flushPromises()
    expect(wrapper.findAll('[role="option"]')).toHaveLength(1)
    const staleOption = wrapper.find('[role="option"]').element as HTMLElement

    await input.setValue('beta')
    await nextTick()
    expect(wrapper.findAll('[role="option"]')).toHaveLength(0)
    expect(wrapper.find('.command-modal__empty').text()).toContain('正在检索…')

    await input.trigger('keydown', { key: 'Enter' })
    staleOption.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    await flushPromises()
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(router.currentRoute.value.path).toBe('/wiki')
    expect(router.currentRoute.value.query).toEqual({})
    expect(search).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(50)
    expect(search).toHaveBeenCalledTimes(2)
    expect(wrapper.findAll('[role="option"]')).toHaveLength(0)
    await input.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(router.currentRoute.value.path).toBe('/wiki')

    second.resolve({ hits: [makeHit({ entity_id: 'ent-new', title: '新结果' })] })
    await flushPromises()
    expect(wrapper.findAll('[role="option"]')).toHaveLength(1)
    await wrapper.find('[role="option"]').trigger('click')
    await flushPromises()
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(router.currentRoute.value.path).toBe('/wiki/ent-new')
  })

  it('ignores Enter, arrows, and Escape during IME composition while preserving normal shortcuts afterward', async () => {
    const { client } = makeSearchClient(async () => ({
      hits: [
        makeHit({ entity_id: 'ent-1', title: '第一条' }),
        makeHit({ entity_id: 'ent-2', title: '第二条' }),
      ],
    }))
    const router = await makeRouter('/wiki')
    const { wrapper } = await mountModal({ client, router })
    const input = wrapper.find('input[aria-label="检索关键词"]')
    await input.setValue('ci')
    await flushPromises()
    const results = () => wrapper.findAll('[role="option"]')
    expect(results()[0]?.attributes('aria-selected')).toBe('true')

    await input.trigger('compositionstart')

    const dispatch = (key: string, init: KeyboardEventInit = {}) => {
      const event = new KeyboardEvent('keydown', {
        key,
        bubbles: true,
        cancelable: true,
        ...init,
      })
      input.element.dispatchEvent(event)
      return event
    }

    const composingEnter = dispatch('Enter')
    expect(composingEnter.defaultPrevented).toBe(false)
    const composingDown = dispatch('ArrowDown')
    expect(composingDown.defaultPrevented).toBe(false)
    const composingEscape = dispatch('Escape')
    expect(composingEscape.defaultPrevented).toBe(false)
    await nextTick()
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(router.currentRoute.value.path).toBe('/wiki')
    expect(results()[0]?.attributes('aria-selected')).toBe('true')
    expect(results()[1]?.attributes('aria-selected')).toBe('false')

    await input.trigger('compositionend')
    const isComposingEnter = dispatch('Enter', { isComposing: true })
    expect(isComposingEnter.defaultPrevented).toBe(false)
    const legacyEvent = new KeyboardEvent('keydown', {
      key: 'Enter',
      bubbles: true,
      cancelable: true,
    })
    Object.defineProperty(legacyEvent, 'keyCode', { value: 229 })
    input.element.dispatchEvent(legacyEvent)
    expect(legacyEvent.defaultPrevented).toBe(false)
    await nextTick()
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(router.currentRoute.value.path).toBe('/wiki')

    await input.trigger('keydown', { key: 'ArrowDown' })
    expect(results()[1]?.attributes('aria-selected')).toBe('true')
    await input.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(router.currentRoute.value.path).toBe('/wiki/ent-2')
  })

  it('enters on an empty result list is a no-op', async () => {
    const { client } = makeSearchClient(async () => ({ hits: [] }))
    const router = await makeRouter('/wiki')
    const { wrapper } = await mountModal({ client, router })
    const input = wrapper.find('input[aria-label="检索关键词"]')
    await input.setValue('none')
    await flushPromises()
    await input.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(router.currentRoute.value.path).toBe('/wiki')
  })

  it('closes on Escape and backdrop click, but not on internal clicks', async () => {
    const { client } = makeSearchClient()
    const { wrapper } = await mountModal({ client })

    await wrapper.find('[role="dialog"]').trigger('click')
    expect(wrapper.emitted('close')).toBeUndefined()

    await wrapper.find('.command-modal-backdrop').trigger('click')
    expect(wrapper.emitted('close')).toHaveLength(1)

    await wrapper.find('[role="dialog"]').trigger('keydown', { key: 'Escape' })
    expect(wrapper.emitted('close')).toHaveLength(2)
  })

  it.each([
    {
      name: 'permission/session failure',
      error: new ApiError(401, 'UNAUTHENTICATED', 'unauthorized'),
      expected: '当前身份无权检索，或只读会话已失效',
    },
    {
      name: 'service unavailable',
      error: new ApiError(503, 'SEARCH_DISABLED', 'search disabled'),
      expected: '检索服务暂不可用，请稍后重试',
    },
    {
      name: 'generic API failure',
      error: new ApiError(500, 'INTERNAL', '服务内部错误'),
      expected: '服务内部错误',
    },
    {
      name: 'network failure',
      error: new TypeError('Failed to fetch'),
      expected: '无法连接 erya 服务，检索失败',
    },
  ])('renders a human-readable error for $name', async ({ error, expected }) => {
    const { client } = makeSearchClient(async () => {
      throw error
    })
    const { wrapper } = await mountModal({ client })
    await wrapper.find('input[aria-label="检索关键词"]').setValue('boom')
    await flushPromises()

    expect(wrapper.find('.command-modal__alert').text()).toBe(expected)
    expect(wrapper.findAll('[role="option"]')).toHaveLength(0)
    expect(wrapper.find('.command-modal__empty').exists()).toBe(false)
  })

  it('ignores stale out-of-order responses and aborts the prior request', async () => {
    const first = deferred<SearchResponse>()
    const second = deferred<SearchResponse>()
    const signals: Array<AbortSignal | undefined> = []
    const calls: SearchApi['search'] = (_query, options) => {
      signals.push(options?.signal)
      return signals.length === 1 ? first.promise : second.promise
    }
    const { client, search } = makeSearchClient(calls)
    const { wrapper } = await mountModal({ client })
    const input = wrapper.find('input[aria-label="检索关键词"]')

    await input.setValue('a')
    await nextTick()
    expect(search).toHaveBeenCalledTimes(1)
    await input.setValue('ab')
    await nextTick()
    expect(search).toHaveBeenCalledTimes(2)
    expect(signals[0]?.aborted).toBe(true)
    expect(signals[1]?.aborted).toBe(false)

    second.resolve({ hits: [makeHit({ entity_id: 'fresh', title: '最新结果' })] })
    await flushPromises()
    expect(wrapper.find('.command-result__title').text()).toBe('最新结果')

    first.resolve({ hits: [makeHit({ entity_id: 'stale', title: '过期结果' })] })
    await flushPromises()
    expect(wrapper.findAll('[role="option"]')).toHaveLength(1)
    expect(wrapper.find('.command-result__title').text()).toBe('最新结果')
  })

  it('aborts pending searches and discards late responses when closed', async () => {
    const pending = deferred<SearchResponse>()
    const signals: Array<AbortSignal | undefined> = []
    const { client } = makeSearchClient((_query, options) => {
      signals.push(options?.signal)
      return pending.promise
    })
    const { wrapper } = await mountModal({ client })
    const input = wrapper.find('input[aria-label="检索关键词"]')
    await input.setValue('pending')
    await nextTick()
    expect(signals[0]?.aborted).toBe(false)

    await wrapper.setProps({ open: false })
    expect(signals[0]?.aborted).toBe(true)
    pending.resolve({ hits: [makeHit({ title: '迟到结果' })] })
    await flushPromises()

    await wrapper.setProps({ open: true })
    await flushPromises()
    expect((wrapper.find('input[aria-label="检索关键词"]').element as HTMLInputElement).value).toBe('')
    expect(wrapper.find('.command-result__title').exists()).toBe(false)
    expect(wrapper.find('.command-modal__empty').text()).toContain('输入关键词检索')
  })

  it('ignores AbortError without showing an error alert', async () => {
    const { client } = makeSearchClient(async () => {
      throw new DOMException('aborted', 'AbortError')
    })
    const { wrapper } = await mountModal({ client })
    await wrapper.find('input[aria-label="检索关键词"]').setValue('abort')
    await flushPromises()
    expect(wrapper.find('.command-modal__alert').exists()).toBe(false)
  })

  it('supports debounced search and cancels superseded timers', async () => {
    vi.useFakeTimers()
    const { client, search } = makeSearchClient(async () => ({ hits: [] }))
    const router = await makeRouter()
    const wrapper = track(
      mount(CommandSearchModal, {
        props: { open: true, client, debounceMs: 50 },
        global: { plugins: [router] },
        attachTo: document.body,
      }),
    )
    await vi.advanceTimersByTimeAsync(0)
    const input = wrapper.find('input[aria-label="检索关键词"]')
    await input.setValue('a')
    await vi.advanceTimersByTimeAsync(30)
    expect(search).not.toHaveBeenCalled()
    await input.setValue('ab')
    await vi.advanceTimersByTimeAsync(30)
    expect(search).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(20)
    await flushPromises()
    expect(search).toHaveBeenCalledTimes(1)
    expect(search.mock.calls[0]?.[0].query).toBe('ab')
  })

  it('aborts in-flight searches and clears displayed results when the session generation changes', async () => {
    const pending = deferred<SearchResponse>()
    const signals: Array<AbortSignal | undefined> = []
    const { client, search } = makeSearchClient((_query, options) => {
      signals.push(options?.signal)
      if (signals.length === 1) {
        return pending.promise
      }
      return Promise.resolve({
        hits: [makeHit({ entity_id: 'ent-new', title: '新会话结果' })],
      })
    })
    const { wrapper } = await mountModal({ client, sessionGeneration: 0 })
    const input = wrapper.find('input[aria-label="检索关键词"]')
    await input.setValue('alpha')
    await nextTick()
    expect(search).toHaveBeenCalledTimes(1)
    expect(signals[0]?.aborted).toBe(false)

    await wrapper.setProps({ sessionGeneration: 1 })
    await flushPromises()
    expect(signals[0]?.aborted).toBe(true)
    expect((input.element as HTMLInputElement).value).toBe('')
    expect(wrapper.find('.command-result').exists()).toBe(false)
    expect(wrapper.find('.command-modal__alert').exists()).toBe(false)
    expect(wrapper.find('.command-modal__empty').text()).toContain('输入关键词检索')

    pending.resolve({ hits: [makeHit({ entity_id: 'ent-stale', title: '旧会话结果' })] })
    await flushPromises()
    expect(wrapper.find('.command-result').exists()).toBe(false)

    await input.setValue('beta')
    await flushPromises()
    expect(search).toHaveBeenCalledTimes(2)
    expect(wrapper.find('.command-result__title').text()).toBe('新会话结果')
  })
})
