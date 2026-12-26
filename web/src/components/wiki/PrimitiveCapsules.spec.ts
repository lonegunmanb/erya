import { existsSync, readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { receiveUpdates } from '@codemirror/collab'
import { EditorView } from '@codemirror/view'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, describe, expect, it } from 'vitest'
import type { DraftDelta } from '../../api/draftCollab'
import CodeMirrorDraftEditor from './CodeMirrorDraftEditor.vue'
import { findCodeRegions } from './markdownLivePreview'
import {
  scanPrimitivesInMarkdown,
  type CapsuleFocusPayload,
  type PrimitiveCapsuleRegistry,
} from './primitiveCapsuleWidgets'

const mountedWrappers: VueWrapper[] = []

if (typeof Range !== 'undefined' && typeof Range.prototype.getClientRects !== 'function') {
  Range.prototype.getClientRects = () =>
    ({
      length: 0,
      item: () => null,
      [Symbol.iterator]: function* () {},
    }) as unknown as DOMRectList
}

function mountDraftEditor(props: Record<string, unknown>) {
  const wrapper = mount(CodeMirrorDraftEditor, {
    props: {
      modelValue: '',
      entityId: 'process_def:leasing',
      enableWs: false,
      ...props,
    },
    attachTo: document.body,
  })
  mountedWrappers.push(wrapper)
  return wrapper
}

function getEditorView(wrapper: VueWrapper): EditorView {
  const vm = wrapper.vm as unknown as { getView: () => EditorView | null }
  const view = vm.getView()
  if (!view) {
    throw new Error('EditorView is not mounted')
  }
  return view
}

afterEach(() => {
  while (mountedWrappers.length > 0) {
    mountedWrappers.pop()?.unmount()
  }
})

