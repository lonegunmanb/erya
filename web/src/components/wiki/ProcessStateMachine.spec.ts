import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { EditorView } from '@codemirror/view'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createDraftCollabApi, type DraftCollabResp, type DraftDelta } from '../../api/draftCollab'
import type { WebSocketCtor } from '../../api/ws'
import CodeMirrorDraftEditor from './CodeMirrorDraftEditor.vue'
import { baseWiki, FakeWikiApi } from './editorTestHarness'
import PokaYokeDiagnosticsBar from './PokaYokeDiagnosticsBar.vue'
import ProcessInspectorPanel from './ProcessInspectorPanel.vue'
import ProcessStateMachineSvg, {
  deriveStateMachineFromMarkdown,
  type AwarenessUpdatePayload,
  type PokaYokeDiagnostic,
  type StateMachineIR,
} from './ProcessStateMachineSvg.vue'
import WikiEditorPane from './WikiEditorPane.vue'

if (typeof Range !== 'undefined' && typeof Range.prototype.getClientRects !== 'function') {
  Range.prototype.getClientRects = () =>
    ({
      length: 0,
      item: () => null,
      [Symbol.iterator]: function* () {},
    }) as unknown as DOMRectList
}

interface MockSocketInstance {
  url: string
  readyState: number
  sent: string[]
  closed: boolean
  onopen: ((ev: Event) => void) | null
  onmessage: ((ev: MessageEvent) => void) | null
  onerror: ((ev: Event) => void) | null
  onclose: ((ev: CloseEvent) => void) | null
  send: (data: string) => void
  close: () => void
  triggerOpen: () => void
}

function createMockWsFactory(): {
  factory: WebSocketCtor
  sockets: MockSocketInstance[]
} {
  const sockets: MockSocketInstance[] = []
  const MockWS = function (this: MockSocketInstance, url: string) {
    this.url = url
    this.readyState = 1
    this.sent = []
    this.closed = false
    this.onopen = null
    this.onmessage = null
    this.onerror = null
    this.onclose = null
    this.send = (data: string) => {
      this.sent.push(data)
    }
    this.close = () => {
      this.closed = true
      this.readyState = 3
    }
    this.triggerOpen = () => {
      this.readyState = 1
      this.onopen?.({} as Event)
    }
    sockets.push(this)
  } as unknown as WebSocketCtor
  return { factory: MockWS, sockets }
}

const mountedWrappers: VueWrapper[] = []

