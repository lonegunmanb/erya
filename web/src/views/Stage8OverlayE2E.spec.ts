import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/client'
import type {
  AddOverlayCommentInput,
  ApplyOverlayInput,
  BatchWriteOverlayItemsInput,
  CheckpointOverlayInput,
  CreateOverlayInput,
  EvalOverlayInput,
  OverlayApi,
  OverlayComment,
  OverlayEntityQuery,
  OverlayGraphDiffQuery,
  OverlayItemOp,
  OverlayListQuery,
  OverlayMeta,
  OverlayRevision,
  ResolveOverlayCommentInput,
  RollbackOverlayInput,
  SubmitOverlayReviewInput,
  UpdateOverlayDescriptionInput,
} from '../api/overlay'
import { resetSessionState, sessionState } from '../api/session'
import type { CatalogResp, InboxItem, WikiApi } from '../api/wiki'
import OverlayReviewDetailPane from '../components/inbox/OverlayReviewDetailPane.vue'
import CreateOverlayModal from '../components/overlay/CreateOverlayModal.vue'
import OverlayControlDrawer from '../components/overlay/OverlayControlDrawer.vue'
import OverlayGraphToolbar from '../components/overlay/OverlayGraphToolbar.vue'
import OverlayWikiWorkspace from '../components/overlay/OverlayWikiWorkspace.vue'
import { resetOverlayControlSessions } from '../components/overlay/overlayUndoStack'
import ApprovalQueuePane from '../components/review/ApprovalQueuePane.vue'
import { createEryaRouter } from '../router'
import { resetOverlayState } from '../stores/overlay'
import { resetTelemetryState } from '../stores/telemetry'
import ReviewInboxView from './ReviewInboxView.vue'
import { makeCatalog, makeReviewApi, peerItem, wikiItem } from './reviewInboxHarness'

const mounted: VueWrapper[] = []

const BASE_MARKDOWN = [
  '据 [[claim:clm:old|旧声明]] 披露。',
  '待删除的历史段。',
  '保留段。',
].join('\n\n')

const PREVIOUS_MARKDOWN = [
  '据 [[claim:clm:prev|上一版声明]] 披露。',
  '待删除的历史段。',
  '保留段。',
].join('\n\n')

const EDITED_MARKDOWN = [
  '据 [[claim:clm:new|新声明]] 披露。',
  '保留段。',
  '新增核查段。',
].join('\n\n')

interface OverlayBackendOptions {
  overlayId?: string
  title?: string
  rev?: number
  spacePath?: string
  status?: string
  description?: string
  staleOnApply?: boolean
  requireReviewBeforeApply?: boolean
}

function track<T extends VueWrapper>(wrapper: T): T {
  mounted.push(wrapper)
  return wrapper
}

function release(wrapper: VueWrapper): void {
  const index = mounted.indexOf(wrapper)
  if (index >= 0) mounted.splice(index, 1)
  wrapper.unmount()
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((done, fail) => {
    resolve = done
    reject = fail
  })
  return { promise, resolve, reject }
}

