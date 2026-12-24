import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../../api/client'
import { resetSessionState } from '../../api/session'
import type { PackageImport, WikiObservation } from '../../api/wiki'
import { resetTelemetryState } from '../../stores/telemetry'
import InsertObjectPopover from './InsertObjectPopover.vue'
import {
  ENTITY_ID,
  FakeWikiApi,
  QIMING_HIT,
  SPACE_PATH,
  baseWiki,
  cleanupMounted,
  makeComment,
  mountEditor,
  ontologyResponse,
  pressTab,
  trackMounted,
  typeIntoEditor,
} from './editorTestHarness'
import { detectAtTrigger, detectRemovedAnchors, localDraftKey } from './editor'

beforeEach(() => {
  resetSessionState()
  resetTelemetryState()
  localStorage.clear()
})

afterEach(() => {
  cleanupMounted()
  resetTelemetryState()
  localStorage.clear()
  vi.restoreAllMocks()
})

function textareaValue(wrapper: ReturnType<typeof mountEditor>): string {
  return (wrapper.get('[data-testid="wiki-editor-textarea"]').element as HTMLTextAreaElement)
    .value
}

function mountPopover(
  api: FakeWikiApi,
  props: Partial<{
    keyword: string
    spacePath: string
    imports: PackageImport[]
    existingObservations: Record<string, WikiObservation>
  }> = {},
) {
  return trackMounted(
    mount(InsertObjectPopover, {
      props: {
        api,
        keyword: '启明',
        spacePath: SPACE_PATH,
        ...props,
      },
      attachTo: document.body,
    }),
  )
}

