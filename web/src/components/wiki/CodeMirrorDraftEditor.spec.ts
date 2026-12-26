import { EditorView } from '@codemirror/view'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError, EryaApiClient } from '../../api/client'
import {
  applySpanChangesToText,
  createDraftCollabApi,
  ERR_CODE_HISTORY_PRUNED,
  ERR_CODE_STALE_DRAFT_REVISION,
  normalizeLineEndings,
  recoverFromHistoryPruned,
  threeWayMergeMarkdown,
  type DraftCollabApi,
  type DraftCollabFrame,
  type DraftCollabResp,
  type DraftDelta,
  type DraftDeltaSubmitReq,
  type DraftDeltasResp,
  type DraftIdempotencyReceipt,
  type DraftSocketHandlers,
  type WikiPublishDraftReq,
} from '../../api/draftCollab'
import type { WikiPutResp } from '../../api/wiki'
import CodeMirrorDraftEditor from './CodeMirrorDraftEditor.vue'
import { FakeWikiApi, baseWiki, cleanupMounted, mountEditor } from './editorTestHarness'

interface FakeCollabServer {
  api: DraftCollabApi
  calls: {
    submitDelta: Array<{ draftId: string; req: DraftDeltaSubmitReq }>
    listDeltas: Array<{ draftId: string; afterRev: number }>
    getReceipt: Array<{ draftId: string; operationId: string }>
    getDraftById: string[]
    putDraftCAS: Array<{ draftId?: string; entityId?: string; expectedRev?: number; content: string }>
    publishDraft: Array<{ entityId: string; req: WikiPublishDraftReq }>
    wsConnected: string[]
    wsClosed: number
  }
  emitWsFrame: (frame: DraftCollabFrame) => void
}

function makeDraftResp(overrides: Partial<DraftCollabResp> = {}): DraftCollabResp {
  return {
    draft_id: 'drf_alpha_01',
    draft_rev: 1,
    owner_user_id: 'user:alice',
    entity_id: 'ent:page',
    content_markdown: 'Hello world',
    summary: '词条修订',
    updated_at: '2026-12-26T08:00:00Z',
    diagnostics: [],
    publishable: true,
    outline: [],
    ...overrides,
  }
}

function createFakeCollabServer(handlers: {
  submitDelta?: (draftId: string, req: DraftDeltaSubmitReq) => Promise<DraftCollabResp>
  listDeltas?: (draftId: string, afterRev: number) => Promise<DraftDeltasResp>
  getReceipt?: (draftId: string, opId: string) => Promise<DraftIdempotencyReceipt>
  getDraftById?: (draftId: string) => Promise<DraftCollabResp>
  putDraftCAS?: (
    target: { draftId?: string; entityId?: string },
    req: { expected_rev?: number; content_markdown: string; summary: string; operation_id?: string },
  ) => Promise<DraftCollabResp>
  publishDraft?: (entityId: string, req: WikiPublishDraftReq) => Promise<WikiPutResp>
} = {}): FakeCollabServer {
  let wsHandlers: DraftSocketHandlers | null = null
  const calls: FakeCollabServer['calls'] = {
    submitDelta: [],
    listDeltas: [],
    getReceipt: [],
    getDraftById: [],
    putDraftCAS: [],
    publishDraft: [],
    wsConnected: [],
    wsClosed: 0,
  }

  const api: DraftCollabApi = {
    async getDraftByEntity(entityId) {
      return makeDraftResp({ entity_id: entityId })
    },
    async getDraftById(draftId) {
      calls.getDraftById.push(draftId)
      if (handlers.getDraftById) {
        return handlers.getDraftById(draftId)
      }
      return makeDraftResp({ draft_id: draftId })
    },
    async putDraftCAS(target, req) {
      calls.putDraftCAS.push({
        draftId: target.draftId,
        entityId: target.entityId,
        expectedRev: req.expected_rev,
        content: req.content_markdown,
      })
      if (handlers.putDraftCAS) {
        return handlers.putDraftCAS(target, req)
      }
      return makeDraftResp({
        draft_id: target.draftId ?? 'drf_alpha_01',
        draft_rev: (req.expected_rev ?? 0) + 1,
        content_markdown: req.content_markdown,
        summary: req.summary,
      })
    },
    async submitDelta(draftId, req) {
      calls.submitDelta.push({ draftId, req })
      if (handlers.submitDelta) {
        return handlers.submitDelta(draftId, req)
      }
      return makeDraftResp({
        draft_id: draftId,
        draft_rev: req.expected_rev + 1,
      })
    },
    async listDeltas(draftId, afterRev) {
      calls.listDeltas.push({ draftId, afterRev })
      if (handlers.listDeltas) {
        return handlers.listDeltas(draftId, afterRev)
      }
      return { draft_id: draftId, current_rev: afterRev, deltas: [] }
    },
    async getReceipt(draftId, operationId) {
      calls.getReceipt.push({ draftId, operationId })
      if (handlers.getReceipt) {
        return handlers.getReceipt(draftId, operationId)
      }
      throw new ApiError(404, 'NOT_FOUND', 'receipt not found')
    },
    async publishDraft(entityId, req) {
      calls.publishDraft.push({ entityId, req })
      if (handlers.publishDraft) {
        return handlers.publishDraft(entityId, req)
      }
      return {
        document: {
          entity_id: entityId,
          version: req.expected_document_version + 1,
          content_markdown: 'published',
          summary: req.summary ?? '词条修订',
          created_at: '2026-12-26T08:00:00Z',
        },
      }
    },
    async deleteDraftCAS() {
      return undefined
    },
    connectDraftSocket(draftId, h) {
      calls.wsConnected.push(draftId)
      wsHandlers = h
      return {
        url: `ws://localhost/api/v1/ws?channel=drafts&draft_id=${encodeURIComponent(draftId)}`,
        close() {
          calls.wsClosed += 1
          wsHandlers = null
        },
      }
    },
  }

  return {
    api,
    calls,
    emitWsFrame(frame) {
      wsHandlers?.onFrame?.(frame)
    },
  }
}

const mountedWrappers: VueWrapper[] = []

function mountCmEditor(
  props: Record<string, unknown>,
): VueWrapper<InstanceType<typeof CodeMirrorDraftEditor>> {
  const wrapper = mount(CodeMirrorDraftEditor, {
    props: {
      modelValue: 'Hello world',
      entityId: 'ent:page',
      documentVersion: 1,
      draftId: 'drf_alpha_01',
      draftRev: 1,
      autosaveDebounceMs: 20,
      ...props,
    },
    attachTo: document.body,
  })
  mountedWrappers.push(wrapper)
  return wrapper as unknown as VueWrapper<InstanceType<typeof CodeMirrorDraftEditor>>
}

beforeEach(() => {
  vi.useRealTimers()
  if (typeof Range !== 'undefined' && typeof Range.prototype.getClientRects !== 'function') {
    Range.prototype.getClientRects = () => ({ length: 0, item: () => null, [Symbol.iterator]: function* () {} }) as unknown as DOMRectList
    Range.prototype.getBoundingClientRect = () => new DOMRect(0, 0, 0, 0)
  }
})