function createOverlayBackend(options: OverlayBackendOptions = {}) {
  const overlayId = options.overlayId ?? 'ov-8f2a1c'
  const spacePath = options.spacePath ?? '/markets/us-sec'
  const state = {
    meta: {
      overlay_id: overlayId,
      title: options.title ?? 'SEC 10-K/A 补充描图',
      space_path: spacePath,
      status: options.status ?? 'PENDING_REVIEW',
      current_rev: options.rev ?? 3,
      base_rev_id: 7,
      description_markdown: options.description ?? '补充 Form 10-K/A 流动资金披露',
      description_version: 1,
      working_item_count: 0,
      has_working_changes: false,
    } as OverlayMeta,
    revisions: [] as OverlayRevision[],
    comments: [] as OverlayComment[],
    workingOps: [] as OverlayItemOp[],
    currentMarkdown: BASE_MARKDOWN,
    previousMarkdown: PREVIOUS_MARKDOWN,
  }

  let staleRemaining = options.staleOnApply ? 1 : 0
  let commentSeq = 0

  const copyMeta = (): OverlayMeta => ({ ...state.meta })
  const makeRevision = (rev: number, summary: string): OverlayRevision => ({
    rev,
    summary,
    created_at: '2026-12-30T09:42:00Z',
    author_principal: { kind: 'USER', display_name: '林知夏' },
  })

  state.revisions.push(makeRevision(state.meta.current_rev ?? 1, '当前描图版本'))

  const api: OverlayApi = {
    createOverlay: vi.fn(async (input: CreateOverlayInput) => {
      Object.assign(state.meta, {
        overlay_id: overlayId,
        title: input.title,
        space_path: input.space_path,
        status: 'DRAFT',
        current_rev: 1,
        description_markdown: input.description_markdown ?? '',
        description_version: 1,
        working_item_count: 0,
        has_working_changes: false,
      })
      state.revisions.splice(0, state.revisions.length, makeRevision(1, '创建描图纸'))
      state.comments.splice(0, state.comments.length)
      state.workingOps.splice(0, state.workingOps.length)
      state.currentMarkdown = BASE_MARKDOWN
      return copyMeta()
    }),
    listOverlays: vi.fn(async (_query?: OverlayListQuery) => [copyMeta()]),
    getOverlay: vi.fn(async (_id: string) => copyMeta()),
    updateOverlayDescription: vi.fn(async (_id: string, input: UpdateOverlayDescriptionInput) => {
      state.meta.description_markdown = input.description_markdown
      state.meta.description_version = (Number(state.meta.description_version) || 0) + 1
      return copyMeta()
    }),
    putOverlayWorking: vi.fn(async (_id: string, ops: OverlayItemOp[]) => {
      state.workingOps = ops.map((op) => JSON.parse(JSON.stringify(op)) as OverlayItemOp)
      const wikiOp = state.workingOps.find((op) => String(op.item_key ?? '').startsWith('WIKI_DOC:'))
      if (wikiOp) {
        const item = (wikiOp.item ?? {}) as Record<string, unknown>
        const doc = (item.wiki_doc ?? {}) as Record<string, unknown>
        if (wikiOp.op === 'DELETE') state.currentMarkdown = BASE_MARKDOWN
        else if (typeof doc.content_markdown === 'string') state.currentMarkdown = doc.content_markdown
      }
      state.meta.working_item_count = state.workingOps.length
      state.meta.has_working_changes = state.workingOps.length > 0
      return {}
    }),
    discardOverlayWorking: vi.fn(async (_id: string) => {
      state.workingOps = []
      state.meta.working_item_count = 0
      state.meta.has_working_changes = false
    }),
    batchWriteOverlayItems: vi.fn(async (_id: string, _input: BatchWriteOverlayItemsInput) => ({})),
    checkpointOverlay: vi.fn(async (_id: string, input: CheckpointOverlayInput) => {
      if (input.expected_overlay_rev !== (state.meta.current_rev ?? 0)) {
        throw new ApiError(409, 'STALE_OVERLAY_REVISION', '描图纸版本已更新')
      }
      const nextRev = input.expected_overlay_rev + 1
      state.meta.current_rev = nextRev
      const revision = makeRevision(nextRev, input.summary ?? '')
      state.revisions = [revision, ...state.revisions.filter((item) => Number(item.rev) !== nextRev)]
      state.workingOps = []
      state.meta.working_item_count = 0
      state.meta.has_working_changes = false
      return { ...revision }
    }),
    listOverlayRevisions: vi.fn(async (_id: string) => state.revisions.map((revision) => ({ ...revision }))),
    diffOverlayRevisions: vi.fn(async () => ({ added_items: 1, removed_items: 1, modified_items: 1 })),
    rollbackOverlay: vi.fn(async (_id: string, input: RollbackOverlayInput) => {
      const nextRev = input.expected_overlay_rev + 1
      state.meta.current_rev = nextRev
      const revision = {
        ...makeRevision(nextRev, input.summary ?? ''),
        restored_from_rev: input.target_rev,
      }
      state.revisions = [revision, ...state.revisions]
      return revision
    }),
    evalOverlay: vi.fn(async (_id: string, _input?: EvalOverlayInput) => ({
      fact_status_diff: [{ status: 'ADDED' }],
    })),
    getOverlayGraphDiff: vi.fn(async (_id: string, _input?: OverlayGraphDiffQuery) => ({ nodes: [], edges: [] })),
    getOverlayEntity: vi.fn(async (_id: string, _entityId: string, query?: OverlayEntityQuery) => {
      const requestedRev = Number(query?.rev ?? 0)
      const currentRev = Number(state.meta.current_rev ?? 1)
      const usePrevious = requestedRev > 0 && requestedRev < currentRev
      return {
        title: 'NMTC',
        content_markdown: usePrevious ? state.previousMarkdown : state.currentMarkdown,
        base_markdown: BASE_MARKDOWN,
        base_version: 3,
        in_overlay_space: true,
        overlay_status: 'MODIFIED',
        owner_space_path: spacePath,
      }
    }),
    submitOverlayReview: vi.fn(async (_id: string, input: SubmitOverlayReviewInput) => {
      if (input.expected_overlay_rev !== (state.meta.current_rev ?? 0)) {
        throw new ApiError(409, 'STALE_OVERLAY_REVISION', '描图纸版本已更新')
      }
      state.meta.status = 'PENDING_REVIEW'
      return copyMeta()
    }),
    applyOverlay: vi.fn(async (_id: string, input: ApplyOverlayInput) => {
      if (options.requireReviewBeforeApply && state.meta.status !== 'PENDING_REVIEW') {
        throw new ApiError(409, 'OVERLAY_REVIEW_REQUIRED', '当前空间需要 Owner 审批')
      }
      if (staleRemaining > 0) {
        staleRemaining -= 1
        state.meta.current_rev = Number(state.meta.current_rev ?? input.expected_overlay_rev) + 1
        throw new ApiError(409, 'STALE_OVERLAY_REVISION', '描图纸版本已更新')
      }
      if (input.expected_overlay_rev !== (state.meta.current_rev ?? 0)) {
        throw new ApiError(409, 'STALE_OVERLAY_REVISION', '描图纸版本已更新')
      }
      state.meta.status = 'APPLIED'
      return { overlay: copyMeta() }
    }),
    discardOverlay: vi.fn(async (_id: string) => {
      state.meta.status = 'DISCARDED'
      return copyMeta()
    }),
    listOverlayComments: vi.fn(async (_id: string) => ({
      comments: state.comments.map((comment) => ({ ...comment })),
    })),
    addOverlayComment: vi.fn(async (_id: string, input: AddOverlayCommentInput) => {
      commentSeq += 1
      const created: OverlayComment = {
        comment_id: `cmt-${commentSeq}`,
        body: input.body,
        ...(input.anchor_ref ? { anchor_ref: input.anchor_ref } : {}),
        resolved: false,
        author_principal: { kind: 'USER', display_name: '林知夏', identity_id: 'user:owner' },
        created_at: `2026-12-30T09:${String(30 + commentSeq).padStart(2, '0')}:00Z`,
      }
      state.comments = [created, ...state.comments]
      return { ...created }
    }),
    resolveOverlayComment: vi.fn(async (_id: string, commentId: string, input: ResolveOverlayCommentInput = {}) => {
      state.comments = state.comments.map((comment) => (
        String(comment.comment_id ?? comment.id) === commentId
          ? { ...comment, resolved: input.resolved ?? true }
          : comment
      ))
      return { comment_id: commentId, resolved: input.resolved ?? true }
    }),
  }

  return { state, api }
}