describe('PrimitiveCapsules happy paths (Slice 070 §3.1)', () => {
  it('renders_markdown_and_all_erya_primitives_as_capsules_by_default', async () => {
    const markdown = [
      '# 租赁合同流程',
      '',
      '包含 **加粗** 与 *斜体* 正文。',
      '- 列表条目',
      '> 引用说明',
      '[[entity:person:alice|爱丽丝]]',
      '[[rel:owns->asset:apt301|名下房产]]',
      '[[claim:credit_ok(self)|信用合格]]',
      '[[obs:obs_001|征信报告]]',
      '[[type_meta:type:Property|物件类型]]',
      '[[prop:owner->type:Person|所有者]]',
      '[[process_meta:process_def:leasing|租赁流程]]',
      '[[process_bind:process_def:leasing@2|租赁绑定]]',
      '[[role:customer->type:Person|租客角色]]',
      '[[state:pending*initial|待签约]]',
      '[[state:signed*terminal|已签约]]',
      '[[transition:sign(pending->signed)@on:type:Contract#match:customer#guard:g_valid|签署合同]]',
    ].join('\n')

    const wrapper = mountDraftEditor({ modelValue: markdown })
    await flushPromises()
    const view = getEditorView(wrapper)

    // Move cursor to end of doc so heading/list/quote lines render in Live Preview mode
    view.dispatch({ selection: { anchor: markdown.length, head: markdown.length } })
    await flushPromises()

    // Underlying doc MUST stay byte-identical to original Markdown
    expect(view.state.doc.toString()).toBe(markdown)

    // Live Preview markdown decorations present
    expect(wrapper.find('.cm-erya-md-h1').exists()).toBe(true)
    expect(wrapper.find('.cm-erya-md-strong').exists()).toBe(true)
    expect(wrapper.find('.cm-erya-md-em').exists()).toBe(true)
    expect(wrapper.find('.cm-erya-md-list-item').exists()).toBe(true)
    expect(wrapper.find('.cm-erya-md-blockquote').exists()).toBe(true)

    // All 11 Erya primitive kinds rendered as capsules
    const expectedKinds = [
      'entity',
      'rel',
      'claim',
      'obs',
      'type_meta',
      'prop',
      'process_meta',
      'process_bind',
      'role',
      'state',
      'transition',
    ]
    for (const kind of expectedKinds) {
      expect(
        wrapper.findAll(`[data-erya-capsule="true"][data-capsule-kind="${kind}"]`).length,
      ).toBeGreaterThanOrEqual(1)
    }

    // State initial & terminal badges
    const initialState = wrapper.find('[data-capsule-kind="state"][data-state-mode="initial"]')
    const terminalState = wrapper.find('[data-capsule-kind="state"][data-state-mode="terminal"]')
    expect(initialState.exists()).toBe(true)
    expect(initialState.text()).toContain('▸')
    expect(terminalState.exists()).toBe(true)
    expect(terminalState.text()).toContain('◎')

    // Process bind version badge
    const bindCapsule = wrapper.find('[data-capsule-kind="process_bind"]')
    expect(bindCapsule.text()).toContain('@v2')

    // Transition compact summary: from -> to · @on · #match · #guard
    const transCapsule = wrapper.find('[data-capsule-kind="transition"]')
    expect(transCapsule.text()).toContain('pending → signed')
    expect(transCapsule.text()).toContain('@on:type:Contract')
    expect(transCapsule.text()).toContain('#match:customer')
    expect(transCapsule.text()).toContain('#guard:g_valid')
  })

  it('supports extensible 12th primitive slot ([[spawn:...]]) via capsuleRegistry', async () => {
    const spawnRegistry: PrimitiveCapsuleRegistry = {
      spawn: {
        kind: 'spawn',
        parse(body, raw, from, to) {
          const pipe = body.indexOf('|')
          const head = pipe >= 0 ? body.slice(0, pipe) : body
          const label = pipe >= 0 ? body.slice(pipe + 1) : head
          return {
            ok: true,
            primitive: {
              kind: 'spawn',
              id: head.split('@')[0] || 'spawn_rule',
              raw,
              from,
              to,
              label,
              redacted: false,
            },
          }
        },
        renderContent(prim, root) {
          const badge = document.createElement('span')
          badge.textContent = `⚡ ${prim.label}`
          root.append(badge)
        },
      },
    }

    const md = '规则：[[spawn:auto_lease@on:type:Viewing#key:cust|自动建单]]'
    const wrapper = mountDraftEditor({ modelValue: md, capsuleRegistry: spawnRegistry })
    await flushPromises()

    const spawnCapsule = wrapper.find('[data-erya-capsule="true"][data-capsule-kind="spawn"]')
    expect(spawnCapsule.exists()).toBe(true)
    expect(spawnCapsule.text()).toContain('⚡ 自动建单')
  })

  it('capsule_click_emits_exact_utf16_focus_and_double_click_expands_raw', async () => {
    const prefix = '前置说明：\n'
    const rawTransition = '[[transition:view(pending->viewed)@on:type:Viewing|带看推进]]'
    const suffix = '\n后续正文'
    const markdown = `${prefix}${rawTransition}${suffix}`
    const expectedFrom = prefix.length
    const expectedTo = prefix.length + rawTransition.length

    const wrapper = mountDraftEditor({ modelValue: markdown })
    await flushPromises()
    const view = getEditorView(wrapper)

    const capsuleEl = wrapper.find('[data-erya-capsule="true"][data-capsule-kind="transition"]')
    expect(capsuleEl.exists()).toBe(true)

    // Single click selects capsule atomically & emits exact UTF-16 capsule-focus
    await capsuleEl.trigger('click')
    await flushPromises()

    const emitted = wrapper.emitted('capsule-focus')
    expect(emitted).toBeTruthy()
    const payload = emitted![0][0] as CapsuleFocusPayload
    expect(payload).toMatchObject({
      kind: 'transition',
      id: 'view',
      span_utf16: [expectedFrom, expectedTo],
      redacted: false,
    })
    expect(view.state.selection.main.from).toBe(expectedFrom)
    expect(view.state.selection.main.to).toBe(expectedTo)

    // Double click expands raw [[transition:...]] source in place
    await capsuleEl.trigger('dblclick')
    await flushPromises()

    expect(wrapper.find('[data-erya-capsule="true"][data-capsule-kind="transition"]').exists()).toBe(
      false,
    )
    expect(wrapper.find('.cm-erya-capsule-expanded').exists()).toBe(true)

    // Edit expanded transition to add #guard:g_new
    const pipePos = view.state.doc.toString().indexOf('|带看推进]]')
    view.dispatch({
      changes: { from: pipePos, to: pipePos, insert: '#guard:g_new' },
      selection: { anchor: pipePos + '#guard:g_new'.length },
    })
    await flushPromises()
    // Still expanded while caret stays inside
    expect(wrapper.find('[data-erya-capsule="true"][data-capsule-kind="transition"]').exists()).toBe(
      false,
    )

    // Move caret outside -> automatically refolds into updated capsule
    view.dispatch({ selection: { anchor: 0, head: 0 } })
    await flushPromises()

    const refolded = wrapper.find('[data-erya-capsule="true"][data-capsule-kind="transition"]')
    expect(refolded.exists()).toBe(true)
    expect(refolded.text()).toContain('#guard:g_new')
  })

  it('remote_agent_patch_updates_capsule_in_place_without_switching_to_raw', async () => {
    const initial = [
      '人类正在此行编辑。',
      '[[transition:view(pending->viewed)@on:type:Viewing|带看推进]]',
    ].join('\n')
    const wrapper = mountDraftEditor({
      modelValue: initial,
      draftId: 'drf_capsule_01',
      draftRev: 1,
    })
    await flushPromises()
    const view = getEditorView(wrapper)
    const vm = wrapper.vm as unknown as {
      applyRemoteDelta: (delta: DraftDelta) => boolean
      undoLocal: () => boolean
      viewMode: string
    }

    // Human types on line 1
    view.dispatch({
      changes: { from: 0, to: 0, insert: '【草稿】' },
      selection: { anchor: 4, head: 4 },
      userEvent: 'input',
    })
    await flushPromises()

    // Remote Agent patches transition on line 2 to add #guard:g1 (UTF-16 offset on rev 1 doc)
    const rev1PipeIdx = initial.indexOf('|带看推进]]')
    const remoteDelta: DraftDelta = {
      draft_id: 'drf_capsule_01',
      rev: 2,
      base_rev: 1,
      changes: [{ from: rev1PipeIdx, to: rev1PipeIdx, insert: '#guard:g1' }],
      editor_principal: 'agent:claude',
      operation_id: 'op_agent_guard_1',
      created_at: '2026-12-26T09:10:00Z',
    }
    expect(vm.applyRemoteDelta(remoteDelta)).toBe(true)
    await flushPromises()

    // Remains in rendered mode (never forced to raw source)
    expect(vm.viewMode).toBe('rendered')
    const updatedCapsule = wrapper.find('[data-erya-capsule="true"][data-capsule-kind="transition"]')
    expect(updatedCapsule.exists()).toBe(true)
    expect(updatedCapsule.text()).toContain('#guard:g1')

    // Human caret and isolated local undo remain intact
    expect(view.state.selection.main.head).toBe(4)
    expect(vm.undoLocal()).toBe(true)
    await flushPromises()
    expect(view.state.doc.toString()).toContain('#guard:g1')
    expect(view.state.doc.toString().startsWith('人类正在此行编辑。')).toBe(true)
  })

  it('one_click_source_rendered_toggle_preserves_state_caret_and_undo', async () => {
    const markdown = '# 标题\n[[state:pending*initial|待开始]]'
    const wrapper = mountDraftEditor({ modelValue: markdown })
    await flushPromises()
    const view = getEditorView(wrapper)
    const vm = wrapper.vm as unknown as { undoLocal: () => boolean }

    // Type a local edit so undo stack is non-empty
    view.dispatch({
      changes: { from: markdown.length, to: markdown.length, insert: '\n补充' },
      selection: { anchor: 2, head: 2 },
      userEvent: 'input',
    })
    await flushPromises()
    expect(wrapper.find('[data-erya-capsule="true"]').exists()).toBe(true)

    // Toggle to source mode via top button
    const toggleBtn = wrapper.find('[data-testid="cm6-view-mode-toggle"]')
    expect(toggleBtn.exists()).toBe(true)
    await toggleBtn.trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-erya-capsule="true"]').exists()).toBe(false)
    expect(wrapper.find('.cm-erya-md-h1').exists()).toBe(false)
    // Caret and undo stack preserved on same EditorState
    expect(view.state.selection.main.head).toBe(2)

    // Toggle back to rendered mode
    await toggleBtn.trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-erya-capsule="true"]').exists()).toBe(true)
    expect(view.state.selection.main.head).toBe(2)

    // Undo still reverts the earlier edit seamlessly
    expect(vm.undoLocal()).toBe(true)
    expect(view.state.doc.toString()).toBe(markdown)
  })
})

