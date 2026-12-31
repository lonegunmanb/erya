import { ApiError, EryaApiClient } from './client'
import { activeCredentials } from './session'

export type OverlayStatus = 'DRAFT' | 'PENDING_REVIEW' | 'APPLIED' | 'DISCARDED' | string
export interface OverlayMeta {
  overlay_id: string
  title: string
  space_path: string
  status: OverlayStatus
  current_rev?: number
  description_markdown?: string
  description_version?: number
  base_rev_id?: number
  has_working_changes?: boolean
  working_item_count?: number
  working_count?: number
  soft_drift?: boolean
  [key: string]: unknown
}
export interface OverlayRevision { [key: string]: unknown }
export interface OverlayItem { [key: string]: unknown }
export interface OverlayItemOp { [key: string]: unknown }
export interface OverlayComment { [key: string]: unknown }
export interface OverlayApiOptions { signal?: AbortSignal; delegationToken?: string; headers?: Record<string, string> }
export interface OverlayListQuery { space_path?: string; space?: string; status?: string }
export interface CreateOverlayInput { space_path: string; title: string; description_markdown?: string }
export interface UpdateOverlayDescriptionInput { expected_description_version: number; description_markdown: string }
export interface BatchWriteOverlayItemsBaseInput {
  items: OverlayItem[]
  summary?: string
}
export type BatchWriteOverlayItemsInput =
  | (BatchWriteOverlayItemsBaseInput & { stage_only: true; expected_overlay_rev?: number })
  | (BatchWriteOverlayItemsBaseInput & { stage_only?: false; expected_overlay_rev: number })
export interface CheckpointOverlayInput { expected_overlay_rev: number; summary?: string }
export interface RollbackOverlayInput { expected_overlay_rev: number; target_rev: number; summary?: string }
export interface EvalOverlayInput { rev?: number; include_working?: boolean; max_created_facts?: number }
export interface OverlayGraphDiffQuery {
  rev?: number
  include_working?: boolean
  diff_only?: boolean
  max_nodes?: number
  center_entity_id?: string
}
export interface OverlayEntityQuery { rev?: number; include_working?: boolean }
export interface SubmitOverlayReviewInput { expected_overlay_rev: number }
export interface ApplyOverlayInput {
  expected_overlay_rev: number
  operation_id?: string
  apply_summary?: string
}
export interface AddOverlayCommentInput {
  body: string
  parent_comment_id?: string
  anchor_ref?: string
  target_kind?: string
  space_path?: string
}
export interface ResolveOverlayCommentInput {
  resolved?: boolean
  target_kind?: string
  space_path?: string
}

export const OVERLAY_ERROR_CODES = [
  'INVALID_WIKI_SYNTAX', 'INVALID_INPUT', 'AGENT_MODE_READ_ONLY', 'OVERLAY_REVIEW_REQUIRED',
  'SPACE_NOT_FOUND', 'NOT_FOUND', 'SPACE_ARCHIVED', 'STALE_OVERLAY_REVISION',
  'OVERLAY_CONFLICT', 'OVERLAY_HAS_UNCOMMITTED_WORKING', 'OVERLAY_TERMINAL',
  'PAYLOAD_TOO_LARGE', 'PRINCIPLE_CARD_APPLY_UNSUPPORTED', 'OVERLAY_STORE_UNAVAILABLE',
] as const
export type OverlayErrorCode = (typeof OVERLAY_ERROR_CODES)[number]
export function isOverlayErrorCode(code: string): code is OverlayErrorCode {
  return (OVERLAY_ERROR_CODES as readonly string[]).includes(code)
}

function path(id: string, suffix = ''): string {
  return `/api/v1/overlays/${encodeURIComponent(id)}${suffix}`
}
function query(values: object): URLSearchParams | undefined {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(values as Record<string, string | number | boolean | undefined>)) {
    if (value !== undefined) params.set(key, String(value))
  }
  return params.size ? params : undefined
}

export interface OverlayApi {
  createOverlay(input: CreateOverlayInput, options?: OverlayApiOptions): Promise<OverlayMeta>
  listOverlays(query?: OverlayListQuery, options?: OverlayApiOptions): Promise<OverlayMeta[]>
  getOverlay(overlayId: string, options?: OverlayApiOptions): Promise<OverlayMeta>
  updateOverlayDescription(overlayId: string, input: UpdateOverlayDescriptionInput, options?: OverlayApiOptions): Promise<OverlayMeta>
  putOverlayWorking(overlayId: string, ops: OverlayItemOp[], options?: OverlayApiOptions): Promise<unknown>
  discardOverlayWorking(overlayId: string, options?: OverlayApiOptions): Promise<void>
  batchWriteOverlayItems(overlayId: string, input: BatchWriteOverlayItemsInput, options?: OverlayApiOptions): Promise<unknown>
  checkpointOverlay(overlayId: string, input: CheckpointOverlayInput, options?: OverlayApiOptions): Promise<OverlayRevision>
  listOverlayRevisions(overlayId: string, options?: OverlayApiOptions): Promise<OverlayRevision[]>
  diffOverlayRevisions(overlayId: string, fromRev: number, toRev: number, options?: OverlayApiOptions): Promise<unknown>
  rollbackOverlay(overlayId: string, input: RollbackOverlayInput, options?: OverlayApiOptions): Promise<OverlayRevision>
  evalOverlay(overlayId: string, input?: EvalOverlayInput, options?: OverlayApiOptions): Promise<unknown>
  getOverlayGraphDiff(overlayId: string, input?: OverlayGraphDiffQuery, options?: OverlayApiOptions): Promise<unknown>
  getOverlayEntity(overlayId: string, entityId: string, input?: OverlayEntityQuery, options?: OverlayApiOptions): Promise<unknown>
  submitOverlayReview(overlayId: string, input: SubmitOverlayReviewInput, options?: OverlayApiOptions): Promise<OverlayMeta>
  applyOverlay(overlayId: string, input: ApplyOverlayInput, options?: OverlayApiOptions): Promise<unknown>
  discardOverlay(overlayId: string, options?: OverlayApiOptions): Promise<OverlayMeta>
  listOverlayComments(overlayId: string, options?: OverlayApiOptions): Promise<{ comments: OverlayComment[] }>
  addOverlayComment(overlayId: string, input: AddOverlayCommentInput, options?: OverlayApiOptions): Promise<OverlayComment>
  resolveOverlayComment(overlayId: string, commentId: string, input?: ResolveOverlayCommentInput, options?: OverlayApiOptions): Promise<OverlayComment>
}

