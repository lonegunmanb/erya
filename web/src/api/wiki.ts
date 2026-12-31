import { ApiError, EryaApiClient } from './client'
import { activeCredentials } from './session'
import type { SearchQuery, SearchResponse } from './types'
import type {
  SetSpaceSpawnPolicyReq,
  SpaceSpawnPolicyResp,
  SpawnProposalPreviewResp,
  SpawnProposalSummary,
} from './stage7'

export interface WikiHeading {
  level: number
  id: string
  text: string
}

export interface WikiEntity {
  name: string
  visibility: string
  space_path: string
  canonical_entity_id?: string
}

export interface WikiClaim {
  predicate: string
  polarity: string
  status: string
}

export interface WikiLink {
  status: string
  version: number
  predicate: string
}

export interface MediaTimestamp {
  label: string
  offset_sec: number
}

export interface WikiObservation {
  title?: string
  media_category?: string
  blob_id?: string
  external_url?: string
  timestamps: MediaTimestamp[]
}

export interface WikiReadResp {
  entity_id: string
  owner_space_path: string
  version: number
  content_markdown: string
  headings: WikiHeading[]
  has_redacted_content: boolean
  has_user_draft: boolean
  entities: Record<string, WikiEntity>
  claims: Record<string, WikiClaim>
  links: Record<string, WikiLink>
  observations: Record<string, WikiObservation>
}

export interface UserDraft {
  owner_user_id: string
  entity_id: string
  content_markdown: string
  summary: string
  updated_at?: string
}

export interface EvalBudget {
  max_hops?: number
  max_visited_entities?: number
  max_edges_read?: number
  max_facts_read?: number
  max_rows_scanned?: number
  max_payload_bytes?: number
  max_created_facts?: number
}

export type ScopeMode = 'ROOTS' | 'DIRECTORY'

export interface ScopeRequest {
  mode: ScopeMode
  viewer_space_path: string
  root_entity_ids?: string[]
  case_id?: string
  budget?: EvalBudget
}

export interface BudgetUsage {
  rows_read: number
  payload_bytes: number
  entities_visited: number
  facts_loaded: number
  edges_read?: number
  truncated?: boolean
  truncation_reason?: string
}

export interface SnapshotManifest {
  scope_mode: ScopeMode | string
  viewer_space: string
  case_id?: string
  root_entity_ids?: string[]
  expand_hops: number
  catalog_epoch: number
  space_epochs: Record<string, number>
  rule_versions?: Record<string, string>
  budget: EvalBudget
  coverage_status: string
  input_digest: string
  complete: boolean
  truncated_by?: string
}

export type EpistemicStatus =
  | 'UNKNOWN'
  | 'SUPPORTED'
  | 'REFUTED'
  | 'CONTESTED'
  | 'WITHDRAWN'
  | string

export interface GroundedFact {
  fact_key: string
  predicate: string
  args: string[]
  status: EpistemicStatus
  supporting_root_obs_ids?: string[]
  refuting_root_obs_ids?: string[]
  triggered_rule_ids?: string[]
  proof_count: number
}

export interface EvalSnapshot {
  as_of_seq: number
  facts: Record<string, GroundedFact>
  ordered_facts: GroundedFact[]
}

export interface EvalCostMetrics {
  rows_read: number
  payload_bytes: number
  actor_wait_ms: number
  total_elapsed_ms: number
}

export type EvalOutcomeStatus =
  | 'COMPLETE'
  | 'INCOMPLETE_BUDGET_EXCEEDED'
  | 'DELEGATED_TO_NIB'
  | string

export interface EvalResponse {
  status: EvalOutcomeStatus
  publishable: boolean
  manifest: SnapshotManifest
  usage: BudgetUsage
  snapshot?: EvalSnapshot
  delegation_task_id?: string
  retry_hint?: string
  cost_metrics: EvalCostMetrics
}

