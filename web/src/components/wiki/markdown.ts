import MarkdownIt, { type Token } from 'markdown-it'
import { h, type VNode } from 'vue'
import type { WikiHeading, WikiReadResp } from '../../api/wiki'

export type AuthoredPrimitiveKind = 'entity' | 'rel' | 'claim' | 'obs'
export type RenderPrimitiveKind =
  | AuthoredPrimitiveKind
  | 'opaque'
  | 'redacted_obs'
  | 'redacted_claim'

export interface ClaimArg {
  kind: 'SELF' | 'ENTITY' | 'SCALAR'
  value: string
}

export interface ParsedPrimitive {
  raw: string
  kind: RenderPrimitiveKind
  start: number
  end: number
  line: number
  col: number
  jsStart: number
  jsEnd: number
  negative?: boolean
  entity_id?: string
  observation_id?: string
  predicate?: string
  direction?: '->' | '<-'
  claim_id?: string
  link_id?: string
  args?: ClaimArg[]
  text?: string
  redacted?: boolean
  serverMarker?: boolean
}

export interface WikiValidationError {
  line: number
  col: number
  code: string
  message: string
}

export interface WikiParseResult {
  primitives: ParsedPrimitive[]
  diagnostics: WikiValidationError[]
}

export interface WikiSelection {
  kind: AuthoredPrimitiveKind | 'opaque' | 'redacted_obs' | 'redacted_claim'
  entityId?: string
  targetEntityId?: string
  targetName?: string
  targetRedacted?: boolean
  sourceEntityId?: string
  sourceName?: string
  observationId?: string
  predicate?: string
  direction?: '->' | '<-'
  negative?: boolean
  claimId?: string
  linkId?: string
  phrase?: string
  args?: ClaimArg[]
  redacted?: boolean
  raw?: string
  sourceStart?: number
  sourceEnd?: number
}

export interface WikiRenderContext {
  hydration?: Pick<WikiReadResp, 'entities' | 'claims' | 'links' | 'observations'>
  onSelect?: (selection: WikiSelection) => void
  onEdit?: (selection: WikiSelection) => void
  currentEntityId?: string
  headings?: WikiHeading[]
}

interface SourceLine {
  start: number
  contentEnd: number
  next: number
}

type ContainerKind = '>' | '-'

interface ContainerMarker {
  kind: ContainerKind
  indent: number
}

interface LineContainer {
  containers: ContainerMarker[]
  contentStart: number
  blank: boolean
  listStart: boolean
}

interface FenceRange {
  start: number
  end: number
}

interface InlineBlock {
  start: number
  end: number
}

interface MarkdownLayout {
  fences: FenceRange[]
  blocks: InlineBlock[]
  lines: LineContainer[]
  sourceLines: SourceLine[]
}

const INVALID_SYNTAX_CODE = 'INVALID_WIKI_SYNTAX'

function isIDChar(c: string): boolean {
  return (
    (c >= 'A' && c <= 'Z') ||
    (c >= 'a' && c <= 'z') ||
    (c >= '0' && c <= '9') ||
    c === '.' ||
    c === '_' ||
    c === ':' ||
    c === '/' ||
    c === '-'
  )
}

function validID(s: string): boolean {
  if (s === '') {
    return false
  }
  for (let i = 0; i < s.length; i++) {
    if (!isIDChar(s[i])) {
      return false
    }
  }
  return true
}

function validEntityID(s: string): boolean {
  return validID(s) && s.includes(':')
}

function findUnescapedPipe(s: string): number {
  for (let i = 0; i < s.length; i++) {
    if (s[i] === '\\') {
      i++
      continue
    }
    if (s[i] === '|') {
      return i
    }
  }
  return -1
}

function findClaimPipe(s: string): number {
  let depth = 0
  let inQuote = false
  for (let i = 0; i < s.length; i++) {
    if (s[i] === '\\') {
      i++
      continue
    }
    if (depth > 0) {
      if (inQuote) {
        if (s[i] === '"') {
          inQuote = false
        }
        continue
      }
      switch (s[i]) {
        case '"':
          inQuote = true
          break
        case '(':
          depth++
          break
        case ')':
          depth--
          break
        default:
          break
      }
      continue
    }
    if (s[i] === '(') {
      depth = 1
      continue
    }
    if (s[i] === '|') {
      return i
    }
  }
  return -1
}

function unescapeText(s: string): string {
  let out = ''
  for (let i = 0; i < s.length; i++) {
    if (s[i] === '\\' && i + 1 < s.length) {
      const next = s[i + 1]
      if (next === '|' || next === ']' || next === '\\') {
        out += next
        i++
        continue
      }
    }
    out += s[i]
  }
  return out
}

function splitClaimArgs(raw: string): string[] {
  const parts: string[] = []
  let start = 0
  let inQuote = false
  for (let i = 0; i < raw.length; i++) {
    if (raw[i] === '\\') {
      i++
      continue
    }
    if (raw[i] === '"') {
      inQuote = !inQuote
      continue
    }
    if (!inQuote && raw[i] === ',') {
      parts.push(raw.slice(start, i))
      start = i + 1
    }
  }
  parts.push(raw.slice(start))
  return parts
}

function parseQuotedScalar(token: string): string | null {
  if (token.length < 2 || token[0] !== '"' || token[token.length - 1] !== '"') {
    return null
  }
  const inner = token.slice(1, -1)
  let out = ''
  for (let i = 0; i < inner.length; i++) {
    const c = inner[i]
    if (c === '\\') {
      if (i + 1 >= inner.length) {
        return null
      }
      const next = inner[i + 1]
      if (next === '"' || next === '\\') {
        out += next
      } else {
        out += '\\' + next
      }
      i++
      continue
    }
    if (c === '"') {
      return null
    }
    out += c
  }
  return out
}

function parseClaimArg(token: string): ClaimArg | string {
  if (token === '') {
    return 'empty claim argument'
  }
  if (token[0] === '"') {
    const value = parseQuotedScalar(token)
    if (value === null) {
      return 'invalid quoted claim scalar'
    }
    return { kind: 'SCALAR', value }
  }
  if (token === 'self') {
    return { kind: 'SELF', value: 'self' }
  }
  if (!validEntityID(token)) {
    return 'unquoted claim argument must be a valid entity ID'
  }
  return { kind: 'ENTITY', value: token }
}

function parseClaimArgs(raw: string): ClaimArg[] | string {
  if (raw.trim() === '') {
    return []
  }
  const parts = splitClaimArgs(raw)
  const args: ClaimArg[] = []
  for (const part of parts) {
    const parsed = parseClaimArg(part.trim())
    if (typeof parsed === 'string') {
      return parsed
    }
    args.push(parsed)
  }
  return args
}

function findMatchingParen(s: string): number {
  let depth = 0
  let inQuote = false
  for (let i = 0; i < s.length; i++) {
    const c = s[i]
    if (c === '\\') {
      i++
      continue
    }
    if (c === '"') {
      inQuote = !inQuote
      continue
    }
    if (inQuote) {
      continue
    }
    switch (c) {
      case '(':
        depth++
        break
      case ')':
        depth--
        if (depth === 0) {
          return i
        }
        break
      default:
        break
    }
  }
  return -1
}

function splitRelationHead(
  head: string,
): { pred: string; dir: '->' | '<-'; rest: string } | null {
  const outIdx = head.indexOf('->')
  const inIdx = head.indexOf('<-')
  let idx = -1
  if (outIdx >= 0 && (inIdx < 0 || outIdx < inIdx)) {
    idx = outIdx
  } else if (inIdx >= 0) {
    idx = inIdx
  }
  if (idx < 0) {
    return null
  }
  const pred = head.slice(0, idx)
  if (!validID(pred)) {
    return null
  }
  const dir = head.slice(idx, idx + 2) as '->' | '<-'
  return { pred, dir, rest: head.slice(idx + 2) }
}

function splitEntityBindings(rest: string): { id: string; bindings: string } {
  let cut = -1
  for (let i = 0; i < rest.length; i++) {
    if (rest[i] === '#' || rest[i] === '@') {
      cut = i
      break
    }
  }
  if (cut < 0) {
    return { id: rest, bindings: '' }
  }
  return { id: rest.slice(0, cut), bindings: rest.slice(cut) }
}

function splitBindingValue(rest: string): { value: string; tail: string } {
  let cut = -1
  for (let i = 0; i < rest.length; i++) {
    if (rest[i] === '#' || rest[i] === '@') {
      cut = i
      break
    }
  }
  if (cut < 0) {
    return { value: rest, tail: '' }
  }
  return { value: rest.slice(0, cut), tail: rest.slice(cut) }
}

