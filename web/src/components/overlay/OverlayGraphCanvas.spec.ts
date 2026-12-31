import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { EryaApiClient } from '../../api/client'
import { HttpOverlayApi, type OverlayApi, type OverlayMeta } from '../../api/overlay'
import { resetSessionState } from '../../api/session'
import { HttpGraphApi, type GraphApi } from '../graph/graphApi'
import { createEryaRouter } from '../../router'
import { overlayState, resetOverlayState } from '../../stores/overlay'
import { resetTelemetryState } from '../../stores/telemetry'
import KnowledgeGraphView from '../../views/KnowledgeGraphView.vue'
import OverlayControlDrawer from './OverlayControlDrawer.vue'
import OverlayGraphToolbar from './OverlayGraphToolbar.vue'

const overlay: OverlayMeta = {
  overlay_id: 'ov-1',
  title: 'SEC 2025Q1',
  space_path: '/markets/us-sec',
  status: 'DRAFT',
  current_rev: 3,
}

function response(body: unknown): Response {
  return { ok: true, status: 200, text: async () => JSON.stringify(body) } as unknown as Response
}

function graphDiffApi(payload: unknown = { nodes: [], edges: [] }) {
  const calls: string[] = []
  const fetchImpl = vi.fn(async (input: RequestInfo | URL) => {
    calls.push(String(input))
    return response(payload)
  }) as unknown as typeof fetch
  const api = new HttpOverlayApi(new EryaApiClient({ fetchImpl, getCredentials: () => undefined }))
  return { api, calls }
}

function stubGraphApi(): GraphApi {
  return {
    getCatalog: vi.fn(async () => ({ catalog: { spaces: {}, entity_registry: {} } })),
    preview: vi.fn(async () => {
      throw new Error('base preview must not be called in overlay mode')
    }),
    previewSpace: vi.fn(async () => {
      throw new Error('base previewSpace must not be called in overlay mode')
    }),
    evalScope: vi.fn(async () => ({ status: 'COMPLETE', publishable: true, manifest: {}, usage: {} })),
  } as unknown as GraphApi
}

function baseGraphApi(): GraphApi {
  const previewResp = {
    root_entity_id: 'ent-nmtc',
    nodes: [
      {
        entity_id: 'ent-nmtc',
        label: 'NMTC',
        visibility: 'PUBLIC',
        visible_spaces: ['/markets/us-sec'],
        total_degree: 1,
      },
      {
        entity_id: 'ent-alpha',
        label: 'Alpha',
        visibility: 'PUBLIC',
        visible_spaces: ['/markets/us-sec'],
        total_degree: 1,
      },
    ],
    edges: [
      {
        space_path: '/markets/us-sec',
        from_entity: 'ent-nmtc',
        to_entity: 'ent-alpha',
        predicate: 'related',
        link_id: 'lnk-1',
        link_status: 'ACTIVE',
      },
    ],
    visible_footprints: [{ space_path: '/markets/us-sec' }],
  }
  return {
    getCatalog: vi.fn(async () => ({ catalog: { spaces: {}, entity_registry: {} } })),
    preview: vi.fn(async () => previewResp),
    previewSpace: vi.fn(async () => previewResp),
    evalScope: vi.fn(async () => ({ status: 'COMPLETE', publishable: true, manifest: {}, usage: {} })),
  } as unknown as GraphApi
}

const mounted: VueWrapper[] = []

interface MountOverlayOptions {
  path?: string
  diff?: unknown
  overlayMeta?: OverlayMeta
  graphApi?: GraphApi
  entityId?: string
  catalogRegistry?: Record<string, Record<string, unknown>>
  entityOwners?: Record<string, string>
}

