import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/client'
import { resetSessionState, sessionState } from '../api/session'
import type {
  AsyncEvalResult,
  CatalogResp,
  EvalResponse,
  RevalidateResponse,
  ScopeRequest,
  SnapshotManifest,
  WikiReadResp,
} from '../api/wiki'
import GraphCanvas from '../components/graph/GraphCanvas.vue'
import type {
  GraphApi,
  GraphPreviewReq,
  GraphPreviewResp,
  ReviewLinkReq,
} from '../components/graph/graphApi'
import { createEryaRouter } from '../router'
import { applyStreamFrame, resetTelemetryState } from '../stores/telemetry'
import KnowledgeGraphView from './KnowledgeGraphView.vue'

const ROOT_ID = 'ent:page'
const SPACE = '/org/wiki'

function basePreview(overrides: Partial<GraphPreviewResp> = {}): GraphPreviewResp {
  return {
    root_entity_id: ROOT_ID,
    nodes: [
      {
        entity_id: ROOT_ID,
        label: '示例条目',
        visibility: 'PUBLIC',
        visible_spaces: [SPACE],
        total_degree: 3,
      },
      {
        entity_id: 'org:lab',
        label: '前沿实验室',
        visibility: 'INTERNAL',
        visible_spaces: ['/org/lab'],
        total_degree: 1,
      },
      {
        entity_id: 'org:other',
        label: '合作单位',
        visibility: 'PUBLIC',
        visible_spaces: ['/org/other'],
        total_degree: 1,
      },
      {
        entity_id: 'opaque:lnk-secret',
        opaque: true,
        label: '绝密实体名称不可泄露',
        visible_spaces: ['/vault/secret'],
        total_degree: 99,
      },
    ],
    edges: [
      {
        space_path: SPACE,
        from_entity: ROOT_ID,
        to_entity: 'org:lab',
        predicate: 'partners',
        link_id: 'lnk-1',
        link_version: 4,
        link_status: 'PENDING_TARGET',
        pending_side: 'TARGET',
        epistemic_status: 'SUPPORTED',
        root_obs_ids: ['obs-audio'],
        supporting_root_obs_ids: ['obs-audio'],
      },
      {
        space_path: SPACE,
        from_entity: ROOT_ID,
        to_entity: 'org:other',
        predicate: 'cites',
        link_id: 'lnk-2',
        link_version: 2,
        link_status: 'ACTIVE',
        epistemic_status: 'SUPPORTED',
      },
      {
        space_path: SPACE,
        from_entity: ROOT_ID,
        to_entity: 'opaque:lnk-secret',
        predicate: 'restricted_rel',
        link_id: 'lnk-secret',
        link_version: 1,
        link_status: 'ACTIVE',
      },
    ],
    standalone_claims: [
      {
        claim_id: 'clm-1',
        predicate: 'founded',
        entity_id: ROOT_ID,
        args: ['org:lab'],
        epistemic_status: 'CONTESTED',
        root_obs_ids: ['obs-doc'],
        space_path: SPACE,
      },
    ],
    observations: [
      {
        obs_id: 'obs-audio',
        entity_id: 'org:lab',
        claim_id: 'lnk-1',
        title: '关键录音',
        media_category: 'AUDIO',
        blob_id: 'blob-audio-1',
        timestamps: [{ label: '关键证词', offset_sec: 125 }],
      },
      {
        obs_id: 'obs-doc',
        entity_id: ROOT_ID,
        claim_id: 'clm-1',
        title: '资助报告',
        media_category: 'DOCUMENT',
        external_url: 'https://example.com/report.pdf',
        timestamps: [],
      },
    ],
    visible_footprints: [{ space_path: SPACE, hoisted: false }],
    ...overrides,
  }
}

function expansionPreview(peerId: string): GraphPreviewResp {
  return {
    root_entity_id: peerId,
    nodes: [
      { entity_id: peerId, label: '前沿实验室', visible_spaces: ['/org/lab'], total_degree: 2 },
      {
        entity_id: 'ent:new',
        label: '新增邻居',
        visible_spaces: ['/org/new'],
        total_degree: 1,
      },
    ],
    edges: [
      {
        space_path: SPACE,
        from_entity: peerId,
        to_entity: 'ent:new',
        predicate: 'collaborates',
        link_id: 'lnk-new',
        link_version: 1,
        link_status: 'PENDING_SOURCE',
        pending_side: 'SOURCE',
      },
    ],
    standalone_claims: [],
    observations: [],
  }
}

function makeManifest(overrides: Partial<SnapshotManifest> = {}): SnapshotManifest {
  return {
    scope_mode: 'ROOTS',
    viewer_space: SPACE,
    root_entity_ids: [ROOT_ID],
    expand_hops: 3,
    catalog_epoch: 1,
    space_epochs: { [SPACE]: 1 },
    budget: { max_hops: 3 },
    coverage_status: 'COMPLETE',
    input_digest: 'sha256:graph',
    complete: true,
    ...overrides,
  }
}

function completeEval(): EvalResponse {
  return {
    status: 'COMPLETE',
    publishable: true,
    manifest: makeManifest(),
    usage: {
      rows_read: 12,
      payload_bytes: 256,
      entities_visited: 3,
      facts_loaded: 2,
      edges_read: 4,
      truncated: false,
    },
    snapshot: { as_of_seq: 9, facts: {}, ordered_facts: [] },
    cost_metrics: { rows_read: 12, payload_bytes: 256, actor_wait_ms: 1, total_elapsed_ms: 3 },
  }
}

function statusEval(status: string, taskId?: string): EvalResponse {
  return {
    ...completeEval(),
    status,
    publishable: status === 'COMPLETE',
    manifest: makeManifest({
      coverage_status: status,
      complete: status === 'COMPLETE',
      ...(status === 'COMPLETE' ? {} : { truncated_by: 'max_facts_read' }),
    }),
    delegation_task_id: taskId,
  }
}

function delegatedCompletion(): AsyncEvalResult {
  return {
    prior_manifest: makeManifest({ coverage_status: 'DELEGATED_TO_NIB', complete: false }),
    replay_manifest: makeManifest({ budget: { max_hops: 3, max_facts_read: 5000 } }),
    referenced_entity_ids: [ROOT_ID],
    snapshot: { as_of_seq: 11, facts: {}, ordered_facts: [] },
  }
}

