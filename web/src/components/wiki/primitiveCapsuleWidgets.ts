import {
  type EditorState,
  type Extension,
  Prec,
  type Range,
  RangeSet,
  StateEffect,
  StateField,
  type Transaction,
} from '@codemirror/state'
import {
  Decoration,
  type DecorationSet,
  EditorView,
  keymap,
  WidgetType,
} from '@codemirror/view'
import {
  analyzeMarkdownLayout,
  backtickRunLength,
  findMatchingBacktickRun,
  skipMarkdownEscape,
  type CodeRegion,
} from './markdownLivePreview'

export type EryaPrimitiveKind =
  | 'entity'
  | 'rel'
  | 'claim'
  | 'obs'
  | 'type_meta'
  | 'prop'
  | 'process_meta'
  | 'process_bind'
  | 'role'
  | 'state'
  | 'transition'
  | 'spawn'

export type RedactedPrimitiveKind = 'opaque' | 'redacted_obs' | 'redacted_claim'

/**
 * Reserved 12th primitive kind for Slice 076 (`[[spawn:...]]`).
 * Custom renderers can be registered via `PrimitiveCapsuleRegistry`.
 */
export type ReservedPrimitiveKind = 'spawn'

export type CapsulePrimitiveKind =
  | EryaPrimitiveKind
  | RedactedPrimitiveKind
  | ReservedPrimitiveKind
  | (string & {})

export interface ScannedPrimitive {
  kind: CapsulePrimitiveKind
  id: string
  stableId?: string
  raw: string
  from: number
  to: number
  label: string
  redacted: boolean
  negative?: boolean
  predicate?: string
  direction?: '->' | '<-'
  targetId?: string
  version?: string
  stateMode?: 'initial' | 'terminal'
  fromState?: string
  toState?: string
  eventTypeId?: string
  matchRoles?: string[]
  keyRoles?: string[]
  guard?: string
  initState?: string
  meta?: Record<string, string>
}

export interface MalformedPrimitive {
  from: number
  to: number
  raw: string
  code: 'INVALID_WIKI_SYNTAX'
  message: string
}

export interface PrimitiveScanResult {
  primitives: ScannedPrimitive[]
  malformed: MalformedPrimitive[]
  codeRegions: CodeRegion[]
}

export interface CapsuleFocusPayload {
  kind: CapsulePrimitiveKind
  id: string
  span_utf16: [number, number]
  redacted: boolean
  label: string
}

export interface CustomPrimitiveDescriptor {
  kind: string
  parse: (
    body: string,
    raw: string,
    from: number,
    to: number,
  ) => { ok: true; primitive: ScannedPrimitive } | { ok: false; message: string }
  renderContent: (primitive: ScannedPrimitive, container: HTMLElement) => void
}

export type PrimitiveCapsuleRegistry = Record<string, CustomPrimitiveDescriptor>

export interface PrimitiveCapsulesOptions {
  onCapsuleFocus?: (payload: CapsuleFocusPayload) => void
  registry?: PrimitiveCapsuleRegistry
}

const REDACTED_TOKEN = '[REDACTED]'
const REDACTED_OBS_ID = 'redacted'
const MAX_UINT64 = 18446744073709551615n

const BUILTIN_KINDS = new Set<string>([
  'entity',
  'rel',
  'claim',
  'obs',
  'type_meta',
  'prop',
  'process_meta',
  'process_bind',
  'role',
  'state',
  'transition',
  'spawn',
  'opaque',
  'redacted_obs',
  'redacted_claim',
])

function getCustomDescriptor(
  registry: PrimitiveCapsuleRegistry | undefined,
  kind: string,
): CustomPrimitiveDescriptor | undefined {
  if (!registry || !Object.prototype.hasOwnProperty.call(registry, kind)) {
    return undefined
  }
  const desc = registry[kind]
  if (!desc || typeof desc.parse !== 'function' || typeof desc.renderContent !== 'function') {
    return undefined
  }
  return desc
}

function isAsciiIdChar(ch: string): boolean {
  const code = ch.charCodeAt(0)
  return (
    (code >= 65 && code <= 90) ||
    (code >= 97 && code <= 122) ||
    (code >= 48 && code <= 57) ||
    ch === '.' ||
    ch === '_' ||
    ch === ':' ||
    ch === '/' ||
    ch === '-'
  )
}

function validAsciiId(s: string): boolean {
  if (!s) {
    return false
  }
  for (let i = 0; i < s.length; i += 1) {
    if (!isAsciiIdChar(s[i])) {
      return false
    }
  }
  return true
}

function validEntityId(s: string): boolean {
  if (s === REDACTED_TOKEN) {
    return true
  }
  return validAsciiId(s) && s.includes(':')
}

function validStage7Id(s: string): boolean {
  if (!s) {
    return false
  }
  if (s === REDACTED_TOKEN) {
    return true
  }
  return /^[\p{L}\p{N}\p{M}._:/-]+$/u.test(s)
}

function validStage7RefId(s: string): boolean {
  if (s === REDACTED_TOKEN) {
    return true
  }
  if (!validStage7Id(s)) {
    return false
  }
  const colon = s.indexOf(':')
  return colon > 0 && colon < s.length - 1
}