function parseRelationBindings(bindings: string, prim: ParsedPrimitive): string | null {
  let lastRank = -1
  let remaining = bindings
  while (remaining.length > 0) {
    let kind: string | null = null
    for (const prefix of ['#clm:', '#lnk:', '@obs:']) {
      if (remaining.startsWith(prefix)) {
        kind = prefix
        break
      }
    }
    if (!kind) {
      return 'invalid relation binding'
    }
    const rank = kind === '#clm:' ? 0 : kind === '#lnk:' ? 1 : 2
    if (rank < lastRank) {
      return 'relation bindings must appear in #clm, #lnk, @obs order'
    }
    const { value, tail } = splitBindingValue(remaining.slice(kind.length))
    if (!validID(value)) {
      return 'invalid relation binding ID'
    }
    if (kind === '#clm:') {
      if (prim.claim_id) {
        return 'duplicate claim binding'
      }
      prim.claim_id = value
    } else if (kind === '#lnk:') {
      if (prim.link_id) {
        return 'duplicate link binding'
      }
      prim.link_id = value
    } else {
      if (prim.observation_id) {
        return 'duplicate observation binding'
      }
      prim.observation_id = value
    }
    lastRank = rank
    remaining = tail
  }
  return null
}

function parseClaimBindings(bindings: string, prim: ParsedPrimitive): string | null {
  let lastRank = -1
  let remaining = bindings
  while (remaining.length > 0) {
    if (remaining.startsWith('#clm:')) {
      if (lastRank > 0) {
        return 'claim bindings must appear in #clm, @obs order'
      }
      const { value, tail } = splitBindingValue(remaining.slice(5))
      if (!validID(value) || prim.claim_id) {
        return 'invalid claim binding'
      }
      prim.claim_id = value
      lastRank = 0
      remaining = tail
      continue
    }
    if (remaining.startsWith('@obs:')) {
      const { value, tail } = splitBindingValue(remaining.slice(5))
      if (!validID(value) || prim.observation_id) {
        return 'invalid claim binding'
      }
      prim.observation_id = value
      lastRank = 1
      remaining = tail
      continue
    }
    return 'invalid claim binding'
  }
  return null
}

function splitClaimHead(
  head: string,
): { pred: string; args: ClaimArg[]; rest: string } | string {
  let cut = -1
  for (let i = 0; i < head.length; i++) {
    const c = head[i]
    if (c === '(' || c === '#' || c === '@') {
      cut = i
      break
    }
  }
  const pred = cut >= 0 ? head.slice(0, cut) : head
  let rest = cut >= 0 ? head.slice(cut) : ''
  if (!validID(pred)) {
    return 'invalid claim predicate'
  }
  let args: ClaimArg[] = []
  if (rest.startsWith('(')) {
    const closeIdx = findMatchingParen(rest)
    if (closeIdx < 0) {
      return 'unclosed claim argument list'
    }
    const parsed = parseClaimArgs(rest.slice(1, closeIdx))
    if (typeof parsed === 'string') {
      return parsed
    }
    args = parsed
    rest = rest.slice(closeIdx + 1)
  }
  return { pred, args, rest }
}

function enforceClaimSelf(
  pred: string,
  args: ClaimArg[],
  arity: ((predicate: string) => number | undefined) | undefined,
  lexical: boolean,
): { args: ClaimArg[] } | string {
  const hasSelf = args.some((arg) => arg.kind === 'SELF')
  if (lexical) {
    if (!hasSelf) {
      return { args: [{ kind: 'SELF', value: 'self' }, ...args] }
    }
    return { args }
  }
  const expected = arity ? arity(pred) : undefined
  const known = expected !== undefined
  if (hasSelf) {
    if (known && args.length !== expected) {
      return 'claim argument count does not match predicate arity'
    }
    return { args }
  }
  if (!known) {
    return 'claim must reference self or match predicate arity'
  }
  if (expected < 1 || args.length !== expected - 1) {
    return 'claim must reference self or match predicate arity'
  }
  return { args: [{ kind: 'SELF', value: 'self' }, ...args] }
}

function parseEntityBody(
  body: string,
): { entity_id: string; text: string } | string {
  const pipe = findUnescapedPipe(body)
  const idPart = pipe >= 0 ? body.slice(0, pipe) : body
  const textPart = pipe >= 0 ? body.slice(pipe + 1) : ''
  if (!validEntityID(idPart)) {
    return 'invalid entity ID'
  }
  return { entity_id: idPart, text: unescapeText(textPart) }
}

function parseObservationBody(
  body: string,
): { observation_id: string; text: string } | string {
  const pipe = findUnescapedPipe(body)
  const idPart = pipe >= 0 ? body.slice(0, pipe) : body
  const textPart = pipe >= 0 ? body.slice(pipe + 1) : ''
  if (!validID(idPart)) {
    return 'invalid observation ID'
  }
  return { observation_id: idPart, text: unescapeText(textPart) }
}

function parseRelationBody(body: string): ParsedPrimitive | string {
  const pipe = findUnescapedPipe(body)
  const head = pipe >= 0 ? body.slice(0, pipe) : body
  const phraseRaw = pipe >= 0 ? body.slice(pipe + 1) : ''
  const split = splitRelationHead(head)
  if (!split) {
    return 'invalid relation syntax'
  }
  const { id: entityID, bindings } = splitEntityBindings(split.rest)
  if (!validEntityID(entityID)) {
    return 'invalid relation target entity ID'
  }
  const prim: ParsedPrimitive = {
    raw: '',
    kind: 'rel',
    start: 0,
    end: 0,
    line: 0,
    col: 0,
    jsStart: 0,
    jsEnd: 0,
    predicate: split.pred,
    direction: split.dir,
    entity_id: entityID,
    text: unescapeText(phraseRaw),
  }
  const err = parseRelationBindings(bindings, prim)
  if (err) {
    return err
  }
  return prim
}

function parseClaimBody(
  body: string,
  arity: ((predicate: string) => number | undefined) | undefined,
  lexical: boolean,
): ParsedPrimitive | string {
  const pipe = findClaimPipe(body)
  const head = pipe >= 0 ? body.slice(0, pipe) : body
  const phraseRaw = pipe >= 0 ? body.slice(pipe + 1) : ''
  const split = splitClaimHead(head)
  if (typeof split === 'string') {
    return split
  }
  let prim: ParsedPrimitive = {
    raw: '',
    kind: 'claim',
    start: 0,
    end: 0,
    line: 0,
    col: 0,
    jsStart: 0,
    jsEnd: 0,
    predicate: split.pred,
    args: split.args,
    text: unescapeText(phraseRaw),
  }
  const bindErr = parseClaimBindings(split.rest, prim)
  if (bindErr) {
    return bindErr
  }
  const enforced = enforceClaimSelf(split.pred, prim.args ?? [], arity, lexical)
  if (typeof enforced === 'string') {
    return enforced
  }
  prim = { ...prim, args: enforced.args }
  return prim
}

function readPrimitiveKind(
  markdown: string,
  pos: number,
  limit: number,
): { kind: AuthoredPrimitiveKind; next: number } | string {
  const start = pos
  let p = pos
  while (
    p < limit &&
    markdown[p] !== ':' &&
    markdown[p] !== ']' &&
    markdown[p] !== '|' &&
    markdown[p] !== '\n'
  ) {
    p++
  }
  if (p >= limit || markdown[p] !== ':') {
    return 'wiki primitive is missing its kind separator'
  }
  const word = markdown.slice(start, p)
  if (word === 'entity' || word === 'rel' || word === 'claim' || word === 'obs') {
    return { kind: word, next: p + 1 }
  }
  return 'unknown or forged wiki primitive kind'
}

interface ClosingScanState {
  inQuote: boolean
  inArgs: boolean
  seenPipe: boolean
  depth: number
}

function consumeClaimByte(st: ClosingScanState, c: string, claim: boolean): boolean {
  if (!claim || st.seenPipe) {
    return false
  }
  if (!st.inArgs) {
    if (c === '(') {
      st.inArgs = true
      st.depth = 1
      return true
    }
    if (c === '|') {
      st.seenPipe = true
      return true
    }
    return false
  }
  if (st.inQuote) {
    if (c === '"') {
      st.inQuote = false
    }
    return true
  }
  switch (c) {
    case '"':
      st.inQuote = true
      return true
    case '(':
      st.depth++
      return true
    case ')':
      st.depth--
      if (st.depth === 0) {
        st.inArgs = false
      }
      return true
    default:
      return false
  }
}

function scanToClosing(
  s: string,
  i: number,
  limit: number,
  claim: boolean,
): { bodyEnd: number; end: number } | null {
  const state: ClosingScanState = {
    inQuote: false,
    inArgs: false,
    seenPipe: false,
    depth: 0,
  }
  for (let j = i; j < limit; j++) {
    const c = s[j]
    if (c === '\\') {
      if (j + 1 < limit) {
        j++
      }
      continue
    }
    if (consumeClaimByte(state, c, claim)) {
      continue
    }
    if (!state.inQuote && c === ']' && j + 1 < limit && s[j + 1] === ']') {
      return { bodyEnd: j, end: j + 2 }
    }
  }
  return null
}