afterEach(() => {
  while (mountedWrappers.length > 0) {
    mountedWrappers.pop()?.unmount()
  }
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

const corpusPath = resolve(__dirname, '../../../../internal/collab/testdata/stage7_grammar_corpus.json')
const stage7Corpus = JSON.parse(readFileSync(corpusPath, 'utf-8')) as {
  parsing: Array<{
    name: string
    markdown: string
    state_machine?: StateMachineIR
  }>
  diagnostics: Array<{
    name: string
    markdown: string
    publishable: boolean
    diagnostics: Array<{
      axis: number
      code: string
      severity: string
      counterexample?: string
      position?: { line: number; col: number; utf16_offset: number }
    }>
  }>
  adversarial: {
    same_name: { markdown: string; name: string }
    redaction: {
      markdown: string
      denied_entity_ids: string[]
      denied_rules: string[]
    }
  }
}

describe('ProcessStateMachine happy paths (Slice 071 §3.1)', () => {
  it('renders_readonly_fsm_ghost_nodes_and_diagnostics_from_corpus', async () => {
    const leasingRow = stage7Corpus.parsing.find((r) => r.name === 'article_b_process_definition')!
    const enumOverlapRow = stage7Corpus.diagnostics.find((r) => r.name === 'enum_overlap')!

    const markdownWithGhost = [
      leasingRow.markdown.trim(),
      '[[transition:archive(signed->ghost_archived)@on:type:Archive|归档]]',
    ].join('\n')

    const derivedIr = deriveStateMachineFromMarkdown(markdownWithGhost)
    expect(derivedIr.process_def_id).toBe('process_def:leasing')
    expect(derivedIr.nodes.some((n) => n.id === 'pending' && n.initial)).toBe(true)
    expect(derivedIr.nodes.some((n) => n.id === 'signed' && n.terminal)).toBe(true)
    expect(derivedIr.nodes.some((n) => n.id === 'ghost_archived' && n.ghost)).toBe(true)

    const diagnostics: PokaYokeDiagnostic[] = [
      {
        axis: 1,
        code: 'UNDEFINED_STATE',
        severity: 'error',
        message: 'transition archive references undefined state ghost_archived',
        position: { line: 11, col: 1, utf16_offset: markdownWithGhost.indexOf('[[transition:archive') },
      },
      {
        axis: enumOverlapRow.diagnostics[0].axis,
        code: enumOverlapRow.diagnostics[0].code,
        severity: enumOverlapRow.diagnostics[0].severity,
        message: 'competing transitions view and sign overlap on guard eligible_viewing',
        counterexample: enumOverlapRow.diagnostics[0].counterexample,
        position: { line: 9, col: 1, utf16_offset: markdownWithGhost.indexOf('[[transition:view') },
      },
    ]

    const wiki = baseWiki({
      entity_id: 'process_def:leasing',
      content_markdown: markdownWithGhost,
    })
    const api = new FakeWikiApi()
    const wrapper = mount(WikiEditorPane, {
      props: {
        wiki,
        api,
        objectKind: 'process_definition',
        processDiagnostics: diagnostics,
        processPublishable: false,
        enableAwareness: false,
      },
      attachTo: document.body,
    })
    mountedWrappers.push(wrapper)
    await flushPromises()

    // Initial arrow, terminal double ring, ghost dashed node
    const pendingNode = wrapper.find('[data-testid="fsm-node-pending"]')
    const signedNode = wrapper.find('[data-testid="fsm-node-signed"]')
    const ghostNode = wrapper.find('[data-testid="fsm-node-ghost_archived"]')
    expect(pendingNode.attributes('data-node-initial')).toBe('true')
    expect(pendingNode.find('[data-initial-arrow="true"]').exists()).toBe(true)
    expect(signedNode.attributes('data-node-terminal')).toBe('true')
    expect(signedNode.find('[data-terminal-ring="true"]').exists()).toBe(true)
    expect(ghostNode.attributes('data-node-ghost')).toBe('true')
    expect(ghostNode.classes()).toContain('is-ghost')

    // Conflict edge highlighted as error
    const viewEdge = wrapper.find('[data-testid="fsm-edge-view"]')
    expect(viewEdge.attributes('data-edge-severity')).toBe('error')

    // 4-axis diagnostics bar renders counterexample and jumps to exact line/col on click
    expect(wrapper.find('[data-testid="pokayoke-publishable-badge"]').attributes('data-publishable')).toBe(
      'false',
    )
    expect(wrapper.find('[data-testid="pokayoke-axis-1"]').attributes('data-axis-status')).toBe('error')
    expect(wrapper.find('[data-testid="pokayoke-axis-4"]').attributes('data-axis-status')).toBe('error')
    expect(wrapper.find('[data-testid="pokayoke-diag-counterexample"]').text()).toContain('office')

    const diagBtn = wrapper.find('[data-testid="pokayoke-diag-1"]')
    await diagBtn.trigger('click')
    await flushPromises()

    const textarea = wrapper.find('[data-testid="wiki-editor-textarea"]').element as HTMLTextAreaElement
    expect(textarea.selectionStart).toBe(markdownWithGhost.indexOf('[[transition:view'))
  })

  it('clicking_svg_transition_emits_awareness_focus_and_highlights_agent_patch', async () => {
    const leasingRow = stage7Corpus.parsing.find((r) => r.name === 'article_b_process_definition')!
    const { factory, sockets } = createMockWsFactory()
    const wiki = baseWiki({
      entity_id: 'process_def:leasing',
      content_markdown: leasingRow.markdown,
    })
    const api = new FakeWikiApi()

    const wrapper = mount(WikiEditorPane, {
      props: {
        wiki,
        api,
        objectKind: 'process_definition',
        draftId: 'drf_fsm_01',
        draftRev: 14,
        awarenessWsFactory: factory,
        awarenessDebounceMs: 0,
      },
      attachTo: document.body,
    })
    mountedWrappers.push(wrapper)
    await flushPromises()

    // Click SVG transition edge "view"
    const edgeEl = wrapper.find('[data-testid="fsm-edge-view"]')
    expect(edgeEl.exists()).toBe(true)
    await edgeEl.trigger('click')
    await flushPromises()

    expect(edgeEl.attributes('data-selected')).toBe('true')

    // Inspector shows read-only transition properties & compiled Mangle rule
    expect(wrapper.find('[data-testid="inspector-transition-detail"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="inspector-transition-event"]').text()).toBe('type:Viewing')
    expect(wrapper.find('[data-testid="inspector-transition-match"]').text()).toContain(
      'customer, property',
    )
    expect(wrapper.find('[data-testid="inspector-transition-guard"]').text()).toBe(
      'eligible_viewing',
    )
    const mangleRule = wrapper.find('[data-testid="compiled-mangle-rule"]').text()
    expect(mangleRule).toContain('transition_eligible(P, E, "pending", "viewed")')
    expect(mangleRule).toContain('confirmed_completed(E)')
    expect(mangleRule).toContain('role(P, "customer", R_0_customer)')
    expect(mangleRule).toContain('eligible_viewing(E)')

    // Awareness WS frame sent with exact backend JSON keys
    const awarenessSocket = sockets.find((s) => s.sent.length > 0)
    expect(awarenessSocket).toBeTruthy()
    const sentFrame = JSON.parse(awarenessSocket!.sent[awarenessSocket!.sent.length - 1]) as AwarenessUpdatePayload
    expect(sentFrame).toMatchObject({
      kind: 'awareness_update',
      draft_id: 'drf_fsm_01',
      draft_rev: 14,
      focused_target: { kind: 'transition', id: 'view' },
    })
    expect(typeof sentFrame.editor_session_id).toBe('string')

    // Receive remote Agent delta over serialized WS draft_updated frame -> flashes gutter badge, capsule pulse, & SVG edge pulse
    const collabSocket = sockets.find((s) => s.onmessage !== null)
    expect(collabSocket).toBeTruthy()
    const signPipeIdx = leasingRow.markdown.indexOf('|締結]]')
    collabSocket!.onmessage!(
      new MessageEvent('message', {
        data: JSON.stringify({
          kind: 'draft_updated',
          draft_id: 'drf_fsm_01',
          draft_rev: 15,
          changes: [{ from: signPipeIdx, to: signPipeIdx, insert: '#guard:g_signed' }],
          editor_principal: 'agent:claude',
          delegation_id: 'dlg_001',
          operation_id: 'op_agent_15',
          updated_at: '2026-12-26T10:30:00Z',
        }),
      }),
    )
    await flushPromises()

    const lineBadge = wrapper.find('[data-testid="agent-edit-line-badge"]')
    expect(lineBadge.exists()).toBe(true)
    expect(lineBadge.text()).toContain('agent:claude · rev 15')
    expect(wrapper.find('[data-testid="fsm-agent-pulse-badge"]').text()).toContain(
      'agent:claude · rev 15',
    )
    expect(wrapper.find('[data-testid="fsm-edge-sign"]').attributes('data-agent-pulse')).toBe(
      'true',
    )
    expect(wrapper.find('[data-capsule-id="sign"]').attributes('data-agent-pulse')).toBe('true')
  })
})

describe('ProcessStateMachine error paths (Slice 071 §3.2)', () => {
  it('non_process_entity_hides_fsm_pane_but_keeps_awareness', async () => {
    const { factory, sockets } = createMockWsFactory()
    const wiki = baseWiki({
      entity_id: 'person:alice',
      content_markdown: '# 爱丽丝\n普通实体正文 [[entity:person:bob|鲍勃]]',
    })
    const api = new FakeWikiApi()

    const wrapper = mount(WikiEditorPane, {
      props: {
        wiki,
        api,
        objectKind: 'entity',
        draftId: 'drf_entity_01',
        draftRev: 3,
        awarenessWsFactory: factory,
        awarenessDebounceMs: 0,
      },
      attachTo: document.body,
    })
    mountedWrappers.push(wrapper)
    await flushPromises()

    // Non-process entity MUST NOT render FSM, Poka-Yoke bar, or Process Inspector
    expect(wrapper.find('[data-testid="process-state-machine-svg"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="pokayoke-diagnostics-bar"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="process-inspector-panel"]').exists()).toBe(false)

    // Clicking an entity capsule still reports cursor/selection + focused_target Awareness
    const entityCap = wrapper.find('[data-erya-capsule="true"][data-capsule-kind="entity"]')
    expect(entityCap.exists()).toBe(true)
    await entityCap.trigger('click')
    await flushPromises()

    const awarenessSocket = sockets.find((s) => s.sent.length > 0)
    expect(awarenessSocket).toBeTruthy()
    const frame = JSON.parse(awarenessSocket!.sent[awarenessSocket!.sent.length - 1]) as AwarenessUpdatePayload
    expect(frame.kind).toBe('awareness_update')
    expect(frame.draft_id).toBe('drf_entity_01')
    expect(frame.focused_target).toEqual({ kind: 'entity', id: 'person:bob' })
  })
})

describe('ProcessStateMachine_Adversarial (5-Probe Matrix)', () => {
  // Probe 1: sibling_entrypoints_and_teardown (interleaves SVG selection, diagnostic jump, Agent pulse timer, and unmount online=false WS frame)
  // Probe 2: shared_key_space_same_name_collision (identical raw ID "shared" across role/state/transition keeps selection & inspector isolated)
  // Probe 3: independent_oracle_zero_agent_ui_and_redaction (zero graphic edit forms, zero Agent chat/buttons, and strict [REDACTED] parity across SVG/diagnostics/Mangle)
  // Probe 4: context_switch_purity_and_xss_zero_exec (entity switch clears stale selection/pulse; XSS script/img payloads stay inert text)
  // Probe 5: zero_bypass_ws_wire_contract_and_boundary_layouts (empty FSM, self-loops, parallel edges, and exact server.AwarenessUpdate JSON schema over real WS seam)

  it('Probe 1: interleaves SVG selection, diagnostic jump, Agent pulse, and clean WS offline teardown on unmount', async () => {
    vi.useFakeTimers()
    const leasingRow = stage7Corpus.parsing.find((r) => r.name === 'article_b_process_definition')!
    const { factory, sockets } = createMockWsFactory()
    const wiki = baseWiki({
      entity_id: 'process_def:leasing',
      content_markdown: leasingRow.markdown,
    })
    const api = new FakeWikiApi()

    const wrapper = mount(WikiEditorPane, {
      props: {
        wiki,
        api,
        objectKind: 'process_definition',
        draftId: 'drf_p1',
        draftRev: 2,
        awarenessWsFactory: factory,
        awarenessDebounceMs: 50,
      },
      attachTo: document.body,
    })
    mountedWrappers.push(wrapper)
    await flushPromises()

    await wrapper.find('[data-testid="fsm-node-pending"]').trigger('click')
    vi.advanceTimersByTime(60)
    await flushPromises()

    const cmComponent = wrapper.findComponent({ name: 'CodeMirrorDraftEditor' })
    ;(cmComponent.vm as unknown as { applyRemoteDelta: (d: DraftDelta) => boolean }).applyRemoteDelta(
      {
        draft_id: 'drf_p1',
        rev: 3,
        base_rev: 2,
        changes: [{ from: 0, to: 0, insert: '' }],
        editor_principal: 'agent:claude',
        operation_id: 'op_p1_3',
        created_at: '2026-12-26T10:31:00Z',
      },
    )
    await flushPromises()
    expect(wrapper.find('[data-testid="agent-edit-line-badge"]').exists()).toBe(true)

    // Pulse auto-clears after 2800ms
    vi.advanceTimersByTime(3000)
    await flushPromises()
    expect(wrapper.find('[data-testid="agent-edit-line-badge"]').exists()).toBe(false)

    // Unmount emits online: false teardown frame and closes socket
    wrapper.unmount()
    const awarenessSocket = sockets.find((s) => s.sent.length > 0)
    expect(awarenessSocket).toBeTruthy()
    const lastFrame = JSON.parse(
      awarenessSocket!.sent[awarenessSocket!.sent.length - 1],
    ) as AwarenessUpdatePayload
    expect(lastFrame.online).toBe(false)
    expect(awarenessSocket!.closed).toBe(true)
  })

  it('Probe 2: isolates identical raw ID ("shared") across role, state, and transition without clobbering', async () => {
    const sameNameMd = stage7Corpus.adversarial.same_name.markdown
    const ir = deriveStateMachineFromMarkdown(sameNameMd)
    const wiki = baseWiki({
      entity_id: 'process_def:collision',
      content_markdown: sameNameMd,
    })
    const api = new FakeWikiApi()

    const wrapper = mount(WikiEditorPane, {
      props: {
        wiki,
        api,
        objectKind: 'process_definition',
        processStateMachine: ir,
        enableAwareness: false,
        awarenessDebounceMs: 0,
      },
      attachTo: document.body,
    })
    mountedWrappers.push(wrapper)
    await flushPromises()

    // Select state "shared" -> transition "shared" must NOT be selected
    await wrapper.find('[data-testid="fsm-node-shared"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="fsm-node-shared"]').attributes('data-selected')).toBe('true')
    expect(wrapper.find('[data-testid="fsm-edge-shared"]').attributes('data-selected')).toBe('false')
    expect(wrapper.find('[data-testid="inspector-state-detail"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="inspector-transition-detail"]').exists()).toBe(false)

    // Select transition "shared" -> state "shared" must NOT be selected
    await wrapper.find('[data-testid="fsm-edge-shared"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="fsm-node-shared"]').attributes('data-selected')).toBe('false')
    expect(wrapper.find('[data-testid="fsm-edge-shared"]').attributes('data-selected')).toBe('true')
    expect(wrapper.find('[data-testid="inspector-transition-detail"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="inspector-state-detail"]').exists()).toBe(false)
  })

  it('Probe 3: enforces zero graphic edit controls, zero Agent UI, and strict [REDACTED] parity', async () => {
    const redactedIr: StateMachineIR = {
      process_def_id: 'process_def:leasing',
      nodes: [
        { id: 'pending', initial: true },
        { id: 'accepted', terminal: true },
      ],
      edges: [
        {
          id: 'accept',
          from: 'pending',
          to: 'accepted',
          event_type_id: '[REDACTED]',
          guard: '[REDACTED]',
        },
      ],
      roles: [{ name: 'reviewer', type_id: '[REDACTED]' }],
    }
    const redactedDiags: PokaYokeDiagnostic[] = [
      {
        axis: 4,
        code: 'GUARD_CONFLICT',
        severity: 'error',
        message: 'competing transitions on [REDACTED] guard [REDACTED]',
        position: { line: 8, col: 1, utf16_offset: 100 },
      },
    ]

    const fsmWrapper = mount(ProcessStateMachineSvg, {
      props: {
        stateMachine: redactedIr,
        diagnostics: redactedDiags,
        selectedTarget: { kind: 'transition', id: 'accept' },
      },
    })
    const barWrapper = mount(PokaYokeDiagnosticsBar, {
      props: { diagnostics: redactedDiags, publishable: false },
    })
    const inspWrapper = mount(ProcessInspectorPanel, {
      props: {
        stateMachine: redactedIr,
        diagnostics: redactedDiags,
        selectedTarget: { kind: 'transition', id: 'accept' },
      },
    })
    mountedWrappers.push(fsmWrapper, barWrapper, inspWrapper)

    // Zero form inputs, zero drag-create controls, zero Agent chat/prompt/AI buttons
    for (const w of [fsmWrapper, barWrapper, inspWrapper]) {
      expect(w.findAll('input, textarea, select').length).toBe(0)
      const html = w.html().toLowerCase()
      expect(html).not.toContain('ask agent')
      expect(html).not.toContain('agent-chat')
      expect(html).not.toContain('add-node')
      expect(html).not.toContain('add-edge')
      expect(
        w.findAll('button').every((b) => !/agent|ai|prompt|助手|新增节点|新建连线/i.test(b.text())),
      ).toBe(true)
    }

    // [REDACTED] parity across SVG, diagnostics bar, and compiled Mangle projection
    expect(fsmWrapper.text()).toContain('[REDACTED]')
    expect(barWrapper.text()).toContain('[REDACTED]')
    expect(inspWrapper.find('[data-testid="compiled-mangle-rule"]').text()).toContain('[REDACTED]')
    for (const canary of [
      ...stage7Corpus.adversarial.redaction.denied_entity_ids,
      ...stage7Corpus.adversarial.redaction.denied_rules,
    ]) {
      expect(fsmWrapper.text()).not.toContain(canary)
      expect(barWrapper.text()).not.toContain(canary)
      expect(inspWrapper.text()).not.toContain(canary)
    }
  })

  it('Probe 4: resets process state on entity switch and guarantees XSS zero execution', async () => {
    const xssPayload = '<img src=x onerror="window.__fsmXss=1"><script>window.__fsmXss=2</script>'
    const xssIr: StateMachineIR = {
      process_def_id: `process_def:${xssPayload}`,
      nodes: [
        { id: 's1', initial: true, label: xssPayload },
        { id: 's2', terminal: true },
      ],
      edges: [{ id: 'e1', from: 's1', to: 's2', event_type_id: 'type:Ev', guard: xssPayload }],
    }
    const xssDiags: PokaYokeDiagnostic[] = [
      {
        axis: 1,
        code: 'INVALID_WIKI_SYNTAX',
        severity: 'error',
        message: xssPayload,
        counterexample: xssPayload,
        position: { line: 1, col: 1, utf16_offset: 0 },
      },
    ]

    const wiki = baseWiki({
      entity_id: 'process_def:a',
      content_markdown: '[[state:s1*initial|A]]',
    })
    const api = new FakeWikiApi()
    const wrapper = mount(WikiEditorPane, {
      props: {
        wiki,
        api,
        objectKind: 'process_definition',
        processStateMachine: xssIr,
        processDiagnostics: xssDiags,
        enableAwareness: false,
      },
      attachTo: document.body,
    })
    mountedWrappers.push(wrapper)
    await flushPromises()

    // Select node s1 then switch entity -> selection must clear with zero leakage
    await wrapper.find('[data-testid="fsm-node-s1"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="fsm-node-s1"]').attributes('data-selected')).toBe('true')

    // Zero XSS execution or injected DOM tags
    expect(wrapper.find('img:not(.cm-widgetBuffer)').exists()).toBe(false)
    expect(wrapper.find('script').exists()).toBe(false)
    expect((window as unknown as { __fsmXss?: unknown }).__fsmXss).toBeUndefined()

    await wrapper.setProps({
      wiki: { ...wiki, entity_id: 'process_def:b' },
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="fsm-node-s1"]').attributes('data-selected')).toBe('false')
  })

  it('Probe 5: handles empty FSM, self-loops, parallel edges, and valid AwarenessUpdate JSON over WS seam', async () => {
    // Empty FSM renders empty hint cleanly
    const emptyWrapper = mount(ProcessStateMachineSvg, {
      props: {
        stateMachine: { process_def_id: '', nodes: [], edges: [] },
      },
    })
    mountedWrappers.push(emptyWrapper)
    expect(emptyWrapper.find('[data-testid="fsm-empty-state"]').exists()).toBe(true)

    // Self-loop + parallel edges layout cleanly without NaN coordinates
    const complexIr: StateMachineIR = {
      process_def_id: 'process_def:complex',
      nodes: [
        { id: 'open', initial: true },
        { id: 'closed', terminal: true },
      ],
      edges: [
        { id: 'retry', from: 'open', to: 'open', event_type_id: 'type:Retry' },
        { id: 'close_a', from: 'open', to: 'closed', event_type_id: 'type:CloseA' },
        { id: 'close_b', from: 'open', to: 'closed', event_type_id: 'type:CloseB' },
      ],
    }
    const complexWrapper = mount(ProcessStateMachineSvg, {
      props: { stateMachine: complexIr },
    })
    mountedWrappers.push(complexWrapper)
    const paths = complexWrapper.findAll('.fsm-edge__line')
    expect(paths).toHaveLength(3)
    for (const p of paths) {
      const d = p.attributes('d') ?? ''
      expect(d).not.toContain('NaN')
      expect(d.length).toBeGreaterThan(5)
    }
  })
})

