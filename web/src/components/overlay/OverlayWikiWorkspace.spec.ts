import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { defineComponent, h } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError, EryaApiClient } from '../../api/client'
import type { OverlayApi, OverlayMeta } from '../../api/overlay'
import { HttpOverlayApi } from '../../api/overlay'
import { ERYA_SHELL_SIDEBAR_KEY } from '../../stores/workspace'
import { overlayState, resetOverlayState } from '../../stores/overlay'
import OverlayDiffPane from './OverlayDiffPane.vue'
import OverlayWikiWorkspace from './OverlayWikiWorkspace.vue'
import { deletedParagraphGhosts, diffInlineTokens, diffOverlayText, restoreDeletedParagraph, restoreParagraph, tokenizeEryaText } from './overlayTextDiff'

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
    expect(diff.before.map((token) => token.value)).toContain('[[claim:clm-1|旧声明]]')
    expect(diff.after.map((token) => token.value)).toContain('[[claim:clm-2|新声明]]')
    expect(diff.before.find((token) => token.value.includes('claim:'))?.state).toBe('removed')
    expect(diff.after.find((token) => token.value.includes('claim:'))?.state).toBe('added')
  })

  it('aligns_middle_deletion_and_insertion_and_restores_original_order', () => {
    expect(diffOverlayText('A\n\nB\n\nC', 'A\n\nC').map((item) => item.kind)).toEqual(['unchanged', 'deleted', 'unchanged'])
    expect(diffOverlayText('A\n\nC', 'A\n\nB\n\nC').map((item) => item.kind)).toEqual(['unchanged', 'added', 'unchanged'])
    expect(diffOverlayText('same\n\nremoved', 'same\n\nnew').map((item) => item.kind)).toEqual(['unchanged', 'modified'])
    expect(restoreDeletedParagraph(['A', 'C'], 1, 'B')).toEqual(['A', 'B', 'C'])
    expect(restoreParagraph('edited', 'baseline')).toBe('baseline')
    expect(deletedParagraphGhosts('A\n\nB\n\nC', 'Intro\n\nA\n\nC')).toEqual([{ paragraph: 'B', beforeIndex: 1, insertionIndex: 2 }])
    expect(deletedParagraphGhosts('A\n\nPriorOnly\n\nC', 'A\n\nC')).toEqual([{ paragraph: 'PriorOnly', beforeIndex: 1, insertionIndex: 1 }])
  })
})

