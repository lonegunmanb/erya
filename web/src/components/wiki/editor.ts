import { sessionState } from '../../api/session'
import type { PackageImport, ReviewComment, WikiReadResp, WikiValidationError } from '../../api/wiki'
import { parseWikiMarkdown } from './markdown'

export interface AtTrigger {
  start: number
  end: number
  keyword: string
}

export interface PredicateRole {
  name?: string
  entity_kind?: string
}

export interface PredicateOption {
  name: string
  spacePath: string
  definitionSpace: string
  arity?: number
  roles?: PredicateRole[]
  visibility?: string
}

export interface BoundAnchors {
  claims: string[]
  links: string[]
}

export interface ParsedAnchors {
  anchors: BoundAnchors
  incomplete: boolean
  diagnostics: unknown[]
}

export interface DiffRow {
  kind: 'same' | 'added' | 'removed'
  text: string
  beforeLine?: number
  afterLine?: number
}

export interface FoldedDiffRow {
  kind: 'same' | 'added' | 'removed' | 'fold'
  text: string
  beforeLine?: number
  afterLine?: number
  count?: number
}

const EMAIL_LEFT = /[A-Za-z0-9._%+-]/

export function detectAtTrigger(text: string, cursor: number): AtTrigger | null {
  if (cursor <= 0 || cursor > text.length) {
    return null
  }
  let at = -1
  for (let i = cursor - 1; i >= 0; i -= 1) {
    const c = text[i]
    if (c === '@') {
      at = i
      break
    }
    if (/\s/.test(c) || c === '[' || c === ']') {
      return null
    }
  }
  if (at < 0) {
    return null
  }
  const before = at > 0 ? text[at - 1] : ''
  if (before !== '' && EMAIL_LEFT.test(before)) {
    return null
  }
  const keyword = text.slice(at + 1, cursor)
  if (keyword.includes('@') || /\s/.test(keyword)) {
    return null
  }
  return { start: at, end: cursor, keyword }
}

export function replaceRange(
  text: string,
  start: number,
  end: number,
  replacement: string,
): string {
  const safeStart = Math.max(0, Math.min(start, text.length))
  const safeEnd = Math.max(safeStart, Math.min(end, text.length))
  return text.slice(0, safeStart) + replacement + text.slice(safeEnd)
}

export function parseBoundAnchors(markdown: string): ParsedAnchors {
  const claims = new Set<string>()
  const links = new Set<string>()
  const parsed = parseWikiMarkdown(markdown)
  for (const primitive of parsed.primitives) {
    if (primitive.claim_id) {
      claims.add(primitive.claim_id)
    }
    if (primitive.link_id) {
      links.add(primitive.link_id)
    }
  }
  const diagnostics = Array.isArray(parsed.diagnostics) ? parsed.diagnostics : []
  return {
    anchors: {
      claims: Array.from(claims).sort(),
      links: Array.from(links).sort(),
    },
    incomplete: diagnostics.length > 0,
    diagnostics,
  }
}

export function extractBoundAnchors(markdown: string): BoundAnchors {
  return parseBoundAnchors(markdown).anchors
}

export function detectRemovedAnchors(before: string, after: string): BoundAnchors {
  const prev = parseBoundAnchors(before)
  const next = parseBoundAnchors(after)
  // Incomplete syntax is not an empty anchor set: do not fabricate retractions
  // from a partial parse. The server will report INVALID_WIKI_SYNTAX instead.
  if (next.incomplete) {
    return { claims: [], links: [] }
  }
  const nextClaims = new Set(next.anchors.claims)
  const nextLinks = new Set(next.anchors.links)
  return {
    claims: prev.anchors.claims.filter((id) => !nextClaims.has(id)),
    links: prev.anchors.links.filter((id) => !nextLinks.has(id)),
  }
}

const DIFF_CELL_LIMIT = 1_000_000