export interface AsyncEvalResult {
  prior_manifest: SnapshotManifest
  replay_manifest?: SnapshotManifest
  referenced_entity_ids: string[]
  snapshot?: EvalSnapshot
}

export type RevalidationVerdict = 'VALID' | 'STALE_MUST_REEVAL' | 'PERMISSION_DENIED' | string

export interface RevalidateResponse {
  verdict: RevalidationVerdict
  valid: boolean
}

export interface CallerPrincipal {
  kind?: string
  identity_id?: string
  on_behalf_of_user?: string
  [key: string]: unknown
}

export interface ReviewAnnotation {
  reviewer: CallerPrincipal
  decision: string
  comment: string
  reviewed_seq: number
}

export interface Revision {
  rev_id: number
  space_path: string
  author: CallerPrincipal
  is_bot: boolean
  batch_id?: string
  summary: string
  approved_by?: ReviewAnnotation
  committed_at_seq: number
  added_obs_ids?: string[]
  added_claim_ids?: string[]
  added_link_ids?: string[]
  added_tombstone_ids?: string[]
}

export interface FactStatusDiff {
  fact_key: string
  before_status: EpistemicStatus
  after_status: EpistemicStatus
  added_roots?: string[]
  removed_roots?: string[]
}

export interface RevisionDiff {
  from_rev_id: number
  to_rev_id: number
  changes?: FactStatusDiff[]
}

export type SpaceQueryKind =
  | 'EVAL_SNAPSHOT'
  | 'REVISIONS'
  | 'REVISION_DIFF'
  | 'REPLAY_RULE'
  | 'ACTIVE_CLAIMS'
  | string

export interface SpaceQueryRequest {
  space_path: string
  kind: SpaceQueryKind
  case_id?: string
  eval_opts?: Record<string, unknown>
  from_rev_id?: number
  to_rev_id?: number
  candidate_rule?: unknown
  mask_after_seq?: number
  offset?: number
  limit?: number
}

export interface QuerySpaceResp {
  snapshot?: EvalSnapshot
  diff?: RevisionDiff
  revisions?: Revision[]
  claims?: unknown[]
  epoch?: number
  rows_read?: number
  has_more?: boolean
  total?: number
  next_offset?: number
  [key: string]: unknown
}

export interface EntitySettingsRequest {
  space_path: string
  visibility?: string
  auto_accept_links?: boolean
}

export interface BlobMeta {
  blob_id: string
  space_path: string
  visibility: string
  filename: string
  title?: string
  content_type: string
  media_category: string
  size_bytes: number
  created_at: string
}

export interface PredicateAlias {
  from: string
  to: string
}

export interface PredicateConflict {
  predicate: string
  spaces: string[]
}

export interface PackageImport {
  space_path?: string
  mode?: string
  predicate_aliases?: PredicateAlias[] | Record<string, string>
  [key: string]: unknown
}

export interface CatalogSpaceNode {
  path?: string
  user_grants?: Record<string, number>
  vault_fence?: boolean
  archived?: boolean
  package_visibility?: string
  default_object_visibility?: string
  explicit_agent_mode?: string | null
  allow_auto_spawn?: boolean
  imports?: PackageImport[]
  predicates?: string[] | PredicateDefinition[]
  terms?: unknown[] | Record<string, unknown>
  ontology?: unknown
  rules?: unknown[]
  [key: string]: unknown
}

export interface PredicateDefinition {
  name?: string
  predicate?: string
  arity?: number
  space_path?: string
  package?: string
  [key: string]: unknown
}

export interface CatalogEntityMeta {
  entity_id?: string
  object_kind?: string
  owner_space_path?: string
  visibility?: string
  auto_accept_links?: boolean
  archived?: boolean
  [key: string]: unknown
}