function parsePrimitiveBody(
  kind: AuthoredPrimitiveKind,
  body: string,
  arity: ((predicate: string) => number | undefined) | undefined,
  lexical: boolean,
): ParsedPrimitive | string {
  switch (kind) {
    case 'entity': {
      const parsed = parseEntityBody(body)
      if (typeof parsed === 'string') {
        return parsed
      }
      return {
        raw: '',
        kind,
        start: 0,
        end: 0,
        line: 0,
        col: 0,
        jsStart: 0,
        jsEnd: 0,
        ...parsed,
      }
    }
    case 'obs': {
      const parsed = parseObservationBody(body)
      if (typeof parsed === 'string') {
        return parsed
      }
      return {
        raw: '',
        kind,
        start: 0,
        end: 0,
        line: 0,
        col: 0,
        jsStart: 0,
        jsEnd: 0,
        ...parsed,
      }
    }
    case 'rel':
      return parseRelationBody(body)
    case 'claim':
      return parseClaimBody(body, arity, lexical)
  }
}

// --- Markdown layout analysis (mirrors internal/collab/grammar.go) ---

function leadingSpaces(line: string): number {
  let n = 0
  while (n < line.length && line[n] === ' ') {
    n++
  }
  return n
}

function splitLines(markdown: string): SourceLine[] {
  const lines: SourceLine[] = []
  for (let pos = 0; pos < markdown.length; ) {
    let i = pos
    while (i < markdown.length && markdown[i] !== '\n' && markdown[i] !== '\r') {
      i++
    }
    let next = i
    if (i < markdown.length) {
      if (markdown[i] === '\r' && i + 1 < markdown.length && markdown[i + 1] === '\n') {
        next = i + 2
      } else {
        next = i + 1
      }
    }
    lines.push({ start: pos, contentEnd: i, next })
    pos = next
  }
  return lines
}

function matchQuoteMarker(s: string, pos: number, end: number): number | null {
  let q = pos
  let spaces = 0
  while (q < end && s[q] === ' ' && spaces < 4) {
    q++
    spaces++
  }
  if (spaces > 3 || q >= end || s[q] !== '>') {
    return null
  }
  q++
  if (q < end && (s[q] === ' ' || s[q] === '\t')) {
    q++
  }
  return q
}

function detectListMarker(s: string, start: number, end: number): number | null {
  let i = start
  let spaces = 0
  while (i < end && s[i] === ' ' && spaces < 4) {
    i++
    spaces++
  }
  if (spaces > 3 || i >= end) {
    return null
  }
  let markerEnd = -1
  if (s[i] === '-' || s[i] === '*' || s[i] === '+') {
    markerEnd = i + 1
  } else if (s[i] >= '0' && s[i] <= '9') {
    let j = i
    while (j < end && s[j] >= '0' && s[j] <= '9' && j - i < 9) {
      j++
    }
    if (j < end && (s[j] === '.' || s[j] === ')') && j - i <= 9) {
      markerEnd = j + 1
    }
  }
  if (markerEnd < 0) {
    return null
  }
  if (markerEnd < end && s[markerEnd] !== ' ' && s[markerEnd] !== '\t') {
    return null
  }
  if (markerEnd >= end) {
    return markerEnd
  }
  let j = markerEnd
  let count = 0
  while (j < end && (s[j] === ' ' || s[j] === '\t') && count < 5) {
    j++
    count++
  }
  if (count === 0) {
    return null
  }
  if (count > 4) {
    return markerEnd + 1
  }
  return j
}

function sameContainers(a: ContainerMarker[], b: ContainerMarker[]): boolean {
  if (a.length !== b.length) {
    return false
  }
  for (let i = 0; i < a.length; i++) {
    if (a[i].kind !== b[i].kind || a[i].indent !== b[i].indent) {
      return false
    }
  }
  return true
}

function canLazyQuoteContinuation(open: ContainerMarker[], cur: ContainerMarker[]): boolean {
  if (cur.length >= open.length) {
    return false
  }
  for (let i = 0; i < cur.length; i++) {
    if (cur[i].kind !== open[i].kind || cur[i].indent !== open[i].indent) {
      return false
    }
  }
  for (const marker of open.slice(cur.length)) {
    if (marker.kind !== '>') {
      return false
    }
  }
  return true
}

function isThematicBreak(line: string): boolean {
  const spaces = leadingSpaces(line)
  if (spaces > 3) {
    return false
  }
  const rest = line.slice(spaces).replace(/[ \t]+$/, '')
  if (rest.length < 3) {
    return false
  }
  let marker = ''
  let count = 0
  for (let i = 0; i < rest.length; i++) {
    const c = rest[i]
    if (c === ' ' || c === '\t') {
      continue
    }
    if (c !== '*' && c !== '_' && c !== '-') {
      return false
    }
    if (marker === '') {
      marker = c
    } else if (c !== marker) {
      return false
    }
    count++
  }
  return count >= 3
}

function isSetextUnderline(line: string): boolean {
  const spaces = leadingSpaces(line)
  if (spaces > 3) {
    return false
  }
  const rest = line.slice(spaces).replace(/[ \t]+$/, '')
  if (rest === '' || (rest[0] !== '=' && rest[0] !== '-')) {
    return false
  }
  for (let i = 1; i < rest.length; i++) {
    if (rest[i] !== rest[0]) {
      return false
    }
  }
  return true
}

