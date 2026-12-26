import { ApiError, EryaApiClient } from './client'
import { activeCredentials } from './session'
import type { RetractLinkSpec, WikiPutResp } from './wiki'
import type { WebSocketCtor, WebSocketLike } from './ws'

export const ERR_CODE_STALE_DRAFT_REVISION = 'STALE_DRAFT_REVISION'
export const ERR_CODE_HISTORY_PRUNED = 'HISTORY_PRUNED'
export const ERR_CODE_IDEMPOTENCY_CONFLICT = 'IDEMPOTENCY_CONFLICT'
export const ERR_CODE_INVALID_DELTA = 'INVALID_DELTA'
export const ERR_CODE_PATCH_CONFLICT = 'PATCH_CONFLICT'

/**
 * Single UTF-16 code-unit replacement over [from, to) using normalized '\n'
 * line endings, matching backend `collab.SpanChange`.
 */
export interface SpanChange {
  from: number
  to: number
  insert: string
}

/**
 * One committed linear revision step in `draft_deltas`, matching `collab.DraftDelta`.
 */
export interface DraftDelta {
  draft_id: string
  rev: number
  base_rev: number
  changes: SpanChange[]
  editor_principal?: string
  delegation_id?: string
  operation_id?: string
  created_at: string
}

/**
 * Committed operation receipt stored under an independent lifecycle from
 * `draft_deltas`, matching `collab.DraftIdempotencyReceipt`.
 */
export interface DraftIdempotencyReceipt {
  draft_id: string
  operation_id: string
  request_hash: string
  result_rev: number
  response_json: string
  created_at: string
  expires_at: string
}

export interface DraftCollabUserDraft {
  draft_id: string
  draft_rev: number
  owner_user_id: string
  entity_id: string
  content_markdown: string
  summary: string
  last_editor_principal?: string
  delegation_id?: string
  updated_at: string
}

export interface DraftCollabResp extends DraftCollabUserDraft {
  delta?: DraftDelta
  diagnostics: unknown[]
  publishable: boolean
  state_machine?: unknown
  semantic_digest?: string
  outline: unknown[]
  idempotent_replay?: boolean
}

export interface DraftDeltasResp {
  draft_id: string
  current_rev: number
  deltas: DraftDelta[]
}

export interface DraftDeltaSubmitReq {
  expected_rev: number
  changes: SpanChange[]
  operation_id?: string
  summary?: string
}

export interface DraftCollabPutReq {
  expected_rev?: number
  content_markdown: string
  summary: string
  operation_id?: string
}

export interface DraftStaleRevisionDetails {
  current_rev: number
  missing_deltas?: DraftDelta[]
}

export interface DraftHistoryPrunedDetails {
  draft_id: string
  draft_rev: number
  content_markdown: string
  summary?: string
  updated_at: string
  diagnostics: unknown[]
  publishable: boolean
  outline: unknown[]
}

/**
 * Dual-CAS publish payload matching `server.WikiPublishDraftReq`.
 */
export interface WikiPublishDraftReq {
  draft_id: string
  expected_draft_rev: number
  expected_document_version: number
  summary?: string
  retract_links?: RetractLinkSpec[]
}

/**
 * Transient L3 WebSocket frame pushed after a committed SQLite draft
 * transaction, matching `server.DraftCollabFrame`.
 */
export interface DraftCollabFrame {
  kind: 'draft_updated' | 'draft_deleted' | string
  type?: string
  draft_id: string
  entity_id?: string
  owner_user_id?: string
  draft_rev: number
  editor_principal?: string
  last_editor_principal?: string
  delegation_id?: string
  operation_id?: string
  changes?: SpanChange[]
  updated_at: string
}

export interface DraftSocketHandlers {
  onFrame?: (frame: DraftCollabFrame) => void
  onOpen?: () => void
  onClose?: () => void
  onError?: (error: Error) => void
  webSocketCtor?: WebSocketCtor
  location?: Pick<Location, 'protocol' | 'host'>
}

export interface DraftSocketHandle {
  close(): void
  readonly url: string
}