describe('PrimitiveCapsules error paths (Slice 070 §3.2)', () => {
  it('primitive_inside_code_fence_never_renders_as_capsule (CE-17 visual alignment)', async () => {
    const markdown = [
      '```markdown',
      '[[transition:fake(pending->signed)@on:type:Contract#guard:example_only|Example]]',
      '[[state:forged*initial|Forged]]',
      '```',
      '',
      '~~~hcl',
      '[[entity:person:fenced|Fenced]]',
      '~~~',
      '',
      '行内代码示例：`[[transition:inline(a->b)@on:type:E|Inline]]` 绝不折叠。',
      '',
      '真实原语：[[entity:person:real|真实实体]]',
    ].join('\n')

    const scan = scanPrimitivesInMarkdown(markdown)
    expect(scan.primitives).toHaveLength(1)
    expect(scan.primitives[0].id).toBe('person:real')
    expect(scan.malformed).toHaveLength(0)

    const regions = findCodeRegions(markdown)
    expect(regions.filter((r) => r.kind === 'fence')).toHaveLength(2)
    expect(regions.filter((r) => r.kind === 'inline')).toHaveLength(1)

    const wrapper = mountDraftEditor({ modelValue: markdown })
    await flushPromises()

    // Only the real entity outside code fences/inline code is rendered as a capsule
    const capsules = wrapper.findAll('[data-erya-capsule="true"]')
    expect(capsules).toHaveLength(1)
    expect(capsules[0].attributes('data-capsule-id')).toBe('person:real')

    // Code fence lines & inline code marks exist
    expect(wrapper.findAll('.cm-erya-md-code-fence-line').length).toBeGreaterThanOrEqual(6)
    expect(wrapper.find('.cm-erya-md-inline-code').exists()).toBe(true)
  })

  it('malformed_or_unclosed_primitive_stays_expanded_with_error_mark', async () => {
    const markdown = [
      '未闭合：[[transition:broken',
      '非法状态：[[state:pending*other|Pending]]',
      '缺少事件：[[transition:sign(pending->signed)#guard:g1|Sign]]',
    ].join('\n')

    const scan = scanPrimitivesInMarkdown(markdown)
    expect(scan.primitives).toHaveLength(0)
    expect(scan.malformed).toHaveLength(3)

    const wrapper = mountDraftEditor({ modelValue: markdown })
    await flushPromises()

    expect(wrapper.findAll('[data-erya-capsule="true"]')).toHaveLength(0)
    const errorMarks = wrapper.findAll('.cm-erya-primitive-error')
    expect(errorMarks.length).toBeGreaterThanOrEqual(3)
    expect(errorMarks[0].attributes('data-erya-error')).toBe('INVALID_WIKI_SYNTAX')
  })
})

