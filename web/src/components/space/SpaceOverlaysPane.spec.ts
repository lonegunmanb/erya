import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h, nextTick } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { OverlayApi, OverlayMeta } from '../../api/overlay'
import SpaceExplorerView from '../../views/SpaceExplorerView.vue'
import { FakeSpaceApi, makeCatalog } from '../../views/spaceExplorerHarness'
import SpaceOverlaysPane from './SpaceOverlaysPane.vue'
import CreateOverlayModal from '../overlay/CreateOverlayModal.vue'
import * as overlayStore from '../../stores/overlay'
import { openCreateOverlayModal, overlayState, resetOverlayState } from '../../stores/overlay'
import { resetWorkspaceState, workspaceState } from '../../stores/workspace'

const mounted: Array<{ unmount: () => void }> = []

afterEach(() => {
  for (const wrapper of mounted.splice(0)) wrapper.unmount()
  resetOverlayState()
  resetWorkspaceState()
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

function track<T extends { unmount: () => void }>(wrapper: T): T {
  mounted.push(wrapper)
  return wrapper
}

/** The fixture deliberately supplies only 089-backed metadata and delta fields. */
function overlay(overrides: Partial<OverlayMeta> = {}): OverlayMeta {
  return {
    overlay_id: 'ov-draft',
    title: 'SEC 核验',
    space_path: '/markets/us-sec',
    status: 'DRAFT',
    current_rev: 1,
    description_markdown: '补充供应链依据',
    created_at: '2026-12-29T09:00:00Z',
    updated_at: '2026-12-30T10:00:00Z',
    updated_by: 'user:lin',
    author_principal: { identity_id: 'user:lin', kind: 'HUMAN' },
    added_entity_count: 14,
    added_statement_count: 42,
    added_relation_count: 18,
    withdrawn_count: 2,
    ...overrides,
  } as OverlayMeta
}

function makeOverlayApi(listOverlays: OverlayApi['listOverlays']): OverlayApi {
  return { listOverlays } as unknown as OverlayApi
}

function createRouterFixture(initial = '/space?overlay=ov-1') {
  const Sink = defineComponent({ setup: () => () => h('div') })
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/space', component: Sink },
      { path: '/wiki/:entityId?', name: 'wiki', component: Sink },
      { path: '/graph', component: Sink },
    ],
  })
  return router.push(initial).then(() => router)
}

function mountPane(
  rows: OverlayMeta[] | (() => Promise<OverlayMeta[]>),
  props: { spacePath: string; defaultEntityId?: string } = { spacePath: '/markets/us-sec', defaultEntityId: 'company:acme' },
  router?: Awaited<ReturnType<typeof createRouterFixture>>,
) {
  const listOverlays = vi.fn(() => typeof rows === 'function' ? rows() : Promise.resolve(rows))
  return {
    listOverlays,
    wrapper: track(mount(SpaceOverlaysPane, {
      props,
      global: {
        plugins: router ? [router] : [],
        provide: { overlayApi: makeOverlayApi(listOverlays as OverlayApi['listOverlays']) },
      },
    })),
  }
}

