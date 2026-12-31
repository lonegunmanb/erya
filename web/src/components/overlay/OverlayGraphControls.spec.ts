import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, EryaApiClient } from '../../api/client'
import { HttpOverlayApi, type OverlayApi, type OverlayItemOp, type OverlayMeta } from '../../api/overlay'
import OverlayControlDrawer from './OverlayControlDrawer.vue'
import OverlayGraphToolbar from './OverlayGraphToolbar.vue'
import { OverlayUndoStack, buildTombstoneOp, resetOverlayControlSessions } from './overlayUndoStack'

const overlay: OverlayMeta = {
  overlay_id: 'ov-101',
  title: 'Control contract',
  space_path: '/markets/us-sec',
  status: 'DRAFT',
  current_rev: 3,
  description_markdown: 'Working description',
  description_version: 7,
}

type RecordedCall = { url: string; method: string; body?: string }
function response(body: unknown = {}, status = 200): Response {
  return { ok: true, status, text: async () => status === 204 ? '' : JSON.stringify(body) } as unknown as Response
}
function makeApi(fetchResponse: Response = response()) {
  const calls: RecordedCall[] = []
  const fetchImpl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    calls.push({ url: String(input), method: init?.method ?? 'GET', body: init?.body as string | undefined })
    return fetchResponse
  }) as unknown as typeof fetch
  const api = new HttpOverlayApi(new EryaApiClient({ fetchImpl, getCredentials: () => undefined }))
  return { api, calls }
}
const op = (entityId: string): OverlayItemOp => ({
  op: 'UPSERT',
  item_key: `ENTITY_REG:${entityId}`,
  item: {
    kind: 'ENTITY_REG',
    entity_reg: {
      entity_id: entityId,
      object_kind: 'entity',
      owner_space_path: overlay.space_path,
    },
  },
})
const bodyOf = (call: RecordedCall): unknown => JSON.parse(call.body ?? '{}')

const VALID_OBJECT_KINDS = ['entity', 'type', 'event', 'process_definition', 'process_instance'] as const
const VALID_TOMBSTONE_TARGET_KINDS = ['OBSERVATION', 'CLAIM', 'MENTION_LINK', 'TOMBSTONE'] as const

interface DecodedOverlayItemOp {
  op: 'UPSERT' | 'DELETE'
  item_key: string
  item?: Record<string, unknown>
}

function decodeOverlayItemOp(raw: unknown): DecodedOverlayItemOp {
  if (!raw || typeof raw !== 'object') throw new ApiError(400, 'INVALID_INPUT', 'op must be an object')
  const record = raw as Record<string, unknown>
  const kind = String(record.op ?? '')
  if (kind !== 'UPSERT' && kind !== 'DELETE') {
    throw new ApiError(400, 'INVALID_INPUT', `unknown overlay item operation: ${kind}`)
  }
  const itemKey = typeof record.item_key === 'string' ? record.item_key.trim() : ''
  if (kind === 'DELETE') {
    if (itemKey === '') throw new ApiError(400, 'INVALID_INPUT', 'overlay delete has no item key')
    return { op: 'DELETE', item_key: itemKey }
  }
  const item = record.item
  if (!item || typeof item !== 'object') throw new ApiError(400, 'INVALID_INPUT', 'overlay upsert has no item')
  const itemRecord = item as Record<string, unknown>
  const itemKind = String(itemRecord.kind ?? '')
  let canonicalKey = ''
  switch (itemKind) {
    case 'ENTITY_REG': {
      const reg = itemRecord.entity_reg as Record<string, unknown> | undefined
      if (!reg || typeof reg !== 'object') throw new ApiError(400, 'INVALID_INPUT', 'entity_reg payload missing')
      const entityId = String(reg.entity_id ?? '')
      const owner = String(reg.owner_space_path ?? '')
      const objectKind = String(reg.object_kind ?? '')
      if (!entityId) throw new ApiError(400, 'INVALID_INPUT', 'entity_id required')
      if (!owner) throw new ApiError(400, 'INVALID_INPUT', 'owner_space_path required')
      if (!VALID_OBJECT_KINDS.includes(objectKind as typeof VALID_OBJECT_KINDS[number])) {
        throw new ApiError(400, 'INVALID_INPUT', `invalid object_kind: ${objectKind}`)
      }
      canonicalKey = `ENTITY_REG:${entityId}`
      break
    }
    case 'TOMBSTONE': {
      const tomb = itemRecord.tombstone as Record<string, unknown> | undefined
      if (!tomb || typeof tomb !== 'object') throw new ApiError(400, 'INVALID_INPUT', 'tombstone payload missing')
      const id = String(tomb.id ?? '')
      const targetId = String(tomb.target_id ?? '')
      const targetKind = String(tomb.target_kind ?? '')
      const reason = String(tomb.reason ?? '')
      const author = tomb.author as Record<string, unknown> | undefined
      if (!id || !targetId || !reason) throw new ApiError(400, 'INVALID_INPUT', 'tombstone fields required')
      if (!VALID_TOMBSTONE_TARGET_KINDS.includes(targetKind as typeof VALID_TOMBSTONE_TARGET_KINDS[number])) {
        throw new ApiError(400, 'INVALID_INPUT', `invalid tombstone target_kind: ${targetKind}`)
      }
      if (!author || !String(author.identity_id ?? '')) throw new ApiError(400, 'INVALID_INPUT', 'tombstone author required')
      canonicalKey = `TOMBSTONE:${id}`
      break
    }
    case 'PEER_LINK_PROPOSE': {
      const req = itemRecord.peer_link_propose as Record<string, unknown> | undefined
      if (!req || typeof req !== 'object') throw new ApiError(400, 'INVALID_INPUT', 'peer_link_propose payload missing')
      const linkId = String(req.link_id ?? '')
      if (!linkId) throw new ApiError(400, 'INVALID_INPUT', 'peer link_id required')
      if (!String(req.source_entity_id ?? '') || !String(req.target_entity_id ?? '') || !String(req.predicate ?? '')) {
        throw new ApiError(400, 'INVALID_INPUT', 'peer link endpoints required')
      }
      canonicalKey = `PEER_LINK_PROPOSE:${linkId}`
      break
    }
    case 'PEER_LINK_REVOKE': {
      const req = itemRecord.peer_link_revoke as Record<string, unknown> | undefined
      if (!req || typeof req !== 'object') throw new ApiError(400, 'INVALID_INPUT', 'peer_link_revoke payload missing')
      const linkId = String(req.link_id ?? '')
      if (!linkId || !String(req.reason ?? '')) throw new ApiError(400, 'INVALID_INPUT', 'peer link revoke fields required')
      canonicalKey = `PEER_LINK_REVOKE:${linkId}`
      break
    }
    default:
      throw new ApiError(400, 'INVALID_INPUT', `unknown overlay item kind: ${itemKind}`)
  }
  if (itemKey !== '' && itemKey !== canonicalKey) {
    throw new ApiError(400, 'INVALID_INPUT', `upsert key ${itemKey} does not match payload key ${canonicalKey}`)
  }
  return { op: 'UPSERT', item_key: itemKey || canonicalKey, item: itemRecord }
}