export interface DraftCollabApi {
  getDraftByEntity(entityId: string, options?: { signal?: AbortSignal }): Promise<DraftCollabResp>
  getDraftById(draftId: string, options?: { signal?: AbortSignal }): Promise<DraftCollabResp>
  putDraftCAS(
    target: { draftId?: string; entityId?: string },
    req: DraftCollabPutReq,
    options?: { signal?: AbortSignal },
  ): Promise<DraftCollabResp>
  submitDelta(
    draftId: string,
    req: DraftDeltaSubmitReq,
    options?: { signal?: AbortSignal },
  ): Promise<DraftCollabResp>
  listDeltas(
    draftId: string,
    afterRev: number,
    options?: { signal?: AbortSignal },
  ): Promise<DraftDeltasResp>
  getReceipt(
    draftId: string,
    operationId: string,
    options?: { signal?: AbortSignal },
  ): Promise<DraftIdempotencyReceipt>
  publishDraft(
    entityId: string,
    req: WikiPublishDraftReq,
    options?: { signal?: AbortSignal },
  ): Promise<WikiPutResp>
  deleteDraftCAS(
    draftId: string,
    expectedRev: number,
    options?: { signal?: AbortSignal },
  ): Promise<void>
  connectDraftSocket?(draftId: string, handlers: DraftSocketHandlers): DraftSocketHandle
}

export function normalizeLineEndings(text: string): string {
  return text.replace(/\r\n/g, '\n').replace(/\r/g, '\n')
}

export function applySpanChangesToText(doc: string, changes: readonly SpanChange[]): string {
  const normalized = normalizeLineEndings(doc)
  if (changes.length === 0) {
    return normalized
  }
  const sorted = [...changes].sort((a, b) => a.from - b.from || a.to - b.to)
  let out = ''
  let cursor = 0
  for (const ch of sorted) {
    if (ch.from < cursor || ch.to < ch.from || ch.to > normalized.length) {
      throw new RangeError(
        `Invalid UTF-16 span change [${ch.from}, ${ch.to}) for doc length ${normalized.length}`,
      )
    }
    out += normalized.slice(cursor, ch.from) + normalizeLineEndings(ch.insert)
    cursor = ch.to
  }
  out += normalized.slice(cursor)
  return out
}

export function isHistoryPrunedError(error: unknown): error is ApiError {
  return (
    error instanceof ApiError &&
    (error.status === 410 || error.code === ERR_CODE_HISTORY_PRUNED)
  )
}

export function extractHistoryPrunedDetails(error: unknown): DraftHistoryPrunedDetails | null {
  if (!(error instanceof ApiError) || !error.details || typeof error.details !== 'object') {
    return null
  }
  const details = error.details as Partial<DraftHistoryPrunedDetails>
  if (
    typeof details.draft_id !== 'string' ||
    typeof details.draft_rev !== 'number' ||
    typeof details.content_markdown !== 'string'
  ) {
    return null
  }
  return {
    draft_id: details.draft_id,
    draft_rev: details.draft_rev,
    content_markdown: normalizeLineEndings(details.content_markdown),
    summary: typeof details.summary === 'string' ? details.summary : undefined,
    updated_at: typeof details.updated_at === 'string' ? details.updated_at : '',
    diagnostics: Array.isArray(details.diagnostics) ? details.diagnostics : [],
    publishable: details.publishable === true,
    outline: Array.isArray(details.outline) ? details.outline : [],
  }
}

export function isStaleDraftRevisionError(error: unknown): error is ApiError {
  return (
    error instanceof ApiError &&
    error.status === 409 &&
    error.code === ERR_CODE_STALE_DRAFT_REVISION
  )
}

export function extractStaleDraftRevisionDetails(
  error: unknown,
): DraftStaleRevisionDetails | null {
  if (!(error instanceof ApiError) || !error.details || typeof error.details !== 'object') {
    return null
  }
  const details = error.details as Partial<DraftStaleRevisionDetails>
  if (typeof details.current_rev !== 'number' || !Number.isFinite(details.current_rev)) {
    return null
  }
  return {
    current_rev: details.current_rev,
    missing_deltas: Array.isArray(details.missing_deltas)
      ? details.missing_deltas
      : undefined,
  }
}

