import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ApiError } from '../../api/client'
import type { SearchHit, SearchQuery, SearchResponse } from '../../api/types'
import type {
  AsyncEvalResult,
  BlobMeta,
  BlobUploadOptions,
  CatalogResp,
  CommentAddReq,
  CommentResolveReq,
  CommentsResp,
  CommentTargetKind,
  EntitySettingsRequest,
  EvalResponse,
  InboxResp,
  PackageImport,
  QuerySpaceResp,
  RevalidateResponse,
  ReviewComment,
  ScopeRequest,
  SpaceQueryRequest,
  UserDraft,
  WikiApi,
  WikiDocument,
  WikiProposalsResp,
  WikiPutReq,
  WikiPutResp,
  WikiReadResp,
} from '../../api/wiki'
import WikiEditorPane from './WikiEditorPane.vue'

export const ENTITY_ID = 'ent:page'
export const SPACE_PATH = '/org/wiki'

export function baseWiki(overrides: Partial<WikiReadResp> = {}): WikiReadResp {
  return {
    entity_id: ENTITY_ID,
    owner_space_path: SPACE_PATH,
    version: 1,
    content_markdown: [
      '# 启明计划',
      '',
      '## 概述',
      '',
      '启明计划由前沿实验室发起，声明 [[claim:funded(self, org:lab)#clm:clm-1@obs:o-doc|接受资助]]。',
      '',
      '## 关系',
      '',
      '关系 [[rel:partners->org:lab#lnk:lnk-1|合作关系]]。',
      '',
      '## 证据',
      '',
      '原始依据 [[obs:o-doc|报告]]。',
    ].join('\n'),
    headings: [
      { level: 2, id: 'h-overview', text: '概述' },
      { level: 2, id: 'h-relation', text: '关系' },
      { level: 2, id: 'h-evidence', text: '证据' },
    ],
    has_redacted_content: false,
    has_user_draft: false,
    entities: {
      [ENTITY_ID]: { name: '启明计划', visibility: 'INTERNAL', space_path: SPACE_PATH },
      'org:lab': { name: '前沿实验室', visibility: 'PUBLIC', space_path: '/org/lab' },
    },
    claims: {
      'clm-1': { predicate: 'funded', polarity: 'POSITIVE', status: 'SUPPORTED' },
    },
    links: {
      'lnk-1': { status: 'ACTIVE', version: 2, predicate: 'partners' },
    },
    observations: {
      'o-doc': {
        title: '资助报告',
        media_category: 'DOCUMENT',
        external_url: 'https://example.com/report.pdf',
        timestamps: [],
      },
    },
    ...overrides,
  }
}