function parseHeadingLine(line: string): { level: number; text: string } | null {
  const spaces = leadingSpaces(line)
  if (spaces > 3) {
    return null
  }
  let rest = line.slice(spaces)
  let level = 0
  while (level < rest.length && rest[level] === '#') {
    level++
  }
  if (level < 1 || level > 6) {
    return null
  }
  rest = rest.slice(level)
  if (rest !== '' && rest[0] !== ' ' && rest[0] !== '\t') {
    return null
  }
  rest = rest.replace(/^[ \t]+|[ \t]+$/g, '')
  const trimmed = rest.replace(/#+$/, '')
  if (trimmed.length < rest.length && (trimmed === '' || trimmed.endsWith(' ') || trimmed.endsWith('\t'))) {
    rest = trimmed.replace(/[ \t]+$/, '')
  }
  return { level, text: rest }
}

function openingFence(line: string): { ch: string; n: number } | null {
  const spaces = leadingSpaces(line)
  if (spaces > 3) {
    return null
  }
  const rest = line.slice(spaces)
  if (rest.length < 3 || (rest[0] !== '`' && rest[0] !== '~')) {
    return null
  }
  const ch = rest[0]
  let n = 0
  while (n < rest.length && rest[n] === ch) {
    n++
  }
  if (n < 3) {
    return null
  }
  if (ch === '`' && rest.slice(n).includes('`')) {
    return null
  }
  return { ch, n }
}

function isClosingFence(line: string, ch: string, minLen: number): boolean {
  const spaces = leadingSpaces(line)
  if (spaces > 3) {
    return false
  }
  const rest = line.slice(spaces)
  let n = 0
  while (n < rest.length && rest[n] === ch) {
    n++
  }
  if (n < minLen) {
    return false
  }
  return rest.slice(n).replace(/^[ \t]+|[ \t]+$/g, '') === ''
}

function matchActiveContainers(
  markdown: string,
  line: SourceLine,
  active: ContainerMarker[],
): { pos: number; matched: number; rawBlank: boolean } {
  const rawBlank = markdown.slice(line.start, line.contentEnd).replace(/[ \t]/g, '') === ''
  let pos = line.start
  let matched = 0
  for (const marker of active) {
    if (marker.kind === '-') {
      if (rawBlank) {
        matched++
        continue
      }
      let spaces = 0
      while (pos + spaces < line.contentEnd && markdown[pos + spaces] === ' ') {
        spaces++
      }
      if (spaces < marker.indent) {
        break
      }
      pos += marker.indent
      matched++
      continue
    }
    const next = matchQuoteMarker(markdown, pos, line.contentEnd)
    if (next === null) {
      break
    }
    pos = next
    matched++
  }
  return { pos, matched, rawBlank }
}

function parseNewContainers(
  markdown: string,
  line: SourceLine,
  pos: number,
): { containers: ContainerMarker[]; pos: number; listStarted: boolean } {
  const containers: ContainerMarker[] = []
  let p = pos
  let listStarted = false
  while (p < line.contentEnd) {
    if (isThematicBreak(markdown.slice(p, line.contentEnd))) {
      break
    }
    const next = matchQuoteMarker(markdown, p, line.contentEnd)
    if (next !== null) {
      containers.push({ kind: '>', indent: 0 })
      p = next
      continue
    }
    const listContent = detectListMarker(markdown, p, line.contentEnd)
    if (listContent !== null) {
      const indent = listContent - p
      if (indent <= 0) {
        break
      }
      containers.push({ kind: '-', indent })
      p = listContent
      listStarted = true
      continue
    }
    break
  }
  return { containers, pos: p, listStarted }
}

function parseLineState(
  markdown: string,
  line: SourceLine,
  tracker: ContainerMarker[],
): { state: LineContainer; tracker: ContainerMarker[] } {
  const { pos, matched, rawBlank } = matchActiveContainers(markdown, line, tracker)
  let base = tracker.slice(0, matched)
  if (rawBlank) {
    return {
      state: { containers: base, contentStart: line.contentEnd, blank: true, listStart: false },
      tracker: base,
    }
  }
  const added = parseNewContainers(markdown, line, pos)
  base = [...base, ...added.containers]
  const blank = markdown.slice(added.pos, line.contentEnd).replace(/[ \t]/g, '') === ''
  return {
    state: {
      containers: base,
      contentStart: added.pos,
      blank,
      listStart: added.listStarted,
    },
    tracker: base,
  }
}

function analyzeContainersAndFences(
  markdown: string,
  lines: SourceLine[],
): { states: LineContainer[]; fences: FenceRange[] } {
  const states: LineContainer[] = []
  const fences: FenceRange[] = []
  let tracker: ContainerMarker[] = []
  let active: { start: number; containers: ContainerMarker[]; char: string; length: number } | null =
    null
  for (let idx = 0; idx < lines.length; idx++) {
    const line = lines[idx]
    if (active !== null) {
      const { pos, matched, rawBlank } = matchActiveContainers(markdown, line, active.containers)
      if (matched === active.containers.length) {
        const tail = markdown.slice(pos, line.contentEnd)
        const blank = rawBlank || tail.replace(/[ \t]/g, '') === ''
        const state: LineContainer = {
          containers: active.containers.slice(),
          contentStart: pos,
          blank,
          listStart: false,
        }
        states[idx] = state
        tracker = active.containers.slice()
        if (blank) {
          continue
        }
        if (isClosingFence(tail, active.char, active.length)) {
          const end = Math.min(line.next, markdown.length)
          fences.push({ start: active.start, end })
          active = null
        }
        continue
      }
      fences.push({ start: active.start, end: line.start })
      tracker = active.containers.slice()
      active = null
    }
    const parsed = parseLineState(markdown, line, tracker)
    states[idx] = parsed.state
    tracker = parsed.tracker
    if (parsed.state.blank) {
      continue
    }
    const content = markdown.slice(parsed.state.contentStart, line.contentEnd)
    const fence = openingFence(content)
    if (fence) {
      active = {
        start: line.start,
        containers: parsed.state.containers.slice(),
        char: fence.ch,
        length: fence.n,
      }
    }
  }
  if (active !== null) {
    fences.push({ start: active.start, end: markdown.length })
  }
  return { states, fences }
}

function buildInlineBlocks(
  markdown: string,
  lines: SourceLine[],
  states: LineContainer[],
  fences: FenceRange[],
): InlineBlock[] {
  const blocks: InlineBlock[] = []
  let open = false
  let curStart = 0
  let curEnd = 0
  let curContainers: ContainerMarker[] = []
  const closeBlock = (): void => {
    if (open && curEnd > curStart) {
      blocks.push({ start: curStart, end: curEnd })
    }
    open = false
    curContainers = []
  }
  let fenceIdx = 0
  lines.forEach((line, idx) => {
    while (fenceIdx < fences.length && fences[fenceIdx].end <= line.start) {
      fenceIdx++
    }
    if (
      fenceIdx < fences.length &&
      line.start >= fences[fenceIdx].start &&
      line.start < fences[fenceIdx].end
    ) {
      closeBlock()
      return
    }
    const state = states[idx]
    const content = markdown.slice(state.contentStart, line.contentEnd)
    if (state.blank || content.replace(/[ \t]/g, '') === '') {
      closeBlock()
      return
    }
    if (parseHeadingLine(content) !== null) {
      closeBlock()
      blocks.push({ start: line.start, end: line.contentEnd })
      return
    }
    if (isThematicBreak(content) || isSetextUnderline(content)) {
      closeBlock()
      return
    }
    if (state.listStart) {
      closeBlock()
    }
    if (open && !sameContainers(curContainers, state.containers)) {
      if (!state.listStart && canLazyQuoteContinuation(curContainers, state.containers)) {
        curEnd = line.contentEnd
        return
      }
      closeBlock()
    }
    if (!open) {
      curStart = line.start
      curEnd = line.contentEnd
      curContainers = state.containers.slice()
      open = true
    } else {
      curEnd = line.contentEnd
    }
  })
  closeBlock()
  return blocks
}

function analyzeMarkdown(markdown: string): MarkdownLayout {
  const sourceLines = splitLines(markdown)
  const { states, fences } = analyzeContainersAndFences(markdown, sourceLines)
  return {
    fences,
    blocks: buildInlineBlocks(markdown, sourceLines, states, fences),
    lines: states,
    sourceLines,
  }
}

interface ServerHeading {
  level: number
  id: string
  text: string
  lineStart: number
  matched: boolean
}

function inFenceRange(fences: FenceRange[], offset: number): boolean {
  return fences.some((fence) => offset >= fence.start && offset < fence.end)
}

function collectSetextHeading(
  markdown: string,
  lines: SourceLine[],
  layout: MarkdownLayout,
  start: number,
  first: string,
): { level: number; text: string; last: number } | null {
  const parts = [first]
  const state = layout.lines[start]
  for (let j = start + 1; j < lines.length; j++) {
    if (inFenceRange(layout.fences, lines[j].start)) {
      break
    }
    const nextState = layout.lines[j]
    if (nextState.blank || !sameContainers(nextState.containers, state.containers)) {
      break
    }
    const nextContent = markdown.slice(nextState.contentStart, lines[j].contentEnd)
    if (isSetextUnderline(nextContent)) {
      const level = nextContent.trimStart().startsWith('-') ? 2 : 1
      return { level, text: parts.join('\n'), last: j }
    }
    if (isThematicBreak(nextContent) || nextState.listStart) {
      break
    }
    if (parseHeadingLine(nextContent) !== null) {
      break
    }
    parts.push(nextContent)
  }
  return null
}

function isASCIIPunctuation(c: string): boolean {
  return (
    (c >= '!' && c <= '/') ||
    (c >= ':' && c <= '@') ||
    (c >= '[' && c <= '`') ||
    (c >= '{' && c <= '~')
  )
}

function collapseLineBreaks(s: string): string {
  let out = ''
  for (let i = 0; i < s.length; i++) {
    if (s[i] === '\r' || s[i] === '\n') {
      out += ' '
      if (s[i] === '\r' && i + 1 < s.length && s[i + 1] === '\n') {
        i++
      }
      continue
    }
    out += s[i]
  }
  return out
}

function findPipeOutsideQuotes(s: string): number {
  let inQuote = false
  for (let i = 0; i < s.length; i++) {
    if (s[i] === '\\') {
      i++
      continue
    }
    if (s[i] === '"') {
      inQuote = !inQuote
      continue
    }
    if (!inQuote && s[i] === '|') {
      return i
    }
  }
  return -1
}

function placeholderAlias(inner: string, fallback: string): string {
  const pipe = findPipeOutsideQuotes(inner)
  if (pipe < 0) {
    return fallback
  }
  const alias = unescapeText(inner.slice(pipe + 1))
  if (alias === '') {
    return fallback
  }
  return alias
}

function placeholderDisplay(s: string, i: number): { display: string; next: number } | null {
  const closing = scanToClosing(s, i + 2, s.length, false)
  if (!closing) {
    return null
  }
  const inner = s.slice(i + 2, closing.bodyEnd)
  if (inner.startsWith('opaque:')) {
    return { display: placeholderAlias(inner, '[无权查看]'), next: closing.end }
  }
  if (inner === 'redacted_obs' || inner.startsWith('redacted_obs|')) {
    return { display: placeholderAlias(inner, '[受限依据]'), next: closing.end }
  }
  if (inner.startsWith('redacted_claim:')) {
    return { display: placeholderAlias(inner, '[受限声明]'), next: closing.end }
  }
  return null
}

function parsedPrimitiveDisplay(prim: ParsedPrimitive): string {
  switch (prim.kind) {
    case 'entity':
      return prim.text || prim.entity_id || ''
    case 'rel':
    case 'claim':
      return prim.text || prim.predicate || ''
    case 'obs':
      return prim.text || prim.observation_id || ''
    default:
      return ''
  }
}

// Mirrors internal/collab.renderDisplayText so heading candidates normalize to
// the same display contract the frozen Go server emits.
function renderDisplayText(s: string): string {
  let out = ''
  const lineStarts = computeLineStarts(s)
  for (let i = 0; i < s.length; ) {
    const c = s[i]
    if (c === '\r' || c === '\n') {
      out += ' '
      if (c === '\r' && i + 1 < s.length && s[i + 1] === '\n') {
        i++
      }
      i++
      continue
    }
    if (c === '\\' && i + 1 < s.length && isASCIIPunctuation(s[i + 1])) {
      out += s[i + 1]
      i += 2
      continue
    }
    if (c === '`') {
      const n = backtickRun(s, i, s.length)
      const closeStart = findBacktickRun(s, i + n, s.length, n)
      if (closeStart >= 0) {
        out += collapseLineBreaks(s.slice(i + n, closeStart))
        i = closeStart + n
        continue
      }
      out += s.slice(i, i + n)
      i += n
      continue
    }
    if (c === '[' && i + 1 < s.length && s[i + 1] === '[') {
      const parsed = parsePrimitiveAt(s, i, s.length, undefined, lineStarts, true)
      if (typeof parsed !== 'string') {
        out += parsedPrimitiveDisplay(parsed.prim)
        i = parsed.next
        continue
      }
      const placeholder = placeholderDisplay(s, i)
      if (placeholder) {
        out += placeholder.display
        i = placeholder.next
        continue
      }
    }
    out += c
    i++
  }
  return out.trim()
}

// Mirrors internal/collab ExtractHeadings so heading IDs and source positions
// stay aligned with the frozen Go scanner even when markdown-it disagrees on
// list/paragraph interruption.
function extractServerHeadings(markdown: string, headings?: WikiHeading[]): ServerHeading[] {
  const layout = analyzeMarkdown(markdown)
  const lines = layout.sourceLines
  const detected: Array<{ level: number; text: string; lineStart: number }> = []
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]
    if (inFenceRange(layout.fences, line.start)) {
      continue
    }
    const state = layout.lines[i]
    if (!state || state.blank) {
      continue
    }
    const content = markdown.slice(state.contentStart, line.contentEnd)
    const atx = parseHeadingLine(content)
    if (atx) {
      detected.push({ level: atx.level, text: atx.text, lineStart: line.start })
      continue
    }
    if (isThematicBreak(content) || isSetextUnderline(content)) {
      continue
    }
    const setext = collectSetextHeading(markdown, lines, layout, i, content)
    if (setext) {
      detected.push({ level: setext.level, text: setext.text, lineStart: line.start })
      i = setext.last
    }
  }
  const supplied = headings ?? []
  const usedSupplied = new Set<number>()
  const matchedHeadings = new Map<number, { id: string; text: string }>()
  detected.forEach((candidate, index) => {
    const normalized = renderDisplayText(candidate.text)
    const matchIndex = supplied.findIndex(
      (heading, suppliedIndex) =>
        !usedSupplied.has(suppliedIndex) &&
        heading.level === candidate.level &&
        heading.text.trim() === normalized,
    )
    if (matchIndex >= 0) {
      usedSupplied.add(matchIndex)
      matchedHeadings.set(index, {
        id: supplied[matchIndex].id,
        text: supplied[matchIndex].text,
      })
    }
  })
  const reservedIds = new Set(supplied.map((heading) => heading.id))
  const counters: Record<number, number> = {}
  return detected.map((heading, index) => {
    const matchedHeading = matchedHeadings.get(index)
    if (matchedHeading) {
      return {
        level: heading.level,
        id: matchedHeading.id,
        text: matchedHeading.text,
        lineStart: heading.lineStart,
        matched: true,
      }
    }
    let localId = ''
    do {
      counters[heading.level] = (counters[heading.level] ?? 0) + 1
      localId = `wiki-local-h${heading.level}-${counters[heading.level]}`
    } while (reservedIds.has(localId))
    reservedIds.add(localId)
    return {
      level: heading.level,
      id: localId,
      text: renderDisplayText(heading.text),
      lineStart: heading.lineStart,
      matched: false,
    }
  })
}