describe('PrimitiveCapsules_Adversarial (5-Probe Matrix)', () => {
  // Probe 1: sibling_entrypoints_interleave_toggle_remote_undo_unmount (interleaves toggle, remote delta, undo, unmount)
  // Probe 2: shared_key_space_same_name_collision (identical ID "shared" across role/state/transition)
  // Probe 3: independent_oracle_xss_zero_exec_and_redacted_lock (XSS inert textContent + [REDACTED] unexpandable across click/dblclick/keyboard)
  // Probe 4: context_switch_and_malformed_recovery_purity (draft switch clears expanded/selected state; malformed edit never crashes or folds)
  // Probe 5: zero_bypass_utf16_surrogate_pairs_and_zero_agent_ui (CJK + Emoji surrogate UTF-16 exact offsets + escaped labels + zero Agent UI controls)

  it('Probe 1: interleaves view mode toggles, remote deltas, undo/redo, and unmount cleanly', async () => {
    const initial = '[[state:s1*initial|初始]]\n[[transition:t1(s1->s2)@on:type:Ev|迁移]]'
    const wrapper = mountDraftEditor({
      modelValue: initial,
      draftId: 'drf_p1',
      draftRev: 1,
    })
    await flushPromises()
    const vm = wrapper.vm as unknown as {
      applyRemoteDelta: (delta: DraftDelta) => boolean
      toggleViewMode: () => void
      undoLocal: () => boolean
      redoLocal: () => boolean
      getView: () => EditorView | null
    }
    const view = vm.getView()!

    vm.toggleViewMode()
    view.dispatch({ changes: { from: 0, to: 0, insert: '前缀 ' }, userEvent: 'input' })
    vm.toggleViewMode()
    await flushPromises()
    expect(wrapper.findAll('[data-erya-capsule="true"]').length).toBe(2)

    const pipeIdx = initial.indexOf('|迁移]]')
    vm.applyRemoteDelta({
      draft_id: 'drf_p1',
      rev: 2,
      base_rev: 1,
      changes: [{ from: pipeIdx, to: pipeIdx, insert: '#guard:g_remote' }],
      editor_principal: 'agent:claude',
      operation_id: 'op_p1_remote',
      created_at: '2026-12-26T09:11:00Z',
    })
    await flushPromises()
    expect(wrapper.find('[data-capsule-kind="transition"]').text()).toContain('#guard:g_remote')

    expect(vm.undoLocal()).toBe(true)
    expect(vm.redoLocal()).toBe(true)
    wrapper.unmount()
    expect(vm.getView()).toBeNull()
  })

  it('Probe 2: isolates identical raw IDs ("shared") across role, state, and transition without collision', async () => {
    const markdown = [
      '[[process_meta:process_def:leasing|Leasing]]',
      '[[role:shared->type:Person|角色]]',
      '[[state:shared*initial|开始]]',
      '[[state:end*terminal|结束]]',
      '[[transition:shared(shared->end)@on:type:Contract#match:shared|完成]]',
    ].join('\n')

    const wrapper = mountDraftEditor({ modelValue: markdown })
    await flushPromises()

    const sharedCapsules = wrapper.findAll('[data-erya-capsule="true"][data-capsule-id="shared"]')
    expect(sharedCapsules).toHaveLength(3)
    const kinds = sharedCapsules.map((c) => c.attributes('data-capsule-kind'))
    expect(kinds).toEqual(['role', 'state', 'transition'])

    for (const cap of sharedCapsules) {
      await cap.trigger('click')
    }
    await flushPromises()
    const emitted = (wrapper.emitted('capsule-focus') ?? []).map(
      (args) => args[0] as CapsuleFocusPayload,
    )
    expect(emitted.map((e) => e.kind)).toEqual(['role', 'state', 'transition'])
    // Distinct non-overlapping UTF-16 spans
    expect(emitted[0].span_utf16[1]).toBeLessThan(emitted[1].span_utf16[0])
    expect(emitted[1].span_utf16[1]).toBeLessThan(emitted[2].span_utf16[0])
  })

  it('Probe 3: enforces XSS zero execution and locked [REDACTED] capsule non-expansion', async () => {
    const xssPayload = '<img src=x onerror="window.__eryaXss=1"><script>window.__eryaXss=2</script>'
    const markdown = [
      `[[entity:person:xss|${xssPayload}]]`,
      '[[opaque:anon-1|[无权查看]]]',
      '[[redacted_obs|[受限依据]]]',
      '[[redacted_claim:anon-2|[受限声明]]]',
      '[[role:reviewer->[REDACTED]|Reviewer]]',
      '[[transition:accept(pending->accepted)@on:[REDACTED]#guard:[REDACTED]|Accept]]',
    ].join('\n')

    const wrapper = mountDraftEditor({ modelValue: markdown })
    await flushPromises()
    const view = getEditorView(wrapper)

    // XSS payload must NEVER create user <img> or <script> elements (CM6 uses .cm-widgetBuffer img internally)
    expect(wrapper.find('img:not(.cm-widgetBuffer)').exists()).toBe(false)
    expect(wrapper.find('[data-capsule-id="person:xss"] img').exists()).toBe(false)
    expect(wrapper.find('script').exists()).toBe(false)
    expect((window as unknown as { __eryaXss?: unknown }).__eryaXss).toBeUndefined()
    const xssCapsule = wrapper.find('[data-capsule-id="person:xss"]')
    expect(xssCapsule.exists()).toBe(true)
    expect(xssCapsule.text()).toContain('<img src=x')

    // All 5 redacted capsules must render as locked [REDACTED]
    const redactedCapsules = wrapper.findAll('[data-erya-capsule="true"][data-capsule-redacted="true"]')
    expect(redactedCapsules).toHaveLength(5)

    for (const cap of redactedCapsules) {
      expect(cap.text()).toContain('[REDACTED]')
      expect(cap.text()).not.toContain('anon-1')
      expect(cap.text()).not.toContain('Reviewer')
      expect(cap.attributes('aria-disabled')).toBe('true')

      // Double-click MUST NOT expand locked [REDACTED] capsule
      await cap.trigger('dblclick')
      await flushPromises()
      expect(wrapper.find('.cm-erya-capsule-expanded').exists()).toBe(false)
    }

    // Even programmatic caret placement inside a redacted span MUST NOT expand it
    const opaqueStart = markdown.indexOf('[[opaque:anon-1')
    view.dispatch({ selection: { anchor: opaqueStart + 5, head: opaqueStart + 5 } })
    await flushPromises()
    expect(wrapper.find('.cm-erya-capsule-expanded').exists()).toBe(false)
    expect(wrapper.findAll('[data-capsule-redacted="true"]')).toHaveLength(5)
  })

  it('Probe 4: resets expanded/selected capsule state on draft switch and handles live syntax break/fix', async () => {
    const docA = '[[state:s1*initial|状态A]]'
    const docB = '[[state:s2*terminal|状态B]]'
    const wrapper = mountDraftEditor({
      modelValue: docA,
      entityId: 'process_def:a',
      draftId: 'drf_a',
      draftRev: 1,
    })
    await flushPromises()

    const capA = wrapper.find('[data-capsule-id="s1"]')
    await capA.trigger('dblclick')
    await flushPromises()
    expect(wrapper.find('.cm-erya-capsule-expanded').exists()).toBe(true)

    // Switch draft mid-expansion -> zero leakage of expanded state
    await wrapper.setProps({
      entityId: 'process_def:b',
      draftId: 'drf_b',
      draftRev: 1,
      modelValue: docB,
    })
    await flushPromises()

    expect(wrapper.find('.cm-erya-capsule-expanded').exists()).toBe(false)
    expect(wrapper.find('[data-capsule-id="s2"]').exists()).toBe(true)

    // Break syntax inside docB -> stays expanded with error mark, then fix -> refolds
    const view = getEditorView(wrapper)
    const len = view.state.doc.length
    view.dispatch({ changes: { from: len - 2, to: len, insert: '' } })
    await flushPromises()
    expect(wrapper.findAll('[data-erya-capsule="true"]')).toHaveLength(0)
    expect(wrapper.find('.cm-erya-primitive-error').exists()).toBe(true)

    view.dispatch({
      changes: { from: view.state.doc.length, to: view.state.doc.length, insert: ']]' },
      selection: { anchor: 0, head: 0 },
    })
    await flushPromises()
    expect(wrapper.find('.cm-erya-primitive-error').exists()).toBe(false)
    expect(wrapper.find('[data-capsule-id="s2"]').exists()).toBe(true)
  })

  it('Probe 5: preserves exact UTF-16 surrogate-pair offsets with Emoji+CJK, escaped labels, and zero Agent UI', async () => {
    const prefix = '😀🎉中文前缀 ' // 😀(2) + 🎉(2) + 中文前缀 (5) = 9 UTF-16 code units
    const rawCap = '[[transition:t1(a->b)@on:type:Viewing|内覧 \\| 済み \\]]]'
    const suffix = ' 🚀尾缀'
    const markdown = `${prefix}${rawCap}${suffix}`

    const wrapper = mountDraftEditor({ modelValue: markdown })
    await flushPromises()
    const view = getEditorView(wrapper)

    const cap = wrapper.find('[data-erya-capsule="true"][data-capsule-kind="transition"]')
    expect(cap.exists()).toBe(true)
    expect(cap.text()).toContain('内覧 | 済み ]')

    await cap.trigger('click')
    await flushPromises()

    const emitted = wrapper.emitted('capsule-focus')
    expect(emitted).toBeTruthy()
    const payload = emitted![0][0] as CapsuleFocusPayload
    const [from, to] = payload.span_utf16

    // Exact UTF-16 parity with JS string / CM6 EditorState.doc / @codemirror/collab
    expect(from).toBe(prefix.length)
    expect(to).toBe(prefix.length + rawCap.length)
    expect(view.state.doc.sliceString(from, to)).toBe(rawCap)

    // Stage 7 Red Line: zero Agent chat/prompt/AI trigger controls in DOM
    const html = wrapper.html().toLowerCase()
    expect(html).not.toContain('ask agent')
    expect(html).not.toContain('agent-chat')
    expect(wrapper.findAll('button').every((b) => !/agent|ai|prompt|助手/i.test(b.text()))).toBe(
      true,
    )
  })
})

