import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h, type PropType } from 'vue'
import {
  RouterView,
  createMemoryHistory,
  type RouteLocationNormalizedLoaded,
} from 'vue-router'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { ApiError } from '../api/client'
import { resetSessionState, sessionState } from '../api/session'
import type { InboxItem, WikiApi } from '../api/wiki'
import { baseWiki, trackMounted } from '../components/wiki/editorTestHarness'
import { createEryaRouter } from '../router'
import { resetTelemetryState } from '../stores/telemetry'
import {
  ENTITY_ID,
  SPACE_PATH,
  cleanupMounted,
  draft,
  importRow,
  makeCatalog,
  makeReviewApi,
  mountInbox,
  mountWorkspace,
  openInboxTab,
  openWorkspacePendingTab,
  peerItem,
  proposal,
  wikiItem,
} from './reviewInboxHarness'

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

const RouterHost = defineComponent({
  props: {
    api: { type: Object as PropType<WikiApi>, required: true },
    canGovern: { type: Boolean, default: true },
  },
  setup(props) {
    return () =>
      h(RouterView, null, {
        default: ({ Component, route }: { Component: any; route: RouteLocationNormalizedLoaded }) => {
          if (!Component) return null
          if (route.path === '/inbox') {
            return h(Component, {
              api: props.api,
              spacePath: typeof route.query.space === 'string' ? route.query.space : undefined,
              entityId: typeof route.query.entity_id === 'string' ? route.query.entity_id : undefined,
              initialTab: typeof route.query.tab === 'string' ? route.query.tab : undefined,
            })
          }
          return h(Component, { api: props.api, canGovern: props.canGovern })
        },
      })
  },
})

async function mountRouterHost(api: WikiApi, path: string, options: { canGovern?: boolean } = {}) {
  const router = createEryaRouter(createMemoryHistory())
  await router.push(path)
  await router.isReady()
  const wrapper = mount(RouterHost, {
    props: { api, canGovern: options.canGovern ?? true },
    global: { plugins: [router] },
    attachTo: document.body,
  })
  trackMounted(wrapper)
  await flushPromises()
  return { wrapper, router }
}

beforeEach(() => {
  cleanupMounted()
  resetSessionState()
  resetTelemetryState()
  localStorage.clear()
  sessionState.principalKind = 'HUMAN'
  sessionState.identityId = 'user:reviewer'
})

afterEach(() => {
  cleanupMounted()
})

