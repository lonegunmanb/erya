import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../../api/client'
import { resetSessionState } from '../../api/session'
import type {
  WikiDocument,
  WikiProposal,
  WikiPutResp,
} from '../../api/wiki'
import { createEryaRouter } from '../../router'
import { resetTelemetryState } from '../../stores/telemetry'
import WikiWorkspaceView from '../../views/WikiWorkspaceView.vue'
import {
  ENTITY_ID,
  FakeWikiApi,
  QIMING_HIT,
  SPACE_PATH,
  baseWiki,
  cleanupMounted,
  makeComment,
  makeDocument,
  makeProposal,
  mountEditor,
  ontologyResponse,
  pressTab,
  trackMounted,
  typeIntoEditor,
} from './editorTestHarness'
import { localDraftKey } from './editor'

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

describe('WikiEditorPane happy paths', () => {
  it('at-keyword plus Tab opens InsertObjectPopover without interrupting normal email typing', async () => {
    const api = new FakeWikiApi({
      search: async () => ({ hits: [QIMING_HIT] }),
      getCatalog: async () => ({
        catalog: {
          spaces: {
            [SPACE_PATH]: {
              path: SPACE_PATH,
              package_visibility: 'INTERNAL',
              default_object_visibility: 'INTERNAL',
              imports: [{ space_path: '/org/ontology', mode: 'EXPLICIT' }],
            },
            '/org/ontology': {
              path: '/org/ontology',
              package_visibility: 'PUBLIC',
              default_object_visibility: 'PUBLIC',
              imports: [],
            },
          },
        },
      }),
      querySpace: async (req) => {
        if (req.space_path === SPACE_PATH) {
          return ontologyResponse(SPACE_PATH, [{ name: 'partners' }])
        }
        if (req.space_path === '/org/ontology') {
          return ontologyResponse('/org/ontology', [
            { name: 'funded', visibility: 'PUBLIC' },
          ])
        }
        return ontologyResponse(req.space_path, [{ name: 'neighborRel' }])
      },
    })
    const wrapper = mountEditor(api, {
      canGovern: true,
      imports: [{ space_path: '/org/ontology', mode: 'EXPLICIT' }],
    })
    await flushPromises()

    // Normal email typing must never open the popover or trigger search.
    await typeIntoEditor(wrapper, 'alice@corp.com')
    await pressTab(wrapper)
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(false)
    expect(api.calls.search).toHaveLength(0)
    expect(textareaValue(wrapper)).toBe('alice@corp.com')

    // @keyword shows only the non-blocking hint until Tab is pressed.
    await typeIntoEditor(wrapper, '@启明')
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="at-mention-hint"]').text()).toContain(
      '输入关键词后按 Tab 开始搜索对象',
    )
    await pressTab(wrapper)
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(true)
    expect(api.calls.search).toHaveLength(1)
    expect(api.calls.search[0]).toMatchObject({
      query: '启明',
      kinds: ['ENTITY'],
    })
    expect(api.calls.search[0]).not.toHaveProperty('spacePrefix')

    // Mention-only inserts [[entity:<id>]] with zero relation requests and zero mutations.
    await wrapper.get('[data-testid="object-result-ent:qiming"]').trigger('click')
    await wrapper.get('[data-testid="insert-mention"]').trigger('click')
    await flushPromises()
    expect(textareaValue(wrapper)).toBe('[[entity:ent:qiming]]')
    expect(api.calls.querySpace).toHaveLength(0)
    expect(api.mutationCount()).toBe(0)

    // Preview renders the mention without a relation edit glyph.
    await wrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    const preview = wrapper.get('[data-testid="editor-preview-view"]')
    expect(preview.html()).toContain('wiki-capsule--entity')
    expect(preview.text()).not.toContain('✎')

    // Relation mode inserts relation Markdown only and never touches the ledger.
    await wrapper.get('[data-testid="editor-view-context"]').trigger('click')
    const withTrigger = `${baseWiki().content_markdown}\n\n@启明`
    await typeIntoEditor(wrapper, withTrigger)
    await pressTab(wrapper)
    await wrapper.get('[data-testid="object-result-ent:qiming"]').trigger('click')
    await wrapper.get('[data-testid="mode-relation"]').trigger('click')
    await flushPromises()

    const queriedPaths = api.calls.querySpace.map((call) => call.space_path)
    expect(queriedPaths).toEqual([SPACE_PATH, '/org/ontology'])
    expect(queriedPaths).not.toContain('/org/neighbor')
    expect(api.calls.querySpace.every((call) => call.kind === 'RAW_STATE')).toBe(true)

    const options = wrapper
      .get('[data-testid="relation-predicate-select"]')
      .findAll('option')
      .map((option) => (option.element as HTMLOptionElement).value)
    expect(options).toContain('partners')
    expect(options).toContain('funded')
    expect(options).not.toContain('neighborRel')

    await wrapper.get('[data-testid="relation-predicate-select"]').setValue('partners')
    expect(wrapper.get('[data-testid="relation-preview"]').text()).toContain(
      '[[rel:partners->ent:qiming]]',
    )
    await wrapper.get('[data-testid="insert-relation"]').trigger('click')
    await flushPromises()
    const relationContent = textareaValue(wrapper)
    expect(relationContent).toContain('[[rel:partners->ent:qiming]]')
    expect(relationContent).toContain('#clm:clm-1')
    expect(relationContent).not.toContain('@启明')
    expect(api.mutationCount()).toBe(0)
    expect(api.calls.putWiki).toHaveLength(0)
    expect(api.calls.revokeLink).toHaveLength(0)

    // All ledger changes commit atomically only when publishing.
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="retract-confirm-dialog"]').exists()).toBe(false)
    expect(api.calls.putWiki).toHaveLength(1)
    expect(api.calls.putWiki[0]).toMatchObject({
      entityId: ENTITY_ID,
      req: {
        base_version: 1,
        content_markdown: relationContent,
        summary: '词条修订',
      },
    })
  })

  it('inline comments create, reply, resolve-collapse, and update unresolved counter', async () => {
    let seq = 0
    const api = new FakeWikiApi({
      listComments: async () => ({ comments: [] }),
      addComment: async (targetId, req) => {
        seq += 1
        return makeComment({
          comment_id: `c${seq}`,
          target_id: targetId,
          parent_comment_id: req.parent_comment_id ?? null,
          anchor_ref: req.anchor_ref ?? 'para:1',
          body: req.body,
        })
      },
      resolveComment: async (targetId, commentId, req) =>
        makeComment({
          comment_id: commentId,
          target_id: targetId,
          resolved: req.resolved,
          resolved_by: req.resolved ? { kind: 'USER', identity_id: 'user:alice' } : null,
        }),
    })
    const wrapper = mountEditor(api, { proposalId: 'prop-1' })
    await flushPromises()

    expect(api.calls.listComments).toHaveLength(1)
    expect(api.calls.listComments[0]).toMatchObject({
      targetId: 'prop-1',
      query: { spacePath: SPACE_PATH, targetKind: 'WIKI_PROPOSAL' },
    })
    expect(wrapper.get('[data-testid="top-comment-counter"]').text()).toContain('0/0')

    await wrapper.get('[data-testid="comment-open-composer"]').trigger('click')
    await wrapper.get('[data-testid="comment-composer-input"]').setValue('请补充来源')
    await wrapper.get('[data-testid="comment-submit"]').trigger('click')
    await flushPromises()

    expect(api.calls.addComment).toHaveLength(1)
    expect(api.calls.addComment[0]).toMatchObject({
      targetId: 'prop-1',
      req: {
        space_path: SPACE_PATH,
        target_kind: 'WIKI_PROPOSAL',
        anchor_ref: 'para:1',
        body: '请补充来源',
      },
    })
    expect(wrapper.find('[data-testid="comment-item-c1"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="top-comment-counter"]').text()).toContain('1/1')
    expect(wrapper.get('[data-testid="unresolved-comments-counter"]').text()).toContain('1/1')

    await wrapper.get('[data-testid="comment-reply-c1"]').trigger('click')
    await wrapper.get('[data-testid="comment-reply-input-c1"]').setValue('已补充引用')
    await wrapper.get('[data-testid="comment-reply-submit-c1"]').trigger('click')
    await flushPromises()

    expect(api.calls.addComment).toHaveLength(2)
    expect(api.calls.addComment[1].req).toMatchObject({
      parent_comment_id: 'c1',
      body: '已补充引用',
    })
    expect(wrapper.find('[data-testid="reply-item-c2"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="top-comment-counter"]').text()).toContain('1/1')

    await wrapper.get('[data-testid="comment-resolve-c1"]').trigger('click')
    await flushPromises()
    expect(api.calls.resolveComment).toHaveLength(1)
    expect(api.calls.resolveComment[0]).toMatchObject({
      targetId: 'prop-1',
      commentId: 'c1',
      req: { space_path: SPACE_PATH, target_kind: 'WIKI_PROPOSAL', resolved: true },
    })
    expect(wrapper.find('[data-testid="comment-collapsed-c1"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="top-comment-counter"]').text()).toContain('0/1')
    expect(wrapper.get('[data-testid="unresolved-comments-counter"]').text()).toContain('0/1')

    await wrapper.get('[data-testid="comment-expand-c1"]').trigger('click')
    expect(wrapper.find('[data-testid="comment-collapsed-c1"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="comment-item-c1"]').text()).toContain('请补充来源')

    await wrapper.get('[data-testid="comment-reopen-c1"]').trigger('click')
    await flushPromises()
    expect(api.calls.resolveComment).toHaveLength(2)
    expect(api.calls.resolveComment[1].req.resolved).toBe(false)
    expect(wrapper.get('[data-testid="top-comment-counter"]').text()).toContain('1/1')
  })

  it('owner direct publish (200) commits edited markdown and emits published', async () => {
    const edited = `${baseWiki().content_markdown}\n\n新增说明。`
    const api = new FakeWikiApi({
      putWiki: async (_id, req) => ({
        document: makeDocument(req.content_markdown, { version: 2 }) as unknown as WikiDocument,
      }),
    })
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()
    expect(wrapper.get('[data-testid="submit-wiki-button"]').text()).toContain('✓ 直接发布生效')

    await typeIntoEditor(wrapper, edited)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(api.calls.putWiki).toHaveLength(1)
    expect(api.calls.putWiki[0]).toMatchObject({
      entityId: ENTITY_ID,
      req: { base_version: 1, summary: '词条修订', content_markdown: edited },
    })
    expect(api.calls.putWiki[0].req.retract_links).toBeUndefined()
    expect(wrapper.get('[data-testid="editor-status-notice"]').text()).toContain('修订已发布生效')
    expect(wrapper.emitted('published')).toHaveLength(1)
  })

  it('needs_reeval triggers a gentle notice and bounded eval refresh', async () => {
    const api = new FakeWikiApi({
      putWiki: async (_id, req) =>
        ({
          document: makeDocument(req.content_markdown) as unknown as WikiDocument,
          mutations: { needs_reeval: true },
        }) as unknown as WikiPutResp,
    })
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()

    await typeIntoEditor(wrapper, `${baseWiki().content_markdown}\n\n新增说明。`)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="needs-reeval-notice"]').exists()).toBe(true)
    expect(api.calls.evalScope).toHaveLength(1)
    expect(api.calls.evalScope[0]).toEqual({
      mode: 'ROOTS',
      viewer_space_path: SPACE_PATH,
      root_entity_ids: [ENTITY_ID],
      budget: { max_hops: 3 },
    })
    expect(wrapper.get('[data-testid="needs-reeval-notice"]').text()).toContain('已按需刷新完成')
  })

  it('non-owner submits a PR (202) and reports pending review', async () => {
    const edited = `${baseWiki().content_markdown}\n\n待审修订。`
    const api = new FakeWikiApi({
      putWiki: async (_id, req) => ({
        proposal: makeProposal(req.content_markdown) as unknown as WikiProposal,
      }),
    })
    const wrapper = mountEditor(api, { canGovern: false })
    await flushPromises()
    expect(wrapper.get('[data-testid="submit-wiki-button"]').text()).toContain(
      '提交更改请求待审',
    )

    await typeIntoEditor(wrapper, edited)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(api.calls.putWiki).toHaveLength(1)
    expect(wrapper.get('[data-testid="editor-status-notice"]').text()).toContain(
      '更改请求已提交，等待审核',
    )
    expect(wrapper.find('[data-testid="draft-rescue-notice"]').exists()).toBe(false)
    expect(wrapper.emitted('published')).toHaveLength(1)
  })

  it('save draft persists via PUT /api/v1/drafts without caching the server save locally', async () => {
    const edited = `${baseWiki().content_markdown}\n\n半成品草稿`
    const api = new FakeWikiApi()
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()

    await typeIntoEditor(wrapper, edited)
    await wrapper.get('[data-testid="summary-input"]').setValue('草稿摘要')
    await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
    await flushPromises()

    expect(api.calls.putDraft).toHaveLength(1)
    expect(api.calls.putDraft[0]).toMatchObject({
      entityId: ENTITY_ID,
      contentMarkdown: edited,
      summary: '草稿摘要',
    })
    expect(wrapper.get('[data-testid="editor-status-notice"]').text()).toContain('草稿已保存')
    expect(wrapper.emitted('saved-draft')).toHaveLength(1)
    expect(localStorage.getItem(localDraftKey(ENTITY_ID))).toBeNull()
  })

  it('mounts WikiEditorPane inside the edit tab of WikiWorkspaceView', async () => {
    const api = new FakeWikiApi({
      getCatalog: async () => ({
        catalog: {
          spaces: {
            [SPACE_PATH]: {
              path: SPACE_PATH,
              imports: [{ space_path: '/org/ontology', mode: 'EXPLICIT' }],
              user_grants: {},
            },
          },
          entity_registry: {
            [ENTITY_ID]: { entity_id: ENTITY_ID, owner_space_path: SPACE_PATH },
          },
        },
      }),
      querySpace: async () => ontologyResponse(SPACE_PATH, []),
    })
    const router = createEryaRouter(createMemoryHistory())
    await router.push(`/wiki/${encodeURIComponent(ENTITY_ID)}`)
    await router.isReady()
    const wrapper = trackMounted(
      mount(WikiWorkspaceView, {
        props: { api, canGovern: true },
        global: { plugins: [router] },
        attachTo: document.body,
      }),
    )
    await flushPromises()

    await wrapper.get('[data-testid="tab-edit"]').trigger('click')
    await flushPromises()
    const panel = wrapper.get('[data-testid="tab-edit-panel"]')
    expect(panel.find('[data-testid="wiki-editor-pane"]').exists()).toBe(true)
    expect(panel.text()).toContain('全文语境修订')
    expect(panel.get('[data-testid="submit-wiki-button"]').text()).toContain('✓ 直接发布生效')
  })
})

