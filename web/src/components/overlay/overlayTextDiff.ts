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
  merged: OverlayDiffToken[]
}

export interface ParagraphDiff {
  index: number
  beforeIndex?: number
  afterIndex?: number
  before: string
  after: string
  kind: 'unchanged' | 'modified' | 'added' | 'deleted'
  inline: InlineTokenDiff
}

export interface DeletedParagraphGhost {
  paragraph: string
  beforeIndex: number
  insertionIndex: number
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
    .match(/\s+|[^\s，。！？；：、,.!?;:()（）\[\]【】"“”'‘’]+|[，。！？；：、,.!?;:()（）\[\]【】"“”'‘’]/g)
    ?.map((value) => ({ value, kind: /^\s+$/.test(value) ? 'space' : 'word' })) ?? []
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
  const merged: OverlayDiffToken[] = []
  let i = 0
  let j = 0
  while (i < before.length || j < after.length) {
    if (i < before.length && j < after.length && left[i] === right[j]) {
      const equal = { ...after[j], state: 'equal' as const }
      oldTokens.push({ ...before[i], state: 'equal' })
      newTokens.push(equal)
      merged.push(equal)
      i += 1
      j += 1
    } else if (j < after.length && (i === before.length || table[i + 1][j] < table[i][j + 1])) {
      const added = { ...after[j], state: 'added' as const }
      newTokens.push(added)
      merged.push(added)
      j += 1
    } else {
      const removed = { ...before[i], state: 'removed' as const }
      oldTokens.push(removed)
      merged.push(removed)
      i += 1
    }
  }
  return { before: oldTokens, after: newTokens, merged }
}

export function splitOverlayParagraphs(markdown: string): string[] {
  const normalized = markdown.replace(/\r\n/g, '\n')
  if (normalized.trim() === '') return []
  return normalized.split(/\n\s*\n/).filter((paragraph) => paragraph.trim() !== '')
}

/** Align equal paragraphs with LCS, then pair unmatched neighbors as modifications. */
export function diffOverlayText(beforeMarkdown: string, afterMarkdown: string): ParagraphDiff[] {
  const before = splitOverlayParagraphs(beforeMarkdown)
  const after = splitOverlayParagraphs(afterMarkdown)
  const table: number[][] = Array.from({ length: before.length + 1 }, () => Array(after.length + 1).fill(0))
  for (let i = before.length - 1; i >= 0; i -= 1) {
    for (let j = after.length - 1; j >= 0; j -= 1) {
      table[i][j] = before[i] === after[j] ? table[i + 1][j + 1] + 1 : Math.max(table[i + 1][j], table[i][j + 1])
    }
  }
  const aligned: Array<{ before?: { text: string; index: number }; after?: { text: string; index: number } }> = []
  let i = 0
  let j = 0
  while (i < before.length || j < after.length) {
    if (i < before.length && j < after.length && before[i] === after[j]) {
      aligned.push({ before: { text: before[i], index: i }, after: { text: after[j], index: j } })
      i += 1
      j += 1
      continue
    }
    const oldStart = i
    const newStart = j
    while (i < before.length || j < after.length) {
      if (i < before.length && j < after.length && before[i] === after[j]) break
      if (i < before.length && (j === after.length || table[i + 1][j] >= table[i][j + 1])) i += 1
      else if (j < after.length) j += 1
      else break
    }
    const oldGap = before.slice(oldStart, i).map((text, offset) => ({ text, index: oldStart + offset }))
    const newGap = after.slice(newStart, j).map((text, offset) => ({ text, index: newStart + offset }))
    const paired = Math.min(oldGap.length, newGap.length)
    for (let offset = 0; offset < paired; offset += 1) aligned.push({ before: oldGap[offset], after: newGap[offset] })
    for (let offset = paired; offset < oldGap.length; offset += 1) aligned.push({ before: oldGap[offset] })
    for (let offset = paired; offset < newGap.length; offset += 1) aligned.push({ after: newGap[offset] })
  }
  return aligned.map((pair) => {
    const oldText = pair.before?.text ?? ''
    const newText = pair.after?.text ?? ''
    const kind = pair.before === undefined ? 'added' : pair.after === undefined ? 'deleted' : oldText === newText ? 'unchanged' : 'modified'
    return {
      index: pair.before?.index ?? pair.after?.index ?? 0,
      beforeIndex: pair.before?.index,
      afterIndex: pair.after?.index,
      before: oldText,
      after: newText,
      kind,
      inline: diffInlineTokens(oldText, newText),
    }
  })
}

export const alignParagraphs = diffOverlayText
export const diffOverlayMarkdown = diffOverlayText

/**
 * Pair each deleted baseline paragraph with the insertion index implied by the
 * aligned neighbors that remain in the current document.
 */
export function deletedParagraphGhosts(beforeMarkdown: string, afterMarkdown: string): DeletedParagraphGhost[] {
  const diff = diffOverlayText(beforeMarkdown, afterMarkdown)
  const nextAfterIndexes = new Array<number>(diff.length).fill(-1)
  let nextAfterIndex = -1
  for (let index = diff.length - 1; index >= 0; index -= 1) {
    nextAfterIndexes[index] = nextAfterIndex
    if (diff[index].afterIndex !== undefined) nextAfterIndex = diff[index].afterIndex as number
  }

  const ghosts: DeletedParagraphGhost[] = []
  let lastAfterIndex = -1
  for (let index = 0; index < diff.length; index += 1) {
    const item = diff[index]
    if (item.afterIndex !== undefined) {
      lastAfterIndex = item.afterIndex
      continue
    }
    if (item.kind !== 'deleted') continue
    const insertionIndex = lastAfterIndex >= 0
      ? lastAfterIndex + 1
      : nextAfterIndexes[index] >= 0 ? nextAfterIndexes[index] : 0
    ghosts.push({
      paragraph: item.before,
      beforeIndex: item.beforeIndex ?? item.index,
      insertionIndex,
    })
  }
  return ghosts
}

/** Merge deleted ghosts while keeping one entry per deleted paragraph occurrence. */
export function mergeDeletedParagraphGhosts(
  primary: readonly DeletedParagraphGhost[],
  secondary: readonly DeletedParagraphGhost[],
): DeletedParagraphGhost[] {
  const merged = [...primary]
  const remaining = new Map<string, number>()
  for (const ghost of primary) {
    remaining.set(ghost.paragraph, (remaining.get(ghost.paragraph) ?? 0) + 1)
  }
  for (const ghost of secondary) {
    const count = remaining.get(ghost.paragraph) ?? 0
    if (count > 0) remaining.set(ghost.paragraph, count - 1)
    else merged.push(ghost)
  }
  return merged
}

export function restoreParagraph(_current: string, baseline: string): string {
  return baseline
}

export function restoreDeletedParagraph(paragraphs: readonly string[], index: number, restored = ''): string[] {
  const next = [...paragraphs]
  const safeIndex = Math.max(0, Math.min(index, next.length))
  next.splice(safeIndex, 0, restored)
  return next
}

/** Return the deleted paragraph texts in display order from a paragraph diff. */
export function deletedParagraphsFromDiff(paragraphs: readonly ParagraphDiff[]): string[] {
  return paragraphs.filter((item) => item.kind === 'deleted').map((item) => item.before)
}

export const restoreDeletedBlock = restoreDeletedParagraph

export const tokenizeMarkdown = tokenizeEryaText
export const diffParagraph = diffInlineTokens
export const restoreDeletedSection = restoreDeletedParagraph