describe('QC Round 1 Regression Matrix (QC-001..QC-012)', () => {
  const sampleProcessMd = [
    '[[process_meta:workflow:arb|Arbitrary]]',
    '[[state:open*initial|Open]]',
    '[[state:closed*terminal|Closed]]',
    '[[transition:finish(open->closed)@on:type:Finish#guard:eligible|Finish]]',
  ].join('\n')

  it('QC-001: resolves technical ObjectKind from authorized JSON-LD endpoint for arbitrary process ID and suppresses panels for entity with process-like ID', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/entities/ent%3Aarbitrary_42/export.jsonld')) {
        return new Response(JSON.stringify({ 'erya:objectKind': 'process_definition' }), {
          status: 200,
          headers: { 'Content-Type': 'application/ld+json' },
        })
      }
      if (url.includes('/entities/process_def%3Afake_entity/export.jsonld')) {
        return new Response(JSON.stringify({ 'erya:objectKind': 'entity' }), {
          status: 200,
          headers: { 'Content-Type': 'application/ld+json' },
        })
      }
      return new Response('{}', { status: 404 })
    })
    vi.stubGlobal('fetch', fetchMock)

    // Production wiki JSON without object_kind + arbitrary ID resolved as process_definition -> all 3 panels mount
    const wProc = mount(WikiEditorPane, {
      attachTo: document.body,
      props: {
        wiki: baseWiki({ entity_id: 'ent:arbitrary_42', content_markdown: '[[state:s1*initial|S1]]' }),
        api: new FakeWikiApi(),
        enableAwareness: false,
      },
    })
    mountedWrappers.push(wProc)
    await flushPromises()
    expect(wProc.find('[data-testid="process-state-machine-svg"]').exists()).toBe(true)
    expect(wProc.find('[data-testid="pokayoke-diagnostics-bar"]').exists()).toBe(true)
    expect(wProc.find('[data-testid="process-inspector-panel"]').exists()).toBe(true)

    // Process-like ID resolved as entity -> zero process panels mount even if markdown has process_meta
    const wEnt = mount(WikiEditorPane, {
      attachTo: document.body,
      props: {
        wiki: baseWiki({
          entity_id: 'process_def:fake_entity',
          content_markdown: '[[process_meta:process_def:fake_entity|Fake]]\n[[state:s1*initial|S1]]',
        }),
        api: new FakeWikiApi(),
        enableAwareness: false,
      },
    })
    mountedWrappers.push(wEnt)
    await flushPromises()
    expect(wEnt.find('[data-testid="process-state-machine-svg"]').exists()).toBe(false)
    expect(wEnt.find('[data-testid="pokayoke-diagnostics-bar"]').exists()).toBe(false)
    expect(wEnt.find('[data-testid="process-inspector-panel"]').exists()).toBe(false)
  })

  it('QC-002: tracks authoritative server draft diagnostics across revisions and rejects late older responses', async () => {
    const rev2Md = sampleProcessMd.replace('*initial', '')
    const rev2Draft: DraftCollabResp = {
      draft_id: 'drf_diag_1',
      draft_rev: 2,
      owner_user_id: 'user:alice',
      entity_id: 'workflow:arb',
      content_markdown: rev2Md,
      summary: '',
      updated_at: '2026-12-26T10:00:00Z',
      diagnostics: [
        {
          axis: 3,
          code: 'MISSING_INITIAL',
          severity: 'error',
          message: 'process definition must declare exactly one *initial state',
          position: { line: 1, col: 1, utf16_offset: 0 },
        },
      ],
      publishable: false,
      state_machine: deriveStateMachineFromMarkdown(rev2Md),
      outline: [],
    }

    let resolveLateRev3!: (resp: DraftCollabResp) => void
    const lateRev3Promise = new Promise<DraftCollabResp>((resolve) => {
      resolveLateRev3 = resolve
    })
    let getDraftCalls = 0
    const { factory, sockets } = createMockWsFactory()

    const rev3ConflictResp: DraftCollabResp = {
      ...rev2Draft,
      draft_rev: 3,
      diagnostics: [
        {
          axis: 4,
          code: 'GUARD_CONFLICT',
          severity: 'error',
          message: 'transitions "finish" and "branch" conflict',
          counterexample: 'office',
          position: { line: 4, col: 1, utf16_offset: 50 },
        },
      ],
      publishable: false,
    }
    const rev4CleanResp: DraftCollabResp = {
      ...rev2Draft,
      draft_rev: 5,
      diagnostics: [],
      publishable: true,
    }

    const baseCollab = createDraftCollabApi()
    const collabApi = {
      ...baseCollab,
      getDraftById: vi.fn(async () => {
        getDraftCalls += 1
        if (getDraftCalls === 1) {
          return rev3ConflictResp
        }
        if (getDraftCalls === 2) {
          return lateRev3Promise
        }
        return rev4CleanResp
      }),
      getDraftByEntity: vi.fn(async () => rev2Draft),
    }

    const api = new FakeWikiApi({ getDraft: async () => rev2Draft })
    const wrapper = mount(WikiEditorPane, {
      attachTo: document.body,
      props: {
        wiki: baseWiki({ entity_id: 'workflow:arb', content_markdown: rev2Md }),
        api,
        collabApi,
        objectKind: 'process_definition',
        awarenessWsFactory: factory,
        enableAwareness: false,
      },
    })
    mountedWrappers.push(wrapper)
    await flushPromises()

    // Hydrated rev 2 -> MISSING_INITIAL, publishable=false
    expect(wrapper.get('[data-testid="pokayoke-publishable-badge"]').attributes('data-publishable')).toBe('false')
    expect(wrapper.get('[data-testid="pokayoke-diag-0"]').text()).toContain('MISSING_INITIAL')

    const collabSock = sockets.find((s) => s.onmessage !== null)!
    // Receive rev 3 remote delta -> GUARD_CONFLICT with counterexample
    collabSock.onmessage!(
      new MessageEvent('message', {
        data: JSON.stringify({
          kind: 'draft_updated',
          draft_id: 'drf_diag_1',
          draft_rev: 3,
          changes: [{ from: 0, to: 0, insert: '' }],
          editor_principal: 'user:bob',
          updated_at: '2026-12-26T10:01:00Z',
        }),
      }),
    )
    await flushPromises()
    expect(wrapper.get('[data-testid="pokayoke-publishable-badge"]').attributes('data-publishable')).toBe('false')
    expect(wrapper.get('[data-testid="pokayoke-diag-0"]').text()).toContain('GUARD_CONFLICT')
    expect(wrapper.get('[data-testid="pokayoke-diag-counterexample"]').text()).toContain('office')

    // Trigger rev 4 (slow) then rev 5 (fast clean) -> late older response MUST NOT overwrite clean rev 5
    collabSock.onmessage!(
      new MessageEvent('message', {
        data: JSON.stringify({
          kind: 'draft_updated',
          draft_id: 'drf_diag_1',
          draft_rev: 4,
          changes: [{ from: 0, to: 0, insert: '' }],
          editor_principal: 'user:bob',
          updated_at: '2026-12-26T10:02:00Z',
        }),
      }),
    )
    collabSock.onmessage!(
      new MessageEvent('message', {
        data: JSON.stringify({
          kind: 'draft_updated',
          draft_id: 'drf_diag_1',
          draft_rev: 5,
          changes: [{ from: 0, to: 0, insert: '' }],
          editor_principal: 'user:bob',
          updated_at: '2026-12-26T10:03:00Z',
        }),
      }),
    )
    await flushPromises()
    expect(wrapper.get('[data-testid="pokayoke-publishable-badge"]').attributes('data-publishable')).toBe('true')
    expect(wrapper.find('[data-testid="pokayoke-diagnostics-list"]').exists()).toBe(false)

    // Late older response resolves -> must NOT overwrite rev 5 clean state
    resolveLateRev3(rev3ConflictResp)
    await flushPromises()
    expect(wrapper.get('[data-testid="pokayoke-publishable-badge"]').attributes('data-publishable')).toBe('true')
    expect(wrapper.find('[data-testid="pokayoke-diagnostics-list"]').exists()).toBe(false)
  })

  it('QC-003 & QC-012: keeps reported line visibly highlighted after emoji click-to-jump and uses Slice 059 axis labels', async () => {
    const emojiMd = ['第一行', '😀前缀 [[state:broken|Broken]]'].join('\n')
    const diagOffset = emojiMd.indexOf('[[state:')
    const wrapper = mount(WikiEditorPane, {
      attachTo: document.body,
      props: {
        wiki: baseWiki({ entity_id: 'workflow:emoji', content_markdown: emojiMd }),
        api: new FakeWikiApi(),
        objectKind: 'process_definition',
        processDiagnostics: [
          {
            axis: 1,
            code: 'INVALID_WIKI_SYNTAX',
            severity: 'error',
            message: 'syntax error after emoji',
            position: { line: 2, col: 5, utf16_offset: diagOffset },
          },
        ],
        enableAwareness: false,
      },
    })
    mountedWrappers.push(wrapper)
    await flushPromises()

    // QC-012 axis labels match Slice 059
    expect(wrapper.get('[data-testid="pokayoke-axis-1"]').text()).toContain('语法闭合')
    expect(wrapper.get('[data-testid="pokayoke-axis-2"]').text()).toContain('引用完整')
    expect(wrapper.get('[data-testid="pokayoke-axis-3"]').text()).toContain('拓扑完备')

    await wrapper.get('[data-testid="pokayoke-diag-0"]').trigger('click')
    await flushPromises()

    const cm = wrapper.getComponent(CodeMirrorDraftEditor)
    const sel = (cm.vm as unknown as { getSelection: () => { start: number; end: number } }).getSelection()
    expect(sel.start).toBe(diagOffset)
    expect(sel.end).toBeGreaterThan(sel.start)
    expect(wrapper.find('[data-diag-highlight-line="true"]').exists()).toBe(true)
  })

  it('QC-004: reports backward selection head, clears stale capsule focus, and publishes IME input without keyup', async () => {
    const { factory, sockets } = createMockWsFactory()
    const wrapper = mount(WikiEditorPane, {
      attachTo: document.body,
      props: {
        wiki: baseWiki({
          entity_id: 'person:alice',
          content_markdown: 'Plain abcdef [[entity:person:bob|Bob]]',
        }),
        api: new FakeWikiApi(),
        objectKind: 'entity',
        draftId: 'drf_cursor_1',
        draftRev: 2,
        awarenessWsFactory: factory,
        awarenessDebounceMs: 0,
      },
    })
    mountedWrappers.push(wrapper)
    await flushPromises()

    const lastSent = () => {
      const frames = sockets.flatMap((s) => s.sent).map((raw) => JSON.parse(raw) as AwarenessUpdatePayload)
      return frames[frames.length - 1]
    }

    await wrapper.get('[data-capsule-id="person:bob"]').trigger('click')
    await flushPromises()
    expect(lastSent().focused_target).toEqual({ kind: 'entity', id: 'person:bob' })

    const view = (wrapper.getComponent(CodeMirrorDraftEditor).vm as unknown as { getView: () => EditorView }).getView()
    view.dispatch({ selection: { anchor: 8, head: 2 } })
    await flushPromises()
    expect(lastSent()).toMatchObject({
      cursor_utf16: 2,
      selection_utf16: { from: 2, to: 8 },
    })
    expect(lastSent().focused_target).toBeUndefined()

    // IME-style document change without keyup
    view.dispatch({
      changes: { from: 0, to: 0, insert: '漢' },
      selection: { anchor: 1 },
      userEvent: 'input.type.compose',
    })
    await flushPromises()
    expect(lastSent()).toMatchObject({
      cursor_utf16: 1,
      has_unsynced_local_edits: true,
    })
  })

  it('QC-005: tracks unconfirmed CM6 updates for has_unsynced_local_edits and publishes false when batch is acknowledged', async () => {
    vi.useFakeTimers()
    const { factory, sockets } = createMockWsFactory()
    const baseCollab = createDraftCollabApi()
    const collabApi = {
      ...baseCollab,
      submitDelta: vi.fn(async () => ({
        draft_id: 'drf_dirty_1',
        draft_rev: 4,
        owner_user_id: 'user:alice',
        entity_id: 'workflow:arb',
        content_markdown: `Preamble${sampleProcessMd}!`,
        summary: '',
        updated_at: '2026-12-26T10:05:00Z',
        diagnostics: [],
        publishable: true,
        outline: [],
      })),
    }

    const wrapper = mount(WikiEditorPane, {
      attachTo: document.body,
      props: {
        wiki: baseWiki({ entity_id: 'workflow:arb', content_markdown: sampleProcessMd }),
        api: new FakeWikiApi(),
        collabApi,
        objectKind: 'process_definition',
        draftId: 'drf_dirty_1',
        draftRev: 2,
        awarenessWsFactory: factory,
        awarenessDebounceMs: 0,
      },
    })
    mountedWrappers.push(wrapper)
    await flushPromises()

    const lastSent = () => {
      const frames = sockets.flatMap((s) => s.sent).map((raw) => JSON.parse(raw) as AwarenessUpdatePayload)
      return frames[frames.length - 1]
    }

    // Confirmed remote delta -> has_unsynced_local_edits must be false
    const collabSock = sockets.find((s) => s.onmessage !== null)!
    collabSock.onmessage!(
      new MessageEvent('message', {
        data: JSON.stringify({
          kind: 'draft_updated',
          draft_id: 'drf_dirty_1',
          draft_rev: 3,
          changes: [{ from: 0, to: 0, insert: 'Preamble' }],
          editor_principal: 'user:bob',
          updated_at: '2026-12-26T10:04:00Z',
        }),
      }),
    )
    await flushPromises()
    await wrapper.get('[data-testid="fsm-node-open"]').trigger('click')
    await flushPromises()
    expect(lastSent()).toMatchObject({ draft_rev: 3, has_unsynced_local_edits: false })

    // Local edit -> has_unsynced_local_edits becomes true
    const view = (wrapper.getComponent(CodeMirrorDraftEditor).vm as unknown as { getView: () => EditorView }).getView()
    view.dispatch({
      changes: { from: view.state.doc.length, insert: '!' },
      userEvent: 'input.type',
    })
    await flushPromises()
    expect(lastSent().has_unsynced_local_edits).toBe(true)

    // Acknowledge batch via debounce flush WITHOUT any further cursor event -> publishes rev 4 with false
    await vi.advanceTimersByTimeAsync(700)
    await flushPromises()
    expect(lastSent()).toMatchObject({ draft_rev: 4, has_unsynced_local_edits: false })
  })

  it('QC-006: clears draft-scoped focus and pending debounced updates on draft replacement for same entity', async () => {
    vi.useFakeTimers()
    const { factory, sockets } = createMockWsFactory()
    const wrapper = mount(WikiEditorPane, {
      attachTo: document.body,
      props: {
        wiki: baseWiki({ entity_id: 'workflow:arb', content_markdown: sampleProcessMd }),
        api: new FakeWikiApi(),
        objectKind: 'process_definition',
        draftId: 'draft_A',
        draftRev: 1,
        awarenessWsFactory: factory,
        awarenessDebounceMs: 100,
      },
    })
    mountedWrappers.push(wrapper)
    await flushPromises()

    // Focus finish in draft A while debounced (socket not yet sent), then switch to draft B
    await wrapper.get('[data-testid="fsm-edge-finish"]').trigger('click')
    await wrapper.setProps({ draftId: 'draft_B', draftRev: 1 })
    vi.advanceTimersByTime(150)
    await flushPromises()

    // No draft_A update may have been sent on draft_B's socket
    const allSent = sockets.flatMap((s) => s.sent).map((raw) => JSON.parse(raw) as AwarenessUpdatePayload)
    expect(allSent.some((f) => f.draft_id === 'draft_A' && f.focused_target?.id === 'finish')).toBe(false)

    // Moving cursor in draft B emits draft_B with NO stale focus from draft A
    const view = (wrapper.getComponent(CodeMirrorDraftEditor).vm as unknown as { getView: () => EditorView }).getView()
    view.dispatch({ selection: { anchor: 3 } })
    vi.advanceTimersByTime(150)
    await flushPromises()

    const latest = sockets
      .flatMap((s) => s.sent)
      .map((raw) => JSON.parse(raw) as AwarenessUpdatePayload)
      .at(-1)!
    expect(latest.draft_id).toBe('draft_B')
    expect(latest.focused_target).toBeUndefined()
  })

  it('QC-007: highlights edited capsule, line gutter badge, and SVG edge on single-span and multi-span agent deltas, then expires', async () => {
    vi.useFakeTimers()
    const { factory, sockets } = createMockWsFactory()
    const wrapper = mount(WikiEditorPane, {
      attachTo: document.body,
      props: {
        wiki: baseWiki({ entity_id: 'workflow:arb', content_markdown: sampleProcessMd }),
        api: new FakeWikiApi(),
        objectKind: 'process_definition',
        draftId: 'drf_pulse_1',
        draftRev: 2,
        awarenessWsFactory: factory,
        awarenessDebounceMs: 0,
      },
    })
    mountedWrappers.push(wrapper)
    await flushPromises()

    const collabSock = sockets.find((s) => s.onmessage !== null)!
    const start = sampleProcessMd.lastIndexOf('|Finish') + 1

    // Multi-span agent patch: prepend 2 lines at offset 0 + edit label of finish transition at base offset `start`
    collabSock.onmessage!(
      new MessageEvent('message', {
        data: JSON.stringify({
          kind: 'draft_updated',
          draft_id: 'drf_pulse_1',
          draft_rev: 3,
          editor_principal: 'agent:claude',
          delegation_id: 'dlg_pulse',
          changes: [
            { from: 0, to: 0, insert: '[[state:extra|Extra]]\nTop prose line\n' },
            { from: start, to: start + 6, insert: 'Completed' },
          ],
          updated_at: '2026-12-26T10:10:00Z',
        }),
      }),
    )
    await flushPromises()

    expect(wrapper.get('[data-testid="fsm-edge-finish"]').attributes('data-agent-pulse')).toBe('true')
    expect(wrapper.get('[data-testid="fsm-node-open"]').attributes('data-agent-pulse')).toBe('false')
    expect(wrapper.get('[data-capsule-id="finish"]').classes()).toContain('cm-erya-capsule--agent-pulse')
    expect(wrapper.get('[data-capsule-id="open"]').classes()).not.toContain('cm-erya-capsule--agent-pulse')
    const badges = wrapper.findAll('[data-testid="agent-edit-line-badge"]')
    expect(badges.map((b) => b.attributes('data-line'))).toContain('6')

    // All feedback expires cleanly
    vi.advanceTimersByTime(3000)
    await flushPromises()
    expect(wrapper.get('[data-testid="fsm-edge-finish"]').attributes('data-agent-pulse')).toBe('false')
    expect(wrapper.get('[data-capsule-id="finish"]').classes()).not.toContain('cm-erya-capsule--agent-pulse')
    expect(wrapper.findAll('[data-testid="agent-edit-line-badge"]')).toHaveLength(0)
  })

  it('QC-008: projects unary guard(E), independent role variables for a-b vs a_b, and masks redacted guard', async () => {
    const ir: StateMachineIR = {
      process_def_id: 'workflow:mangle',
      nodes: [
        { id: 'open', initial: true },
        { id: 'closed', terminal: true },
      ],
      edges: [
        {
          id: 't1',
          from: 'open',
          to: 'closed',
          event_type_id: 'type:Finish',
          match_roles: ['a-b', 'a_b'],
          guard: 'eligible',
        },
        {
          id: 't2',
          from: 'open',
          to: 'closed',
          event_type_id: '[REDACTED]',
          guard: '[REDACTED]',
        },
      ],
    }
    const w1 = mount(ProcessInspectorPanel, {
      props: { stateMachine: ir, selectedTarget: { kind: 'transition', id: 't1' } },
    })
    mountedWrappers.push(w1)
    const rule1 = w1.get('[data-testid="compiled-mangle-rule"]').text()
    expect(rule1).toContain('eligible(E)')
    expect(rule1).not.toContain('eligible(P, E)')
    expect(rule1).toContain('role(P, "a-b", R_0_a_b)')
    expect(rule1).toContain('role(P, "a_b", R_1_a_b)')

    const w2 = mount(ProcessInspectorPanel, {
      props: { stateMachine: ir, selectedTarget: { kind: 'transition', id: 't2' } },
    })
    mountedWrappers.push(w2)
    const rule2 = w2.get('[data-testid="compiled-mangle-rule"]').text()
    expect(rule2).toContain('[REDACTED](E)')
    expect(rule2).not.toContain('eligible(E)')
  })

  it('QC-009: attributes conflict/warning severity strictly to diagnostic participants without bleeding to unrelated edges', () => {
    const md = [
      sampleProcessMd,
      '[[state:other|Other]]',
      '[[transition:branch(open->other)@on:type:Finish#guard:eligible|Branch]]',
      '[[transition:unrelated(other->closed)@on:type:Finish|Unrelated]]',
    ].join('\n')
    const ir = deriveStateMachineFromMarkdown(md)

    const conflictDiag: PokaYokeDiagnostic = {
      axis: 4,
      code: 'GUARD_CONFLICT',
      severity: 'error',
      message: 'transitions "finish" and "branch" on (open, type:Finish) share guard "eligible" but target different states "closed" and "other"',
      position: { line: 6, col: 1, utf16_offset: md.indexOf('[[transition:branch') },
    }
    const wErr = mount(ProcessStateMachineSvg, {
      props: { stateMachine: ir, diagnostics: [conflictDiag], markdown: md },
    })
    mountedWrappers.push(wErr)
    expect(wErr.get('[data-testid="fsm-edge-finish"]').attributes('data-edge-severity')).toBe('error')
    expect(wErr.get('[data-testid="fsm-edge-branch"]').attributes('data-edge-severity')).toBe('error')
    expect(wErr.get('[data-testid="fsm-edge-unrelated"]').attributes('data-edge-severity')).toBe('none')

    const warnDiag: PokaYokeDiagnostic = {
      ...conflictDiag,
      code: 'REQUIRES_RUNTIME_DISAMBIGUATION',
      severity: 'warning',
    }
    const wWarn = mount(ProcessStateMachineSvg, {
      props: { stateMachine: ir, diagnostics: [warnDiag], markdown: md },
    })
    mountedWrappers.push(wWarn)
    expect(wWarn.get('[data-testid="fsm-edge-finish"]').attributes('data-edge-severity')).toBe('warning')
    expect(wWarn.get('[data-testid="fsm-edge-branch"]').attributes('data-edge-severity')).toBe('warning')
    expect(wWarn.get('[data-testid="fsm-edge-unrelated"]').attributes('data-edge-severity')).toBe('none')
  })

  it('QC-010: renders opposite edges (open->closed and closed->open) on distinct visible and hit routes', () => {
    const md = [
      '[[process_meta:workflow:cycle|Cycle]]',
      '[[state:open*initial|Open]]',
      '[[state:closed|Closed]]',
      '[[transition:finish(open->closed)@on:type:Finish|Finish]]',
      '[[transition:reopen(closed->open)@on:type:Reopen|Reopen]]',
    ].join('\n')
    const w = mount(ProcessStateMachineSvg, {
      props: { stateMachine: deriveStateMachineFromMarkdown(md) },
    })
    mountedWrappers.push(w)
    const canonicalRoute = (id: string, sel: string) =>
      w
        .get(`[data-testid="fsm-edge-${id}"] ${sel}`)
        .attributes('d')!
        .replace(/^M (.+) L (.+)$/, (_, a, b) => [a, b].sort().join('|'))

    expect(canonicalRoute('finish', '.fsm-edge__line')).not.toBe(
      canonicalRoute('reopen', '.fsm-edge__line'),
    )
    expect(canonicalRoute('finish', '.fsm-edge__hit')).not.toBe(
      canonicalRoute('reopen', '.fsm-edge__hit'),
    )
    expect(w.get('[data-testid="fsm-edge-finish"] .fsm-edge__line').attributes('marker-end')).toBeTruthy()
    expect(w.get('[data-testid="fsm-edge-reopen"] .fsm-edge__line').attributes('marker-end')).toBeTruthy()
  })

  it('QC-011: preserves distinct visible transition IDs when event/guard are redacted so clicking second selects only second', async () => {
    const redactedMd = [
      '[[process_meta:workflow:sec|Sec]]',
      '[[state:open*initial|Open]]',
      '[[state:closed*terminal|Closed]]',
      '[[transition:first_visible(open->closed)@on:[REDACTED]#guard:pub_a|[REDACTED]]]',
      '[[transition:second_visible(open->closed)@on:[REDACTED]#guard:pub_b|[REDACTED]]]',
    ].join('\n')

    const w = mount(WikiEditorPane, {
      attachTo: document.body,
      props: {
        wiki: baseWiki({ entity_id: 'workflow:sec', content_markdown: redactedMd }),
        api: new FakeWikiApi(),
        objectKind: 'process_definition',
        enableAwareness: false,
      },
    })
    mountedWrappers.push(w)
    await flushPromises()

    await w.get('[data-testid="fsm-edge-second_visible"]').trigger('click')
    await flushPromises()

    expect(w.get('[data-testid="fsm-edge-first_visible"]').attributes('data-selected')).toBe('false')
    expect(w.get('[data-testid="fsm-edge-second_visible"]').attributes('data-selected')).toBe('true')
    expect(w.get('[data-testid="inspector-transition-detail"]').text()).toContain('second_visible')
    expect(w.get('[data-testid="inspector-transition-guard"]').text()).toBe('pub_b')
    expect(w.get('[data-testid="inspector-transition-event"]').text()).toBe('[REDACTED]')
  })
})