export function diffLines(before: string, after: string): DiffRow[] {
  const a = before.split('\n')
  const b = after.split('\n')
  if (before === after) {
    return a.map((text, index) => ({
      kind: 'same' as const,
      text,
      beforeLine: index + 1,
      afterLine: index + 1,
    }))
  }
  const rows: DiffRow[] = []
  let aStart = 0
  let bStart = 0
  while (aStart < a.length && bStart < b.length && a[aStart] === b[bStart]) {
    rows.push({ kind: 'same', text: a[aStart], beforeLine: aStart + 1, afterLine: bStart + 1 })
    aStart += 1
    bStart += 1
  }
  let aEnd = a.length
  let bEnd = b.length
  const suffixReversed: DiffRow[] = []
  while (aEnd > aStart && bEnd > bStart && a[aEnd - 1] === b[bEnd - 1]) {
    aEnd -= 1
    bEnd -= 1
    suffixReversed.push({
      kind: 'same',
      text: a[aEnd],
      beforeLine: aEnd + 1,
      afterLine: bEnd + 1,
    })
  }
  const n = aEnd - aStart
  const m = bEnd - bStart
  if (n > 0 && m > 0) {
    if (n * m > DIFF_CELL_LIMIT) {
      // Bounded-memory fallback for large unmatched regions.
      for (let i = aStart; i < aEnd; i += 1) {
        rows.push({ kind: 'removed', text: a[i], beforeLine: i + 1 })
      }
      for (let j = bStart; j < bEnd; j += 1) {
        rows.push({ kind: 'added', text: b[j], afterLine: j + 1 })
      }
    } else {
      const dp: number[][] = Array.from({ length: n + 1 }, () =>
        new Array<number>(m + 1).fill(0),
      )
      for (let i = n - 1; i >= 0; i -= 1) {
        for (let j = m - 1; j >= 0; j -= 1) {
          dp[i][j] =
            a[aStart + i] === b[bStart + j]
              ? dp[i + 1][j + 1] + 1
              : Math.max(dp[i + 1][j], dp[i][j + 1])
        }
      }
      let i = 0
      let j = 0
      while (i < n && j < m) {
        if (a[aStart + i] === b[bStart + j]) {
          rows.push({
            kind: 'same',
            text: b[bStart + j],
            beforeLine: aStart + i + 1,
            afterLine: bStart + j + 1,
          })
          i += 1
          j += 1
        } else if (dp[i + 1][j] >= dp[i][j + 1]) {
          rows.push({ kind: 'removed', text: a[aStart + i], beforeLine: aStart + i + 1 })
          i += 1
        } else {
          rows.push({ kind: 'added', text: b[bStart + j], afterLine: bStart + j + 1 })
          j += 1
        }
      }
      while (i < n) {
        rows.push({ kind: 'removed', text: a[aStart + i], beforeLine: aStart + i + 1 })
        i += 1
      }
      while (j < m) {
        rows.push({ kind: 'added', text: b[bStart + j], afterLine: bStart + j + 1 })
        j += 1
      }
    }
  } else {
    for (let i = aStart; i < aEnd; i += 1) {
      rows.push({ kind: 'removed', text: a[i], beforeLine: i + 1 })
    }
    for (let j = bStart; j < bEnd; j += 1) {
      rows.push({ kind: 'added', text: b[j], afterLine: j + 1 })
    }
  }
  for (let index = suffixReversed.length - 1; index >= 0; index -= 1) {
    rows.push(suffixReversed[index])
  }
  return rows
}

export function foldDiffRows(rows: DiffRow[], context = 2): FoldedDiffRow[] {
  const keep = new Set<number>()
  for (let i = 0; i < rows.length; i += 1) {
    if (rows[i].kind !== 'same') {
      for (let j = Math.max(0, i - context); j <= Math.min(rows.length - 1, i + context); j += 1) {
        keep.add(j)
      }
    }
  }
  const out: FoldedDiffRow[] = []
  let index = 0
  while (index < rows.length) {
    if (keep.has(index)) {
      out.push(rows[index])
      index += 1
      continue
    }
    let end = index
    while (end < rows.length && !keep.has(end)) {
      end += 1
    }
    out.push({
      kind: 'fold',
      text: `… 折叠 ${end - index} 行未变更`,
      count: end - index,
    })
    index = end
  }
  return out
}

export function diffChunkCount(rows: DiffRow[]): number {
  let count = 0
  let inChange = false
  for (const row of rows) {
    if (row.kind === 'same') {
      inChange = false
    } else if (!inChange) {
      count += 1
      inChange = true
    }
  }
  return count
}

export function formatMention(entityId: string): string {
  return `[[entity:${entityId}]]`
}

export function escapeWikiPhrase(raw: string): string {
  let out = ''
  for (const ch of raw) {
    if (ch === '\\' || ch === ']' || ch === '|') {
      out += `\\${ch}`
    } else {
      out += ch
    }
  }
  return out
}

export function formatRelation(input: {
  predicate: string
  targetId: string
  direction: '->' | '<-'
  observationId?: string
  phrase?: string
  negative?: boolean
  claimId?: string
  linkId?: string
}): string {
  const claim = input.claimId?.trim() ? `#clm:${input.claimId.trim()}` : ''
  const link = input.linkId?.trim() ? `#lnk:${input.linkId.trim()}` : ''
  const obs = input.observationId?.trim() ? `@obs:${input.observationId.trim()}` : ''
  const trimmedPhrase = input.phrase?.trim() ?? ''
  const phrase = trimmedPhrase ? `|${escapeWikiPhrase(trimmedPhrase)}` : ''
  return `[[${input.negative ? '!' : ''}rel:${input.predicate.trim()}${input.direction}${input.targetId.trim()}${claim}${link}${obs}${phrase}]]`
}