function findUnescapedPipe(s: string): number {
  for (let i = 0; i < s.length; i += 1) {
    if (s[i] === '\\') {
      i += 1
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
  for (let i = 0; i < s.length; i += 1) {
    if (s[i] === '\\') {
      i += 1
      continue
    }
    if (depth > 0) {
      if (inQuote) {
        if (s[i] === '"') {
          inQuote = false
        }
        continue
      }
      if (s[i] === '"') {
        inQuote = true
      } else if (s[i] === '(') {
        depth += 1
      } else if (s[i] === ')') {
        depth -= 1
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

function findMatchingParen(s: string): number {
  let depth = 0
  let inQuote = false
  for (let i = 0; i < s.length; i += 1) {
    const ch = s[i]
    if (ch === '\\') {
      i += 1
      continue
    }
    if (ch === '"') {
      inQuote = !inQuote
      continue
    }
    if (inQuote) {
      continue
    }
    if (ch === '(') {
      depth += 1
    } else if (ch === ')') {
      depth -= 1
      if (depth === 0) {
        return i
      }
    }
  }
  return -1
}

function unescapeLabel(s: string): string {
  let out = ''
  for (let i = 0; i < s.length; i += 1) {
    if (s[i] === '\\' && i + 1 < s.length) {
      const next = s[i + 1]
      if (next === '|' || next === ']' || next === '\\') {
        out += next
        i += 1
        continue
      }
    }
    out += s[i]
  }
  return out
}

function scanToClosingBrackets(
  text: string,
  bodyStart: number,
  limit: number,
  isClaim: boolean,
): { bodyEnd: number; fullEnd: number } | null {
  let inQuote = false
  let inArgs = false
  let seenPipe = false
  let depth = 0
  let labelBracketDepth = 0

  for (let j = bodyStart; j < limit; j += 1) {
    const ch = text[j]
    if (ch === '\n' || ch === '\r') {
      return null
    }
    if (ch === '\\') {
      if (j + 1 < limit) {
        j += 1
      }
      continue
    }
    if (isClaim && !seenPipe) {
      if (!inArgs) {
        if (ch === '(') {
          inArgs = true
          depth = 1
          continue
        }
        if (ch === '|') {
          seenPipe = true
          continue
        }
      } else if (inQuote) {
        if (ch === '"') {
          inQuote = false
        }
        continue
      } else {
        if (ch === '"') {
          inQuote = true
          continue
        }
        if (ch === '(') {
          depth += 1
          continue
        }
        if (ch === ')') {
          depth -= 1
          if (depth === 0) {
            inArgs = false
          }
          continue
        }
        continue
      }
    } else if (!seenPipe && ch === '|') {
      seenPipe = true
      continue
    }

    if (seenPipe) {
      if (ch === '[') {
        labelBracketDepth += 1
        continue
      }
      if (ch === ']') {
        if (labelBracketDepth > 0 && j + 2 < limit && text[j + 1] === ']' && text[j + 2] === ']') {
          labelBracketDepth -= 1
          continue
        }
        if (labelBracketDepth > 0 && !(j + 1 < limit && text[j + 1] === ']')) {
          labelBracketDepth -= 1
          continue
        }
      }
    }

    if (!inQuote && ch === ']' && j + 1 < limit && text[j + 1] === ']') {
      return { bodyEnd: j, fullEnd: j + 2 }
    }
  }
  return null
}

function parsePrimitiveHead(
  text: string,
  start: number,
  limit: number,
  registry?: PrimitiveCapsuleRegistry,
): { kind: string; negative: boolean; bodyStart: number } | null {
  let pos = start
  let negative = false
  if (pos < limit && text[pos] === '!') {
    negative = true
    pos += 1
  }
  let end = pos
  while (end < limit) {
    const ch = text[end]
    if (ch === ':' || ch === '|' || ch === ']' || ch === '\n' || ch === '\r') {
      break
    }
    end += 1
  }
  const kind = text.slice(pos, end)
  if (!kind) {
    return null
  }
  if (negative && kind !== 'rel' && kind !== 'claim') {
    return null
  }
  if (kind === 'redacted_obs' && !negative) {
    if (end < limit && (text[end] === '|' || text[end] === ']')) {
      return { kind, negative: false, bodyStart: end }
    }
    if (end < limit && text[end] === ':') {
      return { kind, negative: false, bodyStart: end + 1 }
    }
    return null
  }
  if (end >= limit || text[end] !== ':') {
    return null
  }
  if (!BUILTIN_KINDS.has(kind) && !getCustomDescriptor(registry, kind)) {
    return null
  }
  return { kind, negative, bodyStart: end + 1 }
}

function containsRedactedToken(...values: Array<string | undefined>): boolean {
  return values.some((v) => v === REDACTED_TOKEN)
}

function isOpaqueEntityId(id: string): boolean {
  return id.startsWith('opaque:') && id.length > 'opaque:'.length
}

function isRedactedObsId(id: string): boolean {
  return id === REDACTED_OBS_ID || id === REDACTED_TOKEN
}

function splitBindingValue(rest: string): [string, string] {
  const cut = rest.search(/[#@]/)
  if (cut < 0) {
    return [rest, '']
  }
  return [rest.slice(0, cut), rest.slice(cut)]
}

function parseRelationBindings(
  bindings: string,
): { ok: true; claimId: string; linkId: string; obsId: string } | { ok: false; message: string } {
  let claimId = ''
  let linkId = ''
  let obsId = ''
  let lastRank = -1
  let rest = bindings

  while (rest.length > 0) {
    let prefix = ''
    let rank = 0
    if (rest.startsWith('#clm:')) {
      prefix = '#clm:'
      rank = 0
    } else if (rest.startsWith('#lnk:')) {
      prefix = '#lnk:'
      rank = 1
    } else if (rest.startsWith('@obs:')) {
      prefix = '@obs:'
      rank = 2
    } else {
      return { ok: false, message: 'invalid relation binding' }
    }
    if (rank < lastRank) {
      return { ok: false, message: 'relation bindings must appear in #clm, #lnk, @obs order' }
    }
    const [value, tail] = splitBindingValue(rest.slice(prefix.length))
    if (!validAsciiId(value)) {
      return { ok: false, message: 'invalid relation binding ID' }
    }
    if (prefix === '#clm:') {
      if (claimId !== '') {
        return { ok: false, message: 'duplicate claim binding' }
      }
      claimId = value
    } else if (prefix === '#lnk:') {
      if (linkId !== '') {
        return { ok: false, message: 'duplicate link binding' }
      }
      linkId = value
    } else {
      if (obsId !== '') {
        return { ok: false, message: 'duplicate observation binding' }
      }
      obsId = value
    }
    lastRank = rank
    rest = tail
  }

  return { ok: true, claimId, linkId, obsId }
}

interface ParsedClaimArg {
  kind: 'SELF' | 'ENTITY' | 'SCALAR'
  value: string
}

function splitClaimArgs(raw: string): string[] {
  const parts: string[] = []
  let start = 0
  let inQuote = false
  for (let i = 0; i < raw.length; i += 1) {
    if (raw[i] === '\\') {
      i += 1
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
  for (let i = 0; i < inner.length; i += 1) {
    const ch = inner[i]
    if (ch === '\\') {
      if (i + 1 >= inner.length) {
        return null
      }
      const next = inner[i + 1]
      if (next === '"' || next === '\\') {
        out += next
      } else {
        out += `\\${next}`
      }
      i += 1
      continue
    }
    if (ch === '"') {
      return null
    }
    out += ch
  }
  return out
}

function parseClaimArgs(
  raw: string,
): { ok: true; args: ParsedClaimArg[] } | { ok: false; message: string } {
  if (raw.trim() === '') {
    return { ok: true, args: [] }
  }
  const parts = splitClaimArgs(raw)
  const args: ParsedClaimArg[] = []
  for (const part of parts) {
    const token = part.trim()
    if (token === '') {
      return { ok: false, message: 'empty claim argument' }
    }
    if (token[0] === '"') {
      const value = parseQuotedScalar(token)
      if (value === null) {
        return { ok: false, message: 'invalid quoted claim scalar' }
      }
      args.push({ kind: 'SCALAR', value })
    } else if (token === 'self') {
      args.push({ kind: 'SELF', value: 'self' })
    } else if (validEntityId(token)) {
      args.push({ kind: 'ENTITY', value: token })
    } else {
      return { ok: false, message: 'unquoted claim argument must be a valid entity ID' }
    }
  }
  return { ok: true, args }
}

function parseClaimBindings(
  bindings: string,
): { ok: true; claimId: string; obsId: string } | { ok: false; message: string } {
  let claimId = ''
  let obsId = ''
  let lastRank = -1
  let rest = bindings

  while (rest.length > 0) {
    if (rest.startsWith('#clm:')) {
      if (lastRank > 0) {
        return { ok: false, message: 'claim bindings must appear in #clm, @obs order' }
      }
      const [value, tail] = splitBindingValue(rest.slice('#clm:'.length))
      if (!validAsciiId(value) || claimId !== '') {
        return { ok: false, message: 'invalid claim binding' }
      }
      claimId = value
      lastRank = 0
      rest = tail
      continue
    }
    if (rest.startsWith('@obs:')) {
      const [value, tail] = splitBindingValue(rest.slice('@obs:'.length))
      if (!validAsciiId(value) || obsId !== '') {
        return { ok: false, message: 'invalid observation binding' }
      }
      obsId = value
      lastRank = 1
      rest = tail
      continue
    }
    return { ok: false, message: 'invalid claim binding' }
  }

  return { ok: true, claimId, obsId }
}

function parsePositiveUint64Decimal(raw: string): string | null {
  if (!/^\d+$/.test(raw)) {
    return null
  }
  try {
    const value = BigInt(raw)
    if (value <= 0n || value > MAX_UINT64) {
      return null
    }
    return value.toString(10)
  } catch {
    return null
  }
}

function parseSinglePrimitive(
  kind: string,
  negative: boolean,
  body: string,
  raw: string,
  from: number,
  to: number,
  registry?: PrimitiveCapsuleRegistry,
): { ok: true; primitive: ScannedPrimitive } | { ok: false; message: string } {
  const custom = getCustomDescriptor(registry, kind)
  if (custom) {
    return custom.parse(body, raw, from, to)
  }

  switch (kind) {
    case 'opaque': {
      const pipe = findUnescapedPipe(body)
      const idPart = pipe >= 0 ? body.slice(0, pipe) : body
      if (!validAsciiId(idPart)) {
        return { ok: false, message: 'invalid opaque link ID' }
      }
      return {
        ok: true,
        primitive: {
          kind: 'opaque',
          id: idPart,
          raw,
          from,
          to,
          label: REDACTED_TOKEN,
          redacted: true,
        },
      }
    }
    case 'redacted_obs': {
      return {
        ok: true,
        primitive: {
          kind: 'redacted_obs',
          id: 'redacted_obs',
          raw,
          from,
          to,
          label: REDACTED_TOKEN,
          redacted: true,
        },
      }
    }
    case 'redacted_claim': {
      const pipe = findUnescapedPipe(body)
      const idPart = pipe >= 0 ? body.slice(0, pipe) : body
      if (!validAsciiId(idPart)) {
        return { ok: false, message: 'invalid redacted claim ID' }
      }
      return {
        ok: true,
        primitive: {
          kind: 'redacted_claim',
          id: idPart,
          raw,
          from,
          to,
          label: REDACTED_TOKEN,
          redacted: true,
        },
      }
    }
    case 'entity': {
      const pipe = findUnescapedPipe(body)
      const idPart = pipe >= 0 ? body.slice(0, pipe) : body
      const label = pipe >= 0 ? unescapeLabel(body.slice(pipe + 1)) : ''
      if (!validEntityId(idPart)) {
        return { ok: false, message: 'invalid entity ID' }
      }
      const redacted = containsRedactedToken(idPart, label) || isOpaqueEntityId(idPart)
      return {
        ok: true,
        primitive: {
          kind: 'entity',
          id: redacted ? REDACTED_TOKEN : idPart,
          targetId: redacted ? REDACTED_TOKEN : idPart,
          raw,
          from,
          to,
          label: redacted ? REDACTED_TOKEN : label || idPart,
          redacted,
        },
      }
    }
    case 'obs': {
      const pipe = findUnescapedPipe(body)
      const idPart = pipe >= 0 ? body.slice(0, pipe) : body
      const label = pipe >= 0 ? unescapeLabel(body.slice(pipe + 1)) : ''
      if (idPart !== REDACTED_TOKEN && !validAsciiId(idPart)) {
        return { ok: false, message: 'invalid observation ID' }
      }
      const redacted = containsRedactedToken(idPart, label) || isRedactedObsId(idPart)
      return {
        ok: true,
        primitive: {
          kind: 'obs',
          id: redacted ? REDACTED_TOKEN : idPart,
          raw,
          from,
          to,
          label: redacted ? REDACTED_TOKEN : label || idPart,
          redacted,
        },
      }
    }
    case 'rel': {
      const pipe = findUnescapedPipe(body)
      const head = pipe >= 0 ? body.slice(0, pipe) : body
      const label = pipe >= 0 ? unescapeLabel(body.slice(pipe + 1)) : ''
      const outIdx = head.indexOf('->')
      const inIdx = head.indexOf('<-')
      const dirIdx =
        outIdx >= 0 && (inIdx < 0 || outIdx < inIdx) ? outIdx : inIdx >= 0 ? inIdx : -1
      if (dirIdx <= 0) {
        return { ok: false, message: 'invalid relation syntax' }
      }
      const pred = head.slice(0, dirIdx)
      const direction = head.slice(dirIdx, dirIdx + 2) as '->' | '<-'
      const rest = head.slice(dirIdx + 2)
      const bindCut = rest.search(/[#@]/)
      const targetId = bindCut >= 0 ? rest.slice(0, bindCut) : rest
      const bindingsRaw = bindCut >= 0 ? rest.slice(bindCut) : ''
      if (!validAsciiId(pred) || !validEntityId(targetId)) {
        return { ok: false, message: 'invalid relation predicate or target entity ID' }
      }
      const bindings = parseRelationBindings(bindingsRaw)
      if (!bindings.ok) {
        return bindings
      }
      const redacted =
        containsRedactedToken(targetId, label) ||
        isOpaqueEntityId(targetId) ||
        isRedactedObsId(bindings.obsId)
      return {
        ok: true,
        primitive: {
          kind: 'rel',
          id: redacted ? REDACTED_TOKEN : `${pred}${direction}${targetId}`,
          predicate: pred,
          direction,
          targetId: redacted ? REDACTED_TOKEN : targetId,
          negative,
          raw,
          from,
          to,
          label: redacted ? REDACTED_TOKEN : label || `${pred} ${direction} ${targetId}`,
          redacted,
        },
      }
    }
    case 'claim': {
      const pipe = findClaimPipe(body)
      const head = pipe >= 0 ? body.slice(0, pipe) : body
      const label = pipe >= 0 ? unescapeLabel(body.slice(pipe + 1)) : ''
      const cut = head.search(/[(#@]/)
      const pred = cut >= 0 ? head.slice(0, cut) : head
      let rest = cut >= 0 ? head.slice(cut) : ''
      if (!validAsciiId(pred)) {
        return { ok: false, message: 'invalid claim predicate' }
      }
      let parsedArgs: ParsedClaimArg[] = []
      if (rest.startsWith('(')) {
        const closeIdx = findMatchingParen(rest)
        if (closeIdx < 0) {
          return { ok: false, message: 'unclosed claim argument list' }
        }
        const argsRes = parseClaimArgs(rest.slice(1, closeIdx))
        if (!argsRes.ok) {
          return argsRes
        }
        parsedArgs = argsRes.args
        rest = rest.slice(closeIdx + 1)
      }
      const bindings = parseClaimBindings(rest)
      if (!bindings.ok) {
        return bindings
      }
      const hasRedactedEntityArg = parsedArgs.some(
        (arg) =>
          arg.kind === 'ENTITY' &&
          (arg.value === REDACTED_TOKEN || isOpaqueEntityId(arg.value)),
      )
      const redacted =
        containsRedactedToken(label) ||
        hasRedactedEntityArg ||
        isRedactedObsId(bindings.obsId)
      return {
        ok: true,
        primitive: {
          kind: 'claim',
          id: redacted ? REDACTED_TOKEN : pred,
          predicate: pred,
          negative,
          raw,
          from,
          to,
          label: redacted ? REDACTED_TOKEN : label || pred,
          redacted,
        },
      }
    }
    case 'type_meta':
    case 'process_meta': {
      const pipe = findUnescapedPipe(body)
      const targetId = pipe >= 0 ? body.slice(0, pipe) : body
      const label = pipe >= 0 ? unescapeLabel(body.slice(pipe + 1)) : ''
      if (!validStage7RefId(targetId)) {
        return { ok: false, message: `invalid ${kind} target` }
      }
      const redacted = containsRedactedToken(targetId, label) || isOpaqueEntityId(targetId)
      return {
        ok: true,
        primitive: {
          kind,
          id: redacted ? REDACTED_TOKEN : targetId,
          targetId: redacted ? REDACTED_TOKEN : targetId,
          raw,
          from,
          to,
          label: redacted ? REDACTED_TOKEN : label || targetId,
          redacted,
        },
      }
    }
    case 'prop': {
      const pipe = findUnescapedPipe(body)
      const head = pipe >= 0 ? body.slice(0, pipe) : body
      const label = pipe >= 0 ? unescapeLabel(body.slice(pipe + 1)) : ''
      const arrow = head.indexOf('->')
      if (arrow <= 0 || arrow + 2 >= head.length) {
        return { ok: false, message: 'invalid property declaration' }
      }
      const name = head.slice(0, arrow)
      const targetId = head.slice(arrow + 2)
      if (!validStage7Id(name) || !validStage7RefId(targetId)) {
        return { ok: false, message: 'invalid property name or target type' }
      }
      const redacted = containsRedactedToken(targetId, label) || isOpaqueEntityId(targetId)
      return {
        ok: true,
        primitive: {
          kind: 'prop',
          id: redacted ? REDACTED_TOKEN : name,
          predicate: name,
          targetId: redacted ? REDACTED_TOKEN : targetId,
          raw,
          from,
          to,
          label: redacted ? REDACTED_TOKEN : label || `${name} → ${targetId}`,
          redacted,
        },
      }
    }
    case 'process_bind': {
      const pipe = findUnescapedPipe(body)
      const head = pipe >= 0 ? body.slice(0, pipe) : body
      const label = pipe >= 0 ? unescapeLabel(body.slice(pipe + 1)) : ''
      const at = head.indexOf('@')
      if (at <= 0 || at + 1 >= head.length) {
        return { ok: false, message: 'invalid process binding syntax' }
      }
      const targetId = head.slice(0, at)
      const versionRaw = head.slice(at + 1)
      const canonicalVersion = parsePositiveUint64Decimal(versionRaw)
      if (!validStage7RefId(targetId) || canonicalVersion === null) {
        return { ok: false, message: 'invalid process binding target or version' }
      }
      const redacted = containsRedactedToken(targetId, label) || isOpaqueEntityId(targetId)
      return {
        ok: true,
        primitive: {
          kind: 'process_bind',
          id: redacted ? REDACTED_TOKEN : `${targetId}@${canonicalVersion}`,
          targetId: redacted ? REDACTED_TOKEN : targetId,
          version: canonicalVersion,
          raw,
          from,
          to,
          label: redacted ? REDACTED_TOKEN : label || targetId,
          redacted,
        },
      }
    }
    case 'role': {
      const pipe = findUnescapedPipe(body)
      if (pipe < 0) {
        return { ok: false, message: 'role declaration requires a label separator' }
      }
      const head = body.slice(0, pipe)
      const label = unescapeLabel(body.slice(pipe + 1))
      const arrow = head.indexOf('->')
      if (arrow <= 0 || arrow + 2 >= head.length) {
        return { ok: false, message: 'invalid role declaration' }
      }
      const name = head.slice(0, arrow)
      const targetId = head.slice(arrow + 2)
      if (!validStage7Id(name) || !validStage7RefId(targetId)) {
        return { ok: false, message: 'invalid role name or type' }
      }
      const redacted = containsRedactedToken(targetId, label) || isOpaqueEntityId(targetId)
      return {
        ok: true,
        primitive: {
          kind: 'role',
          id: redacted ? REDACTED_TOKEN : name,
          predicate: name,
          targetId: redacted ? REDACTED_TOKEN : targetId,
          raw,
          from,
          to,
          label: redacted ? REDACTED_TOKEN : label || name,
          redacted,
        },
      }
    }
    case 'state': {
      const pipe = findUnescapedPipe(body)
      if (pipe < 0) {
        return { ok: false, message: 'state declaration requires a label separator' }
      }
      const head = body.slice(0, pipe)
      const label = unescapeLabel(body.slice(pipe + 1))
      let stateId = head
      let stateMode: 'initial' | 'terminal' | undefined
      const star = head.indexOf('*')
      if (star >= 0) {
        stateId = head.slice(0, star)
        const modeRaw = head.slice(star + 1)
        if (modeRaw !== 'initial' && modeRaw !== 'terminal') {
          return { ok: false, message: 'unknown state marker' }
        }
        stateMode = modeRaw
      }
      if (!validStage7Id(stateId)) {
        return { ok: false, message: 'invalid state identifier' }
      }
      const redacted = containsRedactedToken(stateId, label)
      return {
        ok: true,
        primitive: {
          kind: 'state',
          id: redacted ? REDACTED_TOKEN : stateId,
          stableId: stateId === REDACTED_TOKEN ? REDACTED_TOKEN : stateId,
          stateMode,
          raw,
          from,
          to,
          label: redacted ? REDACTED_TOKEN : label || stateId,
          redacted,
        },
      }
    }
    case 'transition': {
      const pipe = findUnescapedPipe(body)
      if (pipe < 0) {
        return { ok: false, message: 'transition declaration requires a label separator' }
      }
      const head = body.slice(0, pipe)
      const label = unescapeLabel(body.slice(pipe + 1))
      const open = head.indexOf('(')
      if (open <= 0) {
        return { ok: false, message: 'transition is missing its state pair' }
      }
      const transId = head.slice(0, open)
      if (!validStage7Id(transId)) {
        return { ok: false, message: 'invalid transition identifier' }
      }
      let rest = head.slice(open)
      const closeIdx = findMatchingParen(rest)
      if (closeIdx < 0) {
        return { ok: false, message: 'unclosed transition state pair' }
      }
      const pair = rest.slice(1, closeIdx)
      const arrow = pair.indexOf('->')
      if (arrow <= 0 || arrow + 2 >= pair.length) {
        return { ok: false, message: 'invalid transition state pair' }
      }
      const fromState = pair.slice(0, arrow)
      const toState = pair.slice(arrow + 2)
      if (!validStage7Id(fromState) || !validStage7Id(toState)) {
        return { ok: false, message: 'invalid transition state names' }
      }
      rest = rest.slice(closeIdx + 1)
      if (!rest.startsWith('@on:')) {
        return { ok: false, message: 'transition requires @on:<event_type_id>' }
      }
      rest = rest.slice('@on:'.length)
      const hashIdx = rest.indexOf('#')
      const eventTypeId = hashIdx >= 0 ? rest.slice(0, hashIdx) : rest
      const markers = hashIdx >= 0 ? rest.slice(hashIdx) : ''
      if (!validStage7RefId(eventTypeId)) {
        return { ok: false, message: 'invalid transition event type' }
      }
      let matchRoles: string[] | undefined
      let guard: string | undefined
      let seenMatch = false
      let seenGuard = false
      let mRest = markers
      while (mRest.length > 0) {
        if (mRest.startsWith('#match:')) {
          if (seenMatch || seenGuard) {
            return { ok: false, message: 'invalid transition marker order' }
          }
          seenMatch = true
          const after = mRest.slice('#match:'.length)
          const nextHash = after.indexOf('#')
          const rawRoles = nextHash >= 0 ? after.slice(0, nextHash) : after
          mRest = nextHash >= 0 ? after.slice(nextHash) : ''
          if (!rawRoles) {
            return { ok: false, message: 'empty #match roles' }
          }
          const parts = rawRoles.split(',')
          const seen = new Set<string>()
          for (const part of parts) {
            if (!validStage7Id(part) || seen.has(part)) {
              return { ok: false, message: 'invalid or duplicate #match role' }
            }
            seen.add(part)
          }
          matchRoles = parts
        } else if (mRest.startsWith('#guard:')) {
          if (seenGuard) {
            return { ok: false, message: 'duplicate #guard marker' }
          }
          seenGuard = true
          const gRaw = mRest.slice('#guard:'.length)
          if (!gRaw || gRaw.includes('#') || !validStage7Id(gRaw)) {
            return { ok: false, message: 'invalid #guard predicate' }
          }
          guard = gRaw
          mRest = ''
        } else {
          return { ok: false, message: 'unknown transition marker' }
        }
      }
      const redacted =
        containsRedactedToken(eventTypeId, guard, label) || isOpaqueEntityId(eventTypeId)
      return {
        ok: true,
        primitive: {
          kind: 'transition',
          id: redacted ? REDACTED_TOKEN : transId,
          stableId: transId === REDACTED_TOKEN ? REDACTED_TOKEN : transId,
          fromState,
          toState,
          eventTypeId: redacted ? REDACTED_TOKEN : eventTypeId,
          matchRoles,
          guard: guard === REDACTED_TOKEN ? REDACTED_TOKEN : guard,
          raw,
          from,
          to,
          label: redacted ? REDACTED_TOKEN : label || transId,
          redacted,
        },
      }
    }
    case 'spawn': {
      const pipe = findUnescapedPipe(body)
      if (pipe < 0) {
        return { ok: false, message: 'spawn declaration requires a label separator' }
      }
      const head = body.slice(0, pipe)
      const label = unescapeLabel(body.slice(pipe + 1))
      const onIdx = head.indexOf('@on:')
      if (onIdx <= 0) {
        return { ok: false, message: 'spawn requires <rule_id>@on:<event_type_id>' }
      }
      const ruleId = head.slice(0, onIdx)
      if (!validStage7Id(ruleId)) {
        return { ok: false, message: 'invalid spawn rule identifier' }
      }
      const afterOn = head.slice(onIdx + '@on:'.length)
      const hashIdx = afterOn.indexOf('#')
      if (hashIdx <= 0) {
        return { ok: false, message: 'spawn requires #key:<role1,role2>' }
      }
      const eventTypeId = afterOn.slice(0, hashIdx)
      if (!validStage7RefId(eventTypeId)) {
        return { ok: false, message: 'invalid spawn event type' }
      }
      let mRest = afterOn.slice(hashIdx)
      let keyRoles: string[] | undefined
      let guard: string | undefined
      let initState: string | undefined
      let seenKey = false
      let seenGuard = false
      let seenInit = false

      while (mRest.length > 0) {
        if (mRest.startsWith('#key:')) {
          if (seenKey || seenGuard || seenInit) {
            return { ok: false, message: 'invalid spawn marker order or duplicate #key' }
          }
          seenKey = true
          const after = mRest.slice('#key:'.length)
          const nextHash = after.indexOf('#')
          const rawRoles = nextHash >= 0 ? after.slice(0, nextHash) : after
          mRest = nextHash >= 0 ? after.slice(nextHash) : ''
          if (!rawRoles) {
            return { ok: false, message: 'empty #key roles' }
          }
          const parts = rawRoles.split(',')
          const seen = new Set<string>()
          for (const part of parts) {
            if (!validStage7Id(part) || seen.has(part)) {
              return { ok: false, message: 'invalid or duplicate #key role' }
            }
            seen.add(part)
          }
          keyRoles = parts
        } else if (mRest.startsWith('#guard:')) {
          if (!seenKey || seenGuard || seenInit) {
            return { ok: false, message: 'invalid spawn #guard position or duplicate' }
          }
          seenGuard = true
          const after = mRest.slice('#guard:'.length)
          const nextHash = after.indexOf('#')
          const gRaw = nextHash >= 0 ? after.slice(0, nextHash) : after
          mRest = nextHash >= 0 ? after.slice(nextHash) : ''
          if (!gRaw || !validStage7Id(gRaw)) {
            return { ok: false, message: 'invalid spawn #guard predicate' }
          }
          guard = gRaw
        } else if (mRest.startsWith('#init:')) {
          if (!seenKey || seenInit) {
            return { ok: false, message: 'invalid spawn #init position or duplicate' }
          }
          seenInit = true
          const after = mRest.slice('#init:'.length)
          if (!after || after.includes('#') || !validStage7Id(after)) {
            return { ok: false, message: 'invalid spawn #init state identifier' }
          }
          initState = after
          mRest = ''
        } else {
          return { ok: false, message: 'unknown spawn marker' }
        }
      }

      if (!keyRoles || keyRoles.length === 0) {
        return { ok: false, message: 'spawn requires non-empty #key roles' }
      }
      const redacted =
        containsRedactedToken(ruleId, eventTypeId, guard, initState, label, ...keyRoles) ||
        isOpaqueEntityId(eventTypeId)
      return {
        ok: true,
        primitive: {
          kind: 'spawn',
          id: redacted ? REDACTED_TOKEN : ruleId,
          eventTypeId: redacted ? REDACTED_TOKEN : eventTypeId,
          keyRoles: redacted ? [REDACTED_TOKEN] : keyRoles,
          guard: guard === REDACTED_TOKEN ? REDACTED_TOKEN : guard,
          initState: initState === REDACTED_TOKEN ? REDACTED_TOKEN : initState,
          raw,
          from,
          to,
          label: redacted ? REDACTED_TOKEN : label || ruleId,
          redacted,
        },
      }
    }
    default:
      return { ok: false, message: 'unknown wiki primitive kind' }
  }
}

/**
 * Scans Markdown text in source order within each CommonMark inline block
 * (matching `internal/collab/grammar.go`), returning valid Erya primitives,
 * malformed/unclosed spans, and the exact fenced + inline code regions.
 * All returned `from`/`to` offsets are exact UTF-16 code unit indices matching CM6 `EditorState.doc`.
 */
export function scanPrimitivesInMarkdown(
  markdown: string,
  registry?: PrimitiveCapsuleRegistry,
): PrimitiveScanResult {
  const layout = analyzeMarkdownLayout(markdown)
  const codeRegions: CodeRegion[] = [...layout.fences]
  const primitives: ScannedPrimitive[] = []
  const malformed: MalformedPrimitive[] = []

  for (const block of layout.blocks) {
    let i = block.start
    while (i < block.end) {
      if (markdown[i] === '\\') {
        i = skipMarkdownEscape(markdown, i, block.end)
        continue
      }
      if (markdown[i] === '`') {
        const run = backtickRunLength(markdown, i, block.end)
        const closeStart = findMatchingBacktickRun(markdown, i + run, block.end, run)
        if (closeStart >= 0) {
          codeRegions.push({
            from: i,
            to: closeStart + run,
            kind: 'inline',
          })
          i = closeStart + run
          continue
        }
        i += run
        continue
      }
      if (markdown[i] === '[' && i + 1 < block.end && markdown[i + 1] === '[') {
        // Compute line end so unclosed primitives terminate cleanly at EOL
        let lineEnd = block.end
        for (let k = i + 2; k < block.end; k += 1) {
          if (markdown[k] === '\n' || markdown[k] === '\r') {
            lineEnd = k
            break
          }
        }

        const head = parsePrimitiveHead(markdown, i + 2, lineEnd, registry)
        if (!head) {
          const closing = scanToClosingBrackets(markdown, i + 2, lineEnd, false)
          const badEnd = closing ? closing.fullEnd : lineEnd
          malformed.push({
            from: i,
            to: badEnd,
            raw: markdown.slice(i, badEnd),
            code: 'INVALID_WIKI_SYNTAX',
            message: closing ? 'unknown or invalid wiki primitive kind' : 'unclosed wiki primitive',
          })
          i = badEnd
          continue
        }

        const closing = scanToClosingBrackets(
          markdown,
          head.bodyStart,
          lineEnd,
          head.kind === 'claim',
        )
        if (!closing) {
          malformed.push({
            from: i,
            to: lineEnd,
            raw: markdown.slice(i, lineEnd),
            code: 'INVALID_WIKI_SYNTAX',
            message: 'unclosed wiki primitive',
          })
          i = lineEnd
          continue
        }

        const raw = markdown.slice(i, closing.fullEnd)
        const body = markdown.slice(head.bodyStart, closing.bodyEnd)
        const parsed = parseSinglePrimitive(
          head.kind,
          head.negative,
          body,
          raw,
          i,
          closing.fullEnd,
          registry,
        )
        if (!parsed.ok) {
          malformed.push({
            from: i,
            to: closing.fullEnd,
            raw,
            code: 'INVALID_WIKI_SYNTAX',
            message: parsed.message,
          })
          i = closing.fullEnd
          continue
        }

        primitives.push(parsed.primitive)
        i = closing.fullEnd
        continue
      }
      i += 1
    }
  }

  codeRegions.sort((a, b) => a.from - b.from || a.to - b.to)
  return { primitives, malformed, codeRegions }
}

const selectCapsuleEffect = StateEffect.define<{ from: number; to: number } | null>()
const expandCapsuleEffect = StateEffect.define<{ from: number; to: number } | null>()
export const setAgentPulseRangesEffect = StateEffect.define<
  Array<{ from: number; to: number }> | null
>()

function renderCapsuleTextContent(
  prim: ScannedPrimitive,
  root: HTMLElement,
  registry?: PrimitiveCapsuleRegistry,
): void {
  if (prim.redacted) {
    const icon = document.createElement('span')
    icon.className = 'cm-erya-capsule__icon'
    icon.textContent = '⬡⊘'
    const text = document.createElement('span')
    text.className = 'cm-erya-capsule__label'
    text.textContent = REDACTED_TOKEN
    root.append(icon, text)
    return
  }

  const custom = getCustomDescriptor(registry, prim.kind)
  if (custom) {
    custom.renderContent(prim, root)
    return
  }

  const appendPart = (cls: string, text: string) => {
    const el = document.createElement('span')
    el.className = cls
    el.textContent = text
    root.append(el)
  }

  switch (prim.kind) {
    case 'entity':
      appendPart('cm-erya-capsule__icon', '⬡')
      appendPart('cm-erya-capsule__label', prim.label)
      break
    case 'rel':
      appendPart('cm-erya-capsule__icon', prim.negative ? '❖' : '◇')
      appendPart('cm-erya-capsule__label', prim.label)
      break
    case 'claim':
      appendPart('cm-erya-capsule__icon', prim.negative ? '❖' : '◇')
      appendPart('cm-erya-capsule__label', prim.label)
      break
    case 'obs':
      appendPart('cm-erya-capsule__icon', '◉')
      appendPart('cm-erya-capsule__label', prim.label)
      break
    case 'type_meta':
      appendPart('cm-erya-capsule__icon', '⊞')
      appendPart('cm-erya-capsule__label', prim.label)
      break
    case 'prop':
      appendPart('cm-erya-capsule__icon', '⊞')
      appendPart('cm-erya-capsule__meta', `${prim.predicate ?? ''} → ${prim.targetId ?? ''}`)
      if (prim.label && prim.label !== `${prim.predicate ?? ''} → ${prim.targetId ?? ''}`) {
        appendPart('cm-erya-capsule__label', prim.label)
      }
      break
    case 'process_meta':
      appendPart('cm-erya-capsule__icon', '▣')
      appendPart('cm-erya-capsule__label', prim.label)
      break
    case 'process_bind':
      appendPart('cm-erya-capsule__icon', '▤')
      appendPart('cm-erya-capsule__label', prim.label)
      if (prim.version) {
        appendPart('cm-erya-capsule__badge', `@v${prim.version}`)
      }
      break
    case 'role':
      appendPart('cm-erya-capsule__icon', '◈')
      appendPart('cm-erya-capsule__meta', `${prim.predicate ?? ''} → ${prim.targetId ?? ''}`)
      appendPart('cm-erya-capsule__label', prim.label)
      break
    case 'state':
      if (prim.stateMode === 'initial') {
        appendPart('cm-erya-capsule__badge cm-erya-capsule__badge--initial', '▸')
      } else if (prim.stateMode !== 'terminal') {
        appendPart('cm-erya-capsule__icon', '○')
      }
      appendPart('cm-erya-capsule__label', prim.label)
      if (prim.stateMode === 'terminal') {
        appendPart('cm-erya-capsule__badge cm-erya-capsule__badge--terminal', '◎')
      }
      break
    case 'transition': {
      appendPart('cm-erya-capsule__icon', '→')
      const summaryParts = [
        `${prim.fromState ?? ''} → ${prim.toState ?? ''}`,
        `@on:${prim.eventTypeId ?? ''}`,
      ]
      if (prim.matchRoles && prim.matchRoles.length > 0) {
        summaryParts.push(`#match:${prim.matchRoles.join(',')}`)
      }
      if (prim.guard) {
        summaryParts.push(`#guard:${prim.guard}`)
      }
      appendPart('cm-erya-capsule__summary', summaryParts.join(' · '))
      if (prim.label && prim.label !== prim.id) {
        appendPart('cm-erya-capsule__label', prim.label)
      }
      break
    }
    case 'spawn': {
      appendPart('cm-erya-capsule__icon', '⚡')
      const summaryParts = [
        `@on:${prim.eventTypeId ?? ''}`,
        `#key:${(prim.keyRoles ?? []).join(',')}`,
      ]
      if (prim.guard) {
        summaryParts.push(`#guard:${prim.guard}`)
      }
      if (prim.initState) {
        summaryParts.push(`#init:${prim.initState}`)
      }
      appendPart('cm-erya-capsule__summary', summaryParts.join(' · '))
      if (prim.label && prim.label !== prim.id) {
        appendPart('cm-erya-capsule__label', prim.label)
      }
      break
    }
    default:
      appendPart('cm-erya-capsule__label', prim.label || prim.id)
      break
  }
}

interface CapsuleDomBinding {
  primitive: ScannedPrimitive
  selected: boolean
  view: EditorView
  onCapsuleFocus?: (payload: CapsuleFocusPayload) => void
  registry?: PrimitiveCapsuleRegistry
}

const capsuleDomBindings = new WeakMap<HTMLElement, CapsuleDomBinding>()

function syncCapsuleDomElement(
  el: HTMLElement,
  prim: ScannedPrimitive,
  selected: boolean,
  pulsing: boolean,
  registry?: PrimitiveCapsuleRegistry,
): void {
  const classes = ['cm-erya-capsule', `cm-erya-capsule--${prim.kind}`]
  if (selected) {
    classes.push('cm-erya-capsule--selected')
  }
  if (pulsing) {
    classes.push('cm-erya-capsule--agent-pulse')
  }
  if (prim.redacted) {
    classes.push('cm-erya-capsule--redacted')
  }
  if (prim.kind === 'state' && prim.stateMode) {
    classes.push(`cm-erya-capsule--state-${prim.stateMode}`)
    el.setAttribute('data-state-mode', prim.stateMode)
  } else {
    el.removeAttribute('data-state-mode')
  }
  el.className = classes.join(' ')
  el.setAttribute('data-erya-capsule', 'true')
  el.setAttribute('data-capsule-kind', prim.kind)
  el.setAttribute('data-capsule-id', prim.id)
  el.setAttribute('data-capsule-from', String(prim.from))
  el.setAttribute('data-capsule-to', String(prim.to))
  el.setAttribute('data-capsule-redacted', prim.redacted ? 'true' : 'false')
  el.setAttribute('data-agent-pulse', pulsing ? 'true' : 'false')
  el.setAttribute('role', 'button')
  el.setAttribute('tabindex', '-1')
  if (prim.redacted) {
    el.setAttribute('aria-disabled', 'true')
    el.title = '受限对象（无权查看）'
  } else {
    el.removeAttribute('aria-disabled')
    el.title = '单击选中 · 双击展开源码'
  }

  el.textContent = ''
  renderCapsuleTextContent(prim, el, registry)
}

export class PrimitiveCapsuleWidget extends WidgetType {
  constructor(
    readonly primitive: ScannedPrimitive,
    readonly selected: boolean,
    readonly pulsing: boolean,
    private readonly onCapsuleFocus?: (payload: CapsuleFocusPayload) => void,
    private readonly registry?: PrimitiveCapsuleRegistry,
  ) {
    super()
  }

  eq(other: PrimitiveCapsuleWidget): boolean {
    return (
      this.selected === other.selected &&
      this.pulsing === other.pulsing &&
      this.primitive.kind === other.primitive.kind &&
      this.primitive.id === other.primitive.id &&
      this.primitive.raw === other.primitive.raw &&
      this.primitive.from === other.primitive.from &&
      this.primitive.to === other.primitive.to &&
      this.primitive.redacted === other.primitive.redacted &&
      this.primitive.label === other.primitive.label
    )
  }

  updateDOM(dom: HTMLElement, view: EditorView): boolean {
    if (!capsuleDomBindings.has(dom)) {
      return false
    }
    capsuleDomBindings.set(dom, {
      primitive: this.primitive,
      selected: this.selected,
      view,
      onCapsuleFocus: this.onCapsuleFocus,
      registry: this.registry,
    })
    syncCapsuleDomElement(dom, this.primitive, this.selected, this.pulsing, this.registry)
    return true
  }

  toDOM(view: EditorView): HTMLElement {
    const el = document.createElement('span')
    capsuleDomBindings.set(el, {
      primitive: this.primitive,
      selected: this.selected,
      view,
      onCapsuleFocus: this.onCapsuleFocus,
      registry: this.registry,
    })
    syncCapsuleDomElement(el, this.primitive, this.selected, this.pulsing, this.registry)

    el.addEventListener('mousedown', (event) => {
      event.preventDefault()
      event.stopPropagation()
    })

    el.addEventListener('click', (event) => {
      event.preventDefault()
      event.stopPropagation()
      const binding = capsuleDomBindings.get(el)
      if (!binding) {
        return
      }
      const { primitive: prim, view: activeView, onCapsuleFocus } = binding
      activeView.dispatch({
        selection: { anchor: prim.from, head: prim.to },
        effects: [
          selectCapsuleEffect.of({ from: prim.from, to: prim.to }),
          expandCapsuleEffect.of(null),
        ],
      })
      activeView.focus()
      onCapsuleFocus?.({
        kind: prim.kind,
        id: prim.id,
        span_utf16: [prim.from, prim.to],
        redacted: prim.redacted,
        label: prim.redacted ? REDACTED_TOKEN : prim.label,
      })
    })

    el.addEventListener('dblclick', (event) => {
      event.preventDefault()
      event.stopPropagation()
      const binding = capsuleDomBindings.get(el)
      if (!binding) {
        return
      }
      const { primitive: prim, view: activeView } = binding
      if (prim.redacted) {
        // Locked [REDACTED] capsules must never expand to reveal raw source.
        return
      }
      const caretPos = Math.min(prim.to - 1, prim.from + 2)
      activeView.dispatch({
        selection: { anchor: caretPos, head: caretPos },
        effects: [
          selectCapsuleEffect.of(null),
          expandCapsuleEffect.of({ from: prim.from, to: prim.to }),
        ],
      })
      activeView.focus()
    })

    return el
  }

  ignoreEvent(event: Event): boolean {
    return event.type === 'mousedown' || event.type === 'click' || event.type === 'dblclick'
  }
}

interface CapsuleFieldState {
  scan: PrimitiveScanResult
  expandedRange: { from: number; to: number } | null
  selectedRange: { from: number; to: number } | null
  agentPulseRanges: Array<{ from: number; to: number }>
  decorations: DecorationSet
  atomicRanges: RangeSet<Decoration>
}

function buildCapsuleFieldDecorations(
  scan: PrimitiveScanResult,
  expandedRange: { from: number; to: number } | null,
  selectedRange: { from: number; to: number } | null,
  agentPulseRanges: Array<{ from: number; to: number }>,
  options: PrimitiveCapsulesOptions,
): { decorations: DecorationSet; atomicRanges: RangeSet<Decoration> } {
  const decos: Range<Decoration>[] = []
  const atomics: Range<Decoration>[] = []

  for (const prim of scan.primitives) {
    const isExpanded =
      !prim.redacted &&
      expandedRange !== null &&
      prim.from >= expandedRange.from &&
      prim.to <= expandedRange.to

    if (isExpanded) {
      decos.push(
        Decoration.mark({
          class: 'cm-erya-capsule-expanded',
          attributes: { 'data-capsule-expanded': prim.kind },
        }).range(prim.from, prim.to),
      )
      continue
    }

    const isSelected =
      selectedRange !== null &&
      selectedRange.from === prim.from &&
      selectedRange.to === prim.to

    const isPulsing = agentPulseRanges.some((r) => prim.from < r.to && prim.to > r.from)

    const widgetDeco = Decoration.replace({
      widget: new PrimitiveCapsuleWidget(
        prim,
        isSelected,
        isPulsing,
        options.onCapsuleFocus,
        options.registry,
      ),
    })
    decos.push(widgetDeco.range(prim.from, prim.to))
    atomics.push(widgetDeco.range(prim.from, prim.to))
  }

  for (const bad of scan.malformed) {
    if (bad.to > bad.from) {
      decos.push(
        Decoration.mark({
          class: 'cm-erya-primitive-error',
          attributes: {
            'data-erya-error': bad.code,
            title: bad.message,
          },
        }).range(bad.from, bad.to),
      )
    }
  }

  return {
    decorations: Decoration.set(decos, true),
    atomicRanges: RangeSet.of(atomics, true),
  }
}

function isSelectionStrictlyInside(
  state: EditorState,
  from: number,
  to: number,
): boolean {
  const sel = state.selection.main
  return sel.empty && sel.head > from && sel.head < to
}

function createCapsuleStateField(options: PrimitiveCapsulesOptions) {
  return StateField.define<CapsuleFieldState>({
    create(state) {
      const scan = scanPrimitivesInMarkdown(state.doc.toString(), options.registry)
      const built = buildCapsuleFieldDecorations(scan, null, null, [], options)
      return {
        scan,
        expandedRange: null,
        selectedRange: null,
        agentPulseRanges: [],
        decorations: built.decorations,
        atomicRanges: built.atomicRanges,
      }
    },
    update(value, tr: Transaction) {
      const scan = tr.docChanged
        ? scanPrimitivesInMarkdown(tr.newDoc.toString(), options.registry)
        : value.scan

      let expandedRange = value.expandedRange
      let selectedRange = value.selectedRange
      let agentPulseRanges = value.agentPulseRanges

      if (tr.docChanged) {
        if (expandedRange) {
          const mappedFrom = tr.changes.mapPos(expandedRange.from, -1)
          const mappedTo = tr.changes.mapPos(expandedRange.to, 1)
          expandedRange = mappedTo > mappedFrom ? { from: mappedFrom, to: mappedTo } : null
        }
        if (selectedRange) {
          const mappedFrom = tr.changes.mapPos(selectedRange.from, 1)
          const mappedTo = tr.changes.mapPos(selectedRange.to, -1)
          selectedRange = mappedTo > mappedFrom ? { from: mappedFrom, to: mappedTo } : null
        }
        if (agentPulseRanges.length > 0) {
          agentPulseRanges = agentPulseRanges
            .map((r) => ({
              from: tr.changes.mapPos(r.from, 1),
              to: tr.changes.mapPos(r.to, -1),
            }))
            .filter((r) => r.to > r.from)
        }
      }

      let explicitExpand = false
      let pulseChanged = false
      for (const effect of tr.effects) {
        if (effect.is(expandCapsuleEffect)) {
          expandedRange = effect.value
          explicitExpand = effect.value !== null
        } else if (effect.is(selectCapsuleEffect)) {
          selectedRange = effect.value
        } else if (effect.is(setAgentPulseRangesEffect)) {
          agentPulseRanges = effect.value ? [...effect.value] : []
          pulseChanged = true
        }
      }

      const sel = tr.state.selection.main

      // Auto-collapse expanded primitive when caret exits the editable interior (including boundaries at BOF/EOF)
      if (expandedRange && !explicitExpand) {
        const exitedInterior = sel.empty
          ? sel.head <= expandedRange.from || sel.head >= expandedRange.to
          : sel.to <= expandedRange.from || sel.from >= expandedRange.to
        if (exitedInterior) {
          expandedRange = null
        }
      }

      // Auto-clear selected capsule when selection no longer matches it
      if (selectedRange && (sel.from !== selectedRange.from || sel.to !== selectedRange.to)) {
        selectedRange = null
      }

      // If caret is placed strictly inside a non-redacted primitive (e.g. keyboard nav), expand it
      if (!expandedRange && sel.empty) {
        const hit = scan.primitives.find(
          (p) => !p.redacted && isSelectionStrictlyInside(tr.state, p.from, p.to),
        )
        if (hit) {
          expandedRange = { from: hit.from, to: hit.to }
        }
      }

      // Never allow redacted primitive to become expanded
      if (expandedRange) {
        const redactedHit = scan.primitives.find(
          (p) => p.redacted && p.from >= expandedRange!.from && p.to <= expandedRange!.to,
        )
        if (redactedHit) {
          expandedRange = null
        }
      }

      const needsRebuild =
        tr.docChanged ||
        pulseChanged ||
        expandedRange !== value.expandedRange ||
        selectedRange !== value.selectedRange ||
        tr.effects.some(
          (e) =>
            e.is(expandCapsuleEffect) ||
            e.is(selectCapsuleEffect) ||
            e.is(setAgentPulseRangesEffect),
        )

      if (!needsRebuild) {
        return value
      }

      const built = buildCapsuleFieldDecorations(
        scan,
        expandedRange,
        selectedRange,
        agentPulseRanges,
        options,
      )
      return {
        scan,
        expandedRange,
        selectedRange,
        agentPulseRanges,
        decorations: built.decorations,
        atomicRanges: built.atomicRanges,
      }
    },
    provide: (field) => [
      EditorView.decorations.from(field, (s) => s.decorations),
      EditorView.atomicRanges.of((view) => view.state.field(field).atomicRanges),
    ],
  })
}

export function createPrimitiveCapsulesExtension(
  options: PrimitiveCapsulesOptions = {},
): Extension {
  const field = createCapsuleStateField(options)

  const capsuleKeymap = Prec.high(
    keymap.of([
      {
        key: 'Enter',
        run(view) {
          const state = view.state.field(field, false)
          if (!state || !state.selectedRange) {
            return false
          }
          const target = state.scan.primitives.find(
            (p) =>
              !p.redacted &&
              p.from === state.selectedRange!.from &&
              p.to === state.selectedRange!.to,
          )
          if (!target) {
            return false
          }
          const caret = Math.min(target.to - 1, target.from + 2)
          view.dispatch({
            selection: { anchor: caret, head: caret },
            effects: [
              selectCapsuleEffect.of(null),
              expandCapsuleEffect.of({ from: target.from, to: target.to }),
            ],
          })
          return true
        },
      },
      {
        key: 'ArrowRight',
        run(view) {
          const state = view.state.field(field, false)
          if (!state) {
            return false
          }
          const sel = view.state.selection.main

          // 1. Selected folded non-redacted capsule -> expand and enter inside
          if (state.selectedRange) {
            const target = state.scan.primitives.find(
              (p) =>
                !p.redacted &&
                p.from === state.selectedRange!.from &&
                p.to === state.selectedRange!.to,
            )
            if (!target) {
              return false
            }
            const caret = Math.min(target.to - 1, target.from + 2)
            view.dispatch({
              selection: { anchor: caret, head: caret },
              effects: [
                selectCapsuleEffect.of(null),
                expandCapsuleEffect.of({ from: target.from, to: target.to }),
              ],
            })
            return true
          }

          // 2. Empty caret right before a folded non-redacted capsule -> expand and enter
          if (sel.empty) {
            const adjacent = state.scan.primitives.find(
              (p) =>
                !p.redacted &&
                p.from === sel.head &&
                !(
                  state.expandedRange &&
                  p.from >= state.expandedRange.from &&
                  p.to <= state.expandedRange.to
                ),
            )
            if (adjacent) {
              const caret = Math.min(adjacent.to - 1, adjacent.from + 2)
              view.dispatch({
                selection: { anchor: caret, head: caret },
                effects: [
                  selectCapsuleEffect.of(null),
                  expandCapsuleEffect.of({ from: adjacent.from, to: adjacent.to }),
                ],
              })
              return true
            }

            // 3. Empty caret at last interior position of an expanded capsule -> exit & refold (even at EOF)
            if (state.expandedRange && sel.head === state.expandedRange.to - 1) {
              const exitPos = state.expandedRange.to
              view.dispatch({
                selection: { anchor: exitPos, head: exitPos },
                effects: [expandCapsuleEffect.of(null)],
              })
              return true
            }
          }

          return false
        },
      },
      {
        key: 'ArrowLeft',
        run(view) {
          const state = view.state.field(field, false)
          if (!state) {
            return false
          }
          const sel = view.state.selection.main

          // 1. Selected folded non-redacted capsule -> expand and enter inside
          if (state.selectedRange) {
            const target = state.scan.primitives.find(
              (p) =>
                !p.redacted &&
                p.from === state.selectedRange!.from &&
                p.to === state.selectedRange!.to,
            )
            if (!target) {
              return false
            }
            const caret = Math.max(target.from + 1, target.to - 2)
            view.dispatch({
              selection: { anchor: caret, head: caret },
              effects: [
                selectCapsuleEffect.of(null),
                expandCapsuleEffect.of({ from: target.from, to: target.to }),
              ],
            })
            return true
          }

          // 2. Empty caret right after a folded non-redacted capsule -> expand and enter from right
          if (sel.empty) {
            const adjacent = state.scan.primitives.find(
              (p) =>
                !p.redacted &&
                p.to === sel.head &&
                !(
                  state.expandedRange &&
                  p.from >= state.expandedRange.from &&
                  p.to <= state.expandedRange.to
                ),
            )
            if (adjacent) {
              const caret = Math.max(adjacent.from + 1, adjacent.to - 2)
              view.dispatch({
                selection: { anchor: caret, head: caret },
                effects: [
                  selectCapsuleEffect.of(null),
                  expandCapsuleEffect.of({ from: adjacent.from, to: adjacent.to }),
                ],
              })
              return true
            }

            // 3. Empty caret at first interior position of an expanded capsule -> exit & refold (even at BOF)
            if (state.expandedRange && sel.head === state.expandedRange.from + 1) {
              const exitPos = state.expandedRange.from
              view.dispatch({
                selection: { anchor: exitPos, head: exitPos },
                effects: [expandCapsuleEffect.of(null)],
              })
              return true
            }
          }

          return false
        },
      },
    ]),
  )

  return [field, capsuleKeymap]
}

export const primitiveCapsulesTheme = EditorView.baseTheme({
  '.cm-erya-capsule': {
    display: 'inline-flex',
    alignItems: 'center',
    gap: '5px',
    padding: '1px 7px',
    margin: '0 2px',
    borderRadius: '0px',
    border: '1px solid var(--erya-border-strong, #2F3F57)',
    borderLeft: '3px solid var(--erya-neutral-slate, #64748B)',
    backgroundColor: 'var(--erya-bg-elevated, #1B2638)',
    color: 'var(--erya-text-primary, #C2CCD9)',
    fontFamily: "'IBM Plex Sans', 'Noto Sans SC', sans-serif",
    fontSize: '0.9em',
    fontWeight: '500',
    lineHeight: '1.38',
    verticalAlign: 'baseline',
    cursor: 'pointer',
    userSelect: 'none',
    transition: 'border-color 120ms ease, background-color 120ms ease',
  },
  '.cm-erya-capsule:hover': {
    borderColor: 'var(--erya-sig-ice-hi, #8DB4D6)',
    backgroundColor: 'rgba(77, 115, 150, 0.16)',
  },
  '.cm-erya-capsule--selected': {
    borderColor: 'var(--erya-sig-ice-hi, #8DB4D6)',
    backgroundColor: 'rgba(77, 115, 150, 0.24)',
    outline: '1px solid var(--erya-sig-ice-hi, #8DB4D6)',
    boxShadow: 'inset 0 0 0 1px rgba(141, 180, 214, 0.35)',
  },
  '.cm-erya-capsule--agent-pulse': {
    borderColor: 'var(--erya-sig-agent-cyan, #3B8EA5)',
    borderLeftColor: 'var(--erya-sig-agent-cyan, #3B8EA5)',
    backgroundColor: 'var(--erya-sig-agent-cyan-tint, rgba(59, 142, 165, 0.14))',
    outline: '1px solid var(--erya-sig-agent-cyan, #3B8EA5)',
  },
  '.cm-erya-capsule--entity': {
    borderColor: '#35506B',
    borderLeft: '3px solid var(--erya-sig-ice-hi, #8DB4D6)',
    backgroundColor: 'rgba(27, 38, 56, 0.96)',
  },
  '.cm-erya-capsule--rel, .cm-erya-capsule--claim': {
    borderColor: '#365E4F',
    borderLeft: '3px solid var(--erya-sig-sage-hi, #7EC4A7)',
    backgroundColor: 'rgba(66, 117, 98, 0.14)',
  },
  '.cm-erya-capsule--obs': {
    borderColor: '#35506B',
    borderLeft: '3px solid var(--erya-signal-ice, #4D7396)',
    backgroundColor: 'rgba(77, 115, 150, 0.12)',
  },
  '.cm-erya-capsule--type_meta, .cm-erya-capsule--prop, .cm-erya-capsule--process_meta, .cm-erya-capsule--process_bind':
    {
      borderColor: '#3A4A60',
      borderLeft: '3px solid var(--erya-neutral-slate, #64748B)',
      backgroundColor: 'rgba(27, 38, 56, 0.92)',
    },
  '.cm-erya-capsule--role': {
    borderColor: '#3A4A60',
    borderLeft: '3px solid var(--erya-neutral-slate, #64748B)',
    backgroundColor: 'rgba(47, 63, 87, 0.34)',
  },
  '.cm-erya-capsule--state': {
    borderColor: '#3A5875',
    borderLeft: '3px solid var(--erya-sig-ice-hi, #8DB4D6)',
    backgroundColor: 'rgba(21, 30, 44, 0.96)',
  },
  '.cm-erya-capsule--state-initial': {
    borderColor: '#3E6B5A',
    borderLeft: '3px solid var(--erya-sig-sage-hi, #7EC4A7)',
    backgroundColor: 'rgba(66, 117, 98, 0.16)',
  },
  '.cm-erya-capsule--state-terminal': {
    borderColor: '#3E6B5A',
    borderLeft: '3px solid var(--erya-sig-sage-hi, #7EC4A7)',
    boxShadow: 'inset 0 0 0 1px rgba(126, 196, 167, 0.4)',
  },
  '.cm-erya-capsule--transition': {
    borderColor: '#3A5875',
    borderLeft: '3px solid var(--erya-sig-ice-hi, #8DB4D6)',
    backgroundColor: 'rgba(27, 38, 56, 0.94)',
    fontFamily: "'JetBrains Mono', 'IBM Plex Mono', 'Noto Sans SC', monospace",
    fontSize: '0.88em',
  },
  '.cm-erya-capsule--spawn': {
    borderColor: 'var(--erya-signal-amber, #9A7838)',
    borderLeft: '3px solid var(--erya-sig-amber-hi, #DFB564)',
    backgroundColor: 'rgba(154, 120, 56, 0.16)',
    color: 'var(--erya-sig-amber-hi, #DFB564)',
    fontFamily: "'JetBrains Mono', 'IBM Plex Mono', 'Noto Sans SC', monospace",
    fontSize: '0.88em',
  },
  '.cm-erya-capsule--redacted': {
    borderStyle: 'dashed',
    borderColor: 'var(--erya-sig-slate-neutral, #64748B)',
    borderLeft: '3px dashed var(--erya-neutral-slate, #64748B)',
    backgroundColor: 'rgba(100, 116, 139, 0.12)',
    color: 'var(--erya-text-muted, #8394A9)',
    cursor: 'not-allowed',
  },
  '.cm-erya-capsule__icon': {
    color: 'var(--erya-sig-ice-hi, #8DB4D6)',
    fontWeight: '700',
  },
  '.cm-erya-capsule__meta': {
    fontFamily: "'JetBrains Mono', 'IBM Plex Mono', monospace",
    fontSize: '0.88em',
    color: 'var(--erya-text-secondary, #8C9BAE)',
  },
  '.cm-erya-capsule__badge': {
    fontFamily: "'JetBrains Mono', monospace",
    fontSize: '0.82em',
    fontWeight: '700',
    padding: '0 4px',
    border: '1px solid var(--erya-border-strong, #2F3F57)',
    color: 'var(--erya-text-primary, #C2CCD9)',
  },
  '.cm-erya-capsule__badge--initial': {
    borderColor: '#427562',
    color: 'var(--erya-sig-sage-hi, #7EC4A7)',
  },
  '.cm-erya-capsule__badge--terminal': {
    borderColor: '#427562',
    color: 'var(--erya-sig-sage-hi, #7EC4A7)',
  },
  '.cm-erya-capsule__summary': {
    color: 'var(--erya-text-primary, #C2CCD9)',
  },
  '.cm-erya-capsule-expanded': {
    backgroundColor: 'rgba(77, 115, 150, 0.16)',
    borderBottom: '1px solid var(--erya-sig-ice-hi, #8DB4D6)',
  },
  '.cm-erya-primitive-error': {
    textDecoration: 'underline wavy var(--erya-signal-crimson, #9E3E42)',
    backgroundColor: 'rgba(158, 62, 66, 0.14)',
  },
})
