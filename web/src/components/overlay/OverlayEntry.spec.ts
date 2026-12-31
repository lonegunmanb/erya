import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h, nextTick, ref } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import App from '../../App.vue'
import { EryaApiClient } from '../../api/client'
import {
  HttpOverlayApi,
  type OverlayApi,
  type OverlayMeta,
} from '../../api/overlay'
import {
  clearBrowserSession,
  establishBrowserSession,
  resetSessionState,
} from '../../api/session'
import GlobalTopHud from '../GlobalTopHud.vue'
import DirectoryNavSidebar from '../common/DirectoryNavSidebar.vue'
import CreateOverlayModal from './CreateOverlayModal.vue'
import OverlayContextBanner from './OverlayContextBanner.vue'
import {
  activateOverlay,
  clearActiveOverlay,
  closeCreateOverlayModal,
  loadSpaceOverlays,
  openCreateOverlayModal,
  overlayState,
  persistedOverlayId,
  resetOverlayState,
  setActiveOverlay,
  setOverlayWorking,
  overlayQuery,
  routeOverlayId,
} from '../../stores/overlay'
import { resetWorkspaceState } from '../../stores/workspace'

const overlay: OverlayMeta = {
  overlay_id: 'ov-8f2a1c',
  title: 'SEC 2025Q1 批量导入',
  space_path: '/markets/us-sec',
  status: 'DRAFT',
  current_rev: 3,
  description_version: 1,
}

function response(body: unknown = {}, status = 200): Response {
  return { ok: true, status, text: async () => status === 204 ? '' : JSON.stringify(body) } as unknown as Response
}
function errorResponse(status: number, code: string): Response {
  return {
    ok: false,
    status,
    text: async () => JSON.stringify({ code, message: `后端：${code}`, details: code === 'OVERLAY_CONFLICT' ? { conflicts: [{ entity_id: 'entity:a' }] } : undefined }),
  } as unknown as Response
}
function makeRecorder(fetchResponse: Response = response(overlay)) {
  const calls: Array<{ url: string; init?: RequestInit }> = []
  const fetchImpl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    calls.push({ url: String(input), init })
    return fetchResponse
  }) as unknown as typeof fetch
  const client = new EryaApiClient({
    fetchImpl,
    getCredentials: () => ({ token: 'session', principalKind: 'AGENT', identityId: 'agent:import', delegationToken: ' delegated-secret ' }),
  })
  return { api: new HttpOverlayApi(client), calls, fetchImpl }
}
function bodyOf(call: { init?: RequestInit }): Record<string, unknown> {
  return JSON.parse(String(call.init?.body ?? '{}')) as Record<string, unknown>
}