export function buildDraftWebSocketUrl(
  draftId: string,
  location: Pick<Location, 'protocol' | 'host'> = globalThis.location,
): string {
  const protocol = location?.protocol === 'https:' ? 'wss:' : 'ws:'
  const host = location?.host || 'localhost'
  const params = new URLSearchParams()
  params.set('channel', 'drafts')
  if (draftId.trim() !== '') {
    params.set('draft_id', draftId.trim())
  }
  return `${protocol}//${host}/api/v1/ws?${params.toString()}`
}

export function connectDraftCollabSocket(
  draftId: string,
  handlers: DraftSocketHandlers = {},
): DraftSocketHandle {
  const url = buildDraftWebSocketUrl(draftId, handlers.location)
  const ctor =
    handlers.webSocketCtor ??
    (globalThis.WebSocket as unknown as WebSocketCtor | undefined)
  if (!ctor) {
    handlers.onError?.(new Error('实时草稿协同连接不可用'))
    return {
      url,
      close() {
        // no-op when WebSocket is unavailable
      },
    }
  }
  let ws: WebSocketLike | null = null
  let closed = false
  try {
    ws = new ctor(url)
  } catch {
    handlers.onError?.(new Error('无法建立实时草稿协同连接'))
    return {
      url,
      close() {
        closed = true
      },
    }
  }
  ws.onopen = () => {
    if (!closed) {
      handlers.onOpen?.()
    }
  }
  ws.onmessage = (event) => {
    if (closed || typeof event.data !== 'string') {
      return
    }
    try {
      const parsed = JSON.parse(event.data) as Partial<DraftCollabFrame>
      if (
        !parsed ||
        typeof parsed !== 'object' ||
        typeof parsed.kind !== 'string' ||
        typeof parsed.draft_id !== 'string'
      ) {
        return
      }
      handlers.onFrame?.(parsed as DraftCollabFrame)
    } catch {
      handlers.onError?.(new Error('忽略无法解析的草稿协同帧'))
    }
  }
  ws.onerror = () => {
    if (!closed) {
      handlers.onError?.(new Error('草稿协同实时连接出错'))
    }
  }
  ws.onclose = () => {
    if (!closed) {
      handlers.onClose?.()
    }
  }
  return {
    url,
    close() {
      closed = true
      if (!ws) {
        return
      }
      ws.onopen = null
      ws.onmessage = null
      ws.onerror = null
      ws.onclose = null
      try {
        if (ws.readyState === 0 || ws.readyState === 1) {
          ws.close()
        }
      } catch {
        // Ignore teardown errors on already closing socket.
      }
      ws = null
    },
  }
}

export function createDraftCollabApi(
  client: EryaApiClient = new EryaApiClient({ getCredentials: () => activeCredentials() }),
): DraftCollabApi {
  return {
    getDraftByEntity(entityId, options = {}) {
      const params = new URLSearchParams()
      params.set('entity_id', entityId)
      return client.request<DraftCollabResp>('GET', '/api/v1/drafts', {
        params,
        signal: options.signal,
      })
    },
    getDraftById(draftId, options = {}) {
      return client.request<DraftCollabResp>(
        'GET',
        `/api/v1/drafts/${encodeURIComponent(draftId)}`,
        { signal: options.signal },
      )
    },
    putDraftCAS(target, req, options = {}) {
      if (target.draftId && target.draftId.trim() !== '') {
        return client.request<DraftCollabResp>(
          'PUT',
          `/api/v1/drafts/${encodeURIComponent(target.draftId.trim())}`,
          { body: req, signal: options.signal },
        )
      }
      const params = new URLSearchParams()
      if (target.entityId && target.entityId.trim() !== '') {
        params.set('entity_id', target.entityId.trim())
      }
      return client.request<DraftCollabResp>('PUT', '/api/v1/drafts', {
        params,
        body: req,
        signal: options.signal,
      })
    },
    submitDelta(draftId, req, options = {}) {
      return client.request<DraftCollabResp>(
        'POST',
        `/api/v1/drafts/${encodeURIComponent(draftId)}/deltas`,
        { body: req, signal: options.signal },
      )
    },
    listDeltas(draftId, afterRev, options = {}) {
      const params = new URLSearchParams()
      params.set('after_rev', String(Math.max(0, Math.trunc(afterRev))))
      return client.request<DraftDeltasResp>(
        'GET',
        `/api/v1/drafts/${encodeURIComponent(draftId)}/deltas`,
        { params, signal: options.signal },
      )
    },
    getReceipt(draftId, operationId, options = {}) {
      return client.request<DraftIdempotencyReceipt>(
        'GET',
        `/api/v1/drafts/${encodeURIComponent(draftId)}/receipts/${encodeURIComponent(operationId)}`,
        { signal: options.signal },
      )
    },
    publishDraft(entityId, req, options = {}) {
      return client.request<WikiPutResp>(
        'POST',
        `/api/v1/wiki/${encodeURIComponent(entityId)}/publish-draft`,
        { body: req, signal: options.signal },
      )
    },
    deleteDraftCAS(draftId, expectedRev, options = {}) {
      const params = new URLSearchParams()
      params.set('expected_rev', String(Math.max(0, Math.trunc(expectedRev))))
      return client.request<void>(
        'DELETE',
        `/api/v1/drafts/${encodeURIComponent(draftId)}`,
        { params, signal: options.signal },
      )
    },
    connectDraftSocket(draftId, handlers) {
      return connectDraftCollabSocket(draftId, handlers)
    },
  }
}

