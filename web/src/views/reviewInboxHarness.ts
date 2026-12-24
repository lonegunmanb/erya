import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import type {
  CatalogEntityMeta,
  CatalogResp,
  CatalogSpaceNode,
  DraftsResp,
  InboxItem,
  PackageImport,
  PeerLinkView,
  ProposeLinkReq,
  ReviewLinkReq,
  ReviewPendingReq,
  RollbackBotHttpReq,
  RollbackBotResp,
  SetAgentModeReq,
  SetImportsReq,
  SetVaultFenceReq,
  SpaceVisibilityReq,
  UserDraft,
  WikiApi,
  WikiProposal,
  WikiReviewReq,
  WikiReviewResp,
} from '../api/wiki'
import { createEryaRouter } from '../router'
import {
  ENTITY_ID,
  FakeWikiApi,
  type FakeHandlers,
  SPACE_PATH,
  trackMounted,
} from '../components/wiki/editorTestHarness'
import ReviewInboxView from './ReviewInboxView.vue'
import WikiWorkspaceView from './WikiWorkspaceView.vue'

export { cleanupMounted, ENTITY_ID, SPACE_PATH } from '../components/wiki/editorTestHarness'

export interface ReviewApiHandlers extends FakeHandlers {
  proposeLink?: (req: ProposeLinkReq) => Promise<unknown>
  reviewLink?: (linkId: string, req: ReviewLinkReq) => Promise<unknown>
  reviewPending?: (pendingId: string, req: ReviewPendingReq) => Promise<unknown>
  reviewWikiProposal?: (proposalId: string, req: WikiReviewReq) => Promise<WikiReviewResp>
  listDrafts?: (options?: { signal?: AbortSignal }) => Promise<DraftsResp>
  rollbackBot?: (req: RollbackBotHttpReq) => Promise<RollbackBotResp>
  setSpaceVisibility?: (req: SpaceVisibilityReq) => Promise<unknown>
  setSpaceImports?: (req: SetImportsReq) => Promise<unknown>
  setAgentMode?: (req: SetAgentModeReq) => Promise<unknown>
  setVaultFence?: (req: SetVaultFenceReq) => Promise<unknown>
}

export function makeReviewApi(handlers: ReviewApiHandlers = {}) {
  const base = new FakeWikiApi(handlers)
  const calls = {
    proposeLink: [] as ProposeLinkReq[],
    reviewLink: [] as Array<{ linkId: string; req: ReviewLinkReq }>,
    reviewPending: [] as Array<{ pendingId: string; req: ReviewPendingReq }>,
    reviewWikiProposal: [] as Array<{ proposalId: string; req: WikiReviewReq }>,
    listDrafts: 0,
    rollbackBot: [] as RollbackBotHttpReq[],
    setSpaceVisibility: [] as SpaceVisibilityReq[],
    setSpaceImports: [] as SetImportsReq[],
    setAgentMode: [] as SetAgentModeReq[],
    setVaultFence: [] as SetVaultFenceReq[],
  }

  const api = Object.assign(base, {
    proposeLink: async (req: ProposeLinkReq) => {
      calls.proposeLink.push(req)
      return handlers.proposeLink ? handlers.proposeLink(req) : {}
    },
    reviewLink: async (linkId: string, req: ReviewLinkReq) => {
      calls.reviewLink.push({ linkId, req })
      return handlers.reviewLink ? handlers.reviewLink(linkId, req) : {}
    },
    reviewPending: async (pendingId: string, req: ReviewPendingReq) => {
      calls.reviewPending.push({ pendingId, req })
      return handlers.reviewPending ? handlers.reviewPending(pendingId, req) : {}
    },
    reviewWikiProposal: async (proposalId: string, req: WikiReviewReq) => {
      calls.reviewWikiProposal.push({ proposalId, req })
      return handlers.reviewWikiProposal
        ? handlers.reviewWikiProposal(proposalId, req)
        : { proposal: proposal({ proposal_id: proposalId }) }
    },
    listDrafts: async () => {
      calls.listDrafts += 1
      return handlers.listDrafts ? handlers.listDrafts() : { drafts: [] }
    },
    rollbackBot: async (req: RollbackBotHttpReq) => {
      calls.rollbackBot.push(req)
      return handlers.rollbackBot
        ? handlers.rollbackBot(req)
        : { accepted: true, result: { tombstone_count: 0 } }
    },
    setSpaceVisibility: async (req: SpaceVisibilityReq) => {
      calls.setSpaceVisibility.push(req)
      return handlers.setSpaceVisibility ? handlers.setSpaceVisibility(req) : {}
    },
    setSpaceImports: async (req: SetImportsReq) => {
      calls.setSpaceImports.push(req)
      return handlers.setSpaceImports ? handlers.setSpaceImports(req) : {}
    },
    setAgentMode: async (req: SetAgentModeReq) => {
      calls.setAgentMode.push(req)
      return handlers.setAgentMode ? handlers.setAgentMode(req) : {}
    },
    setVaultFence: async (req: SetVaultFenceReq) => {
      calls.setVaultFence.push(req)
      return handlers.setVaultFence ? handlers.setVaultFence(req) : {}
    },
  })

  return {
    api: api as unknown as WikiApi,
    calls,
    baseCalls: base.calls,
  }
}