export interface PeerLinkView {
  link_id?: string
  source_space_path?: string
  source_entity_id?: string
  target_space_path?: string
  target_entity_id?: string
  predicate?: string
  evidence_origin_space?: string
  evidence_claim_id?: string
  status?: string
  version?: number
  auto_accepted?: boolean
  proposed_by_principal?: CallerPrincipal
  last_modified_by?: string
  source_approved_by?: string
  target_reviewed_by?: string
  review_comment?: string
  revoked_by_space?: string
  revoked_by_actor?: string
  revoke_reason?: string
  [key: string]: unknown
}

export interface CatalogStateProjection {
  spaces?: Record<string, CatalogSpaceNode>
  entity_registry?: Record<string, CatalogEntityMeta>
  peer_links?: Record<string, PeerLinkView>
  [key: string]: unknown
}

export interface CatalogResp {
  catalog?: CatalogStateProjection | null
  allowed_prefixes?: string[]
  denied_vault_fences?: unknown[]
  [key: string]: unknown
}

export interface InboxPeerEndpoint {
  entity_id?: string
  space_path?: string
  name?: string
  opaque?: boolean
}

export interface InboxItem {
  kind: string
  space_path: string
  entity_id?: string
  target_entity_ids?: string[]
  summary?: string
  author_principal?: CallerPrincipal
  link_id?: string
  pending_id?: string
  proposal_id?: string
  overlay_id?: string
  title?: string
  current_rev?: number
  description_excerpt?: string
  change_summary?: string
  unresolved_comment_count?: number
  updated_at?: string
  pending_ledger_adds?: PendingLedgerAddSpec[]
  retract_links?: RetractLinkSpec[]
  version?: number
  source?: InboxPeerEndpoint
  target?: InboxPeerEndpoint
  predicate?: string
  is_modification_review?: boolean
  [key: string]: unknown
}

export interface InboxResp {
  items: InboxItem[]
}

export interface ProposeLinkReq {
  link_id: string
  source_space_path: string
  source_entity_id: string
  target_space_path: string
  target_entity_id: string
  predicate: string
  evidence_origin_space: string
  evidence_claim_id: string
  [key: string]: unknown
}

export interface ReviewLinkReq {
  side: 'SOURCE' | 'TARGET'
  expected_version: number
  approve: boolean
  comment: string
}

export interface ReviewPendingReq {
  space_path: string
  approve: boolean
  comment: string
}

export interface WikiReviewResp {
  proposal: WikiProposal
  document?: WikiDocument
}

export interface DraftsResp {
  drafts: UserDraft[]
}

export interface RollbackBotReq {
  agent_identity: string
  batch_id?: string
  from_rev_id?: number
  to_rev_id?: number
  reason: string
  include_human_approved?: boolean
  dry_run?: boolean
}

export interface RollbackBotResult {
  rollback_revision?: Revision
  rolled_back_rev_ids?: number[]
  skipped_approved_ids?: number[]
  tombstone_count: number
  flagged_receipt_ids?: string[]
  reopened_inquiries?: string[]
}

export interface RollbackBotResp {
  accepted: boolean
  error_code?: string
  result: RollbackBotResult
  events?: unknown[]
}

export interface RollbackBotHttpReq {
  space_path: string
  req: RollbackBotReq
}

export interface SpaceVisibilityReq {
  space_path: string
  package_visibility: string
  default_object_visibility: string
}

export interface SetImportsReq {
  space_path: string
  imports: PackageImport[]
}

export interface SetAgentModeReq {
  space_path: string
  explicit_mode?: string | null
}

export interface SetVaultFenceReq {
  space_path: string
  vault_fence: boolean
}

export type DelegationCompletionResolver = (
  taskId: string,
) => AsyncEvalResult | null | Promise<AsyncEvalResult | null>

export type DelegationCompletionSource =
  | Record<string, AsyncEvalResult>
  | DelegationCompletionResolver

export type WikiValidationCode = 'INVALID_WIKI_SYNTAX' | 'PARTIAL_VISIBILITY_EDIT_FORBIDDEN' | string

