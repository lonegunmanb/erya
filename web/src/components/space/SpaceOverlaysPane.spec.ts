import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h, nextTick } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { OverlayApi, OverlayMeta } from '../../api/overlay'
import SpaceExplorerView from '../../views/SpaceExplorerView.vue'
import { FakeSpaceApi, makeCatalog, mountExplorer } from '../../views/spaceExplorerHarness'
import SpaceOverlaysPane from './SpaceOverlaysPane.vue'
import { openCreateOverlayModal, overlayState, resetOverlayState } from '../../stores/overlay'
import { resetWorkspaceState } from '../../stores/workspace'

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

function overlay(overrides: Partial<OverlayMeta> = {}): OverlayMeta {
  return {
    overlay_id: 'ov-draft',
    title: 'SEC 核验',
    space_path: '/markets/us-sec',
    status: 'DRAFT',
    current_rev: 1,
    description_markdown: '补充供应链依据',
    ...overrides,
  }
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

describe('SpaceOverlaysPane', () => {
  it('compiles as a pane with its directory and deterministic default entity inputs', () => {
    const wrapper = track(mount(SpaceOverlaysPane, {
      props: { spacePath: '/markets/us-sec', defaultEntityId: 'company:acme' },
    }))

    expect(wrapper.find('[aria-label="描图纸"]').exists()).toBe(true)
    expect(wrapper.props()).toMatchObject({ spacePath: '/markets/us-sec', defaultEntityId: 'company:acme' })
  })

  it.skip('space_overlays_tab_filters_counts_and_routes_active_vs_terminal', async () => {
    const rows = [
      overlay({ overlay_id: 'ov-draft', status: 'DRAFT', current_rev: 1 }),
      overlay({ overlay_id: 'ov-pending', status: 'PENDING_REVIEW', current_rev: 3 }),
      overlay({ overlay_id: 'ov-applied', status: 'APPLIED', current_rev: 4 }),
      overlay({ overlay_id: 'ov-discarded', status: 'DISCARDED', current_rev: 2 }),
    ]
    const listOverlays = vi.fn().mockResolvedValue(rows)
    const router = await createRouterFixture()
    const wrapper = track(mount(SpaceOverlaysPane, {
      props: { spacePath: '/markets/us-sec', defaultEntityId: 'company:acme' },
      global: { plugins: [router], provide: { overlayApi: makeOverlayApi(listOverlays) } },
    }))
    await flushPromises()

    // PENDING_IMPL: count the active draft/review records, all five status filters, and active/terminal actions.
    expect(wrapper.text()).toContain('全部 (4)')
    expect(wrapper.text()).toContain('草稿 (1)')
    expect(wrapper.text()).toContain('待审批 (1)')
    expect(wrapper.text()).toContain('已合入 (1)')
    expect(wrapper.text()).toContain('已撤销 (1)')
    expect(wrapper.text()).toContain('◫ 描图纸 (2)')
    await wrapper.get('[data-testid="overlay-filter-draft"]').trigger('click')
    expect(wrapper.findAll('[data-testid="overlay-card"]')).toHaveLength(1)
    await wrapper.get('[data-testid="overlay-filter-all"]').trigger('click')
    await wrapper.get('[data-testid="overlay-enter-graph-ov-draft"]').trigger('click')
    expect(router.currentRoute.value.fullPath).toBe('/graph?space=%2Fmarkets%2Fus-sec&overlay=ov-draft')
    await wrapper.get('[data-testid="overlay-edit-wiki-ov-draft"]').trigger('click')
    expect(router.currentRoute.value.fullPath).toBe('/wiki/company%3Aacme?overlay=ov-draft')
    expect(wrapper.get('[data-testid="overlay-archive-ov-applied"]').text()).toContain('查看归档快照')
    expect(wrapper.find('[data-testid="overlay-archive-ov-discarded"]').exists()).toBe(true)
    await wrapper.get('[data-testid="create-overlay-button"]').trigger('click')
    expect(overlayState.createModalOpen).toBe(true)
    expect(overlayState.createSpacePath).toBe('/markets/us-sec')
  })

  it.skip('routes wiki edit to the deterministic fallback when neither directory nor overlay has an entity', async () => {
    const router = await createRouterFixture()
    const wrapper = track(mount(SpaceOverlaysPane, {
      props: { spacePath: '/markets/empty' },
      global: { plugins: [router] },
    }))
    await flushPromises()

    // PENDING_IMPL: empty entity selection stays on the overlay route and selects this directory for the fused tree.
    await wrapper.get('[data-testid="overlay-edit-wiki-ov-empty"]').trigger('click')
    expect(router.currentRoute.value.fullPath).toBe('/wiki?overlay=ov-empty')
    expect(overlayState.createSpacePath).toBe('/markets/empty')
  })

  it.skip('shows distinct empty, filtered-empty, and 503 store degradation states', async () => {
    const listOverlays = vi.fn().mockRejectedValue(
      Object.assign(new Error('overlay unavailable'), { status: 503, code: 'OVERLAY_STORE_UNAVAILABLE' }),
    )
    const wrapper = track(mount(SpaceOverlaysPane, {
      props: { spacePath: '/markets/empty' },
      global: { provide: { overlayApi: makeOverlayApi(listOverlays) } },
    }))
    await flushPromises()

    // PENDING_IMPL: successful empty, filter-empty, and unavailable-store states have separate recovery copy/actions.
    expect(wrapper.text()).toContain('本目录尚无描图纸')
    expect(wrapper.find('[data-testid="empty-create-overlay"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('描图纸服务暂不可用')
    expect(wrapper.text()).not.toContain('当前状态筛选下无匹配项')
  })

  describe('SpaceOverlaysPane_Adversarial', () => {
    // Probe 1: rapid path switching interleaves the list load with route and create actions (below).
    // Probe 2: same overlay ID under two paths must not leak across directory scopes (below).
    // Probe 3: assert rendered rows/routes and API calls, independent of store status telemetry (below).
    // Probe 4: late completion and 503 failure must not replace the newer directory projection (below).
    // Probe 5: use the typed listOverlays seam and real Vue Router navigation (below).
    it.skip('ignores a late /a response after switching to /b, including colliding IDs', async () => {
      let resolveA!: (value: OverlayMeta[]) => void
      const listOverlays = vi.fn(({ space_path }: { space_path?: string }) => {
        if (space_path === '/a') return new Promise<OverlayMeta[]>((resolve) => { resolveA = resolve })
        return Promise.resolve([overlay({ overlay_id: 'same-id', title: 'B result', space_path: '/b' })])
      })
      const wrapper = track(mount(SpaceOverlaysPane, {
        props: { spacePath: '/a' },
        global: { provide: { overlayApi: makeOverlayApi(listOverlays) } },
      }))
      await wrapper.setProps({ spacePath: '/b' })
      await flushPromises()

      // PENDING_IMPL: independently observe that the newer B row survives an out-of-order A completion.
      resolveA([overlay({ overlay_id: 'same-id', title: 'stale A row', space_path: '/a' })])
      await flushPromises()
      expect(listOverlays).toHaveBeenCalledWith({ space_path: '/a' })
      expect(listOverlays).toHaveBeenCalledWith({ space_path: '/b' })
      expect(wrapper.text()).toContain('B result')
      expect(wrapper.text()).not.toContain('stale A row')
    })
  })

  it.skip('keeps all six existing explorer tabs and passes overlay query through openEntityWiki', async () => {
    const api = new FakeSpaceApi(makeCatalog())
    const wrapper = track(mountExplorer(api))
    await flushPromises()

    // PENDING_IMPL: existing six labels/test IDs remain exact, the new tab is inserted, and wiki navigation preserves overlay.
    const tabLabels = wrapper.findAll('[data-testid^="tab-"]').map((tab) => [tab.attributes('data-testid'), tab.text().trim()])
    expect(tabLabels).toContainEqual(['tab-entities', '⬡ 实体列表'])
    expect(tabLabels).toContainEqual(['tab-claims', '◇ 声明与关系'])
    expect(tabLabels).toContainEqual(['tab-rules', 'λ 推理规则'])
    expect(tabLabels).toContainEqual(['tab-overlays', '◫ 描图纸 (0)'])
    expect(tabLabels).toContainEqual(['tab-humans', '♙ 人类成员'])
    expect(tabLabels).toContainEqual(['tab-agents', '▲ 智能体'])
    expect(tabLabels).toContainEqual(['tab-settings', '⚙ 设置'])

    const router = await createRouterFixture('/space?overlay=ov-route')
    const routed = track(mount(SpaceExplorerView, {
      props: { api, initialSpacePath: '/markets/us-sec' },
      global: { plugins: [router] },
    }))
    await flushPromises()
    await routed.get('[data-testid="entity-row-company:acme"]').trigger('dblclick')
    await nextTick()
    expect(router.currentRoute.value.query.overlay).toBe('ov-route')
  })

  it('delegates the create action to the store entrypoint used by the pane contract', () => {
    openCreateOverlayModal('/markets/us-sec')
    expect(overlayState.createModalOpen).toBe(true)
    expect(overlayState.createSpacePath).toBe('/markets/us-sec')
  })
})