export interface ThreeWayMergeResult {
  merged: string
  hasConflict: boolean
}

interface LineHunk {
  baseStart: number
  baseEnd: number
  replacement: string[]
}

function splitLines(text: string): string[] {
  return text === '' ? [] : text.split('\n')
}

/**
 * Computes minimal LCS-based hunks transforming `base` lines into `target` lines.
 */
function diffToBaseHunks(base: readonly string[], target: readonly string[]): LineHunk[] {
  const m = base.length
  const n = target.length
  const dp: number[][] = Array.from({ length: m + 1 }, () => new Array<number>(n + 1).fill(0))
  for (let i = m - 1; i >= 0; i -= 1) {
    for (let j = n - 1; j >= 0; j -= 1) {
      if (base[i] === target[j]) {
        dp[i][j] = dp[i + 1][j + 1] + 1
      } else {
        dp[i][j] = dp[i + 1][j] >= dp[i][j + 1] ? dp[i + 1][j] : dp[i][j + 1]
      }
    }
  }

  // Collect matching (baseIdx, targetIdx) anchor pairs along an LCS.
  const anchors: Array<{ bi: number; ti: number }> = []
  let bi = 0
  let ti = 0
  while (bi < m && ti < n) {
    if (base[bi] === target[ti]) {
      anchors.push({ bi, ti })
      bi += 1
      ti += 1
    } else if (dp[bi + 1][ti] >= dp[bi][ti + 1]) {
      bi += 1
    } else {
      ti += 1
    }
  }
  anchors.push({ bi: m, ti: n })

  const hunks: LineHunk[] = []
  let prevB = 0
  let prevT = 0
  for (const anchor of anchors) {
    if (anchor.bi > prevB || anchor.ti > prevT) {
      hunks.push({
        baseStart: prevB,
        baseEnd: anchor.bi,
        replacement: target.slice(prevT, anchor.ti),
      })
    }
    prevB = anchor.bi + 1
    prevT = anchor.ti + 1
  }
  return hunks
}

function hunksOverlap(a: LineHunk, b: LineHunk): boolean {
  // Two pure insertions at the exact same base offset overlap.
  if (a.baseStart === a.baseEnd && b.baseStart === b.baseEnd) {
    return a.baseStart === b.baseStart
  }
  // A pure insertion strictly inside a non-empty edit range overlaps;
  // at the boundary of a deletion/replacement it does not overlap.
  if (a.baseStart === a.baseEnd) {
    return a.baseStart > b.baseStart && a.baseStart < b.baseEnd
  }
  if (b.baseStart === b.baseEnd) {
    return b.baseStart > a.baseStart && b.baseStart < a.baseEnd
  }
  return a.baseStart < b.baseEnd && b.baseStart < a.baseEnd
}

function applyHunksOverSpan(
  base: readonly string[],
  spanStart: number,
  spanEnd: number,
  hunks: readonly LineHunk[],
): string[] {
  const out: string[] = []
  let cursor = spanStart
  for (const h of hunks) {
    while (cursor < h.baseStart) {
      out.push(base[cursor])
      cursor += 1
    }
    out.push(...h.replacement)
    cursor = h.baseEnd
  }
  while (cursor < spanEnd) {
    out.push(base[cursor])
    cursor += 1
  }
  return out
}