interface RawTerm {
  name?: string
  kind?: string
  lifecycle?: string
  origin_space?: string
  visibility?: string
  roles?: unknown[]
}

export interface PredicateQueryOptions {
  aliasMap?: Record<string, string>
  canReference?: (term: RawTerm) => boolean
}

export function wikiRoleIsScalar(kind: unknown): boolean {
  const normalized = String(kind ?? '').trim().toLowerCase()
  return normalized === '' || normalized === 'string' || normalized === 'scalar'
}

export function normalizePredicateRoles(rawRoles: unknown): PredicateRole[] | null {
  if (!Array.isArray(rawRoles) || rawRoles.length !== 2) {
    return null
  }
  const roles: PredicateRole[] = []
  for (const rawRole of rawRoles) {
    if (!rawRole || typeof rawRole !== 'object') {
      return null
    }
    const row = rawRole as Record<string, unknown>
    const entityKind = String(row.entity_kind ?? row.entityKind ?? row.kind ?? '').trim()
    if (wikiRoleIsScalar(entityKind)) {
      return null
    }
    roles.push({
      name: typeof row.name === 'string' ? row.name : undefined,
      entity_kind: entityKind,
    })
  }
  return roles
}

export function wikiEntityKind(entityId: string): string {
  const trimmed = entityId.trim()
  const idx = trimmed.indexOf(':')
  return idx > 0 ? trimmed.slice(0, idx) : ''
}

export function predicateMatchesEntities(
  option: PredicateOption,
  selfEntityId: string,
  targetEntityId: string,
  direction: '->' | '<-',
): boolean {
  const roles = normalizePredicateRoles(option.roles)
  if (!roles) {
    return false
  }
  const selfKind = wikiEntityKind(selfEntityId)
  const targetKind = wikiEntityKind(targetEntityId)
  if (!selfKind || !targetKind) {
    return true
  }
  const sourceKind = direction === '<-' ? targetKind : selfKind
  const destKind = direction === '<-' ? selfKind : targetKind
  return roles[0].entity_kind === sourceKind && roles[1].entity_kind === destKind
}

export function predicatesFromQueryResponse(
  spacePath: string,
  response: unknown,
  options: PredicateQueryOptions = {},
): PredicateOption[] {
  const resp = (response ?? {}) as Record<string, any>
  const terms = resp.state?.ontology?.terms ?? resp.ontology?.terms
  if (!terms || typeof terms !== 'object') {
    return []
  }
  const out: PredicateOption[] = []
  const entries: [string, RawTerm][] = Array.isArray(terms)
    ? terms.map((raw, index) => [String(index), raw as RawTerm])
    : Object.entries(terms as Record<string, RawTerm>)
  for (const [key, raw] of entries) {
    if (!raw || typeof raw !== 'object') {
      continue
    }
    if (String(raw.kind ?? '').toUpperCase() !== 'PREDICATE') {
      continue
    }
    const lifecycle = (raw.lifecycle ?? 'ACTIVE').toUpperCase()
    if (lifecycle !== 'ACTIVE') {
      continue
    }
    const roles = normalizePredicateRoles(raw.roles)
    if (!roles) {
      continue
    }
    if (options.canReference && !options.canReference(raw)) {
      continue
    }
    const originalName = (raw.name ?? key).trim()
    if (!originalName) {
      continue
    }
    const aliased = options.aliasMap?.[originalName]?.trim()
    const name = aliased ? aliased : originalName
    out.push({
      name,
      spacePath,
      definitionSpace: raw.origin_space?.trim() || spacePath,
      arity: roles.length,
      roles,
      visibility: typeof raw.visibility === 'string' ? raw.visibility : undefined,
    })
  }
  out.sort((a, b) => a.name.localeCompare(b.name) || a.spacePath.localeCompare(b.spacePath))
  return out
}

export function importAliasMap(imp: PackageImport | undefined): Record<string, string> {
  const raw = imp?.predicate_aliases as unknown
  const map: Record<string, string> = {}
  if (!raw) {
    return map
  }
  if (Array.isArray(raw)) {
    for (const item of raw) {
      if (!item || typeof item !== 'object') {
        continue
      }
      const row = item as Record<string, unknown>
      const from = String(
        row.original_name ?? row.originalName ?? row.from ?? row.name ?? row.original ?? '',
      ).trim()
      const to = String(row.alias ?? row.to ?? row.renamed ?? row.new_name ?? row.newName ?? '').trim()
      if (from && to) {
        map[from] = to
      }
    }
    return map
  }
  if (typeof raw === 'object') {
    for (const [from, to] of Object.entries(raw as Record<string, unknown>)) {
      if (typeof to === 'string' && from.trim() && to.trim()) {
        map[from.trim()] = to.trim()
      }
    }
  }
  return map
}