async function mountOverlayGraph(options: MountOverlayOptions = {}) {
  const router = createEryaRouter(createMemoryHistory())
  await router.push(options.path ?? '/graph?overlay=ov-1')
  await router.isReady()
  const calls: string[] = []
  const meta = options.overlayMeta ?? overlay
  const diff = options.diff ?? { nodes: [], edges: [] }
  const fetchImpl = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input)
    calls.push(url)
    if (url.includes('/graph-diff')) return response(diff)
    if (url.includes('/api/v1/catalog')) {
      return response({
        catalog: {
          spaces: {
            '/markets/us-sec': { space_path: '/markets/us-sec' },
            '/legal/contracts': { space_path: '/legal/contracts' },
          },
          entity_registry: options.catalogRegistry ?? {},
        },
      })
    }
    const overlayEntityMatch = url.match(/\/api\/v1\/overlays\/[^/]+\/entities\/([^?]+)/)
    if (overlayEntityMatch) {
      const entityId = decodeURIComponent(overlayEntityMatch[1])
      return response({
        entity_id: entityId,
        owner_space_path: options.entityOwners?.[entityId] ?? '',
      })
    }
    if (url.includes('/api/v1/overlays/')) return response(meta)
    return response({})
  }) as unknown as typeof fetch
  const overlayApi = new HttpOverlayApi(
    new EryaApiClient({ fetchImpl, getCredentials: () => undefined }),
  )
  const graphApi = options.graphApi ?? (
    options.catalogRegistry || options.entityOwners
      ? new HttpGraphApi(new EryaApiClient({ fetchImpl, getCredentials: () => undefined }))
      : stubGraphApi()
  )
  const props: Record<string, unknown> = {
    api: graphApi,
    overlayApi,
  }
  if (options.entityId !== undefined) props.entityId = options.entityId
  const wrapper = mount(KnowledgeGraphView, {
    props,
    global: { plugins: [router] },
    attachTo: document.body,
  })
  mounted.push(wrapper)
  await flushPromises()
  await flushPromises()
  return { wrapper, router, calls, fetchImpl }
}

function graphDiffQueries(calls: string[]): URLSearchParams[] {
  return calls
    .filter((url) => url.includes('/graph-diff'))
    .map((url) => new URL(url, 'http://erya.local').searchParams)
}

afterEach(() => {
  for (const wrapper of mounted.splice(0)) wrapper.unmount()
  document.body.innerHTML = ''
  resetOverlayState()
  resetSessionState()
  resetTelemetryState()
  vi.restoreAllMocks()
})