function overlayInboxItem(meta: OverlayMeta, overrides: Partial<InboxItem> = {}): InboxItem {
  return {
    kind: 'OVERLAY',
    space_path: meta.space_path,
    overlay_id: meta.overlay_id,
    title: meta.title,
    current_rev: meta.current_rev,
    description_excerpt: meta.description_markdown,
    change_summary: '新增 2 条声明并核对披露',
    unresolved_comment_count: 1,
    updated_at: '2026-12-30T09:42:00Z',
    summary: '描图纸待审',
    ...overrides,
  }
}

async function mountInboxView(
  wikiApi: WikiApi,
  overlayApi: OverlayApi,
  options: { initialKind?: string; route?: string } = {},
) {
  const router = createEryaRouter(createMemoryHistory())
  await router.push(options.route ?? '/inbox')
  await router.isReady()
  const wrapper = track(mount(ReviewInboxView, {
    props: {
      api: wikiApi,
      overlayApi,
      ...(options.initialKind ? { initialKind: options.initialKind } : {}),
    },
    global: { plugins: [router] },
    attachTo: document.body,
  }))
  await flushPromises()
  return { wrapper, router }
}

function ownerCatalog(spacePath = '/markets/us-sec'): CatalogResp {
  return makeCatalog({
    spacePath,
    space: { user_grants: { 'user:owner': 4 } },
  })
}

beforeEach(() => {
  resetSessionState()
  resetTelemetryState()
  resetOverlayState()
  resetOverlayControlSessions()
  localStorage.clear()
  sessionState.principalKind = 'HUMAN'
  sessionState.identityId = 'user:owner'
})