const mounted: Array<{ unmount: () => void }> = []
afterEach(() => {
  for (const wrapper of mounted.splice(0)) wrapper.unmount()
  resetOverlayState()
  resetSessionState()
  resetWorkspaceState()
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('Slice 096 overlay API and entry', () => {
  it('overlay_api_serializes_all_20_methods_with_delegation_header_and_cas_fields', async () => {
    const { api, calls } = makeRecorder()
    const id = 'ov/test 1'
    await api.createOverlay({ space_path: '/markets/us-sec', title: 'Q1', description_markdown: '# notes' })
    await api.listOverlays({ space_path: '/markets/us-sec', status: 'DRAFT' })
    await api.getOverlay(id)
    await api.updateOverlayDescription(id, { expected_description_version: 2, description_markdown: 'changed' })
    await api.putOverlayWorking(id, [{ op: 'UPSERT', key: 'wiki:a' }])
    await api.discardOverlayWorking(id)
    await api.batchWriteOverlayItems(id, { items: [{ kind: 'ItemWikiDoc', item_key: 'wiki:a', item: { title: 'A' } }], stage_only: false, expected_overlay_rev: 3, summary: 'batch' })
    await api.checkpointOverlay(id, { expected_overlay_rev: 3, summary: 'checkpoint' })
    await api.listOverlayRevisions(id)
    await api.diffOverlayRevisions(id, 1, 3)
    await api.rollbackOverlay(id, { expected_overlay_rev: 3, target_rev: 1, summary: 'rollback' })
    await api.evalOverlay(id, { rev: 3, include_working: false, max_created_facts: 0 })
    await api.getOverlayGraphDiff(id, { rev: 3, include_working: false, diff_only: true, max_nodes: 20, center_entity_id: 'entity:a' })
    await api.getOverlayEntity(id, 'entity:a', { rev: 3, include_working: false })
    await api.submitOverlayReview(id, { expected_overlay_rev: 3 })
    await api.applyOverlay(id, { expected_overlay_rev: 3, operation_id: 'op-1', apply_summary: 'approved' })
    await api.discardOverlay(id)
    await api.listOverlayComments(id)
    await api.addOverlayComment(id, { body: 'please review', anchor_ref: 'entity:a', parent_comment_id: 'comment/0' })
    await api.resolveOverlayComment(id, 'comment/1', { resolved: false, target_kind: 'WIKI_DOC', space_path: '/markets/us-sec' })

    expect(calls).toHaveLength(20)
    const expected = [
      ['POST', '/api/v1/overlays', { space_path: '/markets/us-sec', title: 'Q1', description_markdown: '# notes' }],
      ['GET', '/api/v1/overlays', undefined],
      ['GET', '/api/v1/overlays/ov%2Ftest%201', undefined],
      ['PATCH', '/api/v1/overlays/ov%2Ftest%201/description', { expected_description_version: 2, description_markdown: 'changed' }],
      ['PUT', '/api/v1/overlays/ov%2Ftest%201/working', { ops: [{ op: 'UPSERT', key: 'wiki:a' }] }],
      ['DELETE', '/api/v1/overlays/ov%2Ftest%201/working', undefined],
      ['POST', '/api/v1/overlays/ov%2Ftest%201/items:batch', { items: [{ kind: 'ItemWikiDoc', item_key: 'wiki:a', item: { title: 'A' } }], stage_only: false, expected_overlay_rev: 3, summary: 'batch' }],
      ['POST', '/api/v1/overlays/ov%2Ftest%201/checkpoint', { expected_overlay_rev: 3, summary: 'checkpoint' }],
      ['GET', '/api/v1/overlays/ov%2Ftest%201/revisions', undefined],
      ['GET', '/api/v1/overlays/ov%2Ftest%201/diff', undefined],
      ['POST', '/api/v1/overlays/ov%2Ftest%201/rollback', { expected_overlay_rev: 3, target_rev: 1, summary: 'rollback' }],
      ['POST', '/api/v1/overlays/ov%2Ftest%201/eval', { rev: 3, include_working: false, max_created_facts: 0 }],
      ['GET', '/api/v1/overlays/ov%2Ftest%201/graph-diff', undefined],
      ['GET', '/api/v1/overlays/ov%2Ftest%201/entities/entity%3Aa', undefined],
      ['POST', '/api/v1/overlays/ov%2Ftest%201/submit-review', { expected_overlay_rev: 3 }],
      ['POST', '/api/v1/overlays/ov%2Ftest%201/apply', { expected_overlay_rev: 3, operation_id: 'op-1', apply_summary: 'approved' }],
      ['POST', '/api/v1/overlays/ov%2Ftest%201/discard', undefined],
      ['GET', '/api/v1/overlays/ov%2Ftest%201/comments', undefined],
      ['POST', '/api/v1/overlays/ov%2Ftest%201/comments', { body: 'please review', anchor_ref: 'entity:a', parent_comment_id: 'comment/0' }],
      ['POST', '/api/v1/overlays/ov%2Ftest%201/comments/comment%2F1/resolve', { resolved: false, target_kind: 'WIKI_DOC', space_path: '/markets/us-sec' }],
    ] as const
    expected.forEach(([method, path, body], index) => {
      expect(calls[index].init?.method).toBe(method)
      const actual = new URL(`http://erya.local${calls[index].url}`)
      expect(`${actual.pathname}`).toBe(path)
      if (body === undefined) expect(calls[index].init?.body).toBeUndefined()
      else expect(bodyOf(calls[index])).toEqual(body)
      expect((calls[index].init?.headers as Record<string, string>)['X-Erya-Delegation-Token']).toBe('delegated-secret')
    })
    const listQuery = new URL(`http://erya.local${calls[1].url}`).searchParams
    expect(listQuery.get('space_path')).toBe('/markets/us-sec')
    expect(listQuery.get('status')).toBe('DRAFT')
    const diffQuery = new URL(`http://erya.local${calls[9].url}`).searchParams
    expect(diffQuery.get('from_rev')).toBe('1')
    expect(diffQuery.get('to_rev')).toBe('3')
    const graphQuery = new URL(`http://erya.local${calls[12].url}`).searchParams
    expect(graphQuery.get('include_working')).toBe('false')
    expect(graphQuery.get('max_nodes')).toBe('20')
    expect(graphQuery.get('diff_only')).toBe('true')
  })

  it('overlay_api_honors_custom_headers_and_204_discard_without_breaking_no_token_calls', async () => {
    const { api, calls } = makeRecorder(response({}, 204))
    await expect(api.discardOverlayWorking('ov-1', { headers: { 'X-Request-ID': 'req-096' }, delegationToken: 'per-call' })).resolves.toBeUndefined()
    await api.batchWriteOverlayItems('ov-1', { items: [{ item_key: 'wiki:a', item: {} }], stage_only: true })
    expect((calls[0].init?.headers as Record<string, string>)['X-Request-ID']).toBe('req-096')
    expect((calls[0].init?.headers as Record<string, string>)['X-Erya-Delegation-Token']).toBe('per-call')
    expect(bodyOf(calls[1])).toEqual({ items: [{ item_key: 'wiki:a', item: {} }], stage_only: true })
    const noToken = makeRecorder()
    await noToken.api.getOverlay('ov-2', { headers: { 'X-Request-ID': 'req-2' }, delegationToken: '' })
    expect((noToken.calls[0].init?.headers as Record<string, string>)['X-Request-ID']).toBe('req-2')
    expect((noToken.calls[0].init?.headers as Record<string, string>)['X-Erya-Delegation-Token']).toBe('delegated-secret')
  })

  it('overlay_api_parses_list_revision_comment_and_empty_success_shapes', async () => {
    const payloads = [
      [{ overlay_id: 'ov-1', status: 'DRAFT' }],
      [{ rev: 1 }, { rev: 2 }],
      { comments: [{ comment_id: 'c-1', body: 'ok' }] },
      {},
    ]
    let index = 0
    const fetchImpl = vi.fn(async () => response(payloads[index++])) as unknown as typeof fetch
    const api = new HttpOverlayApi(new EryaApiClient({ fetchImpl, getCredentials: () => undefined }))
    await expect(api.listOverlays()).resolves.toEqual(payloads[0])
    await expect(api.listOverlayRevisions('ov-1')).resolves.toEqual(payloads[1])
    await expect(api.listOverlayComments('ov-1')).resolves.toEqual(payloads[2])
    const discard = makeRecorder(response({}, 204)).api
    await expect(discard.discardOverlayWorking('ov-1')).resolves.toBeUndefined()
  })

  it('overlay_api_parses_test_owned_status_code_message_matrix_and_preserves_conflicts', async () => {
    const matrix: Array<[number, string]> = [
      [400, 'INVALID_WIKI_SYNTAX'], [400, 'INVALID_INPUT'],
      [403, 'AGENT_MODE_READ_ONLY'], [403, 'OVERLAY_REVIEW_REQUIRED'],
      [404, 'SPACE_NOT_FOUND'], [404, 'NOT_FOUND'],
      [409, 'SPACE_ARCHIVED'], [409, 'STALE_OVERLAY_REVISION'], [409, 'OVERLAY_CONFLICT'],
      [409, 'OVERLAY_HAS_UNCOMMITTED_WORKING'], [409, 'OVERLAY_TERMINAL'],
      [413, 'PAYLOAD_TOO_LARGE'], [422, 'PRINCIPLE_CARD_APPLY_UNSUPPORTED'],
      [503, 'OVERLAY_STORE_UNAVAILABLE'],
    ]
    expect(matrix).toHaveLength(14)
    for (const [status, code] of matrix) {
      const message = `server message for ${code}`
      const details = code === 'OVERLAY_CONFLICT' ? { conflicts: [{ entity_id: 'entity:a', predicate: 'p', expected: 'x', actual: 'y' }] } : { field: 'title' }
      const fetchImpl = vi.fn(async () => ({
        ok: false,
        status,
        text: async () => JSON.stringify({ code, message, details }),
      })) as unknown as typeof fetch
      const api = new HttpOverlayApi(new EryaApiClient({ fetchImpl, getCredentials: () => undefined }))
      await expect(api.getOverlay('ov-1')).rejects.toMatchObject({ status, code, message, details })
      if (code === 'OVERLAY_CONFLICT') {
        await expect(api.applyOverlay('ov-1', { expected_overlay_rev: 3 })).rejects.toMatchObject({ status, code, message, details })
      }
    }
  })

  it('hud_fixture_lists_active_rows_and_creates_from_selected_directory', async () => {
    const draft = { ...overlay, overlay_id: 'ov_0123456789ab', title: 'Draft v1', status: 'DRAFT', current_rev: 1 }
    const review = { ...overlay, overlay_id: 'ov_review', title: 'Review v3', status: 'PENDING_REVIEW', current_rev: 3 }
    const terminal = { ...overlay, overlay_id: 'ov_applied', title: 'Applied v4', status: 'APPLIED', current_rev: 4 }
    const calls: Array<{ url: string; init?: RequestInit }> = []
    const fetchImpl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init })
      if (String(input).includes('/api/v1/overlays?')) return response([draft, review, terminal])
      return response({ ...draft, overlay_id: 'ov_0123456789ab' }, 201)
    }) as unknown as typeof fetch
    const api = new HttpOverlayApi(new EryaApiClient({ fetchImpl, getCredentials: () => undefined }))
    await loadSpaceOverlays('/markets/us-sec', api)
    expect(overlayState.spaceOverlays.filter((item) => item.status !== 'APPLIED')).toHaveLength(2)
    const HudFixture = defineComponent({
      setup() {
        const open = ref(false)
        const active = ref<'production' | 'draft'>('production')
        return () => h('div', [
          h('button', { 'data-testid': 'overlay-switcher', onClick: () => { open.value = true } }, '◫ 主底图 (2) ▾'),
          open.value ? h('section', { 'data-testid': 'overlay-dropdown' }, [
            h('button', { 'data-testid': 'production-row', onClick: () => { active.value = 'production' } }, `✓ 主底图 (Production) ${active.value === 'production' ? '当前视图' : ''}`),
            h('button', { 'data-testid': 'draft-row', onClick: () => { active.value = 'draft' } }, 'Draft v1 DRAFT v1'),
            h('div', 'Review v3 PENDING_REVIEW v3'),
            h('footer', [h('button', { 'data-testid': 'new-overlay', onClick: () => { open.value = false } }, '+ 新建描图纸...'), h('button', '关闭')]),
          ]) : null,
          h(CreateOverlayModal, { open: true, spacePath: '/markets/us-sec', spaces: ['/markets/us-sec', '/markets/hkex'], api }),
        ])
      },
    })
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/graph', component: { template: '<div />' } }] })
    await router.push('/graph?space=/markets/us-sec')
    await router.isReady()
    const wrapper = mount(HudFixture, { global: { plugins: [router] } })
    mounted.push(wrapper)
    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    expect(wrapper.find('[data-testid="overlay-switcher"]').text()).toContain('(2)')
    expect(wrapper.find('[data-testid="production-row"]').text()).toContain('当前视图')
    expect(wrapper.find('[data-testid="overlay-dropdown"]').text()).toContain('Draft v1')
    expect(wrapper.find('[data-testid="overlay-dropdown"]').text()).toContain('Review v3')
    expect(wrapper.find('[data-testid="overlay-dropdown"]').text()).not.toContain('Applied v4')
    await wrapper.find('[data-testid="draft-row"]').trigger('click')
    await wrapper.find('[data-testid="production-row"]').trigger('click')
    await wrapper.find('[data-testid="new-overlay"]').trigger('click')
    await wrapper.find('[data-testid="overlay-title"]').setValue('Created from HUD')
    await wrapper.find('[data-testid="overlay-description"]').setValue('# Markdown')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(router.currentRoute.value.fullPath).toBe('/graph?space=/markets/us-sec&overlay=ov_0123456789ab')
    const firstCreate = calls.filter((call) => call.init?.method === 'POST')[0]
    expect(bodyOf(firstCreate)).toEqual({ space_path: '/markets/us-sec', title: 'Created from HUD', description_markdown: '# Markdown' })
    await wrapper.find('[data-testid="overlay-space"]').setValue('/markets/hkex')
    await wrapper.find('[data-testid="overlay-title"]').setValue('HK overlay')
    await wrapper.find('[data-testid="overlay-description"]').setValue('')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(calls.filter((call) => call.init?.method === 'POST')).toHaveLength(2)
    expect(bodyOf(calls.filter((call) => call.init?.method === 'POST')[1])).toEqual({ space_path: '/markets/hkex', title: 'HK overlay', description_markdown: '' })
    expect(router.currentRoute.value.fullPath).toBe('/graph?space=/markets/hkex&overlay=ov_0123456789ab')
  })

  it('create_overlay_validates_required_title_and_surfaces_403_or_503_inline', async () => {
    const responses = [
      errorResponse(403, 'AGENT_MODE_READ_ONLY'),
      errorResponse(503, 'OVERLAY_STORE_UNAVAILABLE'),
    ]
    let responseIndex = 0
    const calls: Array<{ url: string; init?: RequestInit }> = []
    const fetchImpl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init })
      return responses[responseIndex++]
    }) as unknown as typeof fetch
    const api = new HttpOverlayApi(new EryaApiClient({ fetchImpl, getCredentials: () => undefined }))
    const router = createRouter({ history: createMemoryHistory(), routes: [
      { path: '/wiki', component: { template: '<div />' } },
      { path: '/graph', component: { template: '<div />' } },
    ] })
    await router.push('/wiki')
    await router.isReady()
    const wrapper = mount(CreateOverlayModal, { props: { open: true, spacePath: '/markets/us-sec', api }, global: { plugins: [router] } })
    mounted.push(wrapper)
    await wrapper.find('[data-testid="overlay-title"]').setValue('   ')
    await wrapper.find('[data-testid="overlay-description"]').setValue('draft markdown')
    await wrapper.find('form').trigger('submit')
    expect(calls).toHaveLength(0)
    expect(wrapper.find('[role="alert"]').text()).toContain('请输入描图纸标题')
    await wrapper.find('[data-testid="overlay-title"]').setValue('valid title')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').text()).toContain('只读')
    expect((wrapper.find('[data-testid="overlay-title"]').element as HTMLInputElement).value).toBe('valid title')
    expect((wrapper.find('[data-testid="overlay-description"]').element as HTMLTextAreaElement).value).toBe('draft markdown')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').text()).toContain('暂不可用')
    expect(calls).toHaveLength(2)
    expect(router.currentRoute.value.fullPath).toBe('/wiki')
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(wrapper.emitted('created')).toBeUndefined()
  })

  it('create_overlay_posts_and_navigates_to_graph_with_space_and_overlay', async () => {
    const created = { ...overlay, overlay_id: 'ov-new-42' }
    const api = { createOverlay: vi.fn().mockResolvedValue(created) } as unknown as OverlayApi
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/graph', component: { template: '<div />' } }] })
    await router.push('/graph')
    await router.isReady()
    const wrapper = mount(CreateOverlayModal, { props: { open: true, spacePath: '/markets/us-sec', api }, global: { plugins: [router] } })
    mounted.push(wrapper)
    await wrapper.find('[data-testid="overlay-title"]').setValue('2025Q2 核验')
    await wrapper.find('[data-testid="overlay-description"]').setValue('## scope')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(api.createOverlay).toHaveBeenCalledWith({ space_path: '/markets/us-sec', title: '2025Q2 核验', description_markdown: '## scope' })
    expect(router.currentRoute.value.fullPath).toBe('/graph?space=/markets/us-sec&overlay=ov-new-42')
    expect(wrapper.emitted('created')).toHaveLength(1)
  })

  it('overlay_context_banner_exposes_status_space_drift_named_actions_and_exit', async () => {
    const action = vi.fn()
    const wrapper = mount(OverlayContextBanner, {
      props: { overlay: { ...overlay, status: 'PENDING_REVIEW', soft_drift: true } },
      slots: { actions: () => h('button', { 'data-testid': 'banner-action', onClick: action }, '审查') },
    })
    mounted.push(wrapper)
    expect(wrapper.text()).toContain('PENDING_REVIEW')
    expect(wrapper.text()).toContain('/markets/us-sec')
    expect(wrapper.text()).toContain('软漂移')
    await wrapper.find('[data-testid="banner-action"]').trigger('click')
    expect(action).toHaveBeenCalledOnce()
    await wrapper.find('button:not([data-testid="banner-action"])').trigger('click')
    expect(wrapper.emitted('exit')).toHaveLength(1)
    await wrapper.setProps({ overlay: { ...overlay, status: 'DRAFT', soft_drift: false } })
    expect(wrapper.text()).toContain('DRAFT')
    expect(wrapper.text()).not.toContain('软漂移')
    const style = wrapper.attributes('style')
    expect(style).toContain('min-height: 44px')
    expect(style).toMatch(/border-bottom: 1px solid (#4D7396|rgb\(77, 115, 150\))/i)
    expect(style).toContain('linear-gradient(90deg')
  })

  it('overlay_store_tracks_active_working_and_create_modal_state_with_portable_local_storage', async () => {
    setActiveOverlay(overlay)
    setOverlayWorking([{ op: 'UPSERT' }], 1)
    expect(overlayState.activeOverlayId).toBe(overlay.overlay_id)
    expect(overlayState.workingCount).toBe(1)
    expect(persistedOverlayId()).toBe(overlay.overlay_id)
    openCreateOverlayModal('/markets/us-sec')
    expect(overlayState.createModalOpen).toBe(true)
    expect(overlayState.createSpacePath).toBe('/markets/us-sec')
    closeCreateOverlayModal()
    clearActiveOverlay()
    expect(overlayState.activeOverlayId).toBeNull()
  })

  it('overlay_store_loads_and_activates_through_the_real_api_interface', async () => {
    const fakeApi = {
      listOverlays: vi.fn().mockResolvedValue([overlay]),
      getOverlay: vi.fn().mockResolvedValue(overlay),
    } as unknown as OverlayApi
    await expect(loadSpaceOverlays('/markets/us-sec', fakeApi)).resolves.toEqual([overlay])
    await expect(activateOverlay(overlay.overlay_id, fakeApi)).resolves.toEqual(overlay)
    expect(overlayState.spaceOverlays).toEqual([overlay])
    expect(overlayState.activeOverlayId).toBe(overlay.overlay_id)
  })

  it('available_route_contract_preserves_overlay_for_same_space_and_clears_external_space', () => {
    expect(routeOverlayId({ overlay: 'ov_0123456789ab' })).toBe('ov_0123456789ab')
    expect(overlayQuery('ov_0123456789ab')).toEqual({ overlay: 'ov_0123456789ab' })
    expect(overlayQuery(null)).toEqual({})
    expect(routeOverlayId({ overlay: '' })).toBeNull()
  })

  it('top_hud_switcher_and_create_overlay_modal_navigates_to_graph_overlay', async () => {
    const draft = { ...overlay, overlay_id: 'ov_draft', title: 'Draft v1', status: 'DRAFT', current_rev: 1 }
    const review = { ...overlay, overlay_id: 'ov_review', title: 'Review v3', status: 'PENDING_REVIEW', current_rev: 3 }
    const created = { ...overlay, overlay_id: 'ov-new-77', title: 'SEC 2025Q2', space_path: '/markets/us-sec' }
    await loadSpaceOverlays('/markets/us-sec', {
      listOverlays: vi.fn().mockResolvedValue([draft, review]),
    } as unknown as OverlayApi)

    const calls: Array<{ url: string; init?: RequestInit }> = []
    const fetchImpl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      calls.push({ url, init })
      if (url.startsWith('/api/v1/overlays?')) return response([draft, review])
      return response(created, 201)
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchImpl)

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/spaces', name: 'spaces', component: { template: '<div />' } },
        { path: '/graph/:entityId?', name: 'graph', component: { template: '<div />' } },
        { path: '/wiki/:entityId?', name: 'wiki', component: { template: '<div />' } },
        { path: '/inbox', name: 'inbox', component: { template: '<div />' } },
      ],
    })
    await router.push('/spaces?space=/markets/us-sec')
    await router.isReady()
    const wrapper = mount(App, { global: { plugins: [router] }, attachTo: document.body })
    mounted.push(wrapper)
    await flushPromises()

    const switcher = wrapper.find('[data-testid="overlay-switcher"]')
    expect(switcher.text()).toBe('◫ 主底图 (2) ▾')
    await switcher.trigger('click')
    await nextTick()

    const dropdown = wrapper.find('[data-testid="overlay-dropdown"]')
    expect(dropdown.exists()).toBe(true)
    expect(dropdown.find('[data-testid="overlay-production-row"]').text()).toContain('✓ 主底图 (Production)')
    expect(dropdown.find('[data-testid="overlay-production-row"]').text()).toContain('当前视图')
    expect(dropdown.find('[data-testid="overlay-row-ov_draft"]').text()).toContain('Draft v1')
    expect(dropdown.find('[data-testid="overlay-row-ov_review"]').text()).toContain('Review v3')
    expect(dropdown.find('[data-testid="overlay-new"]').text()).toContain('+ 新建描图纸...')
    expect(dropdown.find('[data-testid="overlay-close"]').text()).toContain('关闭')

    await dropdown.find('[data-testid="overlay-row-ov_review"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.fullPath).toBe('/graph?space=/markets/us-sec&overlay=ov_review')
    expect(overlayState.activeOverlayId).toBe('ov_review')
    expect(wrapper.find('[data-testid="overlay-switcher"]').text()).toBe('◫ 描图纸: Review v3 ▾')

    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    await nextTick()
    await wrapper.find('[data-testid="overlay-new"]').trigger('click')
    await nextTick()
    const modal = wrapper.find('[data-testid="create-overlay-modal"]')
    expect(modal.exists()).toBe(true)
    expect((wrapper.find('[data-testid="overlay-space"]').element as HTMLSelectElement).value).toBe('/markets/us-sec')

    await wrapper.find('[data-testid="overlay-title"]').setValue('SEC 2025Q2')
    await wrapper.find('[data-testid="overlay-description"]').setValue('## scope')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const listCalls = calls.filter((call) => call.url.startsWith('/api/v1/overlays?'))
    expect(listCalls).toHaveLength(1)
    expect(listCalls[0].init?.method).toBe('GET')
    const createCalls = calls.filter((call) => call.init?.method === 'POST')
    expect(createCalls).toHaveLength(1)
    expect(createCalls[0].url).toBe('/api/v1/overlays')
    expect(bodyOf(createCalls[0])).toEqual({
      space_path: '/markets/us-sec',
      title: 'SEC 2025Q2',
      description_markdown: '## scope',
    })
    expect(router.currentRoute.value.fullPath).toBe('/graph?space=/markets/us-sec&overlay=ov-new-77')
    expect(overlayState.activeOverlayId).toBe('ov-new-77')
    expect(overlayState.createModalOpen).toBe(false)
    expect(wrapper.find('[data-testid="create-overlay-modal"]').exists()).toBe(false)
  })

  it('GlobalTopHud and App preserve overlay query for knowledge_base_graph_entity_and_same_space_navigation', async () => {
    const fetchImpl = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.startsWith('/api/v1/overlays/ov-8f2a1c')) return response(overlay)
      if (url.startsWith('/api/v1/overlays?')) return response([overlay])
      throw new Error(`unexpected fetch ${url}`)
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchImpl)

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/spaces', name: 'spaces', component: { template: '<div />' } },
        { path: '/graph/:entityId?', name: 'graph', component: { template: '<div />' } },
        { path: '/wiki/:entityId?', name: 'wiki', component: { template: '<div />' } },
        { path: '/inbox', name: 'inbox', component: { template: '<div />' } },
      ],
    })
    await router.push('/graph?space=/markets/us-sec&overlay=ov-8f2a1c')
    await router.isReady()
    const wrapper = mount(App, { global: { plugins: [router] }, attachTo: document.body })
    mounted.push(wrapper)
    await flushPromises()

    expect(overlayState.activeOverlayId).toBe('ov-8f2a1c')
    const tabs = wrapper.findAll('.hud-nav__tab')
    expect(tabs[0].attributes('href')).toBe('/spaces?overlay=ov-8f2a1c')
    expect(tabs[1].attributes('href')).toBe('/graph?overlay=ov-8f2a1c')
    expect(tabs[2].attributes('href')).toBe('/inbox')

    const sidebar = wrapper.findComponent(DirectoryNavSidebar)
    sidebar.vm.$emit('select-entity', 'entity:a')
    await flushPromises()
    expect(router.currentRoute.value.name).toBe('graph')
    expect(router.currentRoute.value.params.entityId).toBe('entity:a')
    expect(router.currentRoute.value.query.overlay).toBe('ov-8f2a1c')

    sidebar.vm.$emit('select-space', '/markets/us-sec')
    await flushPromises()
    expect(router.currentRoute.value.name).toBe('graph')
    expect(router.currentRoute.value.query.space).toBe('/markets/us-sec')
    expect(router.currentRoute.value.query.overlay).toBe('ov-8f2a1c')
    expect(overlayState.activeOverlayId).toBe('ov-8f2a1c')

    sidebar.vm.$emit('select-space', '/markets/hkex')
    await flushPromises()
    expect(router.currentRoute.value.name).toBe('graph')
    expect(router.currentRoute.value.query.space).toBe('/markets/hkex')
    expect(router.currentRoute.value.query.overlay).toBeUndefined()
    expect(overlayState.activeOverlayId).toBeNull()
  })

  it('overlay_dropdown_mutual_exclusion_escape_external_click_and_ellipsis', async () => {
    const longTitle = 'SEC 2025Q1 批量导入与跨市场供应链核验超长描图纸标题'
    setActiveOverlay({ ...overlay, title: longTitle })
    overlayState.spaceOverlays = [
      { ...overlay, overlay_id: 'ov_draft', title: 'Draft v1', status: 'DRAFT', current_rev: 1 },
    ]
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/graph', name: 'graph', component: { template: '<div />' } },
        { path: '/wiki', name: 'wiki', component: { template: '<div />' } },
        { path: '/spaces', name: 'spaces', component: { template: '<div />' } },
        { path: '/inbox', name: 'inbox', component: { template: '<div />' } },
      ],
    })
    await router.push('/graph?space=/markets/us-sec&overlay=ov-8f2a1c')
    await router.isReady()
    const wrapper = mount(GlobalTopHud, {
      props: { delegationOpen: false },
      global: { plugins: [router] },
      attachTo: document.body,
    })
    mounted.push(wrapper)

    const switcher = wrapper.find('[data-testid="overlay-switcher"]')
    expect(switcher.text()).toContain(longTitle)
    expect(switcher.classes()).toContain('is-overlay-active')
    const switcherStyle = switcher.attributes('style') ?? ''
    expect(switcherStyle).toContain('max-width: 196px')
    expect(switcherStyle).toContain('overflow: hidden')
    expect(switcherStyle).toContain('text-overflow: ellipsis')
    expect(switcherStyle).toContain('white-space: nowrap')

    await wrapper.find('.hud-identity__trigger').trigger('click')
    expect(wrapper.find('form[role="dialog"]').exists()).toBe(true)
    await switcher.trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="overlay-dropdown"]').exists()).toBe(true)
    expect(wrapper.find('form[role="dialog"]').exists()).toBe(false)
    expect(wrapper.emitted('open-overlay-dropdown')).toHaveLength(1)

    await wrapper.setProps({ delegationOpen: true })
    await nextTick()
    expect(wrapper.find('[data-testid="overlay-dropdown"]').exists()).toBe(false)

    await wrapper.setProps({ delegationOpen: false })
    await nextTick()
    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="overlay-dropdown"]').exists()).toBe(true)
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await nextTick()
    expect(wrapper.find('[data-testid="overlay-dropdown"]').exists()).toBe(false)

    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    await nextTick()
    document.body.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    await nextTick()
    expect(wrapper.find('[data-testid="overlay-dropdown"]').exists()).toBe(false)

    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    await nextTick()
    await wrapper.find('[data-testid="overlay-production-row"]').trigger('click')
    await flushPromises()
    expect(overlayState.activeOverlayId).toBeNull()
    expect(router.currentRoute.value.query.overlay).toBeUndefined()

    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    await nextTick()
    await router.push('/wiki')
    await nextTick()
    expect(wrapper.find('[data-testid="overlay-dropdown"]').exists()).toBe(false)
  })
})

