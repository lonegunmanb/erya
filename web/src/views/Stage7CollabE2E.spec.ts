import { nextTick } from 'vue'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  ERR_CODE_HISTORY_PRUNED,
  recoverFromHistoryPruned,
  type DraftCollabApi,
  type DraftCollabResp,
  type DraftIdempotencyReceipt,
} from '../api/draftCollab'
import type { CreatedObjectResult, CreateObjectApi, CreateObjectPayload } from '../api/stage7'
import CreateObjectModal from '../components/common/CreateObjectModal.vue'
import GraphCanvas, { type GraphNodeStage7Meta } from '../components/graph/GraphCanvas.vue'
import type { GraphPreviewResp } from '../components/graph/graphApi'
import { buildInitialLayout } from '../components/graph/layoutEngine'
import CodeMirrorDraftEditor from '../components/wiki/CodeMirrorDraftEditor.vue'
import ProcessStateMachineSvg, {
  deriveStateMachineFromMarkdown,
} from '../components/wiki/ProcessStateMachineSvg.vue'

if (typeof Range !== 'undefined' && typeof Range.prototype.getClientRects !== 'function') {
  Range.prototype.getClientRects = () =>
    ({
      length: 0,
      item: () => null,
      [Symbol.iterator]: function* () {},
    }) as unknown as DOMRectList
}

const mounted: VueWrapper[] = []