describe('QC Round 1 Regression Matrix (QC-001..QC-009)', () => {
  it('QC-001: embedded internal/webui/dist/index.html is coherent (either placeholder or all referenced assets exist)', () => {
    const distDir = resolve(__dirname, '../../../../internal/webui/dist')
    const indexHtml = readFileSync(resolve(distDir, 'index.html'), 'utf-8')
    const assetRefs = Array.from(indexHtml.matchAll(/\/assets\/[^"'\s<>]+\.(?:js|css)/g), (m) => m[0])
    if (assetRefs.length === 0) {
      expect(indexHtml).toContain('WebUI 尚未构建')
    } else {
      for (const ref of assetRefs) {
        expect(existsSync(resolve(distDir, ref.replace(/^\//, '')))).toBe(true)
      }
    }
  })

  it('QC-002: respects backend inline block boundaries, primitive-before-backtick precedence, and grammar_corpus.json', async () => {
    // Thematic break & adjacent list items with unmatched backticks on opposite sides
    const thematicDoc = ['unmatched `', '---', '[[entity:person:alice]] `'].join('\n')
    expect(scanPrimitivesInMarkdown(thematicDoc).primitives.map((p) => p.id)).toEqual([
      'person:alice',
    ])

    const listDoc = ['- unmatched `', '- [[entity:person:alice]] `'].join('\n')
    expect(scanPrimitivesInMarkdown(listDoc).primitives.map((p) => p.id)).toEqual(['person:alice'])

    // Entity label containing a single backtick followed by inline-code example containing another entity
    const precedenceDoc =
      '[[entity:person:alice|Alice ` literal]] `[[entity:person:example]]`'
    const scan = scanPrimitivesInMarkdown(precedenceDoc)
    expect(scan.primitives.map((p) => p.id)).toEqual(['person:alice'])
    expect(scan.malformed).toHaveLength(0)

    const wrapper = mountDraftEditor({ modelValue: precedenceDoc })
    await flushPromises()
    const capsules = wrapper.findAll('[data-erya-capsule="true"]')
    expect(capsules).toHaveLength(1)
    expect(capsules[0].attributes('data-capsule-id')).toBe('person:alice')
    expect(wrapper.find('.cm-erya-md-inline-code').exists()).toBe(true)
    expect(wrapper.find('.cm-erya-primitive-error').exists()).toBe(false)

    // Backend golden grammar corpus parity (fences & inline blocks)
    const corpusPath = resolve(__dirname, '../../../../internal/collab/testdata/grammar_corpus.json')
    const corpus = JSON.parse(readFileSync(corpusPath, 'utf-8')) as {
      commonmark: Array<{ name: string; markdown: string; primitives: Array<{ raw: string }> }>
    }
    const failures = corpus.commonmark.filter(
      (row) =>
        JSON.stringify(scanPrimitivesInMarkdown(row.markdown).primitives.map((p) => p.raw)) !==
        JSON.stringify(row.primitives.map((p) => p.raw)),
    )
    expect(failures.map((f) => f.name)).toEqual([])
  })

  it('QC-003: keeps malformed relation/claim/process_bind raw with error mark and canonicalizes @02 to @v2', async () => {
    const invalidCases = [
      '[[rel:owns->asset:a@obs:]]',
      '[[rel:owns->asset:a@obs:o#clm:c]]',
      '[[claim:p(self, )]]',
      '[[claim:p(self, 500)]]',
      '[[claim:p(self)#clm:]]',
      '[[process_bind:process_def:p@18446744073709551616]]',
    ]

    for (const raw of invalidCases) {
      const wrapper = mountDraftEditor({ modelValue: raw })
      await flushPromises()
      expect(wrapper.findAll('[data-erya-capsule="true"]')).toHaveLength(0)
      expect(wrapper.find('.cm-erya-primitive-error').exists()).toBe(true)
      wrapper.unmount()
    }

    const paddedBind = '[[process_bind:process_def:p@02]]'
    const wrapper = mountDraftEditor({ modelValue: paddedBind })
    await flushPromises()
    const cap = wrapper.find('[data-erya-capsule="true"][data-capsule-kind="process_bind"]')
    expect(cap.exists()).toBe(true)
    expect(cap.text()).toContain('@v2')
  })

  it('QC-004: locks structural redactions with complete UTF-16 spans and keeps quoted "[REDACTED]" claim editable', async () => {
    const redactedCases = [
      '[[rel:owns->opaque:anon-1|Property]]',
      '[[rel:owns->asset:a@obs:redacted|Property]]',
      '[[claim:p(self)@obs:redacted|Claim]]',
      '[[opaque:anon-1|[无权查看]]]',
      '[[redacted_obs|[受限依据]]]',
      '[[redacted_claim:anon-2|[受限声明]]]',
    ]

    for (const raw of redactedCases) {
      const scan = scanPrimitivesInMarkdown(raw)
      expect(scan.primitives).toHaveLength(1)
      expect(scan.primitives[0].redacted).toBe(true)
      expect(scan.primitives[0].from).toBe(0)
      expect(scan.primitives[0].to).toBe(raw.length)

      const wrapper = mountDraftEditor({ modelValue: raw })
      await flushPromises()
      const view = getEditorView(wrapper)
      const cap = wrapper.find('[data-erya-capsule="true"][data-capsule-redacted="true"]')
      expect(cap.exists()).toBe(true)
      expect(cap.text()).toContain('[REDACTED]')
      // No stray trailing bracket left outside the capsule
      expect(view.dom.textContent).not.toContain(']]')
      expect(view.dom.textContent?.trim()).toBe('⬡⊘[REDACTED]')

      await cap.trigger('dblclick')
      await flushPromises()
      expect(wrapper.find('.cm-erya-capsule-expanded').exists()).toBe(false)

      // Keyboard ArrowRight from pos 0 must not expand locked capsule
      view.dispatch({ selection: { anchor: 0 } })
      view.contentDOM.dispatchEvent(
        new KeyboardEvent('keydown', { key: 'ArrowRight', code: 'ArrowRight', bubbles: true, cancelable: true }),
      )
      await flushPromises()
      expect(wrapper.find('.cm-erya-capsule-expanded').exists()).toBe(false)
      wrapper.unmount()
    }

    // Valid quoted claim scalar "[REDACTED]" remains editable
    const literalClaim = '[[claim:status(self,"[REDACTED]")|Literal status]]'
    const wrapper = mountDraftEditor({ modelValue: literalClaim })
    await flushPromises()
    const cap = wrapper.find('[data-erya-capsule="true"][data-capsule-kind="claim"]')
    expect(cap.exists()).toBe(true)
    expect(cap.attributes('data-capsule-redacted')).toBe('false')
    await cap.trigger('dblclick')
    await flushPromises()
    expect(wrapper.find('.cm-erya-capsule-expanded').exists()).toBe(true)
  })

  it('QC-005: reuses live capsule DOM node across click selection and remote receiveUpdates in place', async () => {
    const sample = '[[transition:t(a->b)@on:type:E|Go]]'
    const wrapper = mountDraftEditor({
      modelValue: sample,
      draftId: 'drf_dom_reuse',
      draftRev: 1,
    })
    await flushPromises()
    const view = getEditorView(wrapper)

    // 1. Click preserves the connected DOM node so a native dblclick sequence on the same node expands
    const initialNode = view.dom.querySelector('[data-erya-capsule="true"]') as HTMLElement
    expect(initialNode).toBeTruthy()
    initialNode.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }))
    await flushPromises()
    expect(initialNode.isConnected).toBe(true)
    expect(view.dom.querySelector('[data-erya-capsule="true"]')).toBe(initialNode)

    initialNode.dispatchEvent(new MouseEvent('dblclick', { bubbles: true, cancelable: true }))
    await flushPromises()
    expect(view.dom.querySelector('.cm-erya-capsule-expanded')).toBeTruthy()

    // Collapse back by moving caret to boundary
    view.dispatch({ selection: { anchor: 0 } })
    await flushPromises()

    // 2. Remote receiveUpdates inserting #guard:g1 updates the same connected DOM node in place
    const foldedNode = view.dom.querySelector('[data-erya-capsule="true"]') as HTMLElement
    expect(foldedNode).toBeTruthy()
    view.dispatch(
      receiveUpdates(view.state, [
        {
          clientID: 'agent:claude',
          changes: view.state.changes({ from: sample.indexOf('|'), insert: '#guard:g1' }),
        },
      ]),
    )
    await flushPromises()

    expect(foldedNode.isConnected).toBe(true)
    expect(view.dom.querySelector('[data-erya-capsule="true"]')).toBe(foldedNode)
    expect(foldedNode.textContent).toContain('#guard:g1')

    // Fresh click on the reused DOM node reports updated UTF-16 offsets
    foldedNode.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }))
    await flushPromises()
    const emitted = wrapper.emitted('capsule-focus') ?? []
    const lastFocus = emitted[emitted.length - 1][0] as CapsuleFocusPayload
    expect(lastFocus.span_utf16).toEqual([0, sample.length + '#guard:g1'.length])
  })

  it('QC-006: enters folded capsules via native ArrowRight/ArrowLeft, refolds at EOF boundary, and keeps locked capsules atomic', async () => {
    const sample = '[[transition:t(a->b)@on:type:E|Go]]'

    // ArrowRight from immediately before a folded capsule
    const w1 = mountDraftEditor({ modelValue: `X ${sample}` })
    await flushPromises()
    const v1 = getEditorView(w1)
    v1.dispatch({ selection: { anchor: 2 } })
    v1.contentDOM.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'ArrowRight', code: 'ArrowRight', bubbles: true, cancelable: true }),
    )
    await flushPromises()
    expect(v1.dom.querySelector('.cm-erya-capsule-expanded')).toBeTruthy()
    expect(v1.state.selection.main.head).toBeGreaterThan(2)
    expect(v1.state.selection.main.head).toBeLessThan(2 + sample.length)

    // ArrowLeft from immediately after a folded capsule
    const w2 = mountDraftEditor({ modelValue: `${sample} Y` })
    await flushPromises()
    const v2 = getEditorView(w2)
    v2.dispatch({ selection: { anchor: sample.length } })
    v2.contentDOM.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'ArrowLeft', code: 'ArrowLeft', bubbles: true, cancelable: true }),
    )
    await flushPromises()
    expect(v2.dom.querySelector('.cm-erya-capsule-expanded')).toBeTruthy()
    expect(v2.state.selection.main.head).toBeGreaterThan(0)
    expect(v2.state.selection.main.head).toBeLessThan(sample.length)

    // ArrowRight after clicking to select a folded capsule, then ArrowRight at last interior pos at EOF refolds
    const w3 = mountDraftEditor({ modelValue: sample })
    await flushPromises()
    const v3 = getEditorView(w3)
    const cap3 = v3.dom.querySelector('[data-erya-capsule="true"]') as HTMLElement
    cap3.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }))
    v3.contentDOM.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'ArrowRight', code: 'ArrowRight', bubbles: true, cancelable: true }),
    )
    await flushPromises()
    expect(v3.dom.querySelector('.cm-erya-capsule-expanded')).toBeTruthy()

    v3.dispatch({ selection: { anchor: sample.length - 1 } })
    v3.contentDOM.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'ArrowRight', code: 'ArrowRight', bubbles: true, cancelable: true }),
    )
    await flushPromises()
    expect(v3.state.selection.main.head).toBe(sample.length)
    expect(v3.dom.querySelector('[data-erya-capsule="true"]')).toBeTruthy()
  })

  it('QC-007: renders _italic_ and __bold__ with hidden markers on inactive lines and reveals emphasis markers on active line', async () => {
    const doc = ['# Title', '', '_italic_ and __bold__', '', '*active* text', '', 'end'].join('\n')
    const wrapper = mountDraftEditor({ modelValue: doc })
    await flushPromises()
    const view = getEditorView(wrapper)

    // Caret in trailing text of "*active* text"
    view.dispatch({ selection: { anchor: doc.indexOf(' text') + 2 } })
    await flushPromises()
    expect(view.dom.querySelectorAll('.cm-erya-md-em').length).toBe(2)
    expect(view.dom.querySelectorAll('.cm-erya-md-strong').length).toBe(1)
    expect(view.dom.querySelectorAll('.cm-erya-md-syntax-marker').length).toBe(2)

    // Move caret to "end" line -> stars hide again
    view.dispatch({ selection: { anchor: doc.length } })
    await flushPromises()
    expect(view.dom.querySelectorAll('.cm-erya-md-syntax-marker').length).toBe(0)
    expect(view.dom.querySelectorAll('.cm-erya-md-em').length).toBe(2)
    expect(view.dom.querySelectorAll('.cm-erya-md-strong').length).toBe(1)
  })

  it('QC-008: preserves editor focus, caret, and history across pointer view-mode toggle', async () => {
    const wrapper = mountDraftEditor({
      modelValue: 'plain text',
      entityId: 'person:alice',
    })
    await flushPromises()
    const view = getEditorView(wrapper)
    view.focus()
    view.dispatch({ selection: { anchor: 4 } })

    const toggle = wrapper.get('[data-testid="cm6-view-mode-toggle"]').element as HTMLButtonElement
    const accepted = toggle.dispatchEvent(
      new MouseEvent('mousedown', { bubbles: true, cancelable: true, button: 0 }),
    )
    if (accepted) {
      toggle.focus()
    }
    toggle.click()
    await flushPromises()

    expect(view.state.selection.main.head).toBe(4)
    expect(view.hasFocus).toBe(true)
  })

  it('QC-009: ignores inherited Object.prototype properties on custom capsule registry', () => {
    const registry: PrimitiveCapsuleRegistry = {
      spawn: {
        kind: 'spawn',
        parse(body, raw, from, to) {
          return {
            ok: true,
            primitive: { kind: 'spawn', id: body, raw, from, to, label: body, redacted: false },
          }
        },
        renderContent(prim, root) {
          root.textContent = prim.label
        },
      },
    }
    const scan = scanPrimitivesInMarkdown('[[constructor:example]] [[spawn:rule1]]', registry)
    expect(scan.malformed).toHaveLength(1)
    expect(scan.malformed[0].raw).toBe('[[constructor:example]]')
    expect(scan.primitives).toHaveLength(1)
    expect(scan.primitives[0].kind).toBe('spawn')
  })
})

