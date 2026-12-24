import { EryaApiClient } from '../../api/client'
import { activeCredentials } from '../../api/session'
import type {
  AsyncEvalResult,
  BlobMeta,
  CatalogResp,
  EvalResponse,
  MediaTimestamp,
  RevalidateResponse,
  ScopeRequest,
  WikiApi,
  WikiReadResp,
} from '../../api/wiki'
import { HttpWikiApi } from '../../api/wiki'

export type LinkStatus =
  | 'PENDING_SOURCE'
  | 'PENDING_TARGET'
  | 'ACTIVE'
  | 'REJECTED'
  | 'REVOKED'
  | string

export type PeerReviewSide = 'SOURCE' | 'TARGET'

export type EpistemicStatus =
  | 'UNKNOWN'
  | 'SUPPORTED'
  | 'REFUTED'
  | 'CONTESTED'
  | 'WITHDRAWN'
  | string

export type MediaCategory = 'DOCUMENT' | 'AUDIO' | 'VIDEO' | 'IMAGE' | 'LINK' | string

export interface GraphPreviewReq {
  entity_id: string
  max_hops?: number
  super_node_degree_threshold?: number
  include_non_active_links?: boolean
}

export interface GraphNode {
  entity_id: string
  entity_kind?: string
  visible_spaces?: string[]
  total_degree?: number
  folded_super_node?: boolean
  opaque?: boolean
  label?: string
  visibility?: string
}

export interface GraphEdge {
  space_path: string
  from_entity: string
  to_entity: string
  predicate: string
  is_candidate?: boolean
  link_id?: string
  link_version?: number
  link_status?: LinkStatus
  pending_side?: PeerReviewSide | string
  epistemic_status?: EpistemicStatus
  root_obs_ids?: string[]
  supporting_root_obs_ids?: string[]
  refuting_root_obs_ids?: string[]
}

export interface GraphClaimNode {
  claim_id: string
  predicate: string
  entity_id?: string
  args?: string[]
  polarity?: string
  epistemic_status?: EpistemicStatus
  root_obs_ids?: string[]
  space_path?: string
}

export interface GraphObservationNode {
  obs_id: string
  space_path?: string
  source_id?: string
  source_kind?: string
  excerpt?: string
  entity_id?: string
  claim_id?: string
  title?: string
  blob_id?: string
  external_url?: string
  media_category?: MediaCategory
  timestamps?: MediaTimestamp[]
}

export interface VisibleFootprint {
  space_path: string
  hoisted?: boolean
  read_only?: boolean
}

export interface GraphPreviewResp {
  root_entity_id: string
  nodes: GraphNode[]
  edges: GraphEdge[]
  standalone_claims?: GraphClaimNode[]
  observations?: GraphObservationNode[]
  visible_footprints?: VisibleFootprint[]
  restricted_refs?: number
  hoist_blocked_by_restricted_refs?: boolean
  recommended_lca?: string
  affected_sibling_spaces?: number
  recommendation?: string
}

export interface ReviewLinkReq {
  side: PeerReviewSide
  expected_version: number
  approve: boolean
  comment: string
}

export interface GraphApi {
  preview(req: GraphPreviewReq, options?: { signal?: AbortSignal }): Promise<GraphPreviewResp>
  reviewLink(linkId: string, req: ReviewLinkReq): Promise<unknown>
  revokeLink(linkId: string, reason: string): Promise<void>
  evalScope(req: ScopeRequest, options?: { signal?: AbortSignal }): Promise<EvalResponse>
  revalidate(
    currentRequest: ScopeRequest,
    asyncResult: AsyncEvalResult,
    options?: { signal?: AbortSignal },
  ): Promise<RevalidateResponse>
  getBlobMeta(blobId: string, options?: { signal?: AbortSignal }): Promise<BlobMeta>
  getCatalog?(options?: { signal?: AbortSignal }): Promise<CatalogResp>
  getWiki?(
    entityId: string,
    options?: { version?: number; signal?: AbortSignal },
  ): Promise<WikiReadResp>
  resolveDelegationCompletion?(
    taskId: string,
  ): Promise<AsyncEvalResult | null> | AsyncEvalResult | null
}

export class HttpGraphApi implements GraphApi {
  private readonly client: EryaApiClient
  private readonly wiki: HttpWikiApi

  constructor(client?: EryaApiClient) {
    this.client =
      client ??
      new EryaApiClient({
        getCredentials: () => activeCredentials(),
      })
    this.wiki = new HttpWikiApi(this.client)
  }

  preview(
    req: GraphPreviewReq,
    options: { signal?: AbortSignal } = {},
  ): Promise<GraphPreviewResp> {
    return this.client.request<GraphPreviewResp>('POST', '/api/v1/entities/preview', {
      body: req,
      signal: options.signal,
    })
  }

  reviewLink(linkId: string, req: ReviewLinkReq): Promise<unknown> {
    return this.client.request<unknown>(
      'POST',
      `/api/v1/links/${encodeURIComponent(linkId)}/review`,
      { body: req },
    )
  }

  async revokeLink(linkId: string, reason: string): Promise<void> {
    if (this.wiki.revokeLink) {
      await this.wiki.revokeLink(linkId, reason)
      return
    }
    await this.client.request<unknown>(
      'POST',
      `/api/v1/links/${encodeURIComponent(linkId)}/revoke`,
      { body: { reason } },
    )
  }

  evalScope(req: ScopeRequest, options: { signal?: AbortSignal } = {}): Promise<EvalResponse> {
    return this.wiki.evalScope(req, options)
  }

  revalidate(
    currentRequest: ScopeRequest,
    asyncResult: AsyncEvalResult,
    options: { signal?: AbortSignal } = {},
  ): Promise<RevalidateResponse> {
    return this.wiki.revalidate(currentRequest, asyncResult, options)
  }

  getBlobMeta(blobId: string, options: { signal?: AbortSignal } = {}): Promise<BlobMeta> {
    return this.wiki.getBlobMeta(blobId, options)
  }

  getCatalog(options: { signal?: AbortSignal } = {}): Promise<CatalogResp> {
    if (typeof this.wiki.getCatalog === 'function') {
      return this.wiki.getCatalog(options)
    }
    return this.client.request<CatalogResp>('GET', '/api/v1/catalog', {
      signal: options.signal,
    })
  }

  getWiki(
    entityId: string,
    options: { version?: number; signal?: AbortSignal } = {},
  ): Promise<WikiReadResp> {
    return this.wiki.getWiki(entityId, options)
  }
}

export function graphMediaApi(api: GraphApi): WikiApi {
  return {
    getWiki: () => Promise.reject(new Error('not available')),
    getDraft: () => Promise.reject(new Error('not available')),
    putDraft: () => Promise.reject(new Error('not available')),
    deleteDraft: () => Promise.reject(new Error('not available')),
    querySpace: () => Promise.reject(new Error('not available')),
    evalScope: (req, options) => api.evalScope(req, options),
    revalidate: (req, res, options) => api.revalidate(req, res, options),
    updateEntitySettings: () => Promise.reject(new Error('not available')),
    getBlobMeta: (blobId, options) => api.getBlobMeta(blobId, options),
    getCatalog: api.getCatalog ? (options) => api.getCatalog!(options) : undefined,
    revokeLink: (linkId, reason) => api.revokeLink(linkId, reason),
    resolveDelegationCompletion: api.resolveDelegationCompletion
      ? (taskId) => api.resolveDelegationCompletion!(taskId)
      : undefined,
  }
}