function normalizeMarkdownForHeadings(
  markdown: string,
  baseLineMap?: number[],
): {
  source: string
  lineMap: number[]
} {
  const layout = analyzeMarkdown(markdown)
  const outLines: string[] = []
  const lineMap: number[] = []
  layout.sourceLines.forEach((line, idx) => {
    const state = layout.lines[idx]
    const content = markdown.slice(state.contentStart, line.contentEnd)
    const originalStart = baseLineMap?.[idx] ?? line.start
    if (
      !inFenceRange(layout.fences, line.start) &&
      !state.blank &&
      state.listStart &&
      parseHeadingLine(content) !== null &&
      outLines.length > 0 &&
      outLines[outLines.length - 1].trim() !== ''
    ) {
      outLines.push('')
      lineMap.push(originalStart)
    }
    const raw = markdown
      .slice(line.start, line.next)
      .replace(/\r\n$/, '')
      .replace(/[\r\n]$/, '')
    outLines.push(raw)
    lineMap.push(originalStart)
  })
  return { source: outLines.join('\n'), lineMap }
}

function computeLineStarts(markdown: string): number[] {
  const starts = [0]
  for (let i = 0; i < markdown.length; i++) {
    if (markdown[i] === '\r') {
      if (i + 1 < markdown.length && markdown[i + 1] === '\n') {
        i++
      }
      starts.push(i + 1)
    } else if (markdown[i] === '\n') {
      starts.push(i + 1)
    }
  }
  return starts
}

const utf8Encoder = new TextEncoder()

function byteOffsetOf(markdown: string, index: number): number {
  return utf8Encoder.encode(markdown.slice(0, index)).length
}

function lineCol(markdown: string, starts: number[], pos: number): { line: number; col: number } {
  let lo = 0
  let hi = starts.length
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (starts[mid] <= pos) {
      lo = mid + 1
    } else {
      hi = mid
    }
  }
  const idx = Math.max(lo - 1, 0)
  const safePos = Math.min(Math.max(pos, starts[idx]), markdown.length)
  const prefix = markdown.slice(starts[idx], safePos)
  return { line: idx + 1, col: Array.from(prefix).length + 1 }
}

function skipEscape(s: string, i: number, end: number): number {
  let n = 0
  while (i + n < end && s[i + n] === '\\') {
    n++
  }
  const next = i + n
  if (next >= end) {
    return end
  }
  if (n % 2 === 1) {
    if (s[next] === '`') {
      return next + 1
    }
    if (s[next] === '[' && next + 1 < end && s[next + 1] === '[') {
      return next + 2
    }
  }
  return next
}

function backtickRun(s: string, i: number, end: number): number {
  let n = 0
  while (i + n < end && s[i + n] === '`') {
    n++
  }
  return n
}

function findBacktickRun(s: string, i: number, end: number, want: number): number {
  let j = i
  while (j < end) {
    if (s[j] !== '`') {
      j++
      continue
    }
    const n = backtickRun(s, j, end)
    if (n === want) {
      return j
    }
    j += n
  }
  return -1
}

function skipInlineCode(s: string, i: number, end: number): number {
  const n = backtickRun(s, i, end)
  const closeStart = findBacktickRun(s, i + n, end, n)
  if (closeStart < 0) {
    return i + n
  }
  return closeStart + n
}

function parsePrimitiveAt(
  markdown: string,
  start: number,
  limit: number,
  arity: ((predicate: string) => number | undefined) | undefined,
  lineStarts: number[],
  lexical: boolean,
): { prim: ParsedPrimitive; next: number } | string {
  let pos = start + 2
  let negative = false
  if (pos < limit && markdown[pos] === '!') {
    negative = true
    pos++
  }
  const kindResult = readPrimitiveKind(markdown, pos, limit)
  if (typeof kindResult === 'string') {
    return kindResult
  }
  if (negative && kindResult.kind !== 'rel' && kindResult.kind !== 'claim') {
    return 'negative marker is only valid for rel and claim'
  }
  const closing = scanToClosing(markdown, kindResult.next, limit, kindResult.kind === 'claim')
  if (!closing) {
    return 'unclosed wiki primitive'
  }
  const body = markdown.slice(kindResult.next, closing.bodyEnd)
  const parsed = parsePrimitiveBody(kindResult.kind, body, arity, lexical)
  if (typeof parsed === 'string') {
    return parsed
  }
  const lc = lineCol(markdown, lineStarts, start)
  return {
    prim: {
      ...parsed,
      raw: markdown.slice(start, closing.end),
      kind: kindResult.kind,
      start: byteOffsetOf(markdown, start),
      end: byteOffsetOf(markdown, closing.end),
      line: lc.line,
      col: lc.col,
      jsStart: start,
      jsEnd: closing.end,
      negative,
    },
    next: closing.end,
  }
}