afterEach(() => {
  for (const w of mountedWrappers.splice(0)) {
    w.unmount()
  }
  cleanupMounted()
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

describe('CodeMirrorDraftEditor happy paths (Slice 069 §3.1)', () => {
  it('remote_agent_delta_preserves_caret_and_isolated_undo', async () => {
    const server = createFakeCollabServer()
    const wrapper = mountCmEditor({
      modelValue: 'Body text',
      draftRev: 1,
      collabApi: server.api,
      autosaveDebounceMs: 5000,
    })
    await flushPromises()

    const vm = wrapper.vm
    const view = vm.getView()
    expect(view).not.toBeNull()

    // Human types " local" at the end of "Body text" (offset 9 -> 15).
    view!.dispatch({
      changes: { from: 9, to: 9, insert: ' local' },
      selection: { anchor: 15, head: 15 },
    })
    expect(view!.state.doc.toString()).toBe('Body text local')
    expect(view!.state.selection.main.head).toBe(15)

    // Remote Agent inserts exactly 10 UTF-16 characters at offset 0.
    const prefix10 = '[AGENT:01]'
    expect(prefix10.length).toBe(10)
    const remoteDelta: DraftDelta = {
      draft_id: 'drf_alpha_01',
      rev: 2,
      base_rev: 1,
      changes: [{ from: 0, to: 0, insert: prefix10 }],
      editor_principal: 'agent:claude',
      delegation_id: 'dlg_01',
      operation_id: 'op_agent_2',
      created_at: '2026-12-26T08:01:00Z',
    }
    const applied = vm.applyRemoteDelta(remoteDelta)
    expect(applied).toBe(true)

    // Caret shifts smoothly by +10 (15 -> 25) and both edits coexist.
    expect(view!.state.doc.toString()).toBe('[AGENT:01]Body text local')
    expect(view!.state.selection.main.head).toBe(25)
    expect(vm.getSyncedRev()).toBe(2)

    // Pressing Ctrl+Z (local undo) undoes ONLY the human's " local" edit,
    // preserving the Agent's "[AGENT:01]" insertion intact.
    expect(vm.undoLocal()).toBe(true)
    expect(view!.state.doc.toString()).toBe('[AGENT:01]Body text')

    // A second undo cannot undo the Agent's remote insertion.
    vm.undoLocal()
    expect(view!.state.doc.toString()).toBe('[AGENT:01]Body text')
  })

  it('draft_id_copy_and_dual_cas_publish_success', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    })

    let serverDoc = 'Alpha'
    const server = createFakeCollabServer({
      submitDelta: async (draftId, req) => {
        serverDoc = applySpanChangesToText(serverDoc, req.changes)
        return makeDraftResp({
          draft_id: draftId,
          draft_rev: req.expected_rev + 1,
          content_markdown: serverDoc,
        })
      },
    })

    const wrapper = mountCmEditor({
      modelValue: 'Alpha',
      entityId: 'ent:lease-301',
      documentVersion: 7,
      draftId: 'drf_lease_99',
      draftRev: 12,
      collabApi: server.api,
      canPublish: true,
      autosaveDebounceMs: 5000,
    })
    await flushPromises()

    // Status bar shows draft_id and rev; copy button copies draft_id.
    expect(wrapper.get('[data-testid="draft-id-label"]').text()).toBe('drf_lease_99')
    expect(wrapper.get('[data-testid="draft-rev-badge"]').text()).toBe('rev 12')
    await wrapper.get('[data-testid="copy-draft-id-button"]').trigger('click')
    await flushPromises()
    expect(writeText).toHaveBeenCalledWith('drf_lease_99')
    expect(wrapper.get('[data-testid="copy-draft-id-button"]').text()).toBe('已复制')

    // Local edit -> flush delta -> rev advances 12 -> 13.
    const view = wrapper.vm.getView()!
    view.dispatch({
      changes: { from: 5, to: 5, insert: ' Beta' },
      selection: { anchor: 10, head: 10 },
    })
    await wrapper.vm.flushLocalDeltas()
    await flushPromises()

    expect(server.calls.submitDelta).toHaveLength(1)
    expect(server.calls.submitDelta[0].req).toMatchObject({
      expected_rev: 12,
      changes: [{ from: 5, to: 5, insert: ' Beta' }],
    })
    expect(wrapper.get('[data-testid="draft-rev-badge"]').text()).toBe('rev 13')
    expect(wrapper.get('[data-testid="draft-sync-status"]').text()).toContain('已自动同步')

    // Click dual-CAS publish -> sends expected_draft_rev=13 & expected_document_version=7.
    await wrapper.get('[data-testid="dual-cas-publish-button"]').trigger('click')
    await flushPromises()

    expect(server.calls.publishDraft).toHaveLength(1)
    expect(server.calls.publishDraft[0]).toEqual({
      entityId: 'ent:lease-301',
      req: {
        draft_id: 'drf_lease_99',
        expected_draft_rev: 13,
        expected_document_version: 7,
        summary: '词条修订',
      },
    })
    expect(wrapper.emitted('published')).toHaveLength(1)
  })
})

describe('CodeMirrorDraftEditor error paths (CE-16 & CE-18, Slice 069 §3.2)', () => {
  it('410_history_pruned_checks_receipt_before_three_way_merge (CE-18 receipt confirmed -> zero duplicate)', async () => {
    let capturedOpId = ''
    let submitCount = 0
    const server = createFakeCollabServer({
      submitDelta: async (_draftId, req) => {
        submitCount += 1
        capturedOpId = req.operation_id ?? ''
        if (submitCount === 1) {
          // Simulate lost ACK after server actually committed the op!
          throw new ApiError(0, 'NETWORK_ERROR', 'connection dropped before ACK')
        }
        // Subsequent reconnect hits 410 HISTORY_PRUNED with authoritative snapshot.
        throw new ApiError(410, ERR_CODE_HISTORY_PRUNED, 'draft delta history pruned', {
          draft_id: 'drf_ce18',
          draft_rev: 300,
          content_markdown: 'Line 1\nInserted once',
          updated_at: '2026-12-26T08:05:00Z',
          diagnostics: [],
          publishable: true,
          outline: [],
        })
      },
      getReceipt: async (draftId, opId) => {
        expect(opId).toBe(capturedOpId)
        return {
          draft_id: draftId,
          operation_id: opId,
          request_hash: 'sha256:ok',
          result_rev: 300,
          response_json: '{}',
          created_at: '2026-12-26T08:04:00Z',
          expires_at: '2026-12-27T08:04:00Z',
        }
      },
    })

    const wrapper = mountCmEditor({
      modelValue: 'Line 1',
      draftId: 'drf_ce18',
      draftRev: 10,
      collabApi: server.api,
      autosaveDebounceMs: 5000,
    })
    await flushPromises()

    const view = wrapper.vm.getView()!
    view.dispatch({
      changes: { from: 6, to: 6, insert: '\nInserted once' },
    })

    // First submit drops ACK -> opId stays in pendingOperationIds.
    await wrapper.vm.flushLocalDeltas()
    await flushPromises()
    expect(capturedOpId).not.toBe('')

    // Second attempt receives 410 HISTORY_PRUNED -> checks /receipts/{opID} first!
    await wrapper.vm.flushLocalDeltas()
    await flushPromises()

    expect(server.calls.getReceipt).toHaveLength(1)
    expect(server.calls.getReceipt[0].operationId).toBe(capturedOpId)
    // Authoritative text synced directly with ZERO duplicate insertion and no merge banner.
    expect(wrapper.vm.getContent()).toBe('Line 1\nInserted once')
    expect(wrapper.vm.getSyncedRev()).toBe(300)
    expect(wrapper.find('[data-testid="history-pruned-recovery-banner"]').exists()).toBe(false)
    expect(wrapper.emitted('recovery-resolved')?.[0]?.[0]).toMatchObject({
      mode: 'receipt',
      draftRev: 300,
    })
  })

  it('410_history_pruned_checks_receipt_before_three_way_merge (CE-18 receipt missing -> 3-way merge preserves local)', async () => {
    const server = createFakeCollabServer({
      listDeltas: async () => {
        throw new ApiError(410, ERR_CODE_HISTORY_PRUNED, 'draft delta history pruned', {
          draft_id: 'drf_ce18_merge',
          draft_rev: 500,
          content_markdown: 'Header from Agent\nLine 2\nLine 3',
          updated_at: '2026-12-26T08:06:00Z',
          diagnostics: [],
          publishable: true,
          outline: [],
        })
      },
      getReceipt: async () => {
        throw new ApiError(404, 'NOT_FOUND', 'receipt not found')
      },
    })

    const wrapper = mountCmEditor({
      modelValue: 'Header\nLine 2\nLine 3',
      draftId: 'drf_ce18_merge',
      draftRev: 10,
      collabApi: server.api,
      autosaveDebounceMs: 5000,
    })
    await flushPromises()

    // Human edits Line 3 locally while disconnected.
    const view = wrapper.vm.getView()!
    view.dispatch({
      changes: { from: 14, to: 20, insert: 'Line 3 human edit' },
    })

    // Pull deltas hits 410 HISTORY_PRUNED -> opens 3-way merge banner, preserving local input!
    await wrapper.vm.pullRemoteDeltas()
    await flushPromises()

    expect(wrapper.find('[data-testid="history-pruned-recovery-banner"]').exists()).toBe(true)
    expect(wrapper.vm.getContent()).toContain('Line 3 human edit')

    // Applying 3-way merge combines Agent's line 1 and human's line 3 cleanly via PUT CAS.
    await wrapper.get('[data-testid="recovery-apply-merge"]').trigger('click')
    await flushPromises()

    expect(server.calls.putDraftCAS).toHaveLength(1)
    expect(server.calls.putDraftCAS[0]).toMatchObject({
      draftId: 'drf_ce18_merge',
      expectedRev: 500,
      content: 'Header from Agent\nLine 2\nLine 3 human edit',
    })
    expect(wrapper.vm.getContent()).toBe('Header from Agent\nLine 2\nLine 3 human edit')
    expect(wrapper.vm.getSyncedRev()).toBe(501)
    expect(wrapper.find('[data-testid="history-pruned-recovery-banner"]').exists()).toBe(false)
  })

  it('409_stale_draft_revision_on_publish_blocks_silent_overwrite (CE-16)', async () => {
    const server = createFakeCollabServer({
      publishDraft: async () => {
        throw new ApiError(409, ERR_CODE_STALE_DRAFT_REVISION, 'stale draft revision', {
          current_rev: 13,
        })
      },
      getDraftById: async (draftId) =>
        makeDraftResp({
          draft_id: draftId,
          draft_rev: 13,
          content_markdown: 'Confirmed v12 text\nAdded by Agent in v13',
          last_editor_principal: 'agent:claude',
        }),
    })

    const wrapper = mountCmEditor({
      modelValue: 'Confirmed v12 text',
      entityId: 'ent:proc-1',
      documentVersion: 4,
      draftId: 'drf_ce16',
      draftRev: 12,
      collabApi: server.api,
      canPublish: true,
    })
    await flushPromises()

    await wrapper.get('[data-testid="dual-cas-publish-button"]').trigger('click')
    await flushPromises()

    // Must block publish (no 'published' emit) and render diff banner rev 12 -> rev 13.
    expect(wrapper.emitted('published')).toBeUndefined()
    expect(wrapper.emitted('publish-conflict')).toHaveLength(1)
    const banner = wrapper.get('[data-testid="stale-publish-conflict-banner"]')
    expect(banner.text()).toContain('rev 12')
    expect(banner.text()).toContain('rev 13')
    expect(banner.text()).toContain('agent:claude')
    expect(wrapper.get('[data-testid="stale-publish-diff-list"]').text()).toContain(
      'Added by Agent in v13',
    )

    // Clicking "同步最新修订并重新确认" syncs to rev 13 without auto-publishing.
    await wrapper.get('[data-testid="stale-publish-sync-reconfirm"]').trigger('click')
    await flushPromises()
    expect(wrapper.vm.getSyncedRev()).toBe(13)
    expect(wrapper.vm.getContent()).toBe('Confirmed v12 text\nAdded by Agent in v13')
    expect(wrapper.find('[data-testid="stale-publish-conflict-banner"]').exists()).toBe(false)
    expect(server.calls.publishDraft).toHaveLength(1)
  })
})