function streamFrame(eventType: string, cursor: number, extra: Record<string, unknown> = {}) {
  return {
    kind: 'event',
    journal_epoch: 1,
    next_cursor: cursor,
    record: {
      cursor,
      journal_epoch: 1,
      event: {
        type: eventType,
        space_path: SPACE,
        summary: '事件通知',
        ...extra,
      },
    },
  }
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

interface Handlers {
  preview?: (req: GraphPreviewReq, signal?: AbortSignal) => Promise<GraphPreviewResp>
  reviewLink?: (linkId: string, req: ReviewLinkReq) => Promise<unknown>
  revokeLink?: (linkId: string, reason: string) => Promise<void>
  evalScope?: (req: ScopeRequest, signal?: AbortSignal) => Promise<EvalResponse>
  revalidate?: (current: ScopeRequest, result: AsyncEvalResult) => Promise<RevalidateResponse>
  resolveDelegationCompletion?: (taskId: string) => Promise<AsyncEvalResult | null> | AsyncEvalResult | null
  getCatalog?: () => Promise<CatalogResp>
  getWiki?: (entityId: string) => Promise<WikiReadResp>
}

class FakeGraphApi implements GraphApi {
  readonly calls = {
    preview: [] as GraphPreviewReq[],
    reviewLink: [] as Array<{ linkId: string; req: ReviewLinkReq }>,
    revokeLink: [] as Array<{ linkId: string; reason: string }>,
    evalScope: [] as ScopeRequest[],
    revalidate: [] as Array<{ current: ScopeRequest; result: AsyncEvalResult }>,
    getBlobMeta: [] as string[],
    resolveDelegation: [] as string[],
  }

  private readonly linkStatuses: Record<string, string> = {}

  previewSpace?: GraphApi['previewSpace']

  constructor(private readonly handlers: Handlers = {}) {}

  preview(
    req: GraphPreviewReq,
    options: { signal?: AbortSignal } = {},
  ): Promise<GraphPreviewResp> {
    this.calls.preview.push({ ...req })
    if (this.handlers.preview) return this.handlers.preview(req, options.signal)
    const base = basePreview()
    base.edges = base.edges.map((edge) =>
      edge.link_id && this.linkStatuses[edge.link_id]
        ? { ...edge, link_status: this.linkStatuses[edge.link_id] }
        : edge,
    )
    return Promise.resolve(base)
  }

  async reviewLink(linkId: string, req: ReviewLinkReq): Promise<unknown> {
    this.calls.reviewLink.push({ linkId, req: { ...req } })
    const result = this.handlers.reviewLink
      ? await this.handlers.reviewLink(linkId, req)
      : {}
    this.linkStatuses[linkId] = req.approve
      ? req.side === 'SOURCE'
        ? 'PENDING_TARGET'
        : 'ACTIVE'
      : 'REJECTED'
    return result
  }

  async revokeLink(linkId: string, reason: string): Promise<void> {
    this.calls.revokeLink.push({ linkId, reason })
    if (this.handlers.revokeLink) await this.handlers.revokeLink(linkId, reason)
    this.linkStatuses[linkId] = 'REVOKED'
  }

  evalScope(req: ScopeRequest, options: { signal?: AbortSignal } = {}): Promise<EvalResponse> {
    this.calls.evalScope.push(JSON.parse(JSON.stringify(req)) as ScopeRequest)
    return this.handlers.evalScope
      ? this.handlers.evalScope(req, options.signal)
      : Promise.resolve(completeEval())
  }

  revalidate(
    current: ScopeRequest,
    result: AsyncEvalResult,
    _options: { signal?: AbortSignal } = {},
  ): Promise<RevalidateResponse> {
    this.calls.revalidate.push({ current, result })
    return this.handlers.revalidate
      ? this.handlers.revalidate(current, result)
      : Promise.resolve({ verdict: 'VALID', valid: true })
  }

  getCatalog(): Promise<CatalogResp> {
    if (this.handlers.getCatalog) return this.handlers.getCatalog()
    return Promise.resolve({} as CatalogResp)
  }

  getWiki(entityId: string): Promise<WikiReadResp> {
    if (this.handlers.getWiki) return this.handlers.getWiki(entityId)
    return Promise.reject(new Error('not used'))
  }

  getBlobMeta(blobId: string): Promise<never> {
    this.calls.getBlobMeta.push(blobId)
    return Promise.reject(new Error('not used'))
  }

  async resolveDelegationCompletion(taskId: string): Promise<AsyncEvalResult | null> {
    this.calls.resolveDelegation.push(taskId)
    if (this.handlers.resolveDelegationCompletion) {
      return await this.handlers.resolveDelegationCompletion(taskId)
    }
    return null
  }
}

const mounted: VueWrapper[] = []

async function mountGraph(
  api: GraphApi,
  options: {
    path?: string
    entityId?: string
    canGovern?: boolean
    mediaApi?: import('../api/wiki').WikiApi
    delegationCompletions?: import('../api/wiki').DelegationCompletionSource
  } = {},
) {
  const router = createEryaRouter(createMemoryHistory())
  await router.push(options.path ?? `/graph/${encodeURIComponent(ROOT_ID)}`)
  await router.isReady()
  const props: Record<string, unknown> = { api }
  if (options.entityId !== undefined) props.entityId = options.entityId
  if (options.canGovern !== undefined) props.canGovern = options.canGovern
  if (options.mediaApi !== undefined) props.mediaApi = options.mediaApi
  if (options.delegationCompletions !== undefined) {
    props.delegationCompletions = options.delegationCompletions
  }
  const wrapper = mount(KnowledgeGraphView, {
    props,
    global: { plugins: [router] },
    attachTo: document.body,
  })
  mounted.push(wrapper)
  await flushPromises()
  await flushPromises()
  return { wrapper, router }
}

beforeEach(() => {
  resetSessionState()
  resetTelemetryState()
  Object.defineProperty(HTMLMediaElement.prototype, 'play', {
    configurable: true,
    writable: true,
    value: vi.fn(() => Promise.resolve()),
  })
})

afterEach(() => {
  for (const wrapper of mounted.splice(0)) wrapper.unmount()
  document.body.innerHTML = ''
  resetTelemetryState()
  vi.restoreAllMocks()
})

describe('KnowledgeGraphView happy path', () => {
  it('loads preview + eval on /graph/:entityId and renders Scheme B shapes, legend, toolbar and inspector', async () => {
    const api = new FakeGraphApi()
    const { wrapper } = await mountGraph(api)

    expect(api.calls.preview).toEqual([
      { entity_id: ROOT_ID, max_hops: 2, include_non_active_links: true },
    ])
    expect(api.calls.evalScope).toHaveLength(1)
    expect(api.calls.evalScope[0]).toEqual({
      mode: 'ROOTS',
      viewer_space_path: SPACE,
      root_entity_ids: [ROOT_ID],
      budget: { max_hops: 3, max_facts_read: 2000, max_visited_entities: 256, max_edges_read: 1024 },
    })

    expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-legend"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="budget-readout"]').text()).toContain('2000 事实')
    expect(wrapper.find('[data-testid="budget-readout"]').text()).toContain('256 实体')
    expect(wrapper.find('[data-testid="budget-readout"]').text()).toContain('1024 边')
    expect(wrapper.find('[data-testid="graph-inspector"]').exists()).toBe(true)

    // Entities are hexagons (6 sides), edge claims and standalone claims are diamonds (4 sides).
    const hexagons = wrapper.findAll('[data-testid="graph-shape-hexagon"]')
    expect(hexagons.length).toBeGreaterThanOrEqual(4)
    for (const hex of hexagons) {
      expect(hex.element.tagName.toLowerCase()).toBe('polygon')
      expect((hex.attributes('points') ?? '').trim().split(/\s+/)).toHaveLength(6)
    }
    const diamonds = wrapper.findAll('[data-testid="graph-shape-diamond"]')
    expect(diamonds.length).toBe(4)
    for (const diamond of diamonds) {
      expect((diamond.attributes('points') ?? '').trim().split(/\s+/)).toHaveLength(4)
    }
    expect(wrapper.find('[data-testid="graph-node-edge:lnk-1"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-node-claim:/org/wiki:clm-1"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-node-claim:/org/wiki:clm-1"] [data-testid="graph-shape-diamond"]').exists()).toBe(true)
    expect(wrapper.findAll('[data-testid="graph-shape-circle"]')).toHaveLength(2)
    expect(wrapper.findAll('[data-testid="graph-edge"]').length).toBeGreaterThan(0)

    // No octagon anywhere in the rendered SVG.
    for (const polygon of wrapper.findAll('polygon')) {
      const sides = (polygon.attributes('points') ?? '').trim().split(/\s+/).length
      expect(sides).toBeLessThanOrEqual(6)
      expect(sides).not.toBe(8)
    }

    // Legend can be dismissed and reopened.
    await wrapper.find('[data-testid="legend-close"]').trigger('click')
    expect(wrapper.find('[data-testid="graph-legend"]').exists()).toBe(false)
    await wrapper.find('[data-testid="legend-toggle"]').trigger('click')
    expect(wrapper.find('[data-testid="graph-legend"]').exists()).toBe(true)

    // Default selection is root entity; inspector has wiki/spaces links and no move-entity tab.
    expect(wrapper.find('[data-testid="inspector-entity-name"]').text()).toBe('示例条目')
    expect(wrapper.find('[data-testid="inspector-entity-id"]').text()).toBe(ROOT_ID)
    expect(wrapper.find('[data-testid="inspector-entity-spaces"]').text()).toBe(SPACE)
    expect(wrapper.find('[data-testid="open-wiki-link"]').attributes('href')).toBe(
      `/wiki/${encodeURIComponent(ROOT_ID)}`,
    )
    expect(wrapper.find('[data-testid="open-spaces-link"]').attributes('href')).toBe(
      `/spaces?space=${SPACE}&entity=${ROOT_ID}`,
    )
    expect(wrapper.text()).not.toContain('移动实体')
    expect(wrapper.text()).not.toContain('自由移动')

    // Zoom / fit / reset toolbar buttons are wired.
    const scene = () => wrapper.find('.graph-canvas__scene').attributes('transform') ?? ''
    const before = scene()
    await wrapper.find('[data-testid="zoom-in"]').trigger('click')
    expect(scene()).not.toBe(before)
    await wrapper.find('[data-testid="fit-graph"]').trigger('click')
    await wrapper.find('[data-testid="reset-layout"]').trigger('click')
    expect(scene()).toContain('scale(1)')
  })

  it('renders standalone claims and observations in the inspector with MediaEvidencePlayer reuse', async () => {
    const api = new FakeGraphApi()
    const { wrapper } = await mountGraph(api)

    await wrapper.find('[data-testid="graph-node-claim:/org/wiki:clm-1"]').trigger('click')
    expect(wrapper.find('[data-testid="inspector-kind"]').text()).toContain('单实体事实')
    expect(wrapper.find('[data-testid="inspector-spo"]').text()).toContain('founded')
    expect(wrapper.find('[data-testid="inspector-spo"]').text()).toContain('org:lab')
    expect(wrapper.find('[data-testid="inspector-claim-status"]').text()).toBe('存在争议')
    expect(wrapper.find('[data-testid="inspector-evidence"]').text()).toContain('obs-doc')
    expect(wrapper.find('[data-testid="inspector-governance"]').exists()).toBe(false)

    await wrapper.find('[data-testid="graph-node-obs:obs-audio:edge:lnk-1"]').trigger('click')
    expect(wrapper.find('[data-testid="inspector-kind"]').text()).toContain('观测证据')
    const media = wrapper.find('[data-testid="inspector-media"]')
    expect(media.find('.media-evidence').exists()).toBe(true)
    expect(media.text()).toContain('关键录音')
    expect(media.text()).toContain('音频')
    const audio = media.find('audio')
    expect(audio.exists()).toBe(true)
    expect(audio.attributes('src')).toBe('/api/v1/blobs/blob-audio-1')
    expect(media.text()).toContain('02:05')

    await wrapper.find('[data-testid="graph-node-obs:obs-doc:claim:/org/wiki:clm-1"]').trigger('click')
    const docMedia = wrapper.find('[data-testid="inspector-media"]')
    expect(docMedia.text()).toContain('资助报告')
    expect(docMedia.text()).toContain('文档')
    const link = docMedia.find('a')
    expect(link.attributes('href')).toBe('https://example.com/report.pdf')
    expect(link.attributes('rel')).toContain('noopener')
  })

  it('filters by status and refetches eval when hop count changes', async () => {
    const api = new FakeGraphApi()
    const { wrapper } = await mountGraph(api)

    expect(wrapper.find('[data-testid="graph-node-edge:lnk-2"]').exists()).toBe(true)
    await wrapper.find('[data-testid="status-filter"]').setValue('pending')
    expect(wrapper.find('[data-testid="graph-node-edge:lnk-1"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-node-edge:lnk-2"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="graph-node-ent:page"]').exists()).toBe(true)
    await wrapper.find('[data-testid="status-filter"]').setValue('all')

    await wrapper.find('[data-testid="hops-select"]').setValue('1')
    await flushPromises()
    expect(api.calls.preview).toHaveLength(1)
    expect(api.calls.evalScope).toHaveLength(2)
    expect(api.calls.evalScope[1].budget?.max_hops).toBe(1)
  })

  it('incremental expand (+) freezes existing coordinates and collapse (-) removes the subtree', async () => {
    const api = new FakeGraphApi({
      preview: (req) =>
        Promise.resolve(req.entity_id === 'org:lab' ? expansionPreview('org:lab') : basePreview()),
    })
    const { wrapper } = await mountGraph(api)

    const existingIds = ['ent:page', 'org:lab', 'org:other', 'edge:lnk-1', 'edge:lnk-2']
    const before = Object.fromEntries(
      existingIds.map((id) => [
        id,
        wrapper.find(`[data-testid="graph-node-${id}"]`).attributes('transform'),
      ]),
    )

    const toggle = wrapper.find('[data-testid="graph-toggle-org:lab"]')
    expect(toggle.attributes('data-action')).toBe('expand')
    expect(toggle.text()).toContain('+')
    await toggle.trigger('click')
    await flushPromises()

    expect(api.calls.preview).toHaveLength(2)
    expect(api.calls.preview[1]).toEqual({
      entity_id: 'org:lab',
      max_hops: 1,
      include_non_active_links: true,
    })
    expect(wrapper.find('[data-testid="graph-node-ent:new"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-node-edge:lnk-new"]').exists()).toBe(true)
    for (const id of existingIds) {
      expect(wrapper.find(`[data-testid="graph-node-${id}"]`).attributes('transform')).toBe(before[id])
    }

    const collapseToggle = wrapper.find('[data-testid="graph-toggle-org:lab"]')
    expect(collapseToggle.attributes('data-action')).toBe('collapse')
    expect(collapseToggle.text()).toContain('−')
    await collapseToggle.trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="graph-node-ent:new"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="graph-node-edge:lnk-new"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="graph-node-org:lab"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-toggle-org:lab"]').attributes('data-action')).toBe(
      'expand',
    )
  })

  it('re-sorts branches on cross-sector drag without moving the root or other branches unexpectedly', async () => {
    const api = new FakeGraphApi()
    const { wrapper } = await mountGraph(api)
    const canvas = wrapper.findComponent(GraphCanvas)
    const rootBefore = wrapper.find('[data-testid="graph-node-ent:page"]').attributes('transform')
    const peerBefore = wrapper.find('[data-testid="graph-node-org:lab"]').attributes('transform')

    canvas.vm.$emit('drag-node', { nodeId: 'org:lab', x: -260, y: 260 })
    await flushPromises()
    expect(wrapper.find('[data-testid="graph-node-ent:page"]').attributes('transform')).toBe(
      rootBefore,
    )
    expect(wrapper.find('[data-testid="graph-node-org:lab"]').attributes('transform')).not.toBe(
      peerBefore,
    )
  })

  it('approve/reject enforce non-empty comment and send side + expected_version payload', async () => {
    const api = new FakeGraphApi()
    const { wrapper } = await mountGraph(api)

    await wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    expect(wrapper.find('[data-testid="inspector-governance"]').exists()).toBe(true)
    const approve = wrapper.find('[data-testid="approve-link"]')
    const reject = wrapper.find('[data-testid="reject-link"]')
    expect(approve.attributes('disabled')).toBeDefined()
    expect(reject.attributes('disabled')).toBeDefined()

    await wrapper.find('[data-testid="review-comment"]').setValue('   ')
    expect(wrapper.find('[data-testid="approve-link"]').attributes('disabled')).toBeDefined()

    await wrapper.find('[data-testid="review-comment"]').setValue('  同意合作  ')
    expect(wrapper.find('[data-testid="approve-link"]').attributes('disabled')).toBeUndefined()
    await wrapper.find('[data-testid="approve-link"]').trigger('click')
    await flushPromises()
    expect(api.calls.reviewLink).toEqual([
      {
        linkId: 'lnk-1',
        req: { side: 'TARGET', expected_version: 4, approve: true, comment: '同意合作' },
      },
    ])
    expect(wrapper.find('[data-testid="inspector-message"]').text()).toBe('已批准该同伴关系')
    expect(wrapper.find('[data-testid="inspector-claim-status"]').text()).toContain('已生效')
  })

  it('reject sends approve=false and revoke requires a non-empty reason', async () => {
    const api = new FakeGraphApi()
    const { wrapper } = await mountGraph(api)

    await wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    await wrapper.find('[data-testid="review-comment"]').setValue('证据不足')
    await wrapper.find('[data-testid="reject-link"]').trigger('click')
    await flushPromises()
    expect(api.calls.reviewLink).toEqual([
      {
        linkId: 'lnk-1',
        req: { side: 'TARGET', expected_version: 4, approve: false, comment: '证据不足' },
      },
    ])
    expect(wrapper.find('[data-testid="inspector-message"]').text()).toBe('已拒绝该同伴关系')

    await wrapper.find('[data-testid="graph-node-edge:lnk-2"]').trigger('click')
    expect(wrapper.find('[data-testid="revoke-link"]').attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="revoke-reason"]').setValue('   ')
    expect(wrapper.find('[data-testid="revoke-link"]').attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="revoke-reason"]').setValue('  误连  ')
    expect(wrapper.find('[data-testid="revoke-link"]').attributes('disabled')).toBeUndefined()
    await wrapper.find('[data-testid="revoke-link"]').trigger('click')
    await flushPromises()
    expect(api.calls.revokeLink).toEqual([{ linkId: 'lnk-2', reason: '误连' }])
    expect(wrapper.find('[data-testid="inspector-message"]').text()).toBe('已撤回该关系')
  })

  it('supports /graph empty state and navigating to an entity route', async () => {
    const api = new FakeGraphApi()
    const { wrapper, router } = await mountGraph(api, { path: '/graph' })

    expect(api.calls.preview).toHaveLength(0)
    expect(wrapper.find('.workspace-placeholder__title').text()).toBe('关联图谱')
    expect(wrapper.find('[data-testid="graph-empty-state"]').exists()).toBe(true)

    await wrapper.find('[data-testid="entity-id-input"]').setValue(ROOT_ID)
    await wrapper.find('.kg-view__explore-form').trigger('submit')
    await flushPromises()
    await flushPromises()

    expect(router.currentRoute.value.params.entityId).toBe(ROOT_ID)
    expect(api.calls.preview).toHaveLength(1)
    expect(api.calls.preview[0].entity_id).toBe(ROOT_ID)
    expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(true)
  })
})