export function parseWikiMarkdown(
  markdown: string,
  predicateArities: Record<string, number> = {},
): WikiParseResult {
  const layout = analyzeMarkdown(markdown)
  const lineStarts = computeLineStarts(markdown)
  const primitives: ParsedPrimitive[] = []
  const diagnostics: WikiValidationError[] = []
  const arity = (pred: string): number | undefined => predicateArities[pred]
  const scanSegment = (start: number, end: number): boolean => {
    for (let i = start; i < end; ) {
      const c = markdown[i]
      if (c === '\\') {
        i = skipEscape(markdown, i, end)
        continue
      }
      if (c === '`') {
        i = skipInlineCode(markdown, i, end)
        continue
      }
      if (c === '[' && i + 1 < end && markdown[i + 1] === '[') {
        const result = parsePrimitiveAt(markdown, i, end, arity, lineStarts, false)
        if (typeof result === 'string') {
          const lc = lineCol(markdown, lineStarts, i)
          diagnostics.push({
            line: lc.line,
            col: lc.col,
            code: INVALID_SYNTAX_CODE,
            message: result,
          })
          return false
        }
        primitives.push(result.prim)
        i = result.next
        continue
      }
      i++
    }
    return true
  }
  for (const block of layout.blocks) {
    if (!scanSegment(block.start, block.end)) {
      break
    }
  }
  return { primitives, diagnostics }
}

function parseServerMarkerAt(
  markdown: string,
  start: number,
  limit: number,
  lineStarts: number[],
): { prim: ParsedPrimitive; next: number } | null {
  let pos = start + 2
  const prefixStart = pos
  while (pos < limit && isIDChar(markdown[pos]) && markdown[pos] !== ':') {
    pos++
  }
  const first = markdown.slice(prefixStart, pos)
  let kind: RenderPrimitiveKind | null = null
  if (first === 'redacted_obs') {
    kind = 'redacted_obs'
  } else if (first === 'redacted_claim') {
    kind = 'redacted_claim'
    if (markdown[pos] === ':') {
      pos++
      while (pos < limit && isIDChar(markdown[pos])) {
        pos++
      }
    }
  } else if (markdown.slice(start + 2).startsWith('opaque:')) {
    kind = 'opaque'
    pos = start + 2 + 'opaque:'.length
    while (pos < limit && isIDChar(markdown[pos])) {
      pos++
    }
  }
  if (!kind) {
    return null
  }
  const closing = scanToClosing(markdown, pos, limit, false)
  if (!closing) {
    return null
  }
  const body = markdown.slice(pos, closing.bodyEnd)
  const pipe = findUnescapedPipe(body)
  const label = pipe >= 0 ? unescapeText(body.slice(pipe + 1)) : ''
  const idPart = pipe >= 0 ? body.slice(0, pipe) : body
  const lc = lineCol(markdown, lineStarts, start)
  const prim: ParsedPrimitive = {
    raw: markdown.slice(start, closing.end),
    kind,
    start: byteOffsetOf(markdown, start),
    end: byteOffsetOf(markdown, closing.end),
    line: lc.line,
    col: lc.col,
    jsStart: start,
    jsEnd: closing.end,
    text: label,
    redacted: true,
    serverMarker: true,
  }
  if (kind === 'opaque') {
    prim.entity_id = idPart.startsWith('opaque:') ? idPart : `opaque:${idPart}`
  }
  if (kind === 'redacted_claim') {
    prim.claim_id = idPart
  }
  return { prim, next: closing.end }
}

export interface ScanOptions {
  lexical?: boolean
  includeServerMarkers?: boolean
  predicateArities?: Record<string, number>
}

export function scanMarkdownPrimitives(
  markdown: string,
  options: ScanOptions = {},
): ParsedPrimitive[] {
  const lexical = options.lexical ?? true
  const includeServerMarkers = options.includeServerMarkers ?? true
  const arities = options.predicateArities ?? {}
  const arity = (pred: string): number | undefined => arities[pred]
  const layout = analyzeMarkdown(markdown)
  const lineStarts = computeLineStarts(markdown)
  const primitives: ParsedPrimitive[] = []
  for (const block of layout.blocks) {
    for (let i = block.start; i < block.end; ) {
      const c = markdown[i]
      if (c === '\\') {
        i = skipEscape(markdown, i, block.end)
        continue
      }
      if (c === '`') {
        i = skipInlineCode(markdown, i, block.end)
        continue
      }
      if (c === '[' && i + 1 < block.end && markdown[i + 1] === '[') {
        const result = parsePrimitiveAt(markdown, i, block.end, arity, lineStarts, lexical)
        if (typeof result !== 'string') {
          primitives.push(result.prim)
          i = result.next
          continue
        }
        if (includeServerMarkers) {
          const marker = parseServerMarkerAt(markdown, i, block.end, lineStarts)
          if (marker) {
            primitives.push(marker.prim)
            i = marker.next
            continue
          }
        }
        i++
        continue
      }
      i++
    }
  }
  return primitives
}

// --- VNode rendering ---

function isSafeLinkUrl(raw: string | null | undefined): raw is string {
  if (!raw) {
    return false
  }
  const trimmed = raw.trim()
  if (trimmed === '' || trimmed.startsWith('//')) {
    return false
  }
  if (trimmed.startsWith('#') || trimmed.startsWith('/')) {
    return true
  }
  try {
    const parsed = new URL(trimmed, 'https://erya.invalid')
    return parsed.protocol === 'http:' || parsed.protocol === 'https:' || parsed.protocol === 'mailto:'
  } catch {
    return false
  }
}

export function isSafeExternalHttpUrl(raw: string | null | undefined): raw is string {
  if (!raw) {
    return false
  }
  const trimmed = raw.trim()
  if (trimmed === '' || /[\u0000-\u001F\u007F]/.test(trimmed)) {
    return false
  }
  if (!/^https?:\/\//i.test(trimmed)) {
    return false
  }
  try {
    const parsed = new URL(trimmed)
    return parsed.protocol === 'http:' || parsed.protocol === 'https:'
  } catch {
    return false
  }
}

const PLACEHOLDER_RE = /\uE000(\d+)\uE001/g

interface RenderState {
  context: WikiRenderContext
  placeholders: ParsedPrimitive[]
  obsNumbers: Map<string, number>
  nextObsNumber: number
  select: (selection: WikiSelection) => void
}

function placeholderToken(index: number): string {
  return `\uE000${index}\uE001`
}

function entityDisplayName(state: RenderState, entityId: string): string {
  const hydrated = state.context.hydration?.entities?.[entityId]
  if (hydrated?.name) {
    return hydrated.name
  }
  return entityId
}

function isOpaqueEntityId(entityId: string | undefined): boolean {
  return entityId !== undefined && entityId.startsWith('opaque:')
}

function renderRedactedEntity(): VNode {
  return h(
    'span',
    {
      class: 'wiki-capsule wiki-capsule--entity wiki-capsule--redacted',
      'data-redacted': 'true',
    },
    [h('span', { class: 'wiki-glyph' }, '⬡⊘'), ' [无权查看]'],
  )
}

function renderRedactedObs(): VNode {
  return h(
    'span',
    {
      class: 'wiki-capsule wiki-capsule--obs wiki-capsule--redacted',
      'data-redacted': 'true',
    },
    '[⊘ 受限依据]',
  )
}

function renderRedactedClaim(): VNode {
  return h(
    'span',
    {
      class: 'wiki-capsule wiki-capsule--claim wiki-capsule--redacted',
      'data-redacted': 'true',
    },
    '[⊘ 受限声明]',
  )
}

function renderEntityPrimitive(state: RenderState, prim: ParsedPrimitive): VNode {
  const id = prim.entity_id ?? ''
  if (prim.kind === 'opaque' || prim.redacted || isOpaqueEntityId(id)) {
    return renderRedactedEntity()
  }
  const hydrated = state.context.hydration?.entities?.[id]
  const resolvedId = hydrated?.canonical_entity_id || id
  const name = prim.text && !hydrated ? prim.text : entityDisplayName(state, id)
  const selection: WikiSelection = {
    kind: 'entity',
    entityId: resolvedId,
    targetName: name,
    sourceStart: prim.jsStart,
    sourceEnd: prim.jsEnd,
  }
  return h(
    'button',
    {
      type: 'button',
      class: 'wiki-capsule wiki-capsule--entity',
      title: `实体：${name}`,
      'data-entity-id': id,
      onClick: (event: Event) => {
        event.preventDefault()
        state.select(selection)
      },
    },
    [h('span', { class: 'wiki-glyph', 'aria-hidden': 'true' }, '⬡'), ` ${name}`],
  )
}

