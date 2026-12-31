import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError, EryaApiClient } from '../../api/client'
import type { OverlayApi, OverlayMeta } from '../../api/overlay'
import { HttpOverlayApi } from '../../api/overlay'
import { ERYA_SHELL_SIDEBAR_KEY } from '../../stores/workspace'
import { overlayState, resetOverlayState } from '../../stores/overlay'
import OverlayWikiWorkspace from './OverlayWikiWorkspace.vue'
import { diffInlineTokens, diffOverlayText, restoreDeletedParagraph, restoreParagraph, tokenizeEryaText } from './overlayTextDiff'

const overlay: OverlayMeta = { overlay_id: 'ov-098', title: 'SEC 2025Q1', space_path: '/markets/us-sec', status: 'DRAFT', current_rev: 3 }

function entity(overrides: Record<string, unknown> = {}) {
  return {
    title: 'NMTC',
    content_markdown: '据 [[claim:clm:new|新声明]] 与 [[obs:obs:new|新证据]]。',
    base_markdown: '据 [[claim:clm:old|旧声明]] 与 [[obs:obs:old|旧证据]]。\n\n已删除的历史段。',
    base_version: 4,
    in_overlay_space: true,
    overlay_status: 'MODIFIED',
    ...overrides,
  }
}

function fakeApi(current = entity(), previous = entity({ content_markdown: '上一版本专属文本 [[claim:clm:prev|上一声明]]。' })) {
  const calls = { getOverlayEntity: [] as Array<[string, string, Record<string, unknown> | undefined]>, putOverlayWorking: [] as Array<[string, unknown[]]>, checkpointOverlay: [] as Array<[string, unknown]>, discardOverlayWorking: [] as string[] }
  const api = {
    getOverlayEntity: vi.fn(async (id: string, entityId: string, query?: Record<string, unknown>) => { calls.getOverlayEntity.push([id, entityId, query]); return query?.include_working === false ? previous : current }),
    putOverlayWorking: vi.fn(async (id: string, ops: unknown[]) => { calls.putOverlayWorking.push([id, ops]); return {} }),
    checkpointOverlay: vi.fn(async (id: string, input: unknown) => { calls.checkpointOverlay.push([id, input]); return { rev: 4 } }),
    discardOverlayWorking: vi.fn(async (id: string) => { calls.discardOverlayWorking.push(id) }),
  } as unknown as OverlayApi
  return { api, calls }
}

function mountWorkspace(api: OverlayApi, props: Partial<{ overlay: OverlayMeta; overlayId: string; entityId: string }> = {}, shell = false) {
  return mount(OverlayWikiWorkspace, { props: { overlay, overlayId: overlay.overlay_id, entityId: 'entity:nmtc', api, ...props }, global: { provide: { [ERYA_SHELL_SIDEBAR_KEY as symbol]: shell } } })
}

let wrappers: VueWrapper[] = []
beforeEach(() => { resetOverlayState(); vi.useFakeTimers() })
afterEach(() => { for (const wrapper of wrappers.splice(0)) wrapper.unmount(); resetOverlayState(); vi.useRealTimers(); vi.restoreAllMocks() })

describe('overlayTextDiff', () => {
  it('word_and_capsule_diff_preserves_erya_primitive_atomicity', () => {
    const tokens = tokenizeEryaText('前缀 [[claim:clm-1|供应链声明]] 后缀 [[obs:obs-1|P.14]]')
    expect(tokens.filter((token) => token.kind === 'capsule').map((token) => token.value)).toEqual(['[[claim:clm-1|供应链声明]]', '[[obs:obs-1|P.14]]'])
    expect(tokens.some((token) => token.value.includes('claim:') && token.kind === 'word')).toBe(false)
    const diff = diffInlineTokens('据 [[claim:clm-1|旧声明]]。', '据 [[claim:clm-2|新声明]]。')
    expect(diff.before.find((token) => token.value.includes('claim:'))?.state).toBe('removed')
    expect(diff.after.find((token) => token.value.includes('claim:'))?.state).toBe('added')
  })

  it('aligns_middle_deletion_and_insertion_and_restores_original_order', () => {
    expect(diffOverlayText('A\n\nB\n\nC', 'A\n\nC').map((item) => item.kind)).toEqual(['unchanged', 'deleted', 'unchanged'])
    expect(diffOverlayText('A\n\nC', 'A\n\nB\n\nC').map((item) => item.kind)).toEqual(['unchanged', 'added', 'unchanged'])
    expect(restoreDeletedParagraph(['A', 'C'], 1, 'B')).toEqual(['A', 'B', 'C'])
    expect(restoreParagraph('edited', 'baseline')).toBe('baseline')
  })
})