describe('OverlayWikiWorkspace', () => {
  it('dual_baseline_switches_diff_rendering_and_restores_second_of_two_deleted_blocks', async () => {
    const current = entity({ content_markdown: '当前段\n\nC', base_markdown: '底图段\n\n已删除的历史段\n\nC\n\n第二个已删除段' })
    const { api, calls } = fakeApi(current, entity({ content_markdown: '上一版本专属文本' }))
    const wrapper = mountWorkspace(api); wrappers.push(wrapper); await flushPromises()
    expect(calls.getOverlayEntity).toHaveLength(2)
    expect(calls.getOverlayEntity[0][2]).toEqual({ rev: 0, include_working: true })
    expect(calls.getOverlayEntity[1][2]).toEqual({ rev: 2, include_working: false })
    expect(wrapper.find('.tracing-workspace').exists()).toBe(true)
    expect(wrapper.findAll('.del-ghost-block')).toHaveLength(2)
    await wrapper.findAll('.mode-group button')[1].trigger('click')
    expect(wrapper.find('[data-testid="overlay-diff-pane"]').exists()).toBe(true)
    expect(wrapper.find('.diff-pane-before').text()).toContain('底图段')
    await wrapper.findAll('.baseline-wrap button')[1].trigger('click'); await flushPromises()
    expect(wrapper.text()).toContain('上一版本')
    expect(wrapper.find('.diff-pane-before').text()).toContain('上一版本专属文本')
    expect(wrapper.find('.diff-pane-before').text()).not.toContain('旧声明')
    expect(wrapper.find('.diff-pane-after').text()).toContain('当前段')
    const before = calls.putOverlayWorking.length
    await wrapper.findAll('.restore-deleted')[1].trigger('click')
    await vi.advanceTimersByTimeAsync(600); await flushPromises()
    expect(calls.putOverlayWorking.length).toBe(before + 1)
    const payload = calls.putOverlayWorking.at(-1)?.[1][0] as Record<string, unknown>
    expect(payload).toMatchObject({ op: 'UPSERT', item_key: 'WIKI_DOC:entity:nmtc', item: { kind: 'WIKI_DOC', wiki_doc: { entity_id: 'entity:nmtc', base_version: 4 } } })
    expect(((payload.item as Record<string, unknown>).wiki_doc as Record<string, unknown>).content_markdown).toContain('第二个已删除段')
    await wrapper.findAll('.mode-group button')[0].trigger('click')
    expect((wrapper.get('[data-testid="overlay-editor"]').element as HTMLTextAreaElement).value).toContain('第二个已删除段')
    expect(wrapper.findAll('.del-ghost-block')).toHaveLength(1)
  })

  it('restore_deleted_uses_aligned_position_after_user_added_paragraphs', async () => {
    const current = entity({ content_markdown: 'Intro\n\nA\n\nC', base_markdown: 'A\n\nB\n\nC' })
    const { api, calls } = fakeApi(current)
    const wrapper = mountWorkspace(api)
    wrappers.push(wrapper)
    await flushPromises()
    expect(wrapper.findAll('.del-ghost-block')).toHaveLength(1)
    await wrapper.find('.restore-deleted').trigger('click')
    expect((wrapper.get('[data-testid="overlay-editor"]').element as HTMLTextAreaElement).value).toBe('Intro\n\nA\n\nB\n\nC')
    await vi.advanceTimersByTimeAsync(600)
    await flushPromises()
    const payload = calls.putOverlayWorking.at(-1)?.[1][0] as Record<string, unknown>
    expect((payload.item as Record<string, unknown>).wiki_doc).toMatchObject({ content_markdown: 'Intro\n\nA\n\nB\n\nC' })
  })

  it('restore_deleted_from_previous_baseline_uses_previous_neighbor_position', async () => {
    const current = entity({ content_markdown: 'A\n\nC', base_markdown: 'A\n\nC' })
    const { api } = fakeApi(current, entity({ content_markdown: 'A\n\nPriorOnly\n\nC' }))
    const wrapper = mountWorkspace(api)
    wrappers.push(wrapper)
    await flushPromises()
    await wrapper.findAll('.baseline-wrap button')[1].trigger('click')
    await flushPromises()
    expect(wrapper.find('.del-ghost-block').text()).toContain('PriorOnly')
    await wrapper.findAll('.mode-group button')[1].trigger('click')
    expect(wrapper.find('.del-ghost-block').text()).toContain('PriorOnly')
    await wrapper.find('.restore-deleted').trigger('click')
    await wrapper.findAll('.mode-group button')[0].trigger('click')
    expect((wrapper.get('[data-testid="overlay-editor"]').element as HTMLTextAreaElement).value).toBe('A\n\nPriorOnly\n\nC')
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
    expect(calls.putOverlayWorking).toHaveLength(1)
    expect(calls.putOverlayWorking[0][1][0]).toEqual({ op: 'DELETE', item_key: 'WIKI_DOC:entity:nmtc' })
    expect(calls.putOverlayWorking[0][1][0]).not.toHaveProperty('url')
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
    await wrapper.get('[data-testid="create-related-overlay"]').trigger('click')
    expect(overlayState.createModalOpen).toBe(true)
    expect(overlayState.createSpacePath).toBe('/legal/contracts')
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
    expect(calls.putOverlayWorking[0][1][0]).toMatchObject({ op: 'UPSERT', item_key: 'WIKI_DOC:entity:nmtc', item: { kind: 'WIKI_DOC', wiki_doc: { entity_id: 'entity:nmtc', base_version: 4, content_markdown: 'B' } } })
    expect(wrapper.get('[data-testid="buffer-status"]').text()).toContain('已自动暂存至描图纸')
  })

  it('revert_cancels_pending_autosave_and_never_upserts_restored_base', async () => {
    const { api, calls } = fakeApi()
    let resolveDelete!: () => void
    ;(api.putOverlayWorking as ReturnType<typeof vi.fn>).mockImplementationOnce(async (id: string, ops: unknown[]) => {
      calls.putOverlayWorking.push([id, ops])
      await new Promise<void>((resolve) => { resolveDelete = resolve })
      return {}
    })
    const wrapper = mountWorkspace(api)
    wrappers.push(wrapper)
    await flushPromises()
    await wrapper.get('[data-testid="overlay-editor"]').setValue('临时编辑稿')
    await wrapper.find('footer button').trigger('click')
    await flushPromises()
    expect(calls.putOverlayWorking).toHaveLength(1)
    expect(calls.putOverlayWorking[0][1]).toEqual([{ op: 'DELETE', item_key: 'WIKI_DOC:entity:nmtc' }])
    resolveDelete()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(600)
    await flushPromises()
    expect(calls.putOverlayWorking).toHaveLength(1)
    expect(calls.putOverlayWorking.every(([, ops]) => (ops[0] as Record<string, unknown>).op === 'DELETE')).toBe(true)
    expect((wrapper.get('[data-testid="overlay-editor"]').element as HTMLTextAreaElement).value).toBe(entity().base_markdown)
  })

  it('checkpoint_waits_for_inflight_autosave_before_posting', async () => {
    const { api, calls } = fakeApi()
    const order: string[] = []
    let resolvePut!: () => void
    ;(api.putOverlayWorking as ReturnType<typeof vi.fn>).mockImplementation(async (id: string, ops: unknown[]) => {
      calls.putOverlayWorking.push([id, ops])
      order.push('PUT_START')
      await new Promise<void>((resolve) => { resolvePut = resolve })
      order.push('PUT_END')
      return {}
    })
    ;(api.checkpointOverlay as ReturnType<typeof vi.fn>).mockImplementation(async (id: string, input: unknown) => {
      calls.checkpointOverlay.push([id, input])
      order.push('CHECKPOINT')
      return { rev: 4 }
    })
    const wrapper = mountWorkspace(api)
    wrappers.push(wrapper)
    await flushPromises()
    await wrapper.get('[data-testid="overlay-editor"]').setValue('慢速暂存稿')
    await vi.advanceTimersByTimeAsync(600)
    expect(order).toEqual(['PUT_START'])
    await wrapper.find('.btn-save').trigger('click')
    await flushPromises()
    expect(order).toEqual(['PUT_START'])
    expect(calls.checkpointOverlay).toHaveLength(0)
    resolvePut()
    await flushPromises()
    await flushPromises()
    expect(order).toEqual(['PUT_START', 'PUT_END', 'CHECKPOINT'])
    expect(calls.putOverlayWorking).toHaveLength(1)
    expect(calls.checkpointOverlay).toHaveLength(1)
  })

  it('autosave_undo_during_inflight_put_rewrites_original_before_showing_saved', async () => {
    const { api, calls } = fakeApi(entity({ content_markdown: 'Original', base_markdown: 'Base' }))
    const gates: Array<() => void> = []
    const persisted: string[] = []
    ;(api.putOverlayWorking as ReturnType<typeof vi.fn>).mockImplementation(async (id: string, ops: unknown[]) => {
      calls.putOverlayWorking.push([id, ops])
      const payload = ops[0] as { item?: { wiki_doc?: { content_markdown?: string } } }
      persisted.push(payload.item?.wiki_doc?.content_markdown ?? '')
      await new Promise<void>((resolve) => { gates.push(resolve) })
      return {}
    })
    const wrapper = mountWorkspace(api)
    wrappers.push(wrapper)
    await flushPromises()
    const editor = wrapper.get('[data-testid="overlay-editor"]')
    expect((editor.element as HTMLTextAreaElement).value).toBe('Original')
    await editor.setValue('Temporary')
    await vi.advanceTimersByTimeAsync(600)
    expect(persisted).toEqual(['Temporary'])
    expect(gates).toHaveLength(1)
    expect(wrapper.get('[data-testid="buffer-status"]').text()).not.toContain('已自动暂存')
    await editor.setValue('Temporary and another change')
    await editor.setValue('Original')
    await vi.advanceTimersByTimeAsync(600)
    expect(persisted).toEqual(['Temporary'])
    expect(wrapper.get('[data-testid="buffer-status"]').text()).not.toContain('已自动暂存')
    gates[0]()
    await flushPromises()
    await flushPromises()
    expect(persisted).toEqual(['Temporary', 'Original'])
    expect(gates).toHaveLength(2)
    expect(wrapper.get('[data-testid="buffer-status"]').text()).not.toContain('已自动暂存')
    gates[1]()
    await flushPromises()
    await flushPromises()
    expect(persisted).toEqual(['Temporary', 'Original'])
    expect((wrapper.get('[data-testid="overlay-editor"]').element as HTMLTextAreaElement).value).toBe('Original')
    expect(wrapper.get('[data-testid="buffer-status"]').text()).toContain('已自动暂存至描图纸')
  })

  it('checkpoint_clicked_in_overlay_a_never_posts_to_overlay_b_after_switch', async () => {
    const { api, calls } = fakeApi(entity({ content_markdown: 'Original', base_markdown: 'Base' }))
    let resolveDelete!: () => void
    ;(api.putOverlayWorking as ReturnType<typeof vi.fn>).mockImplementation(async (id: string, ops: unknown[]) => {
      calls.putOverlayWorking.push([id, ops])
      if ((ops[0] as Record<string, unknown>).op === 'DELETE') {
        await new Promise<void>((resolve) => { resolveDelete = resolve })
      }
      return {}
    })
    const wrapper = mountWorkspace(api, {
      overlayId: 'ov-a',
      overlay: { ...overlay, overlay_id: 'ov-a', current_rev: 3 },
    })
    wrappers.push(wrapper)
    await flushPromises()
    await wrapper.find('.btn-revert').trigger('click')
    await flushPromises()
    expect(calls.putOverlayWorking).toHaveLength(1)
    expect(calls.putOverlayWorking[0][0]).toBe('ov-a')
    expect(calls.putOverlayWorking[0][1][0]).toEqual({ op: 'DELETE', item_key: 'WIKI_DOC:entity:nmtc' })
    await wrapper.find('.btn-save').trigger('click')
    await wrapper.setProps({
      overlayId: 'ov-b',
      overlay: { ...overlay, overlay_id: 'ov-b', current_rev: 3 },
    })
    await flushPromises()
    expect(wrapper.find('.tracing-watermark').text()).toContain('ov-b')
    resolveDelete()
    await flushPromises()
    await flushPromises()
    expect(calls.checkpointOverlay.some(([id]) => id === 'ov-b')).toBe(false)
    expect(calls.checkpointOverlay).toHaveLength(0)
    expect(wrapper.get('[data-testid="buffer-status"]').text()).not.toContain('已保存描图版本')
  })

  it('checkpoint_sends_loaded_revision_cas_and_preserves_input_on_stale_or_empty', async () => {
    const { api, calls } = fakeApi(); const checkpointMock = api.checkpointOverlay as ReturnType<typeof vi.fn>; checkpointMock.mockImplementationOnce(async (id: string, input: unknown) => { calls.checkpointOverlay.push([id, input]); throw new ApiError(409, 'STALE_OVERLAY_REVISION', 'stale') }).mockImplementationOnce(async (id: string, input: unknown) => { calls.checkpointOverlay.push([id, input]); throw new ApiError(422, 'OVERLAY_EMPTY', 'ErrOverlayEmpty') }).mockImplementationOnce(async (id: string, input: unknown) => { calls.checkpointOverlay.push([id, input]); throw new ApiError(400, 'INVALID_INPUT', 'overlay has no changes') })
    const wrapper = mountWorkspace(api); wrappers.push(wrapper); await flushPromises()
    expect(wrapper.get('[data-testid="buffer-status"]').text()).toContain('未生成 Checkpoint')
    await wrapper.get('[data-testid="overlay-editor"]').setValue('稿件必须保留'); await wrapper.find('.btn-save').trigger('click'); await flushPromises()
    expect(calls.checkpointOverlay[0][1]).toEqual({ expected_overlay_rev: 3 })
    expect((wrapper.get('[data-testid="overlay-editor"]').element as HTMLTextAreaElement).value).toBe('稿件必须保留')
    expect(wrapper.get('[role="alert"]').text()).toContain('保留')
    await wrapper.find('.btn-save').trigger('click'); await flushPromises(); expect(calls.checkpointOverlay[1][1]).toEqual({ expected_overlay_rev: 3 }); expect(wrapper.get('[role="alert"]').text()).toContain('无净改动')
    await wrapper.find('.btn-save').trigger('click'); await flushPromises(); expect(calls.checkpointOverlay[2][1]).toEqual({ expected_overlay_rev: 3 }); expect(wrapper.get('[role="alert"]').text()).toContain('无净改动')
    const success = fakeApi(); const successWrapper = mountWorkspace(success.api); wrappers.push(successWrapper); await flushPromises(); await successWrapper.find('.btn-save').trigger('click'); await flushPromises(); await flushPromises()
    expect(successWrapper.get('[data-testid="buffer-status"]').text()).toContain('已保存描图版本 v4')
  })

  it.each(['APPLIED', 'DISCARDED'] as const)('%s_terminal_overlay_blocks_edit_checkpoint_revert', async (status) => {
    const { api, calls } = fakeApi(); const wrapper = mountWorkspace(api, { overlay: { ...overlay, status } }); wrappers.push(wrapper); await flushPromises()
    expect(wrapper.get('[data-testid="overlay-editor"]').attributes('readonly')).toBeDefined()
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
    expect((first.calls.putOverlayWorking[0][1][0] as Record<string, unknown>).item_key).toBe('WIKI_DOC:entity:nmtc'); expect((second.calls.putOverlayWorking[0][1][0] as Record<string, unknown>).item_key).toBe('WIKI_DOC:claim:nmtc')
    const stale = fakeApi(); (stale.api.checkpointOverlay as ReturnType<typeof vi.fn>).mockImplementationOnce(async (id: string, input: unknown) => { stale.calls.checkpointOverlay.push([id, input]); throw new ApiError(409, 'STALE_OVERLAY_REVISION', 'stale') }); const staleWrapper = mountWorkspace(stale.api); wrappers.push(staleWrapper); await flushPromises(); await staleWrapper.get('[data-testid="overlay-editor"]').setValue('kept'); await staleWrapper.find('.btn-save').trigger('click'); await staleWrapper.get('[data-testid="overlay-editor"]').setValue('latest'); await vi.advanceTimersByTimeAsync(600); expect((staleWrapper.get('[data-testid="overlay-editor"]').element as HTMLTextAreaElement).value).toBe('latest'); expect(((stale.calls.putOverlayWorking.at(-1)?.[1][0] as Record<string, unknown>).item as Record<string, unknown>)).toMatchObject({ kind: 'WIKI_DOC', wiki_doc: { content_markdown: 'latest' } })
    const wire: Array<{ url: string; init?: RequestInit }> = []; const client = new EryaApiClient({ fetchImpl: async (input, init) => { wire.push({ url: String(input), init }); return new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } }) } }); await new HttpOverlayApi(client).putOverlayWorking('ov/space', [{ op: 'UPSERT', item_key: 'WIKI_DOC:entity:nmtc', item: { kind: 'WIKI_DOC', wiki_doc: { entity_id: 'entity:nmtc', base_version: 4, content_markdown: '✓' } } }]); expect(wire[0].url).toContain('/api/v1/overlays/ov%2Fspace/working'); expect(wire[0].init?.method).toBe('PUT'); expect(JSON.parse(String(wire[0].init?.body))).toEqual({ ops: [{ op: 'UPSERT', item_key: 'WIKI_DOC:entity:nmtc', item: { kind: 'WIKI_DOC', wiki_doc: { entity_id: 'entity:nmtc', base_version: 4, content_markdown: '✓' } } }] })
  })
})