afterEach(() => {
  while (mounted.length > 0) {
    mounted.pop()?.unmount()
  }
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

const PROCESS_MARKDOWN = [
  '# 商铺签约流程',
  '[[process_meta:process_def:leasing|商铺签约]]',
  '[[state:pending*initial|待带看]]',
  '[[state:viewed*terminal|已带看]]',
  '[[transition:view(pending->viewed)@on:type:Viewing#guard:eligible_viewing|完成带看]]',
  '```markdown',
  '[[state:fenced_example|围栏内纯文本示例]]',
  '```',
].join('\n')

function makeDraftApiMock(baseDraft: DraftCollabResp, receipt: DraftIdempotencyReceipt): DraftCollabApi {
  return {
    getDraftByEntity: vi.fn(async () => baseDraft),
    getDraftById: vi.fn(async () => baseDraft),
    putDraftCAS: vi.fn(async (_t, req) => ({ ...baseDraft, draft_rev: baseDraft.draft_rev + 1, content_markdown: req.content_markdown })),
    deleteDraftCAS: vi.fn(async () => undefined),
    submitDelta: vi.fn(async () => ({ ...baseDraft, draft_rev: baseDraft.draft_rev + 1 })),
    listDeltas: vi.fn(async () => ({ draft_id: baseDraft.draft_id, current_rev: baseDraft.draft_rev, deltas: [] })),
    getReceipt: vi.fn(async () => receipt),
    publishDraft: vi.fn(async () => ({})),
    connectDraftSocket: vi.fn(() => ({ url: 'ws://localhost/api/v1/ws', close: vi.fn(), send: vi.fn() })),
  }
}

describe('Stage 7 Full-Stack WebUI E2E (Slice 085)', () => {
  it('new-01: renders read-only ProcessStateMachineSvg, emits selection awareness, and has zero Agent buttons', async () => {
    const ir = deriveStateMachineFromMarkdown(PROCESS_MARKDOWN)
    expect(ir.nodes.map((n) => n.id)).toEqual(expect.arrayContaining(['pending', 'viewed']))
    expect(ir.nodes.map((n) => n.id)).not.toContain('fenced_example')
    expect(ir.edges.map((e) => e.id)).toContain('view')

    const wrapper = mount(ProcessStateMachineSvg, {
      props: {
        stateMachine: ir,
        markdown: PROCESS_MARKDOWN,
      },
      attachTo: document.body,
    })
    mounted.push(wrapper)
    await flushPromises()

    // SVG renders states & transitions without any embedded Agent chat/buttons.
    expect(wrapper.find('svg').exists()).toBe(true)
    expect(wrapper.text()).toContain('待带看')
    expect(wrapper.text()).toContain('已带看')
    expect(wrapper.text()).not.toMatch(/Ask Agent|AI 助手|发送给 Agent/i)

    // Clicking a transition edge emits select-edge for transient Awareness forwarding.
    const edgeEl = wrapper.find('[data-edge-id="view"], [data-testid="fsm-edge-view"]')
    if (edgeEl.exists()) {
      await edgeEl.trigger('click')
      await nextTick()
      expect((wrapper.emitted('select-edge') ?? []).length).toBeGreaterThan(0)
    }
  })

  it('new-01: CodeMirrorDraftEditor renders live preview primitive capsules, exempts code fences, and toggles raw mode', async () => {
    const baseDraft: DraftCollabResp = {
      draft_id: 'drf_s7_cm6',
      draft_rev: 1,
      owner_user_id: 'user:alice',
      entity_id: 'process_def:leasing',
      content_markdown: PROCESS_MARKDOWN,
      summary: 'leasing draft',
      updated_at: '2026-12-26T12:00:00Z',
      diagnostics: [],
      publishable: true,
      outline: [],
    }
    const receipt: DraftIdempotencyReceipt = {
      draft_id: baseDraft.draft_id,
      operation_id: 'op-1',
      request_hash: 'sha256:req1',
      result_rev: 2,
      response_json: '{}',
      created_at: '2026-12-26T12:00:01Z',
      expires_at: '2026-12-27T12:00:01Z',
    }
    const fakeApi = makeDraftApiMock(baseDraft, receipt)

    const wrapper = mount(CodeMirrorDraftEditor, {
      props: {
        entityId: 'process_def:leasing',
        modelValue: PROCESS_MARKDOWN,
        draftApi: fakeApi,
        draftId: baseDraft.draft_id,
        draftRev: baseDraft.draft_rev,
      },
      attachTo: document.body,
    })
    mounted.push(wrapper)
    await flushPromises()
    await nextTick()

    expect(wrapper.find('.cm-editor').exists()).toBe(true)

    // Preview (default rendered) mode: real primitives render as interactive capsules,
    // while the fenced code block remains literal source text with zero capsule rendering.
    const stateCapsules = wrapper.findAll('[data-erya-capsule="true"][data-capsule-kind="state"]')
    expect(stateCapsules.map((c) => c.attributes('data-capsule-id'))).toEqual(['pending', 'viewed'])
    expect(wrapper.find('[data-erya-capsule="true"][data-capsule-kind="transition"][data-capsule-id="view"]').exists()).toBe(true)
    expect(wrapper.find('[data-erya-capsule="true"][data-capsule-id="fenced_example"]').exists()).toBe(false)
    expect(wrapper.find('.cm-content').text()).toContain('[[state:fenced_example|围栏内纯文本示例]]')

    // Click real cm6-view-mode-toggle -> switches to raw source mode (zero capsules, literal syntax visible).
    const rawToggle = wrapper.find('[data-testid="cm6-view-mode-toggle"]')
    expect(rawToggle.exists()).toBe(true)
    expect(rawToggle.attributes('aria-pressed')).toBe('false')
    await rawToggle.trigger('click')
    await flushPromises()
    await nextTick()

    expect(rawToggle.attributes('aria-pressed')).toBe('true')
    expect(wrapper.findAll('[data-erya-capsule="true"]')).toHaveLength(0)
    expect(wrapper.find('.cm-content').text()).toContain('[[state:pending*initial|待带看]]')
    expect(wrapper.find('.cm-content').text()).toContain('[[state:fenced_example|围栏内纯文本示例]]')

    // Click toggle again -> restores live preview mode with capsules and code-fence exemption intact.
    await rawToggle.trigger('click')
    await flushPromises()
    await nextTick()

    expect(rawToggle.attributes('aria-pressed')).toBe('false')
    expect(wrapper.findAll('[data-erya-capsule="true"][data-capsule-kind="state"]').map((c) => c.attributes('data-capsule-id'))).toEqual(['pending', 'viewed'])
    expect(wrapper.find('[data-erya-capsule="true"][data-capsule-kind="transition"][data-capsule-id="view"]').exists()).toBe(true)
    expect(wrapper.find('[data-erya-capsule="true"][data-capsule-id="fenced_example"]').exists()).toBe(false)
    expect(wrapper.find('.cm-content').text()).toContain('[[state:fenced_example|围栏内纯文本示例]]')
  })

  it('new-03: GraphCanvas renders all 5 ObjectKind glyphs with straight edges', async () => {
    const preview: GraphPreviewResp = {
      root_entity_id: 'entity:acme',
      nodes: [
        { entity_id: 'entity:acme', label: 'Acme Corp', visible_spaces: ['/sales'], visibility: 'PUBLIC', total_degree: 4 },
        { entity_id: 'event:visit-301', label: '带看 301', visible_spaces: ['/sales'], visibility: 'INTERNAL', total_degree: 2 },
        { entity_id: 'type:customer', label: '客户类型', visible_spaces: ['/sales'], visibility: 'PUBLIC', total_degree: 10 },
        { entity_id: 'pdef:lease', label: '签约流程', visible_spaces: ['/sales'], visibility: 'PUBLIC', total_degree: 2 },
        { entity_id: 'pinst:lease-01', label: '301签约实例', visible_spaces: ['/sales'], visibility: 'INTERNAL', total_degree: 2 },
      ],
      edges: [
        { space_path: '/sales', from_entity: 'entity:acme', to_entity: 'event:visit-301', predicate: 'attended', link_id: 'l1', link_status: 'ACTIVE' },
        { space_path: '/sales', from_entity: 'entity:acme', to_entity: 'type:customer', predicate: 'instance_of', link_id: 'l2', link_status: 'ACTIVE' },
        { space_path: '/sales', from_entity: 'event:visit-301', to_entity: 'pinst:lease-01', predicate: 'part_of', link_id: 'l3', link_status: 'ACTIVE' },
        { space_path: '/sales', from_entity: 'pinst:lease-01', to_entity: 'pdef:lease', predicate: 'process_bind', link_id: 'l4', link_status: 'ACTIVE' },
      ],
    }
    const stage7Meta: Record<string, GraphNodeStage7Meta> = {
      'entity:acme': { objectKind: 'entity' },
      'event:visit-301': { objectKind: 'event' },
      'type:customer': { objectKind: 'type' },
      'pdef:lease': { objectKind: 'process_definition' },
      'pinst:lease-01': { objectKind: 'process_instance' },
    }
    const layout = buildInitialLayout(preview)
    const wrapper = mount(GraphCanvas, {
      props: {
        layout,
        selectedEntityId: 'entity:acme',
        nodeMetaById: stage7Meta,
      },
      attachTo: document.body,
    })
    mounted.push(wrapper)
    await nextTick()

    for (const id of Object.keys(stage7Meta)) {
      expect(wrapper.find(`[data-node-id="${id}"]`).exists()).toBe(true)
    }
    expect(wrapper.find('[data-testid="graph-shape-hexagon"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-event-bolt"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-shape-uml"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-shape-pdef"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="graph-shape-pinst"]').exists()).toBe(true)
    expect(wrapper.findAll('[data-testid="graph-edge"]').length).toBeGreaterThanOrEqual(4)
  })

  it('+ 新建词条 modal switches all 5 ObjectKinds, previews canonical/display URI, and submits strict_no_auto_spawn', async () => {
    const submitted: CreateObjectPayload[] = []
    const mockApi: CreateObjectApi = {
      async createObject(payload): Promise<CreatedObjectResult> {
        submitted.push(payload)
        return {
          entity_id: payload.entity_id,
          draft_id: 'drf_created_01',
          draft_rev: 1,
          object_kind: payload.object_kind,
          space_path: payload.space_path,
          canonical_uri: payload.canonical_uri,
          display_uri: payload.display_uri,
          strict_no_auto_spawn: payload.strict_no_auto_spawn,
        }
      },
    }
    const fixedObjId = 'obj:01j9x7k2m8p4q5r6s7t8v9w0xy'
    const wrapper = mount(CreateObjectModal, {
      props: {
        open: true,
        workspaceId: 'ws_01',
        previewEntityId: fixedObjId,
        api: mockApi,
      },
      attachTo: document.body,
    })
    mounted.push(wrapper)

    for (const kind of ['entity', 'event', 'type', 'process_definition', 'process_instance'] as const) {
      await wrapper.find(`[data-testid="kind-card-${kind}"]`).trigger('click')
      expect(wrapper.find(`[data-testid="kind-panel-${kind}"]`).exists()).toBe(true)
    }
    await wrapper.find('[data-testid="kind-card-event"]').trigger('click')
    await wrapper.find('[data-testid="create-object-name"]').setValue('12-24 商铺带看')
    await wrapper.find('[data-testid="strict-no-auto-spawn-toggle"]').trigger('click')
    await nextTick()

    expect(wrapper.find('[data-testid="create-object-canonical-uri"]').text()).toContain(
      `erya://ws_01/objects/${fixedObjId}`,
    )
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(submitted).toHaveLength(1)
    expect(submitted[0].object_kind).toBe('event')
    expect(submitted[0].strict_no_auto_spawn).toBe(true)
  })

  it('410 HISTORY_PRUNED recovery checks idempotency receipt first and avoids duplicate replay (CE-18)', async () => {
    const serverSnapshot: DraftCollabResp = {
      draft_id: 'drf_s7_410',
      draft_rev: 8,
      owner_user_id: 'user:alice',
      entity_id: 'process_def:leasing',
      content_markdown: '# Leasing\nline from lost-ack op\nremote edit',
      summary: 'authoritative v8',
      updated_at: '2026-12-26T12:10:00Z',
      diagnostics: [],
      publishable: true,
      outline: [],
    }
    const receipt: DraftIdempotencyReceipt = {
      draft_id: 'drf_s7_410',
      operation_id: 'op-lost-ack-410',
      request_hash: 'sha256:lost-ack',
      result_rev: 2,
      response_json: '{}',
      created_at: '2026-12-26T12:01:00Z',
      expires_at: '2026-12-27T12:01:00Z',
    }
    const fakeApi = makeDraftApiMock(serverSnapshot, receipt)
    fakeApi.listDeltas = vi.fn(async () => {
      throw Object.assign(new Error(ERR_CODE_HISTORY_PRUNED), { status: 410, code: ERR_CODE_HISTORY_PRUNED })
    })

    const recovered = await recoverFromHistoryPruned({
      api: fakeApi,
      draftId: 'drf_s7_410',
      baseMarkdown: '# Leasing\n',
      localMarkdown: '# Leasing\nline from lost-ack op\n',
      pendingOperationIds: ['op-lost-ack-410'],
      hasUnsentLocalEdits: false,
    })

    expect(fakeApi.getReceipt).toHaveBeenCalledWith('drf_s7_410', 'op-lost-ack-410', { signal: undefined })
    expect(recovered.kind).toBe('receipt_confirmed')
    if (recovered.kind === 'receipt_confirmed') {
      const occurrences = recovered.authoritativeMarkdown.split('line from lost-ack op').length - 1
      expect(occurrences).toBe(1)
      expect(recovered.authoritativeRev).toBe(8)
    }
  })
})