describe('KnowledgeGraphView typical error paths', () => {
  it('budget exceeded, DELEGATED_TO_NIB + revalidate, and 409 SNAPSHOT_CONFLICT alerts work cleanly', async () => {
    const budgetApi = new FakeGraphApi({
      evalScope: vi
        .fn<NonNullable<Handlers['evalScope']>>()
        .mockResolvedValueOnce(statusEval('INCOMPLETE_BUDGET_EXCEEDED'))
        .mockResolvedValueOnce(completeEval()),
    })
    const budgetMount = await mountGraph(budgetApi)
    expect(budgetMount.wrapper.find('[data-testid="budget-exceeded-banner"]').exists()).toBe(true)
    expect(budgetMount.wrapper.find('[data-testid="budget-exceeded-banner"]').text()).toContain(
      'INCOMPLETE_BUDGET_EXCEEDED',
    )
    await budgetMount.wrapper.find('[data-testid="retry-eval"]').trigger('click')
    await flushPromises()
    expect(budgetApi.calls.evalScope).toHaveLength(2)
    expect(budgetMount.wrapper.find('[data-testid="budget-exceeded-banner"]').exists()).toBe(false)
    budgetMount.wrapper.unmount()

    const delegatedApi = new FakeGraphApi({
      evalScope: () => Promise.resolve(statusEval('DELEGATED_TO_NIB', 'task-77')),
      revalidate: () => Promise.resolve({ verdict: 'VALID', valid: true }),
    })
    const delegatedMount = await mountGraph(delegatedApi, {
      delegationCompletions: { 'task-77': delegatedCompletion() },
    })
    expect(delegatedMount.wrapper.find('[data-testid="delegated-banner"]').text()).toContain(
      'task-77',
    )
    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 7, { target_id: 'task-77' }))
    await flushPromises()
    await flushPromises()
    expect(delegatedApi.calls.revalidate).toHaveLength(1)
    expect(delegatedApi.calls.revalidate[0].current.budget?.max_facts_read).toBe(5000)
    expect(delegatedApi.calls.revalidate[0].result.snapshot?.as_of_seq).toBe(11)
    expect(delegatedMount.wrapper.find('[data-testid="delegated-banner"]').exists()).toBe(false)
    expect(delegatedMount.wrapper.find('[data-testid="revalidation-message"]').text()).toContain(
      '后台深度推演已完成，结果校验通过',
    )
    delegatedMount.wrapper.unmount()

    let attempts = 0
    const conflictApi = new FakeGraphApi({
      preview: () => {
        attempts += 1
        if (attempts === 1) {
          return Promise.reject(new ApiError(409, 'SNAPSHOT_CONFLICT', 'snapshot conflict'))
        }
        return Promise.resolve(basePreview())
      },
    })
    const conflictMount = await mountGraph(conflictApi)
    expect(conflictMount.wrapper.find('[data-testid="conflict-banner"]').exists()).toBe(true)
    expect(conflictMount.wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(false)
    await conflictMount.wrapper.find('[data-testid="reload-graph"]').trigger('click')
    await flushPromises()
    expect(conflictApi.calls.preview).toHaveLength(2)
    expect(conflictMount.wrapper.find('[data-testid="conflict-banner"]').exists()).toBe(false)
    expect(conflictMount.wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(true)
  })

  it('maps review/revoke error codes cleanly and hides governance when canGovern=false', async () => {
    const staleApi = new FakeGraphApi({
      reviewLink: () => Promise.reject(new ApiError(409, 'STALE_LINK_VERSION', 'stale')),
    })
    const stale = await mountGraph(staleApi)
    await stale.wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    await stale.wrapper.find('[data-testid="review-comment"]').setValue('过期意见')
    await stale.wrapper.find('[data-testid="approve-link"]').trigger('click')
    await flushPromises()
    expect(stale.wrapper.find('[data-testid="inspector-error"]').text()).toContain('关系版本已过期')
    expect(stale.wrapper.find('[data-testid="conflict-banner"]').exists()).toBe(false)
    stale.wrapper.unmount()

    const commentApi = new FakeGraphApi({
      reviewLink: () => Promise.reject(new ApiError(400, 'REVIEW_COMMENT_REQUIRED', 'comment')),
    })
    const comment = await mountGraph(commentApi)
    await comment.wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    await comment.wrapper.find('[data-testid="review-comment"]').setValue('意见')
    await comment.wrapper.find('[data-testid="approve-link"]').trigger('click')
    await flushPromises()
    expect(comment.wrapper.find('[data-testid="inspector-error"]').text()).toBe('请填写审查意见')
    comment.wrapper.unmount()

    const conflictReviewApi = new FakeGraphApi({
      reviewLink: () => Promise.reject(new ApiError(409, 'SNAPSHOT_CONFLICT', 'conflict')),
    })
    const conflictReview = await mountGraph(conflictReviewApi)
    await conflictReview.wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    await conflictReview.wrapper.find('[data-testid="review-comment"]').setValue('意见')
    await conflictReview.wrapper.find('[data-testid="approve-link"]').trigger('click')
    await flushPromises()
    expect(conflictReview.wrapper.find('[data-testid="conflict-banner"]').exists()).toBe(true)
    conflictReview.wrapper.unmount()

    const noGovernApi = new FakeGraphApi()
    const noGovern = await mountGraph(noGovernApi, { canGovern: false })
    await noGovern.wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    expect(noGovern.wrapper.find('[data-testid="inspector-governance"]').exists()).toBe(false)
  })

  it('shows a safe generic error for 403/404 preview failures and recovers on retry', async () => {
    let calls = 0
    const api = new FakeGraphApi({
      preview: () => {
        calls += 1
        if (calls === 1) return Promise.reject(new ApiError(403, 'FORBIDDEN', 'vault /secret'))
        return Promise.resolve(basePreview())
      },
    })
    const { wrapper } = await mountGraph(api)
    expect(wrapper.find('[data-testid="graph-error"]').text()).toContain(
      '当前无权查看该实体图谱，请确认访问权限',
    )
    expect(wrapper.text()).not.toContain('/secret')
    await wrapper.find('[data-testid="graph-error"] button').trigger('click')
    await flushPromises()
    expect(api.calls.preview).toHaveLength(2)
    expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(true)
  })
})