describe('Slice 097 overlay graph canvas contracts', () => {
  it('serializes include_working, diff_only, and center_entity_id for graph-diff', async () => {
    const { api, calls } = graphDiffApi()

    await api.getOverlayGraphDiff('ov-1', {
      include_working: true,
      diff_only: true,
      center_entity_id: 'ent-nmtc',
    })

    const query = new URL(calls[0], 'http://erya.local').searchParams
    expect(new URL(calls[0], 'http://erya.local').pathname).toBe('/api/v1/overlays/ov-1/graph-diff')
    expect(query.get('include_working')).toBe('true')
    expect(query.get('diff_only')).toBe('true')
    expect(query.get('center_entity_id')).toBe('ent-nmtc')
  })

  it('freezes typed toolbar and drawer insertion contracts for Slice 101', () => {
    const toolbar = mount(OverlayGraphToolbar, {
      props: { overlay, selectedNodeId: 'ent-nmtc', pendingGraphAction: 'retract' },
    })
    const drawer = mount(OverlayControlDrawer, {
      props: { overlay, selectedNodeId: 'ent-nmtc', pendingGraphAction: 'retract' },
    })

    expect(toolbar.find('[data-testid="overlay-graph-toolbar"]').exists()).toBe(true)
    expect(drawer.get('[data-testid="overlay-control-drawer"]').attributes('style')).toContain('390px')
    expect(toolbar.vm.$options.__name).toBe('OverlayGraphToolbar')
    expect(drawer.vm.$options.__name).toBe('OverlayControlDrawer')
    toolbar.unmount()
    drawer.unmount()
  })

  it('graph_overlay_loads_without_entity_id_and_renders_blueprint_four_states', async () => {
    const { wrapper, calls } = await mountOverlayGraph({
      path: '/graph?overlay=ov-1',
      catalogRegistry: {
        base: { entity_id: 'base', owner_space_path: '/markets/us-sec', object_kind: 'entity', visibility: 'PUBLIC' },
        added: { entity_id: 'added', owner_space_path: '/markets/us-sec', object_kind: 'entity', visibility: 'PUBLIC' },
        modified: { entity_id: 'modified', owner_space_path: '/markets/us-sec', object_kind: 'entity', visibility: 'PUBLIC' },
        removed: { entity_id: 'removed', owner_space_path: '/markets/us-sec', object_kind: 'entity', visibility: 'PUBLIC' },
      },
      diff: {
        nodes: [
          {
            entity_id: 'base',
            status: 'BASE_UNCHANGED',
            wiki_changed: false,
            added_claims: 0,
            retracted_claims: 0,
            comment_count: 0,
            total_degree: 1,
            folded_super_node: false,
          },
          {
            entity_id: 'added',
            status: 'ADDED',
            wiki_changed: false,
            added_claims: 1,
            retracted_claims: 0,
            comment_count: 0,
            total_degree: 1,
            folded_super_node: false,
          },
          {
            entity_id: 'modified',
            status: 'MODIFIED',
            wiki_changed: true,
            added_claims: 0,
            retracted_claims: 0,
            comment_count: 2,
            total_degree: 1,
            folded_super_node: false,
          },
          {
            entity_id: 'removed',
            status: 'REMOVED',
            wiki_changed: false,
            added_claims: 0,
            retracted_claims: 1,
            comment_count: 0,
            total_degree: 1,
            folded_super_node: false,
          },
        ],
        edges: [
          { from_entity: 'base', to_entity: 'added', predicate: 'rel-add', status: 'ADDED' },
          { from_entity: 'base', to_entity: 'modified', predicate: 'rel-mod', status: 'MODIFIED' },
          { from_entity: 'base', to_entity: 'removed', predicate: 'rel-del', status: 'REMOVED' },
        ],
        truncated: false,
        total_changed_entities: 3,
      },
    })

    const queries = graphDiffQueries(calls)
    expect(queries.length).toBeGreaterThan(0)
    expect(queries[0].get('include_working')).toBe('true')
    expect(queries[0].get('diff_only')).toBe('true')
    expect(queries[0].get('center_entity_id')).toBeNull()

    expect(wrapper.find('[data-testid="graph-empty-state"]').exists()).toBe(false)
    expect(document.querySelector('.is-overlay-tracing')).toBeTruthy()
    expect(document.querySelector('.is-overlay-tracing .tracing-frame')?.getAttribute('style')).toContain('bottom: 46px')
    expect(document.querySelector('.legend-strip')?.querySelectorAll('[data-legend-state]')).toHaveLength(5)
    expect(document.querySelector('[data-testid="overlay-control-drawer"]')?.getAttribute('style')).toContain('390px')
    expect(document.querySelector('[data-testid="overlay-graph-toolbar"]')).toBeTruthy()
    expect(document.body.textContent).toContain('BASE_UNCHANGED')
    expect(document.body.textContent).toContain('ADDED')
    expect(document.body.textContent).toContain('MODIFIED')
    expect(document.body.textContent).toContain('REMOVED')

    expect(wrapper.get('[data-testid="graph-node-base"]').attributes('data-overlay-state')).toBe('BASE_UNCHANGED')
    expect(wrapper.get('[data-testid="graph-node-added"]').attributes('data-overlay-state')).toBe('ADDED')
    expect(wrapper.get('[data-testid="graph-node-modified"]').attributes('data-overlay-state')).toBe('MODIFIED')
    expect(wrapper.get('[data-testid="graph-node-removed"]').attributes('data-overlay-state')).toBe('REMOVED')
    expect(wrapper.get('[data-testid="overlay-comments-modified"]').text()).toContain('2')
    expect(wrapper.findAll('[data-testid="graph-edge"][data-overlay-state="ADDED"]').length).toBeGreaterThan(0)
    expect(wrapper.findAll('[data-testid="graph-edge"][data-overlay-state="REMOVED"]').length).toBeGreaterThan(0)
    expect(wrapper.get('[data-testid="tracing-watermark"]').text()).toContain('ov-1')
    expect(wrapper.get('[data-testid="tracing-watermark"]').text()).toContain('v3')
  })

  it('center_entity_and_diff_only_toggle_and_edit_wiki_navigation', async () => {
    const { wrapper, calls } = await mountOverlayGraph({
      path: '/graph/ent-nmtc?overlay=ov-1',
      catalogRegistry: {
        'ent-nmtc': { entity_id: 'ent-nmtc', owner_space_path: '/markets/us-sec', object_kind: 'entity', visibility: 'PUBLIC' },
        'ent-alpha': { entity_id: 'ent-alpha', owner_space_path: '/markets/us-sec', object_kind: 'entity', visibility: 'PUBLIC' },
      },
      diff: {
        nodes: [
          {
            entity_id: 'ent-nmtc',
            status: 'MODIFIED',
            wiki_changed: true,
            added_claims: 1,
            retracted_claims: 0,
            comment_count: 0,
            total_degree: 1,
            folded_super_node: false,
          },
          {
            entity_id: 'ent-alpha',
            status: 'BASE_UNCHANGED',
            wiki_changed: false,
            added_claims: 0,
            retracted_claims: 0,
            comment_count: 0,
            total_degree: 1,
            folded_super_node: false,
          },
        ],
        edges: [],
      },
    })

    const queries = graphDiffQueries(calls)
    expect(queries.length).toBeGreaterThan(0)
    expect(queries[0].get('include_working')).toBe('true')
    expect(queries[0].get('diff_only')).toBe('true')
    expect(queries[0].get('center_entity_id')).toBe('ent-nmtc')

    expect(document.querySelector('[data-testid="overlay-diff-only"]')).toBeTruthy()
    expect(document.querySelector('[data-testid="overlay-edit-wiki"]')?.getAttribute('href')).toBe(
      '/wiki/ent-nmtc?overlay=ov-1',
    )

    const before = queries.length
    await wrapper.get('[data-testid="overlay-diff-only"]').setValue(false)
    await flushPromises()
    const after = graphDiffQueries(calls)
    expect(after.length).toBeGreaterThan(before)
    const last = after[after.length - 1]
    expect(last.get('include_working')).toBe('true')
    expect(last.get('diff_only')).toBe('false')
    expect(last.get('center_entity_id')).toBe('ent-nmtc')
  })

  it('truncated_large_overlay_displays_bounded_banner_and_supernode_badge', async () => {
    const { wrapper } = await mountOverlayGraph({
      path: '/graph?overlay=ov-1',
      diff: { truncated: true, total_changed_entities: 1200, folded_super_node: true },
    })

    expect(document.querySelector('[data-testid="overlay-truncated"]')?.textContent).toContain('1200')
    expect(document.querySelector('[data-testid="overlay-folded-super-node"]')).toBeTruthy()
    expect(wrapper.find('.is-overlay-tracing').exists()).toBe(true)
    expect(wrapper.find('[data-testid="overlay-legend-strip"]').exists()).toBe(true)
  })

  it('external_directory_node_plan_a_guardrail', async () => {
    const actions: Array<Record<string, unknown>> = []
    const onAction = (event: Event) => {
      actions.push((event as CustomEvent<Record<string, unknown>>).detail)
    }
    window.addEventListener('erya:overlay-graph-action', onAction)

    const { wrapper, calls } = await mountOverlayGraph({
      path: '/graph?overlay=ov-1',
      catalogRegistry: {
        'ext-1': { entity_id: 'ext-1', owner_space_path: '/legal/contracts', object_kind: 'entity', visibility: 'PUBLIC' },
        'local-1': { entity_id: 'local-1', owner_space_path: '/markets/us-sec', object_kind: 'entity', visibility: 'PUBLIC' },
      },
      diff: {
        nodes: [
          {
            entity_id: 'ext-1',
            status: 'BASE_UNCHANGED',
            wiki_changed: false,
            added_claims: 0,
            retracted_claims: 0,
            comment_count: 0,
            total_degree: 1,
            folded_super_node: false,
          },
          {
            entity_id: 'local-1',
            status: 'MODIFIED',
            wiki_changed: true,
            added_claims: 1,
            retracted_claims: 0,
            comment_count: 0,
            total_degree: 1,
            folded_super_node: false,
          },
        ],
        edges: [],
      },
    })

    // Production graph-diff wire nodes omit ownership; the view hydrates it from catalog.
    expect(calls.some((url) => url.includes('/api/v1/catalog'))).toBe(true)
    expect(calls.some((url) => url.includes('/entities/preview'))).toBe(false)

    expect(document.querySelector('[data-testid="overlay-edit-wiki"]')).toBeNull()
    expect(document.querySelector('[data-testid="overlay-external-owner"]')?.textContent).toContain(
      '归属 /legal/contracts（只读参照）',
    )
    expect(document.querySelector('[data-testid="overlay-create-in-owner-space"]')).toBeTruthy()
    expect(document.querySelector('[data-testid="overlay-propose-peer-link"]')).toBeTruthy()

    await wrapper.get('[data-testid="overlay-create-in-owner-space"]').trigger('click')
    expect(overlayState.createModalOpen).toBe(true)
    expect(overlayState.createSpacePath).toBe('/legal/contracts')

    await wrapper.get('[data-testid="overlay-propose-peer-link"]').trigger('click')
    expect(actions.length).toBe(1)
    expect(actions[0].action).toBe('ItemPeerLinkPropose')
    expect(actions[0].entityId).toBe('ext-1')
    expect(actions[0].overlayId).toBe('ov-1')

    await wrapper.get('[data-testid="graph-node-local-1"]').trigger('click')
    await flushPromises()
    expect(document.querySelector('[data-testid="overlay-external-owner"]')).toBeNull()
    expect(document.querySelector('[data-testid="overlay-edit-wiki"]')?.getAttribute('href')).toBe(
      '/wiki/local-1?overlay=ov-1',
    )
    expect(document.querySelector('[data-testid="overlay-create-in-owner-space"]')).toBeNull()

    window.removeEventListener('erya:overlay-graph-action', onAction)
  })

  it('external_owner_hydrates_from_overlay_entity_when_catalog_misses', async () => {
    const { wrapper, calls } = await mountOverlayGraph({
      path: '/graph?overlay=ov-1',
      catalogRegistry: {},
      entityOwners: { 'ext-2': '/legal/contracts' },
      diff: {
        nodes: [
          {
            entity_id: 'ext-2',
            status: 'BASE_UNCHANGED',
            wiki_changed: false,
            added_claims: 0,
            retracted_claims: 0,
            comment_count: 0,
            total_degree: 1,
            folded_super_node: false,
          },
        ],
        edges: [],
      },
    })

    expect(
      calls.some((url) => url.includes('/api/v1/overlays/ov-1/entities/ext-2')),
    ).toBe(true)
    expect(document.querySelector('[data-testid="overlay-external-owner"]')?.textContent).toContain(
      '归属 /legal/contracts（只读参照）',
    )
    expect(document.querySelector('[data-testid="overlay-edit-wiki"]')).toBeNull()
    expect(document.querySelector('[data-testid="overlay-create-in-owner-space"]')).toBeTruthy()
    expect(wrapper.find('[data-testid="graph-node-ext-2"]').exists()).toBe(true)
  })

  it('overlay_mode_hides_legacy_controls_and_uses_390px_drawer', async () => {
    const { wrapper } = await mountOverlayGraph({
      path: '/graph/ent-nmtc?overlay=ov-1',
      catalogRegistry: {
        'ent-nmtc': { entity_id: 'ent-nmtc', owner_space_path: '/markets/us-sec', object_kind: 'entity', visibility: 'PUBLIC' },
      },
      diff: {
        nodes: [
          {
            entity_id: 'ent-nmtc',
            status: 'MODIFIED',
            wiki_changed: true,
            added_claims: 1,
            retracted_claims: 0,
            comment_count: 0,
            total_degree: 1,
            folded_super_node: false,
          },
        ],
        edges: [],
      },
    })

    expect(document.querySelector('.kg-view__preview-label')).toBeNull()
    expect(document.querySelector('[data-testid="toggle-pending-overlay"]')).toBeNull()
    expect(document.querySelector('GraphInspectorPane')).toBeNull()
    expect(document.querySelector('[data-testid="inspector-pane"]')).toBeNull()
    expect(document.querySelector('.kg-view__body')?.getAttribute('style')).toContain('390px')
    expect(document.querySelector('[data-testid="overlay-control-drawer"]')).toBeTruthy()
    expect(wrapper.find('[data-testid="overlay-graph-toolbar"]').exists()).toBe(true)
  })

  it('base_mode_restores_356px_inspector_without_regression', async () => {
    const router = createEryaRouter(createMemoryHistory())
    await router.push('/graph/ent-nmtc')
    await router.isReady()
    const wrapper = mount(KnowledgeGraphView, {
      props: { api: baseGraphApi() },
      global: { plugins: [router] },
      attachTo: document.body,
    })
    mounted.push(wrapper)
    await flushPromises()
    await flushPromises()

    expect(document.querySelector('[data-testid="inspector-pane"]')).toBeTruthy()
    expect(document.querySelector('.kg-view__body')?.getAttribute('style')).toContain('356px')
    expect(document.querySelector('[data-testid="toggle-pending-overlay"]')).toBeTruthy()
    expect(document.querySelector('.kg-view__preview-label')).toBeTruthy()
    expect(document.querySelector('.is-overlay-tracing')).toBeNull()
    expect(wrapper.find('[data-testid="graph-node-ent-nmtc"]').exists()).toBe(true)
  })

  it('TestOverlayGraphCanvas_Adversarial maps the five required probes', async () => {
    // Probe 1: sibling route mode and teardown — base/overlay regression is covered above.
    // Probe 2: shared graph IDs and drawer width — query and drawer contracts stay distinct.
    // Probe 3: independent fetch URL oracle — the graph-diff URL is asserted directly.
    // Probe 4: failed or cancelled graph reload — a failed reload preserves the previous layout.
    const router = createEryaRouter(createMemoryHistory())
    await router.push('/graph?overlay=ov-1')
    await router.isReady()
    let failDiff = false
    const diffUrls: string[] = []
    const diff = {
      nodes: [
        {
          entity_id: 'ent-keep',
          status: 'MODIFIED',
          wiki_changed: true,
          added_claims: 1,
          retracted_claims: 0,
          comment_count: 0,
          total_degree: 1,
          folded_super_node: false,
        },
      ],
      edges: [],
    }
    const fetchImpl = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      diffUrls.push(url)
      if (url.includes('/graph-diff')) {
        if (failDiff) {
          return { ok: false, status: 500, text: async () => JSON.stringify({ code: 'INTERNAL', message: 'boom' }) } as unknown as Response
        }
        return response(diff)
      }
      return response(overlay)
    }) as unknown as typeof fetch
    const overlayApi: OverlayApi = new HttpOverlayApi(
      new EryaApiClient({ fetchImpl, getCredentials: () => undefined }),
    )
    const wrapper = mount(KnowledgeGraphView, {
      props: { api: stubGraphApi(), overlayApi },
      global: { plugins: [router] },
      attachTo: document.body,
    })
    mounted.push(wrapper)
    await flushPromises()
    await flushPromises()
    expect(wrapper.find('[data-testid="graph-node-ent-keep"]').exists()).toBe(true)

    failDiff = true
    await wrapper.get('[data-testid="overlay-diff-only"]').setValue(false)
    await flushPromises()
    expect(wrapper.find('[data-testid="graph-node-ent-keep"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="overlay-graph-error"]').exists()).toBe(false)
    // Probe 5: production HttpOverlayApi serialization — no hand-built graph response bypasses the API.
    expect(diffUrls.some((url) => url.includes('/api/v1/overlays/ov-1/graph-diff'))).toBe(true)
  })
})