export function normalizeVisibility(value: unknown): 'PUBLIC' | 'INTERNAL' | 'PRIVATE' {
  const normalized = String(value ?? '').trim().toUpperCase()
  if (normalized === 'PUBLIC' || normalized === 'INTERNAL' || normalized === 'PRIVATE') {
    return normalized
  }
  return normalized === '' ? 'INTERNAL' : 'PRIVATE'
}

export function effectiveObjectVisibility(
  packageVisibility: unknown,
  objectVisibility: unknown,
): 'PUBLIC' | 'INTERNAL' | 'PRIVATE' {
  const pkgRaw = String(packageVisibility ?? '').trim().toUpperCase()
  if (pkgRaw !== '' && pkgRaw !== 'PUBLIC' && pkgRaw !== 'INTERNAL' && pkgRaw !== 'PRIVATE') {
    return 'PRIVATE'
  }
  const pkg = pkgRaw === '' ? 'INTERNAL' : (pkgRaw as 'PUBLIC' | 'INTERNAL' | 'PRIVATE')
  if (pkg === 'PRIVATE') {
    return 'PRIVATE'
  }
  const objRaw = String(objectVisibility ?? '').trim().toUpperCase()
  if (objRaw !== '' && objRaw !== 'PUBLIC' && objRaw !== 'INTERNAL' && objRaw !== 'PRIVATE') {
    return 'PRIVATE'
  }
  const obj = objRaw === '' ? 'INTERNAL' : (objRaw as 'PUBLIC' | 'INTERNAL' | 'PRIVATE')
  return obj
}

export function isStrictAncestorSpace(owner: string, viewer: string): boolean {
  if (owner === viewer) {
    return false
  }
  if (owner === '/') {
    return viewer.startsWith('/')
  }
  return viewer.startsWith(`${owner}/`)
}

export function canSpaceReferenceObject(
  viewerSpace: string,
  ownerSpace: string,
  packageVisibility: unknown,
  objectVisibility: unknown,
): boolean {
  if (viewerSpace === ownerSpace) {
    return true
  }
  const effective = effectiveObjectVisibility(packageVisibility, objectVisibility)
  if (effective === 'PUBLIC') {
    return true
  }
  if (effective === 'INTERNAL') {
    return isStrictAncestorSpace(ownerSpace, viewerSpace)
  }
  return false
}

export function importSpacePaths(
  ownerSpacePath: string,
  imports: PackageImport[] | undefined,
): string[] {
  const paths: string[] = []
  const seen = new Set<string>()
  const add = (path: string | undefined) => {
    const trimmed = (path ?? '').trim()
    if (trimmed === '' || seen.has(trimmed)) {
      return
    }
    seen.add(trimmed)
    paths.push(trimmed)
  }
  add(ownerSpacePath)
  for (const imp of imports ?? []) {
    add(imp.space_path)
  }
  return paths
}

export function isValidValidationError(value: unknown): value is WikiValidationError {
  if (!value || typeof value !== 'object') {
    return false
  }
  const row = value as Record<string, unknown>
  return (
    typeof row.line === 'number' &&
    Number.isFinite(row.line) &&
    typeof row.col === 'number' &&
    Number.isFinite(row.col) &&
    typeof row.message === 'string'
  )
}

export function parseSyntaxErrors(details: unknown): WikiValidationError[] {
  let raw: unknown = details
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
    raw = (raw as Record<string, unknown>).errors
  }
  if (!Array.isArray(raw)) {
    return []
  }
  return raw
    .filter(isValidValidationError)
    .map((row) => ({
      line: row.line,
      col: row.col,
      code: typeof row.code === 'string' ? row.code : 'INVALID_WIKI_SYNTAX',
      message: row.message,
    }))
}

export function currentDraftPrincipal(): string {
  if (!sessionState.authenticated) {
    return 'anonymous'
  }
  const kind = (sessionState.principalKind || 'USER').trim().toLowerCase() || 'user'
  const identity = (sessionState.identityId || '').trim()
  if (!identity) {
    return `anonymous:g${sessionState.generation}`
  }
  return `${kind}:${identity}`
}

export interface SharedDraftOpState {
  chain: Promise<unknown>
  token: number
}

const sharedDraftOpStates = new Map<string, SharedDraftOpState>()

export function sharedDraftOpState(principal: string, entityId: string): SharedDraftOpState {
  const key = JSON.stringify([principal, entityId])
  let state = sharedDraftOpStates.get(key)
  if (!state) {
    state = { chain: Promise.resolve(), token: 0 }
    sharedDraftOpStates.set(key, state)
  }
  return state
}

export function runSharedDraftOp<T>(
  principal: string,
  entityId: string,
  operation: () => Promise<T>,
): Promise<T> {
  const state = sharedDraftOpState(principal, entityId)
  const next = state.chain.then(operation, operation)
  state.chain = next.then(
    () => undefined,
    () => undefined,
  )
  return next
}