describe('Review Inbox QC regression repairs', () => {
  it('QC-001 discards a delayed dry-run for a different rollback selector and requires a fresh preview', async () => {
    const pendingA = deferred<any>()
    let rollbackCall = 0
    const { api, calls } = makeReviewApi({
      rollbackBot: async (req) => {
        rollbackCall += 1
        if (rollbackCall === 1) return pendingA.promise
        return { accepted: true, result: { tombstone_count: req.req.batch_id === 'batch-B' ? 2 : 5 } }
      },
    })
    const wrapper = await mountInbox(api, { spacePath: '/org/research', initialTab: 'rollback' })
    await wrapper.get('[data-testid="rollback-agent"]').setValue('agent:rogue')
    await wrapper.get('[data-testid="rollback-batch"]').setValue('batch-A')
    await wrapper.get('[data-testid="preview-button"]').trigger('click')
    await flushPromises()
    expect(calls.rollbackBot).toHaveLength(1)
    expect(calls.rollbackBot[0]).toMatchObject({
      space_path: '/org/research',
      req: {
        agent_identity: 'agent:rogue',
        batch_id: 'batch-A',
        dry_run: true,
      },
    })

    await wrapper.get('[data-testid="rollback-batch"]').setValue('batch-B')
    pendingA.resolve({ accepted: true, result: { tombstone_count: 5 } })
    await flushPromises()

    expect(wrapper.find('[data-testid="rollback-preview-result"]').exists()).toBe(false)
    await wrapper.get('[data-testid="rollback-reason"]').setValue('污染数据回退')
    await flushPromises()
    expect(wrapper.get('[data-testid="commit-button"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="commit-button"]').trigger('click')
    await flushPromises()
    expect(calls.rollbackBot).toHaveLength(1)

    await wrapper.get('[data-testid="preview-button"]').trigger('click')
    await flushPromises()
    expect(calls.rollbackBot).toHaveLength(2)
    expect(calls.rollbackBot[1].req).toMatchObject({ batch_id: 'batch-B', dry_run: true })
    const previewText = wrapper.get('[data-testid="preview-tombstone-count"]').text()
    expect(previewText).toContain('2')
    expect(previewText).toContain('账本记录')
    expect(previewText).not.toContain('断言')
    expect(wrapper.find('[data-testid="preview-affected-entities-unavailable"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="rollback-window-limitation"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="commit-button"]').attributes('disabled')).toBeUndefined()

    await wrapper.get('[data-testid="commit-button"]').trigger('click')
    await flushPromises()
    expect(calls.rollbackBot).toHaveLength(3)
    expect(calls.rollbackBot[2].req).toMatchObject({
      batch_id: 'batch-B',
      dry_run: false,
      reason: '污染数据回退',
    })
    const committedText = wrapper.get('[data-testid="rollback-committed-result"]').text()
    expect(committedText).toContain('2')
    expect(committedText).toContain('账本记录')
    expect(committedText).not.toContain('断言')
    const noticeText = wrapper.get('[data-testid="inbox-rollback-notice"]').text()
    expect(noticeText).toContain('2 条账本记录')
    expect(noticeText).not.toContain('断言')
  })

  it('QC-002 keeps SPACE_PENDING selection and actions distinct across spaces sharing pend-1', async () => {
    const rowA: InboxItem = {
      kind: 'SPACE_PENDING',
      space_path: '/a',
      pending_id: 'pend-1',
      entity_id: 'ent:a',
      summary: '目录 A 的待审变更',
      author_principal: { kind: 'USER', identity_id: 'user:alice' },
    }
    const rowB: InboxItem = {
      kind: 'SPACE_PENDING',
      space_path: '/b',
      pending_id: 'pend-1',
      entity_id: 'ent:b',
      summary: '目录 B 的待审变更',
      author_principal: { kind: 'USER', identity_id: 'user:alice' },
    }
    const { api, calls } = makeReviewApi({
      getInbox: async () => ({ items: [rowA, rowB] }),
    })
    const wrapper = await mountInbox(api)
    await wrapper.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="inspector-summary"]').text()).toContain('目录 B 的待审变更')
    await wrapper.get('[data-testid="review-comment"]').setValue('同意目录 B 变更')
    await flushPromises()
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()
    expect(calls.reviewPending).toHaveLength(1)
    expect(calls.reviewPending[0]).toEqual({
      pendingId: 'pend-1',
      req: { space_path: '/b', approve: true, comment: '同意目录 B 变更' },
    })
  })

  it('QC-003 locks actions during refresh and clears the comment when a link version changes', async () => {
    const refresh = deferred<{ items: InboxItem[] }>()
    let inboxCall = 0
    const { api, calls } = makeReviewApi({
      getInbox: async () => {
        inboxCall += 1
        if (inboxCall === 1) {
          return {
            items: [
              peerItem({
                kind: 'PEER_LINK_TARGET',
                link_id: 'link-t',
                version: 2,
                predicate: 'invests_in',
                space_path: '/org/target',
              }),
            ],
          }
        }
        return refresh.promise
      },
      reviewLink: async () => ({}),
    })
    const wrapper = await mountInbox(api)
    await wrapper.get('[data-testid="review-comment"]').setValue('基于 v2 的批注')
    await flushPromises()
    expect(wrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeUndefined()

    await wrapper.get('[data-testid="approval-refresh"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-testid="reject-button"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()
    expect(calls.reviewLink).toHaveLength(0)

    refresh.resolve({
      items: [
        peerItem({
          kind: 'PEER_LINK_TARGET',
          link_id: 'link-t',
          version: 3,
          predicate: 'partners',
          space_path: '/org/target',
        }),
      ],
    })
    await flushPromises()
    expect((wrapper.get('[data-testid="review-comment"]').element as HTMLTextAreaElement).value).toBe('')
    expect(wrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()
    expect(calls.reviewLink).toHaveLength(0)

    await wrapper.get('[data-testid="review-comment"]').setValue('基于 v3 的新批注')
    await flushPromises()
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()
    expect(calls.reviewLink).toHaveLength(1)
    expect(calls.reviewLink[0]).toEqual({
      linkId: 'link-t',
      req: { side: 'TARGET', expected_version: 3, approve: true, comment: '基于 v3 的新批注' },
    })
  })

  it('QC-004 binds link and proposal evidence to the selected item in both mounts', async () => {
    const audioObs = {
      title: '现场录音',
      media_category: 'AUDIO',
      blob_id: 'blob-audio',
      timestamps: [],
    }
    const docObs = {
      title: '外部文档',
      media_category: 'LINK',
      external_url: 'https://example.com/doc',
      timestamps: [],
    }
    const propObs = {
      title: '提案依据',
      media_category: 'DOCUMENT',
      external_url: 'https://example.com/proposal-evidence.pdf',
      timestamps: [],
    }
    const unrelatedObs = {
      title: '无关录音',
      media_category: 'AUDIO',
      blob_id: 'blob-unrelated',
      timestamps: [],
    }
    const sharedEndpoints = {
      source: { entity_id: 'person:source', space_path: '/org/source', name: '源实体' },
      target: { entity_id: 'org:target', space_path: '/org/target', name: '目标实体' },
    }
    const wikiMarkdown = [
      '# 关联依据',
      '',
      '录音 [[claim:funded(self, org:lab)#clm:clm-audio@obs:obs-audio|录音依据]]。',
      '',
      '文档 [[claim:cites(self, org:lab)#clm:clm-doc@obs:obs-doc|文档依据]]。',
      '',
      '无关 [[obs:obs-unrelated|无关录音]]。',
    ].join('\n')
    const catalog = makeCatalog({
      spacePath: SPACE_PATH,
      peerLinks: {
        'link-audio': {
          link_id: 'link-audio',
          source_space_path: '/org/source',
          source_entity_id: 'person:source',
          target_space_path: '/org/target',
          target_entity_id: 'org:target',
          predicate: 'invests_in',
          status: 'PENDING',
          version: 2,
          evidence_origin_space: '/org/source',
          evidence_claim_id: 'clm-audio',
        },
        'link-doc': {
          link_id: 'link-doc',
          source_space_path: '/org/source',
          source_entity_id: 'person:source',
          target_space_path: '/org/target',
          target_entity_id: 'org:target',
          predicate: 'invests_in',
          status: 'PENDING',
          version: 2,
          evidence_origin_space: '/org/source',
          evidence_claim_id: 'clm-doc',
        },
        'link-unavailable': {
          link_id: 'link-unavailable',
          source_space_path: '/org/source',
          source_entity_id: 'person:source',
          target_space_path: '/org/target',
          target_entity_id: 'org:target',
          predicate: 'invests_in',
          status: 'PENDING',
          version: 2,
          evidence_origin_space: '/org/source',
          evidence_claim_id: 'clm-missing',
        },
      },
    })
    const { api } = makeReviewApi({
      getCatalog: async () => catalog,
      getWiki: async (entityId) => {
        if (entityId === 'person:source' || entityId === 'org:target') {
          return baseWiki({
            entity_id: entityId,
            owner_space_path: entityId === 'person:source' ? '/org/source' : '/org/target',
            observations: {
              'obs-audio': audioObs,
              'obs-doc': docObs,
              'obs-unrelated': unrelatedObs,
            },
            content_markdown: wikiMarkdown,
          })
        }
        return baseWiki({
          entity_id: entityId,
          observations: { 'obs-prop': propObs, 'obs-unrelated': unrelatedObs },
          content_markdown: '[[obs:obs-prop|提案依据]] [[obs:obs-unrelated|无关录音]]',
        })
      },
      listProposals: async () => ({
        proposals: [
          proposal({
            proposal_id: 'prop-audio',
            base_version: 1,
            proposed_markdown:
              '# 新内容\n\n[[claim:funded(self, org:lab)#clm:clm-prop@obs:obs-prop|提案依据]]',
          }),
        ],
      }),
      getInbox: async () => ({
        items: [
          wikiItem({
            kind: 'WIKI_PROPOSAL',
            proposal_id: 'prop-audio',
            entity_id: ENTITY_ID,
            space_path: SPACE_PATH,
            summary: '词条提案',
          }),
          peerItem({ kind: 'PEER_LINK_SOURCE', link_id: 'link-audio', version: 2, ...sharedEndpoints }),
          peerItem({ kind: 'PEER_LINK_SOURCE', link_id: 'link-doc', version: 2, ...sharedEndpoints }),
          peerItem({
            kind: 'PEER_LINK_SOURCE',
            link_id: 'link-unavailable',
            version: 2,
            ...sharedEndpoints,
          }),
        ],
      }),
    })

    const inbox = await mountInbox(api)
    await flushPromises()
    await flushPromises()
    expect(inbox.find('[data-observation-id="obs-prop"]').exists()).toBe(true)
    expect(inbox.find('[data-observation-id="obs-unrelated"]').exists()).toBe(false)
    expect(inbox.find('[data-observation-id="obs-audio"]').exists()).toBe(false)

    await inbox.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(inbox.find('[data-observation-id="obs-audio"]').exists()).toBe(true)
    expect(inbox.find('[data-testid="evidence-section"] audio').exists()).toBe(true)
    expect(inbox.find('[data-observation-id="obs-doc"]').exists()).toBe(false)
    expect(inbox.find('[data-observation-id="obs-unrelated"]').exists()).toBe(false)

    await inbox.get('[data-testid="inbox-item-2"] button').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(inbox.find('[data-observation-id="obs-doc"]').exists()).toBe(true)
    const link = inbox.get('[data-testid="evidence-section"] a')
    expect(link.attributes('href')).toBe('https://example.com/doc')
    expect(link.attributes('rel')).toContain('noopener')
    expect(inbox.find('[data-observation-id="obs-audio"]').exists()).toBe(false)
    expect(inbox.find('[data-observation-id="obs-unrelated"]').exists()).toBe(false)

    await inbox.get('[data-testid="inbox-item-3"] button').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(inbox.find('[data-testid="evidence-unavailable"]').exists()).toBe(true)
    expect(inbox.find('[data-observation-id]').exists()).toBe(false)

    const workspace = await mountWorkspace(api)
    await openWorkspacePendingTab(workspace)
    await flushPromises()
    await flushPromises()
    expect(workspace.find('[data-observation-id="obs-prop"]').exists()).toBe(true)
    expect(workspace.find('[data-observation-id="obs-unrelated"]').exists()).toBe(false)

    await workspace.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(workspace.find('[data-observation-id="obs-audio"]').exists()).toBe(true)
    expect(workspace.find('[data-testid="evidence-section"] audio').exists()).toBe(true)
    expect(workspace.find('[data-observation-id="obs-doc"]').exists()).toBe(false)
    expect(workspace.find('[data-observation-id="obs-unrelated"]').exists()).toBe(false)

    await workspace.get('[data-testid="inbox-item-2"] button').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(workspace.find('[data-observation-id="obs-doc"]').exists()).toBe(true)
    const wsLink = workspace.get('[data-testid="evidence-section"] a')
    expect(wsLink.attributes('href')).toBe('https://example.com/doc')
    expect(wsLink.attributes('rel')).toContain('noopener')
    expect(workspace.find('[data-observation-id="obs-audio"]').exists()).toBe(false)
    expect(workspace.find('[data-observation-id="obs-unrelated"]').exists()).toBe(false)

    await workspace.get('[data-testid="inbox-item-3"] button').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(workspace.find('[data-testid="evidence-unavailable"]').exists()).toBe(true)
    expect(workspace.find('[data-observation-id]').exists()).toBe(false)
  })

  it('QC-004 binds link evidence to the evidence origin space in both mounts', async () => {
    const audioObs = {
      title: '来源录音',
      media_category: 'AUDIO',
      blob_id: 'blob-origin-audio',
      timestamps: [],
    }
    const docObs = {
      title: '另一目录文档',
      media_category: 'LINK',
      external_url: 'https://example.com/other-space-doc',
      timestamps: [],
    }
    const catalog = makeCatalog({
      spacePath: SPACE_PATH,
      peerLinks: {
        'link-origin': {
          link_id: 'link-origin',
          source_space_path: '/a',
          source_entity_id: 'ent:e',
          target_space_path: '/b',
          target_entity_id: 'ent:f',
          predicate: 'funded',
          status: 'PENDING',
          version: 2,
          evidence_origin_space: '/a',
          evidence_claim_id: 'claim-1',
        },
      },
    })
    const endpoints = {
      source: { entity_id: 'ent:e', space_path: '/a', name: '来源条目' },
      target: { entity_id: 'ent:f', space_path: '/b', name: '目标条目' },
    }
    const makeApi = (originHasBinding: boolean) => {
      const fetched: string[] = []
      const { api } = makeReviewApi({
        getCatalog: async () => catalog,
        getWiki: async (entityId) => {
          fetched.push(entityId)
          if (entityId === 'ent:e') {
            return baseWiki({
              entity_id: 'ent:e',
              owner_space_path: '/a',
              observations: { 'obs-audio': audioObs, 'obs-doc': docObs },
              content_markdown: originHasBinding
                ? '来源 [[claim:funded(self, org:lab)#clm:claim-1@obs:obs-audio|来源录音]]'
                : '# 来源目录没有对应声明',
            })
          }
          return baseWiki({
            entity_id: 'ent:f',
            owner_space_path: '/b',
            observations: { 'obs-audio': audioObs, 'obs-doc': docObs },
            content_markdown: '目标 [[claim:funded(self, org:lab)#clm:claim-1@obs:obs-doc|另一目录文档]]',
          })
        },
        getInbox: async () => ({
          items: [
            peerItem({
              kind: 'PEER_LINK_SOURCE',
              link_id: 'link-origin',
              version: 2,
              ...endpoints,
            }),
          ],
        }),
      })
      return { api, fetched }
    }

    const boundInbox = makeApi(true)
    const inbox = await mountInbox(boundInbox.api)
    await flushPromises()
    await flushPromises()
    await flushPromises()
    expect(inbox.find('[data-observation-id="obs-audio"]').exists()).toBe(true)
    expect(inbox.find('[data-testid="evidence-section"] audio').exists()).toBe(true)
    expect(inbox.find('[data-observation-id="obs-doc"]').exists()).toBe(false)
    expect(boundInbox.fetched).toContain('ent:e')
    expect(boundInbox.fetched).not.toContain('ent:f')

    const boundWorkspace = makeApi(true)
    const workspace = await mountWorkspace(boundWorkspace.api)
    await openWorkspacePendingTab(workspace)
    await flushPromises()
    await flushPromises()
    await flushPromises()
    expect(workspace.find('[data-observation-id="obs-audio"]').exists()).toBe(true)
    expect(workspace.find('[data-testid="evidence-section"] audio').exists()).toBe(true)
    expect(workspace.find('[data-observation-id="obs-doc"]').exists()).toBe(false)
    expect(boundWorkspace.fetched).toContain('ent:e')
    expect(boundWorkspace.fetched).not.toContain('ent:f')

    const unboundInbox = makeApi(false)
    const inboxUnbound = await mountInbox(unboundInbox.api)
    await flushPromises()
    await flushPromises()
    await flushPromises()
    expect(inboxUnbound.find('[data-testid="evidence-unavailable"]').exists()).toBe(true)
    expect(inboxUnbound.find('[data-observation-id]').exists()).toBe(false)
    expect(inboxUnbound.find('[data-testid="evidence-section"] audio').exists()).toBe(false)
    expect(unboundInbox.fetched).toContain('ent:e')
    expect(unboundInbox.fetched).not.toContain('ent:f')

    const unboundWorkspace = makeApi(false)
    const workspaceUnbound = await mountWorkspace(unboundWorkspace.api)
    await openWorkspacePendingTab(workspaceUnbound)
    await flushPromises()
    await flushPromises()
    await flushPromises()
    expect(workspaceUnbound.find('[data-testid="evidence-unavailable"]').exists()).toBe(true)
    expect(workspaceUnbound.find('[data-observation-id]').exists()).toBe(false)
    expect(workspaceUnbound.find('[data-testid="evidence-section"] audio').exists()).toBe(false)
    expect(unboundWorkspace.fetched).toContain('ent:e')
    expect(unboundWorkspace.fetched).not.toContain('ent:f')
  })

  it('QC-004 distinguishes absent, unavailable and failed evidence loads', async () => {
    const absentApi = makeReviewApi({
      getCatalog: async () =>
        makeCatalog({
          spacePath: SPACE_PATH,
          peerLinks: {
            'link-none': {
              link_id: 'link-none',
              source_space_path: '/org/source',
              source_entity_id: 'person:none',
              target_space_path: '/org/target',
              target_entity_id: 'org:none',
              predicate: 'invests_in',
              status: 'PENDING',
              version: 1,
            },
          },
        }),
      getWiki: async (entityId) => baseWiki({ entity_id: entityId, observations: {} }),
      getInbox: async () => ({
        items: [
          peerItem({
            link_id: 'link-none',
            version: 1,
            source: { entity_id: 'person:none', space_path: '/org/source', name: '无依据源' },
            target: { entity_id: 'org:none', space_path: '/org/target', name: '无依据目标' },
          }),
        ],
      }),
    })
    const absent = await mountInbox(absentApi.api)
    await flushPromises()
    await flushPromises()
    expect(absent.find('[data-testid="no-evidence"]').exists()).toBe(true)
    expect(absent.find('[data-testid="evidence-error"]').exists()).toBe(false)
    expect(absent.find('[data-testid="evidence-unavailable"]').exists()).toBe(false)

    const failedApi = makeReviewApi({
      getCatalog: async () =>
        makeCatalog({
          spacePath: SPACE_PATH,
          peerLinks: {
            'link-fail': {
              link_id: 'link-fail',
              source_space_path: '/org/source',
              source_entity_id: 'person:fail',
              target_space_path: '/org/target',
              target_entity_id: 'org:fail',
              predicate: 'invests_in',
              status: 'PENDING',
              version: 1,
              evidence_origin_space: '/org/source',
              evidence_claim_id: 'clm-fail',
            },
          },
        }),
      getWiki: async () => {
        throw new Error('network down')
      },
      getInbox: async () => ({
        items: [
          peerItem({
            link_id: 'link-fail',
            version: 1,
            source: { entity_id: 'person:fail', space_path: '/org/source', name: '失败源' },
            target: { entity_id: 'org:fail', space_path: '/org/target', name: '失败目标' },
          }),
        ],
      }),
    })
    const failed = await mountInbox(failedApi.api)
    await flushPromises()
    await flushPromises()
    expect(failed.find('[data-testid="evidence-error"]').exists()).toBe(true)
    expect(failed.find('[data-testid="no-evidence"]').exists()).toBe(false)
    expect(failed.find('[data-testid="evidence-loading"]').exists()).toBe(false)

    const unavailableApi = makeReviewApi({
      getCatalog: async () =>
        makeCatalog({
          spacePath: SPACE_PATH,
          peerLinks: {
            'link-unavail': {
              link_id: 'link-unavail',
              source_space_path: '/org/source',
              source_entity_id: 'person:unavail',
              target_space_path: '/org/target',
              target_entity_id: 'org:unavail',
              predicate: 'invests_in',
              status: 'PENDING',
              version: 2,
              evidence_origin_space: '/org/source',
              evidence_claim_id: 'clm-unavail',
            },
            'link-stale': {
              link_id: 'link-stale',
              source_space_path: '/org/source',
              source_entity_id: 'person:stale',
              target_space_path: '/org/target',
              target_entity_id: 'org:stale',
              predicate: 'invests_in',
              status: 'PENDING',
              version: 2,
              evidence_origin_space: '/org/source',
              evidence_claim_id: 'clm-stale',
            },
          },
        }),
      getWiki: async (entityId) =>
        baseWiki({
          entity_id: entityId,
          owner_space_path: '/org/source',
          observations: {},
          content_markdown: '# 没有对应声明',
        }),
      getInbox: async () => ({
        items: [
          peerItem({
            link_id: 'link-unavail',
            version: 2,
            source: { entity_id: 'person:unavail', space_path: '/org/source', name: '不可投影源' },
            target: { entity_id: 'org:unavail', space_path: '/org/target', name: '不可投影目标' },
          }),
          peerItem({
            link_id: 'link-stale',
            version: 3,
            source: { entity_id: 'person:stale', space_path: '/org/source', name: '过期源' },
            target: { entity_id: 'org:stale', space_path: '/org/target', name: '过期目标' },
          }),
        ],
      }),
    })
    const unavailable = await mountInbox(unavailableApi.api)
    await flushPromises()
    await flushPromises()
    expect(unavailable.find('[data-testid="evidence-unavailable"]').exists()).toBe(true)
    expect(unavailable.find('[data-testid="evidence-error"]').exists()).toBe(false)
    expect(unavailable.find('[data-testid="no-evidence"]').exists()).toBe(false)
    expect(unavailable.find('[data-observation-id]').exists()).toBe(false)

    await unavailable.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(unavailable.find('[data-testid="evidence-unavailable"]').exists()).toBe(true)
    expect(unavailable.find('[data-observation-id]').exists()).toBe(false)
  })

  it('QC-005 authorizes embedded pending items by the row review scope for a /B-only governor on a /A entity', async () => {
    sessionState.authenticated = true
    sessionState.identityId = 'user:b'
    sessionState.principalKind = 'HUMAN'
    sessionState.generation = 1
    const catalog = makeCatalog({
      spacePath: '/A',
      space: { path: '/A', imports: [], user_grants: {} },
      extraSpaces: {
        '/': { path: '/', imports: [], user_grants: {} },
        '/B': { path: '/B', imports: [], user_grants: { 'user:b': 4 } },
      },
      entityRegistry: { [ENTITY_ID]: { entity_id: ENTITY_ID, owner_space_path: '/A' } },
    })
    const targetRow = peerItem({
      kind: 'PEER_LINK_TARGET',
      link_id: 'link-b',
      version: 2,
      space_path: '/B',
      source: { entity_id: ENTITY_ID, space_path: '/A', name: '源词条' },
      target: { entity_id: 'org:b', space_path: '/B', name: '目标词条' },
    })
    const unauthorizedRow = peerItem({
      kind: 'PEER_LINK_SOURCE',
      link_id: 'link-a-unauth',
      version: 1,
      space_path: '/A',
      source: { entity_id: ENTITY_ID, space_path: '/A', name: '源词条' },
      target: { entity_id: 'org:a', space_path: '/A', name: '未授权目标' },
    })
    let inboxCalls = 0
    const { api, calls } = makeReviewApi({
      getWiki: async (entityId) => baseWiki({ entity_id: entityId, owner_space_path: '/A' }),
      getCatalog: async () => catalog,
      getInbox: async () => {
        inboxCalls += 1
        return { items: inboxCalls === 1 ? [targetRow] : [unauthorizedRow] }
      },
      reviewLink: async () => ({}),
    })
    const wrapper = await mountWorkspace(api)
    await openWorkspacePendingTab(wrapper)
    await flushPromises()
    expect(wrapper.find('[data-testid="approval-guard-message"]').exists()).toBe(false)
    await wrapper.get('[data-testid="review-comment"]').setValue('目标目录确认通过')
    await flushPromises()
    expect(wrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeUndefined()
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()
    expect(calls.reviewLink).toHaveLength(1)
    expect(calls.reviewLink[0]).toEqual({
      linkId: 'link-b',
      req: { side: 'TARGET', expected_version: 2, approve: true, comment: '目标目录确认通过' },
    })

    await flushPromises()
    expect(wrapper.get('[data-testid="approval-guard-message"]').text()).toContain('仅人类目录管理员')
    expect(wrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeDefined()
  })

  it('QC-006 Continue Editing opens the editable wiki tab with the saved draft loaded', async () => {
    const saved = draft({
      entity_id: ENTITY_ID,
      content_markdown: '# 独特草稿内容\n\n草稿正文 XYZ-123',
      summary: '草稿摘要',
    })
    const { api } = makeReviewApi({
      listDrafts: async () => ({ drafts: [saved] }),
      getDraft: async () => saved,
      getWiki: async (entityId) => baseWiki({ entity_id: entityId, owner_space_path: SPACE_PATH }),
      getInbox: async () => ({ items: [] }),
    })
    const { wrapper, router } = await mountRouterHost(api, '/inbox?tab=drafts', { canGovern: true })
    await flushPromises()
    expect(wrapper.find('[data-testid="draft-continue-0"]').exists()).toBe(true)
    await wrapper.get('[data-testid="draft-continue-0"]').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(router.currentRoute.value.path.startsWith('/wiki/')).toBe(true)
    expect(router.currentRoute.value.params.entityId).toBe(ENTITY_ID)
    expect(router.currentRoute.value.query.tab).toBeUndefined()
    expect(wrapper.get('[data-testid="tab-edit"]').attributes('aria-selected')).toBe('true')
    expect(wrapper.find('[data-testid="tab-edit-panel"]').exists()).toBe(true)
    await flushPromises()
    const textarea = wrapper.get('[data-testid="wiki-editor-textarea"]').element as HTMLTextAreaElement
    expect(textarea.value).toContain('# 独特草稿内容')
    expect(textarea.value).toContain('XYZ-123')
  })

  it('QC-007 revoked-link shortcut opens a fresh link application and hides invalid redacted shortcuts', async () => {
    const catalog = makeCatalog({
      spacePath: SPACE_PATH,
      peerLinks: {
        'link-a-visible': {
          link_id: 'link-a-visible',
          source_space_path: SPACE_PATH,
          source_entity_id: ENTITY_ID,
          target_space_path: '/org/other',
          target_entity_id: 'org:target',
          predicate: 'invests_in',
          status: 'REVOKED',
          revoke_reason: '重复',
          revoked_by_actor: 'user:alice',
          revoked_by_space: SPACE_PATH,
        },
        'link-b-opaque': {
          link_id: 'link-b-opaque',
          source_space_path: SPACE_PATH,
          source_entity_id: 'opaque:secret',
          target_space_path: '/org/other',
          target_entity_id: ENTITY_ID,
          predicate: 'partners',
          status: 'REVOKED',
          revoke_reason: '脱敏记录',
          revoked_by_actor: 'user:alice',
          revoked_by_space: SPACE_PATH,
        },
      },
    })
    const usedLinkIds = new Set<string>(['link-a-visible'])
    const { api, calls, baseCalls } = makeReviewApi({
      getCatalog: async () => catalog,
      getWiki: async (entityId) => baseWiki({ entity_id: entityId, owner_space_path: SPACE_PATH }),
      getInbox: async () => ({ items: [] }),
      listDrafts: async () => ({ drafts: [] }),
      proposeLink: async (req) => {
        if (!req.link_id || req.link_id.trim() === '' || usedLinkIds.has(req.link_id)) {
          throw new ApiError(400, 'INVALID_INPUT', 'invalid link id')
        }
        usedLinkIds.add(req.link_id)
        return {}
      },
    })
    const { wrapper, router } = await mountRouterHost(api, '/inbox?tab=revoked', { canGovern: true })
    await flushPromises()
    expect(wrapper.find('[data-testid="revoke-relaunch-0"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="revoke-relaunch-1"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="revoke-relaunch-unavailable-1"]').exists()).toBe(true)
    expect(baseCalls.revokeLink).toHaveLength(0)

    await wrapper.get('[data-testid="revoke-relaunch-0"]').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(router.currentRoute.value.path.startsWith('/wiki/')).toBe(true)
    expect(router.currentRoute.value.params.entityId).toBe(ENTITY_ID)
    expect(wrapper.find('[data-testid="link-proposal-form"]').exists()).toBe(true)
    expect((wrapper.get('[data-testid="link-proposal-source-space"]').element as HTMLInputElement).value).toBe(SPACE_PATH)
    expect((wrapper.get('[data-testid="link-proposal-source-entity"]').element as HTMLInputElement).value).toBe(ENTITY_ID)
    expect((wrapper.get('[data-testid="link-proposal-target-space"]').element as HTMLInputElement).value).toBe('/org/other')
    expect((wrapper.get('[data-testid="link-proposal-target-entity"]').element as HTMLInputElement).value).toBe('org:target')
    expect((wrapper.get('[data-testid="link-proposal-predicate"]').element as HTMLInputElement).value).toBe('invests_in')
    expect((wrapper.get('[data-testid="link-proposal-evidence-space"]').element as HTMLInputElement).value).toBe(SPACE_PATH)
    expect(calls.proposeLink).toHaveLength(0)
    expect(baseCalls.revokeLink).toHaveLength(0)

    await wrapper.get('[data-testid="link-proposal-evidence-claim"]').setValue('clm-1')
    await flushPromises()
    await wrapper.get('[data-testid="link-proposal-submit"]').trigger('click')
    await flushPromises()
    expect(calls.proposeLink).toHaveLength(1)
    const submitted = calls.proposeLink[0]
    expect(submitted.link_id).toBeTruthy()
    expect(submitted.link_id).not.toBe('link-a-visible')
    expect(usedLinkIds.has(submitted.link_id)).toBe(true)
    expect(submitted).toMatchObject({
      source_space_path: SPACE_PATH,
      source_entity_id: ENTITY_ID,
      target_space_path: '/org/other',
      target_entity_id: 'org:target',
      predicate: 'invests_in',
      evidence_origin_space: SPACE_PATH,
      evidence_claim_id: 'clm-1',
    })
    expect(Object.keys(submitted).sort()).toEqual(
      [
        'evidence_claim_id',
        'evidence_origin_space',
        'link_id',
        'predicate',
        'source_entity_id',
        'source_space_path',
        'target_entity_id',
        'target_space_path',
      ].sort(),
    )
    expect(wrapper.find('[data-testid="link-proposal-success"]').exists()).toBe(true)
    expect(baseCalls.revokeLink).toHaveLength(0)
    expect(catalog.catalog?.peer_links?.['link-a-visible']?.status).toBe('REVOKED')
  })

  it('QC-008 applies entity scope and fetches a fresh projection on revoked Refresh', async () => {
    const baseLinks = {
      'link-e1': {
        link_id: 'link-e1',
        source_space_path: SPACE_PATH,
        source_entity_id: ENTITY_ID,
        target_space_path: '/org/other',
        target_entity_id: 'org:target',
        predicate: 'invests_in',
        status: 'REVOKED',
        revoke_reason: '重复',
        revoked_by_actor: 'user:alice',
        revoked_by_space: SPACE_PATH,
      },
      'link-g1': {
        link_id: 'link-g1',
        source_space_path: '/org/other',
        source_entity_id: 'org:g',
        target_space_path: '/org/other2',
        target_entity_id: 'org:g2',
        predicate: 'secret_link_g',
        status: 'REVOKED',
        revoke_reason: '无关目录',
        revoked_by_actor: 'user:alice',
        revoked_by_space: '/org/other',
      },
    }
    const catalog1 = makeCatalog({ spacePath: SPACE_PATH, peerLinks: baseLinks })
    const catalog2 = makeCatalog({
      spacePath: SPACE_PATH,
      peerLinks: {
        ...baseLinks,
        'link-e2': {
          link_id: 'link-e2',
          source_space_path: SPACE_PATH,
          source_entity_id: ENTITY_ID,
          target_space_path: '/org/other',
          target_entity_id: 'org:target2',
          predicate: 'advises',
          status: 'REVOKED',
          revoke_reason: '新增撤回',
          revoked_by_actor: 'user:alice',
          revoked_by_space: SPACE_PATH,
        },
      },
    })
    let releaseSecond = false
    const { api } = makeReviewApi({
      getCatalog: async () => (releaseSecond ? catalog2 : catalog1),
      getInbox: async () => ({ items: [] }),
    })
    const wrapper = await mountInbox(api, {
      spacePath: SPACE_PATH,
      entityId: ENTITY_ID,
      initialTab: 'revoked',
    })
    await flushPromises()
    expect(wrapper.findAll('[data-testid^="revoked-item-"]')).toHaveLength(1)
    expect(wrapper.text()).toContain('invests_in')
    expect(wrapper.text()).not.toContain('secret_link_g')
    expect(wrapper.find('[data-testid="revoked-audit-note-0"]').exists()).toBe(true)

    releaseSecond = true
    await wrapper.get('[data-testid="revoked-refresh"]').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('[data-testid^="revoked-item-"]')).toHaveLength(2)
    expect(wrapper.text()).toContain('advises')
    expect(wrapper.text()).not.toContain('secret_link_g')
  })

  it('QC-009 clearing the embedded entity scope exposes the global queue', async () => {
    const scopedRow = wikiItem({
      kind: 'WIKI_PROPOSAL',
      proposal_id: 'prop-scoped',
      entity_id: ENTITY_ID,
      space_path: SPACE_PATH,
      summary: '本词条待审内容',
    })
    const globalRow = peerItem({
      link_id: 'link-global',
      space_path: '/org/global',
      source: { entity_id: 'ent:global', space_path: '/org/global', name: '全局待审实体' },
      target: { entity_id: 'org:global', space_path: '/org/global', name: '全局目标实体' },
    })
    const { api, baseCalls } = makeReviewApi({
      getWiki: async (entityId) => baseWiki({ entity_id: entityId, owner_space_path: SPACE_PATH }),
      getInbox: async (query) => {
        if (query?.entity_id === ENTITY_ID) return { items: [scopedRow] }
        return { items: [globalRow] }
      },
    })
    const { wrapper, router } = await mountRouterHost(
      api,
      `/wiki/${encodeURIComponent(ENTITY_ID)}`,
      { canGovern: true },
    )
    await flushPromises()
    await openWorkspacePendingTab(wrapper)
    await flushPromises()
    expect(wrapper.text()).toContain('本词条待审内容')
    expect(wrapper.find('[data-testid="scope-capsule"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="clear-scope"]').exists()).toBe(true)

    await wrapper.get('[data-testid="clear-scope"]').trigger('click')
    await flushPromises()
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/inbox')
    expect(wrapper.find('[data-testid="scope-global"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('全局待审实体')
    expect(wrapper.text()).not.toContain('本词条待审内容')
    expect(baseCalls.getInbox.some((query) => !query?.entity_id)).toBe(true)
  })

  it('QC-010 clears account-owned inbox state and discards stale reads across identity changes', async () => {
    sessionState.authenticated = true
    sessionState.identityId = 'user:a'
    sessionState.principalKind = 'HUMAN'
    sessionState.generation = 1
    const inboxA = deferred<{ items: InboxItem[] }>()
    const catalogA = deferred<any>()
    const rowA = peerItem({
      link_id: 'link-a',
      space_path: '/org/a',
      source: { entity_id: 'ent:a', space_path: '/org/a', name: 'A 私有实体' },
      target: { entity_id: 'org:a', space_path: '/org/a', name: 'A 私有目标' },
    })
    const rowB = peerItem({
      link_id: 'link-b',
      space_path: '/org/b',
      source: { entity_id: 'ent:b', space_path: '/org/b', name: 'B 可审实体' },
      target: { entity_id: 'org:b', space_path: '/org/b', name: 'B 可审目标' },
    })
    const staleCatalog = makeCatalog({
      spacePath: '/org/a',
      space: { path: '/org/a', imports: [importRow('/org/stale')] },
      extraSpaces: { '/org/b': { path: '/org/b', imports: [] } },
    })
    const freshCatalog = makeCatalog({
      spacePath: '/org/a',
      space: { path: '/org/a', imports: [] },
      extraSpaces: { '/org/b': { path: '/org/b', imports: [] } },
    })
    let catalogCalls = 0
    let inboxCalls = 0
    const { api, baseCalls } = makeReviewApi({
      getCatalog: async () => {
        catalogCalls += 1
        if (catalogCalls === 1) return catalogA.promise
        return freshCatalog
      },
      getInbox: async () => {
        inboxCalls += 1
        if (inboxCalls === 1) return inboxA.promise
        if (!sessionState.authenticated) return { items: [] }
        return { items: [rowB] }
      },
    })
    const wrapper = await mountInbox(api, { spacePath: '/org/a', initialTab: 'pending' })
    await flushPromises()
    expect(wrapper.text()).not.toContain('A 私有实体')

    sessionState.identityId = 'user:b'
    sessionState.generation = 2
    await flushPromises()
    expect(wrapper.text()).toContain('B 可审实体')
    expect(wrapper.text()).not.toContain('A 私有实体')

    inboxA.resolve({ items: [rowA] })
    catalogA.resolve(staleCatalog)
    await flushPromises()
    expect(wrapper.text()).toContain('B 可审实体')
    expect(wrapper.text()).not.toContain('A 私有实体')
    expect(baseCalls.getCatalog).toBeGreaterThanOrEqual(2)

    await openInboxTab(wrapper, 'settings')
    await flushPromises()
    expect(wrapper.find('[data-testid="settings-imports-empty"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="settings-import-row-0"]').exists()).toBe(false)

    sessionState.authenticated = false
    sessionState.identityId = ''
    sessionState.principalKind = ''
    sessionState.generation = 3
    await flushPromises()
    await openInboxTab(wrapper, 'pending')
    await flushPromises()
    expect(wrapper.text()).not.toContain('B 可审实体')
    expect(wrapper.find('[data-testid="approval-empty"]').exists()).toBe(true)
  })

  it('QC-011 reads explicit_agent_mode from the catalog and saves explicit_mode', async () => {
    const catalog = makeCatalog({
      spacePath: '/a',
      space: { path: '/a', explicit_agent_mode: 'READ_ONLY', imports: [] },
      extraSpaces: { '/b': { path: '/b', imports: [] } },
    })
    const { api, calls } = makeReviewApi({ getCatalog: async () => catalog })
    const wrapper = await mountInbox(api, { spacePath: '/a', initialTab: 'settings' })
    await flushPromises()
    expect((wrapper.get('[data-testid="settings-agent-mode"]').element as HTMLSelectElement).value).toBe('READ_ONLY')
    await wrapper.get('[data-testid="settings-save-mode"]').trigger('click')
    await flushPromises()
    expect(calls.setAgentMode).toHaveLength(1)
    expect(calls.setAgentMode[0]).toEqual({ space_path: '/a', explicit_mode: 'READ_ONLY' })

    await wrapper.get('[data-testid="scope-space-input"]').setValue('/b')
    await wrapper.get('[data-testid="scope-apply"]').trigger('click')
    await flushPromises()
    expect((wrapper.get('[data-testid="settings-agent-mode"]').element as HTMLSelectElement).value).toBe('')
    await wrapper.get('[data-testid="settings-save-mode"]').trigger('click')
    await flushPromises()
    expect(calls.setAgentMode).toHaveLength(2)
    expect(calls.setAgentMode[1]).toEqual({ space_path: '/b', explicit_mode: null })
  })

  it('QC-012 discards a delayed import conflict for a previous directory scope', async () => {
    const pending = deferred<any>()
    let importCall = 0
    const { api, calls } = makeReviewApi({
      getCatalog: async () =>
        makeCatalog({
          spacePath: '/a',
          space: { path: '/a', imports: [importRow('/org/x')] },
          extraSpaces: { '/b': { path: '/b', imports: [importRow('/org/y')] } },
        }),
      setSpaceImports: async () => {
        importCall += 1
        if (importCall === 1) return pending.promise
        return {}
      },
    })
    const wrapper = await mountInbox(api, { spacePath: '/a', initialTab: 'settings' })
    await flushPromises()
    expect((wrapper.get('[data-testid="settings-import-space-0"]').element as HTMLInputElement).value).toBe('/org/x')
    await wrapper.get('[data-testid="settings-imports-save"]').trigger('click')
    await flushPromises()
    expect(calls.setSpaceImports).toHaveLength(1)
    expect(calls.setSpaceImports[0].space_path).toBe('/a')

    await wrapper.get('[data-testid="scope-space-input"]').setValue('/b')
    await wrapper.get('[data-testid="scope-apply"]').trigger('click')
    await flushPromises()
    expect((wrapper.get('[data-testid="settings-import-space-0"]').element as HTMLInputElement).value).toBe('/org/y')

    pending.reject(
      new ApiError(409, 'PREDICATE_CONFLICT', 'predicate conflict', {
        conflicts: [{ predicate: 'partners', spaces: ['/a'] }],
      }),
    )
    await flushPromises()
    expect(wrapper.find('[data-testid="predicate-conflict-dialog"]').exists()).toBe(false)
    expect(calls.setSpaceImports).toHaveLength(1)
    expect((wrapper.get('[data-testid="settings-import-space-0"]').element as HTMLInputElement).value).toBe('/org/y')
  })

  it('QC-013 resolves an imported-vocabulary collision per import source', async () => {
    let importCall = 0
    const { api, calls } = makeReviewApi({
      getCatalog: async () =>
        makeCatalog({
          spacePath: '/consumer',
          space: { path: '/consumer', imports: [importRow('/a'), importRow('/b')] },
          extraSpaces: {
            '/a': { path: '/a', imports: [] },
            '/b': { path: '/b', imports: [] },
          },
        }),
      setSpaceImports: async () => {
        importCall += 1
        if (importCall === 1) {
          throw new ApiError(409, 'PREDICATE_CONFLICT', 'predicate conflict', {
            conflicts: [{ predicate: 'partners', spaces: ['/a', '/b'] }],
          })
        }
        return {}
      },
    })
    const wrapper = await mountInbox(api, { spacePath: '/consumer', initialTab: 'settings' })
    await flushPromises()
    await wrapper.get('[data-testid="settings-imports-save"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="predicate-conflict-dialog"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="conflict-row-0"]').text()).toContain('/a')
    expect(wrapper.get('[data-testid="conflict-row-0"]').text()).toContain('partners')
    expect(wrapper.get('[data-testid="conflict-row-1"]').text()).toContain('/b')
    expect(wrapper.get('[data-testid="conflict-row-1"]').text()).toContain('partners')
    expect(wrapper.get('[data-testid="conflict-resolve"]').attributes('disabled')).toBeDefined()

    await wrapper.get('[data-testid="conflict-alias-1"]').setValue('partners_b')
    await flushPromises()
    expect(wrapper.get('[data-testid="conflict-resolve"]').attributes('disabled')).toBeUndefined()
    await wrapper.get('[data-testid="conflict-resolve"]').trigger('click')
    await flushPromises()

    expect(calls.setSpaceImports).toHaveLength(2)
    const retry = calls.setSpaceImports[1]
    expect(retry.space_path).toBe('/consumer')
    const importA = retry.imports.find((row) => row.space_path === '/a')
    const importB = retry.imports.find((row) => row.space_path === '/b')
    const aliasesA = importA?.predicate_aliases as Record<string, string> | undefined
    const aliasesB = importB?.predicate_aliases as Record<string, string> | undefined
    expect(aliasesA?.partners).toBeUndefined()
    expect(aliasesB).toEqual({ partners: 'partners_b' })
    expect(wrapper.find('[data-testid="predicate-conflict-dialog"]').exists()).toBe(false)
  })

  it('QC-013 replaces only the originating original alias when the effective name conflicts', async () => {
    let importCall = 0
    const { api, calls } = makeReviewApi({
      getCatalog: async () =>
        makeCatalog({
          spacePath: '/consumer',
          space: {
            path: '/consumer',
            imports: [
              {
                ...importRow('/a'),
                predicate_aliases: { partners: 'shared', unrelated: 'keep' },
              },
              importRow('/b'),
            ],
          },
          extraSpaces: {
            '/a': { path: '/a', imports: [] },
            '/b': { path: '/b', imports: [] },
          },
        }),
      setSpaceImports: async () => {
        importCall += 1
        if (importCall === 1) {
          throw new ApiError(409, 'PREDICATE_CONFLICT', 'predicate conflict', {
            conflicts: [{ predicate: 'shared', spaces: ['/a', '/b'] }],
          })
        }
        return {}
      },
    })
    const wrapper = await mountInbox(api, { spacePath: '/consumer', initialTab: 'settings' })
    await flushPromises()
    await wrapper.get('[data-testid="settings-imports-save"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="predicate-conflict-dialog"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="conflict-row-0"]').text()).toContain('/a')
    expect(wrapper.get('[data-testid="conflict-row-0"]').text()).toContain('shared')
    expect(wrapper.get('[data-testid="conflict-original-label-0"]').text()).toContain('partners')
    expect(wrapper.get('[data-testid="conflict-row-1"]').text()).toContain('/b')
    expect(wrapper.find('[data-testid="conflict-original-label-1"]').exists()).toBe(false)

    await wrapper.get('[data-testid="conflict-alias-0"]').setValue('partners_a')
    await flushPromises()
    await wrapper.get('[data-testid="conflict-resolve"]').trigger('click')
    await flushPromises()

    expect(calls.setSpaceImports).toHaveLength(2)
    const retry = calls.setSpaceImports[1]
    expect(retry.space_path).toBe('/consumer')
    const importA = retry.imports.find((row) => row.space_path === '/a')
    const importB = retry.imports.find((row) => row.space_path === '/b')
    expect(importA?.predicate_aliases).toEqual({ partners: 'partners_a', unrelated: 'keep' })
    expect(importB?.predicate_aliases).toBeUndefined()
    expect(wrapper.find('[data-testid="predicate-conflict-dialog"]').exists()).toBe(false)
  })

  it('QC-014 compares a wiki proposal against its recorded base and labels unavailable Space PR details', async () => {
    const proposalRow = wikiItem({
      kind: 'WIKI_PROPOSAL',
      proposal_id: 'prop-14',
      entity_id: ENTITY_ID,
      space_path: SPACE_PATH,
      summary: '删除旧条款',
    })
    const spaceRow: InboxItem = {
      kind: 'SPACE_PENDING',
      space_path: SPACE_PATH,
      pending_id: 'pend-1',
      entity_id: ENTITY_ID,
      summary: '目录变更摘要',
      author_principal: { kind: 'USER', identity_id: 'user:alice' },
    }
    const { api, baseCalls } = makeReviewApi({
      listProposals: async () => ({
        proposals: [
          proposal({
            proposal_id: 'prop-14',
            base_version: 4,
            proposed_markdown: '# 政策\n\n保留条款\n\n新增说明',
            summary: '删除旧条款',
          }),
        ],
      }),
      getWiki: async (entityId, version) => {
        if (version === 4) {
          return baseWiki({
            entity_id: entityId,
            version: 4,
            content_markdown: '# 政策\n\n保留条款\n\n独特旧条款-REMOVE-ME',
          })
        }
        return baseWiki({
          entity_id: entityId,
          version: 5,
          content_markdown: '# 政策\n\n保留条款\n\n其他现行内容',
        })
      },
      getInbox: async () => ({ items: [proposalRow, spaceRow] }),
    })
    const wrapper = await mountInbox(api)
    await flushPromises()
    await flushPromises()
    expect(baseCalls.getWiki.some((call) => call.entityId === ENTITY_ID && call.version === 4)).toBe(true)
    const diff = wrapper.get('[data-testid="proposal-diff"]')
    expect(diff.attributes('data-mode')).toBe('full')
    const fullRemoved = wrapper.findAll('[data-testid^="proposal-diff-removed-"]')
    expect(fullRemoved.length).toBeGreaterThan(0)
    expect(fullRemoved[0].text()).toContain('独特旧条款-REMOVE-ME')
    expect(wrapper.find('[data-testid="ledger-mutations"]').exists()).toBe(true)

    await wrapper.get('[data-testid="proposal-mode-changes"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="proposal-diff"]').attributes('data-mode')).toBe('changes')
    const changesRemoved = wrapper.findAll('[data-testid^="proposal-diff-removed-"]')
    expect(changesRemoved.length).toBeGreaterThan(0)
    expect(changesRemoved[0].text()).toContain('独特旧条款-REMOVE-ME')

    await wrapper.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="space-pending-details-unavailable"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="space-pending-details-unavailable"]').text()).toContain('仅提供该目录待审项的摘要')
    expect(wrapper.find('[data-testid="proposal-diff"]').exists()).toBe(false)
  })

  it('QC-014 treats base_version 0 as an empty base without requesting version 0', async () => {
    for (const liveContent of [null, '# 政策\n\n现行无关内容-LIVE-V1']) {
      const proposalRow = wikiItem({
        kind: 'WIKI_PROPOSAL',
        proposal_id: 'prop-first',
        entity_id: ENTITY_ID,
        space_path: SPACE_PATH,
        summary: '首次创建政策',
      })
      const { api, baseCalls } = makeReviewApi({
        listProposals: async () => ({
          proposals: [
            proposal({
              proposal_id: 'prop-first',
              base_version: 0,
              proposed_markdown: '# 政策\n\n新增政策条款-POLICY-LINE',
              summary: '首次创建政策',
            }),
          ],
        }),
        getWiki: async (entityId, version) => {
          if (liveContent === null) {
            throw new ApiError(404, 'NOT_FOUND', 'not found')
          }
          return baseWiki({
            entity_id: entityId,
            version: version ?? 1,
            content_markdown: liveContent,
          })
        },
        getInbox: async () => ({ items: [proposalRow] }),
      })
      const wrapper = await mountInbox(api)
      await flushPromises()
      await flushPromises()
      await flushPromises()
      expect(baseCalls.getWiki.filter((call) => call.entityId === ENTITY_ID)).toHaveLength(0)
      expect(wrapper.get('[data-testid="proposal-diff"]').attributes('data-mode')).toBe('full')
      expect(
        wrapper
          .findAll('.proposal-diff-row--added')
          .some((row) => row.text().includes('新增政策条款-POLICY-LINE')),
      ).toBe(true)
      expect(wrapper.findAll('[data-testid^="proposal-diff-removed-"]')).toHaveLength(0)

      await wrapper.get('[data-testid="proposal-mode-changes"]').trigger('click')
      await flushPromises()
      expect(wrapper.get('[data-testid="proposal-diff"]').attributes('data-mode')).toBe('changes')
      expect(
        wrapper
          .findAll('.proposal-diff-row--added')
          .some((row) => row.text().includes('新增政策条款-POLICY-LINE')),
      ).toBe(true)
      expect(wrapper.findAll('[data-testid^="proposal-diff-removed-"]')).toHaveLength(0)
      if (liveContent !== null) {
        expect(wrapper.text()).not.toContain('现行无关内容-LIVE-V1')
      }
      cleanupMounted()
    }
  })

  it('QC-015 displays the actual modification version interval and submits it', async () => {
    const { api, calls } = makeReviewApi({
      getInbox: async () => ({
        items: [
          peerItem({
            kind: 'PEER_LINK_TARGET',
            link_id: 'link-mod',
            version: 4,
            is_modification_review: true,
            predicate: 'invests_in',
            space_path: '/org/target',
          }),
        ],
      }),
      reviewLink: async () => ({}),
    })
    const wrapper = await mountInbox(api)
    await flushPromises()
    expect(wrapper.get('[data-testid="peer-status"]').text()).toContain('v3 → v4')
    expect(wrapper.get('[data-testid="inspector-peer-status"]').text()).toContain('v3 → v4')
    await wrapper.get('[data-testid="review-comment"]').setValue('确认 v4 修改')
    await flushPromises()
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()
    expect(calls.reviewLink).toHaveLength(1)
    expect(calls.reviewLink[0].req).toEqual({
      side: 'TARGET',
      expected_version: 4,
      approve: true,
      comment: '确认 v4 修改',
    })
  })
})