export interface WikiValidationError {
  line: number
  col: number
  code: string
  message: string
}

export interface RetractLinkSpec {
  kind: string
  claim_id?: string
  link_id?: string
  reason: string
}

export interface PrimitiveArg {
  kind: 'ENTITY' | 'SELF' | 'SCALAR' | string
  value: string
}

export interface PendingLedgerAddSpec {
  kind: string
  predicate?: string
  direction?: '->' | '<-'
  entity_id?: string
  args?: PrimitiveArg[]
  negative?: boolean
  observation_id?: string
  phrase?: string
}

export interface WikiDocument {
  entity_id: string
  version: number
  content_markdown: string
  author_principal?: CallerPrincipal
  summary: string
  created_at: string
}

export interface WikiProposal {
  proposal_id: string
  entity_id: string
  linked_pending_id?: string
  base_version: number
  proposed_markdown: string
  retract_links: RetractLinkSpec[]
  pending_ledger_adds: PendingLedgerAddSpec[]
  summary: string
  author_principal?: CallerPrincipal
  status: string
  review_comment?: string
  reviewed_by?: CallerPrincipal
  created_at: string
}

export interface WikiPutResp {
  document?: WikiDocument
  proposal?: WikiProposal
}

export interface WikiProposalsResp {
  proposals: WikiProposal[]
}

export interface WikiPutReq {
  base_version: number
  content_markdown: string
  summary: string
  retract_links?: RetractLinkSpec[]
}

export interface WikiReviewReq {
  approve: boolean
  comment: string
  preview_digest?: string
  confirmed_spawn_summary?: SpawnProposalSummary
}

export type CommentTargetKind = 'SPACE_PENDING' | 'WIKI_PROPOSAL'

export interface ReviewComment {
  comment_id: string
  space_path: string
  target_kind: CommentTargetKind
  target_id: string
  parent_comment_id?: string | null
  anchor_ref?: string | null
  body: string
  author_principal?: CallerPrincipal
  resolved: boolean
  resolved_by?: CallerPrincipal | null
  created_at: string
}

export interface CommentsResp {
  comments: ReviewComment[]
}

export interface CommentAddReq {
  space_path: string
  target_kind?: CommentTargetKind
  parent_comment_id?: string
  anchor_ref?: string
  body: string
}

export interface CommentResolveReq {
  space_path: string
  target_kind?: CommentTargetKind
  resolved: boolean
}

export interface BlobUploadOptions {
  spacePath: string
  title?: string
  filename?: string
  signal?: AbortSignal
}

