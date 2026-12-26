import { Compartment, type EditorState, type Extension, type Range } from '@codemirror/state'
import {
  Decoration,
  type DecorationSet,
  EditorView,
  ViewPlugin,
  type ViewUpdate,
  WidgetType,
} from '@codemirror/view'

export type EditorViewMode = 'rendered' | 'source'

export interface CodeRegion {
  from: number
  to: number
  kind: 'fence' | 'inline'
  language?: string
  openLineFrom?: number
  openLineTo?: number
  closeLineFrom?: number
  closeLineTo?: number
}

export interface InlineBlock {
  start: number
  end: number
}

export interface MarkdownLayout {
  fences: CodeRegion[]
  blocks: InlineBlock[]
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
  virtualIndent: number
  blank: boolean
  listStart: boolean
}

interface ActiveFenceState {
  start: number
  openLineEnd: number
  containers: ContainerMarker[]
  char: string
  length: number
  language: string
}

interface LineCursor {
  s: string
  pos: number
  end: number
  col: number
  virtual: number
}

function splitSourceLines(text: string): SourceLine[] {
  const lines: SourceLine[] = []
  let pos = 0
  while (pos < text.length) {
    let i = pos
    while (i < text.length && text[i] !== '\n' && text[i] !== '\r') {
      i += 1
    }
    let next = i
    if (i < text.length) {
      if (text[i] === '\r' && i + 1 < text.length && text[i + 1] === '\n') {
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

function leadingSpaces(line: string): number {
  let n = 0
  while (n < line.length && line[n] === ' ') {
    n += 1
  }
  return n
}

function consumeWhitespace(c: LineCursor, want: number): number {
  let consumed = 0
  while (consumed < want) {
    if (c.virtual > 0) {
      const take = Math.min(c.virtual, want - consumed)
      c.virtual -= take
      c.col += take
      consumed += take
      continue
    }
    if (c.pos >= c.end) {
      break
    }
    const ch = c.s[c.pos]
    if (ch === ' ') {
      c.pos += 1
      c.col += 1
      consumed += 1
    } else if (ch === '\t') {
      const width = 4 - (c.col % 4)
      c.pos += 1
      if (width <= want - consumed) {
        c.col += width
        consumed += width
      } else {
        const take = want - consumed
        c.col += take
        c.virtual += width - take
        consumed += take
      }
    } else {
      return consumed
    }
  }
  return consumed
}

function cursorContent(c: LineCursor): string {
  if (c.pos >= c.end) {
    return ' '.repeat(c.virtual)
  }
  if (c.virtual === 0) {
    return c.s.slice(c.pos, c.end)
  }
  return ' '.repeat(c.virtual) + c.s.slice(c.pos, c.end)
}

function atIndentLimit(c: LineCursor): boolean {
  if (c.virtual > 0) {
    return true
  }
  return c.pos < c.end && (c.s[c.pos] === ' ' || c.s[c.pos] === '\t')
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
  for (let i = 0; i < rest.length; i += 1) {
    const ch = rest[i]
    if (ch === ' ' || ch === '\t') {
      continue
    }
    if (ch !== '*' && ch !== '_' && ch !== '-') {
      return false
    }
    if (marker === '') {
      marker = ch
    } else if (ch !== marker) {
      return false
    }
    count += 1
  }
  return count >= 3
}

function isSetextUnderline(line: string): boolean {
  const spaces = leadingSpaces(line)
  if (spaces > 3) {
    return false
  }
  const rest = line.slice(spaces).replace(/[ \t]+$/, '')
  if (!rest || (rest[0] !== '=' && rest[0] !== '-')) {
    return false
  }
  for (let i = 1; i < rest.length; i += 1) {
    if (rest[i] !== rest[0]) {
      return false
    }
  }
  return true
}

function isAtxHeadingLine(line: string): boolean {
  const spaces = leadingSpaces(line)
  if (spaces > 3) {
    return false
  }
  const rest = line.slice(spaces)
  let level = 0
  while (level < rest.length && rest[level] === '#') {
    level += 1
  }
  if (level === 0 || level > 6) {
    return false
  }
  if (level < rest.length && rest[level] !== ' ' && rest[level] !== '\t') {
    return false
  }
  return true
}

function sameContainers(a: readonly ContainerMarker[], b: readonly ContainerMarker[]): boolean {
  if (a.length !== b.length) {
    return false
  }
  for (let i = 0; i < a.length; i += 1) {
    if (a[i].kind !== b[i].kind || a[i].indent !== b[i].indent) {
      return false
    }
  }
  return true
}

function canLazyQuoteContinuation(
  open: readonly ContainerMarker[],
  cur: readonly ContainerMarker[],
): boolean {
  if (cur.length >= open.length) {
    return false
  }
  for (let i = 0; i < cur.length; i += 1) {
    if (cur[i].kind !== open[i].kind || cur[i].indent !== open[i].indent) {
      return false
    }
  }
  for (let i = cur.length; i < open.length; i += 1) {
    if (open[i].kind !== '>') {
      return false
    }
  }
  return true
}

function matchQuoteMarker(c: LineCursor): boolean {
  const saved = { ...c }
  consumeWhitespace(c, 3)
  if (atIndentLimit(c) || c.pos >= c.end || c.s[c.pos] !== '>') {
    Object.assign(c, saved)
    return false
  }
  c.pos += 1
  c.col += 1
  consumeWhitespace(c, 1)
  return true
}

function detectListMarker(c: LineCursor): { ok: boolean; indent: number } {
  const saved = { ...c }
  const startCol = c.col
  consumeWhitespace(c, 3)
  if (atIndentLimit(c) || c.pos >= c.end) {
    Object.assign(c, saved)
    return { ok: false, indent: 0 }
  }
  let markerLen = 0
  const ch = c.s[c.pos]
  if (ch === '-' || ch === '*' || ch === '+') {
    c.pos += 1
    c.col += 1
    markerLen = 1
  } else if (ch >= '0' && ch <= '9') {
    let j = c.pos
    while (j < c.end && c.s[j] >= '0' && c.s[j] <= '9' && j - c.pos < 9) {
      j += 1
    }
    if (j < c.end && (c.s[j] === '.' || c.s[j] === ')') && j - c.pos <= 9) {
      markerLen = j - c.pos + 1
      c.col += markerLen
      c.pos = j + 1
    }
  }
  if (markerLen === 0) {
    Object.assign(c, saved)
    return { ok: false, indent: 0 }
  }
  if (c.pos >= c.end) {
    return { ok: true, indent: c.col - startCol }
  }
  if (c.s[c.pos] !== ' ' && c.s[c.pos] !== '\t') {
    Object.assign(c, saved)
    return { ok: false, indent: 0 }
  }
  const wsStart = { ...c }
  const consumed = consumeWhitespace(c, 5)
  if (consumed === 0) {
    Object.assign(c, saved)
    return { ok: false, indent: 0 }
  }
  if (consumed > 4) {
    Object.assign(c, wsStart)
    consumeWhitespace(c, 1)
  }
  return { ok: true, indent: c.col - startCol }
}

function matchActiveContainers(
  c: LineCursor,
  active: readonly ContainerMarker[],
): { matched: number; rawBlank: boolean } {
  const rawBlank = c.s.slice(c.pos, c.end).replace(/[ \t]/g, '') === ''
  let matched = 0
  for (const marker of active) {
    if (marker.kind === '-') {
      if (rawBlank) {
        matched += 1
        continue
      }
      const saved = { ...c }
      if (consumeWhitespace(c, marker.indent) < marker.indent) {
        Object.assign(c, saved)
        break
      }
      matched += 1
      continue
    }
    if (!matchQuoteMarker(c)) {
      break
    }
    matched += 1
  }
  return { matched, rawBlank }
}

function parseNewContainers(c: LineCursor): { containers: ContainerMarker[]; listStarted: boolean } {
  const containers: ContainerMarker[] = []
  let listStarted = false
  while (c.pos < c.end || c.virtual > 0) {
    if (isThematicBreak(cursorContent(c))) {
      break
    }
    const saved = { ...c }
    if (matchQuoteMarker(c)) {
      containers.push({ kind: '>', indent: 0 })
      continue
    }
    Object.assign(c, saved)
    const list = detectListMarker(c)
    if (list.ok && list.indent > 0) {
      containers.push({ kind: '-', indent: list.indent })
      listStarted = true
      continue
    }
    Object.assign(c, saved)
    break
  }
  return { containers, listStarted }
}

function openingFence(content: string): { char: string; length: number; language: string } | null {
  const spaces = leadingSpaces(content)
  if (spaces > 3) {
    return null
  }
  const rest = content.slice(spaces)
  if (rest.length < 3 || (rest[0] !== '`' && rest[0] !== '~')) {
    return null
  }
  const ch = rest[0]
  let n = 0
  while (n < rest.length && rest[n] === ch) {
    n += 1
  }
  if (n < 3) {
    return null
  }
  const info = rest.slice(n)
  if (ch === '`' && info.includes('`')) {
    return null
  }
  const language = info.trim().split(/\s+/)[0] ?? ''
  return { char: ch, length: n, language }
}

function isClosingFence(content: string, fenceChar: string, minLen: number): boolean {
  const spaces = leadingSpaces(content)
  if (spaces > 3) {
    return false
  }
  const rest = content.slice(spaces)
  let n = 0
  while (n < rest.length && rest[n] === fenceChar) {
    n += 1
  }
  if (n < minLen) {
    return false
  }
  return rest.slice(n).replace(/[ \t]/g, '') === ''
}

export function skipMarkdownEscape(s: string, i: number, end: number): number {
  let n = 0
  while (i + n < end && s[i + n] === '\\') {
    n += 1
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

export function backtickRunLength(s: string, i: number, end: number): number {
  let n = 0
  while (i + n < end && s[i + n] === '`') {
    n += 1
  }
  return n
}

export function findMatchingBacktickRun(s: string, i: number, end: number, want: number): number {
  let pos = i
  while (pos < end) {
    if (s[pos] !== '`') {
      pos += 1
      continue
    }
    const n = backtickRunLength(s, pos, end)
    if (n === want) {
      return pos
    }
    pos += n
  }
  return -1
}

function lineContainerContent(
  markdown: string,
  state: LineContainer,
  contentEnd: number,
): string {
  if (state.contentStart >= contentEnd) {
    return ''
  }
  const raw = markdown.slice(state.contentStart, contentEnd)
  if (state.virtualIndent === 0) {
    return raw
  }
  return ' '.repeat(state.virtualIndent) + raw
}

/**
 * Analyzes Markdown into fenced code blocks and CommonMark inline blocks matching
 * `internal/collab/grammar.go`'s `analyzeMarkdown` / `buildInlineBlocks` 1:1.
 */
export function analyzeMarkdownLayout(markdown: string): MarkdownLayout {
  const lines = splitSourceLines(markdown)
  const states: LineContainer[] = new Array(lines.length)
  const fences: CodeRegion[] = []
  let tracker: ContainerMarker[] = []
  let active: ActiveFenceState | null = null

  for (let idx = 0; idx < lines.length; idx += 1) {
    const line = lines[idx]
    if (active) {
      const cursor: LineCursor = { s: markdown, pos: line.start, end: line.contentEnd, col: 0, virtual: 0 }
      const { matched, rawBlank } = matchActiveContainers(cursor, active.containers)
      if (matched === active.containers.length) {
        const tail = cursorContent(cursor)
        const blank = rawBlank || tail.replace(/[ \t]/g, '') === ''
        const containers = [...active.containers]
        states[idx] = {
          containers,
          contentStart: cursor.pos,
          virtualIndent: cursor.virtual,
          blank,
          listStart: false,
        }
        tracker = [...containers]
        if (!blank && isClosingFence(tail, active.char, active.length)) {
          const end = Math.min(line.next, markdown.length)
          fences.push({
            from: active.start,
            to: end,
            kind: 'fence',
            language: active.language || undefined,
            openLineFrom: active.start,
            openLineTo: active.openLineEnd,
            closeLineFrom: line.start,
            closeLineTo: line.contentEnd,
          })
          active = null
        }
        continue
      }
      fences.push({
        from: active.start,
        to: line.start,
        kind: 'fence',
        language: active.language || undefined,
        openLineFrom: active.start,
        openLineTo: active.openLineEnd,
      })
      tracker = [...active.containers]
      active = null
    }

    const cursor: LineCursor = { s: markdown, pos: line.start, end: line.contentEnd, col: 0, virtual: 0 }
    const { matched, rawBlank } = matchActiveContainers(cursor, tracker)
    const base = tracker.slice(0, matched)
    let state: LineContainer
    if (rawBlank) {
      state = { containers: base, contentStart: line.contentEnd, virtualIndent: 0, blank: true, listStart: false }
      tracker = [...base]
    } else {
      const parsed = parseNewContainers(cursor)
      const combined = [...base, ...parsed.containers]
      const content = cursorContent(cursor)
      const blank = content.replace(/[ \t]/g, '') === ''
      state = {
        containers: combined,
        contentStart: cursor.pos,
        virtualIndent: cursor.virtual,
        blank,
        listStart: parsed.listStarted,
      }
      tracker = [...combined]
    }
    states[idx] = state

    if (state.blank) {
      continue
    }
    const content = lineContainerContent(markdown, state, line.contentEnd)
    const fence = openingFence(content)
    if (fence) {
      active = {
        start: line.start,
        openLineEnd: line.contentEnd,
        containers: [...state.containers],
        char: fence.char,
        length: fence.length,
        language: fence.language,
      }
    }
  }

  if (active) {
    fences.push({
      from: active.start,
      to: markdown.length,
      kind: 'fence',
      language: active.language || undefined,
      openLineFrom: active.start,
      openLineTo: active.openLineEnd,
    })
  }

  // Build inline blocks matching internal/collab/grammar.go's buildInlineBlocks
  const blocks: InlineBlock[] = []
  let open = false
  let curStart = 0
  let curEnd = 0
  let curContainers: ContainerMarker[] = []
  const closeBlock = () => {
    if (open && curEnd > curStart) {
      blocks.push({ start: curStart, end: curEnd })
    }
    open = false
    curContainers = []
  }

  let fenceIdx = 0
  for (let idx = 0; idx < lines.length; idx += 1) {
    const line = lines[idx]
    while (fenceIdx < fences.length && fences[fenceIdx].to <= line.start) {
      fenceIdx += 1
    }
    if (fenceIdx < fences.length && line.start >= fences[fenceIdx].from && line.start < fences[fenceIdx].to) {
      closeBlock()
      continue
    }
    const state = states[idx]
    const content = lineContainerContent(markdown, state, line.contentEnd)
    if (state.blank || content.replace(/[ \t]/g, '') === '') {
      closeBlock()
      continue
    }
    if (isAtxHeadingLine(content)) {
      closeBlock()
      blocks.push({ start: line.start, end: line.contentEnd })
      continue
    }
    if (isThematicBreak(content) || isSetextUnderline(content)) {
      closeBlock()
      continue
    }
    if (state.listStart) {
      closeBlock()
    }
    if (open && !sameContainers(curContainers, state.containers)) {
      if (!state.listStart && canLazyQuoteContinuation(curContainers, state.containers)) {
        curEnd = line.contentEnd
        continue
      }
      closeBlock()
    }
    if (!open) {
      curStart = line.start
      curEnd = line.contentEnd
      curContainers = [...state.containers]
      open = true
    } else {
      curEnd = line.contentEnd
    }
  }
  closeBlock()

  return { fences, blocks }
}

/**
 * Scans forward from `start` (at `[[`) to find the closing `]]` within `limit`,
 * respecting backslash escapes, claim quoted argument lists, and balanced `[...]`
 * inside labels (e.g. `[[redacted_obs|[受限依据]]]`).
 */
export function scanPrimitiveClosingSpan(
  text: string,
  start: number,
  limit: number,
): { fullEnd: number } | null {
  let pos = start + 2
  if (pos < limit && text[pos] === '!') {
    pos += 1
  }
  const kindStart = pos
  while (pos < limit) {
    const ch = text[pos]
    if (ch === ':' || ch === '|' || ch === ']' || ch === '\n' || ch === '\r') {
      break
    }
    pos += 1
  }
  const kind = text.slice(kindStart, pos)
  const isClaim = kind === 'claim'
  let bodyStart = pos
  if (pos < limit && text[pos] === ':') {
    bodyStart = pos + 1
  }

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
      return { fullEnd: j + 2 }
    }
  }
  return null
}

/**
 * Scans Markdown text for all fenced code blocks (``` / ~~~) and inline code spans (`...`)
 * in source order alongside `[[...]]` primitives, matching `internal/collab/grammar.go`
 * inline block boundaries so Live Preview and primitive capsule rendering agree 100%.
 */
export function findCodeRegions(markdown: string): CodeRegion[] {
  const layout = analyzeMarkdownLayout(markdown)
  const regions: CodeRegion[] = [...layout.fences]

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
          regions.push({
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
        const closed = scanPrimitiveClosingSpan(markdown, i, block.end)
        if (closed) {
          i = closed.fullEnd
          continue
        }
      }
      i += 1
    }
  }

  regions.sort((a, b) => a.from - b.from || a.to - b.to)
  return regions
}

export function isOffsetInCodeRegion(pos: number, regions: readonly CodeRegion[]): boolean {
  for (const region of regions) {
    if (pos < region.from) {
      return false
    }
    if (pos >= region.from && pos < region.to) {
      return true
    }
  }
  return false
}

export function isRangeInCodeRegion(
  from: number,
  to: number,
  regions: readonly CodeRegion[],
): boolean {
  for (const region of regions) {
    if (to <= region.from) {
      return false
    }
    if (from < region.to && to > region.from) {
      return true
    }
  }
  return false
}

class ListBulletWidget extends WidgetType {
  constructor(private readonly orderedLabel?: string) {
    super()
  }

  eq(other: ListBulletWidget): boolean {
    return this.orderedLabel === other.orderedLabel
  }

  toDOM(): HTMLElement {
    const span = document.createElement('span')
    span.className = 'cm-erya-md-list-bullet'
    span.setAttribute('aria-hidden', 'true')
    span.textContent = this.orderedLabel ? `${this.orderedLabel} ` : '▪ '
    return span
  }
}

class QuoteBarWidget extends WidgetType {
  eq(): boolean {
    return true
  }

  toDOM(): HTMLElement {
    const span = document.createElement('span')
    span.className = 'cm-erya-md-quote-bar'
    span.setAttribute('aria-hidden', 'true')
    span.textContent = '│ '
    return span
  }
}

function selectionTouchesRange(state: EditorState, from: number, to: number): boolean {
  for (const range of state.selection.ranges) {
    if (range.from <= to && range.to >= from) {
      return true
    }
  }
  return false
}

function findPrimitiveExclusionSpans(
  lineText: string,
  lineFrom: number,
  inlineCodeRegions: readonly CodeRegion[],
): Array<{ from: number; to: number }> {
  const spans: Array<{ from: number; to: number }> = []
  let i = 0
  while (i < lineText.length - 1) {
    const absPos = lineFrom + i
    if (isOffsetInCodeRegion(absPos, inlineCodeRegions)) {
      i += 1
      continue
    }
    if (lineText[i] === '\\') {
      i = skipMarkdownEscape(lineText, i, lineText.length)
      continue
    }
    if (lineText[i] === '[' && lineText[i + 1] === '[') {
      const closed = scanPrimitiveClosingSpan(lineText, i, lineText.length)
      if (closed) {
        spans.push({ from: lineFrom + i, to: lineFrom + closed.fullEnd })
        i = closed.fullEnd
        continue
      }
      spans.push({ from: lineFrom + i, to: lineFrom + lineText.length })
      break
    }
    i += 1
  }
  return spans
}

function overlapsAny(
  from: number,
  to: number,
  spans: ReadonlyArray<{ from: number; to: number }>,
): boolean {
  for (const span of spans) {
    if (from < span.to && to > span.from) {
      return true
    }
  }
  return false
}

function isWordChar(ch: string | undefined): boolean {
  if (!ch) {
    return false
  }
  return /[\p{L}\p{N}]/u.test(ch)
}

function buildLivePreviewDecorations(view: EditorView): DecorationSet {
  const { state } = view
  const docText = state.doc.toString()
  if (docText.length === 0) {
    return Decoration.none
  }

  const codeRegions = findCodeRegions(docText)
  const fenceRegions = codeRegions.filter((r) => r.kind === 'fence')
  const inlineCodeRegions = codeRegions.filter((r) => r.kind === 'inline')

  const decorations: Range<Decoration>[] = []

  // 1. Decorate fenced code block lines (always monospace, zero hidden syntax inside)
  for (const fence of fenceRegions) {
    const startLine = state.doc.lineAt(fence.from)
    const endPos = Math.max(fence.from, Math.min(fence.to - 1, state.doc.length))
    const endLine = state.doc.lineAt(endPos)
    for (let ln = startLine.number; ln <= endLine.number; ln += 1) {
      const line = state.doc.line(ln)
      let cls = 'cm-erya-md-code-fence-line'
      if (fence.openLineFrom !== undefined && line.from === fence.openLineFrom) {
        cls += ' cm-erya-md-code-fence-open'
      } else if (fence.closeLineFrom !== undefined && line.from === fence.closeLineFrom) {
        cls += ' cm-erya-md-code-fence-close'
      }
      decorations.push(Decoration.line({ class: cls }).range(line.from))
    }
  }

  // 2. Decorate inline code spans (always monospace, zero primitive rendering inside)
  for (const inlineCode of inlineCodeRegions) {
    if (inlineCode.to > inlineCode.from) {
      decorations.push(
        Decoration.mark({
          class: 'cm-erya-md-inline-code',
          attributes: { 'data-erya-code': 'inline' },
        }).range(inlineCode.from, inlineCode.to),
      )
    }
  }

  // 3. Per-line block & inline Live Preview decorations outside code fences
  const lineCount = state.doc.lines
  for (let ln = 1; ln <= lineCount; ln += 1) {
    const line = state.doc.line(ln)
    if (isRangeInCodeRegion(line.from, Math.max(line.from + 1, line.to), fenceRegions)) {
      continue
    }

    const lineText = line.text
    const lineActive = selectionTouchesRange(state, line.from, line.to)
    let inlineScanStart = 0

    // Headings: # .. ######
    const headingMatch = /^(#{1,6})([ \t]+)(.*)$/.exec(lineText)
    if (headingMatch) {
      const level = headingMatch[1].length
      const markerEnd = line.from + headingMatch[1].length + headingMatch[2].length
      decorations.push(
        Decoration.line({
          class: `cm-erya-md-heading cm-erya-md-h${level}`,
          attributes: { 'data-md-heading': String(level) },
        }).range(line.from),
      )
      if (!lineActive && markerEnd > line.from) {
        decorations.push(Decoration.replace({}).range(line.from, markerEnd))
      } else if (markerEnd > line.from) {
        decorations.push(
          Decoration.mark({ class: 'cm-erya-md-syntax-marker' }).range(line.from, markerEnd),
        )
      }
      inlineScanStart = headingMatch[1].length + headingMatch[2].length
    } else {
      // Blockquotes: > ...
      const quoteMatch = /^([ \t]*>[ \t]?)/.exec(lineText)
      if (quoteMatch) {
        const markerEnd = line.from + quoteMatch[1].length
        decorations.push(
          Decoration.line({
            class: 'cm-erya-md-blockquote',
            attributes: { 'data-md-blockquote': 'true' },
          }).range(line.from),
        )
        if (!lineActive && markerEnd > line.from) {
          decorations.push(
            Decoration.replace({ widget: new QuoteBarWidget() }).range(line.from, markerEnd),
          )
        } else if (markerEnd > line.from) {
          decorations.push(
            Decoration.mark({ class: 'cm-erya-md-syntax-marker' }).range(line.from, markerEnd),
          )
        }
        inlineScanStart = quoteMatch[1].length
      } else {
        // Lists: - / * / + / 1.
        const unorderedMatch = /^([ \t]*)([-*+])([ \t]+)/.exec(lineText)
        const orderedMatch = !unorderedMatch ? /^([ \t]*)(\d+[.)])([ \t]+)/.exec(lineText) : null
        if (unorderedMatch) {
          const markerFrom = line.from + unorderedMatch[1].length
          const markerTo = markerFrom + unorderedMatch[2].length + unorderedMatch[3].length
          decorations.push(
            Decoration.line({
              class: 'cm-erya-md-list-item',
              attributes: { 'data-md-list': 'unordered' },
            }).range(line.from),
          )
          if (!lineActive) {
            decorations.push(
              Decoration.replace({ widget: new ListBulletWidget() }).range(markerFrom, markerTo),
            )
          } else {
            decorations.push(
              Decoration.mark({ class: 'cm-erya-md-syntax-marker' }).range(markerFrom, markerTo),
            )
          }
          inlineScanStart = unorderedMatch[0].length
        } else if (orderedMatch) {
          const markerFrom = line.from + orderedMatch[1].length
          const markerTo = markerFrom + orderedMatch[2].length + orderedMatch[3].length
          decorations.push(
            Decoration.line({
              class: 'cm-erya-md-list-item',
              attributes: { 'data-md-list': 'ordered' },
            }).range(line.from),
          )
          if (!lineActive) {
            decorations.push(
              Decoration.replace({ widget: new ListBulletWidget(orderedMatch[2]) }).range(
                markerFrom,
                markerTo,
              ),
            )
          } else {
            decorations.push(
              Decoration.mark({ class: 'cm-erya-md-syntax-marker' }).range(markerFrom, markerTo),
            )
          }
          inlineScanStart = orderedMatch[0].length
        }
      }
    }

    // Inline emphasis: **bold**, __bold__, ~~strike~~, *italic*, _italic_
    // (skipping code regions and [[...]] primitives; syntax reveal gated on lineActive)
    const excludedSpans = [
      ...inlineCodeRegions.filter((r) => r.from < line.to && r.to > line.from),
      ...findPrimitiveExclusionSpans(lineText, line.from, inlineCodeRegions),
    ]
    const consumedInline: Array<{ from: number; to: number }> = []
    const slice = lineText.slice(inlineScanStart)
    const baseOffset = line.from + inlineScanStart

    const patterns: Array<{
      regex: RegExp
      delimLen: number
      cls: string
      underscoreBoundary?: boolean
    }> = [
      { regex: /\*\*([^*\n]+?)\*\*/g, delimLen: 2, cls: 'cm-erya-md-strong' },
      { regex: /__([^_\n]+?)__/g, delimLen: 2, cls: 'cm-erya-md-strong', underscoreBoundary: true },
      { regex: /~~([^~\n]+?)~~/g, delimLen: 2, cls: 'cm-erya-md-strike' },
      { regex: /(?<!\*)\*([^*\n]+?)\*(?!\*)/g, delimLen: 1, cls: 'cm-erya-md-em' },
      {
        regex: /(?<!_)_([^_\n]+?)_(?!_)/g,
        delimLen: 1,
        cls: 'cm-erya-md-em',
        underscoreBoundary: true,
      },
    ]

    for (const pat of patterns) {
      pat.regex.lastIndex = 0
      let m: RegExpExecArray | null
      while ((m = pat.regex.exec(slice)) !== null) {
        const innerText = m[1]
        if (!innerText || /^\s/.test(innerText) || /\s$/.test(innerText)) {
          continue
        }
        const matchStart = m.index
        const matchEnd = m.index + m[0].length
        if (pat.underscoreBoundary) {
          const prevChar = matchStart > 0 ? slice[matchStart - 1] : lineText[inlineScanStart - 1]
          const nextChar = matchEnd < slice.length ? slice[matchEnd] : undefined
          if (isWordChar(prevChar) || isWordChar(nextChar)) {
            continue
          }
        }
        const fullFrom = baseOffset + matchStart
        const fullTo = baseOffset + matchEnd
        const innerFrom = fullFrom + pat.delimLen
        const innerTo = fullTo - pat.delimLen
        if (innerTo <= innerFrom) {
          continue
        }
        if (overlapsAny(fullFrom, fullTo, excludedSpans) || overlapsAny(fullFrom, fullTo, consumedInline)) {
          continue
        }
        consumedInline.push({ from: fullFrom, to: fullTo })
        decorations.push(Decoration.mark({ class: pat.cls }).range(innerFrom, innerTo))
        if (!lineActive) {
          decorations.push(Decoration.replace({}).range(fullFrom, innerFrom))
          decorations.push(Decoration.replace({}).range(innerTo, fullTo))
        } else {
          decorations.push(
            Decoration.mark({ class: 'cm-erya-md-syntax-marker' }).range(fullFrom, innerFrom),
          )
          decorations.push(
            Decoration.mark({ class: 'cm-erya-md-syntax-marker' }).range(innerTo, fullTo),
          )
        }
      }
    }
  }

  return Decoration.set(decorations, true)
}

export function createMarkdownLivePreview(): Extension {
  return ViewPlugin.fromClass(
    class {
      decorations: DecorationSet

      constructor(view: EditorView) {
        this.decorations = buildLivePreviewDecorations(view)
      }

      update(update: ViewUpdate): void {
        if (update.docChanged || update.selectionSet || update.viewportChanged) {
          this.decorations = buildLivePreviewDecorations(update.view)
        }
      }
    },
    {
      decorations: (v) => v.decorations,
    },
  )
}

export interface MarkdownViewModeController {
  compartment: Compartment
  initialExtension: (mode: EditorViewMode, renderedExtensions: Extension[]) => Extension
  reconfigure: (view: EditorView, mode: EditorViewMode, renderedExtensions: Extension[]) => void
}

/**
 * Compartment controller enabling zero-reconnect, zero-caret-loss, shared-undo-stack
 * toggling between Live Preview (`rendered`) and raw Markdown (`source`) modes.
 */
export function createMarkdownViewModeController(): MarkdownViewModeController {
  const compartment = new Compartment()
  return {
    compartment,
    initialExtension(mode: EditorViewMode, renderedExtensions: Extension[]): Extension {
      return compartment.of(mode === 'rendered' ? renderedExtensions : [])
    },
    reconfigure(view: EditorView, mode: EditorViewMode, renderedExtensions: Extension[]): void {
      view.dispatch({
        effects: compartment.reconfigure(mode === 'rendered' ? renderedExtensions : []),
      })
    },
  }
}

export const markdownLivePreviewTheme = EditorView.baseTheme({
  '.cm-erya-md-heading': {
    fontFamily: "'Chakra Petch', 'IBM Plex Sans', 'Noto Sans SC', sans-serif",
    fontWeight: '700',
    color: 'var(--erya-text-primary, #C2CCD9)',
  },
  '.cm-erya-md-h1': {
    fontSize: '1.35em',
    lineHeight: '1.35',
    borderBottom: '1px solid var(--erya-border-subtle, #222F42)',
    paddingBottom: '2px',
  },
  '.cm-erya-md-h2': {
    fontSize: '1.2em',
    lineHeight: '1.35',
  },
  '.cm-erya-md-h3': {
    fontSize: '1.08em',
    lineHeight: '1.4',
  },
  '.cm-erya-md-strong': {
    fontWeight: '700',
    color: 'var(--erya-text-primary, #D6E0EC)',
  },
  '.cm-erya-md-em': {
    fontStyle: 'italic',
  },
  '.cm-erya-md-strike': {
    textDecoration: 'line-through',
    color: 'var(--erya-sig-ash-withdrawn, #5C697A)',
  },
  '.cm-erya-md-syntax-marker': {
    color: 'var(--erya-text-muted, #8394A9)',
    opacity: '0.75',
  },
  '.cm-erya-md-blockquote': {
    borderLeft: '2px solid var(--erya-sig-tactical-ice, #4D7396)',
    paddingLeft: '8px',
    color: 'var(--erya-text-secondary, #8C9BAE)',
  },
  '.cm-erya-md-quote-bar': {
    color: 'var(--erya-sig-tactical-ice, #4D7396)',
    fontWeight: '600',
  },
  '.cm-erya-md-list-bullet': {
    color: 'var(--erya-sig-tactical-ice, #4D7396)',
    fontWeight: '700',
  },
  '.cm-erya-md-inline-code': {
    fontFamily: "'JetBrains Mono', 'IBM Plex Mono', monospace",
    fontSize: '0.92em',
    backgroundColor: 'rgba(18, 26, 38, 0.9)',
    border: '1px solid var(--erya-border-subtle, #222F42)',
    padding: '0 4px',
    color: '#A7C4DC',
  },
  '.cm-erya-md-code-fence-line': {
    fontFamily: "'JetBrains Mono', 'IBM Plex Mono', monospace",
    backgroundColor: 'rgba(15, 23, 34, 0.85)',
    color: '#9FB6CC',
  },
  '.cm-erya-md-code-fence-open, .cm-erya-md-code-fence-close': {
    color: 'var(--erya-text-muted, #8394A9)',
  },
})