function decodeWorkingBody(body: unknown): DecodedOverlayItemOp[] {
  if (!body || typeof body !== 'object' || !Array.isArray((body as { ops?: unknown }).ops)) {
    throw new ApiError(400, 'INVALID_INPUT', 'ops array required')
  }
  return ((body as { ops: unknown[] }).ops).map(decodeOverlayItemOp)
}

type RoutedResponse = (call: RecordedCall) => Response | undefined
function makeRoutedApi(route: RoutedResponse) {
  const calls: RecordedCall[] = []
  const fetchImpl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const call: RecordedCall = {
      url: String(input),
      method: init?.method ?? 'GET',
      body: init?.body as string | undefined,
    }
    calls.push(call)
    const routed = route(call)
    if (routed) return routed
    if (call.method === 'DELETE') return response({}, 204)
    return response({})
  }) as unknown as typeof fetch
  const api = new HttpOverlayApi(new EryaApiClient({ fetchImpl, getCredentials: () => undefined }))
  return { api, calls }
}

const mounted: Array<{ unmount: () => void }> = []
afterEach(() => {
  for (const wrapper of mounted.splice(0)) wrapper.unmount()
  document.body.innerHTML = ''
  resetOverlayControlSessions()
  vi.restoreAllMocks()
})

describe('Slice 101 overlay graph controls', () => {
  it('clears working rows with DELETE and leaves no PUT phantom when the normalized buffer is empty', async () => {
    const { api, calls } = makeApi()
    const stack = new OverlayUndoStack(api, overlay.overlay_id)

    await stack.syncWorkingOps([])

    expect(calls).toEqual([
      { url: '/api/v1/overlays/ov-101/working', method: 'DELETE', body: undefined },
    ])
    expect(stack.workingOps).toEqual([])
    expect(stack.workingCount).toBe(0)
  })

  it('rebuilds the working buffer as DELETE followed by PUT of only the remaining operations', async () => {
    const { api, calls } = makeApi()
    const stack = new OverlayUndoStack(api, overlay.overlay_id)
    const first = op('ent-first')

    await stack.syncWorkingOps([first])

    expect(calls.map(({ method, url }) => [method, url])).toEqual([
      ['DELETE', '/api/v1/overlays/ov-101/working'],
      ['PUT', '/api/v1/overlays/ov-101/working'],
    ])
    expect(bodyOf(calls[1])).toEqual({ ops: [first] })
    expect(stack.workingOps).toEqual([first])
    expect(stack.workingCount).toBe(1)
  })

  it('replaces rather than appends working operations after a partial undo', async () => {
    const { api, calls } = makeApi()
    const stack = new OverlayUndoStack(api, overlay.overlay_id)
    const first = op('ent-first')
    const undone = op('ent-undone')
    await stack.syncWorkingOps([first, undone])
    calls.length = 0

    await stack.syncWorkingOps([first])

    expect(calls.map(({ method }) => method)).toEqual(['DELETE', 'PUT'])
    expect(bodyOf(calls[1])).toEqual({ ops: [first] })
    expect(JSON.stringify(bodyOf(calls[1]))).not.toContain('ent-undone')
    expect(stack.workingCount).toBe(1)
  })

  it('reset clears undo, redo, and working state together', () => {
    const api = {
      discardOverlayWorking: vi.fn(async () => undefined),
      putOverlayWorking: vi.fn(async () => undefined),
    } as unknown as Pick<OverlayApi, 'discardOverlayWorking' | 'putOverlayWorking'>
    const stack = new OverlayUndoStack(api, overlay.overlay_id)
    stack.undoStack.push(op('undo'))
    stack.redoStack.push(op('redo'))
    stack.workingOps = [op('working')]
    stack.workingCount = 1

    stack.reset()

    expect(stack.undoStack).toEqual([])
    expect(stack.redoStack).toEqual([])
    expect(stack.workingOps).toEqual([])
    expect(stack.workingCount).toBe(0)
  })

  it('serializes Checkpoint, working-inclusive Dry-Run, description CAS, anchored comments, and rollback', async () => {
    const { api, calls } = makeApi()
    await api.checkpointOverlay(overlay.overlay_id, { expected_overlay_rev: 3, summary: 'checkpoint' })
    await api.evalOverlay(overlay.overlay_id, { include_working: true })
    await api.updateOverlayDescription(overlay.overlay_id, {
      expected_description_version: 7,
      description_markdown: 'Updated description',
    })
    await api.addOverlayComment(overlay.overlay_id, { body: 'Review this node', anchor_ref: 'entity:ent-nmtc' })
    await api.rollbackOverlay(overlay.overlay_id, { expected_overlay_rev: 4, target_rev: 2, summary: 'restore v2' })

    expect(calls.map(({ method, url }) => [method, url])).toEqual([
      ['POST', '/api/v1/overlays/ov-101/checkpoint'],
      ['POST', '/api/v1/overlays/ov-101/eval'],
      ['PATCH', '/api/v1/overlays/ov-101/description'],
      ['POST', '/api/v1/overlays/ov-101/comments'],
      ['POST', '/api/v1/overlays/ov-101/rollback'],
    ])
    expect(bodyOf(calls[0])).toEqual({ expected_overlay_rev: 3, summary: 'checkpoint' })
    expect(bodyOf(calls[1])).toEqual({ include_working: true })
    expect(bodyOf(calls[2])).toEqual({ expected_description_version: 7, description_markdown: 'Updated description' })
    expect(bodyOf(calls[3])).toEqual({ body: 'Review this node', anchor_ref: 'entity:ent-nmtc' })
    expect(bodyOf(calls[4])).toEqual({ expected_overlay_rev: 4, target_rev: 2, summary: 'restore v2' })
  })

  it('preserves the six Apply error identities and their HTTP status at the API boundary', async () => {
    const cases = [
      [409, 'OVERLAY_HAS_UNCOMMITTED_WORKING'],
      [409, 'STALE_OVERLAY_REVISION'],
      [409, 'OVERLAY_CONFLICT'],
      [409, 'OVERLAY_TERMINAL'],
      [403, 'OVERLAY_REVIEW_REQUIRED'],
      [422, 'PRINCIPLE_CARD_APPLY_UNSUPPORTED'],
    ] as const

    for (const [status, code] of cases) {
      const { api } = makeApi({
        ok: false,
        status,
        text: async () => JSON.stringify({ code, message: `backend: ${code}` }),
      } as unknown as Response)
      const apply = api.applyOverlay(overlay.overlay_id, { expected_overlay_rev: 3 })
      await expect(apply).rejects.toBeInstanceOf(ApiError)
      await expect(apply).rejects.toMatchObject({
        status,
        code,
        message: `backend: ${code}`,
      })
    }
  })

  it('keeps the typed toolbar and 390px drawer mount contracts', () => {
    const toolbar = mount(OverlayGraphToolbar, { props: { overlay } })
    const drawer = mount(OverlayControlDrawer, { props: { overlay } })
    mounted.push(toolbar, drawer)

    expect(toolbar.get('[data-testid="overlay-graph-toolbar"]').element).toBeDefined()
    expect(drawer.get('[data-testid="overlay-control-drawer"]').attributes('style')).toContain('390px')
  })

  it('undo_redo_syncs_working_buffer_and_checkpoint_appends_revision', async () => {
    const revisions = [
      { rev: 1, parent_rev: 0, summary: 'init', author_principal: { display_name: '林知夏', kind: 'HUMAN' }, created_at: '2026-12-29T09:14:20Z', item_count: 2 },
      { rev: 2, parent_rev: 1, summary: 'v2', author_principal: { display_name: '林知夏', kind: 'HUMAN' }, created_at: '2026-12-29T09:28:00Z', item_count: 1 },
      { rev: 3, parent_rev: 2, summary: 'v3', author_principal: { display_name: '林知夏', kind: 'HUMAN' }, created_at: '2026-12-29T09:42:00Z', item_count: 1 },
    ]
    const { api, calls } = makeRoutedApi(({ url, method }) => {
      if (url.endsWith('/revisions') && method === 'GET') return response(revisions)
      if (url.endsWith('/comments') && method === 'GET') return response({ comments: [] })
      if (url.endsWith('/checkpoint') && method === 'POST') {
        return response({
          rev: 4,
          parent_rev: 3,
          summary: 'checkpoint',
          item_count: 1,
          author_principal: { display_name: '林知夏', kind: 'HUMAN' },
          created_at: '2026-12-31T09:00:00Z',
        })
      }
      return undefined
    })
    const stack = new OverlayUndoStack(api, overlay.overlay_id)
    stack.undoStack.push(op('ent-nmtc'))
    stack.workingOps = [op('ent-nmtc')]
    stack.workingCount = 1
    const toolbar = mount(OverlayGraphToolbar, { props: { overlay, api, stack } })
    const drawer = mount(OverlayControlDrawer, { props: { overlay, api, stack } })
    mounted.push(toolbar, drawer)
    await flushPromises()
    document.body.append(toolbar.element, drawer.element)

    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('有 1 项暂存改动')
    calls.length = 0
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'z', ctrlKey: true, bubbles: true }))
    await flushPromises()

    expect(stack.workingCount).toBe(0)
    expect(stack.undoStack).toEqual([])
    expect(stack.redoStack).toHaveLength(1)
    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('✓ 已存档 · 与 v3 一致')
    expect(toolbar.get('[data-testid="overlay-discard-working"]').attributes('disabled')).toBeDefined()
    expect(calls.map(({ method, url }) => [method, url])).toEqual([
      ['DELETE', '/api/v1/overlays/ov-101/working'],
    ])
    calls.length = 0

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'y', ctrlKey: true, bubbles: true }))
    await flushPromises()
    expect(stack.workingCount).toBe(1)
    expect(calls.map(({ method }) => method)).toEqual(['DELETE', 'PUT'])
    expect(bodyOf(calls[1])).toEqual({ ops: [op('ent-nmtc')] })
    calls.length = 0

    await toolbar.find('[data-testid="overlay-checkpoint"]').trigger('click')
    await toolbar.find('[data-testid="overlay-checkpoint-summary"]').setValue('checkpoint')
    await toolbar.find('[data-testid="overlay-checkpoint-confirm"]').trigger('click')
    await flushPromises()

    expect(stack.workingCount).toBe(0)
    expect(stack.undoStack).toEqual([])
    expect(calls.map(({ method, url }) => [method, url])).toContainEqual([
      'POST',
      '/api/v1/overlays/ov-101/checkpoint',
    ])
    const checkpointCall = calls.find(({ url }) => url.endsWith('/checkpoint'))
    expect(bodyOf(checkpointCall as RecordedCall)).toEqual({ expected_overlay_rev: 3, summary: 'checkpoint' })
    expect(drawer.text()).toContain('v4')
    expect(drawer.text()).toContain('v3')
    expect(drawer.get('[data-testid="overlay-tab-versions"]').classes()).toContain('active')
    expect(drawer.get('[data-testid="overlay-revision-v4"]').text()).toContain('当前版本')
  })

  it('ignores Ctrl+Z in inputs and supports keyboard redo outside editors', async () => {
    const { api } = makeRoutedApi(() => undefined)
    const stack = new OverlayUndoStack(api, overlay.overlay_id)
    stack.undoStack.push(op('ent-nmtc'))
    stack.workingOps = [op('ent-nmtc')]
    stack.workingCount = 1
    const toolbar = mount(OverlayGraphToolbar, { props: { overlay, api, stack } })
    mounted.push(toolbar)
    document.body.append(toolbar.element)

    expect(toolbar.find('[data-testid="overlay-undo"]').attributes('disabled')).toBeUndefined()

    const editor = document.createElement('textarea')
    document.body.append(editor)
    editor.focus()
    editor.dispatchEvent(new KeyboardEvent('keydown', { key: 'z', ctrlKey: true, bubbles: true }))
    await flushPromises()
    expect(stack.workingCount).toBe(1)
    expect(stack.undoStack).toHaveLength(1)
    expect(toolbar.find('[data-testid="overlay-undo"]').attributes('disabled')).toBeUndefined()

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'z', ctrlKey: true, bubbles: true }))
    await flushPromises()
    expect(stack.workingCount).toBe(0)
    expect(toolbar.find('[data-testid="overlay-undo"]').attributes('disabled')).toBeDefined()

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'y', ctrlKey: true, bubbles: true }))
    await flushPromises()
    expect(stack.workingCount).toBe(1)
    expect(toolbar.text()).toContain('重做')

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'z', ctrlKey: true, bubbles: true }))
    await flushPromises()
    expect(stack.workingCount).toBe(0)
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'z', metaKey: true, shiftKey: true, bubbles: true }))
    await flushPromises()
    expect(stack.workingCount).toBe(1)
  })

  it('dryrun_inline_banner_and_drawer_anchored_comments_and_rollback', async () => {
    const overlayV4: OverlayMeta = { ...overlay, current_rev: 4 }
    const initialComments = [
      {
        comment_id: 'c1',
        body: 'Existing review thread',
        anchor_ref: 'entity:ent-nmtc',
        resolved: false,
        author_principal: { display_name: '林知夏', kind: 'HUMAN' },
        created_at: '2026-12-30T09:30:00Z',
      },
    ]
    const revisions = [
      { rev: 1, summary: 'v1', author_principal: { display_name: '林知夏', kind: 'HUMAN' }, created_at: '2026-12-29T09:14:20Z' },
      { rev: 2, summary: 'v2', author_principal: { display_name: '林知夏', kind: 'HUMAN' }, created_at: '2026-12-29T09:28:00Z' },
      { rev: 3, summary: 'v3', author_principal: { display_name: '林知夏', kind: 'HUMAN' }, created_at: '2026-12-29T09:42:00Z' },
      { rev: 4, summary: 'v4', author_principal: { display_name: '林知夏', kind: 'HUMAN' }, created_at: '2026-12-29T10:00:00Z' },
    ]
    let commentSeq = 1
    const { api, calls } = makeRoutedApi(({ url, method, body }) => {
      if (url.endsWith('/comments') && method === 'GET') return response({ comments: initialComments })
      if (url.endsWith('/comments') && method === 'POST') {
        const parsed = JSON.parse(body ?? '{}') as Record<string, unknown>
        commentSeq += 1
        return response({
          comment_id: `c${commentSeq}`,
          body: parsed.body,
          anchor_ref: parsed.anchor_ref,
          parent_comment_id: parsed.parent_comment_id,
          resolved: false,
          author_principal: { display_name: '林知夏', kind: 'HUMAN' },
          created_at: '2026-12-31T09:00:00Z',
        }, 201)
      }
      if (url.includes('/comments/') && url.endsWith('/resolve') && method === 'POST') {
        return response({ resolved: true })
      }
      if (url.endsWith('/revisions') && method === 'GET') return response(revisions)
      if (url.endsWith('/eval') && method === 'POST') {
        return response({
          fact_status_diff: [
            { status: 'ADDED', fact: 'risk(alpha)' },
            { status: 'ADDED', fact: 'risk(beta)' },
            { status: 'REMOVED', fact: 'old(alpha)' },
          ],
          warnings: [],
          static_diagnostics: [],
          truncated: true,
          truncation_reason: 'EVAL_FACT_LIMIT_EXCEEDED',
        })
      }
      if (url.endsWith('/rollback') && method === 'POST') {
        const parsed = JSON.parse(body ?? '{}') as Record<string, unknown>
        return response({
          rev: 5,
          parent_rev: 4,
          restored_from_rev: parsed.target_rev,
          summary: parsed.summary,
          author_principal: { display_name: '林知夏', kind: 'HUMAN' },
          created_at: '2026-12-31T09:10:00Z',
        })
      }
      return undefined
    })
    const stack = new OverlayUndoStack(api, overlayV4.overlay_id)
    stack.undoStack.push(op('ent-nmtc'))
    stack.workingOps = [op('ent-nmtc')]
    stack.workingCount = 1
    const toolbar = mount(OverlayGraphToolbar, { props: { overlay: overlayV4, api, stack } })
    const drawer = mount(OverlayControlDrawer, {
      props: { overlay: overlayV4, selectedNodeId: 'ent-nmtc', api, stack },
    })
    mounted.push(toolbar, drawer)
    await flushPromises()

    await toolbar.find('[data-testid="overlay-dryrun"]').trigger('click')
    await flushPromises()
    const evalCall = calls.find(({ url }) => url.endsWith('/eval'))
    expect(evalCall).toBeDefined()
    expect(bodyOf(evalCall as RecordedCall)).toEqual({ include_working: true })
    expect(toolbar.element.querySelector('.dryrun-banner')).not.toBeNull()
    expect(toolbar.text()).toContain('新增 2 条')
    expect(toolbar.text()).toContain('撤回 1 条')
    expect(toolbar.text()).toContain('结果已截断')
    await toolbar.find('[data-testid="overlay-dryrun-dismiss"]').trigger('click')
    expect(toolbar.element.querySelector('.dryrun-banner')).toBeNull()

    await drawer.find('[data-testid="overlay-tab-comments"]').trigger('click')
    expect(drawer.get('[data-testid="overlay-comment-count"]').text()).toBe('1')
    await drawer.find('[data-testid="overlay-comment-body"]').setValue('Review this node')
    await drawer.find('[data-testid="overlay-comment-submit"]').trigger('click')
    await flushPromises()
    const commentPost = calls.find(({ url, method }) => url.endsWith('/comments') && method === 'POST')
    expect(commentPost).toBeDefined()
    expect(bodyOf(commentPost as RecordedCall)).toEqual({
      body: 'Review this node',
      anchor_ref: 'entity:ent-nmtc',
    })
    expect(drawer.get('[data-testid="overlay-comment-count"]').text()).toBe('2')

    await drawer.find('[data-testid="overlay-comment-anchor-c1"]').trigger('click')
    expect(drawer.emitted('focus-entity')?.at(-1)).toEqual(['ent-nmtc'])

    await drawer.find('[data-testid="overlay-comment-resolve-c2"]').trigger('click')
    await flushPromises()
    expect(drawer.get('[data-testid="overlay-comment-count"]').text()).toBe('1')
    expect(drawer.text()).toContain('重新打开')

    await drawer.find('[data-testid="overlay-tab-versions"]').trigger('click')
    await drawer.find('[data-testid="overlay-rollback-v2"]').trigger('click')
    expect(drawer.text()).toContain('回档将清空当前未存档暂存改动')
    await drawer.find('[data-testid="overlay-rollback-confirm"]').trigger('click')
    await flushPromises()
    const rollbackCall = calls.find(({ url }) => url.endsWith('/rollback'))
    expect(rollbackCall).toBeDefined()
    expect(bodyOf(rollbackCall as RecordedCall)).toMatchObject({ expected_overlay_rev: 4, target_rev: 2 })
    expect(stack.undoStack).toEqual([])
    expect(stack.redoStack).toEqual([])
    expect(stack.workingCount).toBe(0)
    expect(drawer.text()).toContain('v5')
    expect(drawer.text()).toContain('回档自 v2')
  })

  it('apply_handles_all_six_backend_error_codes', async () => {
    const cases = [
      [409, 'OVERLAY_HAS_UNCOMMITTED_WORKING', '保存描图版本'],
      [409, 'STALE_OVERLAY_REVISION', '刷新最新版'],
      [409, 'OVERLAY_CONFLICT', '冲突'],
      [409, 'OVERLAY_TERMINAL', '已结束'],
      [403, 'OVERLAY_REVIEW_REQUIRED', '提交审批'],
      [422, 'PRINCIPLE_CARD_APPLY_UNSUPPORTED', '不支持'],
    ] as const

    for (const [status, code, guidance] of cases) {
      resetOverlayControlSessions()
      const { api, calls } = makeRoutedApi(({ url, method }) => {
        if (url.endsWith('/apply') && method === 'POST') {
          return {
            ok: false,
            status,
            text: async () => JSON.stringify({
              code,
              message: `backend: ${code}`,
              details: code === 'OVERLAY_CONFLICT'
                ? { conflicts: [{ entity_id: 'entity:alpha', reason: 'base changed' }] }
                : undefined,
            }),
          } as unknown as Response
        }
        if (url.endsWith('/submit-review') && method === 'POST') {
          return response({ ...overlay, status: 'PENDING_REVIEW' })
        }
        return undefined
      })
      const stack = new OverlayUndoStack(api, overlay.overlay_id)
      const toolbar = mount(OverlayGraphToolbar, { props: { overlay, api, stack } })
      mounted.push(toolbar)
      await flushPromises()

      await toolbar.find('[data-testid="overlay-apply"]').trigger('click')
      await toolbar.find('[data-testid="overlay-apply-confirm"]').trigger('click')
      await flushPromises()

      const text = toolbar.text()
      expect(text).toContain(code)
      expect(text).toContain(guidance)
      if (code === 'OVERLAY_CONFLICT') {
        expect(toolbar.find('[data-testid="overlay-conflict-list"]').exists()).toBe(true)
        expect(text).toContain('entity:alpha')
      }
      if (code === 'OVERLAY_REVIEW_REQUIRED') {
        await toolbar.find('[data-testid="overlay-submit-review"]').trigger('click')
        await flushPromises()
        const reviewCall = calls.find(({ url }) => url.endsWith('/submit-review'))
        expect(reviewCall).toBeDefined()
        expect(bodyOf(reviewCall as RecordedCall)).toEqual({ expected_overlay_rev: 3 })
      }
      if (code === 'STALE_OVERLAY_REVISION') {
        expect(toolbar.find('[data-testid="overlay-refresh-latest"]').exists()).toBe(true)
      }
    }
  })

  it('drawer_description_uses_cas_and_revision_list_is_newest_first', async () => {
    const overlayV4: OverlayMeta = { ...overlay, current_rev: 4 }
    const revisions = [
      { rev: 1, summary: 'v1', author_principal: { display_name: '林知夏', kind: 'HUMAN' }, created_at: '2026-12-29T09:14:20Z' },
      { rev: 2, summary: 'v2', author_principal: { display_name: '林知夏', kind: 'HUMAN' }, created_at: '2026-12-29T09:28:00Z' },
      { rev: 3, summary: 'v3', author_principal: { display_name: '林知夏', kind: 'HUMAN' }, created_at: '2026-12-29T09:42:00Z' },
      { rev: 4, summary: 'v4', author_principal: { display_name: '林知夏', kind: 'HUMAN' }, created_at: '2026-12-29T10:00:00Z' },
    ]
    const { api, calls } = makeRoutedApi(({ url, method }) => {
      if (url.endsWith('/revisions') && method === 'GET') return response(revisions)
      if (url.endsWith('/comments') && method === 'GET') return response({ comments: [] })
      if (url.endsWith('/description') && method === 'PATCH') {
        return response({ ...overlayV4, description_markdown: 'Updated description', description_version: 8 })
      }
      return undefined
    })
    const drawer = mount(OverlayControlDrawer, { props: { overlay: overlayV4, api } })
    mounted.push(drawer)
    await flushPromises()

    expect(drawer.text()).toContain('描图说明')
    expect(drawer.text()).toContain('Working description')
    await drawer.find('[data-testid="overlay-description-edit"]').trigger('click')
    await drawer.find('[data-testid="overlay-description-input"]').setValue('Updated description')
    await drawer.find('[data-testid="overlay-description-save"]').trigger('click')
    await flushPromises()

    const patchCall = calls.find(({ url, method }) => url.endsWith('/description') && method === 'PATCH')
    expect(patchCall).toBeDefined()
    expect(bodyOf(patchCall as RecordedCall)).toEqual({
      expected_description_version: 7,
      description_markdown: 'Updated description',
    })
    expect(drawer.text()).toContain('Updated description')

    await drawer.find('[data-testid="overlay-tab-versions"]').trigger('click')
    const versionsText = drawer.get('.versions-list').text()
    expect(drawer.text()).toContain('描图说明')
    expect(versionsText.indexOf('v4')).toBeLessThan(versionsText.indexOf('v3'))
    expect(versionsText.indexOf('v3')).toBeLessThan(versionsText.indexOf('v2'))
    expect(versionsText.indexOf('v2')).toBeLessThan(versionsText.indexOf('v1'))
    expect(drawer.get('[data-testid="overlay-revision-v4"]').text()).toContain('当前版本')
  })

  it('TestOverlayGraphControls_Adversarial', async () => {
    // Probe 1: sibling UI actions (dry-run, comments, rollback) while graph state changes are covered above.
    // Probe 2: empty, one-op, and partial-undo buffers verify exact working key-space and payload.
    // Probe 3: independent fetch recorder checks wire methods, URLs, and JSON instead of stack telemetry.
    // Probe 4: reset checks undo/redo/working cleanup; rollback warning/reset covered by drawer tests.
    // Probe 5: HttpOverlayApi + EryaApiClient exercise production JSON/fetch serialization boundaries.
    const { api, calls } = makeRoutedApi(() => undefined)
    const stack = new OverlayUndoStack(api, overlay.overlay_id)
    const first = op('ent-first')
    const second = op('ent-second')
    stack.undoStack.push(first, second)
    stack.workingOps = [first, second]
    stack.workingCount = 2
    const toolbar = mount(OverlayGraphToolbar, { props: { overlay, api, stack } })
    mounted.push(toolbar)
    document.body.append(toolbar.element)
    calls.length = 0

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'z', ctrlKey: true, bubbles: true }))
    await flushPromises()

    expect(calls.map(({ method, url }) => [method, url])).toEqual([
      ['DELETE', '/api/v1/overlays/ov-101/working'],
      ['PUT', '/api/v1/overlays/ov-101/working'],
    ])
    expect(bodyOf(calls[1])).toEqual({ ops: [first] })
    expect(JSON.stringify(bodyOf(calls[1]))).not.toContain('ent-second')
    expect(stack.workingCount).toBe(1)
    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('有 1 项暂存改动')
  })

  it('QC-001: emits canonical UPSERT/DELETE ops accepted by the production contract decoder', async () => {
    const decoded: DecodedOverlayItemOp[] = []
    const { api, calls } = makeRoutedApi(({ url, method, body }) => {
      if (url.endsWith('/working') && method === 'PUT') {
        try {
          decoded.push(...decodeWorkingBody(JSON.parse(body ?? '{}')))
          return response({ ok: true })
        } catch (error) {
          const apiError = error as ApiError
          return {
            ok: false,
            status: 400,
            text: async () => JSON.stringify({ code: apiError.code, message: apiError.message }),
          } as unknown as Response
        }
      }
      return undefined
    })
    const stack = new OverlayUndoStack(api, overlay.overlay_id, overlay.space_path)
    const toolbar = mount(OverlayGraphToolbar, { props: { overlay, api, stack } })
    mounted.push(toolbar)
    await toolbar.find('[data-testid="overlay-create-node"]').trigger('click')
    await toolbar.find('[data-testid="overlay-new-node-name"]').setValue('Alpha Node')
    await toolbar.find('[data-testid="overlay-new-node-object-kind"]').setValue('entity')
    await toolbar.find('[data-testid="overlay-new-node-entity-kind"]').setValue('Organization')
    await toolbar.find('[data-testid="overlay-new-node-submit"]').trigger('click')
    await flushPromises()

    expect(toolbar.find('[data-testid="overlay-apply-error"]').exists()).toBe(false)
    const created = decoded.at(-1) as DecodedOverlayItemOp
    expect(created.op).toBe('UPSERT')
    expect(created.item_key).toMatch(/^ENTITY_REG:ent-/)
    expect(created.item).toMatchObject({
      kind: 'ENTITY_REG',
      entity_reg: {
        entity_id: created.item_key.slice('ENTITY_REG:'.length),
        object_kind: 'entity',
        owner_space_path: overlay.space_path,
      },
    })

    await stack.retractEdge({
      entityId: 'ent-shared',
      edgeKey: 'ent-shared->ent-a:rel_a',
      reason: 'retract edge a',
    })
    await stack.proposePeerLink({
      linkId: 'pl-1',
      fromEntity: 'ent-a',
      toEntity: 'ent-b',
      predicate: 'linked_to',
      targetSpacePath: '/legal/contracts',
    })
    await stack.revokePeerLink({
      linkId: 'pl-1',
      fromEntity: 'ent-a',
      toEntity: 'ent-b',
      predicate: 'linked_to',
      reason: 'revoke peer link',
    })
    await stack.removeNode('ent-a')

    const finalOps = decoded.slice(-5)
    expect(finalOps.map((entry) => entry.op)).toEqual(['UPSERT', 'UPSERT', 'UPSERT', 'UPSERT', 'DELETE'])
    expect(finalOps[1]).toMatchObject({
      item_key: 'TOMBSTONE:ent-shared->ent-a:rel_a',
      item: {
        kind: 'TOMBSTONE',
        tombstone: {
          id: 'ent-shared->ent-a:rel_a',
          target_kind: 'CLAIM',
          target_id: 'ent-shared->ent-a:rel_a',
          reason: 'retract edge a',
        },
      },
    })
    expect(finalOps[2]).toMatchObject({
      item_key: 'PEER_LINK_PROPOSE:pl-1',
      item: {
        kind: 'PEER_LINK_PROPOSE',
        peer_link_propose: {
          link_id: 'pl-1',
          source_space_path: overlay.space_path,
          source_entity_id: 'ent-a',
          target_space_path: '/legal/contracts',
          target_entity_id: 'ent-b',
          predicate: 'linked_to',
        },
      },
    })
    expect(finalOps[3]).toMatchObject({
      item_key: 'PEER_LINK_REVOKE:pl-1',
      item: {
        kind: 'PEER_LINK_REVOKE',
        peer_link_revoke: { link_id: 'pl-1', reason: 'revoke peer link' },
      },
    })
    expect(finalOps[4]).toEqual({ op: 'DELETE', item_key: 'ENTITY_REG:ent-a' })
    expect(calls.filter(({ url, method }) => url.endsWith('/working') && method === 'PUT').length).toBeGreaterThanOrEqual(5)
  })

  it('QC-002: hydrates server working count from OverlayMeta and supports discard', async () => {
    const { api, calls } = makeRoutedApi(() => undefined)
    const serverOverlay: OverlayMeta = { ...overlay, working_item_count: 2, has_working_changes: true }
    const toolbar = mount(OverlayGraphToolbar, { props: { overlay: serverOverlay, api } })
    mounted.push(toolbar)
    await flushPromises()

    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('有 2 项暂存改动')
    const discardButton = toolbar.get('[data-testid="overlay-discard-working"]')
    expect(discardButton.attributes('disabled')).toBeUndefined()
    await discardButton.trigger('click')
    await flushPromises()

    expect(calls).toContainEqual({
      url: '/api/v1/overlays/ov-101/working',
      method: 'DELETE',
      body: undefined,
    })
    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('✓ 已存档 · 与 v3 一致')
    expect(toolbar.get('[data-testid="overlay-discard-working"]').attributes('disabled')).toBeDefined()
  })

  it('QC-002: remount with a nonempty working-op fixture lets Undo remove only the selected op', async () => {
    const { api, calls } = makeRoutedApi(() => undefined)
    const first = op('ent-first')
    const second = op('ent-second')
    const stack = new OverlayUndoStack(api, overlay.overlay_id, overlay.space_path)
    stack.hydrateWorkingOps([first, second])
    const serverOverlay: OverlayMeta = { ...overlay, working_item_count: 2, has_working_changes: true }
    const toolbar = mount(OverlayGraphToolbar, { props: { overlay: serverOverlay, api, stack } })
    mounted.push(toolbar)
    await flushPromises()

    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('有 2 项暂存改动')
    calls.length = 0
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'z', ctrlKey: true, bubbles: true }))
    await flushPromises()

    expect(stack.workingOps).toEqual([first])
    expect(stack.workingCount).toBe(1)
    expect(calls.map(({ method }) => method)).toEqual(['DELETE', 'PUT'])
    expect(bodyOf(calls[1])).toEqual({ ops: [first] })
  })

  it('QC-003: tombstones for the same entity but different edges keep distinct identities', async () => {
    const { api, calls } = makeRoutedApi(() => undefined)
    const stack = new OverlayUndoStack(api, overlay.overlay_id, overlay.space_path)
    const first = buildTombstoneOp({
      entityId: 'ent-shared',
      edgeKey: 'ent-shared->ent-a:rel_a',
      reason: 'retract a',
    })
    const second = buildTombstoneOp({
      entityId: 'ent-shared',
      edgeKey: 'ent-shared->ent-b:rel_b',
      reason: 'retract b',
    })
    expect(first.item_key).not.toBe(second.item_key)
    stack.hydrateWorkingOps([first, second])
    calls.length = 0

    const restored = await stack.restoreEdge({
      entityId: 'ent-shared',
      edgeKey: 'ent-shared->ent-a:rel_a',
      reason: 'retract a',
    })

    expect(restored).toEqual(first)
    expect(stack.workingOps).toEqual([second])
    expect(stack.workingCount).toBe(1)
    expect(calls.map(({ method }) => method)).toEqual(['DELETE', 'PUT'])
    expect(bodyOf(calls[1])).toEqual({ ops: [second] })
    expect(JSON.stringify(bodyOf(calls[1]))).not.toContain('rel_a')
  })

  it('QC-004: every create-node ObjectKind option is domain-valid and persists object_kind', async () => {
    const expectedKinds = ['entity', 'type', 'event', 'process_definition', 'process_instance']
    for (const kind of expectedKinds) {
      resetOverlayControlSessions()
      const decoded: DecodedOverlayItemOp[] = []
      const { api } = makeRoutedApi(({ url, method, body }) => {
        if (url.endsWith('/working') && method === 'PUT') {
          try {
            decoded.push(...decodeWorkingBody(JSON.parse(body ?? '{}')))
            return response({ ok: true })
          } catch (error) {
            const apiError = error as ApiError
            return {
              ok: false,
              status: 400,
              text: async () => JSON.stringify({ code: apiError.code, message: apiError.message }),
            } as unknown as Response
          }
        }
        return undefined
      })
      const stack = new OverlayUndoStack(api, overlay.overlay_id, overlay.space_path)
      const toolbar = mount(OverlayGraphToolbar, { props: { overlay, api, stack } })
      mounted.push(toolbar)
      await toolbar.find('[data-testid="overlay-create-node"]').trigger('click')
      const optionValues = toolbar
        .findAll('[data-testid="overlay-new-node-object-kind"] option')
        .map((option) => option.element.getAttribute('value'))
      expect(optionValues).toEqual(expectedKinds)
      await toolbar.find('[data-testid="overlay-new-node-name"]').setValue(`Node ${kind}`)
      await toolbar.find('[data-testid="overlay-new-node-object-kind"]').setValue(kind)
      await toolbar.find('[data-testid="overlay-new-node-entity-kind"]').setValue('Organization')
      await toolbar.find('[data-testid="overlay-new-node-submit"]').trigger('click')
      await flushPromises()

      expect(toolbar.find('[data-testid="overlay-apply-error"]').exists()).toBe(false)
      const created = decoded.at(-1) as DecodedOverlayItemOp
      expect(created.op).toBe('UPSERT')
      expect(created.item_key).toMatch(/^ENTITY_REG:/)
      expect((created.item?.entity_reg as Record<string, unknown>).object_kind).toBe(kind)
    }
  })

  it('QC-005: unresolved badge counts unresolved replies under a resolved root', async () => {
    const comments = [
      {
        comment_id: 'root-1',
        body: 'Resolved root',
        resolved: true,
        author_principal: { display_name: '林知夏', kind: 'HUMAN' },
        created_at: '2026-12-30T09:30:00Z',
      },
      {
        comment_id: 'reply-1',
        parent_comment_id: 'root-1',
        body: 'Still open reply',
        resolved: false,
        author_principal: { display_name: '林知夏', kind: 'HUMAN' },
        created_at: '2026-12-30T09:31:00Z',
      },
    ]
    const { api, calls } = makeRoutedApi(({ url, method }) => {
      if (url.endsWith('/comments') && method === 'GET') return response({ comments })
      if (url.includes('/comments/') && url.endsWith('/resolve') && method === 'POST') return response({ resolved: true })
      if (url.endsWith('/revisions') && method === 'GET') return response([])
      return undefined
    })
    const drawer = mount(OverlayControlDrawer, { props: { overlay, api } })
    mounted.push(drawer)
    await flushPromises()
    await drawer.find('[data-testid="overlay-tab-comments"]').trigger('click')

    expect(drawer.get('[data-testid="overlay-comment-count"]').text()).toBe('1')
    await drawer.find('[data-testid="overlay-comment-reply-resolve-reply-1"]').trigger('click')
    await flushPromises()
    expect(calls.some(({ url, method }) => url.endsWith('/comments/reply-1/resolve') && method === 'POST')).toBe(true)
    expect(drawer.get('[data-testid="overlay-comment-count"]').text()).toBe('0')
  })

  it('QC-006: failed PUT after DELETE restores the previous buffer and retry succeeds', async () => {
    let putFailuresRemaining = 1
    const { api, calls } = makeRoutedApi(({ url, method }) => {
      if (url.endsWith('/working') && method === 'PUT' && putFailuresRemaining > 0) {
        putFailuresRemaining -= 1
        return {
          ok: false,
          status: 500,
          text: async () => JSON.stringify({ code: 'INTERNAL_ERROR', message: 'transient PUT failure' }),
        } as unknown as Response
      }
      return undefined
    })
    const first = op('ent-first')
    const second = op('ent-second')
    const stack = new OverlayUndoStack(api, overlay.overlay_id, overlay.space_path)
    stack.hydrateWorkingOps([first])
    const toolbar = mount(OverlayGraphToolbar, { props: { overlay, api, stack } })
    mounted.push(toolbar)
    await flushPromises()
    calls.length = 0

    await expect(stack.pushOp(second)).rejects.toBeDefined()
    expect(stack.workingOps).toEqual([first])
    expect(stack.workingCount).toBe(1)
    expect(stack.undoStack).toEqual([first])
    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('有 1 项暂存改动')
    expect(calls.map(({ method }) => method)).toEqual(['DELETE', 'PUT', 'PUT'])
    expect(bodyOf(calls[2])).toEqual({ ops: [first] })

    calls.length = 0
    await stack.pushOp(second)
    expect(stack.workingOps).toEqual([first, second])
    expect(stack.workingCount).toBe(2)
    expect(calls.map(({ method }) => method)).toEqual(['DELETE', 'PUT'])
    expect(bodyOf(calls[1])).toEqual({ ops: [first, second] })
  })

  it('QC-006: failed tombstone restore recovers the pre-edit buffer before retry', async () => {
    const edgeA = { edgeKey: 'ent-base->ent-a:rel', targetId: 'claim-a' }
    const edgeB = { edgeKey: 'ent-base->ent-b:rel', targetId: 'claim-b' }
    const before = [buildTombstoneOp(edgeA), buildTombstoneOp(edgeB)]
    const remote = new Map(before.map((entry) => [String(entry.item_key), entry]))
    let failNextPut = true
    const { api } = makeRoutedApi(({ url, method, body }) => {
      if (!url.endsWith('/working')) return undefined
      if (method === 'DELETE') {
        remote.clear()
        return response({}, 204)
      }
      if (method === 'PUT') {
        if (failNextPut) {
          failNextPut = false
          return {
            ok: false,
            status: 503,
            text: async () => JSON.stringify({ code: 'INTERNAL_ERROR', message: 'transient PUT failure' }),
          } as unknown as Response
        }
        const parsed = JSON.parse(body ?? '{}') as { ops?: OverlayItemOp[] }
        for (const entry of parsed.ops ?? []) remote.set(String(entry.item_key), entry)
        return response({})
      }
      return undefined
    })
    const stack = new OverlayUndoStack(api, overlay.overlay_id, overlay.space_path)
    stack.hydrateWorkingOps(before)

    await expect(stack.restoreEdge(edgeA)).rejects.toBeDefined()
    expect([...remote.values()]).toEqual(before)
    expect(stack.workingOps).toEqual(before)
    expect(stack.workingCount).toBe(2)
    expect(stack.syncPending).toBe(false)

    const restored = await stack.restoreEdge(edgeA)
    expect(restored).toEqual(before[0])
    expect([...remote.values()]).toEqual([before[1]])
    expect(stack.workingOps).toEqual([before[1]])
    expect(stack.undoStack).toEqual([before[1]])
  })

  it('QC-006: double PUT failure retains an unsynced recovery buffer and blocks checkpoint until retry', async () => {
    const first = op('ent-a')
    const second = op('ent-b')
    const remote = new Map([[String(first.item_key), first]])
    let allowPut = false
    const { api, calls } = makeRoutedApi(({ url, method, body }) => {
      if (!url.endsWith('/working')) return undefined
      if (method === 'DELETE') {
        remote.clear()
        return response({}, 204)
      }
      if (method === 'PUT') {
        if (!allowPut) {
          return {
            ok: false,
            status: 503,
            text: async () => JSON.stringify({ code: 'INTERNAL_ERROR', message: 'transient PUT failure' }),
          } as unknown as Response
        }
        const parsed = JSON.parse(body ?? '{}') as { ops?: OverlayItemOp[] }
        for (const entry of parsed.ops ?? []) remote.set(String(entry.item_key), entry)
        return response({})
      }
      return undefined
    })
    const stack = new OverlayUndoStack(api, overlay.overlay_id, overlay.space_path)
    stack.hydrateWorkingOps([first])
    const toolbar = mount(OverlayGraphToolbar, { props: { overlay, api, stack } })
    mounted.push(toolbar)
    await flushPromises()
    calls.length = 0

    await expect(stack.pushOp(second)).rejects.toBeDefined()
    expect(stack.syncPending).toBe(true)
    expect(stack.hasUnsyncedChanges).toBe(true)
    expect(stack.unsyncedWorkingOps).toEqual([first])
    expect(stack.workingOps).toEqual([first])
    expect(stack.workingCount).toBe(1)
    expect(stack.undoStack).toEqual([first])
    expect(remote.size).toBe(0)
    expect(calls.map(({ method }) => method)).toEqual(['DELETE', 'PUT', 'PUT'])
    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('有 1 项暂存改动')
    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('尚未同步')
    expect(toolbar.get('[data-testid="overlay-checkpoint"]').attributes('disabled')).toBeDefined()
    expect(toolbar.get('[data-testid="overlay-apply"]').attributes('disabled')).toBeDefined()
    expect(toolbar.find('[data-testid="overlay-retry-working-sync"]').exists()).toBe(true)
    await toolbar.get('[data-testid="overlay-checkpoint"]').trigger('click')
    expect(calls.some(({ url }) => url.endsWith('/checkpoint'))).toBe(false)

    allowPut = true
    calls.length = 0
    await toolbar.get('[data-testid="overlay-retry-working-sync"]').trigger('click')
    await flushPromises()
    expect(stack.syncPending).toBe(false)
    expect(stack.workingOps).toEqual([first])
    expect([...remote.values()]).toEqual([first])
    expect(calls.map(({ method }) => method)).toEqual(['DELETE', 'PUT'])
    expect(toolbar.find('[data-testid="overlay-retry-working-sync"]').exists()).toBe(false)
    expect(toolbar.get('[data-testid="overlay-checkpoint"]').attributes('disabled')).toBeUndefined()
  })

  it('QC-007: nested replies expose resolve and reopen controls wired to the reply ID', async () => {
    const comments = [
      {
        comment_id: 'root-1',
        body: 'Root',
        resolved: false,
        author_principal: { display_name: '林知夏', kind: 'HUMAN' },
        created_at: '2026-12-30T09:30:00Z',
      },
      {
        comment_id: 'reply-1',
        parent_comment_id: 'root-1',
        body: 'Reply',
        resolved: false,
        author_principal: { display_name: '林知夏', kind: 'HUMAN' },
        created_at: '2026-12-30T09:31:00Z',
      },
    ]
    const { api, calls } = makeRoutedApi(({ url, method }) => {
      if (url.endsWith('/comments') && method === 'GET') return response({ comments })
      if (url.includes('/comments/') && url.endsWith('/resolve') && method === 'POST') return response({ resolved: true })
      if (url.endsWith('/revisions') && method === 'GET') return response([])
      return undefined
    })
    const drawer = mount(OverlayControlDrawer, { props: { overlay, api } })
    mounted.push(drawer)
    await flushPromises()
    await drawer.find('[data-testid="overlay-tab-comments"]').trigger('click')

    expect(drawer.get('[data-testid="overlay-comment-count"]').text()).toBe('2')
    await drawer.find('[data-testid="overlay-comment-reply-resolve-reply-1"]').trigger('click')
    await flushPromises()
    expect(calls.some(({ url, method }) => url.endsWith('/comments/reply-1/resolve') && method === 'POST')).toBe(true)
    expect(drawer.get('[data-testid="overlay-comment-count"]').text()).toBe('1')
    expect(drawer.find('[data-testid="overlay-comment-reply-reopen-reply-1"]').exists()).toBe(true)

    await drawer.find('[data-testid="overlay-comment-reply-reopen-reply-1"]').trigger('click')
    await flushPromises()
    expect(calls.filter(({ url, method }) => url.endsWith('/comments/reply-1/resolve') && method === 'POST')).toHaveLength(2)
    expect(drawer.get('[data-testid="overlay-comment-count"]').text()).toBe('2')
  })

  it('QC-008: overlapping Undo actions serialize without resurrecting a staged item', async () => {
    const [a, b] = [op('ent-a'), op('ent-b')]
    const remote = new Map([[String(a.item_key), a], [String(b.item_key), b]])
    let beginPut: () => void = () => undefined
    let releasePut: () => void = () => undefined
    const firstPutBegan = new Promise<void>((resolve) => { beginPut = resolve })
    const firstPutMayFinish = new Promise<void>((resolve) => { releasePut = resolve })
    let queue = Promise.resolve()
    let isFirstPut = true
    const fetchImpl = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      const method = init?.method ?? 'GET'
      const request = queue.then(async () => {
        if (method === 'DELETE') remote.clear()
        if (method === 'PUT') {
          if (isFirstPut) {
            isFirstPut = false
            beginPut()
            await firstPutMayFinish
          }
          const parsed = JSON.parse((init?.body as string) ?? '{}') as { ops?: OverlayItemOp[] }
          for (const entry of parsed.ops ?? []) remote.set(String(entry.item_key), entry)
        }
        return response({}, method === 'DELETE' ? 204 : 200)
      })
      queue = request.then(() => undefined)
      return request
    }) as unknown as typeof fetch
    const api = new HttpOverlayApi(new EryaApiClient({ fetchImpl, getCredentials: () => undefined }))
    const stack = new OverlayUndoStack(api, overlay.overlay_id, overlay.space_path)
    stack.hydrateWorkingOps([a, b])

    const first = stack.undo()
    await firstPutBegan
    const second = stack.undo()
    const both = Promise.allSettled([first, second])
    releasePut()
    const [firstResult, secondResult] = await both

    expect(firstResult).toEqual({ status: 'fulfilled', value: b })
    expect(secondResult).toEqual({ status: 'fulfilled', value: a })
    expect([...remote.values()]).toEqual([])
    expect(stack.workingOps).toEqual([])
    expect(stack.undoStack).toEqual([])
  })

  it('QC-009: metadata count mismatch invalidates partial hydration and blocks writes until discard', async () => {
    const [a, b, c] = [op('ent-a'), op('ent-b'), op('ent-c')]
    const remote = new Map([[String(a.item_key), a]])
    const { api, calls } = makeRoutedApi(({ url, method, body }) => {
      if (url.endsWith(`/overlays/${overlay.overlay_id}`) && method === 'GET') {
        return response({ ...overlay, working_item_count: remote.size, has_working_changes: remote.size > 0 })
      }
      if (url.endsWith('/working')) {
        if (method === 'DELETE') {
          remote.clear()
          return response({}, 204)
        }
        if (method === 'PUT') {
          const parsed = JSON.parse(body ?? '{}') as { ops?: OverlayItemOp[] }
          for (const entry of parsed.ops ?? []) remote.set(String(entry.item_key), entry)
          return response({})
        }
      }
      return undefined
    })
    const stack = new OverlayUndoStack(api, overlay.overlay_id, overlay.space_path)
    stack.hydrateWorkingOps([a])
    stack.hydrateFromMeta(await api.getOverlay(overlay.overlay_id))
    await api.putOverlayWorking(overlay.overlay_id, [b])
    const refreshed = await api.getOverlay(overlay.overlay_id)
    stack.hydrateFromMeta(refreshed)

    expect(stack.workingHydrated).toBe(false)
    expect(stack.workingCount).toBe(2)
    const toolbar = mount(OverlayGraphToolbar, { props: { overlay: refreshed, api, stack } })
    mounted.push(toolbar)
    await flushPromises()
    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('有 2 项暂存改动')
    const discardButton = toolbar.get('[data-testid="overlay-discard-working"]')
    expect(discardButton.attributes('disabled')).toBeUndefined()

    calls.length = 0
    await expect(stack.pushOp(c)).rejects.toMatchObject({ code: 'OVERLAY_WORKING_NOT_HYDRATED' })
    await expect(stack.undo()).rejects.toMatchObject({ code: 'OVERLAY_WORKING_NOT_HYDRATED' })
    expect(calls).toEqual([])
    expect(remote.get(String(b.item_key))).toEqual(b)

    await discardButton.trigger('click')
    await flushPromises()
    expect(calls.map(({ method }) => method)).toEqual(['DELETE'])
    expect(remote.size).toBe(0)
    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('✓ 已存档 · 与 v3 一致')
    expect(toolbar.get('[data-testid="overlay-discard-working"]').attributes('disabled')).toBeDefined()
  })
})