export class HttpOverlayApi implements OverlayApi {
  private readonly client: EryaApiClient
  constructor(client?: EryaApiClient) {
    this.client = client ?? new EryaApiClient({ getCredentials: () => activeCredentials() })
  }
  private request<T>(method: string, url: string, options: OverlayApiOptions = {}, body?: unknown, params?: URLSearchParams): Promise<T> {
    return this.client.request<T>(method, url, { body, params, signal: options.signal, delegationToken: options.delegationToken, headers: options.headers })
  }
  createOverlay(input: CreateOverlayInput, options?: OverlayApiOptions) { return this.request<OverlayMeta>('POST', '/api/v1/overlays', options, input) }
  listOverlays(input: OverlayListQuery = {}, options?: OverlayApiOptions) { return this.request<OverlayMeta[]>('GET', '/api/v1/overlays', options, undefined, query(input)) }
  getOverlay(id: string, options?: OverlayApiOptions) { return this.request<OverlayMeta>('GET', path(id), options) }
  updateOverlayDescription(id: string, input: UpdateOverlayDescriptionInput, options?: OverlayApiOptions) { return this.request<OverlayMeta>('PATCH', path(id, '/description'), options, input) }
  putOverlayWorking(id: string, ops: OverlayItemOp[], options?: OverlayApiOptions) { return this.request('PUT', path(id, '/working'), options, { ops }) }
  discardOverlayWorking(id: string, options?: OverlayApiOptions) { return this.request<void>('DELETE', path(id, '/working'), options) }
  batchWriteOverlayItems(id: string, input: BatchWriteOverlayItemsInput, options?: OverlayApiOptions) {
    if (input.stage_only !== true && input.expected_overlay_rev === undefined) {
      return Promise.reject(new ApiError(400, 'INVALID_INPUT', 'stage_only=false 时必须提供 expected_overlay_rev'))
    }
    return this.request('POST', path(id, '/items:batch'), options, input)
  }
  checkpointOverlay(id: string, input: CheckpointOverlayInput, options?: OverlayApiOptions) { return this.request<OverlayRevision>('POST', path(id, '/checkpoint'), options, input) }
  listOverlayRevisions(id: string, options?: OverlayApiOptions) { return this.request<OverlayRevision[]>('GET', path(id, '/revisions'), options) }
  diffOverlayRevisions(id: string, fromRev: number, toRev: number, options?: OverlayApiOptions) { return this.request('GET', path(id, '/diff'), options, undefined, query({ from_rev: fromRev, to_rev: toRev })) }
  rollbackOverlay(id: string, input: RollbackOverlayInput, options?: OverlayApiOptions) { return this.request<OverlayRevision>('POST', path(id, '/rollback'), options, input) }
  evalOverlay(id: string, input: EvalOverlayInput = {}, options?: OverlayApiOptions) { return this.request('POST', path(id, '/eval'), options, input) }
  getOverlayGraphDiff(id: string, input: OverlayGraphDiffQuery = {}, options?: OverlayApiOptions) { return this.request('GET', path(id, '/graph-diff'), options, undefined, query(input)) }
  getOverlayEntity(id: string, entityId: string, input: OverlayEntityQuery = {}, options?: OverlayApiOptions) { return this.request('GET', `${path(id, '/entities/')}${encodeURIComponent(entityId)}`, options, undefined, query(input)) }
  submitOverlayReview(id: string, input: SubmitOverlayReviewInput, options?: OverlayApiOptions) { return this.request<OverlayMeta>('POST', path(id, '/submit-review'), options, input) }
  applyOverlay(id: string, input: ApplyOverlayInput, options?: OverlayApiOptions) { return this.request('POST', path(id, '/apply'), options, input) }
  discardOverlay(id: string, options?: OverlayApiOptions) { return this.request<OverlayMeta>('POST', path(id, '/discard'), options) }
  listOverlayComments(id: string, options?: OverlayApiOptions) { return this.request<{ comments: OverlayComment[] }>('GET', path(id, '/comments'), options) }
  addOverlayComment(id: string, input: AddOverlayCommentInput, options?: OverlayApiOptions) { return this.request<OverlayComment>('POST', path(id, '/comments'), options, input) }
  resolveOverlayComment(id: string, commentId: string, input: ResolveOverlayCommentInput = {}, options?: OverlayApiOptions) { return this.request<OverlayComment>('POST', `${path(id, '/comments/')}${encodeURIComponent(commentId)}/resolve`, options, input) }
}

export const createOverlayApi = (client?: EryaApiClient): OverlayApi => new HttpOverlayApi(client)