describe('KnowledgeGraphView QC regression guards', () => {
  it('opens the graph from the legacy wiki /graph?entity= query route (QC-001)', async () => {
    const api = new FakeGraphApi()
    const { wrapper } = await mountGraph(api, {
      path: `/graph?entity=${encodeURIComponent(ROOT_ID)}`,
    })
    expect(api.calls.preview[0]?.entity_id).toBe(ROOT_ID)
    expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="inspector-entity-name"]').text()).toBe('示例条目')
  })

  it('expands a folded hub with a raised threshold, freezes coordinates and restores baseline on collapse (QC-006)', async () => {
    const hubPreview = (peerCount: number, folded: boolean): GraphPreviewResp => {
      const nodes: NonNullable<GraphPreviewResp['nodes']> = [
        {
          entity_id: ROOT_ID,
          label: 'Hub',
          visible_spaces: [SPACE],
          total_degree: 65,
          folded_super_node: folded,
        },
      ]
      const edges: NonNullable<GraphPreviewResp['edges']> = []
      for (let i = 0; i < peerCount; i += 1) {
        const id = `peer-${String(i).padStart(2, '0')}`
        nodes.push({ entity_id: id, label: id, visible_spaces: [SPACE], total_degree: 1 })
        edges.push({
          space_path: SPACE,
          from_entity: ROOT_ID,
          to_entity: id,
          predicate: 'hub_rel',
          link_id: `lnk-hub-${i}`,
          link_status: 'ACTIVE',
          epistemic_status: 'SUPPORTED',
        })
      }
      return { root_entity_id: ROOT_ID, nodes, edges, standalone_claims: [], observations: [] }
    }
    const api = new FakeGraphApi({
      preview: (req) => {
        if (req.entity_id !== ROOT_ID) return Promise.resolve(basePreview())
        if (req.super_node_degree_threshold === undefined) {
          return Promise.resolve(hubPreview(50, true))
        }
        return Promise.resolve(hubPreview(65, false))
      },
    })
    const { wrapper } = await mountGraph(api)
    expect(api.calls.preview[0].super_node_degree_threshold).toBeUndefined()
    const existingIds = [ROOT_ID, 'peer-00', 'peer-49']
    const before = Object.fromEntries(
      existingIds.map((id) => [
        id,
        wrapper.find(`[data-testid="graph-node-${id}"]`).attributes('transform'),
      ]),
    )
    const toggle = wrapper.find(`[data-testid="graph-toggle-${ROOT_ID}"]`)
    expect(toggle.attributes('data-action')).toBe('expand')
    await toggle.trigger('click')
    await flushPromises()
    expect(api.calls.preview).toHaveLength(2)
    expect(api.calls.preview[1].super_node_degree_threshold).toBeGreaterThan(50)
    expect(wrapper.find('[data-testid="graph-node-peer-64"]').exists()).toBe(true)
    for (const id of existingIds) {
      expect(wrapper.find(`[data-testid="graph-node-${id}"]`).attributes('transform')).toBe(
        before[id],
      )
    }
    const collapse = wrapper.find(`[data-testid="graph-toggle-${ROOT_ID}"]`)
    expect(collapse.attributes('data-action')).toBe('collapse')
    await collapse.trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="graph-node-peer-64"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="graph-node-peer-00"]').exists()).toBe(true)
    expect(wrapper.find(`[data-testid="graph-toggle-${ROOT_ID}"]`).attributes('data-action')).toBe(
      'expand',
    )
  })

  it('reconciles a source approval to PENDING_TARGET across inspector, relation and reset baseline (QC-007)', async () => {
    let api!: FakeGraphApi
    api = new FakeGraphApi({
      preview: () => {
        const reviewed = api.calls.reviewLink.length > 0
        const p = basePreview()
        p.edges = p.edges.map((edge) =>
          edge.link_id === 'lnk-1'
            ? reviewed
              ? {
                  ...edge,
                  link_status: 'PENDING_TARGET',
                  pending_side: 'TARGET',
                  link_version: 5,
                }
              : {
                  ...edge,
                  link_status: 'PENDING_SOURCE',
                  pending_side: 'SOURCE',
                  link_version: 4,
                }
            : edge,
        )
        return Promise.resolve(p)
      },
    })
    const { wrapper } = await mountGraph(api)
    await wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    expect(wrapper.find('[data-testid="inspector-link-status"]').text()).toBe('待源目录确认')
    await wrapper.find('[data-testid="review-comment"]').setValue('同意')
    await wrapper.find('[data-testid="approve-link"]').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(api.calls.reviewLink).toEqual([
      {
        linkId: 'lnk-1',
        req: { side: 'SOURCE', expected_version: 4, approve: true, comment: '同意' },
      },
    ])
    expect(api.calls.preview.length).toBeGreaterThanOrEqual(2)
    expect(wrapper.find('[data-testid="inspector-link-status"]').text()).toBe('待目标目录确认')
    expect(wrapper.find('[data-testid="inspector-claim-status"]').text()).toContain(
      '待目标目录确认',
    )
    await wrapper.find('[data-testid="reset-layout"]').trigger('click')
    await wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    expect(wrapper.find('[data-testid="inspector-link-status"]').text()).toBe('待目标目录确认')
    expect(wrapper.find('[data-testid="inspector-claim-status"]').text()).not.toContain('已生效')
  })

  it('clears canvas and inspector on denied root and invalidates pending loads on session change (QC-008)', async () => {
    let rootCalls = 0
    const resolvers: Array<(value: GraphPreviewResp) => void> = []
    const api = new FakeGraphApi({
      preview: (req) => {
        if (req.entity_id === 'ent:denied') {
          return Promise.reject(new ApiError(403, 'FORBIDDEN', 'denied'))
        }
        rootCalls += 1
        if (rootCalls === 1) return Promise.resolve(basePreview())
        return new Promise<GraphPreviewResp>((resolve) => resolvers.push(resolve))
      },
    })
    const { wrapper, router } = await mountGraph(api)
    expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(true)

    await router.push('/graph/ent:denied')
    await flushPromises()
    expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="inspector-entity-name"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('示例条目')

    await router.push(`/graph/${encodeURIComponent(ROOT_ID)}`)
    await flushPromises()
    expect(resolvers).toHaveLength(1)
    expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(false)

    sessionState.generation += 1
    await flushPromises()
    await flushPromises()
    expect(resolvers).toHaveLength(2)

    resolvers[0](basePreview())
    await flushPromises()
    expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="inspector-entity-name"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('示例条目')

    resolvers[1](basePreview())
    await flushPromises()
    expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="inspector-entity-name"]').text()).toBe('示例条目')
  })

  it('renders eval scope results separately from the exploratory preview for zero/truncated/delegated results (QC-009)', async () => {
    const fact = {
      fact_key: 'fact-1',
      predicate: 'partners',
      args: [ROOT_ID, 'org:lab'],
      status: 'SUPPORTED',
    }
    const evalApi = new FakeGraphApi({
      evalScope: (req) => {
        const maxHops = req.budget?.max_hops ?? 0
        if (maxHops === 0) {
          return Promise.resolve({
            ...completeEval(),
            manifest: makeManifest({ expand_hops: 0, budget: { max_hops: 0 } }),
            snapshot: { as_of_seq: 9, facts: {}, ordered_facts: [] },
          })
        }
        if (maxHops === 1) {
          return Promise.resolve({
            ...completeEval(),
            publishable: false,
            usage: {
              ...completeEval().usage,
              truncated: true,
              truncation_reason: '超出预算',
            },
            manifest: makeManifest({
              expand_hops: 1,
              coverage_status: 'INCOMPLETE_BUDGET_EXCEEDED',
              complete: false,
              truncated_by: 'max_facts_read',
            }),
            snapshot: { as_of_seq: 9, facts: {}, ordered_facts: [fact] },
          } as unknown as EvalResponse)
        }
        return Promise.resolve({
          ...completeEval(),
          manifest: makeManifest({ expand_hops: 3 }),
          snapshot: { as_of_seq: 9, facts: {}, ordered_facts: [fact] },
        } as unknown as EvalResponse)
      },
    })
    const { wrapper } = await mountGraph(evalApi)
    expect(wrapper.find('[data-testid="preview-scope-label"]').text()).toContain('探索预览')
    expect(wrapper.find('[data-testid="eval-result-facts"]').text()).toContain('partners')
    expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(true)

    await wrapper.find('[data-testid="hops-select"]').setValue('0')
    await flushPromises()
    expect(evalApi.calls.evalScope.at(-1)?.budget?.max_hops).toBe(0)
    expect(wrapper.find('[data-testid="eval-result-empty"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="eval-result-facts"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(true)

    await wrapper.find('[data-testid="hops-select"]').setValue('1')
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-result-truncated"]').text()).toContain('超出预算')
    expect(wrapper.find('[data-testid="eval-result-unpublishable"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="eval-result-fact"]').text()).toContain('partners')
    expect(wrapper.find('[data-testid="preview-scope-label"]').exists()).toBe(true)

    const delegatedApi = new FakeGraphApi({
      evalScope: () => Promise.resolve(statusEval('DELEGATED_TO_NIB', 'task-88')),
      revalidate: () => Promise.resolve({ verdict: 'VALID', valid: true }),
    })
    const delegatedMount = await mountGraph(delegatedApi, {
      delegationCompletions: {
        'task-88': {
          ...delegatedCompletion(),
          snapshot: { as_of_seq: 11, facts: {}, ordered_facts: [fact] },
        } as unknown as AsyncEvalResult,
      },
    })
    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 9, { target_id: 'task-88' }))
    await flushPromises()
    await flushPromises()
    expect(delegatedMount.wrapper.find('[data-testid="revalidation-message"]').text()).toContain(
      '校验通过',
    )
    expect(delegatedMount.wrapper.find('[data-testid="eval-result-fact"]').text()).toContain(
      'partners',
    )
  })

  it('uses the registered owner space from catalog as eval viewer over earlier visible footprints (QC-010)', async () => {
    const api = new FakeGraphApi({
      preview: () => {
        const p = basePreview()
        p.nodes = p.nodes.map((node) =>
          node.entity_id === ROOT_ID ? { ...node, visible_spaces: ['/a-index'] } : node,
        )
        p.visible_footprints = [{ space_path: '/a-index', hoisted: false }]
        return Promise.resolve(p)
      },
      getCatalog: () =>
        Promise.resolve({
          catalog: {
            entity_registry: {
              [ROOT_ID]: { owner_space_path: '/z-research' },
            },
          },
        } as unknown as CatalogResp),
    })
    await mountGraph(api)
    expect(api.calls.evalScope[0].viewer_space_path).toBe('/z-research')
  })

  it('shows entity name, owner directory and incident relations from authorized metadata without enriching opaque stubs (QC-011)', async () => {
    const api = new FakeGraphApi({
      preview: () => {
        const p = basePreview()
        p.nodes = p.nodes.map((node) =>
          node.entity_id === ROOT_ID ? { ...node, label: ROOT_ID } : node,
        )
        return Promise.resolve(p)
      },
      getCatalog: () =>
        Promise.resolve({
          catalog: {
            entity_registry: {
              [ROOT_ID]: { owner_space_path: '/z-research' },
            },
          },
        } as unknown as CatalogResp),
      getWiki: () =>
        Promise.resolve({
          entity_id: ROOT_ID,
          owner_space_path: '/z-research',
          version: 1,
          content_markdown: '',
          headings: [],
          has_redacted_content: false,
          has_user_draft: false,
          entities: { [ROOT_ID]: { name: '研究档案' } },
          claims: {},
          links: {},
          observations: {},
        } as unknown as WikiReadResp),
    })
    const { wrapper } = await mountGraph(api)
    expect(wrapper.find('[data-testid="inspector-entity-name"]').text()).toBe('研究档案')
    expect(wrapper.find('[data-testid="inspector-entity-owner"]').text()).toBe('/z-research')
    expect(wrapper.find('[data-testid="inspector-entity-spaces"]').text()).toContain(SPACE)
    const relations = wrapper.findAll('[data-testid="inspector-entity-relation"]')
    expect(relations.length).toBeGreaterThanOrEqual(3)
    expect(relations.map((r) => r.text()).join(' ')).toContain('partners')
    expect(relations.map((r) => r.text()).join(' ')).toContain('founded')

    await wrapper.find('[data-testid="graph-node-opaque:lnk-secret"]').trigger('click')
    expect(wrapper.find('[data-testid="inspector-opaque"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="inspector-entity-owner"]').exists()).toBe(false)
  })

  it('keeps ACTIVE governance visible while filtering CONTESTED and REFUTED epistemic status separately (QC-012)', async () => {
    const api = new FakeGraphApi({
      preview: () => {
        const p = basePreview()
        p.edges = [
          {
            ...p.edges[0],
            link_id: 'lnk-cont',
            predicate: 'contested_rel',
            link_status: 'ACTIVE',
            epistemic_status: 'CONTESTED',
            root_obs_ids: [],
            supporting_root_obs_ids: [],
          },
          {
            ...p.edges[1],
            link_id: 'lnk-ref',
            predicate: 'refuted_rel',
            link_status: 'ACTIVE',
            epistemic_status: 'REFUTED',
            root_obs_ids: [],
          },
        ]
        p.observations = []
        p.standalone_claims = []
        return Promise.resolve(p)
      },
    })
    const { wrapper } = await mountGraph(api)
    await wrapper.find('[data-testid="status-filter"]').setValue('pending')
    expect(wrapper.find('[data-testid="graph-node-edge:lnk-cont"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-node-edge:lnk-ref"]').exists()).toBe(false)
    await wrapper.find('[data-testid="graph-node-edge:lnk-cont"]').trigger('click')
    expect(wrapper.find('[data-testid="inspector-link-status"]').text()).toBe('已生效')
    expect(wrapper.find('[data-testid="inspector-epistemic-status"]').text()).toBe('存在争议')

    await wrapper.find('[data-testid="status-filter"]').setValue('disconnected')
    expect(wrapper.find('[data-testid="graph-node-edge:lnk-ref"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-node-edge:lnk-cont"]').exists()).toBe(false)
    await wrapper.find('[data-testid="graph-node-edge:lnk-ref"]').trigger('click')
    expect(wrapper.find('[data-testid="inspector-link-status"]').text()).toBe('已生效')
    expect(wrapper.find('[data-testid="inspector-epistemic-status"]').text()).toBe('已证伪')
  })

  it('marks the graph stale when post-review refresh fails, disables governance and Reset, and recovers on reload (QC-007)', async () => {
    let reviewed = false
    let failReconcile = true
    const api = new FakeGraphApi({
      preview: () => {
        const p = basePreview()
        p.edges = p.edges.map((edge) =>
          edge.link_id === 'lnk-1'
            ? {
                ...edge,
                link_status: reviewed ? 'PENDING_TARGET' : 'PENDING_SOURCE',
                pending_side: reviewed ? 'TARGET' : 'SOURCE',
                link_version: reviewed ? 5 : 4,
              }
            : edge,
        )
        if (reviewed && failReconcile) {
          failReconcile = false
          return Promise.reject(new Error('network'))
        }
        return Promise.resolve(p)
      },
      reviewLink: () => {
        reviewed = true
        return Promise.resolve({})
      },
    })
    const { wrapper } = await mountGraph(api)
    await wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    expect(wrapper.find('[data-testid="inspector-link-status"]').text()).toBe('待源目录确认')
    await wrapper.find('[data-testid="review-comment"]').setValue('同意')
    await wrapper.find('[data-testid="approve-link"]').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(api.calls.reviewLink).toHaveLength(1)
    expect(wrapper.find('[data-testid="graph-stale-banner"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="inspector-stale"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="reset-layout"]').attributes('disabled')).toBeDefined()
    expect(wrapper.find('[data-testid="approve-link"]').attributes('disabled')).toBeDefined()
    // Status is not guessed after a failed authoritative refresh.
    expect(wrapper.find('[data-testid="inspector-link-status"]').text()).toBe('待源目录确认')
    const previewsBefore = api.calls.preview.length
    await wrapper.find('[data-testid="reload-stale-graph"]').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(api.calls.preview.length).toBeGreaterThan(previewsBefore)
    expect(wrapper.find('[data-testid="graph-stale-banner"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="reset-layout"]').attributes('disabled')).toBeUndefined()
    await wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    expect(wrapper.find('[data-testid="inspector-link-status"]').text()).toBe('待目标目录确认')
    await wrapper.find('[data-testid="review-comment"]').setValue('再次同意')
    expect(wrapper.find('[data-testid="approve-link"]').attributes('disabled')).toBeUndefined()
  })

  it('uses the authoritative ACTIVE status when source approval auto-accepts at the target (QC-007)', async () => {
    let reviewed = false
    const api = new FakeGraphApi({
      preview: () => {
        const p = basePreview()
        p.edges = p.edges.map((edge) =>
          edge.link_id === 'lnk-1'
            ? {
                ...edge,
                link_status: reviewed ? 'ACTIVE' : 'PENDING_SOURCE',
                pending_side: reviewed ? undefined : 'SOURCE',
                link_version: reviewed ? 5 : 4,
              }
            : edge,
        )
        return Promise.resolve(p)
      },
      reviewLink: () => {
        reviewed = true
        return Promise.resolve({})
      },
    })
    const { wrapper } = await mountGraph(api)
    await wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    await wrapper.find('[data-testid="review-comment"]').setValue('同意')
    await wrapper.find('[data-testid="approve-link"]').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(wrapper.find('[data-testid="inspector-link-status"]').text()).toBe('已生效')
  })

  it('ignores late wiki metadata after a session change so cleared state is not repopulated (QC-008)', async () => {
    const oldWiki = deferred<WikiReadResp>()
    const newWiki = deferred<WikiReadResp>()
    let wikiCalls = 0
    const api = new FakeGraphApi({
      getWiki: () => {
        wikiCalls += 1
        return wikiCalls === 1 ? oldWiki.promise : newWiki.promise
      },
    })
    const { wrapper } = await mountGraph(api)
    expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(true)
    expect(wikiCalls).toBe(1)

    sessionState.generation += 1
    await flushPromises()
    expect(wikiCalls).toBe(2)

    oldWiki.resolve({
      entity_id: ROOT_ID,
      owner_space_path: '/stale-owner',
      version: 1,
      content_markdown: '',
      headings: [],
      has_redacted_content: false,
      has_user_draft: false,
      entities: { [ROOT_ID]: { name: '旧账号名称' } },
      claims: {},
      links: {},
      observations: {},
    } as unknown as WikiReadResp)
    await flushPromises()
    expect(wrapper.text()).not.toContain('旧账号名称')
    expect(wrapper.find('[data-testid="inspector-entity-name"]').text()).toBe('示例条目')

    newWiki.resolve({
      entity_id: ROOT_ID,
      owner_space_path: '/org/wiki',
      version: 2,
      content_markdown: '',
      headings: [],
      has_redacted_content: false,
      has_user_draft: false,
      entities: { [ROOT_ID]: { name: '新账号名称' } },
      claims: {},
      links: {},
      observations: {},
    } as unknown as WikiReadResp)
    await flushPromises()
    await flushPromises()
    expect(wrapper.find('[data-testid="inspector-entity-name"]').text()).toBe('新账号名称')
  })

  it('ignores late review mutation completion after a session change (QC-008)', async () => {
    const review = deferred<unknown>()
    const api = new FakeGraphApi({
      reviewLink: () => review.promise,
    })
    const { wrapper } = await mountGraph(api)
    await wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    await wrapper.find('[data-testid="review-comment"]').setValue('同意')
    await wrapper.find('[data-testid="approve-link"]').trigger('click')

    sessionState.generation += 1
    await flushPromises()
    await flushPromises()
    const previewsAfterSessionChange = api.calls.preview.length
    expect(previewsAfterSessionChange).toBe(2)

    review.resolve({})
    await flushPromises()
    await flushPromises()
    expect(api.calls.preview).toHaveLength(previewsAfterSessionChange)
    expect(wrapper.text()).not.toContain('已批准该同伴关系')
    expect(wrapper.find('[data-testid="graph-stale-banner"]').exists()).toBe(false)
  })

  it('clears stale registry state and reports owner resolution failure when catalog and wiki owner are unavailable, then recovers on retry (QC-010)', async () => {
    let catalogFails = false
    const api = new FakeGraphApi({
      preview: () => {
        const p = basePreview()
        p.nodes = p.nodes.map((node) =>
          node.entity_id === ROOT_ID ? { ...node, visible_spaces: ['/a-index'] } : node,
        )
        p.visible_footprints = [{ space_path: '/a-index', hoisted: false }]
        return Promise.resolve(p)
      },
      getCatalog: () =>
        catalogFails
          ? Promise.reject(new Error('catalog down'))
          : Promise.resolve({
              catalog: {
                entity_registry: {
                  [ROOT_ID]: { owner_space_path: '/z-research' },
                },
              },
            } as unknown as CatalogResp),
    })
    const { wrapper } = await mountGraph(api)
    expect(api.calls.evalScope).toHaveLength(1)
    expect(api.calls.evalScope[0].viewer_space_path).toBe('/z-research')

    catalogFails = true
    sessionState.generation += 1
    await flushPromises()
    await flushPromises()
    expect(wrapper.find('[data-testid="owner-resolution-error"]').exists()).toBe(true)
    expect(api.calls.evalScope).toHaveLength(1)

    catalogFails = false
    await wrapper.find('[data-testid="retry-owner-resolution"]').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(wrapper.find('[data-testid="owner-resolution-error"]').exists()).toBe(false)
    expect(api.calls.evalScope).toHaveLength(2)
    expect(api.calls.evalScope[1].viewer_space_path).toBe('/z-research')
  })

  it('uses verified wiki owner when catalog fails instead of guessing footprints (QC-010)', async () => {
    const api = new FakeGraphApi({
      preview: () => {
        const p = basePreview()
        p.nodes = p.nodes.map((node) =>
          node.entity_id === ROOT_ID ? { ...node, visible_spaces: ['/a-index'] } : node,
        )
        p.visible_footprints = [{ space_path: '/a-index', hoisted: false }]
        return Promise.resolve(p)
      },
      getCatalog: () => Promise.reject(new Error('catalog down')),
      getWiki: () =>
        Promise.resolve({
          entity_id: ROOT_ID,
          owner_space_path: '/z-research',
          version: 1,
          content_markdown: '',
          headings: [],
          has_redacted_content: false,
          has_user_draft: false,
          entities: { [ROOT_ID]: { name: '研究档案' } },
          claims: {},
          links: {},
          observations: {},
        } as unknown as WikiReadResp),
    })
    await mountGraph(api)
    expect(api.calls.evalScope).toHaveLength(1)
    expect(api.calls.evalScope[0].viewer_space_path).toBe('/z-research')
  })

  it('uses sorted readable footprints only for a confirmed unregistered root (QC-010)', async () => {
    const api = new FakeGraphApi({
      preview: () => {
        const p = basePreview()
        p.nodes = p.nodes.map((node) =>
          node.entity_id === ROOT_ID ? { ...node, visible_spaces: ['/z-second', '/a-first'] } : node,
        )
        p.visible_footprints = [{ space_path: '/m-middle', hoisted: false }]
        return Promise.resolve(p)
      },
      getCatalog: () =>
        Promise.resolve({ catalog: { entity_registry: {} } } as unknown as CatalogResp),
    })
    await mountGraph(api)
    expect(api.calls.evalScope).toHaveLength(1)
    expect(api.calls.evalScope[0].viewer_space_path).toBe('/a-first')
  })

  it('clears stale eval results and COMPLETE status when a hop change fails (QC-009)', async () => {
    const fact = {
      fact_key: 'fact-1',
      predicate: 'partners',
      args: [ROOT_ID, 'org:lab'],
      status: 'SUPPORTED',
      proof_count: 1,
    }
    let evalCalls = 0
    const api = new FakeGraphApi({
      evalScope: () => {
        evalCalls += 1
        if (evalCalls === 1) {
          return Promise.resolve({
            ...completeEval(),
            manifest: makeManifest({ expand_hops: 3 }),
            snapshot: { as_of_seq: 9, facts: {}, ordered_facts: [fact] },
          } as unknown as EvalResponse)
        }
        return Promise.reject(new ApiError(409, 'SNAPSHOT_CONFLICT', 'conflict'))
      },
    })
    const { wrapper } = await mountGraph(api)
    expect(wrapper.find('[data-testid="eval-result-status"]').text()).toBe('COMPLETE')
    expect(wrapper.find('[data-testid="eval-result-fact"]').text()).toContain('partners')

    await wrapper.find('[data-testid="hops-select"]').setValue('1')
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-result-status"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="eval-result-facts"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="eval-result-fact"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="conflict-banner"]').exists()).toBe(true)
  })

  it('shows a missing-snapshot notice rather than an empty fact list for budget results without snapshot (QC-009)', async () => {
    const api = new FakeGraphApi({
      evalScope: () =>
        Promise.resolve({
          ...completeEval(),
          status: 'INCOMPLETE_BUDGET_EXCEEDED',
          publishable: false,
          manifest: makeManifest({
            coverage_status: 'INCOMPLETE_BUDGET_EXCEEDED',
            complete: false,
            truncated_by: 'max_facts_read',
          }),
          usage: {
            ...completeEval().usage,
            truncated: true,
            truncation_reason: '超出预算',
          },
          snapshot: undefined,
        } as unknown as EvalResponse),
    })
    const { wrapper } = await mountGraph(api)
    expect(wrapper.find('[data-testid="budget-exceeded-banner"]').text()).toContain(
      '画布为独立的探索预览',
    )
    expect(wrapper.find('[data-testid="eval-result-missing-snapshot"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="eval-result-empty"]').exists()).toBe(false)
  })

  it('does not inherit truncated usage for a validated delegated replay snapshot (QC-009)', async () => {
    const fact = {
      fact_key: 'fact-1',
      predicate: 'partners',
      args: [ROOT_ID, 'org:lab'],
      status: 'SUPPORTED',
      proof_count: 1,
    }
    const api = new FakeGraphApi({
      evalScope: () =>
        Promise.resolve({
          ...statusEval('DELEGATED_TO_NIB', 'task-99'),
          usage: {
            ...completeEval().usage,
            truncated: true,
            truncation_reason: '超出预算',
          },
          snapshot: undefined,
        } as unknown as EvalResponse),
      revalidate: () => Promise.resolve({ verdict: 'VALID', valid: true }),
    })
    const { wrapper } = await mountGraph(api, {
      delegationCompletions: {
        'task-99': {
          ...delegatedCompletion(),
          snapshot: { as_of_seq: 11, facts: {}, ordered_facts: [fact] },
        } as unknown as AsyncEvalResult,
      },
    })
    expect(wrapper.find('[data-testid="eval-result-truncated"]').exists()).toBe(true)

    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 7, { target_id: 'task-99' }))
    await flushPromises()
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-result-status"]').text()).toBe('COMPLETE')
    expect(wrapper.find('[data-testid="eval-result-fact"]').text()).toContain('partners')
    expect(wrapper.find('[data-testid="eval-result-replay-usage"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="eval-result-truncated"]').exists()).toBe(false)
  })

  it('shows the opposite endpoint and direction for incoming incident relations in the inspector (QC-016)', async () => {
    const api = new FakeGraphApi({
      preview: () => {
        const p = basePreview()
        p.edges = [
          {
            space_path: SPACE,
            from_entity: 'org:other',
            to_entity: ROOT_ID,
            predicate: 'mentions',
            link_id: 'lnk-in',
            link_version: 1,
            link_status: 'ACTIVE',
            epistemic_status: 'SUPPORTED',
          },
        ]
        p.standalone_claims = []
        p.observations = []
        return Promise.resolve(p)
      },
    })
    const { wrapper } = await mountGraph(api)
    const rows = wrapper.findAll('[data-testid="inspector-entity-relation"]')
    expect(rows).toHaveLength(1)
    expect(rows[0].text()).toContain('← org:other')
    expect(rows[0].text()).not.toContain(`← ${ROOT_ID}`)
  })


  it('disables and guards Reset from review start through delayed authoritative reconciliation (QC-007)', async () => {
    const reconcile = deferred<GraphPreviewResp>()
    let previewCalls = 0
    const withLink = (status: string, side: string | undefined, version: number) => {
      const p = basePreview()
      p.edges = p.edges.map((edge) =>
        edge.link_id === 'lnk-1'
          ? {
              ...edge,
              link_status: status,
              pending_side: side,
              link_version: version,
            }
          : edge,
      )
      return p
    }
    const api = new FakeGraphApi({
      preview: () => {
        previewCalls += 1
        if (previewCalls === 1) return Promise.resolve(withLink('PENDING_SOURCE', 'SOURCE', 4))
        return reconcile.promise
      },
      reviewLink: () => Promise.resolve({}),
    })
    const { wrapper } = await mountGraph(api)
    await wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    expect(wrapper.find('[data-testid="inspector-link-status"]').text()).toBe('待源目录确认')
    expect(wrapper.find('[data-testid="reset-layout"]').attributes('disabled')).toBeUndefined()
    await wrapper.find('[data-testid="review-comment"]').setValue('同意')
    await wrapper.find('[data-testid="approve-link"]').trigger('click')
    await flushPromises()

    expect(api.calls.reviewLink).toHaveLength(1)
    // Review committed, authoritative preview still pending.
    expect(wrapper.find('[data-testid="reset-layout"]').attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="reset-layout"]').trigger('click')
    expect(wrapper.find('[data-testid="inspector-link-status"]').text()).toBe('待源目录确认')

    reconcile.resolve(withLink('PENDING_TARGET', 'TARGET', 5))
    await flushPromises()
    await flushPromises()
    expect(wrapper.find('[data-testid="reset-layout"]').attributes('disabled')).toBeUndefined()
    expect(wrapper.find('[data-testid="inspector-link-status"]').text()).toBe('待目标目录确认')
  })

  it('clears busy and fences late review completion when navigating from /graph/A to /graph/B (QC-008)', async () => {
    const pendingReview = deferred<unknown>()
    const namedPreview = (entityId: string) => {
      const p = basePreview({ root_entity_id: entityId })
      p.nodes = p.nodes.map((node) =>
        node.entity_id === ROOT_ID ? { ...node, entity_id: entityId } : node,
      )
      p.edges = p.edges.map((edge) =>
        edge.from_entity === ROOT_ID ? { ...edge, from_entity: entityId } : edge,
      )
      return p
    }
    const api = new FakeGraphApi({
      preview: (req) => Promise.resolve(namedPreview(req.entity_id)),
      reviewLink: () => pendingReview.promise,
    })
    const { wrapper, router } = await mountGraph(api, {
      path: `/graph/${encodeURIComponent('ent:a')}`,
    })
    await wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    await wrapper.find('[data-testid="review-comment"]').setValue('A 审查')
    await wrapper.find('[data-testid="approve-link"]').trigger('click')
    expect(api.calls.reviewLink).toHaveLength(1)

    await router.push(`/graph/${encodeURIComponent('ent:b')}`)
    await flushPromises()
    await flushPromises()
    expect(api.calls.preview).toHaveLength(2)
    expect(api.calls.preview[1].entity_id).toBe('ent:b')
    expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(true)

    pendingReview.resolve({})
    await flushPromises()
    await flushPromises()
    expect(api.calls.preview).toHaveLength(2)

    await wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    await wrapper.find('[data-testid="review-comment"]').setValue('B 审查')
    expect(wrapper.find('[data-testid="approve-link"]').attributes('disabled')).toBeUndefined()
    await wrapper.find('[data-testid="approve-link"]').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(api.calls.reviewLink).toHaveLength(2)
    expect(api.calls.preview).toHaveLength(3)
    expect(api.calls.preview[2].entity_id).toBe('ent:b')
  })

  it.each([403, 404])(
    'clears denied canvas and inspector when post-mutation preview returns %i (QC-008)',
    async (status) => {
      let previewCalls = 0
      const api = new FakeGraphApi({
        preview: () => {
          previewCalls += 1
          if (previewCalls === 1) return Promise.resolve(basePreview())
          return Promise.reject(new ApiError(status, 'FORBIDDEN', 'denied'))
        },
        reviewLink: () => Promise.resolve({}),
      })
      const { wrapper } = await mountGraph(api)
      await wrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
      await wrapper.find('[data-testid="review-comment"]').setValue('同意')
      await wrapper.find('[data-testid="approve-link"]').trigger('click')
      await flushPromises()
      await flushPromises()
      expect(wrapper.find('[data-testid="graph-canvas"]').exists()).toBe(false)
      expect(wrapper.find('[data-testid="inspector-link-status"]').exists()).toBe(false)
      expect(wrapper.find('[data-testid="graph-inspector"]').text()).toContain('未选中图元')
      expect(wrapper.find('[data-testid="graph-stale-banner"]').exists()).toBe(false)
      expect(wrapper.find('[data-testid="graph-error"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="graph-error"]').text()).toContain('无权')
    },
  )

  it('uses ordinal footprint order for an unregistered root so /team-a wins over /team_a (QC-010)', async () => {
    const api = new FakeGraphApi({
      preview: () => {
        const p = basePreview()
        p.nodes = p.nodes.map((node) =>
          node.entity_id === ROOT_ID
            ? { ...node, visible_spaces: ['/team_a', '/team-a'] }
            : node,
        )
        p.visible_footprints = [
          { space_path: '/team-a', hoisted: false },
          { space_path: '/team_a', hoisted: false },
        ]
        return Promise.resolve(p)
      },
      getCatalog: () =>
        Promise.resolve({ catalog: { entity_registry: {} } } as unknown as CatalogResp),
    })
    await mountGraph(api)
    expect(api.calls.evalScope).toHaveLength(1)
    expect(api.calls.evalScope[0].viewer_space_path).toBe('/team-a')
  })

  it('ignores a late expansion reply after Reset layout and allows a new expansion (QC-018)', async () => {
    const pending = deferred<GraphPreviewResp>()
    let expansionCalls = 0
    const api = new FakeGraphApi({
      preview: (req) => {
        if (req.entity_id === 'org:lab') {
          expansionCalls += 1
          if (expansionCalls === 1) return pending.promise
          return Promise.resolve(expansionPreview('org:lab'))
        }
        return Promise.resolve(basePreview())
      },
    })
    const { wrapper } = await mountGraph(api)
    const toggle = wrapper.find('[data-testid="graph-toggle-org:lab"]')
    expect(toggle.attributes('data-action')).toBe('expand')
    await toggle.trigger('click')
    const reset = wrapper.find('[data-testid="reset-layout"]')
    expect(reset.attributes('disabled')).toBeUndefined()
    await reset.trigger('click')
    pending.resolve(expansionPreview('org:lab'))
    await flushPromises()
    await flushPromises()
    expect(wrapper.find('[data-testid="graph-node-ent:new"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="graph-node-edge:lnk-new"]').exists()).toBe(false)
    const resetToggle = wrapper.find('[data-testid="graph-toggle-org:lab"]')
    expect(resetToggle.attributes('data-action')).toBe('expand')
    expect(resetToggle.text()).toContain('+')
    await resetToggle.trigger('click')
    await flushPromises()
    expect(expansionCalls).toBe(2)
    expect(wrapper.find('[data-testid="graph-node-ent:new"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-node-edge:lnk-new"]').exists()).toBe(true)
  })

  it('renders full space graph when selecting a directory and live-syncs mutations in that space', async () => {
    vi.useFakeTimers()
    try {
      let spaceCalls = 0
      const api = new FakeGraphApi()
      const spacePreviewV1: GraphPreviewResp = {
        root_entity_id: 'person:megan',
        nodes: [
          { entity_id: 'person:megan', label: 'Dr. Megan Tillman', visible_spaces: ['/poi/s1e04'], total_degree: 1 },
          { entity_id: 'person:benton', label: 'Andrew Benton', visible_spaces: ['/poi/s1e04'], total_degree: 1 },
        ],
        edges: [
          {
            space_path: '/poi/s1e04',
            from_entity: 'person:megan',
            to_entity: 'person:benton',
            predicate: 'plans_revenge_on',
            link_status: 'ACTIVE',
            epistemic_status: 'SUPPORTED',
          },
        ],
        standalone_claims: [],
        observations: [],
      }
      const spacePreviewV2: GraphPreviewResp = {
        ...spacePreviewV1,
        nodes: [
          ...spacePreviewV1.nodes,
          { entity_id: 'person:reese', label: 'John Reese', visible_spaces: ['/poi/s1e04'], total_degree: 1 },
        ],
        edges: [
          ...spacePreviewV1.edges,
          {
            space_path: '/poi/s1e04',
            from_entity: 'person:reese',
            to_entity: 'person:megan',
            predicate: 'intervened_to_stop',
            link_status: 'ACTIVE',
            epistemic_status: 'SUPPORTED',
          },
        ],
      }
      api.previewSpace = vi.fn(async () => {
        spaceCalls += 1
        return spaceCalls === 1 ? spacePreviewV1 : spacePreviewV2
      })

      const router = createEryaRouter(createMemoryHistory())
      await router.push({ name: 'graph', query: { space: '/poi/s1e04' } })
      await router.isReady()

      const wrapper = mount(KnowledgeGraphView, {
        props: { api },
        global: { plugins: [router] },
        attachTo: document.body,
      })
      mounted.push(wrapper)
      await flushPromises()
      await flushPromises()

      expect(spaceCalls).toBe(1)
      expect(wrapper.find('[data-testid="space-graph-scope-label"]').text()).toContain('/poi/s1e04')
      expect(wrapper.find('[data-testid="graph-node-person:megan"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="graph-node-person:benton"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="graph-node-person:reese"]').exists()).toBe(false)

      // Live broadcast in /poi/s1e04 triggers silent space re-sync
      applyStreamFrame({
        kind: 'event',
        journal_epoch: 1,
        next_cursor: 101,
        record: {
          cursor: 101,
          journal_epoch: 1,
          event: {
            type: 'erya.space.mutation_committed',
            space_path: '/poi/s1e04',
            summary: 'add John Reese intervention',
          },
        },
      })
      vi.advanceTimersByTime(250)
      await flushPromises()
      await flushPromises()

      expect(spaceCalls).toBe(2)
      expect(wrapper.find('[data-testid="graph-node-person:reese"]').exists()).toBe(true)
    } finally {
      vi.useRealTimers()
    }
  })

})