/**
 * Deterministic LCS hunk-based three-way merge for `410 HISTORY_PRUNED` recovery.
 * Cleanly combines independent insertions/deletions/edits without index drift,
 * deduplicates identical changes, and flags overlapping divergent hunks with
 * explicit conflict markers. Never silently discards local edits.
 */
export function threeWayMergeMarkdown(
  baseText: string,
  localText: string,
  serverText: string,
): ThreeWayMergeResult {
  const base = normalizeLineEndings(baseText)
  const local = normalizeLineEndings(localText)
  const server = normalizeLineEndings(serverText)

  if (local === server) {
    return { merged: server, hasConflict: false }
  }
  if (local === base) {
    return { merged: server, hasConflict: false }
  }
  if (server === base) {
    return { merged: local, hasConflict: false }
  }

  const baseLines = splitLines(base)
  const localLines = splitLines(local)
  const serverLines = splitLines(server)

  const localHunks = diffToBaseHunks(baseLines, localLines)
  const serverHunks = diffToBaseHunks(baseLines, serverLines)

  const out: string[] = []
  let hasConflict = false
  let baseCursor = 0
  let li = 0
  let si = 0

  while (li < localHunks.length || si < serverHunks.length) {
    const lh = li < localHunks.length ? localHunks[li] : null
    const sh = si < serverHunks.length ? serverHunks[si] : null

    if (lh && (!sh || (!hunksOverlap(lh, sh) && (lh.baseStart < sh.baseStart || (lh.baseStart === sh.baseStart && lh.baseEnd <= sh.baseStart))))) {
      while (baseCursor < lh.baseStart) {
        out.push(baseLines[baseCursor])
        baseCursor += 1
      }
      out.push(...lh.replacement)
      baseCursor = lh.baseEnd
      li += 1
      continue
    }

    if (sh && (!lh || !hunksOverlap(lh, sh))) {
      while (baseCursor < sh.baseStart) {
        out.push(baseLines[baseCursor])
        baseCursor += 1
      }
      out.push(...sh.replacement)
      baseCursor = sh.baseEnd
      si += 1
      continue
    }

    // Overlapping hunks: expand the conflict cluster across any chained overlaps.
    const clusterLocal: LineHunk[] = [lh!]
    const clusterServer: LineHunk[] = [sh!]
    li += 1
    si += 1
    let clusterStart = Math.min(lh!.baseStart, sh!.baseStart)
    let clusterEnd = Math.max(lh!.baseEnd, sh!.baseEnd)

    let expanded = true
    while (expanded) {
      expanded = false
      while (
        li < localHunks.length &&
        (localHunks[li].baseStart < clusterEnd ||
          (localHunks[li].baseStart === clusterEnd && localHunks[li].baseEnd === clusterEnd && clusterStart === clusterEnd))
      ) {
        clusterLocal.push(localHunks[li])
        clusterStart = Math.min(clusterStart, localHunks[li].baseStart)
        clusterEnd = Math.max(clusterEnd, localHunks[li].baseEnd)
        li += 1
        expanded = true
      }
      while (
        si < serverHunks.length &&
        (serverHunks[si].baseStart < clusterEnd ||
          (serverHunks[si].baseStart === clusterEnd && serverHunks[si].baseEnd === clusterEnd && clusterStart === clusterEnd))
      ) {
        clusterServer.push(serverHunks[si])
        clusterStart = Math.min(clusterStart, serverHunks[si].baseStart)
        clusterEnd = Math.max(clusterEnd, serverHunks[si].baseEnd)
        si += 1
        expanded = true
      }
    }

    while (baseCursor < clusterStart) {
      out.push(baseLines[baseCursor])
      baseCursor += 1
    }

    const localSide = applyHunksOverSpan(baseLines, clusterStart, clusterEnd, clusterLocal)
    const serverSide = applyHunksOverSpan(baseLines, clusterStart, clusterEnd, clusterServer)
    if (localSide.length === serverSide.length && localSide.every((line, idx) => line === serverSide[idx])) {
      out.push(...localSide)
    } else {
      hasConflict = true
      out.push('<<<<<<< 本地未同步修改')
      out.push(...localSide)
      out.push('=======')
      out.push(...serverSide)
      out.push('>>>>>>> 服务端最新修订')
    }
    baseCursor = clusterEnd
  }

  while (baseCursor < baseLines.length) {
    out.push(baseLines[baseCursor])
    baseCursor += 1
  }

  return { merged: out.join('\n'), hasConflict }
}

