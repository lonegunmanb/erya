import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/client'
import { resetSessionState } from '../api/session'
import type {
  AsyncEvalResult,
  EvalResponse,
  RevalidateResponse,
  ScopeRequest,
  SnapshotManifest,
} from '../api/wiki'
import type {
  GraphApi,
  GraphPreviewReq,
  GraphPreviewResp,
  ReviewLinkReq,
} from '../components/graph/graphApi'
import {
  buildInitialLayout,
  collapseNode,
  countEdgeCrossings,
  dragNode,
  expandNode,
  polygonSides,
} from '../components/graph/layoutEngine'
import { createEryaRouter } from '../router'
import { applyStreamFrame, resetTelemetryState } from '../stores/telemetry'
import KnowledgeGraphView from './KnowledgeGraphView.vue'

const ROOT_ID = 'ent:page'
const SPACE = '/org/wiki'
const FORBIDDEN_UI_TOKENS = [
  'PeerLink',
  'OpaqueStub',
  'PermGovern',
  'UNION_EVAL',
  'WITHDRAWN',
  'VaultFence',
  '自由移动',
  '移动实体',
]

function basePreview(overrides: Partial<GraphPreviewResp> = {}): GraphPreviewResp {
  return {
    root_entity_id: ROOT_ID,
    nodes: [
      {
        entity_id: ROOT_ID,
        label: '示例条目',
        visibility: 'PUBLIC',
        visible_spaces: [SPACE],
        total_degree: 2,
      },
      {
        entity_id: 'org:lab',
        label: '前沿实验室',
        visibility: 'INTERNAL',
        visible_spaces: ['/org/lab'],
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
    standalone_claims: [],
    observations: [],
    visible_footprints: [{ space_path: SPACE, hoisted: false }],
    ...overrides,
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
    input_digest: 'sha256:adversarial',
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
      rows_read: 1,
      payload_bytes: 64,
      entities_visited: 1,
      facts_loaded: 0,
      edges_read: 0,
      truncated: false,
    },
    snapshot: { as_of_seq: 1, facts: {}, ordered_facts: [] },
    cost_metrics: { rows_read: 1, payload_bytes: 64, actor_wait_ms: 0, total_elapsed_ms: 1 },
  }
}

function delegatedEval(taskId = 'task-77'): EvalResponse {
  return {
    ...completeEval(),
    status: 'DELEGATED_TO_NIB',
    publishable: false,
    manifest: makeManifest({ coverage_status: 'DELEGATED_TO_NIB', complete: false }),
    delegation_task_id: taskId,
  }
}

function delegatedCompletion(): AsyncEvalResult {
  return {
    prior_manifest: makeManifest({ coverage_status: 'DELEGATED_TO_NIB', complete: false }),
    replay_manifest: makeManifest({ budget: { max_hops: 3, max_facts_read: 5000 } }),
    referenced_entity_ids: [ROOT_ID],
    snapshot: { as_of_seq: 2, facts: {}, ordered_facts: [] },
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

interface Handlers {
  preview?: (req: GraphPreviewReq, signal?: AbortSignal) => Promise<GraphPreviewResp>
  reviewLink?: (linkId: string, req: ReviewLinkReq) => Promise<unknown>
  revokeLink?: (linkId: string, reason: string) => Promise<void>
  evalScope?: (req: ScopeRequest, signal?: AbortSignal) => Promise<EvalResponse>
  revalidate?: (current: ScopeRequest, result: AsyncEvalResult) => Promise<RevalidateResponse>
  resolveDelegationCompletion?: (taskId: string) => Promise<AsyncEvalResult | null> | AsyncEvalResult | null
}

function makeApi(handlers: Handlers = {}) {
  const calls = {
    preview: [] as GraphPreviewReq[],
    reviewLink: [] as Array<{ linkId: string; req: ReviewLinkReq }>,
    revokeLink: [] as Array<{ linkId: string; reason: string }>,
    evalScope: [] as ScopeRequest[],
    revalidate: [] as Array<{ current: ScopeRequest; result: AsyncEvalResult }>,
    resolveDelegation: [] as string[],
  }
  const api: GraphApi = {
    preview(req, options = {}) {
      calls.preview.push({ ...req })
      return handlers.preview
        ? handlers.preview(req, options.signal)
        : Promise.resolve(basePreview())
    },
    reviewLink(linkId, req) {
      calls.reviewLink.push({ linkId, req: { ...req } })
      return handlers.reviewLink ? handlers.reviewLink(linkId, req) : Promise.resolve({})
    },
    revokeLink(linkId, reason) {
      calls.revokeLink.push({ linkId, reason })
      return handlers.revokeLink ? handlers.revokeLink(linkId, reason) : Promise.resolve()
    },
    evalScope(req, options = {}) {
      calls.evalScope.push(JSON.parse(JSON.stringify(req)) as ScopeRequest)
      return handlers.evalScope
        ? handlers.evalScope(req, options.signal)
        : Promise.resolve(completeEval())
    },
    revalidate(current, result, _options = {}) {
      calls.revalidate.push({ current, result })
      return handlers.revalidate
        ? handlers.revalidate(current, result)
        : Promise.resolve({ verdict: 'VALID', valid: true })
    },
    getBlobMeta() {
      return Promise.reject(new Error('not used'))
    },
    ...(handlers.resolveDelegationCompletion
      ? {
          async resolveDelegationCompletion(taskId: string) {
            calls.resolveDelegation.push(taskId)
            return await handlers.resolveDelegationCompletion!(taskId)
          },
        }
      : {}),
  }
  return { api, calls }
}

const mounted: VueWrapper[] = []

async function mountGraph(
  api: GraphApi,
  options: {
    canGovern?: boolean
    delegationCompletions?: import('../api/wiki').DelegationCompletionSource
  } = {},
) {
  const router = createEryaRouter(createMemoryHistory())
  await router.push(`/graph/${encodeURIComponent(ROOT_ID)}`)
  await router.isReady()
  const props: Record<string, unknown> = { api }
  if (options.canGovern !== undefined) props.canGovern = options.canGovern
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
  return wrapper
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

describe('KnowledgeGraph adversarial matrix', () => {
  it('hard-truncates opaque stubs with dashed hollow hexagon, no + toggle, and zero label/space/degree leak', async () => {
    const { api } = makeApi()
    const wrapper = await mountGraph(api)
    const opaque = wrapper.find('[data-testid="graph-node-opaque:lnk-secret"]')
    expect(opaque.exists()).toBe(true)
    expect(opaque.attributes('data-opaque')).toBe('true')
    expect(opaque.text()).toContain('[无权查看]')
    expect(opaque.text()).toContain('⊘')
    expect(opaque.text()).not.toContain('绝密实体名称不可泄露')
    expect(opaque.text()).not.toContain('/vault/secret')
    expect(opaque.text()).not.toContain('99')
    expect(opaque.findAll('polygon')).toHaveLength(1)
    const hex = opaque.find('[data-testid="graph-shape-hexagon"]')
    expect((hex.attributes('points') ?? '').trim().split(/\s+/)).toHaveLength(6)
    expect(hex.attributes('stroke-dasharray')).toBeTruthy()
    expect(wrapper.find('[data-testid="graph-toggle-opaque:lnk-secret"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="graph-super-degree"]').exists()).toBe(false)

    await opaque.trigger('click')
    const inspector = wrapper.find('[data-testid="graph-inspector"]')
    expect(inspector.find('[data-testid="inspector-opaque"]').exists()).toBe(true)
    expect(inspector.text()).toContain('[无权查看]')
    expect(inspector.text()).toContain('opaque:lnk-secret')
    expect(inspector.text()).not.toContain('绝密实体名称不可泄露')
    expect(inspector.text()).not.toContain('/vault/secret')
    expect(inspector.text()).not.toContain('99')
    expect(inspector.find('[data-testid="inspector-governance"]').exists()).toBe(false)
    expect(inspector.find('[data-testid="open-wiki-link"]').exists()).toBe(false)
  })

  it('keeps every SVG primitive at <= 6 sides (zero octagons) and omits banned labels/tokens', async () => {
    const preview = basePreview({
      observations: [
        {
          obs_id: 'obs-shape',
          entity_id: ROOT_ID,
          claim_id: 'lnk-1',
          title: '观测证据',
          media_category: 'DOCUMENT',
          timestamps: [],
        },
      ],
    })
    const { api } = makeApi({ preview: () => Promise.resolve(preview) })
    const wrapper = await mountGraph(api)
    expect(polygonSides('entity')).toBe(6)
    expect(polygonSides('opaque')).toBe(6)
    expect(polygonSides('claim')).toBe(4)
    expect(polygonSides('observation')).toBe(0)

    const polygons = wrapper.findAll('polygon')
    expect(polygons.length).toBeGreaterThan(5)
    for (const polygon of polygons) {
      const sides = (polygon.attributes('points') ?? '').trim().split(/\s+/).length
      expect(sides).toBeLessThanOrEqual(6)
      expect(sides).not.toBe(8)
    }
    expect(wrapper.findAll('[data-testid="graph-shape-circle"]').length).toBeGreaterThan(0)
    const renderedText = wrapper.text()
    for (const token of FORBIDDEN_UI_TOKENS) {
      expect(renderedText).not.toContain(token)
    }
  })

  it('folds and expands/collapses 100-edge super-nodes with cycles safely (no infinite loop)', () => {
    const neighborNodes = Array.from({ length: 100 }, (_, index) => ({
      entity_id: `org:n-${index}`,
      label: `邻居 ${index}`,
      visible_spaces: [SPACE],
      total_degree: 2,
    }))
    const edges = neighborNodes.map((node, index) => ({
      space_path: SPACE,
      from_entity: ROOT_ID,
      to_entity: node.entity_id,
      predicate: 'links',
      link_id: `lnk-${index}`,
      link_status: 'ACTIVE',
    }))
    edges.push(
      {
        space_path: SPACE,
        from_entity: 'org:n-0',
        to_entity: 'org:n-1',
        predicate: 'cycle',
        link_id: 'lnk-cycle-1',
        link_status: 'ACTIVE',
      },
      {
        space_path: SPACE,
        from_entity: 'org:n-1',
        to_entity: ROOT_ID,
        predicate: 'cycle',
        link_id: 'lnk-cycle-2',
        link_status: 'ACTIVE',
      },
    )
    const preview: GraphPreviewResp = {
      root_entity_id: ROOT_ID,
      nodes: [
        {
          entity_id: ROOT_ID,
          label: '超级节点',
          visible_spaces: [SPACE],
          total_degree: 100,
          folded_super_node: true,
        },
        ...neighborNodes,
      ],
      edges,
      standalone_claims: [],
      observations: [],
    }
    const state = buildInitialLayout(preview)
    expect(Object.keys(state.nodes).length).toBeGreaterThanOrEqual(101)
    expect(state.nodes[ROOT_ID].foldedSuperNode).toBe(true)
    expect(Number.isFinite(state.nodes[ROOT_ID].x)).toBe(true)
    expect(Number.isFinite(countEdgeCrossings(state))).toBe(true)

    const expanded = expandNode(state, preview, ROOT_ID)
    expect(Object.keys(expanded.nodes).length).toBeGreaterThanOrEqual(101)
    const dragged = dragNode(expanded, ROOT_ID, 120, 80, { bounds: { width: 1000, height: 700 } })
    expect(Number.isFinite(dragged.nodes[ROOT_ID].x)).toBe(true)
    const collapsed = collapseNode(dragged, ROOT_ID)
    expect(collapsed.nodes[ROOT_ID]).toBeDefined()
  })

  it('renders folded super-node double hexagon + degree badge and supports review side/version fallbacks', async () => {
    const preview = basePreview({
      nodes: [
        {
          entity_id: ROOT_ID,
          label: '超级节点',
          visible_spaces: [SPACE],
          total_degree: 100,
          folded_super_node: true,
        },
        { entity_id: 'org:lab', label: '前沿实验室', visible_spaces: ['/org/lab'], total_degree: 1 },
      ],
      edges: [
        {
          space_path: SPACE,
          from_entity: ROOT_ID,
          to_entity: 'org:lab',
          predicate: 'partners',
          link_id: 'lnk-source',
          link_status: 'PENDING_SOURCE',
        },
      ],
    })
    const { api, calls } = makeApi({ preview: () => Promise.resolve(preview) })
    const wrapper = await mountGraph(api)
    expect(wrapper.find('[data-testid="graph-shape-hexagon-inner"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-super-degree"]').text()).toBe('×100')

    await wrapper.find('[data-testid="graph-node-edge:lnk-source"]').trigger('click')
    expect(wrapper.find('[data-testid="inspector-governance"]').text()).toContain('源目录侧')
    const approve = wrapper.find('[data-testid="approve-link"]')
    expect(approve.attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="review-comment"]').setValue(' \n\t ')
    expect(approve.attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="review-comment"]').setValue('  同意源侧  ')
    await approve.trigger('click')
    await flushPromises()
    expect(calls.reviewLink).toEqual([
      {
        linkId: 'lnk-source',
        req: { side: 'SOURCE', expected_version: 0, approve: true, comment: '同意源侧' },
      },
    ])
  })

  it('escapes HTML/script labels, truncates long labels, and blocks javascript: media URLs', async () => {
    const longLabel = `<script>alert("x")</script> 很长的中文实体名称重复重复重复`
    const preview = basePreview({
      nodes: [
        {
          entity_id: ROOT_ID,
          label: longLabel,
          visible_spaces: [SPACE],
          total_degree: 1,
        },
      ],
      edges: [],
      standalone_claims: [
        {
          claim_id: 'clm-xss',
          predicate: 'note',
          entity_id: ROOT_ID,
          epistemic_status: 'SUPPORTED',
          root_obs_ids: ['obs-xss'],
          space_path: SPACE,
        },
      ],
      observations: [
        {
          obs_id: 'obs-xss',
          entity_id: ROOT_ID,
          claim_id: 'clm-xss',
          space_path: SPACE,
          title: '<img src=x onerror=alert(1)> 证据',
          external_url: 'javascript:alert(1)',
          media_category: 'LINK',
          timestamps: [],
        },
      ],
    })
    const { api } = makeApi({ preview: () => Promise.resolve(preview) })
    const wrapper = await mountGraph(api)
    expect(wrapper.element.querySelector('script')).toBeNull()
    const label = wrapper.find('[data-testid="graph-node-ent:page"] .graph-node__label')
    expect(label.text().length).toBeLessThanOrEqual(18)
    expect(label.text().endsWith('…')).toBe(true)

    await wrapper.find('[data-testid="graph-node-obs:obs-xss:claim:/org/wiki:clm-xss"]').trigger('click')
    const media = wrapper.find('[data-testid="inspector-media"]')
    expect(media.text()).toContain('外部链接不可用')
    for (const anchor of media.findAll('a')) {
      expect((anchor.attributes('href') ?? '').toLowerCase()).not.toContain('javascript:')
    }
  })

  it('maps revoke 403 safely and keeps governance hidden when canGovern=false', async () => {
    const denied = makeApi({
      revokeLink: () => Promise.reject(new ApiError(403, 'FORBIDDEN', 'secret /vault/path')),
    })
    const wrapper = await mountGraph(denied.api)
    await wrapper.find('[data-testid="graph-node-edge:lnk-secret"]').trigger('click')
    await wrapper.find('[data-testid="revoke-reason"]').setValue('   ')
    expect(wrapper.find('[data-testid="revoke-link"]').attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="revoke-reason"]').setValue('  误连  ')
    await wrapper.find('[data-testid="revoke-link"]').trigger('click')
    await flushPromises()
    expect(denied.calls.revokeLink).toEqual([{ linkId: 'lnk-secret', reason: '误连' }])
    expect(wrapper.find('[data-testid="inspector-error"]').text()).toBe('当前无权撤回该关系')
    expect(wrapper.text()).not.toContain('/vault/path')
    wrapper.unmount()

    const hidden = makeApi()
    const hiddenWrapper = await mountGraph(hidden.api, { canGovern: false })
    await hiddenWrapper.find('[data-testid="graph-node-edge:lnk-1"]').trigger('click')
    expect(hiddenWrapper.find('[data-testid="inspector-governance"]').exists()).toBe(false)
  })

  it('ignores wrong-task and non-delegation broadcasts, and warns when the completion adapter is missing', async () => {
    const wrongTask = makeApi({
      evalScope: () => Promise.resolve(delegatedEval('task-77')),
      revalidate: () => Promise.resolve({ verdict: 'VALID', valid: true }),
    })
    const wrapper = await mountGraph(wrongTask.api, {
      delegationCompletions: { 'task-77': delegatedCompletion() },
    })
    expect(wrapper.find('[data-testid="delegated-banner"]').exists()).toBe(true)

    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 1, { target_id: 'task-other' }))
    applyStreamFrame(streamFrame('erya.eval.completed', 2, { target_id: 'task-77' }))
    await flushPromises()
    expect(wrongTask.calls.revalidate).toHaveLength(0)
    expect(wrapper.find('[data-testid="delegated-banner"]').exists()).toBe(true)
    wrapper.unmount()

    const noAdapter = makeApi({
      evalScope: () => Promise.resolve(delegatedEval('task-77')),
    })
    const noAdapterWrapper = await mountGraph(noAdapter.api)
    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 3, { target_id: 'task-77' }))
    await flushPromises()
    await flushPromises()
    expect(noAdapter.calls.revalidate).toHaveLength(0)
    expect(noAdapterWrapper.find('[data-testid="revalidation-message"]').text()).toContain(
      '客户端未取回完整推演结果',
    )
    expect(noAdapterWrapper.find('[data-testid="delegated-banner"]').exists()).toBe(true)
  })

  it('retries on STALE_MUST_REEVAL and clears state on PERMISSION_DENIED', async () => {
    const stale = makeApi({
      evalScope: () => Promise.resolve(delegatedEval('task-77')),
      revalidate: () => Promise.resolve({ verdict: 'STALE_MUST_REEVAL', valid: false }),
    })
    const staleWrapper = await mountGraph(stale.api, {
      delegationCompletions: { 'task-77': delegatedCompletion() },
    })
    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 4, { target_id: 'task-77' }))
    await flushPromises()
    await flushPromises()
    expect(stale.calls.revalidate).toHaveLength(1)
    expect(stale.calls.revalidate[0].current.budget?.max_facts_read).toBe(5000)
    expect(staleWrapper.find('[data-testid="revalidation-message"]').text()).toContain(
      '推演期间数据已有更新',
    )
    await staleWrapper.find('[data-testid="revalidate-retry"]').trigger('click')
    await flushPromises()
    expect(stale.calls.evalScope).toHaveLength(2)
    expect(stale.calls.evalScope[1].budget?.max_facts_read).toBe(5000)
    staleWrapper.unmount()

    const denied = makeApi({
      evalScope: () => Promise.resolve(delegatedEval('task-77')),
      revalidate: () => Promise.resolve({ verdict: 'PERMISSION_DENIED', valid: false }),
    })
    const deniedWrapper = await mountGraph(denied.api, {
      delegationCompletions: { 'task-77': delegatedCompletion() },
    })
    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 5, { target_id: 'task-77' }))
    await flushPromises()
    await flushPromises()
    expect(denied.calls.revalidate).toHaveLength(1)
    expect(deniedWrapper.find('[data-testid="delegated-banner"]').exists()).toBe(false)
    expect(deniedWrapper.find('[data-testid="revalidation-message"]').text()).toContain(
      '权限已变更',
    )
    await deniedWrapper.find('[data-testid="revalidate-retry"]').trigger('click')
    await flushPromises()
    expect(denied.calls.evalScope).toHaveLength(2)
  })
})