describe('S8-02 pixel fidelity', () => {
  it('pixel_exact_stitch_snapshot_tokens_and_translucent_styles', async () => {
    const workspaceSource = readFileSync(resolve(process.cwd(), 'src/components/overlay/OverlayWikiWorkspace.vue'), 'utf8')
    const diffPaneSource = readFileSync(resolve(process.cwd(), 'src/components/overlay/OverlayDiffPane.vue'), 'utf8')
    const workspaceTokens = [
      'grid-template-columns: minmax(0, 1fr) 356px',
      '.insp-col { background: #151e2c; border-left: 1px solid #2f3f57; display: flex; flex-direction: column; min-height: 0; width: 356px; overflow: hidden; }',
      '.tracing-workspace { position: relative; flex: 1; min-height: 0; display: flex; flex-direction: column; overflow: hidden;',
      'background-color: #1B3348',
      'radial-gradient(circle at 50% 42%, rgba(34, 64, 90, 0.92) 0%, rgba(27, 51, 72, 0.85) 68%, #182D40 100%)',
      'background-size: 100% 100%, 96px 96px, 96px 96px, 24px 24px, 24px 24px',
      'border: 1.5px dashed rgba(141, 180, 214, 0.65)',
      '.para-block { position: relative; padding: 10px 14px; background: rgba(25, 48, 68, 0.25); border: 1px solid rgba(130, 180, 220, 0.30); color: #E6EEF8;',
      '.para-block.modified { border-left: 3px solid #DFB564; background: rgba(154, 120, 56, 0.14); border-color: rgba(223, 181, 100, 0.38); }',
      '.para-block.added { border-left: 3px solid #7EC4A7; background: rgba(66, 117, 98, 0.16); border-color: rgba(126, 196, 167, 0.38); }',
      '.del-marker { padding: 6px 12px; background: rgba(158, 62, 66, 0.18); border: 1px dashed #DF7B7E;',
      '.del-ghost-block { padding: 10px 14px; background: rgba(158, 62, 66, 0.18); border: 1px solid rgba(223, 123, 126, 0.50); border-left: 3px solid #DF7B7E; color: #F7D4D6;',
      '.tc-old { background: rgba(158, 62, 66, 0.36); color: #FADCDF; text-decoration: line-through; text-decoration-color: #F08A8D;',
      '.tc-new { background: rgba(66, 117, 98, 0.36); color: #E0F7EE; border-bottom: 1.5px solid #8EE0BE;',
      '.cap-tc-old { border-color: #DF7B7E; color: #FADCDF; background: rgba(138, 48, 52, 0.52); text-decoration: line-through; }',
      '.cap-tc-new { border-color: #8EE0BE; color: #E0F7EE; background: rgba(46, 94, 76, 0.55); border-bottom: 2px solid #8EE0BE; }',
      '.hide-old .tc-old, .hide-old .cap-tc-old { display: none; }',
    ]
    for (const token of workspaceTokens) expect(workspaceSource).toContain(token)
    const diffTokens = [
      '.diff-split { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }',
      '.diff-pane-before { border-top: 2px solid #DF7B7E; }',
      '.diff-pane-after { border-top: 2px solid #8EE0BE; }',
      '.diff-pane { background: rgba(25, 48, 68, 0.32); border: 1px solid rgba(130, 180, 220, 0.32);',
      '.del-ghost-block { padding: 10px 14px; background: rgba(158, 62, 66, 0.18); border: 1px solid rgba(223, 123, 126, 0.50); border-left: 3px solid #DF7B7E; color: #F7D4D6;',
    ]
    for (const token of diffTokens) expect(diffPaneSource).toContain(token)

    const { api } = fakeApi()
    const wrapper = mountWorkspace(api)
    wrappers.push(wrapper)
    await flushPromises()
    expect(wrapper.findAll('.tracing-corner')).toHaveLength(4)
    expect(wrapper.find('.tracing-watermark').text()).toBe('TRACING OVERLAY · ov-098 · v3 · 不影响底图')
    expect(wrapper.find('.para-block').classes()).toContain('modified')
    expect(wrapper.find('.editor-body').classes()).not.toContain('hide-old')
    expect(wrapper.findAll('.tc-old').length).toBeGreaterThan(0)
    expect(wrapper.findAll('.tc-new').length).toBeGreaterThan(0)
    await wrapper.find('.mod-bar .btn').trigger('click')
    expect(wrapper.find('.editor-body').classes()).toContain('hide-old')

    const pane = mount(OverlayDiffPane, {
      props: {
        baselineMarkdown: '据 [[claim:clm:old|旧声明]] 与旧文本。\n\n已删除段',
        currentMarkdown: '据 [[claim:clm:new|新声明]] 与新文本。',
        baselineLabel: '改前 (底图 v4)',
        currentLabel: '改后 (描图 v3)',
        deletedParagraphs: ['已删除段'],
      },
    })
    wrappers.push(pane)
    expect(pane.find('.diff-split').exists()).toBe(true)
    expect(pane.find('.diff-pane-before').text()).toContain('改前 (底图 v4)')
    expect(pane.find('.diff-pane-after').text()).toContain('改后 (描图 v3)')
    expect(pane.findAll('.diff-pane-before .tc-old').length).toBeGreaterThan(0)
    expect(pane.findAll('.diff-pane-after .tc-new').length).toBeGreaterThan(0)
    expect(pane.find('.diff-pane-before [data-raw="[[claim:clm:old|旧声明]]"]').exists()).toBe(true)
    expect(pane.find('.diff-pane-after [data-raw="[[claim:clm:new|新声明]]"]').exists()).toBe(true)
    expect(pane.find('.del-marker').text()).toContain('⊘ 已删除 1 段')
    expect(pane.find('.del-ghost-block').text()).toContain('已删除段')
  })
})
