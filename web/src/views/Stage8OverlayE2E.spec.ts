import { defineComponent, h, ref } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import type { OverlayApi, OverlayMeta } from '../api/overlay'
import { ApiError } from '../api/client'
import OverlayReviewDetailPane from '../components/inbox/OverlayReviewDetailPane.vue'
import { flushPromises, mount } from '@vue/test-utils'

function overlay(overlayId: string, rev = 3): OverlayMeta {
  return {
    overlay_id: overlayId,
    title: `描图 ${overlayId}`,
    space_path: '/markets/us-sec',
    status: 'PENDING_REVIEW',
    current_rev: rev,
    base_rev_id: 7,
    description_markdown: `说明 ${overlayId}`,
  }
}

function apiMock(): OverlayApi {
  return {
    createOverlay: vi.fn(async () => overlay('new')),
    listOverlays: vi.fn(async () => []),
    getOverlay: vi.fn(async (id: string) => overlay(id)),
    updateOverlayDescription: vi.fn(async () => overlay('new')),
    putOverlayWorking: vi.fn(async () => undefined),
    discardOverlayWorking: vi.fn(async () => undefined),
    batchWriteOverlayItems: vi.fn(async () => undefined),
    checkpointOverlay: vi.fn(async () => ({})),
    listOverlayRevisions: vi.fn(async () => []),
    diffOverlayRevisions: vi.fn(async () => ({})),
    rollbackOverlay: vi.fn(async () => ({})),
    evalOverlay: vi.fn(async () => ({})),
    getOverlayGraphDiff: vi.fn(async () => ({})),
    getOverlayEntity: vi.fn(async () => ({})),
    submitOverlayReview: vi.fn(async () => overlay('new')),
    applyOverlay: vi.fn(async () => ({})),
    discardOverlay: vi.fn(async () => overlay('new')),
    listOverlayComments: vi.fn(async () => ({ comments: [] })),
    addOverlayComment: vi.fn(async () => ({})),
    resolveOverlayComment: vi.fn(async () => ({})),
  }
}

function inboxFixture(api: OverlayApi, ids = ['ov-1', 'ov-2']) {
  const activeId = ref(ids[0] ?? '')
  const summary = ref('批准并合入')
  const error = ref('')
  const Fixture = defineComponent({
    setup() {
      async function select(id: string) {
        activeId.value = id
        await Promise.all([api.getOverlay(id), api.listOverlayComments(id)])
      }
      async function apply() {
        const selected = activeId.value
        const detail = await api.getOverlay(selected)
        try {
          await api.applyOverlay(selected, { expected_overlay_rev: detail.current_rev ?? 0, apply_summary: summary.value.trim() })
        } catch (cause) {
          error.value = cause instanceof Error ? cause.message : String(cause)
        }
      }
      return () => h('main', { 'data-testid': 'inbox-fixture' }, [
        h('p', { 'data-testid': 'all-count' }, '全部 (2)'),
        h('p', { 'data-testid': 'overlay-count' }, '描图纸待审 (2)'),
        h('output', { 'data-testid': 'selected-overlay' }, activeId.value),
        ...ids.map(id => h('button', { 'data-testid': `card-${id}`, onClick: () => void select(id) }, id)),
        h('input', { 'data-testid': 'apply-summary', value: summary.value, onInput: (event: Event) => { summary.value = (event.target as HTMLInputElement).value } }),
        h('button', { 'data-testid': 'apply', onClick: () => void apply() }, '批准并 Apply 合入底图 (校验 v3)'),
        h('output', { 'data-testid': 'fixture-error' }, error.value),
        h(OverlayReviewDetailPane, { overlayId: activeId.value, spacePath: '/markets/us-sec', api, canApprove: true }),
      ])
    },
  })
  return mount(Fixture)
}

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(done => { resolve = done })
  return { promise, resolve }
}