export interface WikiApi {
  getWiki(
    entityId: string,
    options?: { version?: number; signal?: AbortSignal },
  ): Promise<WikiReadResp>
  getDraft(entityId: string, options?: { signal?: AbortSignal }): Promise<UserDraft>
  putDraft(entityId: string, contentMarkdown: string, summary: string): Promise<UserDraft>
  deleteDraft(entityId: string): Promise<void>
  querySpace(req: SpaceQueryRequest, options?: { signal?: AbortSignal }): Promise<QuerySpaceResp>
  evalScope(req: ScopeRequest, options?: { signal?: AbortSignal }): Promise<EvalResponse>
  revalidate(
    currentRequest: ScopeRequest,
    asyncResult: AsyncEvalResult,
    options?: { signal?: AbortSignal },
  ): Promise<RevalidateResponse>
  updateEntitySettings(entityId: string, req: EntitySettingsRequest): Promise<unknown>
  getBlobMeta(blobId: string, options?: { signal?: AbortSignal }): Promise<BlobMeta>
  revokeLink?(linkId: string, reason: string): Promise<void>
  proposeLink?(req: ProposeLinkReq): Promise<unknown>
  reviewLink?(linkId: string, req: ReviewLinkReq): Promise<unknown>
  reviewPending?(pendingId: string, req: ReviewPendingReq): Promise<unknown>
  reviewWikiProposal?(proposalId: string, req: WikiReviewReq): Promise<WikiReviewResp>
  listDrafts?(options?: { signal?: AbortSignal }): Promise<DraftsResp>
  rollbackBot?(req: RollbackBotHttpReq, options?: { signal?: AbortSignal }): Promise<RollbackBotResp>
  setSpaceVisibility?(req: SpaceVisibilityReq): Promise<unknown>
  setSpaceImports?(req: SetImportsReq): Promise<unknown>
  setAgentMode?(req: SetAgentModeReq): Promise<unknown>
  setVaultFence?(req: SetVaultFenceReq): Promise<unknown>
  getSpaceSpawnPolicy?(
    spacePath: string,
    options?: { signal?: AbortSignal },
  ): Promise<SpaceSpawnPolicyResp>
  setSpaceSpawnPolicy?(req: SetSpaceSpawnPolicyReq): Promise<SpaceSpawnPolicyResp>
  getProposalSpawnPreview?(
    proposalId: string,
    options?: { signal?: AbortSignal },
  ): Promise<SpawnProposalPreviewResp>
  repreviewProposal?(proposalId: string): Promise<SpawnProposalPreviewResp>
  putWiki?(entityId: string, req: WikiPutReq, options?: { signal?: AbortSignal }): Promise<WikiPutResp>
  listProposals?(
    query?: { entity_id?: string; space?: string; status?: string },
    options?: { signal?: AbortSignal },
  ): Promise<WikiProposalsResp>
  listComments?(
    targetId: string,
    query: { spacePath: string; targetKind?: CommentTargetKind },
    options?: { signal?: AbortSignal },
  ): Promise<CommentsResp>
  addComment?(
    targetId: string,
    req: CommentAddReq,
    options?: { signal?: AbortSignal },
  ): Promise<ReviewComment>
  resolveComment?(
    targetId: string,
    commentId: string,
    req: CommentResolveReq,
    options?: { signal?: AbortSignal },
  ): Promise<ReviewComment>
  uploadBlob?(file: File | Blob, options: BlobUploadOptions): Promise<BlobMeta>
  search?(query: SearchQuery, options?: { signal?: AbortSignal }): Promise<SearchResponse>
  getCatalog?(options?: { signal?: AbortSignal }): Promise<CatalogResp>
  getInbox?(
    query?: { space?: string; entity_id?: string; kind?: string; limit?: number },
    options?: { signal?: AbortSignal },
  ): Promise<InboxResp>
  resolveDelegationCompletion?(
    taskId: string,
  ): Promise<AsyncEvalResult | null> | AsyncEvalResult | null
}

export class HttpWikiApi implements WikiApi {
  private readonly client: EryaApiClient

  constructor(client?: EryaApiClient) {
    this.client =
      client ??
      new EryaApiClient({
        getCredentials: () => activeCredentials(),
      })
  }

  async getWiki(
    entityId: string,
    options: { version?: number; signal?: AbortSignal } = {},
  ): Promise<WikiReadResp> {
    const params = new URLSearchParams()
    if (options.version !== undefined) {
      params.set('version', String(options.version))
    }
    return this.client.request<WikiReadResp>(
      'GET',
      `/api/v1/wiki/${wikiEntityPath(entityId)}`,
      {
        params: params.size > 0 ? params : undefined,
        signal: options.signal,
      },
    )
  }

  getDraft(entityId: string, options: { signal?: AbortSignal } = {}): Promise<UserDraft> {
    const params = new URLSearchParams()
    params.set('entity_id', entityId)
    return this.client.request<UserDraft>('GET', '/api/v1/drafts', {
      params,
      signal: options.signal,
    })
  }

