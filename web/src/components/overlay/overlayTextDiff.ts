/** A token is either ordinary text or one complete Erya primitive capsule. */
export interface OverlayTextToken {
  value: string
  kind: 'word' | 'capsule' | 'space'
}

export type DiffTokenState = 'equal' | 'added' | 'removed'

export interface OverlayDiffToken extends OverlayTextToken {
  state: DiffTokenState
}

export interface InlineTokenDiff {
  before: OverlayDiffToken[]
  after: OverlayDiffToken[]
}

export interface ParagraphDiff {
  index: number
  before: string
  after: string
  kind: 'unchanged' | 'modified' | 'added' | 'deleted'
  inline: InlineTokenDiff
}

const PRIMITIVE = /\[\[[^\]\r\n]+\]\]/g

/**
 * Split text without ever splitting an Erya primitive (for example
 * `[[claim:clm-1|a claim]]`) into separate words.
 */
export function tokenizeEryaText(text: string): OverlayTextToken[] {
  const tokens: OverlayTextToken[] = []
  let cursor = 0
  for (const match of text.matchAll(PRIMITIVE)) {
    const start = match.index ?? 0
    if (start > cursor) tokens.push(...tokenizePlainText(text.slice(cursor, start)))
    tokens.push({ value: match[0], kind: 'capsule' })
    cursor = start + match[0].length
  }
  if (cursor < text.length) tokens.push(...tokenizePlainText(text.slice(cursor)))
  return tokens
}

function tokenizePlainText(text: string): OverlayTextToken[] {
  return text
    .split(/(\s+)/)
    .filter(Boolean)
    .map((value) => ({ value, kind: /^\s+$/.test(value) ? 'space' : 'word' }))
}

function comparable(tokens: OverlayTextToken[]): string[] {
  return tokens.map((token) => token.value)
}

/** A small LCS diff keeps unchanged words aligned and treats capsules atomically. */
export function diffInlineTokens(beforeText: string, afterText: string): InlineTokenDiff {
  const before = tokenizeEryaText(beforeText)
  const after = tokenizeEryaText(afterText)
  const left = comparable(before)
  const right = comparable(after)
  const table: number[][] = Array.from({ length: left.length + 1 }, () => Array(right.length + 1).fill(0))
  for (let i = left.length - 1; i >= 0; i -= 1) {
    for (let j = right.length - 1; j >= 0; j -= 1) {
      table[i][j] = left[i] === right[j] ? table[i + 1][j + 1] + 1 : Math.max(table[i + 1][j], table[i][j + 1])
    }
  }
  const oldTokens: OverlayDiffToken[] = []
  const newTokens: OverlayDiffToken[] = []
  let i = 0
  let j = 0
  while (i < before.length || j < after.length) {
    if (i < before.length && j < after.length && left[i] === right[j]) {
      oldTokens.push({ ...before[i], state: 'equal' })
      newTokens.push({ ...after[j], state: 'equal' })
      i += 1
      j += 1
    } else if (j < after.length && (i === before.length || table[i][j + 1] >= table[i + 1][j])) {
      newTokens.push({ ...after[j], state: 'added' })
      j += 1
    } else {
      oldTokens.push({ ...before[i], state: 'removed' })
      i += 1
    }
  }
  return { before: oldTokens, after: newTokens }
}

export function splitOverlayParagraphs(markdown: string): string[] {
  return markdown.replace(/\r\n/g, '\n').split(/\n\s*\n/).filter((paragraph, index, all) => paragraph !== '' || all.length === 1 || index < all.length - 1)
}

/** Align paragraphs by position; trailing paragraphs become additions/deletions. */
export function diffOverlayText(beforeMarkdown: string, afterMarkdown: string): ParagraphDiff[] {
  const before = splitOverlayParagraphs(beforeMarkdown)
  const after = splitOverlayParagraphs(afterMarkdown)
  const length = Math.max(before.length, after.length)
  return Array.from({ length }, (_, index) => {
    const oldText = before[index] ?? ''
    const newText = after[index] ?? ''
    const kind = oldText === '' && newText !== ''
      ? 'added'
      : oldText !== '' && newText === ''
        ? 'deleted'
        : oldText === newText ? 'unchanged' : 'modified'
    return { index, before: oldText, after: newText, kind, inline: diffInlineTokens(oldText, newText) }
  })
}

export const alignParagraphs = diffOverlayText
export const diffOverlayMarkdown = diffOverlayText

export function restoreParagraph(_current: string, baseline: string): string {
  return baseline
}

export function restoreDeletedParagraph(paragraphs: readonly string[], index: number, restored = ''): string[] {
  const next = [...paragraphs]
  const safeIndex = Math.max(0, Math.min(index, next.length))
  next.splice(safeIndex, 0, restored)
  return next
}

export const restoreDeletedBlock = restoreDeletedParagraph

export const tokenizeMarkdown = tokenizeEryaText
export const diffParagraph = diffInlineTokens
export const restoreDeletedSection = restoreDeletedParagraph