describe('WikiEditorPane adversarial gates', () => {
  it('contains no redundant insert buttons and opens the popover from the toolbar button', async () => {
    const api = new FakeWikiApi({ search: async () => ({ hits: [QIMING_HIT] }) })
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()

    const buttonTexts = wrapper.findAll('button').map((button) => button.text())
    expect(buttonTexts.some((text) => text.includes('插入新段'))).toBe(false)
    expect(
      buttonTexts.some(
        (text) => text.includes('插入/修改关系') || text === '+ ◇ 插入关系',
      ),
    ).toBe(false)
    expect(wrapper.get('[data-testid="insert-object-button"]').text()).toContain('+ ⬡ 插入对象')

    await wrapper.get('[data-testid="insert-object-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(true)
    expect(api.calls.search).toHaveLength(0)

    await wrapper.get('[data-testid="object-search-submit"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="object-search-error"]').text()).toContain(
      '请输入要检索的对象关键词',
    )
  })

  it('restricts relation predicate dictionary strictly to current space plus explicit imports', async () => {
    const api = new FakeWikiApi({
      search: async () => ({ hits: [QIMING_HIT] }),
      getCatalog: async () => ({
        catalog: {
          spaces: {
            [SPACE_PATH]: {
              path: SPACE_PATH,
              package_visibility: 'INTERNAL',
              default_object_visibility: 'INTERNAL',
              imports: [{ space_path: '/org/imported', mode: 'EXPLICIT' }],
            },
            '/org/imported': {
              path: '/org/imported',
              package_visibility: 'PUBLIC',
              default_object_visibility: 'PUBLIC',
              imports: [],
            },
          },
        },
      }),
      querySpace: async (req) => {
        if (req.space_path === SPACE_PATH) {
          return ontologyResponse(SPACE_PATH, [
            { name: 'partners' },
            { name: 'deprecatedRel', lifecycle: 'DEPRECATED' },
            { name: 'notPredicate', kind: 'ENTITY' },
          ])
        }
        if (req.space_path === '/org/imported') {
          return ontologyResponse('/org/imported', [
            { name: 'importedRel', visibility: 'PUBLIC' },
          ])
        }
        return ontologyResponse(req.space_path, [{ name: 'neighborRel' }])
      },
    })
    const wrapper = mountPopover(api, {
      imports: [{ space_path: '/org/imported', mode: 'EXPLICIT' }],
    })
    await flushPromises()
    await wrapper.get('[data-testid="object-result-ent:qiming"]').trigger('click')
    await wrapper.get('[data-testid="mode-relation"]').trigger('click')
    await flushPromises()

    expect(api.calls.querySpace.map((call) => call.space_path)).toEqual([
      SPACE_PATH,
      '/org/imported',
    ])
    const values = wrapper
      .get('[data-testid="relation-predicate-select"]')
      .findAll('option')
      .map((option) => (option.element as HTMLOptionElement).value)
    expect(values).toContain('partners')
    expect(values).toContain('importedRel')
    expect(values).not.toContain('neighborRel')
    expect(values).not.toContain('deprecatedRel')
    expect(values).not.toContain('notPredicate')
    expect(api.mutationCount()).toBe(0)
  })

  it('falls back to catalog imports when imports prop is omitted and skips inaccessible packages', async () => {
    const api = new FakeWikiApi({
      search: async () => ({ hits: [QIMING_HIT] }),
      getCatalog: async () => ({
        catalog: {
          spaces: {
            [SPACE_PATH]: {
              path: SPACE_PATH,
              package_visibility: 'INTERNAL',
              default_object_visibility: 'INTERNAL',
              imports: [{ space_path: '/org/imported' }, { space_path: '/org/secret' }],
            },
            '/org/imported': {
              path: '/org/imported',
              package_visibility: 'PUBLIC',
              default_object_visibility: 'PUBLIC',
              imports: [],
            },
            '/org/secret': {
              path: '/org/secret',
              package_visibility: 'INTERNAL',
              imports: [],
            },
            '/org/neighbor': { path: '/org/neighbor', imports: [] },
          },
        },
      }),
      querySpace: async (req) => {
        if (req.space_path === '/org/secret') {
          throw new ApiError(403, 'FORBIDDEN', 'no access')
        }
        if (req.space_path === SPACE_PATH) {
          return ontologyResponse(SPACE_PATH, [{ name: 'partners' }])
        }
        if (req.space_path === '/org/imported') {
          return ontologyResponse('/org/imported', [
            { name: 'importedRel', visibility: 'PUBLIC' },
          ])
        }
        return ontologyResponse(req.space_path, [{ name: 'neighborRel' }])
      },
    })
    const wrapper = mountPopover(api)
    await flushPromises()
    await wrapper.get('[data-testid="object-result-ent:qiming"]').trigger('click')
    await wrapper.get('[data-testid="mode-relation"]').trigger('click')
    await flushPromises()

    expect(api.calls.getCatalog).toBe(1)
    expect(api.calls.querySpace.map((call) => call.space_path)).toEqual([
      SPACE_PATH,
      '/org/imported',
      '/org/secret',
    ])
    const values = wrapper
      .get('[data-testid="relation-predicate-select"]')
      .findAll('option')
      .map((option) => (option.element as HTMLOptionElement).value)
    expect(values).toContain('partners')
    expect(values).toContain('importedRel')
    expect(values).not.toContain('neighborRel')
  })

  it('never executes scripts from comments or Markdown preview', async () => {
    const xssBody =
      '<img src=x onerror="window.__eryaXss = 1"><script>window.__eryaXss = 2</script>'
    const xssMarkdown = [
      '# 标题',
      '',
      '<script>window.__eryaXss = 3</script>',
      '',
      '<img src=x onerror="window.__eryaXss = 4">',
      '',
      '[危险链接](javascript:window.__eryaXss=5)',
    ].join('\n')
    const api = new FakeWikiApi()
    const wrapper = mountEditor(api, {
      wiki: baseWiki({ content_markdown: xssMarkdown }),
      comments: [makeComment({ comment_id: 'x1', body: xssBody, anchor_ref: 'para:1' })],
    })
    await flushPromises()

    const thread = wrapper.get('[data-testid="inline-comment-thread"]')
    expect(thread.text()).toContain(xssBody)
    expect(thread.element.querySelector('script')).toBeNull()
    expect(thread.element.querySelector('img')).toBeNull()

    await wrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    const preview = wrapper.get('[data-testid="editor-preview-view"]')
    expect(preview.element.querySelector('script')).toBeNull()
    expect(preview.element.querySelector('img')).toBeNull()
    for (const link of Array.from(preview.element.querySelectorAll('a'))) {
      expect(link.getAttribute('href') ?? '').not.toMatch(/^\s*javascript:/i)
    }
    expect((window as unknown as Record<string, unknown>).__eryaXss).toBeUndefined()
  })

  it('locks full-text save when has_redacted_content is true and guides to inline comments', async () => {
    const api = new FakeWikiApi({ search: async () => ({ hits: [QIMING_HIT] }) })
    const wrapper = mountEditor(api, {
      wiki: baseWiki({ has_redacted_content: true }),
      canGovern: true,
      proposalId: 'prop-1',
    })
    await flushPromises()

    const lock = wrapper.get('[data-testid="partial-visibility-lock"]')
    expect(lock.text()).toContain('本页包含你无权查看的受限内容')
    expect(lock.text()).toContain('请在右侧发表批注建议')
    expect(
      (wrapper.get('[data-testid="submit-wiki-button"]').element as HTMLButtonElement).disabled,
    ).toBe(true)
    expect(
      (wrapper.get('[data-testid="save-draft-button"]').element as HTMLButtonElement).disabled,
    ).toBe(true)
    expect(
      (wrapper.get('[data-testid="insert-object-button"]').element as HTMLButtonElement).disabled,
    ).toBe(true)
    expect(
      (wrapper.get('[data-testid="summary-input"]').element as HTMLInputElement).disabled,
    ).toBe(true)
    expect(
      (wrapper.get('[data-testid="wiki-editor-textarea"]').element as HTMLTextAreaElement)
        .disabled,
    ).toBe(true)
    expect(wrapper.find('[data-testid="comment-open-composer"]').exists()).toBe(true)

    await wrapper.get('[data-testid="wiki-editor-textarea"]').trigger('keydown', { key: 'Tab' })
    await flushPromises()
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(false)
    expect(api.calls.search).toHaveLength(0)

    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putWiki).toHaveLength(0)
    expect(api.calls.putDraft).toHaveLength(0)
  })

  it('server 403 PARTIAL_VISIBILITY_EDIT_FORBIDDEN locks editor and rescues draft', async () => {
    const edited = `${baseWiki().content_markdown}\n\n尝试保存。`
    const api = new FakeWikiApi({
      putWiki: async () => {
        throw new ApiError(403, 'PARTIAL_VISIBILITY_EDIT_FORBIDDEN', '部分可见')
      },
    })
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()

    await typeIntoEditor(wrapper, edited)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="partial-visibility-lock"]').exists()).toBe(true)
    expect(api.calls.putDraft).toHaveLength(1)
    expect(api.calls.putDraft[0].contentMarkdown).toBe(edited)
    expect(wrapper.get('[data-testid="draft-rescue-notice"]').text()).toContain('个人草稿已保存')
    expect(textareaValue(wrapper)).toBe(edited)
    expect(
      (wrapper.get('[data-testid="wiki-editor-textarea"]').element as HTMLTextAreaElement)
        .disabled,
    ).toBe(true)
  })

  it('opens retract confirmation when bound anchors are removed and sends no retract_links when unchecked', async () => {
    const api = new FakeWikiApi()
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()

    const stripped = '# 启明计划\n\n已移除全部绑定锚点。'
    await typeIntoEditor(wrapper, stripped)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    const dialog = wrapper.get('[data-testid="retract-confirm-dialog"]')
    expect(dialog.text()).toContain('clm-1')
    expect(dialog.text()).toContain('lnk-1')
    expect(wrapper.find('[data-testid="removed-claim-item"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="removed-link-item"]').exists()).toBe(true)
    const checkbox = wrapper.get('[data-testid="retract-checkbox"]')
      .element as HTMLInputElement
    expect(checkbox.checked).toBe(false)
    expect(wrapper.find('[data-testid="retract-reason-input"]').exists()).toBe(false)
    expect(api.calls.putWiki).toHaveLength(0)

    await wrapper.get('[data-testid="retract-confirm-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="retract-confirm-dialog"]').exists()).toBe(false)
    expect(api.calls.putWiki).toHaveLength(1)
    expect(api.calls.putWiki[0].req.content_markdown).toBe(stripped)
    expect(api.calls.putWiki[0].req.retract_links).toBeUndefined()
  })

  it('requires a reason when retracting and submits retract_links atomically', async () => {
    const api = new FakeWikiApi()
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()

    await typeIntoEditor(wrapper, '# 启明计划\n\n已移除全部绑定锚点。')
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="retract-checkbox"]').setValue(true)
    expect(wrapper.find('[data-testid="retract-reason-input"]').exists()).toBe(true)

    await wrapper.get('[data-testid="retract-confirm-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="retract-error"]').text()).toContain('必须填写撤回原因')
    expect(wrapper.find('[data-testid="retract-confirm-dialog"]').exists()).toBe(true)
    expect(api.calls.putWiki).toHaveLength(0)

    await wrapper.get('[data-testid="retract-reason-input"]').setValue('内容已过时')
    await wrapper.get('[data-testid="retract-confirm-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putWiki).toHaveLength(1)
    expect(api.calls.putWiki[0].req.retract_links).toEqual([
      { kind: 'claim', claim_id: 'clm-1', reason: '内容已过时' },
      { kind: 'peer_link', link_id: 'lnk-1', reason: '内容已过时' },
    ])
  })

  it('cancel retract dialog keeps edits and sends nothing', async () => {
    const api = new FakeWikiApi()
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()

    const stripped = '# 启明计划\n\n已移除全部绑定锚点。'
    await typeIntoEditor(wrapper, stripped)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="retract-cancel-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="retract-confirm-dialog"]').exists()).toBe(false)
    expect(api.calls.putWiki).toHaveLength(0)
    expect(textareaValue(wrapper)).toBe(stripped)
  })

  it('lists only anchors actually removed from the full text', async () => {
    const api = new FakeWikiApi()
    const content = baseWiki().content_markdown
    const onlyClaimRemoved = content.replace('#clm:clm-1@obs:o-doc', '')
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()

    await typeIntoEditor(wrapper, onlyClaimRemoved)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="removed-claim-item"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="removed-link-item"]').exists()).toBe(false)
  })

  it('detects only fully removed anchors when duplicate anchors remain', async () => {
    const content = baseWiki().content_markdown
    const withDup = `${content}\n\n再次引用 [[claim:funded(self, org:lab)#clm:clm-1@obs:o-doc|再次接受资助]]。`
    expect(
      detectRemovedAnchors(withDup, withDup.replace('#clm:clm-1', '#clm:removed-once')),
    ).toEqual({ claims: [], links: [] })
    expect(detectRemovedAnchors(withDup, '# 启明计划')).toEqual({
      claims: ['clm-1'],
      links: ['lnk-1'],
    })

    const api = new FakeWikiApi()
    const wrapper = mountEditor(api, {
      wiki: baseWiki({ content_markdown: withDup }),
      canGovern: true,
    })
    await flushPromises()
    await typeIntoEditor(wrapper, withDup.replace('#clm:clm-1', '#clm:removed-once'))
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="retract-confirm-dialog"]').exists()).toBe(false)
    expect(api.calls.putWiki).toHaveLength(1)
  })

  it('Esc cancels popover while preserving the typed @keyword', async () => {
    const api = new FakeWikiApi({ search: async () => ({ hits: [QIMING_HIT] }) })
    const wrapper = mountEditor(api)
    await flushPromises()

    await typeIntoEditor(wrapper, '@启明')
    await pressTab(wrapper)
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(true)
    await wrapper.get('[data-testid="wiki-editor-textarea"]').trigger('keydown', { key: 'Escape' })
    await flushPromises()
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(false)
    expect(textareaValue(wrapper)).toBe('@启明')

    await pressTab(wrapper)
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(true)
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(false)
    expect(textareaValue(wrapper)).toBe('@启明')

    await pressTab(wrapper)
    await wrapper.get('[data-testid="popover-close"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(false)
    expect(textareaValue(wrapper)).toBe('@启明')
  })

  it('never triggers on email addresses and handles @ trigger boundaries', async () => {
    expect(detectAtTrigger('', 0)).toBeNull()
    expect(detectAtTrigger('alice@corp.com', 14)).toBeNull()
    expect(detectAtTrigger('a.b+c@sub.domain.co', 19)).toBeNull()
    expect(detectAtTrigger('foo@bar', 7)).toBeNull()
    expect(detectAtTrigger('@', 1)).toEqual({ start: 0, end: 1, keyword: '' })
    expect(detectAtTrigger(' @启明', 4)).toEqual({ start: 1, end: 4, keyword: '启明' })
    expect(detectAtTrigger('@a@b', 4)).toBeNull()
    expect(detectAtTrigger('[entity:x] @kw', 14)).toEqual({
      start: 11,
      end: 14,
      keyword: 'kw',
    })

    const api = new FakeWikiApi({ search: async () => ({ hits: [QIMING_HIT] }) })
    const wrapper = mountEditor(api)
    await flushPromises()
    for (const email of ['alice@corp.com', 'a.b+c@sub.domain.co', 'foo@bar']) {
      await typeIntoEditor(wrapper, email)
      await pressTab(wrapper)
      expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(false)
      expect(api.calls.search).toHaveLength(0)
      expect(textareaValue(wrapper)).toBe(email)
    }
    await typeIntoEditor(wrapper, '联系 @启明')
    await pressTab(wrapper)
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(true)
    expect(api.calls.search).toHaveLength(1)
    expect(api.calls.search[0].query).toBe('启明')
  })

  it('404 permission loss rescues edits to localStorage when server draft is unavailable', async () => {
    const edited = `${baseWiki().content_markdown}\n\n离线保留。`
    const api = new FakeWikiApi({
      putWiki: async () => {
        throw new ApiError(404, 'WIKI_NOT_FOUND', '词条不可见')
      },
      putDraft: async () => {
        throw new ApiError(503, 'UNAVAILABLE', 'draft offline')
      },
    })
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()

    await typeIntoEditor(wrapper, edited)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(api.calls.putDraft).toHaveLength(1)
    expect(wrapper.get('[data-testid="draft-rescue-notice"]').text()).toContain('本地草稿已保存')
    expect(wrapper.get('[data-testid="draft-rescue-notice"]').text()).toContain(
      '词条已不可见或已被移动',
    )
    expect(textareaValue(wrapper)).toBe(edited)
    const stored = localStorage.getItem(localDraftKey(ENTITY_ID))
    expect(stored).not.toBeNull()
    expect(JSON.parse(stored as string).content_markdown).toBe(edited)
  })

  it('restores unsaved local draft when server draft is empty', async () => {
    localStorage.setItem(
      localDraftKey(ENTITY_ID),
      JSON.stringify({
        content_markdown: '本地恢复正文',
        summary: '本地摘要',
        saved_at: '2026-01-01T00:00:00Z',
      }),
    )
    const api = new FakeWikiApi()
    const wrapper = mountEditor(api)
    await flushPromises()

    expect(textareaValue(wrapper)).toBe('本地恢复正文')
    expect(wrapper.get('[data-testid="editor-status-notice"]').text()).toContain(
      '已从本地恢复未提交的草稿',
    )
  })

  it('supports undo and redo without losing edits', async () => {
    const api = new FakeWikiApi()
    const wrapper = mountEditor(api)
    await flushPromises()

    await typeIntoEditor(wrapper, '第一次修改')
    await typeIntoEditor(wrapper, '第二次修改')
    await wrapper.get('[data-testid="editor-undo"]').trigger('click')
    expect(textareaValue(wrapper)).toBe('第一次修改')
    await wrapper.get('[data-testid="editor-redo"]').trigger('click')
    expect(textareaValue(wrapper)).toBe('第二次修改')
  })
})