  putDraft(entityId: string, contentMarkdown: string, summary: string): Promise<UserDraft> {
    const params = new URLSearchParams()
    params.set('entity_id', entityId)
    return this.client.request<UserDraft>('PUT', '/api/v1/drafts', {
      params,
      body: { content_markdown: contentMarkdown, summary },
    })
  }

  deleteDraft(entityId: string): Promise<void> {
    const params = new URLSearchParams()
    params.set('entity_id', entityId)
    return this.client.request<void>('DELETE', '/api/v1/drafts', { params })
  }

  querySpace(
    req: SpaceQueryRequest,
    options: { signal?: AbortSignal } = {},
  ): Promise<QuerySpaceResp> {
    return this.client.request<QuerySpaceResp>('POST', '/api/v1/spaces/query', {
      body: req,
      signal: options.signal,
    })
  }

  evalScope(req: ScopeRequest, options: { signal?: AbortSignal } = {}): Promise<EvalResponse> {
    return this.client.request<EvalResponse>('POST', '/api/v1/eval', {
      body: req,
      signal: options.signal,
    })
  }

  revalidate(
    currentRequest: ScopeRequest,
    asyncResult: AsyncEvalResult,
    options: { signal?: AbortSignal } = {},
  ): Promise<RevalidateResponse> {
    return this.client.request<RevalidateResponse>('POST', '/api/v1/eval/revalidate', {
      body: { current_request: currentRequest, async_result: asyncResult },
      signal: options.signal,
    })
  }

  updateEntitySettings(entityId: string, req: EntitySettingsRequest): Promise<unknown> {
    return this.client.request<unknown>(
      'PUT',
      `/api/v1/entities/${encodeURIComponent(entityId)}/settings`,
      { body: req },
    )
  }

  getBlobMeta(blobId: string, options: { signal?: AbortSignal } = {}): Promise<BlobMeta> {
    return this.client.request<BlobMeta>(
      'GET',
      `/api/v1/blobs/${encodeURIComponent(blobId)}/meta`,
      { signal: options.signal },
    )
  }

  async revokeLink(linkId: string, reason: string): Promise<void> {
    await this.client.request<unknown>(
      'POST',
      `/api/v1/links/${encodeURIComponent(linkId)}/revoke`,
      { body: { reason } },
    )
  }

  reviewLink(linkId: string, req: ReviewLinkReq): Promise<unknown> {
    return this.client.request<unknown>(
      'POST',
      `/api/v1/links/${encodeURIComponent(linkId)}/review`,
      { body: req },
    )
  }

  reviewPending(pendingId: string, req: ReviewPendingReq): Promise<unknown> {
    return this.client.request<unknown>(
      'POST',
      `/api/v1/spaces/pending/${encodeURIComponent(pendingId)}/review`,
      { body: req },
    )
  }

  reviewWikiProposal(proposalId: string, req: WikiReviewReq): Promise<WikiReviewResp> {
    return this.client.request<WikiReviewResp>(
      'POST',
      `/api/v1/wiki/proposals/${encodeURIComponent(proposalId)}/review`,
      { body: req },
    )
  }

  listDrafts(options: { signal?: AbortSignal } = {}): Promise<DraftsResp> {
    return this.client.request<DraftsResp>('GET', '/api/v1/drafts', {
      signal: options.signal,
    })
  }

  rollbackBot(
    req: RollbackBotHttpReq,
    options: { signal?: AbortSignal } = {},
  ): Promise<RollbackBotResp> {
    return this.client.request<RollbackBotResp>('POST', '/api/v1/spaces/rollback-bot', {
      body: req,
      signal: options.signal,
    })
  }

  proposeLink(req: ProposeLinkReq): Promise<unknown> {
    return this.client.request<unknown>('POST', '/api/v1/links', { body: req })
  }

  setSpaceVisibility(req: SpaceVisibilityReq): Promise<unknown> {
    return this.client.request<unknown>('PUT', '/api/v1/spaces/visibility', { body: req })
  }