describe('WikiEditorPane typical error paths', () => {
  it('mid-edit permission downgrade (202/403) rescues unsaved content into draft', async () => {
    for (const status of [202, 403]) {
      const edited = `${baseWiki().content_markdown}\n\n降级测试 ${status}。`
      const api = new FakeWikiApi({
        putWiki: async () => {
          throw new ApiError(
            status,
            status === 202 ? 'PROPOSAL_REQUIRED' : 'FORBIDDEN',
            '权限已变化',
          )
        },
      })
      const wrapper = mountEditor(api, { canGovern: true })
      await flushPromises()

      await typeIntoEditor(wrapper, edited)
      await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
      await flushPromises()

      expect(api.calls.putDraft).toHaveLength(1)
      expect(api.calls.putDraft[0]).toMatchObject({
        entityId: ENTITY_ID,
        contentMarkdown: edited,
        summary: '词条修订',
      })
      expect(wrapper.get('[data-testid="draft-rescue-notice"]').text()).toContain('个人草稿已保存')
      expect(wrapper.get('[data-testid="draft-rescue-notice"]').text()).toContain(
        '已安全保存到个人草稿',
      )
      expect(textareaValue(wrapper)).toBe(edited)
      expect(wrapper.emitted('published')).toBeUndefined()
    }
  })

  it('canGovern editor receiving a 202 proposal response rescues draft instead of dropping edits', async () => {
    const edited = `${baseWiki().content_markdown}\n\n权限降级为待审。`
    const api = new FakeWikiApi({
      putWiki: async (_id, req) => ({
        proposal: makeProposal(req.content_markdown) as unknown as WikiProposal,
      }),
    })
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()

    await typeIntoEditor(wrapper, edited)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(api.calls.putDraft).toHaveLength(1)
    expect(api.calls.putDraft[0].contentMarkdown).toBe(edited)
    expect(wrapper.get('[data-testid="draft-rescue-notice"]').text()).toContain('权限已发生变化')
    expect(textareaValue(wrapper)).toBe(edited)
    const emitted = wrapper.emitted('published')
    expect(emitted).toBeDefined()
    expect((emitted?.[0]?.[0] as WikiPutResp).proposal?.proposal_id).toBe('prop-1')
  })

  it('409 STALE_WIKI_VERSION preserves user edit and warns of concurrent update', async () => {
    const edited = `${baseWiki().content_markdown}\n\n我的并发修改。`
    const api = new FakeWikiApi({
      putWiki: async () => {
        throw new ApiError(409, 'STALE_WIKI_VERSION', '版本已过期')
      },
    })
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()

    await typeIntoEditor(wrapper, edited)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(api.calls.putDraft).toHaveLength(1)
    expect(api.calls.putDraft[0].contentMarkdown).toBe(edited)
    expect(wrapper.get('[data-testid="editor-status-notice"]').text()).toContain('版本冲突')
    expect(wrapper.find('[data-testid="reload-latest-button"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="draft-rescue-notice"]').text()).toContain(
      '已安全保存到个人草稿',
    )
    expect(textareaValue(wrapper)).toBe(edited)

    await wrapper.get('[data-testid="reload-latest-button"]').trigger('click')
    expect(wrapper.emitted('reload')).toHaveLength(1)
  })

  it('400 INVALID_WIKI_SYNTAX highlights details.errors line and column', async () => {
    const edited = `${baseWiki().content_markdown}\n\n待校验。`
    const api = new FakeWikiApi({
      putWiki: async () => {
        throw new ApiError(400, 'INVALID_WIKI_SYNTAX', '语法无效', {
          errors: [
            {
              line: 2,
              col: 5,
              code: 'INVALID_WIKI_SYNTAX',
              message: '锚点格式错误',
            },
          ],
        })
      },
    })
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()

    await typeIntoEditor(wrapper, edited)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="syntax-errors"]').exists()).toBe(true)
    const item = wrapper.get('[data-testid="syntax-error-0"]')
    expect(item.attributes('data-line')).toBe('2')
    expect(item.attributes('data-col')).toBe('5')
    expect(item.text()).toContain('第 2 行，第 5 列')
    expect(item.text()).toContain('锚点格式错误')
    const textarea = wrapper.get('[data-testid="wiki-editor-textarea"]')
      .element as HTMLTextAreaElement
    // Line 1 "# 启明计划" is 6 chars + newline = 7; col 5 adds 4 more.
    expect(textarea.selectionStart).toBe(11)
    expect(textarea.value).toBe(edited)
    expect(wrapper.get('[data-testid="editor-status-notice"]').text()).toContain('词条语法有误')
  })
})