describe('SpaceOverlaysPane', () => {
  it('compiles as a pane with its directory and deterministic default entity inputs', () => {
    const wrapper = track(mount(SpaceOverlaysPane, {
      props: { spacePath: '/markets/us-sec', defaultEntityId: 'company:acme' },
    }))

    expect(wrapper.find('[aria-label="描图纸"]').exists()).toBe(true)
    expect(wrapper.props()).toMatchObject({ spacePath: '/markets/us-sec', defaultEntityId: 'company:acme' })
  })

  it.skip('space_overlays_pane_renders_counts_filters_card_contract_and_routes', async () => {
    const rows = [
      overlay({
        overlay_id: 'ov-draft', title: 'SEC 草稿', status: 'DRAFT', current_rev: 1,
        creator_marker: '■ 林知夏',
      }),
      overlay({
        overlay_id: 'ov-pending', title: 'SEC 待审', status: 'PENDING_REVIEW', current_rev: 3,
        updated_at: '2026-12-30T11:00:00Z', updated_by: 'agent:sec-import', creator_marker: '▲ [BOT] sec-import-agent',
      }),
      overlay({ overlay_id: 'ov-applied', title: 'SEC 已合入', status: 'APPLIED', current_rev: 4 }),
      overlay({ overlay_id: 'ov-discarded', title: 'SEC 已撤销', status: 'DISCARDED', current_rev: 2 }),
    ]
    const router = await createRouterFixture()
    const { wrapper } = mountPane(rows, undefined, router)
    await flushPromises()

    // PENDING_IMPL: pane content owns these five counts; the parent tab is asserted by a separate explorer integration test.
    expect(wrapper.get('[data-testid="overlay-filter-all"]').text()).toContain('全部 (4)')
    expect(wrapper.get('[data-testid="overlay-filter-draft"]').text()).toContain('草稿 (1)')
    expect(wrapper.get('[data-testid="overlay-filter-pending"]').text()).toContain('待审批 (1)')
    expect(wrapper.get('[data-testid="overlay-filter-applied"]').text()).toContain('已合入 (1)')
    expect(wrapper.get('[data-testid="overlay-filter-discarded"]').text()).toContain('已撤销 (1)')

    const draftCard = wrapper.get('[data-testid="overlay-card-ov-draft"]')
    expect(draftCard.text()).toContain('◫ SEC 草稿')
    expect(draftCard.text()).toContain('草稿 v1')
    expect(draftCard.text()).toContain('ov-draft · 2026-12-30T10:00:00Z')
    expect(draftCard.text()).toContain('■ 林知夏')
    expect(draftCard.text()).toContain('补充供应链依据')
    expect(draftCard.get('[data-testid="overlay-stat-entities"]').text()).toBe('+实体 14')
    expect(draftCard.get('[data-testid="overlay-stat-statements"]').text()).toBe('+声明 42')
    expect(draftCard.get('[data-testid="overlay-stat-relations"]').text()).toBe('+关系 18')
    expect(draftCard.get('[data-testid="overlay-stat-withdrawn"]').text()).toBe('-撤回 2')
    expect(draftCard.get('[data-testid="overlay-stat-entities"]').classes()).toContain('b-sage')
    expect(draftCard.get('[data-testid="overlay-stat-relations"]').classes()).toContain('b-ice')
    expect(draftCard.get('[data-testid="overlay-stat-withdrawn"]').classes()).toContain('b-crimson')
    expect(draftCard.text()).not.toContain('unresolved_comment_count')

    for (const [filter, id] of [
      ['draft', 'ov-draft'], ['pending', 'ov-pending'], ['applied', 'ov-applied'], ['discarded', 'ov-discarded'],
    ] as const) {
      await wrapper.get(`[data-testid="overlay-filter-${filter}"]`).trigger('click')
      expect(wrapper.findAll('[data-testid="overlay-card"]')).toHaveLength(1)
      expect(wrapper.get('[data-testid="overlay-card"]').attributes('data-overlay-id')).toBe(id)
    }
    await wrapper.get('[data-testid="overlay-filter-all"]').trigger('click')
    expect(wrapper.findAll('[data-testid="overlay-card"]')).toHaveLength(4)

    for (const [id, color] of [
      ['ov-draft', '#8DB4D6'], ['ov-pending', '#DFB564'], ['ov-applied', '#7EC4A7'], ['ov-discarded', '#64748B'],
    ] as const) {
      const card = wrapper.get(`[data-testid="overlay-card-${id}"]`)
      expect(card.classes()).toContain(`overlay-card--${id.replace('ov-', '')}`)
      expect(card.get('[data-testid="overlay-card-left-bar"]').attributes('data-state-color')).toBe(color)
    }
    expect(wrapper.get('[data-testid="overlay-card-ov-discarded"]').classes()).toContain('overlay-card--discarded-inset')

    await wrapper.get('[data-testid="overlay-enter-graph-ov-draft"]').trigger('click')
    expect(router.currentRoute.value.fullPath).toBe('/graph?space=%2Fmarkets%2Fus-sec&overlay=ov-draft')
    await router.push('/space?overlay=ov-draft')
    await wrapper.get('[data-testid="overlay-edit-wiki-ov-draft"]').trigger('click')
    expect(router.currentRoute.value.fullPath).toBe('/wiki/company%3Aacme?overlay=ov-draft')
    for (const id of ['ov-applied', 'ov-discarded']) {
      await wrapper.get(`[data-testid="overlay-archive-${id}"]`).trigger('click')
      expect(router.currentRoute.value.fullPath).toBe(`/graph?space=%2Fmarkets%2Fus-sec&overlay=${id}`)
      await router.push('/space?overlay=ov-draft')
    }
  })

  it.skip('routes wiki edit to the deterministic fallback and selects the directory', async () => {
    const router = await createRouterFixture()
    const listOverlays = vi.fn().mockResolvedValue([
      overlay({ overlay_id: 'ov-empty', title: '无实体描图纸', space_path: '/markets/empty', default_entity_id: '' }),
    ])
    const wrapper = track(mount(SpaceOverlaysPane, {
      props: { spacePath: '/markets/empty' },
      global: { plugins: [router], provide: { overlayApi: makeOverlayApi(listOverlays) } },
    }))
    await flushPromises()

    // PENDING_IMPL: the real row/action is present before asserting the no-entity fallback.
    await wrapper.get('[data-testid="overlay-edit-wiki-ov-empty"]').trigger('click')
    expect(router.currentRoute.value.fullPath).toBe('/wiki?overlay=ov-empty')
    expect(workspaceState.selectedSpacePath).toBe('/markets/empty')
  })

  it.skip('shows the successful empty-directory state and delegates its create action', async () => {
    const spy = vi.spyOn(overlayStore, 'openCreateOverlayModal')
    const { wrapper } = mountPane([])
    await flushPromises()

    // PENDING_IMPL: a resolved empty list is distinct from filtered-empty and 503 states.
    expect(wrapper.text()).toContain('本目录尚无描图纸')
    expect(wrapper.find('[data-testid="empty-create-overlay"]').exists()).toBe(true)
    await wrapper.get('[data-testid="empty-create-overlay"]').trigger('click')
    expect(spy).toHaveBeenCalledWith('/markets/us-sec')
    expect(wrapper.findComponent(CreateOverlayModal).exists()).toBe(false)
    expect(wrapper.text()).not.toContain('描图纸服务暂不可用')
  })

  it.skip('shows filtered-empty with reset and keeps 503 degradation separate', async () => {
    const rows = [overlay({ overlay_id: 'ov-draft', status: 'DRAFT' })]
    const filtered = mountPane(rows)
    await flushPromises()
    // PENDING_IMPL: zero-count status interaction reaches the filtered-empty recovery control.
    await filtered.wrapper.get('[data-testid="overlay-filter-applied"]').trigger('click')
    expect(filtered.wrapper.text()).toContain('当前状态筛选下无匹配项')
    expect(filtered.wrapper.find('[data-testid="overlay-reset-filter"]').exists()).toBe(true)
    expect(filtered.wrapper.text()).not.toContain('本目录尚无描图纸')
    await filtered.wrapper.get('[data-testid="overlay-reset-filter"]').trigger('click')
    expect(filtered.wrapper.findAll('[data-testid="overlay-card"]')).toHaveLength(1)

    const unavailable = vi.fn().mockRejectedValue(Object.assign(new Error('overlay unavailable'), {
      status: 503, code: 'OVERLAY_STORE_UNAVAILABLE',
    }))
    const degraded = mountPane(unavailable)
    await flushPromises()
    // PENDING_IMPL: only the rejected-store degradation copy is shown for a 503 response.
    expect(degraded.wrapper.text()).toContain('描图纸服务暂不可用')
    expect(degraded.wrapper.text()).not.toContain('本目录尚无描图纸')
    expect(degraded.wrapper.find('[data-testid="empty-create-overlay"]').exists()).toBe(false)
  })

  it.skip('delegates toolbar create exactly once without mounting a duplicate modal', async () => {
    const spy = vi.spyOn(overlayStore, 'openCreateOverlayModal')
    const { wrapper } = mountPane([overlay()])
    await flushPromises()
    // PENDING_IMPL: toolbar action is the pane entrypoint and the modal remains App-owned.
    await wrapper.get('[data-testid="create-overlay-button"]').trigger('click')
    expect(spy).toHaveBeenCalledTimes(1)
    expect(spy).toHaveBeenCalledWith('/markets/us-sec')
    expect(wrapper.findComponent(CreateOverlayModal).exists()).toBe(false)
  })

  describe('SpaceOverlaysPane_Adversarial', () => {
    // Probe 1: rapid path switching interleaves the list load with the existing create and route actions.
    // Probe 2: the same overlay ID under /a and /b remains isolated by space_path.
    // Probe 3: rendered cards, filter IDs, routes, and independent API call arguments are the oracles.
    // Probe 4: a late /a completion and 503 failure cannot replace the newer /b projection.
    // Probe 5: the typed listOverlays seam and real Vue Router navigation are used together.
    it.skip('ignores a late /a response after switching to /b, including colliding IDs', async () => {
      let resolveA!: (value: OverlayMeta[]) => void
      const listOverlays = vi.fn(({ space_path }: { space_path?: string }) => {
        if (space_path === '/a') return new Promise<OverlayMeta[]>((resolve) => { resolveA = resolve })
        return Promise.resolve([overlay({ overlay_id: 'same-id', title: 'B result', space_path: '/b' })])
      })
      const wrapper = track(mount(SpaceOverlaysPane, {
        props: { spacePath: '/a' },
        global: { provide: { overlayApi: makeOverlayApi(listOverlays as OverlayApi['listOverlays']) } },
      }))
      await wrapper.setProps({ spacePath: '/b' })
      await flushPromises()

      resolveA([overlay({ overlay_id: 'same-id', title: 'stale A row', space_path: '/a' })])
      await flushPromises()
      // PENDING_IMPL: the newer directory remains visible after the old request completes.
      expect(listOverlays).toHaveBeenCalledWith({ space_path: '/a' })
      expect(listOverlays).toHaveBeenCalledWith({ space_path: '/b' })
      expect(wrapper.text()).toContain('B result')
      expect(wrapper.text()).not.toContain('stale A row')
    })
  })

  it.skip('keeps the complete ordered explorer tab contract and preserves overlay on openEntityWiki', async () => {
    const api = new FakeSpaceApi(makeCatalog())
    const router = await createRouterFixture('/space?overlay=ov-route')
    const wrapper = track(mount(SpaceExplorerView, {
      props: { api, initialSpacePath: '/org/research' },
      global: {
        plugins: [router],
        provide: { overlayApi: makeOverlayApi(vi.fn().mockResolvedValue([
          overlay({ overlay_id: 'ov-draft', status: 'DRAFT' }),
          overlay({ overlay_id: 'ov-pending', status: 'PENDING_REVIEW' }),
        ])) },
      },
    }))
    await flushPromises()

    // PENDING_IMPL: parent owns the active count and exact tab order; the catalog row is a real person:e1 fixture.
    const tabLabels = wrapper.findAll('[data-testid^="tab-"]').map((tab) => [tab.attributes('data-testid'), tab.text().trim()])
    expect(tabLabels).toEqual([
      ['tab-entities', '⬡ 实体列表'],
      ['tab-claims', '◇ 声明与关系'],
      ['tab-rules', 'λ 推理规则'],
      ['tab-overlays', '◫ 描图纸 (2)'],
      ['tab-humans', '■ 人类用户权限'],
      ['tab-agents', '▲ AI 助手权限'],
      ['tab-settings', '⚙ 目录设置'],
    ])
    const routed = track(mount(SpaceExplorerView, {
      props: { api, initialSpacePath: '/org/research' },
      global: { plugins: [router] },
    }))
    await flushPromises()
    await routed.get('[data-testid="entity-row-person:e1"]').trigger('dblclick')
    await nextTick()
    // PENDING_IMPL: openEntityWiki carries the existing overlay query through entity navigation.
    expect(router.currentRoute.value.query.overlay).toBe('ov-route')
  })

  it('delegates the create action to the store entrypoint used by the pane contract', () => {
    openCreateOverlayModal('/markets/us-sec')
    expect(overlayState.createModalOpen).toBe(true)
    expect(overlayState.createSpacePath).toBe('/markets/us-sec')
  })
})