export interface HistoryPrunedRecoveryInput {
  api: Pick<DraftCollabApi, 'getReceipt' | 'getDraftById'>
  draftId: string
  baseMarkdown: string
  localMarkdown: string
  pendingOperationIds: readonly string[]
  hasUnsentLocalEdits?: boolean
  prunedDetails?: DraftHistoryPrunedDetails | null
  signal?: AbortSignal
}

export type HistoryPrunedRecoveryOutcome =
  | {
      kind: 'receipt_confirmed'
      draftId: string
      authoritativeMarkdown: string
      authoritativeRev: number
      confirmedOperationIds: string[]
    }
  | {
      kind: 'already_converged'
      draftId: string
      authoritativeMarkdown: string
      authoritativeRev: number
      confirmedOperationIds: string[]
    }
  | {
      kind: 'three_way_merge_required'
      draftId: string
      baseMarkdown: string
      localMarkdown: string
      authoritativeMarkdown: string
      authoritativeRev: number
      mergedMarkdown: string
      hasConflict: boolean
      confirmedOperationIds: string[]
      unconfirmedOperationIds: string[]
    }

/**
 * `410 HISTORY_PRUNED` recovery state machine (Stage 7 CE-18):
 * 1. Resolve authoritative snapshot from `410` details or `GET /drafts/{id}`.
 * 2. Check every pending `operation_id` against `/receipts/{opID}` BEFORE
 *    replaying or merging so committed operations with lost ACKs never
 *    duplicate text.
 * 3. If all pending ops are confirmed and there are no unsent local edits,
 *    resync cleanly to the authoritative snapshot (`receipt_confirmed`).
 * 4. Otherwise produce a 3-way merge (`three_way_merge_required`) and never
 *    silently discard local user input.
 */
export async function recoverFromHistoryPruned(
  input: HistoryPrunedRecoveryInput,
): Promise<HistoryPrunedRecoveryOutcome> {
  const baseMarkdown = normalizeLineEndings(input.baseMarkdown)
  const localMarkdown = normalizeLineEndings(input.localMarkdown)

  let authoritativeMarkdown: string
  let authoritativeRev: number
  if (input.prunedDetails) {
    authoritativeMarkdown = normalizeLineEndings(input.prunedDetails.content_markdown)
    authoritativeRev = input.prunedDetails.draft_rev
  } else {
    const latest = await input.api.getDraftById(input.draftId, { signal: input.signal })
    authoritativeMarkdown = normalizeLineEndings(latest.content_markdown)
    authoritativeRev = latest.draft_rev
  }

  const uniqueOps = Array.from(
    new Set(input.pendingOperationIds.map((id) => id.trim()).filter((id) => id !== '')),
  )
  const confirmedOperationIds: string[] = []
  const unconfirmedOperationIds: string[] = []

  for (const opId of uniqueOps) {
    try {
      const receipt = await input.api.getReceipt(input.draftId, opId, {
        signal: input.signal,
      })
      if (receipt && receipt.operation_id === opId) {
        confirmedOperationIds.push(opId)
      } else {
        unconfirmedOperationIds.push(opId)
      }
    } catch (error) {
      // 404 NOT_FOUND or any transient error conservatively keeps the op as
      // unconfirmed so local user edits are never silently dropped.
      if (error instanceof DOMException && error.name === 'AbortError') {
        throw error
      }
      unconfirmedOperationIds.push(opId)
    }
  }

  if (
    uniqueOps.length > 0 &&
    unconfirmedOperationIds.length === 0 &&
    input.hasUnsentLocalEdits !== true
  ) {
    return {
      kind: 'receipt_confirmed',
      draftId: input.draftId,
      authoritativeMarkdown,
      authoritativeRev,
      confirmedOperationIds,
    }
  }

  if (localMarkdown === authoritativeMarkdown) {
    return {
      kind: 'already_converged',
      draftId: input.draftId,
      authoritativeMarkdown,
      authoritativeRev,
      confirmedOperationIds,
    }
  }

  const merge = threeWayMergeMarkdown(baseMarkdown, localMarkdown, authoritativeMarkdown)
  return {
    kind: 'three_way_merge_required',
    draftId: input.draftId,
    baseMarkdown,
    localMarkdown,
    authoritativeMarkdown,
    authoritativeRev,
    mergedMarkdown: merge.merged,
    hasConflict: merge.hasConflict,
    confirmedOperationIds,
    unconfirmedOperationIds,
  }
}