export interface DraftSessionFence {
  principal: string
  generation: number
  epoch: number
}

export function captureDraftSessionFence(): DraftSessionFence {
  return {
    principal: currentDraftPrincipal(),
    generation: sessionState.generation,
    epoch: sessionState.epoch ?? 0,
  }
}

export function isDraftSessionFenceCurrent(fence: DraftSessionFence): boolean {
  return (
    sessionState.generation === fence.generation &&
    (sessionState.epoch ?? 0) === fence.epoch &&
    currentDraftPrincipal() === fence.principal
  )
}

function draftTupleSegment(principal: string, entityId: string): string {
  const safePrincipal = principal || 'anonymous'
  return encodeURIComponent(JSON.stringify([safePrincipal, entityId]))
}

export function localDraftKey(entityId: string, principal = currentDraftPrincipal()): string {
  return `erya.wiki.draft.${draftTupleSegment(principal, entityId)}`
}

export function localRescueKey(entityId: string, principal = currentDraftPrincipal()): string {
  return `erya.wiki.rescue.${draftTupleSegment(principal, entityId)}`
}

export function localDraftProvenanceKey(
  entityId: string,
  principal = currentDraftPrincipal(),
): string {
  return `erya.wiki.provenance.${draftTupleSegment(principal, entityId)}`
}

export interface LocalDraftProvenance {
  content_markdown: string
  summary: string
  base_version?: number
  base_markdown?: string
  saved_at: string
}

export function saveLocalDraftProvenance(
  entityId: string,
  provenance: LocalDraftProvenance,
  principal = currentDraftPrincipal(),
): boolean {
  try {
    if (typeof localStorage === 'undefined') {
      return false
    }
    localStorage.setItem(localDraftProvenanceKey(entityId, principal), JSON.stringify(provenance))
    return true
  } catch {
    return false
  }
}

export function readLocalDraftProvenance(
  entityId: string,
  principal = currentDraftPrincipal(),
): LocalDraftProvenance | null {
  try {
    if (typeof localStorage === 'undefined') {
      return null
    }
    const raw = localStorage.getItem(localDraftProvenanceKey(entityId, principal))
    if (!raw) {
      return null
    }
    const parsed = JSON.parse(raw) as Partial<LocalDraftProvenance>
    if (typeof parsed.content_markdown !== 'string') {
      return null
    }
    const record: LocalDraftProvenance = {
      content_markdown: parsed.content_markdown,
      summary: typeof parsed.summary === 'string' ? parsed.summary : '',
      saved_at: typeof parsed.saved_at === 'string' ? parsed.saved_at : '',
    }
    if (typeof parsed.base_version === 'number') {
      record.base_version = parsed.base_version
    }
    if (typeof parsed.base_markdown === 'string') {
      record.base_markdown = parsed.base_markdown
    }
    return record
  } catch {
    return null
  }
}

export function clearLocalDraftProvenance(
  entityId: string,
  principal = currentDraftPrincipal(),
): void {
  try {
    if (typeof localStorage === 'undefined') {
      return
    }
    localStorage.removeItem(localDraftProvenanceKey(entityId, principal))
  } catch {
    // Storage may be unavailable; clearing is best-effort.
  }
}

export interface DivergentDraftRecord {
  content_markdown: string
  summary: string
  saved_at: string
  source: 'server' | 'local'
  base_version?: number
  base_markdown?: string
}

export interface LocalDraftRecord {
  content_markdown: string
  summary: string
  saved_at: string
  unsynced?: boolean
  base_version?: number
  base_markdown?: string
  divergent?: DivergentDraftRecord
  consumed?: boolean
  superseded_server?: { content_markdown: string; summary: string }
}

export interface LocalDraftOptions {
  principal?: string
  unsynced?: boolean
  baseVersion?: number
  baseMarkdown?: string
  divergent?: DivergentDraftRecord | null
  consumed?: boolean
  supersededServer?: { content_markdown: string; summary: string } | null
  savedAt?: string
  // Automatic provenance/base updates must never overwrite an unresolved rescue slot.
  updateRescue?: boolean
}

export function saveLocalDraft(
  entityId: string,
  content: string,
  summary: string,
  options: LocalDraftOptions = {},
): boolean {
  try {
    if (typeof localStorage === 'undefined') {
      return false
    }
    const record: LocalDraftRecord = {
      content_markdown: content,
      summary,
      saved_at: options.savedAt ?? new Date().toISOString(),
      unsynced: options.unsynced === true,
    }
    if (typeof options.baseVersion === 'number') {
      record.base_version = options.baseVersion
    }
    if (typeof options.baseMarkdown === 'string') {
      record.base_markdown = options.baseMarkdown
    }
    if (options.divergent) {
      record.divergent = options.divergent
    }
    if (options.consumed === true) {
      record.consumed = true
    }
    if (options.supersededServer) {
      record.superseded_server = options.supersededServer
    }
    const principal = options.principal ?? currentDraftPrincipal()
    localStorage.setItem(localDraftKey(entityId, principal), JSON.stringify(record))
    if (options.consumed === true) {
      localStorage.removeItem(localRescueKey(entityId, principal))
    } else if (options.unsynced === true && options.updateRescue !== false) {
      localStorage.setItem(localRescueKey(entityId, principal), JSON.stringify(record))
    }
    return true
  } catch {
    return false
  }
}