export function peerItem(overrides: Partial<InboxItem> = {}): InboxItem {
  return {
    kind: 'PEER_LINK_SOURCE',
    space_path: '/org/source',
    entity_id: 'person:source',
    link_id: 'link-1',
    version: 1,
    predicate: 'invests_in',
    summary: '跨目录关联申请',
    source: {
      entity_id: 'person:source',
      space_path: '/org/source',
      name: '启明创投二期基金',
    },
    target: {
      entity_id: 'org:target',
      space_path: '/org/target',
      name: '浦东星河实业有限公司',
    },
    author_principal: { kind: 'USER', identity_id: 'user:alice' },
    ...overrides,
  }
}

export function wikiItem(overrides: Partial<InboxItem> = {}): InboxItem {
  return {
    kind: 'WIKI_PROPOSAL',
    space_path: SPACE_PATH,
    entity_id: ENTITY_ID,
    proposal_id: 'prop-1',
    summary: '补充合作背景',
    author_principal: { kind: 'USER', identity_id: 'user:alice' },
    unresolved_comment_count: 0,
    pending_ledger_adds: [],
    retract_links: [],
    ...overrides,
  }
}

export function proposal(overrides: Partial<WikiProposal> = {}): WikiProposal {
  return {
    proposal_id: 'prop-1',
    entity_id: ENTITY_ID,
    base_version: 1,
    proposed_markdown: '# 新版正文\n\n补充合作背景。',
    retract_links: [],
    pending_ledger_adds: [],
    summary: '补充合作背景',
    status: 'PENDING',
    created_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

export function draft(overrides: Partial<UserDraft> = {}): UserDraft {
  return {
    owner_user_id: 'user:reviewer',
    entity_id: ENTITY_ID,
    content_markdown: '# 草稿正文',
    summary: '草稿摘要',
    updated_at: '2026-01-02T00:00:00Z',
    ...overrides,
  }
}

export function importRow(
  space_path: string,
  mode = 'ONTOLOGY_AND_RULES',
): PackageImport {
  return { space_path, mode }
}

export function makeCatalog(
  options: {
    spacePath?: string
    space?: Partial<CatalogSpaceNode>
    extraSpaces?: Record<string, CatalogSpaceNode>
    peerLinks?: Record<string, PeerLinkView>
    entityRegistry?: Record<string, CatalogEntityMeta>
  } = {},
): CatalogResp {
  const path = options.spacePath ?? SPACE_PATH
  return {
    catalog: {
      spaces: {
        [path]: {
          path,
          package_visibility: 'INTERNAL',
          default_object_visibility: 'INTERNAL',
          explicit_agent_mode: 'REVIEW_REQUIRED',
          vault_fence: false,
          imports: [],
          ...options.space,
        },
        '/org/other': { path: '/org/other', imports: [] },
        ...options.extraSpaces,
      },
      entity_registry: options.entityRegistry ?? {
        [ENTITY_ID]: { entity_id: ENTITY_ID, owner_space_path: path },
      },
      peer_links: options.peerLinks ?? {},
    },
  }
}

export async function mountInbox(
  api: WikiApi,
  props: { spacePath?: string; entityId?: string; initialTab?: string } = {},
): Promise<VueWrapper> {
  const router = createEryaRouter(createMemoryHistory())
  await router.push('/inbox')
  await router.isReady()
  const wrapper = mount(ReviewInboxView, {
    props: { api, ...props },
    global: { plugins: [router] },
    attachTo: document.body,
  })
  trackMounted(wrapper)
  await flushPromises()
  return wrapper
}

export async function mountWorkspace(
  api: WikiApi,
  props: { canGovern?: boolean } = {},
): Promise<VueWrapper> {
  const router = createEryaRouter(createMemoryHistory())
  await router.push(`/wiki/${encodeURIComponent(ENTITY_ID)}`)
  await router.isReady()
  const wrapper = mount(WikiWorkspaceView, {
    props: { api, ...props },
    global: { plugins: [router] },
    attachTo: document.body,
  })
  trackMounted(wrapper)
  await flushPromises()
  return wrapper
}

export async function openInboxTab(wrapper: VueWrapper, tab: string): Promise<void> {
  await wrapper.get(`[data-testid="inbox-tab-${tab}"]`).trigger('click')
  await flushPromises()
}

export async function openWorkspacePendingTab(wrapper: VueWrapper): Promise<void> {
  const tab = wrapper
    .findAll('button, [role="tab"]')
    .find((node) => node.text().includes('待审核'))
  if (!tab) throw new Error('待审核 tab not found')
  await tab.trigger('click')
  await flushPromises()
}
