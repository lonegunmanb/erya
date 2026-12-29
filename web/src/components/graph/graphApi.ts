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

export interface SpaceQueryEvalResp {
  snapshot?: {
    mentions?: {
      canonical_by_mention?: Record<string, string>
      cluster_members?: Record<string, string[]>
    }
    facts?: Record<string, SpaceGroundedFact>
    ordered_facts?: SpaceGroundedFact[]
  }
}

export interface SpaceGroundedFact {
  fact_key?: string
  predicate: string
  args?: string[]
  status?: EpistemicStatus
  supporting_root_obs_ids?: string[]
  refuting_root_obs_ids?: string[]
}

export interface SpaceRawStateResp {
  state?: {
    space_path?: string
    ledger?: {
      observations?: Record<
        string,
        {
          id: string
          space_path?: string
          source_id?: string
          source_kind?: string
          excerpt?: string
          title?: string
          blob_id?: string
          external_url?: string
          media_category?: MediaCategory
          timestamps?: MediaTimestamp[]
        }
      >
      mentions?: Record<
        string,
        {
          id: string
          obs_id?: string
          entity_kind?: string
          surface_text?: string
        }
      >
    }
  }
}

export function buildSpaceGraphPreview(
  spacePath: string,
  evalResp: SpaceQueryEvalResp | null | undefined,
  rawResp: SpaceRawStateResp | null | undefined,
  catalogRegistry?: Record<
    string,
    {
      entity_id?: string
      owner_space_path?: string
      visibility?: string
      object_kind?: string
      archived?: boolean
    }
  > | null,
): GraphPreviewResp {
  const canonicalByMention = evalResp?.snapshot?.mentions?.canonical_by_mention ?? {}
  const clusterMembers = evalResp?.snapshot?.mentions?.cluster_members ?? {}
  const rawMentions = rawResp?.state?.ledger?.mentions ?? {}
  const rawObservations = rawResp?.state?.ledger?.observations ?? {}

  const resolveCanonical = (id: string): string => canonicalByMention[id] || id

  const nodeMap = new Map<string, GraphNode>()
  const ensureNode = (rawId: string): GraphNode => {
    const id = resolveCanonical(rawId)
    const existing = nodeMap.get(id)
    if (existing) return existing
    const mention = rawMentions[id] ?? rawMentions[rawId]
    const members = clusterMembers[id] ?? []
    let surfaceText = mention?.surface_text?.trim() ?? ''
    let entityKind = mention?.entity_kind?.trim() ?? ''
    if (!surfaceText || !entityKind) {
      for (const memberId of members) {
        const m = rawMentions[memberId]
        if (!surfaceText && m?.surface_text?.trim()) surfaceText = m.surface_text.trim()
        if (!entityKind && m?.entity_kind?.trim()) entityKind = m.entity_kind.trim()
      }
    }
    const meta = catalogRegistry?.[id]
    const node: GraphNode = {
      entity_id: id,
      label: surfaceText || id,
      entity_kind: entityKind || meta?.object_kind || undefined,
      visible_spaces: [spacePath],
      total_degree: 0,
      visibility: meta?.visibility ?? 'INTERNAL',
    }
    nodeMap.set(id, node)
    return node
  }

  for (const canonicalId of Object.keys(clusterMembers)) {
    ensureNode(canonicalId)
  }
  for (const mentionId of Object.keys(rawMentions)) {
    ensureNode(mentionId)
  }
  if (catalogRegistry) {
    for (const [id, meta] of Object.entries(catalogRegistry)) {
      if (meta?.archived) continue
      if (meta?.owner_space_path === spacePath) {
        ensureNode(id)
      }
    }
  }

  const facts =
    evalResp?.snapshot?.ordered_facts ?? Object.values(evalResp?.snapshot?.facts ?? {})
  const edges: GraphEdge[] = []
  const standaloneClaims: GraphClaimNode[] = []
  const referencedObsIds = new Set<string>()
  const degreeByEntity = new Map<string, number>()

  for (const fact of facts) {
    const args = fact.args ?? []
    const supporting = fact.supporting_root_obs_ids ?? []
    const refuting = fact.refuting_root_obs_ids ?? []
    const rootObsIds = Array.from(new Set([...supporting, ...refuting]))
    for (const oid of rootObsIds) referencedObsIds.add(oid)

    if (args.length === 2) {
      const fromId = resolveCanonical(args[0])
      const toId = resolveCanonical(args[1])
      ensureNode(fromId)
      ensureNode(toId)
      edges.push({
        space_path: spacePath,
        from_entity: fromId,
        to_entity: toId,
        predicate: fact.predicate,
        link_status: 'ACTIVE',
        epistemic_status: fact.status,
        root_obs_ids: rootObsIds,
        supporting_root_obs_ids: supporting,
        refuting_root_obs_ids: refuting,
      })
      degreeByEntity.set(fromId, (degreeByEntity.get(fromId) ?? 0) + 1)
      degreeByEntity.set(toId, (degreeByEntity.get(toId) ?? 0) + 1)
    } else if (args.length === 1) {
      const entityId = resolveCanonical(args[0])
      ensureNode(entityId)
      standaloneClaims.push({
        claim_id: fact.fact_key || `${fact.predicate}:${entityId}`,
        predicate: fact.predicate,
        entity_id: entityId,
        args: [entityId],
        epistemic_status: fact.status,
        root_obs_ids: rootObsIds,
        space_path: spacePath,
      })
      degreeByEntity.set(entityId, (degreeByEntity.get(entityId) ?? 0) + 1)
    }
  }

  const observations: GraphObservationNode[] = []
  for (const obs of Object.values(rawObservations)) {
    const scopedId = `${spacePath}#${obs.id}`
    const matchedId = referencedObsIds.has(scopedId)
      ? scopedId
      : referencedObsIds.has(obs.id)
        ? obs.id
        : null
    if (!matchedId) continue
    observations.push({
      obs_id: matchedId,
      space_path: obs.space_path || spacePath,
      source_id: obs.source_id,
      source_kind: obs.source_kind,
      excerpt: obs.excerpt,
      title: obs.title,
      blob_id: obs.blob_id,
      external_url: obs.external_url,
      media_category: obs.media_category,
      timestamps: obs.timestamps,
    })
  }

  const MAX_SPACE_PREVIEW_ENTITIES = 120
  const MAX_SPACE_PREVIEW_EDGES = 240
  const MAX_SPACE_PREVIEW_CLAIMS = 80
  const MAX_SPACE_PREVIEW_OBS = 120

  const allNodes = Array.from(nodeMap.values())
    .map((node) => ({
      ...node,
      total_degree: degreeByEntity.get(node.entity_id) ?? 0,
    }))
    .sort((a, b) => a.entity_id.localeCompare(b.entity_id))

  let nodes = allNodes
  let keptEdges = edges
  let keptStandaloneClaims = standaloneClaims
  let keptObservations = observations

  if (allNodes.length > MAX_SPACE_PREVIEW_ENTITIES) {
    const byImportance = [...allNodes].sort(
      (a, b) => (b.total_degree ?? 0) - (a.total_degree ?? 0) || a.entity_id.localeCompare(b.entity_id),
    )
    nodes = byImportance
      .slice(0, MAX_SPACE_PREVIEW_ENTITIES)
      .sort((a, b) => a.entity_id.localeCompare(b.entity_id))
    const keptIds = new Set(nodes.map((n) => n.entity_id))
    keptEdges = edges
      .filter((e) => keptIds.has(e.from_entity) && keptIds.has(e.to_entity))
      .slice(0, MAX_SPACE_PREVIEW_EDGES)
    keptStandaloneClaims = standaloneClaims
      .filter((c) => !c.entity_id || keptIds.has(c.entity_id))
      .slice(0, MAX_SPACE_PREVIEW_CLAIMS)
    const keptObsIds = new Set<string>()
    for (const e of keptEdges) {
      for (const id of e.root_obs_ids ?? []) keptObsIds.add(id)
    }
    for (const c of keptStandaloneClaims) {
      for (const id of c.root_obs_ids ?? []) keptObsIds.add(id)
    }
    keptObservations = observations
      .filter((o) => keptObsIds.has(o.obs_id))
      .slice(0, MAX_SPACE_PREVIEW_OBS)
  }

  let rootEntityId = ''
  let bestDegree = -1
  for (const node of nodes) {
    const deg = node.total_degree ?? 0
    if (deg > bestDegree) {
      bestDegree = deg
      rootEntityId = node.entity_id
    }
  }

  return {
    root_entity_id: rootEntityId,
    nodes,
    edges: keptEdges,
    standalone_claims: keptStandaloneClaims,
    observations: keptObservations,
    visible_footprints: [{ space_path: spacePath }],
  }
}