export function readLocalDraft(
  entityId: string,
  principal = currentDraftPrincipal(),
): LocalDraftRecord | null {
  try {
    if (typeof localStorage === 'undefined') {
      return null
    }
    return parseLocalRecord(localStorage.getItem(localDraftKey(entityId, principal)))
  } catch {
    return null
  }
}

export function readLocalRescue(
  entityId: string,
  principal = currentDraftPrincipal(),
): LocalDraftRecord | null {
  try {
    if (typeof localStorage === 'undefined') {
      return null
    }
    return parseLocalRecord(localStorage.getItem(localRescueKey(entityId, principal)))
  } catch {
    return null
  }
}

function parseLocalRecord(raw: string | null): LocalDraftRecord | null {
  try {
    if (!raw) {
      return null
    }
    const parsed = JSON.parse(raw) as Partial<LocalDraftRecord>
    if (typeof parsed.content_markdown !== 'string') {
      return null
    }
    const record: LocalDraftRecord = {
      content_markdown: parsed.content_markdown,
      summary: typeof parsed.summary === 'string' ? parsed.summary : '',
      saved_at: typeof parsed.saved_at === 'string' ? parsed.saved_at : '',
      unsynced: parsed.unsynced === true,
    }
    if (typeof parsed.base_version === 'number') {
      record.base_version = parsed.base_version
    }
    if (typeof parsed.base_markdown === 'string') {
      record.base_markdown = parsed.base_markdown
    }
    if (parsed.consumed === true) {
      record.consumed = true
    }
    const superseded = parsed.superseded_server as
      | { content_markdown?: unknown; summary?: unknown }
      | undefined
    if (superseded && typeof superseded.content_markdown === 'string') {
      record.superseded_server = {
        content_markdown: superseded.content_markdown,
        summary: typeof superseded.summary === 'string' ? superseded.summary : '',
      }
    }
    if (parsed.divergent && typeof parsed.divergent === 'object') {
      const divergent = parsed.divergent as Partial<DivergentDraftRecord>
      if (typeof divergent.content_markdown === 'string') {
        record.divergent = {
          content_markdown: divergent.content_markdown,
          summary: typeof divergent.summary === 'string' ? divergent.summary : '',
          saved_at: typeof divergent.saved_at === 'string' ? divergent.saved_at : '',
          source: divergent.source === 'local' ? 'local' : 'server',
        }
        if (typeof divergent.base_version === 'number') {
          record.divergent.base_version = divergent.base_version
        }
        if (typeof divergent.base_markdown === 'string') {
          record.divergent.base_markdown = divergent.base_markdown
        }
      }
    }
    return record
  } catch {
    return null
  }
}

export function clearLocalRescue(
  entityId: string,
  principal = currentDraftPrincipal(),
): void {
  try {
    if (typeof localStorage === 'undefined') {
      return
    }
    localStorage.removeItem(localRescueKey(entityId, principal))
  } catch {
    // Storage may be unavailable; clearing is best-effort.
  }
}

export function clearLocalDraft(
  entityId: string,
  principal = currentDraftPrincipal(),
): void {
  try {
    if (typeof localStorage === 'undefined') {
      return
    }
    localStorage.removeItem(localDraftKey(entityId, principal))
    localStorage.removeItem(localRescueKey(entityId, principal))
    localStorage.removeItem(localDraftProvenanceKey(entityId, principal))
  } catch {
    // Storage may be unavailable; clearing is best-effort.
  }
}

export interface DraftCandidate {
  source: 'server' | 'local'
  content_markdown: string
  summary: string
  updated_at: string
  unsynced?: boolean
  base_version?: number
  base_markdown?: string
  superseded_server?: { content_markdown: string; summary: string }
}

export function serverDraftPresent(draft: {
  content_markdown?: string
  summary?: string
  updated_at?: string
} | null | undefined): boolean {
  if (!draft) {
    return false
  }
  const content = draft.content_markdown ?? ''
  const summary = draft.summary ?? ''
  const updated = draft.updated_at ?? ''
  return content !== '' || summary !== '' || updated !== ''
}