afterEach(() => {
  for (const wrapper of mounted.splice(0)) wrapper.unmount()
  document.body.innerHTML = ''
  resetSessionState()
  resetTelemetryState()
  resetOverlayState()
  resetOverlayControlSessions()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('Stage 8 Overlay Inbox and four-screen E2E (Slice 102)', () => {
  it('inbox_defaults_to_all_renders_overlay_cards_and_approves_apply_with_summary', async () => {
    const backend = createOverlayBackend({
      overlayId: 'ov-8f2a1c',
      title: 'SEC 10-K/A 补充描图',
      rev: 3,
    })
    await backend.api.addOverlayComment('ov-8f2a1c', { body: '林知夏：第 2 段新增披露请核实' })
    await backend.api.addOverlayComment('ov-8f2a1c', { body: 'sec-import-agent：已核对 10-K/A 原文第 14 页' })

    const legacy = peerItem({ link_id: 'legacy-peer', space_path: '/markets/us-sec', entity_id: 'person:legacy' })
    const overlayItem = overlayInboxItem(backend.state.meta)
    const { api } = makeReviewApi({
      getInbox: async () => ({
        items: backend.state.meta.status === 'APPLIED' ? [legacy] : [legacy, overlayItem],
      }),
      getCatalog: async () => ownerCatalog(),
    })

    const { wrapper, router } = await mountInboxView(api, backend.api)

    expect(wrapper.get('[data-testid="approval-filter-all"]').text()).toBe('全部 (2)')
    expect(wrapper.get('[data-testid="approval-filter-all"]').attributes('aria-pressed')).toBe('true')
    expect(wrapper.get('[data-testid="approval-filter-overlay"]').text()).toBe('描图纸待审 (1)')
    expect(wrapper.get('[data-testid="approval-filter-peering"]').text()).toBe('跨目录握手 (1)')
    expect(wrapper.get('[data-testid="approval-filter-content"]').text()).toBe('内容更改请求 (0)')
    expect(wrapper.get('[data-testid="approval-filter-drift"]').text()).toBe('自动建单漂移 (0)')
    expect(wrapper.get('[data-testid="inbox-item-0"] button.approval-card').text()).toContain('外部关联申请')
    expect(wrapper.find('[data-testid="overlay-card-ov-8f2a1c"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="overlay-card-ov-8f2a1c"]').text()).toContain('SEC 10-K/A 补充描图')

    await wrapper.get('[data-testid="approval-filter-overlay"]').trigger('click')
    await flushPromises()

    expect(backend.api.getOverlay).toHaveBeenCalledWith('ov-8f2a1c')
    expect(backend.api.listOverlayComments).toHaveBeenCalledWith('ov-8f2a1c')
    expect(wrapper.get('[data-testid="overlay-card-ov-8f2a1c"]').text()).toContain('SEC 10-K/A 补充描图')
    expect(wrapper.get('[data-testid="overlay-detail-title"]').text()).toBe('SEC 10-K/A 补充描图')
    expect(wrapper.get('[data-testid="overlay-detail-id"]').text()).toBe('ov-8f2a1c')
    const previewText = wrapper.get('.overlay-comment-list').text()
    expect(previewText).toContain('第 2 段新增披露请核实')
    expect(previewText).toContain('已核对 10-K/A 原文第 14 页')
    expect(wrapper.get('[data-testid="overlay-comment-summary"]').text()).toContain('共 2 条 · 2 条未解决')
    expect(wrapper.find('[data-testid="approve-button"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="review-comment"]').exists()).toBe(false)

    await wrapper.get('[data-testid="overlay-view-all-comments"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/graph')
    expect(router.currentRoute.value.query).toMatchObject({
      space: '/markets/us-sec',
      overlay: 'ov-8f2a1c',
      drawer: 'comments',
    })

    await wrapper.get('[data-testid="overlay-approval-comment"]').setValue('已核对并批准')
    await wrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="overlay-apply-confirm-accept"]').trigger('click')
    await flushPromises()

    expect(backend.api.applyOverlay).toHaveBeenCalledWith('ov-8f2a1c', {
      expected_overlay_rev: 3,
      apply_summary: '已核对并批准',
    })
    expect(backend.state.meta.status).toBe('APPLIED')
    expect(wrapper.get('[data-testid="inbox-decision-notice"]').text()).toContain('已批准并 Apply 合入描图纸')
    expect(wrapper.find('[data-testid="overlay-card-ov-8f2a1c"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="approval-filter-all"]').text()).toBe('全部 (1)')
    expect(wrapper.get('[data-testid="approval-filter-overlay"]').text()).toBe('描图纸待审 (0)')
    expect(wrapper.find('[data-testid="approval-filter-empty"]').exists()).toBe(true)
  })

  it('inbox_apply_blocks_empty_comment_and_handles_stale_rev_409_and_conflict_409', async () => {
    const emptyBackend = createOverlayBackend({ overlayId: 'ov-empty', rev: 3 })
    const emptyWrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-empty',
        spacePath: '/markets/us-sec',
        api: emptyBackend.api,
        canApprove: true,
      },
      attachTo: document.body,
    }))
    await flushPromises()

    await emptyWrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    expect(emptyBackend.api.applyOverlay).not.toHaveBeenCalled()
    expect(emptyWrapper.get('[data-testid="overlay-validation-error"]').text()).toContain('请先填写审批批注')
    expect(document.activeElement).toBe(emptyWrapper.get('[data-testid="overlay-approval-comment"]').element)

    await emptyWrapper.get('[data-testid="overlay-discard-button"]').trigger('click')
    await flushPromises()
    expect(emptyBackend.api.discardOverlay).not.toHaveBeenCalled()
    expect(emptyWrapper.get('[data-testid="overlay-validation-error"]').text()).toContain('请先填写撤销理由')
    expect(document.activeElement).toBe(emptyWrapper.get('[data-testid="overlay-approval-comment"]').element)
    release(emptyWrapper)

    const staleBackend = createOverlayBackend({ overlayId: 'ov-stale', rev: 3, staleOnApply: true })
    const staleWrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-stale',
        spacePath: '/markets/us-sec',
        api: staleBackend.api,
        canApprove: true,
      },
      attachTo: document.body,
    }))
    await flushPromises()
    await staleWrapper.get('[data-testid="overlay-approval-comment"]').setValue('已核对 v3 并批准')
    await staleWrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()

    expect(staleBackend.api.applyOverlay).toHaveBeenCalledWith('ov-stale', {
      expected_overlay_rev: 3,
      apply_summary: '已核对 v3 并批准',
    })
    expect(staleBackend.api.getOverlay).toHaveBeenCalledTimes(2)
    expect(staleWrapper.get('[data-testid="overlay-version-banner"]').text()).toBe('⚠ 审阅期间已更新 v3 → v4')
    expect(staleWrapper.get('[data-testid="overlay-apply-button"]').text()).toContain('(校验 v4)')
    expect(staleWrapper.get('[data-testid="overlay-action-error"]').text()).toContain('已刷新最新版本')
    release(staleWrapper)

    const conflictBackend = createOverlayBackend({ overlayId: 'ov-conflict', rev: 3 })
    ;(conflictBackend.api.applyOverlay as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
      new ApiError(409, 'OVERLAY_CONFLICT', 'conflict', {
        conflicts: [
          { entity_id: 'entity:market', kind: 'MODIFIED' },
          { item_key: 'claim:c1', reason: 'CONCURRENT_WRITE' },
        ],
      }),
    )
    const conflictWrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-conflict',
        spacePath: '/markets/us-sec',
        api: conflictBackend.api,
        canApprove: true,
      },
      attachTo: document.body,
    }))
    await flushPromises()
    await conflictWrapper.get('[data-testid="overlay-approval-comment"]').setValue('批准冲突核查')
    await conflictWrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()

    const conflicts = conflictWrapper.get('[data-testid="overlay-conflicts"]')
    expect(conflicts.findAll('li')).toHaveLength(2)
    expect(conflicts.text()).toContain('entity_id: entity:market')
    expect(conflicts.text()).toContain('item_key: claim:c1')
    const graphReview = conflictWrapper.get('[data-testid="overlay-graph-review"]')
    expect(graphReview.attributes('data-highlighted')).toBe('true')
    expect(graphReview.classes()).toContain('is-highlighted')
    await graphReview.trigger('click')
    expect(conflictWrapper.emitted('open-graph')?.[0]?.slice(0, 2)).toEqual(['/markets/us-sec', 'ov-conflict'])
  })

  it('stage8_four_screen_e2e_create_graph_wiki_inbox_apply', async () => {
    const backend = createOverlayBackend({
      overlayId: 'ov-8f2a1c',
      title: '',
      rev: 1,
      status: 'DRAFT',
      requireReviewBeforeApply: true,
      staleOnApply: true,
    })
    resetOverlayControlSessions()
    resetOverlayState()

    const router = createEryaRouter(createMemoryHistory())
    await router.push('/wiki/entity:nmtc')
    await router.isReady()

    // S8-04: Create tracing overlay and land on S8-01 graph route.
    const createWrapper = track(mount(CreateOverlayModal, {
      props: {
        open: true,
        spacePath: '/markets/us-sec',
        spaces: ['/markets/us-sec'],
        api: backend.api,
      },
      global: { plugins: [router] },
      attachTo: document.body,
    }))
    await createWrapper.get('[data-testid="overlay-title"]').setValue('SEC 10-K/A 补充描图')
    await createWrapper.get('[data-testid="overlay-description"]').setValue('补充 Form 10-K/A 流动资金披露')
    await createWrapper.get('form').trigger('submit')
    await flushPromises()

    expect(backend.api.createOverlay).toHaveBeenCalledWith({
      space_path: '/markets/us-sec',
      title: 'SEC 10-K/A 补充描图',
      description_markdown: '补充 Form 10-K/A 流动资金披露',
    })
    expect(backend.state.meta.overlay_id).toBe('ov-8f2a1c')
    expect(router.currentRoute.value.path).toBe('/graph')
    expect(router.currentRoute.value.query.overlay).toBe('ov-8f2a1c')
    release(createWrapper)

    // S8-01: Graph overlay toolbar undo/redo/checkpoint and comments drawer.
    const graphMeta = { ...backend.state.meta }
    const toolbar = track(mount(OverlayGraphToolbar, {
      props: { overlay: graphMeta, api: backend.api },
      attachTo: document.body,
    }))
    const drawer = track(mount(OverlayControlDrawer, {
      props: {
        overlay: { ...graphMeta },
        api: backend.api,
        selectedNodeId: 'ent-nmtc',
      },
      attachTo: document.body,
    }))
    await flushPromises()

    await toolbar.get('[data-testid="overlay-create-node"]').trigger('click')
    await toolbar.get('[data-testid="overlay-new-node-name"]').setValue('NMTC 流动资金披露')
    await toolbar.get('[data-testid="overlay-new-node-submit"]').trigger('click')
    await flushPromises()
    expect(backend.api.putOverlayWorking).toHaveBeenCalledWith(
      'ov-8f2a1c',
      [expect.objectContaining({ op: 'UPSERT', item: expect.objectContaining({ kind: 'ENTITY_REG' }) })],
    )
    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('1 项暂存改动')
    expect(toolbar.get('[data-testid="overlay-undo"]').attributes('disabled')).toBeUndefined()
    expect(toolbar.get('[data-testid="overlay-redo"]').attributes('disabled')).toBeDefined()

    await toolbar.get('[data-testid="overlay-undo"]').trigger('click')
    await flushPromises()
    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('已存档')
    expect(toolbar.get('[data-testid="overlay-redo"]').attributes('disabled')).toBeUndefined()

    await toolbar.get('[data-testid="overlay-redo"]').trigger('click')
    await flushPromises()
    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('1 项暂存改动')

    await toolbar.get('[data-testid="overlay-checkpoint"]').trigger('click')
    await toolbar.get('[data-testid="overlay-checkpoint-summary"]').setValue('补齐 SEC 10-K/A 披露')
    await toolbar.get('[data-testid="overlay-checkpoint-confirm"]').trigger('click')
    await flushPromises()
    expect(backend.api.checkpointOverlay).toHaveBeenCalledWith('ov-8f2a1c', {
      expected_overlay_rev: 1,
      summary: '补齐 SEC 10-K/A 披露',
    })
    expect(backend.state.meta.current_rev).toBe(2)
    expect(backend.state.revisions.some((revision) => Number(revision.rev) === 2)).toBe(true)
    expect(toolbar.get('[data-testid="overlay-wb-status"]').text()).toContain('v2')

    await drawer.get('[data-testid="overlay-tab-comments"]').trigger('click')
    await drawer.get('[data-testid="overlay-comment-body"]').setValue('请核对第 2 段新增披露')
    await drawer.get('[data-testid="overlay-comment-submit"]').trigger('click')
    await flushPromises()
    expect(backend.api.addOverlayComment).toHaveBeenCalledWith('ov-8f2a1c', {
      body: '请核对第 2 段新增披露',
      anchor_ref: 'entity:ent-nmtc',
    })
    expect(drawer.find('[data-testid="overlay-comment-cmt-1"]').exists()).toBe(true)
    expect(drawer.get('[data-testid="overlay-comment-count"]').text()).toBe('1')
    release(toolbar)
    release(drawer)
    resetOverlayControlSessions()

    // S8-02: Entity edit, dual-baseline word diff, deleted paragraph restore, checkpoint.
    const wikiWrapper = track(mount(OverlayWikiWorkspace, {
      props: {
        overlay: { ...backend.state.meta },
        overlayId: backend.state.meta.overlay_id,
        entityId: 'entity:nmtc',
        api: backend.api,
      },
      attachTo: document.body,
    }))
    await flushPromises()
    expect(backend.api.getOverlayEntity).toHaveBeenCalledWith('ov-8f2a1c', 'entity:nmtc', {
      rev: 0,
      include_working: true,
    })
    expect(backend.api.getOverlayEntity).toHaveBeenCalledWith('ov-8f2a1c', 'entity:nmtc', {
      rev: 1,
      include_working: false,
    })

    await wikiWrapper.get('[data-testid="overlay-editor"]').setValue(EDITED_MARKDOWN)
    await wikiWrapper.findAll('.mode-group button')[1].trigger('click')
    await flushPromises()
    const diffPane = wikiWrapper.get('[data-testid="overlay-diff-pane"]')
    expect(diffPane.find('.diff-pane-before').text()).toContain('旧声明')
    expect(diffPane.find('.diff-pane-after').text()).toContain('新声明')
    expect(diffPane.text()).toContain('待删除的历史段')
    expect(diffPane.find('.restore-deleted').exists()).toBe(true)

    await wikiWrapper.findAll('.baseline-wrap button')[1].trigger('click')
    await flushPromises()
    expect(wikiWrapper.get('[data-testid="overlay-diff-pane"]').find('.diff-pane-before').text()).toContain('上一版声明')
    expect(wikiWrapper.get('[data-testid="overlay-diff-pane"]').find('.diff-pane-before').text()).not.toContain('旧声明')

    await wikiWrapper.findAll('.baseline-wrap button')[0].trigger('click')
    await flushPromises()
    await wikiWrapper.get('[data-testid="overlay-diff-pane"] .restore-deleted').trigger('click')
    await flushPromises()
    await wikiWrapper.findAll('.mode-group button')[0].trigger('click')
    const restoredValue = (wikiWrapper.get('[data-testid="overlay-editor"]').element as HTMLTextAreaElement).value
    expect(restoredValue).toContain('待删除的历史段')
    expect(restoredValue).toContain('新增核查段')

    await wikiWrapper.find('.btn-save').trigger('click')
    await flushPromises()
    expect(backend.api.checkpointOverlay).toHaveBeenLastCalledWith('ov-8f2a1c', { expected_overlay_rev: 2 })
    expect(backend.state.meta.current_rev).toBe(3)
    expect(wikiWrapper.get('[data-testid="buffer-status"]').text()).toContain('v3')
    release(wikiWrapper)

    // S8-02 -> S8-03 handoff: Apply asks for Owner review, then submit to inbox.
    resetOverlayControlSessions()
    const submitToolbar = track(mount(OverlayGraphToolbar, {
      props: { overlay: { ...backend.state.meta }, api: backend.api },
      attachTo: document.body,
    }))
    await flushPromises()
    await submitToolbar.get('[data-testid="overlay-apply"]').trigger('click')
    await submitToolbar.get('[data-testid="overlay-apply-confirm"]').trigger('click')
    await flushPromises()
    expect(backend.api.applyOverlay).toHaveBeenCalledWith('ov-8f2a1c', { expected_overlay_rev: 3 })
    expect(submitToolbar.get('[data-testid="overlay-apply-error"]').text()).toContain('OVERLAY_REVIEW_REQUIRED')
    await submitToolbar.get('[data-testid="overlay-submit-review"]').trigger('click')
    await flushPromises()
    expect(backend.api.submitOverlayReview).toHaveBeenCalledWith('ov-8f2a1c', { expected_overlay_rev: 3 })
    expect(backend.state.meta.status).toBe('PENDING_REVIEW')
    expect(submitToolbar.get('[data-testid="overlay-toolbar-status"]').text()).toContain('已提交审批')
    release(submitToolbar)

    // S8-03: Inbox loads PENDING_REVIEW overlay, 409 stale refresh, then Apply clears the todo.
    const unresolved = backend.state.comments.filter((comment) => comment.resolved !== true).length
    const inboxItem = overlayInboxItem(backend.state.meta, {
      unresolved_comment_count: unresolved,
      change_summary: '恢复删除段并补充 SEC 10-K/A 披露',
    })
    const { api: inboxApi } = makeReviewApi({
      getInbox: async () => ({
        items: backend.state.meta.status === 'APPLIED' ? [] : [inboxItem],
      }),
      getCatalog: async () => ownerCatalog(),
    })
    const { wrapper: inboxWrapper } = await mountInboxView(inboxApi, backend.api)

    expect(inboxWrapper.get('[data-testid="overlay-card-ov-8f2a1c"]').text()).toContain('v3')
    expect(inboxWrapper.get('[data-testid="overlay-detail-title"]').text()).toBe('SEC 10-K/A 补充描图')
    expect(inboxWrapper.get('[data-testid="overlay-comment-preview-0"]').text()).toContain('请核对第 2 段新增披露')

    await inboxWrapper.get('[data-testid="overlay-approval-comment"]').setValue('已核对 10-K/A 并批准')
    await inboxWrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    await inboxWrapper.get('[data-testid="overlay-apply-confirm-accept"]').trigger('click')
    await flushPromises()

    expect(backend.api.applyOverlay).toHaveBeenLastCalledWith('ov-8f2a1c', {
      expected_overlay_rev: 3,
      apply_summary: '已核对 10-K/A 并批准',
    })
    expect(inboxWrapper.get('[data-testid="overlay-version-banner"]').text()).toBe('⚠ 审阅期间已更新 v3 → v4')
    expect(inboxWrapper.get('[data-testid="overlay-apply-button"]').text()).toContain('(校验 v4)')

    await inboxWrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    await inboxWrapper.get('[data-testid="overlay-apply-confirm-accept"]').trigger('click')
    await flushPromises()
    expect(backend.api.applyOverlay).toHaveBeenLastCalledWith('ov-8f2a1c', {
      expected_overlay_rev: 4,
      apply_summary: '已核对 10-K/A 并批准',
    })
    expect(backend.state.meta.status).toBe('APPLIED')
    expect(inboxWrapper.find('[data-testid="overlay-card-ov-8f2a1c"]').exists()).toBe(false)
    expect(inboxWrapper.get('[data-testid="inbox-decision-notice"]').text()).toContain('已批准并 Apply 合入描图纸')
    expect(inboxWrapper.get('[data-testid="approval-filter-all"]').text()).toBe('全部 (0)')
  })

  it('non_owner_permgovern_is_readonly_and_403_fails_closed', async () => {
    sessionState.principalKind = 'HUMAN'
    sessionState.identityId = 'user:viewer'
    const backend = createOverlayBackend({ overlayId: 'ov-readonly', rev: 3 })
    const item = overlayInboxItem(backend.state.meta)
    const { api } = makeReviewApi({
      getInbox: async () => ({ items: [item] }),
      getCatalog: async () => ownerCatalog(),
    })
    const { wrapper } = await mountInboxView(api, backend.api, { initialKind: 'OVERLAY' })

    expect(backend.api.getOverlay).toHaveBeenCalledWith('ov-readonly')
    expect(wrapper.get('[data-testid="overlay-readonly-notice"]').text()).toContain('仅人类目录 Owner 可执行')
    expect(wrapper.get('[data-testid="overlay-apply-button"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-testid="overlay-discard-button"]').attributes('disabled')).toBeDefined()
    release(wrapper)

    const forbiddenBackend = createOverlayBackend({ overlayId: 'ov-403', rev: 3 })
    ;(forbiddenBackend.api.applyOverlay as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
      new ApiError(403, 'OVERLAY_REVIEW_REQUIRED', 'forbidden'),
    )
    const forbidden = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-403',
        spacePath: '/markets/us-sec',
        api: forbiddenBackend.api,
        canApprove: true,
      },
      attachTo: document.body,
    }))
    await flushPromises()
    await forbidden.get('[data-testid="overlay-approval-comment"]').setValue('尝试审批')
    await forbidden.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()

    expect(forbidden.get('[data-testid="overlay-review-required"]').text()).toContain('保守策略')
    expect(forbidden.get('[data-testid="overlay-action-error"]').text()).toContain('只读核查模式')
    expect(forbidden.get('[data-testid="overlay-apply-button"]').attributes('disabled')).toBeDefined()
    expect(forbidden.get('[data-testid="overlay-discard-button"]').attributes('disabled')).toBeDefined()
  })

  it.each([
    {
      name: 'human owner grant bit 4 enables Apply',
      spacePath: '/markets/us-sec',
      principalKind: 'HUMAN',
      identityId: 'user:owner',
      catalog: makeCatalog({
        spacePath: '/markets/us-sec',
        space: { user_grants: { 'user:owner': 4 } },
      }),
      expectedCanApprove: true,
    },
    {
      name: 'human without PermGovern is read-only',
      spacePath: '/markets/us-sec',
      principalKind: 'HUMAN',
      identityId: 'user:viewer',
      catalog: makeCatalog({
        spacePath: '/markets/us-sec',
        space: { user_grants: { 'user:owner': 4 } },
      }),
      expectedCanApprove: false,
    },
    {
      name: 'agent principal is denied even with grant',
      spacePath: '/markets/us-sec',
      principalKind: 'AGENT',
      identityId: 'user:owner',
      catalog: makeCatalog({
        spacePath: '/markets/us-sec',
        space: { user_grants: { 'user:owner': 4 } },
      }),
      expectedCanApprove: false,
    },
    {
      name: 'vault fence resets ancestor grant',
      spacePath: '/markets/vault/us-sec',
      principalKind: 'HUMAN',
      identityId: 'user:alice',
      catalog: makeCatalog({
        spacePath: '/markets/vault/us-sec',
        space: {},
        extraSpaces: {
          '/markets': { path: '/markets', imports: [], user_grants: { 'user:alice': 4 } },
          '/markets/vault': { path: '/markets/vault', imports: [], vault_fence: true },
        },
      }),
      expectedCanApprove: false,
    },
  ])('owner Permission resolution: $name', async ({ spacePath, principalKind, identityId, catalog, expectedCanApprove }) => {
    sessionState.principalKind = principalKind
    sessionState.identityId = identityId
    const backend = createOverlayBackend({ overlayId: 'ov-perm', rev: 3, spacePath })
    const item = overlayInboxItem(backend.state.meta)
    const { api } = makeReviewApi({
      getInbox: async () => ({ items: [item] }),
      getCatalog: async () => catalog,
    })
    const { wrapper } = await mountInboxView(api, backend.api, { initialKind: 'OVERLAY' })

    const apply = wrapper.get('[data-testid="overlay-apply-button"]')
    if (expectedCanApprove) {
      expect(apply.attributes('disabled')).toBeUndefined()
      expect(wrapper.find('[data-testid="overlay-readonly-notice"]').exists()).toBe(false)
    } else {
      expect(apply.attributes('disabled')).toBeDefined()
      expect(wrapper.get('[data-testid="overlay-readonly-notice"]').text()).toContain('只读核查模式')
    }
  })

  it('rapid_card_switch_ignores_late_detail_and_comment_responses', async () => {
    const firstDetail = deferred<OverlayMeta>()
    const secondDetail = deferred<OverlayMeta>()
    const firstComments = deferred<{ comments: OverlayComment[] }>()
    const secondComments = deferred<{ comments: OverlayComment[] }>()
    const base = createOverlayBackend().api
    const api: OverlayApi = {
      ...base,
      getOverlay: vi.fn((id: string) => id === 'ov-1' ? firstDetail.promise : secondDetail.promise),
      listOverlayComments: vi.fn((id: string) => id === 'ov-1' ? firstComments.promise : secondComments.promise),
    }

    const wrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-1',
        spacePath: '/markets/us-sec',
        api,
        canApprove: true,
      },
      attachTo: document.body,
    }))

    expect(api.getOverlay).toHaveBeenNthCalledWith(1, 'ov-1')
    expect(api.listOverlayComments).toHaveBeenNthCalledWith(1, 'ov-1')
    await wrapper.setProps({ overlayId: 'ov-2' })
    expect(api.getOverlay).toHaveBeenNthCalledWith(2, 'ov-2')
    expect(api.listOverlayComments).toHaveBeenNthCalledWith(2, 'ov-2')

    secondDetail.resolve({
      overlay_id: 'ov-2',
      title: '描图 ov-2',
      space_path: '/markets/us-sec',
      status: 'PENDING_REVIEW',
      current_rev: 2,
      description_markdown: '说明 ov-2',
    })
    secondComments.resolve({ comments: [{ comment_id: 'c2', body: 'ov-2 留言' }] })
    await flushPromises()

    firstDetail.resolve({
      overlay_id: 'ov-1',
      title: '描图 ov-1',
      space_path: '/markets/us-sec',
      status: 'PENDING_REVIEW',
      current_rev: 3,
      description_markdown: '说明 ov-1',
    })
    firstComments.resolve({ comments: [{ comment_id: 'c1', body: 'ov-1 留言' }] })
    await flushPromises()

    expect(wrapper.get('[data-testid="overlay-detail-title"]').text()).toBe('描图 ov-2')
    expect(wrapper.get('[data-testid="overlay-detail-id"]').text()).toBe('ov-2')
    expect(wrapper.get('.overlay-comment-list').text()).toContain('ov-2 留言')
    expect(wrapper.get('.overlay-comment-list').text()).not.toContain('ov-1 留言')
  })

  it('renders_all_five_filter_pills_with_counts_and_defaults_to_all', async () => {
    const overlayItem: InboxItem = {
      kind: 'OVERLAY',
      overlay_id: 'ov-filter',
      space_path: '/markets/us-sec',
      title: '筛选描图',
      current_rev: 3,
      summary: '描图纸待审',
    }
    const peer = peerItem({ link_id: 'peer-1', space_path: '/markets/us-sec' })
    const content = wikiItem({ proposal_id: 'prop-content', entity_id: 'entity:content' })
    const drifted = wikiItem({ proposal_id: 'prop-drift', entity_id: 'entity:drift' })
    const { api } = makeReviewApi()
    const backend = createOverlayBackend({ overlayId: 'ov-filter', rev: 3 })
    const wrapper = track(mount(ApprovalQueuePane, {
      props: {
        api,
        items: [peer, content, drifted, overlayItem],
        driftLockedProposalIds: ['prop-drift'],
        overlayApi: backend.api,
        canGovern: false,
      },
      attachTo: document.body,
    }))
    await flushPromises()

    expect(wrapper.get('[data-testid="approval-filter-all"]').text()).toBe('全部 (4)')
    expect(wrapper.get('[data-testid="approval-filter-all"]').attributes('aria-pressed')).toBe('true')
    expect(wrapper.get('[data-testid="approval-filter-overlay"]').text()).toBe('描图纸待审 (1)')
    expect(wrapper.get('[data-testid="approval-filter-peering"]').text()).toBe('跨目录握手 (1)')
    expect(wrapper.get('[data-testid="approval-filter-content"]').text()).toBe('内容更改请求 (2)')
    expect(wrapper.get('[data-testid="approval-filter-drift"]').text()).toBe('自动建单漂移 (1)')
    expect(wrapper.get('[data-testid="inbox-item-0"] button.approval-card').text()).toContain('外部关联申请')

    await wrapper.get('[data-testid="approval-filter-overlay"]').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('.approval-card')).toHaveLength(1)
    expect(wrapper.find('[data-testid="overlay-card-ov-filter"]').exists()).toBe(true)
    expect(backend.api.getOverlay).toHaveBeenCalledWith('ov-filter')

    await wrapper.get('[data-testid="approval-filter-peering"]').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('.approval-card')).toHaveLength(1)
    expect(wrapper.find('[data-testid="inbox-item-0"] button.approval-card').exists()).toBe(true)

    await wrapper.get('[data-testid="approval-filter-content"]').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('.approval-card')).toHaveLength(2)
    expect(wrapper.find('[data-testid="overlay-card-ov-filter"]').exists()).toBe(false)

    await wrapper.get('[data-testid="approval-filter-drift"]').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('.approval-card')).toHaveLength(1)
    expect(wrapper.get('.approval-card').text()).toContain('补充合作背景')
  })

  it('overlay_cards_have_no_nested_buttons_and_skip_generic_evidence_resolution', async () => {
    const backend = createOverlayBackend({ overlayId: 'ov-1', rev: 3 })
    const overlayItem = overlayInboxItem(backend.state.meta, { unresolved_comment_count: 1 })
    const legacy = peerItem({ link_id: 'legacy-peer', space_path: '/markets/us-sec' })
    const { api, baseCalls } = makeReviewApi()
    const wrapper = track(mount(ApprovalQueuePane, {
      props: {
        api,
        items: [legacy, overlayItem],
        initialKind: 'OVERLAY',
        canGovern: true,
        overlayApi: backend.api,
      },
      attachTo: document.body,
    }))
    await flushPromises()

    expect(backend.api.getOverlay).toHaveBeenCalledWith('ov-1')
    expect(baseCalls.getWiki).toHaveLength(0)

    const card = wrapper.get('[data-testid="overlay-card-ov-1"]')
    expect(card.element.tagName).toBe('DIV')
    expect(card.attributes('role')).toBe('button')
    expect(card.attributes('tabindex')).toBe('0')
    expect(card.element.querySelector('button button')).toBeNull()
    expect(card.findAll('button').map((button) => button.attributes('data-testid'))).toEqual([
      'overlay-card-open-graph',
      'overlay-card-view-detail',
      'overlay-card-discard',
    ])
    expect(wrapper.find('[data-testid="overlay-review-detail-pane"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="approve-button"]').exists()).toBe(false)

    await card.get('[data-testid="overlay-card-open-graph"]').trigger('click')
    await flushPromises()
    expect(wrapper.emitted('open-graph')?.[0]).toEqual(['/markets/us-sec', 'ov-1'])
  })

  it('discard_requires_reason_and_calls_discard_overlay', async () => {
    const backend = createOverlayBackend({ overlayId: 'ov-discard', rev: 3 })
    const wrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-discard',
        spacePath: '/markets/us-sec',
        api: backend.api,
        canApprove: true,
      },
      attachTo: document.body,
    }))
    await flushPromises()

    await wrapper.get('[data-testid="overlay-discard-button"]').trigger('click')
    await flushPromises()
    expect(backend.api.discardOverlay).not.toHaveBeenCalled()
    expect(wrapper.get('[data-testid="overlay-validation-error"]').text()).toContain('请先填写撤销理由')

    await wrapper.get('[data-testid="overlay-approval-comment"]').setValue('与底图重复，撤销描图')
    await wrapper.get('[data-testid="overlay-discard-button"]').trigger('click')
    await flushPromises()
    expect(backend.api.discardOverlay).toHaveBeenCalledWith('ov-discard')
    expect(wrapper.emitted('decided')?.[0]).toEqual(['DISCARDED'])
    expect(wrapper.get('[data-testid="overlay-success-message"]').text()).toContain('已撤销描图纸')
  })

  it('adversarial_overlay_and_legacy_items_with_same_raw_identifier_stay_isolated', async () => {
    const backend = createOverlayBackend({ overlayId: 'dup-1', title: '重复标识描图', rev: 3 })
    const overlayItem = overlayInboxItem(backend.state.meta)
    const legacy = peerItem({
      link_id: 'dup-1',
      space_path: '/markets/us-sec',
      entity_id: 'person:dup',
    })
    const { api } = makeReviewApi()
    const wrapper = track(mount(ApprovalQueuePane, {
      props: {
        api,
        items: [legacy, overlayItem],
        overlayApi: backend.api,
        canGovern: true,
      },
      attachTo: document.body,
    }))
    await flushPromises()

    expect(wrapper.find('[data-testid="overlay-review-detail-pane"]').exists()).toBe(false)
    expect(backend.api.getOverlay).not.toHaveBeenCalled()

    await wrapper.get('[data-testid="overlay-card-dup-1"]').trigger('click')
    await flushPromises()
    expect(backend.api.getOverlay).toHaveBeenCalledWith('dup-1')
    expect(wrapper.find('[data-testid="overlay-review-detail-pane"]').exists()).toBe(true)

    await wrapper.get('[data-testid="inbox-item-0"] button.approval-card').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="overlay-review-detail-pane"]').exists()).toBe(false)
    expect(backend.api.getOverlay).toHaveBeenCalledTimes(1)
  })
})