function renderRelationPrimitive(state: RenderState, prim: ParsedPrimitive): VNode {
  const targetId = prim.entity_id ?? ''
  const targetRedacted = prim.redacted || isOpaqueEntityId(targetId)
  const phrase = prim.text && prim.text.trim() !== '' ? prim.text : (prim.predicate ?? '')
  const hydrated = targetRedacted ? undefined : state.context.hydration?.entities?.[targetId]
  const targetName = targetRedacted
    ? '[无权查看]'
    : (hydrated?.name ?? entityDisplayName(state, targetId))
  const negative = prim.negative === true
  const linkStatus = prim.link_id ? state.context.hydration?.links?.[prim.link_id]?.status : undefined
  const selection: WikiSelection = {
    kind: 'rel',
    predicate: prim.predicate,
    direction: prim.direction,
    negative,
    targetEntityId: targetId,
    targetName: targetRedacted ? '[无权查看]' : targetName,
    targetRedacted,
    observationId: prim.observation_id,
    claimId: prim.claim_id,
    linkId: prim.link_id,
    phrase,
    redacted: targetRedacted,
    raw: prim.raw,
    sourceStart: prim.jsStart,
    sourceEnd: prim.jsEnd,
  }
  const children: Array<string | VNode> = [
    h('span', { class: 'wiki-glyph', 'aria-hidden': 'true' }, negative ? '!◇' : '◇'),
    ` ${phrase} · `,
  ]
  if (targetRedacted) {
    children.push(h('span', { class: 'wiki-glyph' }, '⬡⊘'), ' [无权查看]')
  } else {
    children.push(h('span', { class: 'wiki-glyph', 'aria-hidden': 'true' }, '⬡'), ` ${targetName}`)
  }
  if (prim.observation_id === 'redacted') {
    children.push(' ')
    children.push(renderRedactedObs())
  }
  const classes = ['wiki-capsule', 'wiki-capsule--rel']
  if (negative) {
    classes.push('is-negative')
  }
  if (targetRedacted) {
    classes.push('is-redacted')
  }
  if (linkStatus === 'ACTIVE') {
    classes.push('is-linked')
  }
  const capsule = h(
    'button',
    {
      type: 'button',
      class: classes.join(' '),
      title: negative ? '反证关系' : '关系',
      'data-predicate': prim.predicate ?? '',
      'data-direction': prim.direction ?? '',
      'data-negative': negative ? 'true' : 'false',
      'data-redacted': targetRedacted ? 'true' : 'false',
      'data-link-id': prim.link_id ?? '',
      onClick: (event: Event) => {
        event.preventDefault()
        state.select(selection)
      },
    },
    ['[', ...children, ']'],
  )
  if (!state.context.onEdit) {
    return capsule
  }
  return h('span', { class: 'wiki-capsule-wrap wiki-capsule-wrap--rel' }, [
    capsule,
    h(
      'button',
      {
        type: 'button',
        class: 'wiki-capsule__edit',
        title: '编辑关系',
        'aria-label': '编辑关系',
        'data-testid': 'relation-capsule-edit',
        onClick: (event: Event) => {
          event.preventDefault()
          event.stopPropagation()
          state.context.onEdit?.(selection)
        },
      },
      '✎',
    ),
  ])
}

function renderClaimPrimitive(state: RenderState, prim: ParsedPrimitive): VNode {
  if (prim.kind === 'redacted_claim' || prim.redacted) {
    return renderRedactedClaim()
  }
  const opaqueArg = (prim.args ?? []).some(
    (arg) => arg.kind === 'ENTITY' && isOpaqueEntityId(arg.value),
  )
  if (opaqueArg) {
    return renderRedactedClaim()
  }
  const phrase = prim.text && prim.text.trim() !== '' ? prim.text : (prim.predicate ?? '')
  const negative = prim.negative === true
  const status = prim.claim_id ? state.context.hydration?.claims?.[prim.claim_id]?.status : undefined
  const classes = ['wiki-capsule', 'wiki-capsule--claim']
  if (negative) {
    classes.push('is-negative')
  }
  if (status) {
    classes.push(`is-${status.toLowerCase()}`, `is-status-${status.toLowerCase()}`)
  }
  const statusLabel = status ? epistemicStatusText(status) : ''
  const selection: WikiSelection = {
    kind: 'claim',
    predicate: prim.predicate,
    negative,
    phrase,
    args: prim.args,
    claimId: prim.claim_id,
    observationId: prim.observation_id,
    raw: prim.raw,
    sourceStart: prim.jsStart,
    sourceEnd: prim.jsEnd,
  }
  const children: Array<string | VNode> = [
    h('span', { class: 'wiki-glyph', 'aria-hidden': 'true' }, negative ? '!◇' : '◇'),
    ` ${phrase}`,
  ]
  if (statusLabel) {
    children.push(
      h('span', { class: 'wiki-capsule__status', 'data-epistemic': status }, ` · ${statusLabel}`),
    )
  }
  if (prim.observation_id === 'redacted') {
    children.push(' ')
    children.push(renderRedactedObs())
  }
  return h(
    'button',
    {
      type: 'button',
      class: classes.join(' '),
      title: statusLabel ? `声明：${statusLabel}` : '声明',
      'data-claim-id': prim.claim_id ?? '',
      'data-negative': negative ? 'true' : 'false',
      'data-epistemic': status ?? '',
      onClick: (event: Event) => {
        event.preventDefault()
        state.select(selection)
      },
    },
    ['[', ...children, ']'],
  )
}

function epistemicStatusText(status: string): string {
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
      return ''
  }
}

function renderObservationPrimitive(state: RenderState, prim: ParsedPrimitive): VNode {
  const obsId = prim.observation_id ?? ''
  if (prim.kind === 'redacted_obs' || prim.redacted || obsId === 'redacted' || obsId === '') {
    return renderRedactedObs()
  }
  let number = state.obsNumbers.get(obsId)
  if (number === undefined) {
    state.nextObsNumber += 1
    number = state.nextObsNumber
    state.obsNumbers.set(obsId, number)
  }
  const selection: WikiSelection = {
    kind: 'obs',
    observationId: obsId,
    phrase: prim.text,
    sourceStart: prim.jsStart,
    sourceEnd: prim.jsEnd,
  }
  return h(
    'sup',
    {
      class: 'wiki-obs-ref',
      'data-observation-id': obsId,
      title: prim.text || '原始依据',
    },
    [
      h(
        'button',
        {
          type: 'button',
          class: 'wiki-capsule wiki-capsule--obs',
          onClick: (event: Event) => {
            event.preventDefault()
            state.select(selection)
          },
        },
        `[${number}]`,
      ),
    ],
  )
}

function renderPrimitiveNode(state: RenderState, prim: ParsedPrimitive): VNode {
  switch (prim.kind) {
    case 'entity':
      return renderEntityPrimitive(state, prim)
    case 'opaque':
      return renderRedactedEntity()
    case 'rel':
      return renderRelationPrimitive(state, prim)
    case 'claim':
      return renderClaimPrimitive(state, prim)
    case 'redacted_claim':
      return renderRedactedClaim()
    case 'obs':
      return renderObservationPrimitive(state, prim)
    case 'redacted_obs':
      return renderRedactedObs()
  }
}

function renderTextWithPlaceholders(state: RenderState, text: string): Array<string | VNode> {
  const nodes: Array<string | VNode> = []
  let last = 0
  PLACEHOLDER_RE.lastIndex = 0
  let match = PLACEHOLDER_RE.exec(text)
  while (match) {
    if (match.index > last) {
      nodes.push(text.slice(last, match.index))
    }
    const idx = Number(match[1])
    const prim = state.placeholders[idx]
    if (prim) {
      nodes.push(renderPrimitiveNode(state, prim))
    }
    last = match.index + match[0].length
    match = PLACEHOLDER_RE.exec(text)
  }
  if (last < text.length) {
    nodes.push(text.slice(last))
  }
  if (nodes.length === 0) {
    nodes.push(text)
  }
  return nodes
}

interface TokenNode {
  token: Token
  children: TokenNode[]
}

function buildTokenTree(tokens: Token[]): TokenNode[] {
  const root: TokenNode[] = []
  const stack: TokenNode[][] = [root]
  for (const token of tokens) {
    const current = stack[stack.length - 1]
    if (token.nesting === 1) {
      const node: TokenNode = { token, children: [] }
      current.push(node)
      stack.push(node.children)
    } else if (token.nesting === -1) {
      if (stack.length > 1) {
        stack.pop()
      }
    } else {
      current.push({ token, children: [] })
    }
  }
  return root
}

function inlineChildrenToVNodes(nodes: TokenNode[], state: RenderState): Array<string | VNode> {
  const out: Array<string | VNode> = []
  for (const node of nodes) {
    const token = node.token
    switch (token.type) {
      case 'text': {
        out.push(...renderTextWithPlaceholders(state, token.content))
        break
      }
      case 'code_inline': {
        out.push(h('code', { class: 'wiki-inline-code' }, token.content))
        break
      }
      case 'softbreak':
      case 'hardbreak': {
        out.push(h('br'))
        break
      }
      case 'strong_open':
      case 'em_open':
      case 's_open': {
        const tag = token.type === 'strong_open' ? 'strong' : token.type === 'em_open' ? 'em' : 's'
        out.push(h(tag, inlineChildrenToVNodes(node.children, state)))
        break
      }
      case 'link_open': {
        const rawHref = token.attrGet('href')
        const href = typeof rawHref === 'string' ? rawHref : null
        const children = inlineChildrenToVNodes(node.children, state)
        if (isSafeLinkUrl(href)) {
          const external = href.startsWith('http://') || href.startsWith('https://')
          out.push(
            h(
              'a',
              {
                href,
                class: 'wiki-link',
                target: external ? '_blank' : undefined,
                rel: external ? 'noopener noreferrer' : undefined,
              },
              children,
            ),
          )
        } else {
          out.push(h('span', { class: 'wiki-link wiki-link--blocked' }, children))
        }
        break
      }
      case 'image': {
        out.push(h('span', { class: 'wiki-image-alt' }, token.content || '图片'))
        break
      }
      case 'html_inline': {
        out.push(token.content)
        break
      }
      default: {
        if (node.children.length > 0) {
          out.push(...inlineChildrenToVNodes(node.children, state))
        } else if (token.content) {
          out.push(...renderTextWithPlaceholders(state, token.content))
        }
      }
    }
  }
  return out
}