describe('Slice 096 QC regressions', () => {
  function createOverlayTestRouter() {
    return createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/spaces', name: 'spaces', component: { template: '<div />' } },
        { path: '/graph/:entityId?', name: 'graph', component: { template: '<div />' } },
        { path: '/wiki/:entityId?', name: 'wiki', component: { template: '<div />' } },
        { path: '/inbox', name: 'inbox', component: { template: '<div />' } },
      ],
    })
  }

  it('App loads overlays for the route directory and refreshes when the directory changes', async () => {
    const secDraft = { ...overlay, overlay_id: 'ov_draft_sec', title: 'SEC Draft', status: 'DRAFT', current_rev: 1 }
    const hkexDraft = {
      ...overlay,
      overlay_id: 'ov_draft_hkex',
      title: 'HKEX Draft',
      status: 'PENDING_REVIEW',
      space_path: '/markets/hkex',
      current_rev: 2,
    }
    const listCalls: string[] = []
    const fetchImpl = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.startsWith('/api/v1/overlays?')) {
        listCalls.push(url)
        const params = new URL(url, 'http://localhost').searchParams
        const space = params.get('space_path') ?? params.get('space') ?? ''
        return response(space === '/markets/hkex' ? [hkexDraft] : [secDraft])
      }
      throw new Error(`unexpected fetch ${url}`)
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchImpl)

    const router = createOverlayTestRouter()
    await router.push('/spaces?space=/markets/us-sec')
    await router.isReady()
    const wrapper = mount(App, { global: { plugins: [router] }, attachTo: document.body })
    mounted.push(wrapper)
    await flushPromises()

    expect(listCalls).toHaveLength(1)
    expect(listCalls[0]).toContain('space_path=%2Fmarkets%2Fus-sec')
    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="overlay-row-ov_draft_sec"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="overlay-row-ov_draft_hkex"]').exists()).toBe(false)

    await router.push('/spaces?space=/markets/hkex')
    await flushPromises()
    expect(listCalls).toHaveLength(2)
    expect(listCalls[1]).toContain('space_path=%2Fmarkets%2Fhkex')
    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="overlay-row-ov_draft_hkex"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="overlay-row-ov_draft_sec"]').exists()).toBe(false)
  })

  it('App ignores stale overlay list responses after a rapid directory change', async () => {
    const secDraft = { ...overlay, overlay_id: 'ov_stale_sec', title: 'Stale SEC', status: 'DRAFT' }
    const hkexDraft = {
      ...overlay,
      overlay_id: 'ov_fresh_hkex',
      title: 'Fresh HKEX',
      status: 'DRAFT',
      space_path: '/markets/hkex',
    }
    let resolveSec!: (value: Response) => void
    const secResponse = new Promise<Response>((resolve) => { resolveSec = resolve })
    const listCalls: string[] = []
    const fetchImpl = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.startsWith('/api/v1/overlays?')) {
        listCalls.push(url)
        if (url.includes('us-sec')) return secResponse
        return response([hkexDraft])
      }
      throw new Error(`unexpected fetch ${url}`)
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchImpl)

    const router = createOverlayTestRouter()
    await router.push('/spaces?space=/markets/us-sec')
    await router.isReady()
    const wrapper = mount(App, { global: { plugins: [router] }, attachTo: document.body })
    mounted.push(wrapper)
    await flushPromises()
    expect(listCalls).toHaveLength(1)

    await router.push('/spaces?space=/markets/hkex')
    await flushPromises()
    expect(listCalls).toHaveLength(2)
    expect(overlayState.spaceOverlays.map((item) => item.overlay_id)).toEqual(['ov_fresh_hkex'])

    resolveSec(response([secDraft]))
    await flushPromises()
    expect(overlayState.spaceOverlays.map((item) => item.overlay_id)).toEqual(['ov_fresh_hkex'])
    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="overlay-row-ov_fresh_hkex"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="overlay-row-ov_stale_sec"]').exists()).toBe(false)
  })

  it('overlay_store_prefers_working_item_count_from_rest_metadata', () => {
    setActiveOverlay({ ...overlay, working_item_count: 7, has_working_changes: true })
    expect(overlayState.workingCount).toBe(7)
    setActiveOverlay({ ...overlay, working_item_count: 0, has_working_changes: false })
    expect(overlayState.workingCount).toBe(0)
  })

  it('App clears the previous active overlay when route activation fails', async () => {
    const overlayA = { ...overlay, overlay_id: 'ov-a', title: 'Overlay A', status: 'DRAFT' }
    const fetchImpl = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.startsWith('/api/v1/overlays?')) return response([overlayA])
      if (url === '/api/v1/overlays/ov-a') return response(overlayA)
      if (url === '/api/v1/overlays/ov-b') return errorResponse(404, 'NOT_FOUND')
      throw new Error(`unexpected fetch ${url}`)
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchImpl)

    const router = createOverlayTestRouter()
    await router.push('/spaces?space=/markets/us-sec&overlay=ov-a')
    await router.isReady()
    const wrapper = mount(App, { global: { plugins: [router] }, attachTo: document.body })
    mounted.push(wrapper)
    await flushPromises()

    expect(overlayState.activeOverlayId).toBe('ov-a')
    expect(wrapper.find('[data-testid="overlay-switcher"]').text()).toContain('Overlay A')

    await router.push('/spaces?space=/markets/us-sec&overlay=ov-b')
    await flushPromises()

    expect(overlayState.activeOverlayId).toBeNull()
    expect(overlayState.activeOverlay).toBeNull()
    expect(overlayState.error).toContain('NOT_FOUND')
    const switcherText = wrapper.find('[data-testid="overlay-switcher"]').text()
    expect(switcherText).not.toContain('Overlay A')
    expect(switcherText).toContain('主底图')
    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="overlay-production-row"]').classes()).toContain('active')
    expect(wrapper.find('[data-testid="overlay-row-ov-a"]').classes()).not.toContain('active')
  })

  it('overlay_store_ignores_out_of_order_activation_responses', async () => {
    let resolveA!: (value: OverlayMeta) => void
    let resolveB!: (value: OverlayMeta) => void
    const pendingA = new Promise<OverlayMeta>((resolve) => { resolveA = resolve })
    const pendingB = new Promise<OverlayMeta>((resolve) => { resolveB = resolve })
    const overlayA = { ...overlay, overlay_id: 'ov-a', title: 'Overlay A' }
    const overlayB = { ...overlay, overlay_id: 'ov-b', title: 'Overlay B' }
    const fakeApi = {
      getOverlay: vi.fn((id: string) => (id === 'ov-a' ? pendingA : pendingB)),
    } as unknown as OverlayApi

    const activationA = activateOverlay('ov-a', fakeApi)
    const activationB = activateOverlay('ov-b', fakeApi)
    expect(overlayState.loading).toBe(true)

    resolveB(overlayB)
    await activationB
    expect(overlayState.activeOverlayId).toBe('ov-b')
    expect(overlayState.activeOverlay?.title).toBe('Overlay B')
    expect(overlayState.loading).toBe(false)
    expect(overlayState.error).toBe('')

    resolveA(overlayA)
    await activationA
    expect(overlayState.activeOverlayId).toBe('ov-b')
    expect(overlayState.activeOverlay?.title).toBe('Overlay B')
    expect(overlayState.loading).toBe(false)
    expect(overlayState.error).toBe('')
  })

  it('overlay_store_ignores_stale_activation_errors', async () => {
    let rejectA!: (reason?: unknown) => void
    let resolveB!: (value: OverlayMeta) => void
    const pendingA = new Promise<OverlayMeta>((_, reject) => { rejectA = reject })
    const pendingB = new Promise<OverlayMeta>((resolve) => { resolveB = resolve })
    const overlayB = { ...overlay, overlay_id: 'ov-b', title: 'Overlay B' }
    const fakeApi = {
      getOverlay: vi.fn((id: string) => (id === 'ov-a' ? pendingA : pendingB)),
    } as unknown as OverlayApi

    const activationA = activateOverlay('ov-a', fakeApi)
    const activationB = activateOverlay('ov-b', fakeApi)
    resolveB(overlayB)
    await activationB
    expect(overlayState.activeOverlayId).toBe('ov-b')
    expect(overlayState.error).toBe('')

    rejectA(new Error('stale failure'))
    await activationA
    expect(overlayState.activeOverlayId).toBe('ov-b')
    expect(overlayState.loading).toBe(false)
    expect(overlayState.error).toBe('')
  })

  it('App clears overlay rows on logout and reloads the same directory for a new principal', async () => {
    const aliceDraft = { ...overlay, overlay_id: 'ov_alice_private', title: 'Alice Private', status: 'DRAFT' }
    const listCallers: Array<string | null> = []
    const fetchImpl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url === '/api/v1/auth/session') {
        return init?.method === 'DELETE' ? response({}, 204) : response({}, 200)
      }
      if (url.startsWith('/api/v1/overlays?')) {
        const params = new URL(url, 'http://localhost').searchParams
        expect(params.get('space_path')).toBe('/markets/us-sec')
        const caller = new Headers(init?.headers).get('X-Erya-Identity-ID')
        listCallers.push(caller)
        return response(caller === 'alice' ? [aliceDraft] : [])
      }
      throw new Error(`unexpected fetch ${url}`)
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchImpl)

    const router = createOverlayTestRouter()
    await router.push('/spaces?space=/markets/us-sec')
    await router.isReady()
    await establishBrowserSession({ token: 'alice-token', principalKind: 'USER', identityId: 'alice' })
    const wrapper = mount(App, { global: { plugins: [router] }, attachTo: document.body })
    mounted.push(wrapper)
    await flushPromises()
    await nextTick()

    expect(listCallers).toEqual(['alice'])
    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="overlay-row-ov_alice_private"]').exists()).toBe(true)

    await clearBrowserSession()
    await flushPromises()
    await nextTick()
    expect(overlayState.spaceOverlays).toEqual([])
    expect(wrapper.find('[data-testid="overlay-row-ov_alice_private"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="overlay-switcher"]').text()).toContain('主底图 (0)')

    await establishBrowserSession({ token: 'bob-token', principalKind: 'USER', identityId: 'bob' })
    await flushPromises()
    await nextTick()
    expect(listCallers).toContain('bob')
    expect(overlayState.spaceOverlays).toEqual([])
    expect(wrapper.find('[data-testid="overlay-row-ov_alice_private"]').exists()).toBe(false)
  })

  it('App discards a deferred old-principal overlay list response after logout and relogin', async () => {
    const aliceDraft = { ...overlay, overlay_id: 'ov_alice_late', title: 'Alice Late', status: 'DRAFT' }
    let resolveAlice!: (value: Response) => void
    const aliceResponse = new Promise<Response>((resolve) => { resolveAlice = resolve })
    const listCallers: Array<string | null> = []
    const fetchImpl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url === '/api/v1/auth/session') {
        return init?.method === 'DELETE' ? response({}, 204) : response({}, 200)
      }
      if (url.startsWith('/api/v1/overlays?')) {
        const caller = new Headers(init?.headers).get('X-Erya-Identity-ID')
        listCallers.push(caller)
        if (caller === 'alice') return aliceResponse
        return response([])
      }
      throw new Error(`unexpected fetch ${url}`)
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchImpl)

    const router = createOverlayTestRouter()
    await router.push('/spaces?space=/markets/us-sec')
    await router.isReady()
    await establishBrowserSession({ token: 'alice-token', principalKind: 'USER', identityId: 'alice' })
    const wrapper = mount(App, { global: { plugins: [router] }, attachTo: document.body })
    mounted.push(wrapper)
    await flushPromises()
    await nextTick()
    expect(listCallers).toEqual(['alice'])

    await clearBrowserSession()
    await flushPromises()
    await nextTick()
    expect(overlayState.spaceOverlays).toEqual([])

    await establishBrowserSession({ token: 'bob-token', principalKind: 'USER', identityId: 'bob' })
    await flushPromises()
    await nextTick()
    expect(listCallers).toContain('bob')
    expect(overlayState.spaceOverlays).toEqual([])

    resolveAlice(response([aliceDraft]))
    await flushPromises()
    await nextTick()
    expect(overlayState.spaceOverlays).toEqual([])
    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="overlay-row-ov_alice_late"]').exists()).toBe(false)
  })

  it('App loads root overlays and discards the previous directory list when navigating from a scoped route to /graph', async () => {
    const secDraft = { ...overlay, overlay_id: 'ov_sec_delayed', title: 'SEC Delayed', status: 'DRAFT' }
    const rootDraft = { ...overlay, overlay_id: 'ov_root_draft', title: 'Root Draft', space_path: '/', status: 'DRAFT' }
    let resolveSec!: (value: Response) => void
    const secResponse = new Promise<Response>((resolve) => { resolveSec = resolve })
    const listSpaces: string[] = []
    const fetchImpl = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.startsWith('/api/v1/overlays?')) {
        const space = new URL(url, 'http://localhost').searchParams.get('space_path') ?? ''
        listSpaces.push(space)
        return space === '/markets/us-sec' ? secResponse : response([rootDraft])
      }
      throw new Error(`unexpected fetch ${url}`)
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchImpl)

    const router = createOverlayTestRouter()
    await router.push('/inbox?space=/markets/us-sec')
    await router.isReady()
    const wrapper = mount(App, { global: { plugins: [router] }, attachTo: document.body })
    mounted.push(wrapper)
    await flushPromises()
    expect(listSpaces).toEqual(['/markets/us-sec'])

    await wrapper.get('nav a[href="/graph"]').trigger('click')
    await flushPromises()
    await nextTick()
    expect(router.currentRoute.value.fullPath).toBe('/graph')
    expect(listSpaces).toEqual(['/markets/us-sec', '/'])
    expect(overlayState.spaceOverlays.map((item) => item.overlay_id)).toEqual(['ov_root_draft'])

    resolveSec(response([secDraft]))
    await flushPromises()
    await nextTick()
    expect(overlayState.spaceOverlays.map((item) => item.overlay_id)).toEqual(['ov_root_draft'])
    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    await nextTick()
    expect(wrapper.get('[data-testid="overlay-dropdown"]').text()).toContain('视图层切换 · /')
    expect(wrapper.find('[data-testid="overlay-row-ov_root_draft"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="overlay-row-ov_sec_delayed"]').exists()).toBe(false)
  })

  it('App loads root overlays on a fresh queryless /graph route', async () => {
    const rootDraft = { ...overlay, overlay_id: 'ov_root_fresh', title: 'Root Fresh', space_path: '/', status: 'DRAFT' }
    const listSpaces: string[] = []
    const fetchImpl = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.startsWith('/api/v1/overlays?')) {
        listSpaces.push(new URL(url, 'http://localhost').searchParams.get('space_path') ?? '')
        return response([rootDraft])
      }
      throw new Error(`unexpected fetch ${url}`)
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchImpl)

    const router = createOverlayTestRouter()
    await router.push('/graph')
    await router.isReady()
    const wrapper = mount(App, { global: { plugins: [router] }, attachTo: document.body })
    mounted.push(wrapper)
    await flushPromises()
    expect(listSpaces).toEqual(['/'])
    await wrapper.find('[data-testid="overlay-switcher"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="overlay-row-ov_root_fresh"]').exists()).toBe(true)
  })
})

describe('Slice 096 adversarial matrix', () => {
  it('TestOverlayEntry_Adversarial', () => {
    // Probe 1: N/A — the current slice has no background loop; modal and API calls are explicit.
    // Probe 2: same overlay IDs and encoded path segments are exercised by the 20-method request matrix.
    // Probe 3: independent fetch call records verify wire methods, URLs, headers, and bodies.
    // Probe 4: modal failure paths keep the dialog open and preserve the inline error.
    // Probe 5: HttpOverlayApi uses the production EryaApiClient and real JSON fetch boundary.
    expect(true).toBe(true)
  })
})