export function chooseHydratedDraft(
  server: DraftCandidate | null,
  local: DraftCandidate | null,
): { chosen: DraftCandidate | null; divergent: DraftCandidate | null } {
  if (!server && !local) {
    return { chosen: null, divergent: null }
  }
  if (!server) {
    return { chosen: local, divergent: null }
  }
  if (!local) {
    return { chosen: server, divergent: null }
  }
  if (
    local.unsynced === true &&
    local.superseded_server &&
    server.content_markdown === local.superseded_server.content_markdown &&
    server.summary === local.superseded_server.summary
  ) {
    return { chosen: local, divergent: server }
  }
  if (
    server.content_markdown === local.content_markdown &&
    server.summary === local.summary
  ) {
    // Preserve base provenance even when the server copy matches, so a stale
    // server draft never silently adopts the latest wiki version on reopen.
    if (
      (local.base_version !== undefined && server.base_version !== local.base_version) ||
      (local.base_markdown !== undefined && server.base_markdown !== local.base_markdown)
    ) {
      return { chosen: local, divergent: null }
    }
    return { chosen: local.unsynced ? local : server, divergent: null }
  }
  const serverTime = Date.parse(server.updated_at)
  const localTime = Date.parse(local.updated_at)
  const serverValid = Number.isFinite(serverTime)
  const localValid = Number.isFinite(localTime)
  let localWins: boolean
  if (localValid && serverValid) {
    localWins = localTime > serverTime || (localTime === serverTime && local.unsynced === true)
  } else if (localValid) {
    localWins = true
  } else if (serverValid) {
    localWins = false
  } else {
    localWins = local.unsynced === true
  }
  if (localWins) {
    return { chosen: local, divergent: server }
  }
  return { chosen: server, divergent: local }
}

interface MergeHunk {
  start: number
  end: number
  lines: string[]
}

function sideMergeHunks(baseLines: string[], sideLines: string[]): MergeHunk[] {
  const rows = diffLines(baseLines.join('\n'), sideLines.join('\n'))
  const hunks: MergeHunk[] = []
  let baseIndex = 0
  let current: MergeHunk | null = null
  const flush = () => {
    if (current) {
      current.end = baseIndex
      hunks.push(current)
      current = null
    }
  }
  for (const row of rows) {
    if (row.kind === 'same') {
      flush()
      baseIndex += 1
      continue
    }
    if (!current) {
      current = { start: baseIndex, end: baseIndex, lines: [] }
    }
    if (row.kind === 'removed') {
      baseIndex += 1
    } else {
      current.lines.push(row.text)
    }
  }
  flush()
  return hunks
}

function mergeHunksConflict(left: MergeHunk, right: MergeHunk): boolean {
  const leftPoint = left.start === left.end
  const rightPoint = right.start === right.end
  if (leftPoint && rightPoint) {
    return left.start === right.start ? false : false
  }
  if (leftPoint) {
    return left.start > right.start && left.start < right.end
  }
  if (rightPoint) {
    return right.start > left.start && right.start < left.end
  }
  return left.start < right.end && right.start < left.end
}

/**
 * Three-way line merge used when a stale draft is rebased onto the latest
 * wiki text. Non-overlapping edits from both sides survive; conflicting edits
 * prefer the latest text so the reviewer can still adjust manually.
 */
export function threeWayMergeLines(base: string, latest: string, stale: string): string {
  const baseLines = base.split('\n')
  const latestHunks = sideMergeHunks(baseLines, latest.split('\n'))
  const staleHunks = sideMergeHunks(baseLines, stale.split('\n'))
  const staleKey = (hunk: MergeHunk) => `${hunk.start}:${hunk.end}:${hunk.lines.join('\u0000')}`
  const latestKeys = new Set(latestHunks.map(staleKey))
  const acceptedStale = staleHunks.filter((hunk) => {
    if (latestKeys.has(staleKey(hunk))) {
      return false
    }
    return !latestHunks.some((latestHunk) => mergeHunksConflict(latestHunk, hunk))
  })
  const merged = [...latestHunks, ...acceptedStale].sort((left, right) => {
    if (left.start !== right.start) {
      return left.start - right.start
    }
    if (left.end !== right.end) {
      return left.end - right.end
    }
    return left.lines.join('\n') < right.lines.join('\n') ? -1 : 1
  })
  const out: string[] = []
  let position = 0
  for (const hunk of merged) {
    while (position < hunk.start) {
      out.push(baseLines[position])
      position += 1
    }
    out.push(...hunk.lines)
    position = Math.max(position, hunk.end)
  }
  while (position < baseLines.length) {
    out.push(baseLines[position])
    position += 1
  }
  return out.join('\n')
}

export function offsetForLineCol(text: string, line: number, col: number): number {
  const lines = text.split('\n')
  const targetLine = Math.max(1, Math.min(line, lines.length))
  let offset = 0
  for (let i = 0; i < targetLine - 1; i += 1) {
    offset += lines[i].length + 1
  }
  const lineText = lines[targetLine - 1] ?? ''
  const runeIndex = Math.max(0, col - 1)
  let utf16 = 0
  let seen = 0
  for (const ch of lineText) {
    if (seen >= runeIndex) {
      break
    }
    utf16 += ch.length
    seen += 1
  }
  if (seen < runeIndex) {
    utf16 += runeIndex - seen
  }
  return offset + utf16
}