describe('InsertObjectPopover adversarial gates', () => {
  it('mention-only performs zero relation dictionary or catalog requests', async () => {
    const api = new FakeWikiApi({ search: async () => ({ hits: [QIMING_HIT] }) })
    const wrapper = mountPopover(api)
    await flushPromises()
    await wrapper.get('[data-testid="object-result-ent:qiming"]').trigger('click')
    await wrapper.get('[data-testid="insert-mention"]').trigger('click')

    expect(wrapper.emitted('insert')?.[0]?.[0]).toBe('[[entity:ent:qiming]]')
    expect(api.calls.querySpace).toHaveLength(0)
    expect(api.calls.getCatalog).toBe(0)
    expect(api.mutationCount()).toBe(0)
  })

  it('supports direction swap, existing observation evidence, external URL, negative, and phrase', async () => {
    const api = new FakeWikiApi({
      search: async () => ({ hits: [QIMING_HIT] }),
      querySpace: async () => ontologyResponse(SPACE_PATH, [{ name: 'partners' }]),
    })
    const wrapper = mountPopover(api, {
      imports: [{ space_path: '/org/ontology' }],
      existingObservations: baseWiki().observations,
    })
    await flushPromises()
    await wrapper.get('[data-testid="object-result-ent:qiming"]').trigger('click')
    await wrapper.get('[data-testid="mode-relation"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="relation-predicate-select"]').setValue('partners')
    await wrapper.get('[data-testid="swap-direction"]').trigger('click')
    expect(wrapper.get('[data-testid="relation-direction"]').text()).toContain(
      '选中对象 → 当前词条',
    )
    expect(wrapper.get('[data-testid="relation-preview"]').text()).toContain(
      '[[rel:partners<-ent:qiming]]',
    )

    await wrapper.get('[data-testid="evidence-existing-select"]').setValue('o-doc')
    expect(wrapper.get('[data-testid="relation-preview"]').text()).toContain(
      '[[rel:partners<-ent:qiming@obs:o-doc]]',
    )
    await wrapper.get('[data-testid="evidence-existing-select"]').setValue('')
    await wrapper.get('[data-testid="evidence-url-input"]').setValue('https://example.com/raw')
    await wrapper.get('[data-testid="relation-phrase-input"]').setValue('共同发起')
    await wrapper.get('[data-testid="relation-negative"]').setValue(true)
    expect(wrapper.get('[data-testid="relation-preview"]').text()).toContain(
      '[[!rel:partners<-ent:qiming|共同发起]]',
    )

    await wrapper.get('[data-testid="insert-relation"]').trigger('click')
    const emitted = wrapper.emitted('insert')
    expect(emitted).toHaveLength(1)
    expect(emitted?.[0]?.[0]).toBe(
      '[[!rel:partners<-ent:qiming|共同发起]] [原始依据](https://example.com/raw)',
    )
    expect(api.mutationCount()).toBe(0)
    expect(api.calls.uploadBlob).toHaveLength(0)
  })

  it('uploads evidence files to POST /api/v1/blobs and embeds the blob credential', async () => {
    const api = new FakeWikiApi({
      search: async () => ({ hits: [QIMING_HIT] }),
      querySpace: async () => ontologyResponse(SPACE_PATH, [{ name: 'partners' }]),
      uploadBlob: async (_file, options) => ({
        blob_id: 'blob-9',
        space_path: options.spacePath,
        visibility: 'INTERNAL',
        filename: options.filename ?? 'file.pdf',
        title: options.title,
        content_type: 'application/pdf',
        media_category: 'DOCUMENT',
        size_bytes: 42,
        created_at: '2026-01-01T00:00:00Z',
      }),
    })
    const wrapper = mountPopover(api, {
      imports: [{ space_path: '/org/ontology' }],
    })
    await flushPromises()
    await wrapper.get('[data-testid="object-result-ent:qiming"]').trigger('click')
    await wrapper.get('[data-testid="mode-relation"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="relation-predicate-select"]').setValue('partners')

    const file = new File(['pdf-bytes'], 'evidence.pdf', { type: 'application/pdf' })
    const input = wrapper.get('[data-testid="evidence-file-input"]')
    Object.defineProperty(input.element, 'files', { value: [file], configurable: true })
    await input.trigger('change')
    await flushPromises()

    expect(api.calls.uploadBlob).toHaveLength(1)
    expect(api.calls.uploadBlob[0].options).toMatchObject({
      spacePath: SPACE_PATH,
      title: 'evidence.pdf',
      filename: 'evidence.pdf',
    })
    expect(wrapper.get('[data-testid="evidence-uploaded"]').text()).toContain('blob-9')
    expect(wrapper.get('[data-testid="evidence-upload-disclosure"]').text()).toContain(
      '不会把它绑定为账本依据',
    )
    expect(wrapper.get('[data-testid="relation-preview"]').text()).not.toContain('@obs:')
    expect(wrapper.get('[data-testid="relation-preview"]').text()).toContain(
      '[[rel:partners->ent:qiming]] [evidence.pdf](/api/v1/blobs/blob-9)',
    )
    await wrapper.get('[data-testid="insert-relation"]').trigger('click')
    expect(wrapper.emitted('insert')?.[0]?.[0]).toBe(
      '[[rel:partners->ent:qiming]] [evidence.pdf](/api/v1/blobs/blob-9)',
    )
    expect(api.mutationCount()).toBe(0)
  })

  it('reports upload failure without inserting a broken evidence reference', async () => {
    const api = new FakeWikiApi({
      search: async () => ({ hits: [QIMING_HIT] }),
      querySpace: async () => ontologyResponse(SPACE_PATH, [{ name: 'partners' }]),
      uploadBlob: async () => {
        throw new ApiError(413, 'TOO_LARGE', '文件过大')
      },
    })
    const wrapper = mountPopover(api, {
      imports: [{ space_path: '/org/ontology' }],
    })
    await flushPromises()
    await wrapper.get('[data-testid="object-result-ent:qiming"]').trigger('click')
    await wrapper.get('[data-testid="mode-relation"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="relation-predicate-select"]').setValue('partners')

    const file = new File(['huge'], 'huge.pdf', { type: 'application/pdf' })
    const input = wrapper.get('[data-testid="evidence-file-input"]')
    Object.defineProperty(input.element, 'files', { value: [file], configurable: true })
    await input.trigger('change')
    await flushPromises()

    expect(wrapper.get('[data-testid="evidence-upload-error"]').text()).toContain('上传失败')
    expect(wrapper.get('[data-testid="relation-preview"]').text()).toContain(
      '[[rel:partners->ent:qiming]]',
    )
    expect(wrapper.get('[data-testid="relation-preview"]').text()).not.toContain('@obs:')
  })

  it('shows search errors and empty-keyword validation without crashing', async () => {
    const api = new FakeWikiApi({
      search: async () => {
        throw new ApiError(500, 'SEARCH_FAILED', '检索服务异常')
      },
    })
    const wrapper = mountPopover(api)
    await flushPromises()
    expect(wrapper.get('[data-testid="object-search-error"]').text()).toContain('检索失败')

    await wrapper.get('[data-testid="object-search-input"]').setValue('   ')
    await wrapper.get('[data-testid="object-search-submit"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="object-search-error"]').text()).toContain(
      '请输入要检索的对象关键词',
    )
    expect(wrapper.find('[data-testid="object-result-ent:qiming"]').exists()).toBe(false)
  })
})