describe('OverlayWikiWorkspace', () => {
  it('dual_baseline_switches_diff_rendering_and_restores_second_of_two_deleted_blocks', async () => {
    const current = entity({ content_markdown: '当前段\n\nC', base_markdown: '底图段\n\n已删除的历史段\n\nC\n\n第二个已删除段' })
    const { api, calls } = fakeApi(current, entity({ content_markdown: '上一版本专属文本' }))
    const wrapper = mountWorkspace(api); wrappers.push(wrapper); await flushPromises()
    expect(calls.getOverlayEntity).toEqual(expect.arrayContaining([[overlay.overlay_id, 'entity:nmtc', { rev: 2, include_working: false }]]))
    expect(wrapper.findAll('.del-ghost-block')).toHaveLength(2)
    await wrapper.findAll('.mode-group button')[1].trigger('click')
    expect(wrapper.find('[data-testid="overlay-diff-pane"]').exists()).toBe(true)
    expect(wrapper.find('.diff-pane-before').text()).toContain('底图段')
    await wrapper.findAll('.baseline-wrap button')[1].trigger('click'); await flushPromises()
    expect(wrapper.find('.diff-pane-before').text()).toContain('上一版本专属文本')
    expect(wrapper.find('.diff-pane-before').text()).not.toContain('旧声明')
    expect(wrapper.find('.diff-pane-after').text()).toContain('当前段')
    const before = calls.putOverlayWorking.length
    await wrapper.findAll('.restore-deleted')[1].trigger('click')
    await vi.advanceTimersByTimeAsync(600); await flushPromises()
    expect(calls.putOverlayWorking.length).toBe(before + 1)
    const payload = calls.putOverlayWorking.at(-1)?.[1][0] as Record<string, unknown>
    expect((payload.item as Record<string, unknown>).content_markdown).toContain('第二个已删除段')
    await wrapper.findAll('.mode-group button')[0].trigger('click')
    expect((wrapper.get('[data-testid="overlay-editor"]').element as HTMLTextAreaElement).value).toContain('第二个已删除段')
    expect(wrapper.findAll('.del-ghost-block')).toHaveLength(1)
  })

  it('diff_mode_exposes_deleted_collapse_and_expand_control', async () => {
    const { api } = fakeApi(); const wrapper = mountWorkspace(api); wrappers.push(wrapper); await flushPromises()
    await wrapper.findAll('.mode-group button')[1].trigger('click')
    expect(wrapper.find('.toggle-deleted').text()).toContain('收起')
    await wrapper.find('.toggle-deleted').trigger('click'); expect(wrapper.findAll('.del-ghost-block')).toHaveLength(0)
    expect(wrapper.find('.toggle-deleted').text()).toContain('展开查看')
    await wrapper.find('.toggle-deleted').trigger('click'); expect(wrapper.findAll('.del-ghost-block')).toHaveLength(1)
  })

  it('scoped_entity_revert_uses_put_working_delete_op_never_global_delete_and_disables_added', async () => {
    const { api, calls } = fakeApi(); const wrapper = mountWorkspace(api); wrappers.push(wrapper); await flushPromises()
    await wrapper.find('footer button').trigger('click')
    expect(calls.putOverlayWorking[0][1][0]).toMatchObject({ op: 'DELETE', key: 'wiki:entity:nmtc', item_key: 'wiki:entity:nmtc', item: { kind: 'ItemWikiDoc', entity_id: 'entity:nmtc' } })
    expect(calls.discardOverlayWorking).toHaveLength(0)
    const added = fakeApi(entity({ overlay_status: 'ADDED', base_markdown: '' })); const addedWrapper = mountWorkspace(added.api); wrappers.push(addedWrapper); await flushPromises()
    expect((addedWrapper.find('footer button').element as HTMLButtonElement).disabled).toBe(true)
    expect(addedWrapper.find('footer button').attributes('title')).toContain('无底图版本')
  })

  it.each([0, 1])('current_rev_%s_disables_previous_without_rev_zero_previous_fetch', async (revision) => {
    const { api, calls } = fakeApi(entity({ in_overlay_space: false, owner_space_path: '/legal/contracts' }))
    const wrapper = mountWorkspace(api, { overlay: { ...overlay, current_rev: revision }, entityId: 'entity:external' }); wrappers.push(wrapper); await flushPromises()
    const previousButton = wrapper.findAll('.baseline-wrap button')[1]
    expect((previousButton.element as HTMLButtonElement).disabled).toBe(true)
    expect(previousButton.attributes('title')).toBe('暂无上一描图版本')
    expect(calls.getOverlayEntity).toHaveLength(1)
    expect(calls.getOverlayEntity.every(([, , query]) => query?.include_working !== false)).toBe(true)
    expect(wrapper.get('[data-testid="overlay-editor"]').attributes('readonly')).toBeDefined()
    expect(wrapper.text()).toContain('只读提示')
    await wrapper.get('[data-testid="create-related-overlay"]').trigger('click'); expect(overlayState.createSpacePath).toBe('/legal/contracts')
  })

  it('mode_switches_live_diff_source_live_without_editing_or_autosave', async () => {
    const { api, calls } = fakeApi(); const wrapper = mountWorkspace(api); wrappers.push(wrapper); await flushPromises()
    const value = (wrapper.get('[data-testid="overlay-editor"]').element as HTMLTextAreaElement).value
    await wrapper.findAll('.mode-group button')[1].trigger('click'); expect(wrapper.find('[data-testid="overlay-diff-pane"]').exists()).toBe(true)
    expect(wrapper.findAll('.mode-group button')[1].classes()).toContain('active')
    await wrapper.findAll('.mode-group button')[2].trigger('click'); expect(wrapper.find('[data-testid="overlay-source"]').exists()).toBe(true)
    expect((wrapper.get('[data-testid="overlay-source"]').element as HTMLTextAreaElement).value).toBe(value)
    expect(wrapper.get('[data-testid="overlay-source"]').attributes('readonly')).toBeUndefined()
    await wrapper.findAll('.mode-group button')[0].trigger('click'); expect(wrapper.find('[data-testid="overlay-editor"]').exists()).toBe(true)
    expect((wrapper.get('[data-testid="overlay-editor"]').element as HTMLTextAreaElement).value).toBe(value)
    await vi.advanceTimersByTimeAsync(600); expect(calls.putOverlayWorking).toHaveLength(0)
  })

  it('debounces_working_at_exact_600ms_and_resets_on_latest_edit', async () => {
    const { api, calls } = fakeApi(); const wrapper = mountWorkspace(api); wrappers.push(wrapper); await flushPromises()
    const editor = wrapper.get('[data-testid="overlay-editor"]')
    await editor.setValue('A'); await vi.advanceTimersByTimeAsync(599); expect(calls.putOverlayWorking).toHaveLength(0)
    await editor.setValue('B'); await vi.advanceTimersByTimeAsync(599); expect(calls.putOverlayWorking).toHaveLength(0)
    await vi.advanceTimersByTimeAsync(1); expect(calls.putOverlayWorking).toHaveLength(1)
    expect(((calls.putOverlayWorking[0][1][0] as Record<string, unknown>).item as Record<string, unknown>).content_markdown).toBe('B')
    expect(wrapper.get('[data-testid="buffer-status"]').text()).toContain('已自动暂存至描图纸')
  })

  it('checkpoint_sends_loaded_revision_cas_and_preserves_input_on_stale_or_empty', async () => {
    const { api, calls } = fakeApi(); const checkpointMock = api.checkpointOverlay as ReturnType<typeof vi.fn>; checkpointMock.mockImplementationOnce(async (id: string, input: unknown) => { calls.checkpointOverlay.push([id, input]); throw new ApiError(409, 'STALE_OVERLAY_REVISION', 'stale') }).mockImplementationOnce(async (id: string, input: unknown) => { calls.checkpointOverlay.push([id, input]); throw new ApiError(422, 'OVERLAY_EMPTY', 'ErrOverlayEmpty') })
    const wrapper = mountWorkspace(api); wrappers.push(wrapper); await flushPromises()
    expect(wrapper.get('[data-testid="buffer-status"]').text()).toContain('未生成 Checkpoint')
    await wrapper.get('[data-testid="overlay-editor"]').setValue('稿件必须保留'); await wrapper.find('.btn-save').trigger('click')
    expect(calls.checkpointOverlay[0][1]).toEqual({ expected_overlay_rev: 3 })
    expect((wrapper.get('[data-testid="overlay-editor"]').element as HTMLTextAreaElement).value).toBe('稿件必须保留')
    expect(wrapper.get('[role="alert"]').text()).toContain('保留')
    await wrapper.find('.btn-save').trigger('click'); expect(calls.checkpointOverlay[1][1]).toEqual({ expected_overlay_rev: 3 }); expect(wrapper.get('[role="alert"]').text()).toContain('无净改动')
    const success = fakeApi(); const successWrapper = mountWorkspace(success.api); wrappers.push(successWrapper); await flushPromises(); await successWrapper.find('.btn-save').trigger('click'); await flushPromises()
    expect(successWrapper.get('[data-testid="buffer-status"]').text()).toContain('已保存描图版本 v4')
  })

  it.each(['APPLIED', 'DISCARDED'] as const)('%s_terminal_overlay_blocks_edit_checkpoint_revert', async (status) => {
    const { api, calls } = fakeApi(); const wrapper = mountWorkspace(api, { overlay: { ...overlay, status } }); wrappers.push(wrapper); await flushPromises()
    await wrapper.get('[data-testid="overlay-editor"]').setValue('must not write'); await wrapper.find('.btn-save').trigger('click'); await wrapper.find('footer button').trigger('click'); await vi.advanceTimersByTimeAsync(600)
    expect(calls.putOverlayWorking).toHaveLength(0); expect(calls.checkpointOverlay).toHaveLength(0)
    expect((wrapper.find('.btn-save').element as HTMLButtonElement).disabled).toBe(true)
  })

  it('renders_translucent_inspector_content_and_no_duplicate_shell_sidebar', async () => {
    const { api } = fakeApi(entity({ base_version: 4, overlay_status: 'MODIFIED' })); const wrapper = mountWorkspace(api, {}, true); wrappers.push(wrapper); await flushPromises()
    expect(wrapper.find('.tracing-workspace').exists()).toBe(true); expect(wrapper.find('.para-block').classes()).toContain('modified'); expect(wrapper.findAll('.left-tree')).toHaveLength(0)
    const shell = mount(defineComponent({ setup: () => () => h('div', [h('aside', { class: 'directory-nav-sidebar' }), h(OverlayWikiWorkspace, { overlay, overlayId: overlay.overlay_id, entityId: 'entity:nmtc', api })]) }), { global: { provide: { [ERYA_SHELL_SIDEBAR_KEY as symbol]: true } } }); wrappers.push(shell); await flushPromises()
    expect(shell.findAll('.directory-nav-sidebar')).toHaveLength(1); expect(shell.findAll('.left-tree')).toHaveLength(0)
    expect(wrapper.find('.insp-col').text()).toContain('词条版本基线'); expect(wrapper.find('.insp-col').text()).toContain('底图 v4'); expect(wrapper.find('.insp-col').text()).toContain('叠影状态 · MODIFIED')
    const external = fakeApi(entity({ in_overlay_space: false, owner_space_path: '/legal/contracts' })); const externalWrapper = mountWorkspace(external.api); wrappers.push(externalWrapper); await flushPromises(); expect(externalWrapper.find('.insp-col').text()).toContain('只读提示')
  })

  it('OverlayWikiWorkspace_Adversarial executes all five mechanical probes', async () => {
    // Probe 1: interleave baseline, editor, checkpoint, and unmount; each operation retains its own result.
    // Probe 2: identical raw suffixes across entity kinds use distinct scoped wiki keys.
    // Probe 3: independent call recorder checks exact writes and lifecycle survival.
    // Probe 4: stale checkpoint failure is followed by a newer edit without rollback pollution.
    // Probe 5: HttpOverlayApi crosses the real JSON method/path/body serialization boundary.
    const first = fakeApi(); const firstWrapper = mountWorkspace(first.api); wrappers.push(firstWrapper); await flushPromises()
    await firstWrapper.findAll('.baseline-wrap button')[1].trigger('click'); await firstWrapper.get('[data-testid="overlay-editor"]').setValue('newer'); await vi.advanceTimersByTimeAsync(600); await firstWrapper.find('.btn-save').trigger('click'); const writesBeforeUnmount = first.calls.putOverlayWorking.length; firstWrapper.unmount(); await vi.advanceTimersByTimeAsync(600)
    expect(writesBeforeUnmount).toBe(1); expect(first.calls.putOverlayWorking).toHaveLength(1); expect(first.calls.checkpointOverlay[0][1]).toEqual({ expected_overlay_rev: 3 })
    const second = fakeApi(); const secondWrapper = mountWorkspace(second.api, { entityId: 'claim:nmtc' }); wrappers.push(secondWrapper); await flushPromises(); await secondWrapper.get('[data-testid="overlay-editor"]').setValue('claim value'); await vi.advanceTimersByTimeAsync(600)
    expect((first.calls.putOverlayWorking[0][1][0] as Record<string, unknown>).key).toBe('wiki:entity:nmtc'); expect((second.calls.putOverlayWorking[0][1][0] as Record<string, unknown>).key).toBe('wiki:claim:nmtc')
    const stale = fakeApi(); (stale.api.checkpointOverlay as ReturnType<typeof vi.fn>).mockImplementationOnce(async (id: string, input: unknown) => { stale.calls.checkpointOverlay.push([id, input]); throw new ApiError(409, 'STALE_OVERLAY_REVISION', 'stale') }); const staleWrapper = mountWorkspace(stale.api); wrappers.push(staleWrapper); await flushPromises(); await staleWrapper.get('[data-testid="overlay-editor"]').setValue('kept'); await staleWrapper.find('.btn-save').trigger('click'); await staleWrapper.get('[data-testid="overlay-editor"]').setValue('latest'); await vi.advanceTimersByTimeAsync(600); expect((staleWrapper.get('[data-testid="overlay-editor"]').element as HTMLTextAreaElement).value).toBe('latest'); expect(((stale.calls.putOverlayWorking.at(-1)?.[1][0] as Record<string, unknown>).item as Record<string, unknown>)).toMatchObject({ content_markdown: 'latest' })
    const wire: Array<{ url: string; init?: RequestInit }> = []; const client = new EryaApiClient({ fetchImpl: async (input, init) => { wire.push({ url: String(input), init }); return new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } }) } }); await new HttpOverlayApi(client).putOverlayWorking('ov/space', [{ op: 'UPSERT', key: 'wiki:x', item: { content_markdown: '✓' } }]); expect(wire[0].url).toContain('/api/v1/overlays/ov%2Fspace/working'); expect(wire[0].init?.method).toBe('PUT'); expect(String(wire[0].init?.body)).toContain('wiki:x')
  })
})

it.skip('pixel_exact_stitch_snapshot_pending', () => {
  // PENDING_IMPL: compare computed layout tokens against the browser-rendered S8-02 snapshot.
})
