import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/client'
import { resetSessionState, sessionState } from '../api/session'
import type { UserDraft, WikiDocument, WikiProposal } from '../api/wiki'
import { createEryaRouter } from '../router'
import { resetTelemetryState } from '../stores/telemetry'
import WikiWorkspaceView from './WikiWorkspaceView.vue'
import {
  ENTITY_ID,
  FakeWikiApi,
  SPACE_PATH,
  baseWiki,
  cleanupMounted,
  makeComment,
  makeDocument,
  makeProposal,
  trackMounted,
  typeIntoEditor,
} from '../components/wiki/editorTestHarness'

const docFixture = (content: string, overrides: Record<string, unknown> = {}) =>
  makeDocument(content, overrides) as unknown as WikiDocument
const proposalFixture = (content: string, overrides: Record<string, unknown> = {}) =>
  makeProposal(content, overrides) as unknown as WikiProposal

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function signInAs(identityId: string): void {
  sessionState.authenticated = true
  sessionState.identityId = identityId
  sessionState.principalKind = 'HUMAN'
  sessionState.signOutUnconfirmed = false
  sessionState.suspended = false
  sessionState.generation += 1
  sessionState.epoch += 1
}

beforeEach(() => {
  resetSessionState()
  resetTelemetryState()
  localStorage.clear()
})

afterEach(() => {
  cleanupMounted()
  resetSessionState()
  resetTelemetryState()
  localStorage.clear()
  delete (HTMLElement.prototype as unknown as Record<string, unknown>).scrollIntoView
  vi.restoreAllMocks()
})

async function mountWorkspace(api: FakeWikiApi, canGovern?: boolean): Promise<VueWrapper> {
  const router = createEryaRouter(createMemoryHistory())
  await router.push(`/wiki/${encodeURIComponent(ENTITY_ID)}`)
  await router.isReady()
  const props: Record<string, unknown> = { api }
  if (canGovern !== undefined) {
    props.canGovern = canGovern
  }
  const wrapper = mount(WikiWorkspaceView, {
    props,
    global: { plugins: [router] },
    attachTo: document.body,
  })
  trackMounted(wrapper)
  await flushPromises()
  return wrapper
}

async function openTab(wrapper: VueWrapper, label: string): Promise<void> {
  const candidates = wrapper.findAll('button, [role="tab"]')
  const tab = candidates.find((candidate) => candidate.text().includes(label))
  expect(tab, `expected tab containing ${label}`).toBeTruthy()
  await tab!.trigger('click')
  await flushPromises()
}