export function makeDocument(
  contentMarkdown: string,
  overrides: Record<string, unknown> = {},
): Record<string, unknown> {
  return {
    entity_id: ENTITY_ID,
    version: 2,
    content_markdown: contentMarkdown,
    summary: '词条修订',
    created_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

export function makeProposal(
  proposedMarkdown: string,
  overrides: Record<string, unknown> = {},
): Record<string, unknown> {
  return {
    proposal_id: 'prop-1',
    entity_id: ENTITY_ID,
    linked_pending_id: 'pending-1',
    base_version: 1,
    proposed_markdown: proposedMarkdown,
    retract_links: [],
    pending_ledger_adds: [],
    summary: '词条修订',
    status: 'PENDING',
    created_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

export function makeComment(
  overrides: Partial<ReviewComment> = {},
): ReviewComment {
  return {
    comment_id: 'c1',
    space_path: SPACE_PATH,
    target_kind: 'WIKI_PROPOSAL',
    target_id: 'prop-1',
    parent_comment_id: null,
    anchor_ref: 'para:1',
    body: '请补充来源',
    author_principal: { kind: 'USER', identity_id: 'user:alice' },
    resolved: false,
    resolved_by: null,
    created_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

export function completeEval(): EvalResponse {
  const manifest = {
    scope_mode: 'ROOTS',
    viewer_space: SPACE_PATH,
    root_entity_ids: [ENTITY_ID],
    expand_hops: 3,
    catalog_epoch: 1,
    space_epochs: { [SPACE_PATH]: 1 },
    budget: { max_hops: 3 },
    coverage_status: 'COMPLETE',
    input_digest: 'sha256:abc',
    complete: true,
  }
  return {
    status: 'COMPLETE',
    publishable: true,
    manifest,
    usage: {
      rows_read: 1,
      payload_bytes: 128,
      entities_visited: 1,
      facts_loaded: 0,
      truncated: false,
    },
    snapshot: { as_of_seq: 1, facts: {}, ordered_facts: [] },
    cost_metrics: {
      rows_read: 1,
      payload_bytes: 128,
      actor_wait_ms: 1,
      total_elapsed_ms: 2,
    },
  }
}

export function ontologyResponse(
  spacePath: string,
  terms: Array<Record<string, unknown>>,
): QuerySpaceResp {
  const map: Record<string, unknown> = {}
  for (const term of terms) {
    const name = String(term.name ?? '')
    map[name] = {
      name,
      kind: 'PREDICATE',
      lifecycle: 'ACTIVE',
      origin_space: spacePath,
      roles: [
        { name: 'source', entity_kind: 'ent' },
        { name: 'target', entity_kind: 'ent' },
      ],
      ...term,
    }
  }
  return { state: { ontology: { terms: map } } }
}

export interface FakeHandlers {
  getWiki?: (entityId: string, version?: number, signal?: AbortSignal) => Promise<WikiReadResp>
  getDraft?: (entityId: string, signal?: AbortSignal) => Promise<UserDraft>
  putDraft?: (entityId: string, contentMarkdown: string, summary: string) => Promise<UserDraft>
  deleteDraft?: (entityId: string) => Promise<void>
  querySpace?: (req: SpaceQueryRequest, signal?: AbortSignal) => Promise<QuerySpaceResp>
  evalScope?: (req: ScopeRequest, signal?: AbortSignal) => Promise<EvalResponse>
  revalidate?: (
    current: ScopeRequest,
    asyncResult: AsyncEvalResult,
    signal?: AbortSignal,
  ) => Promise<RevalidateResponse>
  updateEntitySettings?: (entityId: string, req: EntitySettingsRequest) => Promise<unknown>
  getBlobMeta?: (blobId: string, signal?: AbortSignal) => Promise<BlobMeta>
  revokeLink?: (linkId: string, reason: string) => Promise<void>
  putWiki?: (entityId: string, req: WikiPutReq, signal?: AbortSignal) => Promise<WikiPutResp>
  listProposals?: (
    query: { entity_id?: string; space?: string; status?: string },
    signal?: AbortSignal,
  ) => Promise<WikiProposalsResp>
  listComments?: (
    targetId: string,
    query: { spacePath: string; targetKind?: CommentTargetKind },
    signal?: AbortSignal,
  ) => Promise<CommentsResp>
  addComment?: (
    targetId: string,
    req: CommentAddReq,
    signal?: AbortSignal,
  ) => Promise<ReviewComment>
  resolveComment?: (
    targetId: string,
    commentId: string,
    req: CommentResolveReq,
    signal?: AbortSignal,
  ) => Promise<ReviewComment>
  uploadBlob?: (file: File | Blob, options: BlobUploadOptions) => Promise<BlobMeta>
  search?: (query: SearchQuery, signal?: AbortSignal) => Promise<SearchResponse>
  getCatalog?: (signal?: AbortSignal) => Promise<CatalogResp>
  getInbox?: (
    query: { space?: string; entity_id?: string; kind?: string; limit?: number },
    signal?: AbortSignal,
  ) => Promise<InboxResp>
  resolveDelegationCompletion?: (
    taskId: string,
  ) => Promise<AsyncEvalResult | null> | AsyncEvalResult | null
}

export class FakeWikiApi implements WikiApi {
  readonly calls = {
    getWiki: [] as Array<{ entityId: string; version?: number }>,
    getDraft: [] as string[],
    putDraft: [] as Array<{ entityId: string; contentMarkdown: string; summary: string }>,
    deleteDraft: [] as string[],
    querySpace: [] as SpaceQueryRequest[],
    evalScope: [] as ScopeRequest[],
    revalidate: [] as Array<{ current: ScopeRequest; asyncResult: AsyncEvalResult }>,
    updateEntitySettings: [] as Array<{ entityId: string; req: EntitySettingsRequest }>,
    getBlobMeta: [] as string[],
    revokeLink: [] as Array<{ linkId: string; reason: string }>,
    putWiki: [] as Array<{ entityId: string; req: WikiPutReq }>,
    listProposals: [] as Array<{
      query: { entity_id?: string; space?: string; status?: string }
    }>,
    listComments: [] as Array<{
      targetId: string
      query: { spacePath: string; targetKind?: CommentTargetKind }
    }>,
    addComment: [] as Array<{ targetId: string; req: CommentAddReq }>,
    resolveComment: [] as Array<{
      targetId: string
      commentId: string
      req: CommentResolveReq
    }>,
    uploadBlob: [] as Array<{ file: File | Blob; options: BlobUploadOptions }>,
    search: [] as SearchQuery[],
    getCatalog: 0,
    getInbox: [] as Array<{
      space?: string
      entity_id?: string
      kind?: string
      limit?: number
    }>,
    resolveDelegation: [] as string[],
  }

  private readonly handlers: FakeHandlers
  private commentSeq = 0

  constructor(handlers: FakeHandlers = {}) {
    this.handlers = handlers
  }

  mutationCount(): number {
    return (
      this.calls.putWiki.length +
      this.calls.putDraft.length +
      this.calls.deleteDraft.length +
      this.calls.revokeLink.length +
      this.calls.updateEntitySettings.length
    )
  }

  getWiki(
    entityId: string,
    options: { version?: number; signal?: AbortSignal } = {},
  ): Promise<WikiReadResp> {
    this.calls.getWiki.push({ entityId, version: options.version })
    return this.handlers.getWiki
      ? this.handlers.getWiki(entityId, options.version, options.signal)
      : Promise.resolve(baseWiki())
  }

  getDraft(entityId: string, options: { signal?: AbortSignal } = {}): Promise<UserDraft> {
    this.calls.getDraft.push(entityId)
    return this.handlers.getDraft
      ? this.handlers.getDraft(entityId, options.signal)
      : Promise.resolve({
          owner_user_id: 'user:alice',
          entity_id: entityId,
          content_markdown: '',
          summary: '',
          updated_at: '',
        })
  }

  putDraft(entityId: string, contentMarkdown: string, summary: string): Promise<UserDraft> {
    this.calls.putDraft.push({ entityId, contentMarkdown, summary })
    return this.handlers.putDraft
      ? this.handlers.putDraft(entityId, contentMarkdown, summary)
      : Promise.resolve({
          owner_user_id: 'user:alice',
          entity_id: entityId,
          content_markdown: contentMarkdown,
          summary,
          updated_at: '2026-01-01T00:00:00Z',
        })
  }

  deleteDraft(entityId: string): Promise<void> {
    this.calls.deleteDraft.push(entityId)
    return this.handlers.deleteDraft ? this.handlers.deleteDraft(entityId) : Promise.resolve()
  }

  querySpace(
    req: SpaceQueryRequest,
    options: { signal?: AbortSignal } = {},
  ): Promise<QuerySpaceResp> {
    this.calls.querySpace.push(req)
    return this.handlers.querySpace
      ? this.handlers.querySpace(req, options.signal)
      : Promise.resolve({})
  }

  evalScope(req: ScopeRequest, options: { signal?: AbortSignal } = {}): Promise<EvalResponse> {
    this.calls.evalScope.push(req)
    return this.handlers.evalScope
      ? this.handlers.evalScope(req, options.signal)
      : Promise.resolve(completeEval())
  }

  revalidate(
    current: ScopeRequest,
    asyncResult: AsyncEvalResult,
    options: { signal?: AbortSignal } = {},
  ): Promise<RevalidateResponse> {
    this.calls.revalidate.push({ current, asyncResult })
    return this.handlers.revalidate
      ? this.handlers.revalidate(current, asyncResult, options.signal)
      : Promise.resolve({ verdict: 'VALID', valid: true })
  }

  updateEntitySettings(entityId: string, req: EntitySettingsRequest): Promise<unknown> {
    this.calls.updateEntitySettings.push({ entityId, req })
    return this.handlers.updateEntitySettings
      ? this.handlers.updateEntitySettings(entityId, req)
      : Promise.resolve({})
  }

  getBlobMeta(blobId: string, options: { signal?: AbortSignal } = {}): Promise<BlobMeta> {
    this.calls.getBlobMeta.push(blobId)
    return this.handlers.getBlobMeta
      ? this.handlers.getBlobMeta(blobId, options.signal)
      : Promise.reject(new ApiError(404, 'BLOB_NOT_FOUND', 'blob not found'))
  }

  revokeLink(linkId: string, reason: string): Promise<void> {
    this.calls.revokeLink.push({ linkId, reason })
    return this.handlers.revokeLink
      ? this.handlers.revokeLink(linkId, reason)
      : Promise.resolve()
  }

  putWiki(
    entityId: string,
    req: WikiPutReq,
    options: { signal?: AbortSignal } = {},
  ): Promise<WikiPutResp> {
    this.calls.putWiki.push({ entityId, req })
    return this.handlers.putWiki
      ? this.handlers.putWiki(entityId, req, options.signal)
      : Promise.resolve({
        document: makeDocument(req.content_markdown) as unknown as WikiDocument,
      })
  }

  listProposals(
    query: { entity_id?: string; space?: string; status?: string } = {},
    options: { signal?: AbortSignal } = {},
  ): Promise<WikiProposalsResp> {
    this.calls.listProposals.push({ query })
    return this.handlers.listProposals
      ? this.handlers.listProposals(query, options.signal)
      : Promise.resolve({ proposals: [] })
  }

  listComments(
    targetId: string,
    query: { spacePath: string; targetKind?: CommentTargetKind },
    options: { signal?: AbortSignal } = {},
  ): Promise<CommentsResp> {
    this.calls.listComments.push({ targetId, query })
    return this.handlers.listComments
      ? this.handlers.listComments(targetId, query, options.signal)
      : Promise.resolve({ comments: [] })
  }

  addComment(
    targetId: string,
    req: CommentAddReq,
    options: { signal?: AbortSignal } = {},
  ): Promise<ReviewComment> {
    this.calls.addComment.push({ targetId, req })
    if (this.handlers.addComment) {
      return this.handlers.addComment(targetId, req, options.signal)
    }
    this.commentSeq += 1
    return Promise.resolve(
      makeComment({
        comment_id: `c${this.commentSeq}`,
        target_id: targetId,
        parent_comment_id: req.parent_comment_id ?? null,
        anchor_ref: req.anchor_ref ?? 'para:1',
        body: req.body,
      }),
    )
  }

  resolveComment(
    targetId: string,
    commentId: string,
    req: CommentResolveReq,
    options: { signal?: AbortSignal } = {},
  ): Promise<ReviewComment> {
    this.calls.resolveComment.push({ targetId, commentId, req })
    if (this.handlers.resolveComment) {
      return this.handlers.resolveComment(targetId, commentId, req, options.signal)
    }
    return Promise.resolve(
      makeComment({
        comment_id: commentId,
        target_id: targetId,
        resolved: req.resolved,
        resolved_by: req.resolved ? { kind: 'USER', identity_id: 'user:alice' } : null,
      }),
    )
  }

  uploadBlob(file: File | Blob, options: BlobUploadOptions): Promise<BlobMeta> {
    this.calls.uploadBlob.push({ file, options })
    return this.handlers.uploadBlob
      ? this.handlers.uploadBlob(file, options)
      : Promise.resolve({
          blob_id: 'blob-uploaded',
          space_path: options.spacePath,
          visibility: 'INTERNAL',
          filename: options.filename ?? 'upload.bin',
          title: options.title,
          content_type: 'application/octet-stream',
          media_category: 'DOCUMENT',
          size_bytes: 12,
          created_at: '2026-01-01T00:00:00Z',
        })
  }

  search(query: SearchQuery, options: { signal?: AbortSignal } = {}): Promise<SearchResponse> {
    this.calls.search.push(query)
    return this.handlers.search
      ? this.handlers.search(query, options.signal)
      : Promise.resolve({ hits: [] })
  }

  getCatalog(options: { signal?: AbortSignal } = {}): Promise<CatalogResp> {
    this.calls.getCatalog += 1
    if (this.handlers.getCatalog) {
      return this.handlers.getCatalog(options.signal)
    }
    return Promise.resolve({
      catalog: {
        spaces: {
          '/': { path: '/', imports: [], user_grants: {} },
          '/org': { path: '/org', imports: [], user_grants: {} },
          [SPACE_PATH]: { path: SPACE_PATH, imports: [], user_grants: {} },
        },
        entity_registry: {
          [ENTITY_ID]: { entity_id: ENTITY_ID, owner_space_path: SPACE_PATH },
        },
      },
    })
  }

  getInbox(
    query: { space?: string; entity_id?: string; kind?: string; limit?: number } = {},
    options: { signal?: AbortSignal } = {},
  ): Promise<InboxResp> {
    this.calls.getInbox.push(query)
    return this.handlers.getInbox
      ? this.handlers.getInbox(query, options.signal)
      : Promise.resolve({ items: [] })
  }

  async resolveDelegationCompletion(taskId: string): Promise<AsyncEvalResult | null> {
    this.calls.resolveDelegation.push(taskId)
    if (this.handlers.resolveDelegationCompletion) {
      return await this.handlers.resolveDelegationCompletion(taskId)
    }
    return null
  }
}

const mounted: VueWrapper[] = []

export function trackMounted(wrapper: VueWrapper): VueWrapper {
  mounted.push(wrapper)
  return wrapper
}

export function cleanupMounted(): void {
  for (const wrapper of mounted.splice(0)) {
    wrapper.unmount()
  }
  document.body.innerHTML = ''
}

export function mountEditor(
  api: WikiApi,
  props: Partial<{
    wiki: WikiReadResp
    canGovern: boolean
    permission: 'govern' | 'non-govern' | 'unknown'
    historical: boolean
    imports: PackageImport[]
    proposalId: string
    proposalMarkdown: string
    proposalBaseMarkdown: string
    proposalBaseVersion: number
    comments: ReviewComment[]
  }> = {},
): VueWrapper {
  const wrapper = mount(WikiEditorPane, {
    props: {
      wiki: baseWiki(),
      canGovern: false,
      imports: [],
      proposalId: '',
      comments: [],
      ...props,
      api,
    },
    attachTo: document.body,
  })
  mounted.push(wrapper)
  return wrapper
}

export async function typeIntoEditor(wrapper: VueWrapper, value: string): Promise<void> {
  const textarea = wrapper.get('[data-testid="wiki-editor-textarea"]')
  await textarea.setValue(value)
}

export async function pressTab(wrapper: VueWrapper): Promise<void> {
  await wrapper.get('[data-testid="wiki-editor-textarea"]').trigger('keydown', { key: 'Tab' })
  await flushPromises()
}

export function searchHit(overrides: Partial<SearchHit> = {}): SearchHit {
  return {
    doc_id: 'ent:qiming',
    space_path: SPACE_PATH,
    kind: 'ENTITY',
    entity_id: 'ent:qiming',
    title: '启明计划',
    snippet: '启明计划相关词条',
    score: 1,
    ...overrides,
  }
}

export const QIMING_HIT = searchHit()