  setSpaceImports(req: SetImportsReq): Promise<unknown> {
    return this.client.request<unknown>('PUT', '/api/v1/spaces/imports', {
      body: { space_path: req.space_path, imports: Array.isArray(req.imports) ? req.imports : [] },
    })
  }

  setAgentMode(req: SetAgentModeReq): Promise<unknown> {
    return this.client.request<unknown>('PUT', '/api/v1/spaces/mode', { body: req })
  }

  setVaultFence(req: SetVaultFenceReq): Promise<unknown> {
    return this.client.request<unknown>('PUT', '/api/v1/spaces/vault-fence', { body: req })
  }

  putWiki(
    entityId: string,
    req: WikiPutReq,
    options: { signal?: AbortSignal } = {},
  ): Promise<WikiPutResp> {
    return this.client.request<WikiPutResp>(
      'PUT',
      `/api/v1/wiki/${wikiEntityPath(entityId)}`,
      { body: req, signal: options.signal },
    )
  }

  listProposals(
    query: { entity_id?: string; space?: string; status?: string } = {},
    options: { signal?: AbortSignal } = {},
  ): Promise<WikiProposalsResp> {
    const params = new URLSearchParams()
    if (query.entity_id) {
      params.set('entity_id', query.entity_id)
    }
    if (query.space) {
      params.set('space', query.space)
    }
    if (query.status) {
      params.set('status', query.status)
    }
    return this.client.request<WikiProposalsResp>('GET', '/api/v1/wiki/proposals', {
      params: params.size > 0 ? params : undefined,
      signal: options.signal,
    })
  }

  listComments(
    targetId: string,
    query: { spacePath: string; targetKind?: CommentTargetKind },
    options: { signal?: AbortSignal } = {},
  ): Promise<CommentsResp> {
    const params = new URLSearchParams()
    params.set('space', query.spacePath)
    params.set('target_kind', query.targetKind ?? 'WIKI_PROPOSAL')
    return this.client.request<CommentsResp>(
      'GET',
      `/api/v1/spaces/pending/${encodeURIComponent(targetId)}/comments`,
      { params, signal: options.signal },
    )
  }

  addComment(
    targetId: string,
    req: CommentAddReq,
    options: { signal?: AbortSignal } = {},
  ): Promise<ReviewComment> {
    return this.client.request<ReviewComment>(
      'POST',
      `/api/v1/spaces/pending/${encodeURIComponent(targetId)}/comments`,
      {
        body: { target_kind: 'WIKI_PROPOSAL', ...req },
        signal: options.signal,
      },
    )
  }

  resolveComment(
    targetId: string,
    commentId: string,
    req: CommentResolveReq,
    options: { signal?: AbortSignal } = {},
  ): Promise<ReviewComment> {
    return this.client.request<ReviewComment>(
      'POST',
      `/api/v1/spaces/pending/${encodeURIComponent(targetId)}/comments/${encodeURIComponent(commentId)}/resolve`,
      {
        body: { target_kind: 'WIKI_PROPOSAL', ...req },
        signal: options.signal,
      },
    )
  }

  uploadBlob(
    file: File | Blob,
    options: BlobUploadOptions,
  ): Promise<BlobMeta> {
    const form = new FormData()
    form.set('space_path', options.spacePath)
    if (options.title) {
      form.set('title', options.title)
    }
    const filename =
      options.filename ?? (file instanceof File ? file.name : 'upload.bin')
    form.set('file', file, filename)
    return this.client.uploadMultipart<BlobMeta>('/api/v1/blobs', form, {
      signal: options.signal,
    })
  }

  search(
    query: SearchQuery,
    options: { signal?: AbortSignal } = {},
  ): Promise<SearchResponse> {
    return this.client.search(query, { signal: options.signal })
  }

  getCatalog(options: { signal?: AbortSignal } = {}): Promise<CatalogResp> {
    return this.client.request<CatalogResp>('GET', '/api/v1/catalog', {
      signal: options.signal,
    })
  }