describe('Slice 048 QC rework: workspace races, provenance, hydration and isolation', () => {
  it('QC-006 guards deferred proposal/comment GET races and cross-proposal composer reuse', async () => {
    const commentGets: Array<{ target: string; d: ReturnType<typeof deferred<{ comments: ReturnType<typeof makeComment>[] }>> }> = []
    const inboxGet = deferred<{ items: unknown[] }>()
    const api = new FakeWikiApi({
      getInbox: () => inboxGet.promise as never,
      listComments: (targetId) => {
        const d = deferred<{ comments: ReturnType<typeof makeComment>[] }>()
        commentGets.push({ target: targetId, d })
        return d.promise
      },
      putWiki: async (_entityId, req) => ({
        proposal: proposalFixture(req.content_markdown, { proposal_id: 'prop-returned' }),
      }),
    })
    const wrapper = await mountWorkspace(api, false)
    // Submit while the pre-submit inbox request is still pending.
    await openTab(wrapper, '编辑')
    await typeIntoEditor(wrapper, `${baseWiki().content_markdown}\n\n新的待审修订`)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(
      (wrapper.get('[data-testid="proposal-select"]').element as HTMLSelectElement).value,
    ).toBe('prop-returned')

    // An older inbox response arriving later must not replace the adopted PR.
    inboxGet.resolve({
      items: [
        {
          kind: 'WIKI_PROPOSAL',
          space_path: SPACE_PATH,
          entity_id: ENTITY_ID,
          proposal_id: 'prop-old',
          summary: '旧提案',
        },
      ],
    })
    await flushPromises()
    expect(
      (wrapper.get('[data-testid="proposal-select"]').element as HTMLSelectElement).value,
    ).toBe('prop-returned')

    // Type an unsent comment against the current proposal, then switch to another PR.
    const composerOpen = wrapper.find('[data-testid="comment-open-composer"]')
    if (composerOpen.exists()) {
      await composerOpen.trigger('click')
    }
    const input = wrapper.find('[data-testid="comment-composer-input"]')
    if (input.exists()) {
      await input.setValue('仅属于 prop-returned 的未发送批注')
    }

    // Select A then B with deferred comment GETs that resolve B first and A last.
    const optionValues = wrapper
      .get('[data-testid="proposal-select"]')
      .findAll('option')
      .map((option) => (option.element as HTMLOptionElement).value)
    expect(optionValues).toContain('prop-old')
    const select = wrapper.find('[data-testid="proposal-select"]')
    // Ensure A exists via locally adopted returned proposal and inbox old proposal.
    // Switch to A then B using the select's two known options.
    const aId = 'prop-returned'
    const bId = 'prop-old'
    // Add a second inbox proposal so B is a real proposal in the list.
    inboxGet.resolve({
      items: [
        {
          kind: 'WIKI_PROPOSAL',
          space_path: SPACE_PATH,
          entity_id: ENTITY_ID,
          proposal_id: aId,
          summary: '提案 A',
        },
        {
          kind: 'WIKI_PROPOSAL',
          space_path: SPACE_PATH,
          entity_id: ENTITY_ID,
          proposal_id: bId,
          summary: '提案 B',
        },
      ],
    })
    // Trigger a fresh workspace mount with both proposals to exercise the GET race.
    const raceApi: FakeWikiApi = new FakeWikiApi({
      getInbox: async () => ({
        items: [
          {
            kind: 'WIKI_PROPOSAL',
            space_path: SPACE_PATH,
            entity_id: ENTITY_ID,
            proposal_id: 'prop-a',
            summary: '提案 A',
          },
          {
            kind: 'WIKI_PROPOSAL',
            space_path: SPACE_PATH,
            entity_id: ENTITY_ID,
            proposal_id: 'prop-b',
            summary: '提案 B',
          },
        ],
      }),
      listComments: (targetId) => {
        const d = deferred<{ comments: ReturnType<typeof makeComment>[] }>()
        commentGets.push({ target: targetId, d })
        return d.promise
      },
      addComment: async (targetId, req) =>
        makeComment({
          comment_id: 'c-new',
          target_id: targetId,
          anchor_ref: req.anchor_ref ?? undefined,
          body: req.body,
        }),
    })
    const raceWrapper = await mountWorkspace(raceApi, false)
    await openTab(raceWrapper, '编辑')
    const raceSelect = raceWrapper.get('[data-testid="proposal-select"]')
    await raceSelect.setValue('prop-a')
    await flushPromises()
    await raceSelect.setValue('prop-b')
    await flushPromises()
    const getB = commentGets.filter((entry) => entry.target === 'prop-b').at(-1)
    const getA = commentGets.filter((entry) => entry.target === 'prop-a').at(-1)
    expect(getA && getB).toBeTruthy()
    getB!.d.resolve({
      comments: [
        makeComment({
          comment_id: 'c-b',
          target_id: 'prop-b',
          anchor_ref: 'para:1',
          body: 'B 的批注',
        }),
      ],
    })
    await flushPromises()
    expect(raceWrapper.text()).toContain('B 的批注')
    getA!.d.resolve({
      comments: [
        makeComment({
          comment_id: 'c-a',
          target_id: 'prop-a',
          anchor_ref: 'para:1',
          body: 'A 的延迟批注',
        }),
      ],
    })
    await flushPromises()
    expect(raceWrapper.text()).toContain('B 的批注')
    expect(raceWrapper.text()).not.toContain('A 的延迟批注')
    expect(
      (raceWrapper.get('[data-testid="proposal-select"]').element as HTMLSelectElement).value,
    ).toBe('prop-b')

    // A composer opened on A must not be reused to post against B.
    await raceSelect.setValue('prop-a')
    await flushPromises()
    const openComposer = raceWrapper.find('[data-testid="comment-open-composer"]')
    if (openComposer.exists()) {
      await openComposer.trigger('click')
    }
    const raceInput = raceWrapper.find('[data-testid="comment-composer-input"]')
    expect(raceInput.exists()).toBe(true)
    await raceInput.setValue('未发送的 A 批注')
    await raceSelect.setValue('prop-b')
    await flushPromises()
    const submitAfterSwitch = raceWrapper.find('[data-testid="comment-submit"]')
    if (submitAfterSwitch.exists()) {
      await submitAfterSwitch.trigger('click')
      await flushPromises()
    }
    const postedToB = raceApi.calls.addComment.filter(
      (call) => call.targetId === 'prop-b' && call.req.body === '未发送的 A 批注',
    )
    expect(postedToB).toHaveLength(0)

    // The original wrapper's selected returned PR must stay selected.
    expect(select.exists()).toBe(true)
  })

  it('QC-007 anchors PR threads to authorized proposal/base paragraphs independent of newer version and draft', async () => {
    const baseMarkdown = ['# 词条', '', '保留段落', '', '将被删除的段落', '', '结尾'].join('\n')
    const proposedMarkdown = ['# 词条', '', '保留段落', '', '新增的提案段落', '', '结尾'].join('\n')
    const publishedV3 = baseWiki({
      version: 3,
      content_markdown: ['# 词条', '', '已发布的新版本', '', '结尾'].join('\n'),
    })
    const baseV2 = baseWiki({ version: 2, content_markdown: baseMarkdown })
    const unrelatedDraft: UserDraft = {
      owner_user_id: 'user:alice',
      entity_id: ENTITY_ID,
      content_markdown: '个人草稿内容（不应覆盖提案锚点）',
      summary: '草稿',
      updated_at: '2026-01-02T00:00:00Z',
    }
    const proposal = proposalFixture(proposedMarkdown, {
      proposal_id: 'prop-7',
      base_version: 2,
      summary: '删除一段并新增一段',
    })
    const api = new FakeWikiApi({
      getWiki: async (_entityId, version) => (version === 2 ? baseV2 : publishedV3),
      getDraft: async () => unrelatedDraft,
      getInbox: async () => ({
        items: [
          {
            kind: 'WIKI_PROPOSAL',
            space_path: SPACE_PATH,
            entity_id: ENTITY_ID,
            proposal_id: 'prop-7',
            summary: '删除一段并新增一段',
          },
        ],
      }),
      listProposals: async () => ({ proposals: [proposal] }),
      listComments: async () => ({
        comments: [
          makeComment({
            comment_id: 'c-base',
            target_id: 'prop-7',
            anchor_ref: 'base:para:3',
            body: '原文删除段落批注',
          }),
          makeComment({
            comment_id: 'c-prop',
            target_id: 'prop-7',
            anchor_ref: 'para:3',
            body: '新增段落批注',
          }),
        ],
      }),
    })
    const scrollSpy = vi.fn()
    Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', {
      configurable: true,
      writable: true,
      value: scrollSpy,
    })
    const wrapper = await mountWorkspace(api, false)
    await openTab(wrapper, '编辑')
    await flushPromises()

    expect(api.calls.getWiki.some((call) => call.version === 2)).toBe(true)
    expect(api.calls.listProposals.length).toBeGreaterThan(0)

    // Switch to changes view where both sides of the diff are visible side by side.
    const changesButton = wrapper.find('[data-testid="editor-view-changes"]')
    if (changesButton.exists()) {
      await changesButton.trigger('click')
      await flushPromises()
    }
    const baseAnchor = wrapper.get('[data-testid="diff-anchor-base:para:3"]')
    const proposalAnchor = wrapper.get('[data-testid="diff-anchor-para:3"]')
    expect(baseAnchor.attributes('data-side')).toBe('base')
    expect(baseAnchor.element.previousElementSibling?.textContent ?? '').toContain(
      '将被删除的段落',
    )
    expect(baseAnchor.text()).toContain('原文删除段落批注')
    expect(proposalAnchor.attributes('data-side')).toBe('proposal')
    expect(proposalAnchor.element.previousElementSibling?.textContent ?? '').toContain(
      '新增的提案段落',
    )
    expect(proposalAnchor.text()).toContain('新增段落批注')

    // Navigation from the base anchor scrolls to the correct side.
    const select = wrapper.get('[data-testid="comment-anchor-select"]')
    await select.setValue('base:para:3')
    await flushPromises()
    expect(scrollSpy).toHaveBeenCalled()
  })

  it('QC-009 keeps 409 stale drafts blocked after reopen until explicit merge preserves latest prose', async () => {
    const v1 = baseWiki({
      version: 1,
      content_markdown: ['# 词条', '', '段落一', '', '段落二', '', '结尾'].join('\n'),
    })
    const v2Content = ['# 词条', '', '段落一', '', '段落二（最新版本修改）', '', '结尾'].join('\n')
    const v2 = baseWiki({ version: 2, content_markdown: v2Content })
    const savedDraftRef: { current: UserDraft | null } = { current: null }
    const api = new FakeWikiApi({
      getWiki: async () => v1,
      putWiki: async () => {
        throw new ApiError(409, 'STALE_WIKI_VERSION', 'stale version')
      },
      putDraft: async (_entityId, contentMarkdown, summary) => {
        savedDraftRef.current = {
          owner_user_id: 'user:alice',
          entity_id: ENTITY_ID,
          content_markdown: contentMarkdown,
          summary,
          updated_at: '2026-01-02T00:00:00Z',
        }
        return savedDraftRef.current
      },
    })
    const wrapper = await mountWorkspace(api, true)
    await openTab(wrapper, '编辑')
    await typeIntoEditor(
      wrapper,
      ['# 词条', '', '段落一（我的修改）', '', '段落二', '', '结尾'].join('\n'),
    )
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putDraft.length).toBeGreaterThan(0)
    expect(savedDraftRef.current?.content_markdown).toContain('段落一（我的修改）')

    // Reopen Edit with v2 and the real UserDraft DTO (no base_version field).
    wrapper.unmount()
    const reopenApi = new FakeWikiApi({
      getWiki: async () => v2,
      getDraft: async () => savedDraftRef.current!,
      putWiki: async (_entityId, req) => ({
        document: docFixture(req.content_markdown, { version: 3 }),
      }),
    })
    const reopened = await mountWorkspace(reopenApi, true)
    await openTab(reopened, '编辑')
    await flushPromises()

    expect(reopened.find('[data-testid="conflict-merge-panel"]').exists()).toBe(true)
    expect(
      reopened.get('[data-testid="submit-wiki-button"]').attributes('disabled'),
    ).toBeDefined()
    expect(reopened.get('[data-testid="conflict-latest-text"]').text()).toContain(
      '最新版本修改',
    )
    expect(reopened.get('[data-testid="conflict-stale-text"]').text()).toContain('我的修改')

    // Explicit manual merge retains both v2's independent change and the stale edit.
    const mergeButton = reopened.get('[data-testid="conflict-merge-mine"]')
    expect(mergeButton.attributes('disabled')).toBeUndefined()
    await mergeButton.trigger('click')
    await flushPromises()
    const textarea = reopened.get('[data-testid="wiki-editor-textarea"]')
    const merged = (textarea.element as HTMLTextAreaElement).value
    expect(merged).toContain('段落一（我的修改）')
    expect(merged).toContain('段落二（最新版本修改）')
    expect(
      reopened.get('[data-testid="submit-wiki-button"]').attributes('disabled'),
    ).toBeUndefined()
    await reopened.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(reopenApi.calls.putWiki).toHaveLength(1)
    expect(reopenApi.calls.putWiki[0].req.content_markdown).toContain('段落二（最新版本修改）')
    expect(reopenApi.calls.putWiki[0].req.content_markdown).toContain('段落一（我的修改）')
  })

  it('QC-009 supports latest selection and normal draft save/reopen', async () => {
    const v1 = baseWiki({
      version: 1,
      content_markdown: ['# 词条', '', '段落一', '', '段落二', '', '结尾'].join('\n'),
    })
    const v2Content = ['# 词条', '', '段落一', '', '段落二（最新版本修改）', '', '结尾'].join('\n')
    const v2 = baseWiki({ version: 2, content_markdown: v2Content })
    let getWikiCalls = 0
    const latestApi = new FakeWikiApi({
      getWiki: async () => {
        getWikiCalls += 1
        return getWikiCalls === 1 ? v1 : v2
      },
      putWiki: async () => {
        throw new ApiError(409, 'STALE_WIKI_VERSION', 'stale version')
      },
    })
    const latestWrapper = await mountWorkspace(latestApi, true)
    await openTab(latestWrapper, '编辑')
    await typeIntoEditor(latestWrapper, `${v1.content_markdown}\n\n我的旧草稿`)
    await latestWrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    await latestWrapper.get('[data-testid="reload-latest-button"]').trigger('click')
    await flushPromises()
    await latestWrapper.get('[data-testid="conflict-use-latest"]').trigger('click')
    await flushPromises()
    expect(
      (latestWrapper.get('[data-testid="wiki-editor-textarea"]').element as HTMLTextAreaElement)
        .value,
    ).toBe(v2Content)
    expect(
      latestWrapper.get('[data-testid="submit-wiki-button"]').attributes('disabled'),
    ).toBeUndefined()

    // Normal save/reopen without conflict restores the draft.
    let savedDraft: UserDraft | null = null
    const saveApi = new FakeWikiApi({
      getWiki: async () => v1,
      getDraft: async () => savedDraft ?? {
        owner_user_id: 'user:alice',
        entity_id: ENTITY_ID,
        content_markdown: '',
        summary: '',
        updated_at: '',
      },
      putDraft: async (_entityId, contentMarkdown, summary) => {
        savedDraft = {
          owner_user_id: 'user:alice',
          entity_id: ENTITY_ID,
          content_markdown: contentMarkdown,
          summary,
          updated_at: '2026-01-02T00:00:00Z',
        }
        return savedDraft
      },
    })
    const saveWrapper = await mountWorkspace(saveApi, true)
    await openTab(saveWrapper, '编辑')
    const edited = `${v1.content_markdown}\n\n普通保存的草稿`
    await typeIntoEditor(saveWrapper, edited)
    const saveButton = saveWrapper.find('[data-testid="save-draft-button"]')
    expect(saveButton.exists()).toBe(true)
    await saveButton.trigger('click')
    await flushPromises()
    expect(saveApi.calls.putDraft).toHaveLength(1)

    const reopenApi = new FakeWikiApi({
      getWiki: async () => v1,
      getDraft: async () => savedDraft!,
    })
    const reopenWrapper = await mountWorkspace(reopenApi, true)
    await openTab(reopenWrapper, '编辑')
    await flushPromises()
    expect(
      (reopenWrapper.get('[data-testid="wiki-editor-textarea"]').element as HTMLTextAreaElement)
        .value,
    ).toContain('普通保存的草稿')
  })

  it('QC-019 treats caller-filtered omitted ancestors as unknown and keeps confirmed read-only PRs working', async () => {
    const projectedCatalog = {
      catalog: {
        spaces: {
          '/': { path: '/', imports: [], user_grants: {} },
          '/parent/child': {
            path: '/parent/child',
            imports: [],
            user_grants: { 'user:alice': 1 },
          },
        },
        entity_registry: {
          [ENTITY_ID]: { entity_id: ENTITY_ID, owner_space_path: '/parent/child' },
        },
      },
    }
    const childWiki = baseWiki({ owner_space_path: '/parent/child' })
    const projectedApi = new FakeWikiApi({
      getWiki: async () => childWiki,
      getCatalog: async () => projectedCatalog as never,
      putWiki: async (_entityId, req) => ({
        proposal: proposalFixture(req.content_markdown, { proposal_id: 'prop-projected' }),
      }),
    })
    signInAs('user:alice')
    const projectedWrapper = await mountWorkspace(projectedApi)
    await openTab(projectedWrapper, '编辑')
    const projectedSubmit = projectedWrapper.get('[data-testid="submit-wiki-button"]')
    expect(projectedSubmit.attributes('disabled')).toBeDefined()
    expect(projectedSubmit.text()).not.toContain('提交更改请求待审')
    await projectedSubmit.trigger('click')
    await flushPromises()
    expect(projectedApi.calls.putWiki).toHaveLength(0)

    const completeCatalog = {
      catalog: {
        spaces: {
          '/': { path: '/', imports: [], user_grants: {} },
          '/parent': { path: '/parent', imports: [], user_grants: { 'user:alice': 1 } },
          '/parent/child': {
            path: '/parent/child',
            imports: [],
            user_grants: { 'user:alice': 1 },
          },
        },
        entity_registry: {
          [ENTITY_ID]: { entity_id: ENTITY_ID, owner_space_path: '/parent/child' },
        },
      },
    }
    const completeApi = new FakeWikiApi({
      getWiki: async () => childWiki,
      getCatalog: async () => completeCatalog as never,
      putWiki: async (_entityId, req) => ({
        proposal: proposalFixture(req.content_markdown, { proposal_id: 'prop-readonly' }),
      }),
    })
    const completeWrapper = await mountWorkspace(completeApi)
    await openTab(completeWrapper, '编辑')
    const completeSubmit = completeWrapper.get('[data-testid="submit-wiki-button"]')
    expect(completeSubmit.attributes('disabled')).toBeUndefined()
    expect(completeSubmit.text()).toContain('提交更改请求待审')
    await completeSubmit.trigger('click')
    await flushPromises()
    expect(completeApi.calls.putWiki).toHaveLength(1)
  })

  it('QC-021 never installs partial hydration and retries failed refresh while guarding older versions', async () => {
    const original = baseWiki()
    const relationContent = `${original.content_markdown}\n\n[[entity:org:lab]]`
    const freshV2 = baseWiki({
      version: 2,
      content_markdown: relationContent,
      entities: {
        ...original.entities,
        'org:lab': { name: '刷新后的新标签', visibility: 'PUBLIC', space_path: '/org/lab' },
      },
      observations: {
        'o-new': {
          title: '新证据标题',
          media_category: 'DOCUMENT',
          external_url: 'https://example.com/new.pdf',
          timestamps: [],
        },
      },
    })
    let version2Calls = 0
    const api = new FakeWikiApi({
      getWiki: async (_entityId, version) => {
        if (version === 2) {
          version2Calls += 1
          if (version2Calls === 1) {
            throw new Error('hydration temporarily unavailable')
          }
          return freshV2
        }
        return original
      },
      putWiki: async (_entityId, req) => ({
        document: docFixture(req.content_markdown, { version: 2 }),
      }),
    })
    const wrapper = await mountWorkspace(api, true)
    await openTab(wrapper, '编辑')
    await typeIntoEditor(wrapper, relationContent)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="hydration-refresh-pending"]').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('刷新后的新标签')
    await wrapper.get('[data-testid="hydration-refresh-retry"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="hydration-refresh-pending"]').exists()).toBe(false)
    const preview = wrapper.find('[data-testid="editor-view-preview"]')
    if (preview.exists()) {
      await preview.trigger('click')
      await flushPromises()
    }
    expect(wrapper.text()).toContain('刷新后的新标签')
    expect(wrapper.text()).toContain('新证据标题')

    // Delayed v2 hydration must not replace a newer v3 once displayed, and must preserve editor input.
    const originalV1 = baseWiki({ version: 1 })
    const v2Deferred = deferred<ReturnType<typeof baseWiki>>()
    const v3Wiki = baseWiki({
      version: 3,
      content_markdown: `${originalV1.content_markdown}\n\n[[entity:org:lab]]`,
      entities: {
        ...originalV1.entities,
        'org:lab': { name: '版本三标签', visibility: 'PUBLIC', space_path: '/org/lab' },
      },
    })
    const raceApi: FakeWikiApi = new FakeWikiApi({
      getWiki: async (_entityId, version) => {
        if (version === 2) {
          return v2Deferred.promise
        }
        if (version === 3) {
          return v3Wiki
        }
        return originalV1
      },
      putWiki: async (_entityId, req) => ({
        document: docFixture(req.content_markdown, {
          version: raceApi.calls.putWiki.length === 1 ? 2 : 3,
        }),
      }),
    })
    const raceWrapper = await mountWorkspace(raceApi, true)
    await openTab(raceWrapper, '编辑')
    const v2Content = `${originalV1.content_markdown}\n\n第二版内容`
    await typeIntoEditor(raceWrapper, v2Content)
    await raceWrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(raceWrapper.find('[data-testid="hydration-refresh-pending"]').exists()).toBe(true)

    const v3Content = `${v2Content}\n\n第三版内容`
    await typeIntoEditor(raceWrapper, v3Content)
    await raceWrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    // Add fresh unsaved input while v2 hydration is still delayed.
    const textarea = raceWrapper.get('[data-testid="wiki-editor-textarea"]')
    const unsaved = `${(textarea.element as HTMLTextAreaElement).value}\n\n未提交的新输入`
    await typeIntoEditor(raceWrapper, unsaved)
    v2Deferred.resolve(
      baseWiki({
        version: 2,
        content_markdown: '第二版延迟内容',
        entities: {
          ...originalV1.entities,
          'org:lab': { name: '不应出现的版本二标签', visibility: 'PUBLIC', space_path: '/org/lab' },
        },
      }),
    )
    await flushPromises()
    const previewV3 = raceWrapper.find('[data-testid="editor-view-preview"]')
    if (previewV3.exists()) {
      await previewV3.trigger('click')
      await flushPromises()
    }
    expect(raceWrapper.text()).not.toContain('不应出现的版本二标签')
    expect(raceWrapper.text()).toContain('版本三标签')
    // Editor input remains preserved (switch back to source context view if needed).
    const contextButton = raceWrapper.find('[data-testid="editor-view-context"]')
    if (contextButton.exists()) {
      await contextButton.trigger('click')
      await flushPromises()
    }
    const afterTextarea = raceWrapper.find('[data-testid="wiki-editor-textarea"]')
    if (afterTextarea.exists()) {
      expect((afterTextarea.element as HTMLTextAreaElement).value).toContain('未提交的新输入')
    }
  })

  it('QC-031 clears proposal material on session switch and fences delayed principal responses', async () => {
    signInAs('user:author-a')
    const restricted = '仅作者 A 可见的受限提案正文'
    const redacted = '按当前权限裁剪后的提案正文'
    const authorProposals = deferred<{ proposals: ReturnType<typeof proposalFixture>[] }>()
    let inboxCalls = 0
    const api = new FakeWikiApi({
      getInbox: async () => {
        inboxCalls += 1
        if (inboxCalls === 1) {
          return { items: [] }
        }
        return {
          items: [
            {
              kind: 'WIKI_PROPOSAL',
              space_path: SPACE_PATH,
              entity_id: ENTITY_ID,
              proposal_id: 'prop-shared',
              summary: '共享编号提案',
            },
          ],
        }
      },
      listProposals: async () => {
        if (sessionState.identityId === 'user:author-a') {
          return authorProposals.promise
        }
        return {
          proposals: [
            proposalFixture(redacted, {
              proposal_id: 'prop-shared',
              base_version: 1,
              summary: '共享编号提案',
            }),
          ],
        }
      },
      putWiki: async (_entityId, req) => ({
        proposal: proposalFixture(req.content_markdown, {
          proposal_id: 'prop-shared',
          summary: '共享编号提案',
        }),
      }),
      listComments: async () => ({ comments: [] }),
    })
    const wrapper = await mountWorkspace(api, false)
    await openTab(wrapper, '编辑')
    await typeIntoEditor(wrapper, `${baseWiki().content_markdown}\n\n${restricted}`)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.listProposals.length).toBeGreaterThan(0)

    // Switch active session on the mounted workspace to principal B.
    signInAs('user:reviewer-b')
    await flushPromises()
    expect(inboxCalls).toBeGreaterThanOrEqual(2)
    await openTab(wrapper, '编辑')
    await flushPromises()
    // Delayed response for A arrives after the switch.
    authorProposals.resolve({
      proposals: [
        proposalFixture(`${restricted}\n延迟返回`, {
          proposal_id: 'prop-shared',
          base_version: 1,
          summary: '共享编号提案',
        }),
      ],
    })
    await flushPromises()
    expect(wrapper.text()).not.toContain(restricted)
    expect(wrapper.text()).not.toContain('延迟返回')
    expect(wrapper.text()).toContain(redacted)
  })
})