export function codePointLengthAt(text: string, offset: number): number {
  if (offset < 0 || offset >= text.length) {
    return 0
  }
  return text.codePointAt(offset)! > 0xffff ? 2 : 1
}

export interface MarkdownBlock {
  text: string
  startLine: number
  endLine: number
}

export function splitMarkdownBlocks(markdown: string): MarkdownBlock[] {
  const lines = markdown.split('\n')
  const blocks: MarkdownBlock[] = []
  let start = 0
  let inFence = false
  const push = (end: number) => {
    const slice = lines.slice(start, end)
    if (slice.join('').trim() !== '') {
      blocks.push({ text: slice.join('\n'), startLine: start + 1, endLine: end })
    }
    start = end
  }
  for (let i = 0; i < lines.length; i += 1) {
    const trimmed = lines[i].trim()
    if (trimmed.startsWith('```') || trimmed.startsWith('~~~')) {
      inFence = !inFence
      continue
    }
    if (!inFence && trimmed === '') {
      push(i)
      start = i + 1
    }
  }
  push(lines.length)
  return blocks
}

export function groupCommentsByAnchor(
  comments: ReviewComment[],
  anchor: string,
): ReviewComment[] {
  // Start from roots at this anchor only; replies attach via parent_comment_id
  // even when the reply itself carries no anchor_ref. Anchorless replies must
  // never be duplicated into the general discussion group.
  const direct = comments.filter(
    (comment) => !comment.parent_comment_id && (comment.anchor_ref ?? '') === anchor,
  )
  const ids = new Set(direct.map((comment) => comment.comment_id))
  let changed = true
  while (changed) {
    changed = false
    for (const comment of comments) {
      if (
        comment.parent_comment_id &&
        ids.has(comment.parent_comment_id) &&
        !ids.has(comment.comment_id)
      ) {
        ids.add(comment.comment_id)
        direct.push(comment)
        changed = true
      }
    }
  }
  return direct
}

export function unresolvedCommentCounts(comments: ReviewComment[]): {
  unresolved: number
  total: number
} {
  const roots = comments.filter((comment) => !comment.parent_comment_id)
  const unresolved = roots.filter((comment) => !comment.resolved).length
  return { unresolved, total: roots.length }
}

export function commentAuthorLabel(comment: ReviewComment): string {
  const principal = comment.author_principal as Record<string, unknown> | undefined
  if (!principal) {
    return '参与者'
  }
  const id =
    (typeof principal.identity_id === 'string' && principal.identity_id) ||
    (typeof principal.on_behalf_of_user === 'string' && principal.on_behalf_of_user) ||
    ''
  const isBot = String(principal.kind ?? '').toUpperCase() === 'AGENT'
  return isBot ? `▲ ${id || 'AI 助手'}` : `■ ${id || '用户'}`
}

export function paragraphAnchors(markdown: string): { ref: string; label: string; line: number }[] {
  const lines = markdown.split('\n')
  const anchors: { ref: string; label: string; line: number }[] = []
  let currentStart = 0
  let paragraph = 0
  const push = (start: number, end: number) => {
    const text = lines.slice(start, end).join(' ').trim()
    if (text === '') {
      return
    }
    paragraph += 1
    const compact = text.length > 28 ? `${text.slice(0, 28)}…` : text
    anchors.push({ ref: `para:${paragraph}`, label: `段落 ${paragraph} · ${compact}`, line: start + 1 })
  }
  for (let i = 0; i < lines.length; i += 1) {
    if (lines[i].trim() === '') {
      push(currentStart, i)
      currentStart = i + 1
    }
  }
  push(currentStart, lines.length)
  if (anchors.length === 0) {
    anchors.push({ ref: 'para:1', label: '段落 1', line: 1 })
  }
  return anchors
}

export function headingLines(markdown: string): { id: string; text: string; line: number }[] {
  const out: { id: string; text: string; line: number }[] = []
  markdown.split('\n').forEach((line, index) => {
    const match = /^##\s+(.+?)\s*#*\s*$/.exec(line)
    if (match) {
      out.push({ id: `h2-${index + 1}`, text: match[1].trim(), line: index + 1 })
    }
  })
  return out
}

export function hydrationForWiki(wiki: WikiReadResp): Pick<
  WikiReadResp,
  'entities' | 'claims' | 'links' | 'observations'
> {
  return {
    entities: wiki.entities ?? {},
    claims: wiki.claims ?? {},
    links: wiki.links ?? {},
    observations: wiki.observations ?? {},
  }
}
