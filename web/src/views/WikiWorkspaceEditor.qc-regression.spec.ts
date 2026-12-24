import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { WikiDocument, WikiProposal } from '../api/wiki'
import { resetSessionState } from '../api/session'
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

describe('Slice 048 QC regression: workspace wiring', () => {
  it('QC-006 adopts the returned PR proposal ID and posts comments to the explicit PR', async () => {
    const api = new FakeWikiApi({
      getInbox: async () => ({ items: [] }),
      putWiki: async (_entityId, req) => ({
        proposal: proposalFixture(req.content_markdown, { proposal_id: 'prop-new' }),
      }),
      listComments: async () => ({ comments: [] }),
      addComment: async (targetId, req) =>
        makeComment({
          comment_id: 'c-new',
          target_id: targetId,
          anchor_ref: req.anchor_ref ?? undefined,
          body: req.body,
        }),
    })
    const wrapper = await mountWorkspace(api, false)
    await openTab(wrapper, '编辑')
    await typeIntoEditor(wrapper, `${baseWiki().content_markdown}\n\n非管理员提议内容`)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(api.calls.putWiki).toHaveLength(1)
    expect(wrapper.find('[data-testid="proposal-selector"]').exists()).toBe(true)
    expect(
      (wrapper.get('[data-testid="proposal-select"]').element as HTMLSelectElement).value,
    ).toBe('prop-new')

    const openComposer = wrapper.find('[data-testid="comment-open-composer"]')
    expect(openComposer.exists()).toBe(true)
    await openComposer.trigger('click')
    await wrapper.get('[data-testid="comment-composer-input"]').setValue('立刻批注')
    await wrapper.get('[data-testid="comment-submit"]').trigger('click')
    await flushPromises()
    expect(api.calls.addComment).toHaveLength(1)
    expect(api.calls.addComment[0].targetId).toBe('prop-new')
  })

  it('QC-006 allows selecting an existing pending proposal as the comment target', async () => {
    const api = new FakeWikiApi({
      getInbox: async () => ({
        items: [
          {
            kind: 'WIKI_PROPOSAL',
            space_path: SPACE_PATH,
            entity_id: ENTITY_ID,
            proposal_id: 'prop-a',
            summary: '提案 A',
            proposed_markdown: baseWiki().content_markdown,
          },
          {
            kind: 'WIKI_PROPOSAL',
            space_path: SPACE_PATH,
            entity_id: ENTITY_ID,
            proposal_id: 'prop-b',
            summary: '提案 B',
            proposed_markdown: baseWiki().content_markdown,
          },
        ],
      }),
      listComments: async (targetId) => ({
        comments:
          targetId === 'prop-b'
            ? [
                makeComment({
                  comment_id: 'c-b',
                  target_id: 'prop-b',
                  anchor_ref: 'para:1',
                  body: '提案 B 的批注',
                }),
              ]
            : [],
      }),
    })
    const wrapper = await mountWorkspace(api, false)
    await openTab(wrapper, '编辑')
    const select = wrapper.get('[data-testid="proposal-select"]')
    expect(select.findAll('option')).toHaveLength(2)
    await select.setValue('prop-b')
    await flushPromises()
    expect(api.calls.listComments.some((call) => call.targetId === 'prop-b')).toBe(true)
    expect(wrapper.text()).toContain('提案 B 的批注')
  })

  it('QC-008 renders structured retract_links independently from prose changes in pending review', async () => {
    const api = new FakeWikiApi({
      getInbox: async () => ({
        items: [
          {
            kind: 'WIKI_PROPOSAL',
            space_path: SPACE_PATH,
            entity_id: ENTITY_ID,
            proposal_id: 'prop-1',
            summary: '修订正文摘要',
            retract_links: [
              {
                kind: 'LINK',
                link_id: 'lnk-1',
                reason: '关系已失效',
              },
            ],
            pending_ledger_adds: [
              {
                kind: 'LINK',
                predicate: 'partners',
                target_entity_id: 'org:lab',
                reason: '新增关系',
              },
            ],
          },
        ],
      }),
    })
    const wrapper = await mountWorkspace(api, false)
    await openTab(wrapper, '待审核')
    expect(wrapper.find('[data-testid="pending-retract-links"]').exists()).toBe(true)
    const retract = wrapper.get('[data-testid="pending-retract-0"]')
    expect(retract.text()).toContain('lnk-1')
    expect(retract.text()).toContain('关系已失效')
    expect(wrapper.find('[data-testid="pending-ledger-adds"]').exists()).toBe(true)
  })

  it('QC-019 keeps submission disabled while governance permission discovery is pending or failed', async () => {
    const pendingCatalog = new Promise<never>(() => {})
    const pendingApi = new FakeWikiApi({ getCatalog: () => pendingCatalog })
    const pendingWrapper = await mountWorkspace(pendingApi)
    await openTab(pendingWrapper, '编辑')
    expect(pendingWrapper.find('[data-testid="permission-unknown-notice"]').exists()).toBe(true)
    const pendingSubmit = pendingWrapper.get('[data-testid="submit-wiki-button"]')
    expect(pendingSubmit.attributes('disabled')).toBeDefined()
    expect(pendingSubmit.text()).not.toContain('提交审查')

    const failedApi = new FakeWikiApi({
      getCatalog: async () => {
        throw new Error('catalog unavailable')
      },
    })
    const failedWrapper = await mountWorkspace(failedApi)
    await openTab(failedWrapper, '编辑')
    expect(failedWrapper.find('[data-testid="permission-unknown-notice"]').exists()).toBe(true)
    expect(
      failedWrapper.get('[data-testid="submit-wiki-button"]').attributes('disabled'),
    ).toBeDefined()
  })

  it('QC-021 refreshes authorized hydration from GET Wiki after a successful direct commit', async () => {
    const original = baseWiki()
    const newContent = `${original.content_markdown}\n\n[[entity:org:lab]]`
    const freshWiki = baseWiki({
      version: 2,
      content_markdown: newContent,
      entities: {
        ...original.entities,
        'org:lab': {
          name: '新实验室',
          visibility: 'PUBLIC',
          space_path: '/org/lab',
        },
      },
    })
    const api = new FakeWikiApi({
      getWiki: async (_entityId, version) => (version === 2 ? freshWiki : original),
      putWiki: async (_entityId, req) => ({
        document: docFixture(req.content_markdown, { version: 2 }),
      }),
    })
    const wrapper = await mountWorkspace(api, true)
    await openTab(wrapper, '编辑')
    await typeIntoEditor(wrapper, newContent)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(api.calls.getWiki.some((call) => call.version === 2)).toBe(true)
    await wrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('新实验室')
  })
})