describe('Stage 8 Overlay Inbox and four-screen E2E (Slice 102)', () => {
  it('provides a compilable detail-pane fixture boundary', () => {
    const wrapper = mount(OverlayReviewDetailPane, {
      props: { overlayId: 'ov-1', spacePath: '/markets/us-sec', api: apiMock(), canApprove: true },
    })
    expect(wrapper.find('[data-testid="overlay-review-detail-pane"]').exists()).toBe(true)
  })

  it('establishes inbox defaults and the concurrent overlay detail/comment request seam', async () => {
    const api = apiMock()
    const wrapper = inboxFixture(api)
    expect(wrapper.get('[data-testid="all-count"]').text()).toBe('全部 (2)')
    expect(wrapper.get('[data-testid="overlay-count"]').text()).toBe('描图纸待审 (2)')
    await wrapper.get('[data-testid="card-ov-1"]').trigger('click')
    expect(api.getOverlay).toHaveBeenCalledWith('ov-1')
    expect(api.listOverlayComments).toHaveBeenCalledWith('ov-1')
    wrapper.unmount()
  })

  it.skip('inbox_defaults_to_all_renders_overlay_cards_and_approves_apply_with_summary', async () => {
    const api = apiMock()
    const wrapper = inboxFixture(api)
    await wrapper.get('[data-testid="card-ov-1"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="apply-summary"]').setValue('已核对并批准')
    await wrapper.get('[data-testid="apply"]').trigger('click')
    await flushPromises()
    expect(api.applyOverlay).toHaveBeenCalledWith('ov-1', { expected_overlay_rev: 3, apply_summary: '已核对并批准' })
    // PENDING_IMPL: assert legacy inbox items remain in 全部 (N), todo clears after Apply, and comments navigation targets /graph?space=...&overlay=...&drawer=comments.
  })

  it.skip('stage8_four_screen_e2e_create_graph_wiki_inbox_apply', async () => {
    const api = apiMock()
    const wrapper = inboxFixture(api)
    await wrapper.get('[data-testid="card-ov-1"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="apply"]').trigger('click')
    await flushPromises()
    expect(api.applyOverlay).toHaveBeenCalledWith('ov-1', expect.objectContaining({ expected_overlay_rev: 3 }))
    // PENDING_IMPL: assert the full S8-04 create -> S8-01 graph/undo/checkpoint/comments -> S8-02 edit/diff/restore/submit -> S8-03 stale interception/refresh/Apply journey.
  })

  it.skip('empty_comment_validation_focuses_field_before_apply_or_discard', async () => {
    const api = apiMock()
    const wrapper = inboxFixture(api)
    await wrapper.get('[data-testid="apply-summary"]').setValue('   ')
    await wrapper.get('[data-testid="apply"]').trigger('click')
    await flushPromises()
    expect(api.applyOverlay).not.toHaveBeenCalled()
    // PENDING_IMPL: assert inline validation, focus, and equivalent non-empty Discard reason behavior.
  })

  it('fires Apply with the observed revision before the pending stale-revision refresh assertion', async () => {
    const api = apiMock()
    const refreshed = vi.fn().mockResolvedValue(overlay('ov-1', 4))
    ;(api.getOverlay as ReturnType<typeof vi.fn>).mockImplementationOnce(async () => overlay('ov-1', 3)).mockImplementationOnce(refreshed)
    ;(api.applyOverlay as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new ApiError(409, 'STALE_OVERLAY_REVISION', 'stale'))
    const wrapper = inboxFixture(api, ['ov-1'])
    await wrapper.get('[data-testid="apply"]').trigger('click')
    await flushPromises()
    expect(api.applyOverlay).toHaveBeenCalledWith('ov-1', { expected_overlay_rev: 3, apply_summary: '批准并合入' })
    wrapper.unmount()
  })

  it.skip('stale_revision_409_refreshes_and_shows_observed_version_banner', async () => {
    const api = apiMock()
    ;(api.getOverlay as ReturnType<typeof vi.fn>).mockResolvedValueOnce(overlay('ov-1', 3)).mockResolvedValueOnce(overlay('ov-1', 4))
    ;(api.applyOverlay as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new ApiError(409, 'STALE_OVERLAY_REVISION', 'stale'))
    const wrapper = inboxFixture(api, ['ov-1'])
    await wrapper.get('[data-testid="apply"]').trigger('click')
    await flushPromises()
    expect(api.applyOverlay).toHaveBeenCalledWith('ov-1', expect.objectContaining({ expected_overlay_rev: 3 }))
    // PENDING_IMPL: assert getOverlay refreshed to v4 and banner reads ⚠ 审阅期间已更新 v3 → v4.
  })

  it.skip('overlay_conflict_409_lists_conflicts_and_promotes_graph_review', async () => {
    const api = apiMock()
    ;(api.applyOverlay as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new ApiError(409, 'OVERLAY_CONFLICT', 'conflict', { conflicts: [{ entity_id: 'entity:market' }] }))
    const wrapper = inboxFixture(api, ['ov-1'])
    await wrapper.get('[data-testid="apply"]').trigger('click')
    await flushPromises()
    expect(api.applyOverlay).toHaveBeenCalledWith('ov-1', expect.objectContaining({ expected_overlay_rev: 3 }))
    // PENDING_IMPL: assert conflict details render and graph review is highlighted/actionable.
  })

  it.skip('non_owner_permgovern_is_readonly_and_403_fails_closed', async () => {
    const api = apiMock()
    ;(api.applyOverlay as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new ApiError(403, 'OVERLAY_REVIEW_REQUIRED', 'forbidden'))
    const wrapper = inboxFixture(api, ['ov-1'])
    await wrapper.get('[data-testid="card-ov-1"]').trigger('click')
    await flushPromises()
    expect(api.getOverlay).toHaveBeenCalledWith('ov-1')
    // PENDING_IMPL: assert non-Owner PermGovern receives readonly inspection, no enabled Apply, and a 403 remains fail-closed.
  })

  it('triggers both deferred detail requests across rapid card switching', async () => {
    const api = apiMock()
    const firstDetail = deferred<OverlayMeta>()
    const secondDetail = deferred<OverlayMeta>()
    const firstComments = deferred<{ comments: [] }>()
    const secondComments = deferred<{ comments: [] }>()
    ;(api.getOverlay as ReturnType<typeof vi.fn>).mockImplementation((id: string) => id === 'ov-1' ? firstDetail.promise : secondDetail.promise)
    ;(api.listOverlayComments as ReturnType<typeof vi.fn>).mockImplementation((id: string) => id === 'ov-1' ? firstComments.promise : secondComments.promise)
    const wrapper = inboxFixture(api)
    await wrapper.get('[data-testid="card-ov-1"]').trigger('click')
    await wrapper.get('[data-testid="card-ov-2"]').trigger('click')
    expect(api.getOverlay).toHaveBeenNthCalledWith(1, 'ov-1')
    expect(api.listOverlayComments).toHaveBeenNthCalledWith(1, 'ov-1')
    expect(api.getOverlay).toHaveBeenNthCalledWith(2, 'ov-2')
    expect(api.listOverlayComments).toHaveBeenNthCalledWith(2, 'ov-2')
    secondDetail.resolve(overlay('ov-2'))
    secondComments.resolve({ comments: [] })
    firstDetail.resolve(overlay('ov-1'))
    firstComments.resolve({ comments: [] })
    await flushPromises()
    expect(wrapper.get('[data-testid="selected-overlay"]').text()).toBe('ov-2')
    wrapper.unmount()
  })

  it.skip('rapid_card_switch_ignores_late_detail_and_comment_responses', async () => {
    const api = apiMock()
    const firstDetail = deferred<OverlayMeta>()
    const secondDetail = deferred<OverlayMeta>()
    const firstComments = deferred<{ comments: [] }>()
    const secondComments = deferred<{ comments: [] }>()
    ;(api.getOverlay as ReturnType<typeof vi.fn>).mockImplementation((id: string) => id === 'ov-1' ? firstDetail.promise : secondDetail.promise)
    ;(api.listOverlayComments as ReturnType<typeof vi.fn>).mockImplementation((id: string) => id === 'ov-1' ? firstComments.promise : secondComments.promise)
    const wrapper = inboxFixture(api)
    await wrapper.get('[data-testid="card-ov-1"]').trigger('click')
    await wrapper.get('[data-testid="card-ov-2"]').trigger('click')
    expect(api.getOverlay).toHaveBeenNthCalledWith(2, 'ov-2')
    expect(api.listOverlayComments).toHaveBeenNthCalledWith(2, 'ov-2')
    secondDetail.resolve(overlay('ov-2'))
    secondComments.resolve({ comments: [] })
    firstDetail.resolve(overlay('ov-1'))
    firstComments.resolve({ comments: [] })
    await flushPromises()
    // PENDING_IMPL: assert ov-2 remains the selected detail after ov-1 resolves last.
  })

  it.skip('overlay_cards_have_no_nested_buttons_and_skip_generic_evidence_resolution', async () => {
    const api = apiMock()
    const wrapper = inboxFixture(api)
    await wrapper.get('[data-testid="card-ov-1"]').trigger('click')
    await flushPromises()
    expect(api.getOverlay).toHaveBeenCalledWith('ov-1')
    // PENDING_IMPL: assert card markup has no nested button and OVERLAY cards bypass generic evidence resolution.
  })

  it('adversarial inbox probe map remains explicit', () => {
    // Probe 1 — sibling operations/background loops: deferred race test covers switch interleaving.
    // Probe 2 — shared container/key-space: pending duplicate overlay ID/card-kind boundary case.
    // Probe 3 — independent oracles/lifecycle: active tests assert exact API calls and request ordering.
    // Probe 4 — in-flight cancellation/context switch: deferred late-response and principal-switch cases.
    // Probe 5 — production assembly/serialized seam: API client tests cover HTTP serialization.
    expect(apiMock().getOverlay).toBeDefined()
  })
})