export interface GraphApi {
  preview(req: GraphPreviewReq, options?: { signal?: AbortSignal }): Promise<GraphPreviewResp>
  previewSpace?(
    spacePath: string,
    options?: {
      signal?: AbortSignal
      catalogRegistry?: Record<
        string,
        {
          entity_id?: string
          owner_space_path?: string
          visibility?: string
          object_kind?: string
          archived?: boolean
        }
      > | null
    },
  ): Promise<GraphPreviewResp>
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

  async previewSpace(
    spacePath: string,
    options: {
      signal?: AbortSignal
      catalogRegistry?: Record<
        string,
        {
          entity_id?: string
          owner_space_path?: string
          visibility?: string
          object_kind?: string
          archived?: boolean
        }
      > | null
    } = {},
  ): Promise<GraphPreviewResp> {
    const [evalResp, rawResp] = await Promise.all([
      this.client.request<SpaceQueryEvalResp>('POST', '/api/v1/spaces/query', {
        body: { space_path: spacePath, kind: 'EVAL_SNAPSHOT' },
        signal: options.signal,
      }),
      this.client.request<SpaceRawStateResp>('POST', '/api/v1/spaces/query', {
        body: { space_path: spacePath, kind: 'RAW_STATE' },
        signal: options.signal,
      }),
    ])
    return buildSpaceGraphPreview(spacePath, evalResp, rawResp, options.catalogRegistry)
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
