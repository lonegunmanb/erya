export type PrincipalKind = 'USER' | 'AGENT' | 'SERVICE' | string

export interface ApiErrorEnvelope {
  code: string
  message: string
  details?: unknown
}

export interface PredicateConflict {
  predicate: string
  spaces: string[]
}

export interface PredicateConflictDetails {
  conflicts: PredicateConflict[]
}

export interface SessionResponse {
  expires_at: string
}

export type SearchKind = 'ENTITY' | 'TERM' | 'OBSERVATION' | 'REVISION'

export interface SearchQuery {
  query: string
  spacePrefix?: string
  kinds?: SearchKind[]
  limit?: number
}

export interface SearchHit {
  doc_id: string
  space_path: string
  kind: SearchKind | string
  entity_id?: string | null
  title: string
  snippet: string
  rev_id?: number | null
  score: number
}

export interface SearchResponse {
  hits: SearchHit[]
}

export interface SearchApi {
  search(
    query: SearchQuery,
    options?: { signal?: AbortSignal; credentials?: AuthCredentials },
  ): Promise<SearchResponse>
}

export interface CognitiveActor {
  kind?: string
  identity_id?: string
  on_behalf_of_user?: string
  batch_id?: string
  [key: string]: unknown
}

export interface CognitiveEvent {
  type: string
  space_path?: string
  rev_id?: number
  pending_id?: string
  fact_key?: string
  before_status?: string
  after_status?: string
  root_obs_ids?: string[]
  target_id?: string
  has_tombstones?: boolean
  actor?: CognitiveActor
  summary?: string
  [key: string]: unknown
}

export interface JournalRecord {
  cursor: number
  journal_epoch: number
  idempotency_key?: string
  event: CognitiveEvent
}

export type StreamFrameKind = 'event' | 'gap' | 'heartbeat'

export interface StreamFrame {
  kind: StreamFrameKind | string
  journal_epoch: number
  next_cursor: number
  record?: JournalRecord | null
  gap_reason?: string | null
}

export interface AuthCredentials {
  token: string
  principalKind: PrincipalKind
  identityId: string
  onBehalfOf?: string
  batchId?: string
  delegationToken?: string
}

export interface HealthResponse {
  status: string
}