  getInbox(
    query: { space?: string; entity_id?: string; kind?: string; limit?: number } = {},
    options: { signal?: AbortSignal } = {},
  ): Promise<InboxResp> {
    const params = new URLSearchParams()
    if (query.space) {
      params.set('space', query.space)
    }
    if (query.entity_id) {
      params.set('entity_id', query.entity_id)
    }
    if (query.kind) {
      params.set('kind', query.kind)
    }
    if (query.limit !== undefined && Number.isFinite(query.limit)) {
      params.set('limit', String(Math.trunc(query.limit)))
    }
    return this.client.request<InboxResp>('GET', '/api/v1/inbox', {
      params: params.size > 0 ? params : undefined,
      signal: options.signal,
    })
  }

  getSpaceSpawnPolicy(
    spacePath: string,
    options: { signal?: AbortSignal } = {},
  ): Promise<SpaceSpawnPolicyResp> {
    const params = new URLSearchParams()
    params.set('space_path', spacePath)
    return this.client.request<SpaceSpawnPolicyResp>('GET', '/api/v1/spaces/spawn-policy', {
      params,
      signal: options.signal,
    })
  }

  setSpaceSpawnPolicy(req: SetSpaceSpawnPolicyReq): Promise<SpaceSpawnPolicyResp> {
    return this.client.request<SpaceSpawnPolicyResp>('PUT', '/api/v1/spaces/spawn-policy', {
      body: req,
    })
  }

  getProposalSpawnPreview(
    proposalId: string,
    options: { signal?: AbortSignal } = {},
  ): Promise<SpawnProposalPreviewResp> {
    return this.client.request<SpawnProposalPreviewResp>(
      'GET',
      `/api/v1/wiki/proposals/${encodeURIComponent(proposalId)}/spawn-preview`,
      { signal: options.signal },
    )
  }

  repreviewProposal(proposalId: string): Promise<SpawnProposalPreviewResp> {
    return this.client.request<SpawnProposalPreviewResp>(
      'POST',
      `/api/v1/wiki/proposals/${encodeURIComponent(proposalId)}/repreview`,
    )
  }
}

// The frozen Go Wiki handler reads chi.URLParam directly without route-param
// decoding, so literal namespace colons must survive in the read path.
export function wikiEntityPath(entityId: string): string {
  return encodeURIComponent(entityId).replace(/%3A/gi, ':')
}

export function blobStreamPath(blobId: string): string {
  return `/api/v1/blobs/${encodeURIComponent(blobId)}`
}

export function isApiError(error: unknown, status?: number, code?: string): error is ApiError {
  if (!(error instanceof ApiError)) {
    return false
  }
  if (status !== undefined && error.status !== status) {
    return false
  }
  if (code !== undefined && error.code !== code) {
    return false
  }
  return true
}

export function visibilityLabel(visibility: string): string {
  switch (visibility) {
    case 'PUBLIC':
      return '公开'
    case 'INTERNAL':
      return '内部'
    case 'PRIVATE':
      return '私有'
    default:
      return '内部'
  }
}

export function mediaCategoryLabel(category?: string): string {
  switch (category) {
    case 'AUDIO':
      return '音频'
    case 'VIDEO':
      return '视频'
    case 'IMAGE':
      return '图片'
    case 'LINK':
      return '网页'
    case 'DOCUMENT':
      return '文档'
    default:
      return category ? '文档' : '依据'
  }
}

export function epistemicStatusLabel(status?: string): string {
  switch (status) {
    case 'SUPPORTED':
      return '已证实'
    case 'REFUTED':
      return '已证伪'
    case 'CONTESTED':
      return '存在争议'
    case 'UNKNOWN':
      return '待确认'
    case 'WITHDRAWN':
      return '已撤回'
    default:
      return '待确认'
  }
}