describe('Built-in 12th [[spawn:...]] capsule (Slice 076 §1.4)', () => {
  it('renders built-in [[spawn:...]] capsule with @on, #key, #guard, #init and supports click focus + dblclick expand', async () => {
    const prefix = '自动建单规则：\n'
    const rawSpawn =
      '[[spawn:leasing_from_viewing@on:type:property_viewing#key:customer,property#guard:eligible_leasing_start#init:pending_viewing|带看触发签约跟进]]'
    const markdown = `${prefix}${rawSpawn}\n后续正文`

    const wrapper = mountDraftEditor({ modelValue: markdown })
    await flushPromises()
    const view = getEditorView(wrapper)

    const cap = wrapper.find('[data-erya-capsule="true"][data-capsule-kind="spawn"]')
    expect(cap.exists()).toBe(true)
    expect(cap.attributes('data-capsule-id')).toBe('leasing_from_viewing')
    expect(cap.text()).toContain('⚡')
    expect(cap.text()).toContain('@on:type:property_viewing')
    expect(cap.text()).toContain('#key:customer,property')
    expect(cap.text()).toContain('#guard:eligible_leasing_start')
    expect(cap.text()).toContain('#init:pending_viewing')
    expect(cap.text()).toContain('带看触发签约跟进')

    // Single click emits exact UTF-16 capsule-focus
    await cap.trigger('click')
    await flushPromises()
    const emitted = wrapper.emitted('capsule-focus')
    expect(emitted).toBeTruthy()
    const payload = emitted![0][0] as CapsuleFocusPayload
    expect(payload).toMatchObject({
      kind: 'spawn',
      id: 'leasing_from_viewing',
      span_utf16: [prefix.length, prefix.length + rawSpawn.length],
      redacted: false,
    })

    // Double click expands raw source in place and refolds when caret exits
    await cap.trigger('dblclick')
    await flushPromises()
    expect(wrapper.find('[data-erya-capsule="true"][data-capsule-kind="spawn"]').exists()).toBe(
      false,
    )
    expect(wrapper.find('.cm-erya-capsule-expanded').exists()).toBe(true)

    view.dispatch({ selection: { anchor: 0, head: 0 } })
    await flushPromises()
    expect(wrapper.find('[data-erya-capsule="true"][data-capsule-kind="spawn"]').exists()).toBe(true)
  })

  it('exempts [[spawn:...]] inside fenced code blocks and inline code, and marks malformed spawn syntax', async () => {
    const markdown = [
      '```markdown',
      '[[spawn:fenced@on:type:Viewing#key:customer|Fenced]]',
      '```',
      '行内：`[[spawn:inline@on:type:Viewing#key:customer|Inline]]`',
      '缺键：[[spawn:missing_key@on:type:Viewing|No Key]]',
      '空键段：[[spawn:trailing_comma@on:type:Viewing#key:customer,|Trailing Comma]]',
      '重复键：[[spawn:dup_key@on:type:Viewing#key:customer,customer|Dup Key]]',
      '缺少事件：[[spawn:no_on#key:customer|No On]]',
      '合法：[[spawn:valid_rule@on:type:Viewing#key:customer|Valid]]',
    ].join('\n')

    const scan = scanPrimitivesInMarkdown(markdown)
    expect(scan.primitives).toHaveLength(1)
    expect(scan.primitives[0].kind).toBe('spawn')
    expect(scan.primitives[0].id).toBe('valid_rule')
    expect(scan.malformed).toHaveLength(4)

    const wrapper = mountDraftEditor({ modelValue: markdown })
    await flushPromises()
    const capsules = wrapper.findAll('[data-erya-capsule="true"][data-capsule-kind="spawn"]')
    expect(capsules).toHaveLength(1)
    expect(capsules[0].attributes('data-capsule-id')).toBe('valid_rule')
    expect(wrapper.findAll('.cm-erya-primitive-error').length).toBeGreaterThanOrEqual(4)
  })

  it('locks [REDACTED] spawn capsules and keeps XSS labels inert', async () => {
    const xss = '<img src=x onerror="window.__spawnXss=1"><script>window.__spawnXss=2</script>'
    const markdown = [
      `[[spawn:xss_rule@on:type:Viewing#key:customer|${xss}]]`,
      '[[spawn:secret_rule@on:[REDACTED]#key:customer#guard:[REDACTED]|Secret]]',
      '[[spawn:opaque_rule@on:opaque:ev-1#key:customer|Opaque]]',
    ].join('\n')

    const wrapper = mountDraftEditor({ modelValue: markdown })
    await flushPromises()

    expect(wrapper.find('img:not(.cm-widgetBuffer)').exists()).toBe(false)
    expect(wrapper.find('script').exists()).toBe(false)
    expect((window as unknown as { __spawnXss?: unknown }).__spawnXss).toBeUndefined()

    const redacted = wrapper.findAll('[data-capsule-kind="spawn"][data-capsule-redacted="true"]')
    expect(redacted).toHaveLength(2)
    for (const cap of redacted) {
      expect(cap.text()).toContain('[REDACTED]')
      expect(cap.text()).not.toContain('secret_rule')
      expect(cap.text()).not.toContain('opaque:ev-1')
      await cap.trigger('dblclick')
      await flushPromises()
      expect(wrapper.find('.cm-erya-capsule-expanded').exists()).toBe(false)
    }
  })
})