describe('CodeMirrorDraftEditor_Adversarial (5-Probe Matrix)', () => {
  // Probe 1 (Sibling Entrypoints & Background Loops): covered by "interleaves WS frames, autosave debounce, and unmount teardown cleanly"
  // Probe 2 (Shared Container, Key-Space & Quota Collision): covered by "ignores foreign draft_id WS frames and deduplicates own operation_id echoes"
  // Probe 3 (Independent Oracles & Lifecycle Survival): covered by "wires createDraftCollabApi across real fetch seam and mounts inside WikiEditorPane"
  // Probe 4 (Fault-Rollback Purity, In-Flight Cancellation & Context Switch): covered by "buffers remote deltas during CJK IME composition, isolates draft switch, and preserves local edits on receipt 500"
  // Probe 5 (Zero-Bypass External Seam & Production Assembly): covered by "enforces zero Agent UI controls and boundary-hostile UTF-16/CRLF/surrogate inputs"

  it('Probe 1: interleaves WS frames, autosave debounce, and unmount teardown cleanly', async () => {
    vi.useFakeTimers()
    const server = createFakeCollabServer()
    const wrapper = mountCmEditor({
      modelValue: 'Start',
      draftId: 'drf_p1',
      draftRev: 1,
      collabApi: server.api,
      autosaveDebounceMs: 200,
    })
    await flushPromises()

    // Trigger a local edit (arms debounce timer) and immediately unmount before timer fires.
    wrapper.vm.getView()!.dispatch({
      changes: { from: 5, to: 5, insert: '!' },
    })
    wrapper.unmount()

    await vi.advanceTimersByTimeAsync(500)
    await flushPromises()

    // Debounced timer was cancelled on unmount and WS socket was closed.
    expect(server.calls.submitDelta).toHaveLength(0)
    expect(server.calls.wsClosed).toBe(1)
    vi.useRealTimers()
  })

  it('Probe 2: ignores foreign draft_id WS frames and deduplicates own operation_id echoes', async () => {
    const server = createFakeCollabServer({
      submitDelta: async (draftId, req) =>
        makeDraftResp({
          draft_id: draftId,
          draft_rev: req.expected_rev + 1,
          content_markdown: 'Hello!',
        }),
    })
    const wrapper = mountCmEditor({
      modelValue: 'Hello',
      draftId: 'drf_owner_A',
      draftRev: 1,
      collabApi: server.api,
      autosaveDebounceMs: 5000,
    })
    await flushPromises()

    // Foreign draft frame with same rev space must be ignored completely.
    server.emitWsFrame({
      kind: 'draft_updated',
      draft_id: 'drf_foreign_B',
      draft_rev: 2,
      changes: [{ from: 0, to: 0, insert: 'LEAKED ' }],
      updated_at: '2026-12-26T08:10:00Z',
    })
    await flushPromises()
    expect(wrapper.vm.getContent()).toBe('Hello')
    expect(wrapper.vm.getSyncedRev()).toBe(1)

    // Own edit committed -> WS echoes same operation_id -> must NOT double-apply.
    wrapper.vm.getView()!.dispatch({
      changes: { from: 5, to: 5, insert: '!' },
    })
    await wrapper.vm.flushLocalDeltas()
    await flushPromises()
    const opId = server.calls.submitDelta[0].req.operation_id!

    server.emitWsFrame({
      kind: 'draft_updated',
      draft_id: 'drf_owner_A',
      draft_rev: 2,
      operation_id: opId,
      changes: [{ from: 5, to: 5, insert: '!' }],
      updated_at: '2026-12-26T08:10:01Z',
    })
    await flushPromises()
    expect(wrapper.vm.getContent()).toBe('Hello!')
    expect(wrapper.vm.getSyncedRev()).toBe(2)
  })

  it('Probe 3: wires createDraftCollabApi across real fetch seam and mounts inside WikiEditorPane', async () => {
    const seenRequests: Array<{ url: string; method: string; body?: string }> = []
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      seenRequests.push({
        url,
        method: init?.method ?? 'GET',
        body: typeof init?.body === 'string' ? init.body : undefined,
      })
      if (url.includes('/receipts/')) {
        return new Response(
          JSON.stringify({
            draft_id: 'drf_real',
            operation_id: 'op/special 1',
            request_hash: 'h1',
            result_rev: 4,
            response_json: '{}',
            created_at: '2026-12-26T08:00:00Z',
            expires_at: '2026-12-27T08:00:00Z',
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (url.includes('/publish-draft')) {
        return new Response(
          JSON.stringify({
            document: {
              entity_id: 'ent:page',
              version: 2,
              content_markdown: 'ok',
              summary: 's',
            },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      return new Response(
        JSON.stringify({ draft_id: 'drf_real', current_rev: 4, deltas: [] }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    }) as unknown as typeof fetch

    const client = new EryaApiClient({ fetchImpl: fetchMock })
    const realApi = createDraftCollabApi(client)

    await realApi.listDeltas('drf_real', 3)
    await realApi.getReceipt('drf_real', 'op/special 1')
    await realApi.publishDraft('ent:page', {
      draft_id: 'drf_real',
      expected_draft_rev: 4,
      expected_document_version: 1,
      summary: 'dual-cas',
    })

    expect(seenRequests[0]).toMatchObject({
      method: 'GET',
      url: '/api/v1/drafts/drf_real/deltas?after_rev=3',
    })
    expect(seenRequests[1]).toMatchObject({
      method: 'GET',
      url: '/api/v1/drafts/drf_real/receipts/op%2Fspecial%201',
    })
    expect(seenRequests[2].method).toBe('POST')
    expect(seenRequests[2].url).toBe('/api/v1/wiki/ent%3Apage/publish-draft')
    expect(JSON.parse(seenRequests[2].body!)).toMatchObject({
      draft_id: 'drf_real',
      expected_draft_rev: 4,
      expected_document_version: 1,
    })

    // Real WikiEditorPane mounts CodeMirrorDraftEditor via thin slot replacement.
    const wikiApi = new FakeWikiApi()
    const pane = mountEditor(wikiApi, { wiki: baseWiki(), canGovern: true })
    await flushPromises()
    expect(pane.find('[data-testid="cm6-draft-editor"]').exists()).toBe(true)
    expect(pane.find('.cm-editor').exists()).toBe(true)
  })

  it('Probe 4: buffers remote deltas during CJK IME composition, isolates draft switch, and preserves local edits on receipt 500', async () => {
    const server = createFakeCollabServer()
    const wrapper = mountCmEditor({
      modelValue: '正文',
      draftId: 'drf_ime',
      draftRev: 1,
      collabApi: server.api,
      autosaveDebounceMs: 5000,
    })
    await flushPromises()

    const contentDom = wrapper.vm.getView()!.contentDOM
    // Start Chinese IME composition.
    contentDom.dispatchEvent(new Event('compositionstart'))

    // Remote delta arrives mid-composition -> MUST be buffered, NOT applied immediately!
    const deltaDuringIme: DraftDelta = {
      draft_id: 'drf_ime',
      rev: 2,
      base_rev: 1,
      changes: [{ from: 0, to: 0, insert: '前缀：' }],
      editor_principal: 'agent:claude',
      operation_id: 'op_ime_2',
      created_at: '2026-12-26T08:11:00Z',
    }
    expect(wrapper.vm.applyRemoteDelta(deltaDuringIme)).toBe(false)
    expect(wrapper.vm.getContent()).toBe('正文')

    // End IME composition -> queued remote delta flushes cleanly.
    contentDom.dispatchEvent(new Event('compositionend'))
    await flushPromises()
    expect(wrapper.vm.getContent()).toBe('前缀：正文')
    expect(wrapper.vm.getSyncedRev()).toBe(2)

    // Context switch to another draft resets state with zero leakage.
    await wrapper.setProps({
      entityId: 'ent:other',
      draftId: 'drf_other',
      draftRev: 5,
      modelValue: 'Other doc',
    })
    await flushPromises()
    expect(wrapper.vm.getDraftId()).toBe('drf_other')
    expect(wrapper.vm.getSyncedRev()).toBe(5)
    expect(wrapper.vm.getContent()).toBe('Other doc')

    // Receipt lookup 500 during 410 recovery conservatively preserves local edits (never drops).
    const outcome = await recoverFromHistoryPruned({
      api: {
        getDraftById: async () =>
          makeDraftResp({
            draft_id: 'drf_500',
            draft_rev: 99,
            content_markdown: 'Server line',
          }),
        getReceipt: async () => {
          throw new ApiError(500, 'INTERNAL_ERROR', 'temporary sqlite busy')
        },
      },
      draftId: 'drf_500',
      baseMarkdown: 'Base line',
      localMarkdown: 'Local precious line',
      pendingOperationIds: ['op_uncertain'],
    })
    expect(outcome.kind).toBe('three_way_merge_required')
    if (outcome.kind === 'three_way_merge_required') {
      expect(outcome.localMarkdown).toBe('Local precious line')
      expect(outcome.unconfirmedOperationIds).toEqual(['op_uncertain'])
      expect(outcome.mergedMarkdown).toContain('Local precious line')
    }
  })

  it('Probe 5: enforces zero Agent UI controls and boundary-hostile UTF-16/CRLF/surrogate inputs', async () => {
    const server = createFakeCollabServer()
    const wrapper = mountCmEditor({
      modelValue: '🚀标题\r\n第二行',
      draftId: 'drf_boundary',
      draftRev: 1,
      collabApi: server.api,
      canPublish: true,
    })
    await flushPromises()

    // RED LINE GATE: Zero Agent chat box, prompt input, or AI/Agent action buttons in DOM!
    const htmlLower = wrapper.html().toLowerCase()
    const allButtons = wrapper.findAll('button').map((b) => b.text().toLowerCase())
    const allInputs = wrapper.findAll('input')
    expect(allInputs).toHaveLength(0)
    expect(htmlLower).not.toContain('agent-chat')
    expect(htmlLower).not.toContain('ask-agent')
    expect(htmlLower).not.toContain('prompt-input')
    for (const label of allButtons) {
      expect(label).not.toMatch(/agent|ai|copilot|chat|问|助手|生成/)
    }

    // CRLF normalized to '\n' and UTF-16 surrogate pair ('🚀' = length 2) offset accuracy.
    expect(normalizeLineEndings('a\r\nb\rc')).toBe('a\nb\nc')
    expect(wrapper.vm.getContent()).toBe('🚀标题\n第二行')
    expect('🚀'.length).toBe(2)

    // Remote delta inserting after '🚀' (UTF-16 offset 2) lands cleanly without splitting surrogate.
    const applied = wrapper.vm.applyRemoteDelta({
      draft_id: 'drf_boundary',
      rev: 2,
      base_rev: 1,
      changes: [{ from: 2, to: 2, insert: '·' }],
      editor_principal: 'agent:claude',
      operation_id: 'op_utf16_2',
      created_at: '2026-12-26T08:12:00Z',
    })
    expect(applied).toBe(true)
    expect(wrapper.vm.getContent()).toBe('🚀·标题\n第二行')

    // Three-way merge marks conflicting edits explicitly without losing either side.
    const conflict = threeWayMergeMarkdown('A\nB', 'A\nB-local', 'A\nB-server')
    expect(conflict.hasConflict).toBe(true)
    expect(conflict.merged).toContain('B-local')
    expect(conflict.merged).toContain('B-server')
  })
})

describe('QC Round 1 Regression Matrix (QC-001..QC-014)', () => {
  function deferred<T>() {
    let resolve!: (value: T) => void
    let reject!: (reason?: unknown) => void
    const promise = new Promise<T>((res, rej) => {
      resolve = res
      reject = rej
    })
    return { promise, resolve, reject }
  }

  it('QC-001: normal WikiEditorPane wires existing draft (drf_qc rev 7) and no-draft creation without legacy writes', async () => {
    vi.useFakeTimers()
    const fetchCalls: Array<{ method: string; url: string; body?: unknown }> = []
    const initialDraft = `${baseWiki().content_markdown}\nDraft rev 7`
    let currentDoc = initialDraft
    let currentRev = 7

    const fakeSockets: Array<{
      url: string
      readyState: number
      onopen: ((e: Event) => void) | null
      onclose: ((e: CloseEvent) => void) | null
      onerror: ((e: Event) => void) | null
      onmessage: ((e: MessageEvent) => void) | null
      close: () => void
    }> = []
    class FakeWS {
      readonly url: string
      readyState = 1
      onopen: ((e: Event) => void) | null = null
      onclose: ((e: CloseEvent) => void) | null = null
      onerror: ((e: Event) => void) | null = null
      onmessage: ((e: MessageEvent) => void) | null = null
      constructor(url: string) {
        this.url = url
        fakeSockets.push(this)
      }
      close() {
        this.readyState = 3
      }
    }
    vi.stubGlobal('WebSocket', FakeWS)

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
      fetchCalls.push({ method, url, body })

      if (method === 'POST' && url.includes('/drafts/drf_qc/deltas')) {
        currentDoc = applySpanChangesToText(currentDoc, body.changes)
        currentRev = body.expected_rev + 1
        return new Response(
          JSON.stringify(makeDraftResp({ draft_id: 'drf_qc', draft_rev: currentRev, content_markdown: currentDoc })),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (method === 'POST' && url.includes('/publish-draft')) {
        return new Response(
          JSON.stringify({
            document: {
              entity_id: 'ent:page',
              version: body.expected_document_version + 1,
              content_markdown: currentDoc,
              summary: body.summary ?? '词条修订',
              created_at: '2026-12-26T08:20:00Z',
            },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (method === 'PUT' && url.includes('/api/v1/drafts?entity_id=')) {
        return new Response(
          JSON.stringify(
            makeDraftResp({
              draft_id: 'drf_created',
              draft_rev: 1,
              content_markdown: body.content_markdown,
            }),
          ),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      return new Response(JSON.stringify({ draft_id: 'drf_qc', current_rev: currentRev, deltas: [] }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    })
    vi.stubGlobal('fetch', fetchMock)

    // Case 1: Existing collaborative draft hydrated via normal pane with NO injected collab props.
    const api = new FakeWikiApi({
      getDraft: async () =>
        makeDraftResp({ draft_id: 'drf_qc', draft_rev: 7, content_markdown: initialDraft }),
    })
    const pane = mountEditor(api, { canGovern: true })
    await flushPromises()

    expect(api.calls.getDraft.length).toBeGreaterThan(0)
    expect(pane.get('[data-testid="draft-id-label"]').text()).toBe('drf_qc')
    expect(pane.get('[data-testid="draft-rev-badge"]').text()).toBe('rev 7')
    expect(fakeSockets.length).toBeGreaterThan(0)

    const cmView = EditorView.findFromDOM(pane.get('.cm-content').element as HTMLElement)!
    cmView.dispatch({ changes: { from: cmView.state.doc.length, insert: '!' }, userEvent: 'input.type' })
    await vi.advanceTimersByTimeAsync(700)
    await flushPromises()

    const deltaCall = fetchCalls.find((c) => c.method === 'POST' && c.url.includes('/drafts/drf_qc/deltas'))
    expect(deltaCall).toBeDefined()
    expect(pane.get('[data-testid="draft-rev-badge"]').text()).toBe('rev 8')

    // Observe WS update rev 9 from peer.
    fakeSockets[0].onmessage?.(
      new MessageEvent('message', {
        data: JSON.stringify({
          kind: 'draft_updated',
          draft_id: 'drf_qc',
          draft_rev: 9,
          operation_id: 'op_peer_9',
          changes: [{ from: 0, to: 0, insert: 'Peer:' }],
          updated_at: '2026-12-26T08:21:00Z',
        }),
      }),
    )
    await flushPromises()
    expect(cmView.state.doc.toString()).toBe(`Peer:${initialDraft}!`)
    expect(pane.get('[data-testid="draft-rev-badge"]').text()).toBe('rev 9')

    // Publish through normal pane submit button -> dual-CAS publish with BOTH revisions, ZERO legacy putWiki!
    await pane.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    const pubCall = fetchCalls.find((c) => c.method === 'POST' && c.url.includes('/publish-draft'))
    expect(pubCall?.body).toMatchObject({
      draft_id: 'drf_qc',
      expected_draft_rev: 9,
      expected_document_version: 1,
    })
    expect(api.calls.putWiki).toHaveLength(0)

    // Case 2: No existing draft -> typing auto-creates collab draft and prevents legacy putDraft.
    const apiNoDraft = new FakeWikiApi({
      getDraft: async () => {
        throw new ApiError(404, 'NOT_FOUND', 'no draft')
      },
    })
    const pane2 = mountEditor(apiNoDraft, { canGovern: true })
    await flushPromises()
    const cmView2 = EditorView.findFromDOM(pane2.get('.cm-content').element as HTMLElement)!
    cmView2.dispatch({ changes: { from: cmView2.state.doc.length, insert: '\nnew line' }, userEvent: 'input.type' })
    await vi.advanceTimersByTimeAsync(700)
    await flushPromises()

    expect(pane2.get('[data-testid="draft-id-label"]').text()).toBe('drf_created')
    expect(apiNoDraft.calls.putDraft).toHaveLength(0)
    vi.unstubAllGlobals()
    vi.useRealTimers()
  })

  it('QC-002: Tab in .cm-content opens popover, toolbar Undo/Redo affects real editor preserving remote edits, parent inserts autosave', async () => {
    const api = new FakeWikiApi({
      search: async () => ({
        hits: [
          {
            doc_id: 'ent:hello',
            space_path: '/org/wiki',
            kind: 'ENTITY',
            entity_id: 'ent:hello',
            title: 'Hello Entity',
            snippet: 'hello',
            score: 1,
          },
        ],
      }),
    })
    const pane = mountEditor(api, { canGovern: true })
    await flushPromises()

    const cmContent = pane.get('.cm-content')
    const view = EditorView.findFromDOM(cmContent.element as HTMLElement)!
    view.focus()
    view.dispatch({
      changes: { from: 0, to: view.state.doc.length, insert: '@hello' },
      selection: { anchor: 6 },
      userEvent: 'input.type',
    })
    await flushPromises()

    // Toolbar Undo is enabled after typing in visible CM6 editor!
    const undoBtn = pane.get('[data-testid="editor-undo"]').element as HTMLButtonElement
    expect(undoBtn.disabled).toBe(false)

    // Pressing Tab in .cm-content opens InsertObjectPopover without throwing.
    await cmContent.trigger('keydown', { key: 'Tab' })
    await flushPromises()
    expect(pane.find('[data-testid="insert-object-popover"]').exists()).toBe(true)

    // Finish insertion -> updates visible CM6 editor and restores caret.
    await pane.get('[data-testid="object-result-ent:hello"]').trigger('click')
    await pane.get('[data-testid="insert-mention"]').trigger('click')
    await flushPromises()
    expect(view.state.doc.toString()).toBe('[[entity:ent:hello]]')
    expect(view.state.selection.main.head).toBe('[[entity:ent:hello]]'.length)

    // Toolbar Undo undoes local edit; Redo restores it.
    await pane.get('[data-testid="editor-undo"]').trigger('click')
    await flushPromises()
    expect(view.state.doc.toString()).toBe('@hello')
    await pane.get('[data-testid="editor-redo"]').trigger('click')
    await flushPromises()
    expect(view.state.doc.toString()).toBe('[[entity:ent:hello]]')

    // Parent-driven insertion via modelValue dispatches as local transaction and autosaves via /deltas.
    vi.useFakeTimers()
    const submitDelta = vi.fn(async (_id: string, req: DraftDeltaSubmitReq) =>
      makeDraftResp({ draft_rev: req.expected_rev + 1, content_markdown: 'A[[ent:term]]' }),
    )
    const server = createFakeCollabServer({ submitDelta })
    const cm = mountCmEditor({ modelValue: 'A', collabApi: server.api, autosaveDebounceMs: 100 })
    await cm.setProps({ modelValue: 'A[[ent:term]]' })
    await vi.advanceTimersByTimeAsync(150)
    await flushPromises()
    expect(submitDelta).toHaveBeenCalledTimes(1)
    vi.useRealTimers()
  })

  it('QC-003: partial read-only mode blocks Ctrl+Enter and Undo, then resumes editing after unlocking', async () => {
    const submitDelta = vi.fn(async () => makeDraftResp({ draft_rev: 2 }))
    const server = createFakeCollabServer({ submitDelta })
    const wrapper = mountCmEditor({ modelValue: 'A', collabApi: server.api })
    await flushPromises()

    // Type once while unlocked so Undo history is non-empty.
    wrapper.vm.getView()!.dispatch({ changes: { from: 1, insert: 'B' }, userEvent: 'input.type' })
    expect(wrapper.vm.getContent()).toBe('AB')
    const emittedBeforeLock = wrapper.emitted('update:modelValue')?.length ?? 0

    // Activate partial lock.
    await wrapper.setProps({ disabled: true })
    const dom = wrapper.get('.cm-content')
    await dom.trigger('keydown', { key: 'Enter', ctrlKey: true })
    expect(wrapper.vm.undoLocal()).toBe(false)
    await flushPromises()

    expect(wrapper.vm.getContent()).toBe('AB')
    expect(wrapper.emitted('update:modelValue')?.length ?? 0).toBe(emittedBeforeLock)
    expect(submitDelta).toHaveBeenCalledTimes(0)

    // Unlock and verify editing resumes.
    await wrapper.setProps({ disabled: false })
    wrapper.vm.getView()!.dispatch({ changes: { from: 2, insert: 'C' }, userEvent: 'input.type' })
    expect(wrapper.vm.getContent()).toBe('ABC')
  })

  it('QC-004: WS/pull own rev 2 before HTTP ACK does not double-apply and delayed ACK does not roll back peer rev 3', async () => {
    const ack = deferred<DraftCollabResp>()
    let sentOp = ''
    const server = createFakeCollabServer({
      submitDelta: (_id, req) => {
        sentOp = req.operation_id ?? ''
        return ack.promise
      },
    })
    const wrapper = mountCmEditor({
      modelValue: 'A',
      draftId: 'drf_qc',
      draftRev: 1,
      collabApi: server.api,
      autosaveDebounceMs: 5000,
    })
    await flushPromises()

    wrapper.vm.getView()!.dispatch({ changes: { from: 1, insert: 'x' }, userEvent: 'input.type' })
    const writing = wrapper.vm.flushLocalDeltas()
    expect(sentOp).not.toBe('')

    // Own rev 2 arrives via WS before HTTP POST resolves.
    await wrapper.vm.handleWsFrame({
      kind: 'draft_updated',
      draft_id: 'drf_qc',
      draft_rev: 2,
      operation_id: sentOp,
      changes: [{ from: 1, to: 1, insert: 'x' }],
      updated_at: '2026-12-26T08:10:00Z',
    })
    expect(wrapper.vm.getContent()).toBe('Ax')
    expect(wrapper.vm.getSyncedRev()).toBe(2)

    // Peer rev 3 arrives BEFORE the delayed HTTP ACK for rev 2 resolves.
    await wrapper.vm.handleWsFrame({
      kind: 'draft_updated',
      draft_id: 'drf_qc',
      draft_rev: 3,
      operation_id: 'op_peer_3',
      changes: [{ from: 2, to: 2, insert: 'P' }],
      updated_at: '2026-12-26T08:10:01Z',
    })
    expect(wrapper.vm.getContent()).toBe('AxP')
    expect(wrapper.vm.getSyncedRev()).toBe(3)

    // Delayed HTTP ACK resolves with rev 2 -> must NOT roll back rev 3 or duplicate 'x'!
    ack.resolve(makeDraftResp({ draft_id: 'drf_qc', draft_rev: 2, content_markdown: 'Ax' }))
    await writing
    await flushPromises()

    expect(wrapper.vm.getContent()).toBe('AxP')
    expect(wrapper.vm.getSyncedRev()).toBe(3)
    expect(server.calls.submitDelta).toHaveLength(1)
  })

  it('QC-005: idempotent retry carries exact immutable payload (including original summary) after summary edit', async () => {
    const submitDelta = vi
      .fn()
      .mockRejectedValueOnce(new ApiError(0, 'NETWORK_ERROR', 'lost ACK'))
      .mockResolvedValueOnce(makeDraftResp({ draft_rev: 2, content_markdown: 'Ax', summary: 's1' }))
    const server = createFakeCollabServer({ submitDelta })
    const wrapper = mountCmEditor({
      modelValue: 'A',
      summary: 's1',
      collabApi: server.api,
      autosaveDebounceMs: 5000,
    })
    await flushPromises()

    wrapper.vm.getView()!.dispatch({ changes: { from: 1, insert: 'x' }, userEvent: 'input.type' })
    await wrapper.vm.flushLocalDeltas()
    await wrapper.setProps({ summary: 's2' })
    await wrapper.vm.flushLocalDeltas()

    expect(submitDelta).toHaveBeenCalledTimes(2)
    expect(submitDelta.mock.calls[1][1]).toEqual(submitDelta.mock.calls[0][1])
    expect(submitDelta.mock.calls[1][1].summary).toBe('s1')
    expect(wrapper.vm.getContent()).toBe('Ax')
  })

  it('QC-006: WS reconnects with bounded backoff, cancels on unmount, and catches up on open (including 410)', async () => {
    vi.useFakeTimers()
    const sockets: DraftSocketHandlers[] = []
    let listCall = 0
    const listDeltas = vi.fn(async () => {
      listCall += 1
      if (listCall === 1) {
        return {
          draft_id: 'drf_qc',
          current_rev: 2,
          deltas: [
            {
              draft_id: 'drf_qc',
              rev: 2,
              base_rev: 1,
              operation_id: 'op_peer_2',
              changes: [{ from: 1, to: 1, insert: 'x' }],
              created_at: '2026-12-26T08:10:00Z',
            },
          ],
        }
      }
      throw new ApiError(410, ERR_CODE_HISTORY_PRUNED, 'pruned', {
        draft_id: 'drf_qc',
        draft_rev: 300,
        content_markdown: 'Ax-server',
        updated_at: '2026-12-26T08:11:00Z',
        diagnostics: [],
        publishable: true,
        outline: [],
      })
    })
    const server = createFakeCollabServer({ listDeltas })
    server.api.connectDraftSocket = (_id, h) => {
      sockets.push(h)
      return { url: 'ws://localhost/api/v1/ws?channel=drafts', close() {} }
    }

    const wrapper = mountCmEditor({
      modelValue: 'A',
      draftId: 'drf_qc',
      draftRev: 1,
      collabApi: server.api,
    })
    expect(sockets).toHaveLength(1)

    // Close socket -> reconnects within bounded backoff -> onOpen pulls GET /deltas?after_rev=1!
    sockets[0].onClose?.()
    await vi.advanceTimersByTimeAsync(1500)
    expect(sockets.length).toBeGreaterThan(1)
    sockets.at(-1)!.onOpen?.()
    await flushPromises()
    expect(listDeltas).toHaveBeenCalledWith('drf_qc', 1)
    expect(wrapper.vm.getContent()).toBe('Ax')
    expect(wrapper.vm.getSyncedRev()).toBe(2)

    // Second disconnect + reconnect where GET /deltas returns 410 -> enters recovery cleanly.
    wrapper.vm.getView()!.dispatch({ changes: { from: 2, insert: '-local' }, userEvent: 'input.type' })
    sockets.at(-1)!.onClose?.()
    await vi.advanceTimersByTimeAsync(1500)
    sockets.at(-1)!.onOpen?.()
    await flushPromises()
    expect(wrapper.find('[data-testid="history-pruned-recovery-banner"]').exists()).toBe(true)

    // Unmount cancels any pending reconnect timer.
    const countBeforeUnmount = sockets.length
    sockets.at(-1)!.onClose?.()
    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(35000)
    expect(sockets.length).toBe(countBeforeUnmount)
    vi.useRealTimers()
  })

  it('QC-007: defers remote drain until after CM6 reconciles final IME DOM mutation, preserving caret and local-only undo', async () => {
    const server = createFakeCollabServer()
    const wrapper = mountCmEditor({
      modelValue: 'A',
      draftId: 'drf_ime_qc7',
      draftRev: 1,
      collabApi: server.api,
      autosaveDebounceMs: 5000,
    })
    await flushPromises()

    const view = wrapper.vm.getView()!
    view.focus()
    const line = view.contentDOM.querySelector('.cm-line')!
    const text = line.firstChild!
    const sel = window.getSelection()!
    sel.collapse(text, 1)

    view.contentDOM.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true }))
    wrapper.vm.applyRemoteDelta({
      draft_id: 'drf_ime_qc7',
      rev: 2,
      base_rev: 1,
      operation_id: 'peer',
      changes: [{ from: 0, to: 0, insert: '前' }],
      created_at: '2026-12-26T08:10:00Z',
    })
    text.textContent = 'A中'
    sel.collapse(text, 2)
    view.contentDOM.dispatchEvent(new CompositionEvent('compositionend', { bubbles: true, data: '中' }))
    await flushPromises()

    expect(wrapper.vm.getContent()).toBe('前A中')
    expect(view.state.selection.main.head).toBe(3)
    expect(wrapper.vm.undoLocal()).toBe(true)
    expect(wrapper.vm.getContent()).toBe('前A')
  })

  it('QC-008: 409 missing_deltas buffered during IME does not spin-retry against unchanged rev 1', async () => {
    let submitted = 0
    const server = createFakeCollabServer({
      submitDelta: async (_id, req) => {
        submitted += 1
        if (req.expected_rev === 2) {
          return makeDraftResp({ draft_rev: 3, content_markdown: 'Ayx' })
        }
        if (submitted > 1) {
          throw new ApiError(0, 'NETWORK_ERROR', 'unexpected retry at rev 1')
        }
        throw new ApiError(409, ERR_CODE_STALE_DRAFT_REVISION, 'stale', {
          current_rev: 2,
          missing_deltas: [
            {
              draft_id: 'drf_qc8',
              rev: 2,
              base_rev: 1,
              operation_id: 'peer_2',
              changes: [{ from: 1, to: 1, insert: 'y' }],
              created_at: '2026-12-26T08:10:00Z',
            },
          ],
        })
      },
    })
    const wrapper = mountCmEditor({
      modelValue: 'A',
      draftId: 'drf_qc8',
      draftRev: 1,
      collabApi: server.api,
      autosaveDebounceMs: 5000,
    })
    await flushPromises()

    const dom = wrapper.vm.getView()!.contentDOM
    dom.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true }))
    wrapper.vm.getView()!.dispatch({ changes: { from: 1, insert: 'x' }, userEvent: 'input.type' })
    await wrapper.vm.flushLocalDeltas()
    // Only ONE request while composing; retry deferred until IME drain advances rev to 2!
    expect(submitted).toBe(1)

    dom.dispatchEvent(new CompositionEvent('compositionend', { bubbles: true }))
    await flushPromises()
    await wrapper.vm.flushLocalDeltas()
    await flushPromises()
    expect(wrapper.vm.getContent()).toBe('Ayx')
    expect(wrapper.vm.getSyncedRev()).toBe(3)
  })

  it('QC-009: receipt confirmation for earlier batch preserves later unsent suffix and edits typed during deferred receipt lookup', async () => {
    let sentOp = ''
    const receiptGate = deferred<DraftIdempotencyReceipt>()
    const server = createFakeCollabServer({
      submitDelta: async (_id, req) => {
        sentOp = req.operation_id ?? ''
        throw new ApiError(0, 'NETWORK_ERROR', 'lost ACK')
      },
      listDeltas: async () => {
        throw new ApiError(410, ERR_CODE_HISTORY_PRUNED, 'pruned', {
          draft_id: 'drf_qc9',
          draft_rev: 300,
          content_markdown: 'Ax!',
          updated_at: '2026-12-26T08:10:00Z',
          diagnostics: [],
          publishable: true,
          outline: [],
        })
      },
      getReceipt: () => receiptGate.promise,
    })
    const wrapper = mountCmEditor({
      modelValue: 'A',
      draftId: 'drf_qc9',
      draftRev: 1,
      collabApi: server.api,
      autosaveDebounceMs: 5000,
    })
    await flushPromises()

    // Send 'x', lose ACK, then type 'Y'.
    wrapper.vm.getView()!.dispatch({ changes: { from: 1, insert: 'x' }, userEvent: 'input.type' })
    await wrapper.vm.flushLocalDeltas()
    wrapper.vm.getView()!.dispatch({ changes: { from: 2, insert: 'Y' }, userEvent: 'input.type' })

    const pulling = wrapper.vm.pullRemoteDeltas()
    // Type 'Z' while deferred receipt lookup is still in-flight!
    wrapper.vm.getView()!.dispatch({ changes: { from: 3, insert: 'Z' }, userEvent: 'input.type' })

    receiptGate.resolve({
      draft_id: 'drf_qc9',
      operation_id: sentOp,
      request_hash: 'h',
      result_rev: 2,
      response_json: '{}',
      created_at: '2026-12-26T08:10:00Z',
      expires_at: '2026-12-27T08:10:00Z',
    })
    await pulling
    await flushPromises()

    // 'x' is NOT duplicated, and both 'Y' and 'Z' survive in the editor and recovery panel!
    expect(wrapper.vm.getContent()).toBe('AxYZ')
    expect(wrapper.vm.getContent()).not.toContain('xx')
    expect(wrapper.find('[data-testid="history-pruned-recovery-banner"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="recovery-snapshot-base"]').text()).toContain('Ax')
    expect(wrapper.get('[data-testid="recovery-snapshot-local"]').text()).toContain('AxYZ')
    expect(wrapper.get('[data-testid="recovery-snapshot-server"]').text()).toContain('Ax!')
  })

  it('QC-011: LCS hunk-based threeWayMergeMarkdown handles independent deletions, shifted insertions, and overlapping conflicts', () => {
    expect(threeWayMergeMarkdown('A\nB\nC', 'B\nC', 'A\nC')).toEqual({
      merged: 'C',
      hasConflict: false,
    })
    // Insertion before an independently edited later line merges cleanly without conflict.
    expect(threeWayMergeMarkdown('A\nB\nC', 'NEW\nA\nB\nC', 'A\nB\nC-edited')).toEqual({
      merged: 'NEW\nA\nB\nC-edited',
      hasConflict: false,
    })
    // Overlapping replacement produces conflict markers containing both sides.
    const overlap = threeWayMergeMarkdown('A\nB\nC', 'A\nB-local\nC', 'A\nB-remote\nC')
    expect(overlap.hasConflict).toBe(true)
    expect(overlap.merged).toContain('B-local')
    expect(overlap.merged).toContain('B-remote')
  })

  it('QC-012: recovery preserves live typing, fences async PUT across draft switch, and refreshes on 409 rev 301', async () => {
    // Part A: Typing after recovery panel opens survives keep-local.
    const putDraftCAS = vi.fn(async (_t: unknown, req: { content_markdown: string }) =>
      makeDraftResp({ draft_rev: 301, content_markdown: req.content_markdown }),
    )
    const serverA = createFakeCollabServer({
      listDeltas: async () => {
        throw new ApiError(410, ERR_CODE_HISTORY_PRUNED, 'pruned', {
          draft_id: 'drf_qc12a',
          draft_rev: 300,
          content_markdown: 'server',
          updated_at: '2026-12-26T08:10:00Z',
          diagnostics: [],
          publishable: true,
          outline: [],
        })
      },
      putDraftCAS,
    })
    const wA = mountCmEditor({ modelValue: 'A', draftId: 'drf_qc12a', collabApi: serverA.api })
    wA.vm.getView()!.dispatch({ changes: { from: 1, insert: 'local' }, userEvent: 'input.type' })
    await wA.vm.pullRemoteDeltas()
    await flushPromises()
    wA.vm.getView()!.dispatch({ changes: { from: 6, insert: ' newer' }, userEvent: 'input.type' })
    await wA.get('[data-testid="recovery-keep-local"]').trigger('click')
    await flushPromises()
    expect(wA.vm.getContent()).toBe('Alocal newer')

    // Part B: Prior draft's PUT resolving after draft switch does not mutate new draft.
    const slowPut = deferred<DraftCollabResp>()
    const serverB = createFakeCollabServer({
      listDeltas: async () => {
        throw new ApiError(410, ERR_CODE_HISTORY_PRUNED, 'pruned', {
          draft_id: 'drf_qc12b',
          draft_rev: 300,
          content_markdown: 'server',
          updated_at: '2026-12-26T08:10:00Z',
          diagnostics: [],
          publishable: true,
          outline: [],
        })
      },
      putDraftCAS: () => slowPut.promise,
    })
    const wB = mountCmEditor({ modelValue: 'A', draftId: 'drf_qc12b', collabApi: serverB.api })
    wB.vm.getView()!.dispatch({ changes: { from: 1, insert: 'local' }, userEvent: 'input.type' })
    await wB.vm.pullRemoteDeltas()
    await flushPromises()
    await wB.get('[data-testid="recovery-keep-local"]').trigger('click')
    await wB.setProps({ modelValue: 'other text', draftId: 'drf_other', entityId: 'ent:other', draftRev: 9 })
    slowPut.resolve(makeDraftResp({ draft_id: 'drf_qc12b', draft_rev: 301, content_markdown: 'Alocal' }))
    await flushPromises()
    expect(wB.vm.getContent()).toBe('other text')

    // Part C: 409 rev 301 during recovery PUT refreshes banner to rev 301 while preserving local input.
    const serverC = createFakeCollabServer({
      listDeltas: async () => {
        throw new ApiError(410, ERR_CODE_HISTORY_PRUNED, 'pruned', {
          draft_id: 'drf_qc12c',
          draft_rev: 300,
          content_markdown: 'server',
          updated_at: '2026-12-26T08:10:00Z',
          diagnostics: [],
          publishable: true,
          outline: [],
        })
      },
      putDraftCAS: async () => {
        throw new ApiError(409, ERR_CODE_STALE_DRAFT_REVISION, 'advanced', { current_rev: 301 })
      },
      getDraftById: async () => makeDraftResp({ draft_id: 'drf_qc12c', draft_rev: 301, content_markdown: 'server newer' }),
    })
    const wC = mountCmEditor({ modelValue: 'A', draftId: 'drf_qc12c', collabApi: serverC.api })
    wC.vm.getView()!.dispatch({ changes: { from: 1, insert: 'local' }, userEvent: 'input.type' })
    await wC.vm.pullRemoteDeltas()
    await flushPromises()
    await wC.get('[data-testid="recovery-keep-local"]').trigger('click')
    await flushPromises()
    expect(wC.vm.getContent()).toBe('Alocal')
    expect(wC.get('[data-testid="history-pruned-recovery-banner"]').text()).toContain('301')
    expect(wC.get('[data-testid="recovery-snapshot-server"]').text()).toContain('server newer')
  })

  it('QC-013: clicking Publish before debounce flushes pending edit and publishes rev 2 (never stale rev 1)', async () => {
    let stored = makeDraftResp({ draft_rev: 1, content_markdown: 'A' })
    const server = createFakeCollabServer({
      submitDelta: async (_id, req) => {
        stored = makeDraftResp({
          draft_rev: req.expected_rev + 1,
          content_markdown: applySpanChangesToText(stored.content_markdown, req.changes),
        })
        return stored
      },
      publishDraft: async (entityId, req) => ({
        document: {
          entity_id: entityId,
          version: req.expected_document_version + 1,
          content_markdown: stored.content_markdown,
          summary: req.summary ?? '词条修订',
          created_at: '2026-12-26T08:10:00Z',
        },
      }),
    })
    const wrapper = mountCmEditor({
      modelValue: 'A',
      documentVersion: 5,
      draftId: 'drf_qc13',
      draftRev: 1,
      collabApi: server.api,
      canPublish: true,
      autosaveDebounceMs: 5000,
    })
    await flushPromises()

    wrapper.vm.getView()!.dispatch({ changes: { from: 1, insert: 'x' }, userEvent: 'input.type' })
    await wrapper.get('[data-testid="dual-cas-publish-button"]').trigger('click')
    await flushPromises()

    expect(server.calls.submitDelta).toHaveLength(1)
    expect(server.calls.publishDraft).toHaveLength(1)
    expect(server.calls.publishDraft[0].req).toMatchObject({
      draft_id: 'drf_qc13',
      expected_draft_rev: 2,
      expected_document_version: 5,
    })
    expect(wrapper.emitted('published')?.[0]?.[0]).toMatchObject({
      document: { content_markdown: 'Ax' },
    })
  })

  it('QC-014: failed conflict snapshot GET (500) blocks adoption and publish until real rev 2 Markdown is fetched and reviewed', async () => {
    let fetchAttempt = 0
    const server = createFakeCollabServer({
      publishDraft: async (entityId, req) => {
        if (req.expected_draft_rev === 1) {
          throw new ApiError(409, ERR_CODE_STALE_DRAFT_REVISION, 'stale', { current_rev: 2 })
        }
        return {
          document: {
            entity_id: entityId,
            version: req.expected_document_version + 1,
            content_markdown: 'Real server rev 2',
            summary: req.summary ?? '词条修订',
            created_at: '2026-12-26T08:10:00Z',
          },
        }
      },
      getDraftById: async () => {
        fetchAttempt += 1
        if (fetchAttempt === 1) {
          throw new ApiError(500, 'INTERNAL_ERROR', 'db unavailable')
        }
        return makeDraftResp({
          draft_id: 'drf_qc14',
          draft_rev: 2,
          content_markdown: 'Real server rev 2',
        })
      },
    })
    const wrapper = mountCmEditor({
      modelValue: 'A',
      draftId: 'drf_qc14',
      draftRev: 1,
      collabApi: server.api,
      canPublish: true,
    })
    await flushPromises()

    await wrapper.get('[data-testid="dual-cas-publish-button"]').trigger('click')
    await flushPromises()

    // Snapshot unavailable: no enabled confirm button, publish button disabled, cannot publish rev 2!
    expect(wrapper.find('[data-testid="stale-publish-sync-reconfirm"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="stale-publish-snapshot-unavailable"]').exists()).toBe(true)
    expect((wrapper.get('[data-testid="dual-cas-publish-button"]').element as HTMLButtonElement).disabled).toBe(true)
    expect(wrapper.emitted('published')).toBeUndefined()

    // Retry fetch succeeds -> real rev 2 Markdown shown -> user confirms -> publish succeeds!
    await wrapper.get('[data-testid="stale-publish-retry-fetch"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="stale-publish-diff-list"]').text()).toContain('Real server rev 2')
    await wrapper.get('[data-testid="stale-publish-sync-reconfirm"]').trigger('click')
    await flushPromises()
    expect(wrapper.vm.getContent()).toBe('Real server rev 2')
    expect(wrapper.vm.getSyncedRev()).toBe(2)

    await wrapper.get('[data-testid="dual-cas-publish-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.emitted('published')).toHaveLength(1)
  })
})

describe('QC Round 2 Regression Matrix (QC-016..QC-017)', () => {
  it('QC-016: preserves and autosaves typing entered during initial draft creation handoff', async () => {
    vi.useFakeTimers()
    const initial = baseWiki().content_markdown
    let resolveCreate!: (response: Response) => void
    const createPromise = new Promise<Response>((resolve) => {
      resolveCreate = resolve
    })
    const json = (body: unknown) =>
      new Response(JSON.stringify(body), { headers: { 'content-type': 'application/json' } })

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (init?.method === 'PUT' && url.includes('/drafts?entity_id=')) {
        return createPromise
      }
      if (init?.method === 'POST' && url.includes('/drafts/drf_qc/deltas')) {
        return json({
          draft_id: 'drf_qc',
          draft_rev: 2,
          content_markdown: `${initial}xy`,
          entity_id: 'ent:page',
          owner_user_id: 'user:alice',
          summary: '词条修订',
          updated_at: '2026-12-26T09:00:00Z',
          diagnostics: [],
          outline: [],
          publishable: true,
        })
      }
      return json({ draft_id: 'drf_qc', current_rev: 1, deltas: [] })
    })
    vi.stubGlobal('fetch', fetchMock)
    vi.stubGlobal(
      'WebSocket',
      class {
        readyState = 1
        close() {}
      },
    )

    try {
      const pane = mountEditor(
        new FakeWikiApi({
          getDraft: async () => {
            throw new ApiError(404, 'NOT_FOUND', 'no draft')
          },
        }),
        { canGovern: true },
      )
      await flushPromises()

      const view = EditorView.findFromDOM(pane.get('.cm-content').element as HTMLElement)!
      const type = (insert: string) =>
        view.dispatch({ changes: { from: view.state.doc.length, insert }, userEvent: 'input.type' })

      // Type x and trigger create PUT.
      type('x')
      await vi.advanceTimersByTimeAsync(700)
      const createCall = fetchMock.mock.calls.find(([, init]) => init?.method === 'PUT')
      expect(createCall).toBeDefined()
      expect(JSON.parse(createCall![1]!.body as string).content_markdown).toBe(`${initial}x`)

      // Type y while create PUT is still in-flight, then resolve rev 1 containing x.
      type('y')
      resolveCreate(
        json({
          draft_id: 'drf_qc',
          draft_rev: 1,
          content_markdown: `${initial}x`,
          entity_id: 'ent:page',
          owner_user_id: 'user:alice',
          summary: '词条修订',
          updated_at: '2026-12-26T09:00:00Z',
          diagnostics: [],
          outline: [],
          publishable: true,
        }),
      )
      await flushPromises()

      // Advance debounce -> exactly one POST /deltas with expected_rev=1 and just 'y'!
      await vi.advanceTimersByTimeAsync(700)
      await flushPromises()

      const deltaCalls = fetchMock.mock.calls.filter(
        ([url, init]) => init?.method === 'POST' && String(url).includes('/drafts/drf_qc/deltas'),
      )
      expect(deltaCalls).toHaveLength(1)
      expect(JSON.parse(deltaCalls[0][1]!.body as string)).toMatchObject({
        expected_rev: 1,
        changes: [{ from: initial.length + 1, to: initial.length + 1, insert: 'y' }],
      })
      expect(view.state.doc.toString()).toBe(`${initial}xy`)
      expect(pane.get('[data-testid="draft-rev-badge"]').text()).toBe('rev 2')
    } finally {
      vi.unstubAllGlobals()
      vi.useRealTimers()
    }
  })

  it('QC-017: failed recovery snapshot refresh (409 + GET 500) blocks adoption/merge until retry GET returns rev 301 text', async () => {
    let getAttempt = 0
    const put = vi.fn(async () => {
      throw new ApiError(409, ERR_CODE_STALE_DRAFT_REVISION, 'advanced', { current_rev: 301 })
    })
    const get = vi.fn(async () => {
      getAttempt += 1
      if (getAttempt === 1) {
        throw new ApiError(500, 'INTERNAL_ERROR', 'GET failed')
      }
      return makeDraftResp({
        draft_id: 'drf_qc',
        draft_rev: 301,
        content_markdown: 'distinct server text at rev 301',
      })
    })
    const server = createFakeCollabServer({
      listDeltas: async () => {
        throw new ApiError(410, ERR_CODE_HISTORY_PRUNED, 'pruned', {
          draft_id: 'drf_qc',
          draft_rev: 300,
          content_markdown: 'server at 300',
          updated_at: '2026-12-26T09:00:00Z',
          diagnostics: [],
          publishable: true,
          outline: [],
        })
      },
      putDraftCAS: put,
      getDraftById: get,
    })

    const w = mountCmEditor({
      modelValue: 'A',
      draftId: 'drf_qc',
      draftRev: 1,
      collabApi: server.api,
      autosaveDebounceMs: 60000,
    })
    await flushPromises()

    w.vm.getView()!.dispatch({ changes: { from: 1, insert: 'local' }, userEvent: 'input.type' })
    await w.vm.pullRemoteDeltas()
    await flushPromises()

    await w.get('[data-testid="recovery-keep-local"]').trigger('click')
    await flushPromises()

    expect(put).toHaveBeenCalledTimes(1)
    expect(get).toHaveBeenCalledWith('drf_qc')

    // Snapshot unavailable: adoption/merge actions are gated, Alocal remains, rev 301 is NOT synced, no second PUT.
    expect(w.find('[data-testid="recovery-snapshot-unavailable"]').exists()).toBe(true)
    expect(w.find('[data-testid="recovery-use-server"]').exists()).toBe(false)
    expect(w.find('[data-testid="recovery-apply-merge"]').exists()).toBe(false)
    expect(w.vm.getContent()).toBe('Alocal')
    expect(w.vm.getSyncedRev()).not.toBe(301)
    expect(put).toHaveBeenCalledTimes(1)

    // Retry GET succeeds with distinct rev 301 text -> only rev 301 text is shown and adopted!
    await w.get('[data-testid="recovery-retry-fetch"]').trigger('click')
    await flushPromises()
    expect(w.get('[data-testid="recovery-snapshot-server"]').text()).toContain(
      'distinct server text at rev 301',
    )
    expect(w.get('[data-testid="recovery-snapshot-server"]').text()).not.toContain('server at 300')

    await w.get('[data-testid="recovery-use-server"]').trigger('click')
    await flushPromises()
    expect(w.vm.getContent()).toBe('distinct server text at rev 301')
    expect(w.vm.getSyncedRev()).toBe(301)
  })
})