export interface StalePublishConflict {
  draftId: string
  expectedDraftRev: number
  currentDraftRev: number
  localContentMarkdown: string
  latestContentMarkdown: string | null
  snapshotAvailable: boolean
  fetchError?: string
  latestEditorPrincipal?: string
  latestSummary?: string
  missingDeltas?: DraftDelta[]
}

export type DualCASPublishResult =
  | { ok: true; response: WikiPutResp }
  | { ok: false; conflict: StalePublishConflict }

/**
 * Dual-CAS publish wrapper (Stage 7 CE-16):
 * Sends `expected_draft_rev` + `expected_document_version`. When the server
 * rejects with `409 STALE_DRAFT_REVISION` (e.g., an Agent committed v13
 * right as the human clicked publish on v12), fetches the latest authoritative
 * draft so the UI can display the exact diff for explicit re-confirmation.
 * If fetching the authoritative snapshot fails, `snapshotAvailable` is false
 * and `latestContentMarkdown` is null — never silently substituting local text.
 */
export async function publishDraftWithDualCAS(
  api: Pick<DraftCollabApi, 'publishDraft' | 'getDraftById'>,
  input: {
    entityId: string
    draftId: string
    expectedDraftRev: number
    expectedDocumentVersion: number
    localContentMarkdown: string
    summary?: string
    retractLinks?: RetractLinkSpec[]
    signal?: AbortSignal
  },
): Promise<DualCASPublishResult> {
  const req: WikiPublishDraftReq = {
    draft_id: input.draftId,
    expected_draft_rev: input.expectedDraftRev,
    expected_document_version: input.expectedDocumentVersion,
    summary: input.summary,
  }
  if (input.retractLinks && input.retractLinks.length > 0) {
    req.retract_links = input.retractLinks
  }
  try {
    const response = await api.publishDraft(input.entityId, req, {
      signal: input.signal,
    })
    return { ok: true, response }
  } catch (error) {
    if (!isStaleDraftRevisionError(error)) {
      throw error
    }
    const details = extractStaleDraftRevisionDetails(error)
    let latestContent: string | null = null
    let snapshotAvailable = false
    let fetchError: string | undefined
    let currentRev = details?.current_rev ?? input.expectedDraftRev + 1
    let latestEditor: string | undefined
    let latestSummary: string | undefined
    try {
      const latest = await api.getDraftById(input.draftId, { signal: input.signal })
      if (latest && typeof latest.content_markdown === 'string') {
        latestContent = normalizeLineEndings(latest.content_markdown)
        currentRev = typeof latest.draft_rev === 'number' ? latest.draft_rev : currentRev
        latestEditor = latest.last_editor_principal
        latestSummary = latest.summary
        snapshotAvailable = true
      } else {
        fetchError = '服务端未返回最新草稿正文，请重试拉取。'
      }
    } catch (err) {
      fetchError = err instanceof Error ? err.message : '拉取服务端最新修订失败，请重试。'
    }
    return {
      ok: false,
      conflict: {
        draftId: input.draftId,
        expectedDraftRev: input.expectedDraftRev,
        currentDraftRev: currentRev,
        localContentMarkdown: normalizeLineEndings(input.localContentMarkdown),
        latestContentMarkdown: latestContent,
        snapshotAvailable,
        fetchError,
        latestEditorPrincipal: latestEditor,
        latestSummary,
        missingDeltas: details?.missing_deltas,
      },
    }
  }
}