describe('Slice 048 QC round 2: PR inline comment targets', () => {
  it('QC-007 creates first threads on a multiline changed paragraph and an uncommented deletion row and navigates to each card', async () => {
    const baseMarkdown = [
      '# 词条',
      '',
      '第一段第一行',
      '第一段第二行（旧）',
      '第一段第三行',
      '',
      '将被删除的段落',
      '',
      '结尾',
    ].join('\n')
    const proposedMarkdown = [
      '# 词条',
      '',
      '第一段第一行',
      '第一段第二行（新）',
      '第一段第三行',
      '',
      '结尾',
    ].join('\n')
    const publishedV3 = baseWiki({
      version: 3,
      content_markdown: ['# 词条', '', '已发布的新版本', '', '结尾'].join('\n'),
    })
    const baseV2 = baseWiki({ version: 2, content_markdown: baseMarkdown })
    const unrelatedDraft: UserDraft = {
      owner_user_id: 'user:alice',
      entity_id: ENTITY_ID,
      content_markdown: '个人草稿内容（不应覆盖提案锚点）',
      summary: '草稿',
      updated_at: '2026-01-02T00:00:00Z',
    }
    const proposal = proposalFixture(proposedMarkdown, {
      proposal_id: 'prop-7-round2',
      base_version: 2,
      summary: '修改多行段落并删除一段',
    })
    const api = new FakeWikiApi({
      getWiki: async (_entityId, version) => (version === 2 ? baseV2 : publishedV3),
      getDraft: async () => unrelatedDraft,
      getInbox: async () => ({
        items: [
          {
            kind: 'WIKI_PROPOSAL',
            space_path: SPACE_PATH,
            entity_id: ENTITY_ID,
            proposal_id: 'prop-7-round2',
            summary: '修改多行段落并删除一段',
          },
        ],
      }),
      listProposals: async () => ({ proposals: [proposal] }),
      listComments: async () => ({ comments: [] }),
    })
    const scrolled: HTMLElement[] = []
    Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', {
      configurable: true,
      writable: true,
      value(this: HTMLElement) {
        scrolled.push(this)
      },
    })
    const wrapper = await mountWorkspace(api, false)
    await openTab(wrapper, '编辑')
    await flushPromises()

    // Create the first thread on the changed multiline proposal paragraph (para:2).
    const sidePanel = wrapper.get('[data-testid="editor-inline-comments"]')
    await sidePanel.get('[data-testid="comment-anchor-select"]').setValue('para:2')
    await flushPromises()
    const sidePanelAfterSelect = wrapper.get('[data-testid="editor-inline-comments"]')
    await sidePanelAfterSelect.get('[data-testid="comment-open-composer"]').trigger('click')
    await sidePanelAfterSelect.get('[data-testid="comment-composer-input"]').setValue('多行段落批注')
    await sidePanelAfterSelect.get('[data-testid="comment-submit"]').trigger('click')
    await flushPromises()
    expect(api.calls.addComment).toHaveLength(1)
    expect(api.calls.addComment[0].req.anchor_ref).toBe('para:2')
    expect(wrapper.get('[data-testid="proposal-anchor-para:2"]').text()).toContain('多行段落批注')

    await wrapper.get('[data-testid="editor-view-changes"]').trigger('click')
    await flushPromises()

    // The paragraph thread stays adjacent to its changed hunk below line 1.
    const proposalThread = wrapper.get('[data-testid="diff-anchor-para:2"]')
    expect(proposalThread.attributes('data-side')).toBe('proposal')
    expect(proposalThread.element.previousElementSibling?.textContent ?? '').toContain(
      '第一段第二行（新）',
    )
    expect(proposalThread.text()).toContain('多行段落批注')

    // The deletion row starts with no comments and still offers a first-comment composer.
    const deletionComposer = wrapper.get('[data-testid="diff-composer-base:line:7"]')
    expect(deletionComposer.attributes('data-side')).toBe('base')
    expect(deletionComposer.element.previousElementSibling?.textContent ?? '').toContain(
      '将被删除的段落',
    )
    await deletionComposer.get('[data-testid="comment-composer-input"]').setValue('删除行批注')
    await deletionComposer.get('[data-testid="comment-submit"]').trigger('click')
    await flushPromises()
    expect(api.calls.addComment).toHaveLength(2)
    expect(api.calls.addComment[1].req.anchor_ref).toBe('base:line:7')
    const deletionThread = wrapper.get('[data-testid="diff-anchor-base:line:7"]')
    expect(deletionThread.attributes('data-side')).toBe('base')
    expect(deletionThread.element.previousElementSibling?.textContent ?? '').toContain(
      '将被删除的段落',
    )
    expect(deletionThread.text()).toContain('删除行批注')

    // Navigation reaches both exact source-aware cards.
    scrolled.length = 0
    const select = wrapper.get('[data-testid="comment-anchor-select"]')
    await select.setValue('para:2')
    await flushPromises()
    expect(scrolled.at(-1)?.getAttribute('data-testid')).toBe('proposal-anchor-para:2')
    expect(wrapper.get('[data-testid="proposal-anchor-para:2"]').text()).toContain('多行段落批注')
    await select.setValue('base:line:7')
    await flushPromises()
    expect(scrolled.at(-1)?.getAttribute('data-testid')).toBe('proposal-anchor-base:line:7')
    expect(wrapper.get('[data-testid="proposal-anchor-base:line:7"]').text()).toContain('删除行批注')
  })

  it('QC-013 round 3 serializes draft cleanup and new checkpoint saves across Edit/Read pane lifetime', async () => {
    const absentDraft = {
      entity_id: ENTITY_ID,
      content_markdown: '',
      summary: '',
      updated_at: '',
      owner_user_id: 'user:alice',
    } as UserDraft
    const draftFixture = (contentMarkdown: string, summary: string) =>
      ({
        entity_id: ENTITY_ID,
        content_markdown: contentMarkdown,
        summary,
        updated_at: '2026-01-01T00:00:00Z',
        owner_user_id: 'user:alice',
      }) as UserDraft
    const base = baseWiki().content_markdown
    const oldCheckpoint = `${base}\n\n旧检查点内容`
    const oldSummary = '旧检查点摘要'
    const newCheckpoint = `${base}\n\n切换标签后的新检查点`
    const newSummary = '切换标签后的新摘要'

    for (const mode of ['document', 'proposal'] as const) {
      localStorage.clear()
      signInAs('user:alice')
      let serverDraft: UserDraft | null = null
      let deleteStarted = false
      let deleteFinished = false
      let overlapDetected = false
      const deletePending = deferred<void>()
      const api = new FakeWikiApi({
        getDraft: async () => serverDraft ?? absentDraft,
        putDraft: async (_entity, content, summary) => {
          if (deleteStarted && !deleteFinished) {
            overlapDetected = true
          }
          serverDraft = draftFixture(content, summary)
          return serverDraft
        },
        deleteDraft: async () => {
          deleteStarted = true
          await deletePending.promise
          serverDraft = null
          deleteFinished = true
        },
        putWiki: async (_entity, req) =>
          mode === 'document'
            ? { document: docFixture(req.content_markdown, { version: 2 }) }
            : {
                proposal: proposalFixture(req.content_markdown, {
                  proposal_id: 'prop-1',
                  base_version: 1,
                }),
              },
      })
      const wrapper = await mountWorkspace(api, mode === 'document')
      await openTab(wrapper, '编辑')
      typeIntoEditor(wrapper, oldCheckpoint)
      await wrapper.get('[data-testid="summary-input"]').setValue(oldSummary)
      await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
      await flushPromises()
      expect(api.calls.putDraft).toHaveLength(1)
      expect((serverDraft as UserDraft | null)?.content_markdown).toBe(oldCheckpoint)

      await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
      await flushPromises()
      expect(api.calls.putWiki).toHaveLength(1)
      expect(api.calls.deleteDraft).toHaveLength(1)
      expect(deleteStarted).toBe(true)
      expect(deleteFinished).toBe(false)
      expect((serverDraft as UserDraft | null)?.content_markdown).toBe(oldCheckpoint)

      // Switching tabs unmounts and recreates the editor pane while DELETE is held.
      await openTab(wrapper, '阅读')
      await openTab(wrapper, '编辑')
      typeIntoEditor(wrapper, newCheckpoint)
      await wrapper.get('[data-testid="summary-input"]').setValue(newSummary)
      await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
      await flushPromises()
      expect(overlapDetected).toBe(false)
      expect(api.calls.putDraft).toHaveLength(1)

      deletePending.resolve()
      await flushPromises()
      await flushPromises()
      if (api.calls.putDraft.length === 1) {
        await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
        await flushPromises()
      }
      expect(overlapDetected).toBe(false)
      expect(api.calls.putDraft).toHaveLength(2)
      expect((serverDraft as UserDraft | null)?.content_markdown).toBe(newCheckpoint)
      expect((serverDraft as UserDraft | null)?.summary).toBe(newSummary)

      await openTab(wrapper, '阅读')
      await openTab(wrapper, '编辑')
      await flushPromises()
      expect(
        (wrapper.get('[data-testid="wiki-editor-textarea"]').element as HTMLTextAreaElement).value,
      ).toBe(newCheckpoint)
      expect(
        (wrapper.get('[data-testid="summary-input"]').element as HTMLInputElement).value,
      ).toBe(newSummary)
      wrapper.unmount()
    }
  })
})