function blockNodeToVNode(
  node: TokenNode,
  state: RenderState,
  headingIdsByLine: Map<number, string>,
  lineMap: number[],
  fallbackCounters: Record<number, number>,
  reservedHeadingIds: Set<string>,
): VNode | string | null {
  const token = node.token
  const renderChildren = (): Array<VNode | string | null> =>
    node.children.map((child) =>
      blockNodeToVNode(
        child,
        state,
        headingIdsByLine,
        lineMap,
        fallbackCounters,
        reservedHeadingIds,
      ),
    )
  switch (token.type) {
    case 'inline':
      return h('span', inlineChildrenToVNodes(buildTokenTree(token.children ?? []), state))
    case 'paragraph_open':
      return h('p', renderChildren())
    case 'heading_open': {
      const tag = token.tag || 'h2'
      const level = Number(tag.slice(1)) || 1
      const normalizedLine = token.map?.[0]
      const originalLineStart =
        normalizedLine !== undefined ? lineMap[normalizedLine] : undefined
      let id =
        originalLineStart !== undefined ? headingIdsByLine.get(originalLineStart) : undefined
      let parserMismatch = false
      if (!id) {
        let candidate = ''
        do {
          fallbackCounters[level] = (fallbackCounters[level] ?? 0) + 1
          candidate = `wiki-local-${tag}-${fallbackCounters[level]}`
        } while (reservedHeadingIds.has(candidate))
        id = candidate
        reservedHeadingIds.add(id)
        parserMismatch = true
      } else if (id.startsWith('wiki-local-')) {
        parserMismatch = true
      }
      const attrs: Record<string, string> = { id }
      if (parserMismatch) {
        attrs['data-heading-mismatch'] = 'true'
      }
      return h(tag, attrs, renderChildren())
    }
    case 'bullet_list_open':
      return h('ul', renderChildren())
    case 'ordered_list_open':
      return h('ol', renderChildren())
    case 'list_item_open':
      return h('li', renderChildren())
    case 'blockquote_open':
      return h('blockquote', renderChildren())
    case 'hr':
      return h('hr', { class: 'wiki-prose__rule' })
    case 'fence':
    case 'code_block':
      return h('pre', { class: 'wiki-code' }, [h('code', token.content)])
    case 'table_open':
      return h('table', renderChildren())
    case 'thead_open':
      return h('thead', renderChildren())
    case 'tbody_open':
      return h('tbody', renderChildren())
    case 'tr_open':
      return h('tr', renderChildren())
    case 'th_open':
      return h('th', renderChildren())
    case 'td_open':
      return h('td', renderChildren())
    case 'html_block':
      return h('p', token.content)
    default: {
      if (node.children.length > 0) {
        const tag = token.tag && /^[a-z][a-z0-9]*$/i.test(token.tag) ? token.tag : 'div'
        return h(tag, renderChildren())
      }
      if (token.content) {
        return h('p', token.content)
      }
      return null
    }
  }
}

function replacePrimitivesWithPlaceholders(markdown: string): {
  source: string
  primitives: ParsedPrimitive[]
  lineMap: number[]
} {
  const primitives = scanMarkdownPrimitives(markdown, {
    lexical: true,
    includeServerMarkers: true,
  })
  const originalLineStarts = splitLines(markdown).map((line) => line.start)
  if (primitives.length === 0) {
    return { source: markdown, primitives, lineMap: originalLineStarts }
  }
  const lineStartAt = (pos: number): number => {
    let lo = 0
    let hi = originalLineStarts.length
    while (lo < hi) {
      const mid = (lo + hi) >> 1
      if (originalLineStarts[mid] <= pos) {
        lo = mid + 1
      } else {
        hi = mid
      }
    }
    return originalLineStarts[Math.max(lo - 1, 0)] ?? 0
  }
  let out = ''
  const lineMap: number[] = []
  const startsNewLine = (): boolean =>
    out.length === 0 || out.endsWith('\n') || out.endsWith('\r')
  const appendVerbatim = (text: string, originalStart: number): void => {
    if (text.length === 0) {
      return
    }
    if (startsNewLine()) {
      lineMap.push(lineStartAt(originalStart))
    }
    let i = 0
    while (i < text.length) {
      const ch = text[i]
      out += ch
      if (ch === '\r' || ch === '\n') {
        let nextOriginalPos = originalStart + i + 1
        if (ch === '\r' && i + 1 < text.length && text[i + 1] === '\n') {
          out += text[i + 1]
          i += 1
          nextOriginalPos = originalStart + i + 1
        }
        if (i + 1 < text.length) {
          lineMap.push(lineStartAt(nextOriginalPos))
        }
      }
      i += 1
    }
  }
  const appendPlaceholder = (prim: ParsedPrimitive, idx: number): void => {
    if (startsNewLine()) {
      lineMap.push(lineStartAt(prim.jsStart))
    }
    out += placeholderToken(idx)
  }
  let last = 0
  primitives.forEach((prim, idx) => {
    if (prim.jsStart < last) {
      return
    }
    let end = prim.jsEnd
    if (
      prim.kind === 'opaque' &&
      prim.serverMarker &&
      prim.text?.startsWith('[') &&
      markdown[end] === ']'
    ) {
      end += 1
    }
    appendVerbatim(markdown.slice(last, prim.jsStart), last)
    appendPlaceholder(prim, idx)
    last = end
  })
  appendVerbatim(markdown.slice(last), last)
  return { source: out, primitives, lineMap }
}

const markdownParser = new MarkdownIt({
  html: false,
  linkify: false,
  typographer: false,
  breaks: false,
  xhtmlOut: false,
})

export function resolveVerifiedTocHeadings(
  markdown: string,
  headings?: WikiHeading[],
): WikiHeading[] {
  const { source: placeholderSource, lineMap: replacementLineMap } =
    replacePrimitivesWithPlaceholders(markdown)
  const serverHeadings = extractServerHeadings(markdown, headings)
  const { source, lineMap } = normalizeMarkdownForHeadings(placeholderSource, replacementLineMap)
  const tokens = markdownParser.parse(source, {})
  const renderedHeadingLines = new Set<number>()
  for (const token of tokens) {
    if (token.type !== 'heading_open') {
      continue
    }
    const normalizedLine = token.map?.[0]
    if (normalizedLine === undefined) {
      continue
    }
    const originalLine = lineMap[normalizedLine]
    if (originalLine !== undefined) {
      renderedHeadingLines.add(originalLine)
    }
  }
  const seen = new Set<string>()
  const verified: WikiHeading[] = []
  for (const heading of serverHeadings) {
    if (!heading.matched || !renderedHeadingLines.has(heading.lineStart) || seen.has(heading.id)) {
      continue
    }
    seen.add(heading.id)
    verified.push({ level: heading.level, id: heading.id, text: heading.text })
  }
  return verified
}

export function renderWikiMarkdown(markdown: string, context: WikiRenderContext = {}): VNode {
  const {
    source: placeholderSource,
    primitives,
    lineMap: replacementLineMap,
  } = replacePrimitivesWithPlaceholders(markdown)
  const serverHeadings = extractServerHeadings(markdown, context.headings)
  const headingIdsByLine = new Map(serverHeadings.map((heading) => [heading.lineStart, heading.id]))
  const reservedHeadingIds = new Set(serverHeadings.map((heading) => heading.id))
  const { source, lineMap } = normalizeMarkdownForHeadings(placeholderSource, replacementLineMap)
  const tokens = markdownParser.parse(source, {})
  const tree = buildTokenTree(tokens)
  const state: RenderState = {
    context,
    placeholders: primitives,
    obsNumbers: new Map(),
    nextObsNumber: 0,
    select: (selection) => {
      context.onSelect?.(selection)
    },
  }
  const fallbackCounters: Record<number, number> = {}
  const children = tree
    .map((node) =>
      blockNodeToVNode(
        node,
        state,
        headingIdsByLine,
        lineMap,
        fallbackCounters,
        reservedHeadingIds,
      ),
    )
    .filter((node): node is VNode | string => node !== null)
  return h('div', { class: 'wiki-prose' }, children)
}

export function validateExternalUrl(raw: string | null | undefined): string | null {
  if (!isSafeExternalHttpUrl(raw)) {
    return null
  }
  return raw.trim()
}
