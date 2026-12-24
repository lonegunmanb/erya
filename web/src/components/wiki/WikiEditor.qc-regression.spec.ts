import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../../api/client'
import { resetSessionState, sessionState } from '../../api/session'
import type { UserDraft, WikiDocument, WikiProposal, WikiPutResp } from '../../api/wiki'
import { resetTelemetryState } from '../../stores/telemetry'
import InlineCommentThread from './InlineCommentThread.vue'
import {
  ENTITY_ID,
  FakeWikiApi,
  QIMING_HIT,
  SPACE_PATH,
  baseWiki,
  cleanupMounted,
  makeComment,
  makeDocument,
  makeProposal,
  mountEditor,
  ontologyResponse,
  pressTab,
  searchHit,
  trackMounted,
  typeIntoEditor,
} from './editorTestHarness'

const docFixture = (content: string, overrides: Record<string, unknown> = {}) =>
  makeDocument(content, overrides) as unknown as WikiDocument
const proposalFixture = (content: string, overrides: Record<string, unknown> = {}) =>
  makeProposal(content, overrides) as unknown as WikiProposal
const draftFixture = (contentMarkdown: string, summary: string) =>
  ({
    entity_id: ENTITY_ID,
    content_markdown: contentMarkdown,
    summary,
    updated_at: '2026-01-01T00:00:00Z',
    owner_user_id: 'user:alice',
  }) as UserDraft
import {
  canSpaceReferenceObject,
  chooseHydratedDraft,
  clearLocalDraft,
  currentDraftPrincipal,
  detectRemovedAnchors,
  diffLines,
  foldDiffRows,
  formatRelation,
  importAliasMap,
  localDraftKey,
  offsetForLineCol,
  parseBoundAnchors,
  predicatesFromQueryResponse,
  readLocalDraft,
  saveLocalDraft,
} from './editor'
import { parseWikiMarkdown, renderWikiMarkdown } from './markdown'

beforeEach(() => {
  resetSessionState()
  resetTelemetryState()
  localStorage.clear()
})

afterEach(() => {
  cleanupMounted()
  resetSessionState()
  resetTelemetryState()
  localStorage.clear()
  vi.restoreAllMocks()
})

function textareaValue(wrapper: ReturnType<typeof mountEditor>): string {
  return (wrapper.get('[data-testid="wiki-editor-textarea"]').element as HTMLTextAreaElement)
    .value
}

function textareaElement(wrapper: ReturnType<typeof mountEditor>): HTMLTextAreaElement {
  return wrapper.get('[data-testid="wiki-editor-textarea"]').element as HTMLTextAreaElement
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function setSession(identityId: string): void {
  resetSessionState()
  sessionState.authenticated = true
  sessionState.identityId = identityId
  sessionState.principalKind = 'USER'
}

async function openRelationPanel(
  wrapper: ReturnType<typeof mountEditor>,
  keyword = '启明',
): Promise<void> {
  await typeIntoEditor(wrapper, `@${keyword}`)
  await pressTab(wrapper)
  await wrapper.get('[data-testid="object-result-ent:qiming"]').trigger('click')
  await wrapper.get('[data-testid="mode-relation"]').trigger('click')
  await flushPromises()
}

describe('Slice 048 QC regression: pure editor helpers', () => {
  it('QC-027 relation phrase round-trips as one literal text field', () => {
    const phrases = [
      '引用 [[示例]] 与 a\\b|c',
      '以反斜杠结尾\\',
      '含]右括号|竖线',
      '普通短语',
    ]
    for (const phrase of phrases) {
      const source = formatRelation({
        predicate: 'partners',
        targetId: 'org:lab',
        direction: '->',
        phrase,
      })
      const parsed = parseWikiMarkdown(source, { partners: 2 })
      expect(parsed.diagnostics).toEqual([])
      expect(parsed.primitives).toHaveLength(1)
      expect(parsed.primitives[0].kind).toBe('rel')
      expect(parsed.primitives[0].text).toBe(phrase)
      expect(parsed.primitives[0].raw).toBe(source)
    }
  })

  it('QC-011 round-trips dotted principal/entity tuples, keeps distinct tuples apart, and ignores legacy keys', () => {
    const prefix = 'erya.wiki.draft.'
    const firstKey = localDraftKey('page.c', 'user:a.b')
    const secondKey = localDraftKey('b.page.c', 'user:a')
    expect(secondKey).not.toBe(firstKey)
    expect(JSON.parse(decodeURIComponent(firstKey.slice(prefix.length)))).toEqual([
      'user:a.b',
      'page.c',
    ])
    expect(JSON.parse(decodeURIComponent(secondKey.slice(prefix.length)))).toEqual([
      'user:a',
      'b.page.c',
    ])

    setSession('user:a.b')
    expect(saveLocalDraft('page.c', 'user:a.b draft', 'dot principal', { unsynced: true })).toBe(
      true,
    )
    setSession('user:a')
    expect(readLocalDraft('b.page.c')).toBeNull()
    expect(saveLocalDraft('b.page.c', 'user:a draft', 'dot entity', { unsynced: true })).toBe(true)
    expect(readLocalDraft('b.page.c')?.content_markdown).toBe('user:a draft')
    setSession('user:a.b')
    expect(readLocalDraft('page.c')?.content_markdown).toBe('user:a.b draft')
    clearLocalDraft('page.c', 'user:a.b')
    localStorage.setItem(
      'erya.wiki.draft.user:a.b.page.c',
      JSON.stringify({
        entity_id: 'page.c',
        content_markdown: 'legacy ambiguous',
        summary: 'legacy',
        updated_at: '2026-01-01T00:00:00Z',
      }),
    )
    expect(readLocalDraft('page.c', 'user:a.b')).toBeNull()
    setSession('user:a')
    expect(readLocalDraft('b.page.c')?.content_markdown).toBe('user:a draft')
  })

  it('QC-005 only parsed primitives count as real bindings and incomplete syntax is not empty', () => {
    const realClaim =
      '[[claim:funded(self, org:lab)#clm:clm-1@obs:o-doc|接受资助]]'
    const inlineSample =
      '`[[claim:funded(self, org:lab)#clm:clm-sample@obs:o-doc|示例]]`'
    const fencedSample =
      '```\n[[claim:funded(self, org:lab)#clm:clm-fence@obs:o-doc|示例]]\n```'
    const before = `${realClaim}\n\n${inlineSample}\n\n${fencedSample}`
    const parsed = parseBoundAnchors(before)
    expect(parsed.incomplete).toBe(false)
    expect(parsed.anchors.claims).toEqual(['clm-1'])
    expect(parsed.anchors.links).toEqual([])

    // Literal copies in code must never suppress removal of a real binding.
    const after = `\`[[claim:funded(self, org:lab)#clm:clm-1@obs:o-doc|示例]]\`\n\n${fencedSample}`
    expect(detectRemovedAnchors(before, after).claims).toEqual(['clm-1'])

    // Sample-only text never fabricates a retraction candidate.
    expect(detectRemovedAnchors(inlineSample, fencedSample).claims).toEqual([])

    // Incomplete syntax must not be treated as an empty anchor set.
    const incomplete = parseBoundAnchors('[[claim:broken')
    expect(incomplete.incomplete).toBe(true)
    expect(detectRemovedAnchors(before, '[[claim:broken')).toEqual({
      claims: [],
      links: [],
    })
  })

  it('QC-023 large documents use bounded diff memory and fold unchanged spans', () => {
    const before = Array.from({ length: 3000 }, (_, i) => `line ${i}`).join('\n')
    const after = before.replace('line 1500', 'line 1500 changed')

    const t0 = performance.now()
    const rows = diffLines(before, after)
    expect(performance.now() - t0).toBeLessThan(1000)
    expect(rows).toHaveLength(3001)
    expect(rows.filter((row) => row.kind === 'removed')).toHaveLength(1)
    expect(rows.filter((row) => row.kind === 'added')).toHaveLength(1)

    const sameRows = diffLines(before, before)
    expect(sameRows).toHaveLength(3000)
    expect(sameRows.every((row) => row.kind === 'same')).toBe(true)

    const folded = foldDiffRows(rows, 2)
    expect(folded.some((row) => row.kind === 'fold')).toBe(true)
    expect(folded.filter((row) => row.kind === 'fold').length).toBeGreaterThan(0)
    expect(folded.length).toBeLessThan(rows.length)

    const bigA = Array.from({ length: 1200 }, (_, i) => `alpha ${i}`).join('\n')
    const bigB = Array.from({ length: 1200 }, (_, i) => `beta ${i}`).join('\n')
    const t1 = performance.now()
    const bigRows = diffLines(bigA, bigB)
    expect(performance.now() - t1).toBeLessThan(2000)
    expect(bigRows).toHaveLength(2400)
    expect(bigRows[0].kind).toBe('removed')
    expect(bigRows[2399].kind).toBe('added')
  })

  it('QC-004/QC-022 predicates apply import aliases, binary entity roles and visibility', () => {
    const local = ontologyResponse(SPACE_PATH, [
      { name: 'partners' },
      { name: 'leads', roles: [{ name: 'source', entity_kind: 'ent' }] },
      {
        name: 'score',
        roles: [
          { name: 'source', entity_kind: 'ent' },
          { name: 'target', entity_kind: 'string' },
        ],
      },
      { name: 'oldRel', lifecycle: 'DEPRECATED' },
    ])
    expect(predicatesFromQueryResponse(SPACE_PATH, local).map((o) => o.name)).toEqual([
      'partners',
    ])

    const imported = ontologyResponse('/org/imp', [
      { name: 'funded', visibility: 'PUBLIC', origin_space: '/org/imp' },
      { name: 'secretRel', visibility: 'PRIVATE', origin_space: '/org/imp' },
      { name: 'internalRel', visibility: 'INTERNAL', origin_space: '/org/imp' },
    ])
    const aliasMap = importAliasMap({
      space_path: '/org/imp',
      predicate_aliases: [{ from: 'funded', to: 'sponsored' }],
    })
    expect(aliasMap).toEqual({ funded: 'sponsored' })
    const options = predicatesFromQueryResponse('/org/imp', imported, {
      aliasMap,
      canReference: (raw) =>
        canSpaceReferenceObject(
          SPACE_PATH,
          '/org/imp',
          'PUBLIC',
          raw.visibility ?? 'PUBLIC',
        ),
    })
    expect(options.map((o) => o.name)).toEqual(['sponsored'])
    expect(options[0].definitionSpace).toBe('/org/imp')

    expect(canSpaceReferenceObject(SPACE_PATH, '/org/imp', 'PUBLIC', 'PUBLIC')).toBe(true)
    expect(canSpaceReferenceObject(SPACE_PATH, '/org/imp', 'PUBLIC', 'PRIVATE')).toBe(false)
    expect(canSpaceReferenceObject(SPACE_PATH, '/org/imp', 'PUBLIC', 'INTERNAL')).toBe(false)
    expect(canSpaceReferenceObject('/org/imp/sub', '/org/imp', 'PUBLIC', 'INTERNAL')).toBe(true)
  })

  it('QC-011/QC-012 drafts are principal-namespaced and choose the newest rescue', () => {
    setSession('user:alice')
    const alicePrincipal = currentDraftPrincipal()
    expect(saveLocalDraft(ENTITY_ID, 'alice secret', 'alice summary')).toBe(true)
    expect(readLocalDraft(ENTITY_ID)?.content_markdown).toBe('alice secret')

    setSession('user:bob')
    expect(currentDraftPrincipal()).not.toBe(alicePrincipal)
    expect(readLocalDraft(ENTITY_ID)).toBeNull()
    clearLocalDraft(ENTITY_ID)
    setSession('user:alice')
    expect(readLocalDraft(ENTITY_ID)?.content_markdown).toBe('alice secret')
    expect(localStorage.getItem(localDraftKey(ENTITY_ID, alicePrincipal))).not.toBeNull()

    const chosen = chooseHydratedDraft(
      {
        source: 'server',
        content_markdown: 'older server',
        summary: 'server',
        updated_at: '2020-01-01T00:00:00Z',
      },
      {
        source: 'local',
        content_markdown: 'newer local',
        summary: 'local',
        updated_at: '2026-01-01T00:00:00Z',
        unsynced: true,
      },
    )
    expect(chosen.chosen?.source).toBe('local')
    expect(chosen.chosen?.content_markdown).toBe('newer local')
    expect(chosen.divergent?.content_markdown).toBe('older server')

    const empty = chooseHydratedDraft(
      {
        source: 'server',
        content_markdown: '',
        summary: '清空草稿',
        updated_at: '2026-01-01T00:00:00Z',
      },
      null,
    )
    expect(empty.chosen?.content_markdown).toBe('')
  })

  it('QC-014 maps rune columns to UTF-16 textarea offsets after emoji', () => {
    const text = '# 标题\n\n😀abX'
    const offset = offsetForLineCol(text, 3, 4)
    expect(offset).toBe(10)
    expect(text.slice(offset, offset + 1)).toBe('X')
  })
})

describe('Slice 048 QC regression: editor views, navigation and insertion', () => {
  it('QC-001 shows revision markers beside source lines and navigates mapped targets after nextTick', async () => {
    const api = new FakeWikiApi()
    const original = baseWiki().content_markdown
    const removedParagraph =
      '启明计划由前沿实验室发起，声明 [[claim:funded(self, org:lab)#clm:clm-1@obs:o-doc|接受资助]]。'
    const insertedLines = ['补充甲', '补充乙', '补充丙']
    const changed = original
      .replace('## 概述', `${insertedLines.join('\n')}\n\n## 概述`)
      .replace(`${removedParagraph}\n\n`, '')
    const originalLines = original.split('\n')
    const changedLines = changed.split('\n')
    const h2Line = changedLines.findIndex((line) => line === '## 概述') + 1
    const removedLine = originalLines.findIndex((line) => line === removedParagraph) + 1
    const expectedH2Offset = offsetForLineCol(changed, h2Line, 1)
    const expectedRemovedOffset = offsetForLineCol(original, removedLine, 1)

    const assertMarkerAssociation = (wrapper: ReturnType<typeof mountEditor>) => {
      const markers = wrapper.findAll('[data-testid^="context-marker-"]')
      expect(markers.length).toBeGreaterThan(0)
      for (const marker of markers) {
        const source = marker.attributes('data-source')
        const line = Number(marker.attributes('data-line'))
        const text = marker.attributes('data-line-text') ?? ''
        const sourceLines = source === 'base' ? originalLines : changedLines
        expect(sourceLines[line - 1]).toBe(text)
      }
      return markers
    }

    const wrapper = mountEditor(api)
    await flushPromises()
    await typeIntoEditor(wrapper, changed)
    const markers = assertMarkerAssociation(wrapper)
    expect(
      markers.some(
        (marker) =>
          marker.attributes('data-source') === 'editor' &&
          marker.attributes('data-line-text') === '补充甲',
      ),
    ).toBe(true)
    expect(
      markers.some(
        (marker) =>
          marker.attributes('data-source') === 'base' &&
          marker.attributes('data-line-text') === removedParagraph,
      ),
    ).toBe(true)
    expect(wrapper.find('[data-testid="editor-context-diff"]').exists()).toBe(false)

    await wrapper.get('[data-testid="editor-view-changes"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="editor-changes-view"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="diff-fold-row"]').exists()).toBe(true)
    const changeRows = wrapper.findAll('[data-testid^="changes-diff-row-"]')
    expect(changeRows.length).toBeLessThan(diffLines(original, changed).length)
    expect(wrapper.get('[data-testid="editor-changes-view"]').text()).toContain('补充甲')

    // Clicking an unchanged H2 in Changes selects its exact source line after nextTick.
    const outline = wrapper
      .findAll('[data-testid^="outline-item-"]')
      .find((item) => item.text().includes('概述'))
    expect(outline).toBeTruthy()
    await outline!.find('button').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="wiki-editor-textarea"]').exists()).toBe(true)
    expect(textareaElement(wrapper).selectionStart).toBe(expectedH2Offset)
    expect(
      textareaElement(wrapper).value.slice(
        textareaElement(wrapper).selectionStart,
        textareaElement(wrapper).selectionEnd,
      ),
    ).toBe('## 概述')

    // Clicking the deletion in Changes lands on the exact removed base line.
    await wrapper.get('[data-testid="editor-view-changes"]').trigger('click')
    await flushPromises()
    const deletionNav = wrapper
      .findAll('[data-testid^="change-nav-item-"]')
      .find(
        (item) =>
          item.attributes('data-source') === 'base' &&
          item.text().includes(removedParagraph),
      )
    expect(deletionNav).toBeTruthy()
    await deletionNav!.trigger('click')
    await flushPromises()
    const baseLine = wrapper.get(`[data-testid="base-source-line-${removedLine}"]`)
    expect(baseLine.attributes('data-line-text')).toBe(removedParagraph)
    expect(baseLine.find('[data-testid="navigation-selection"]').text()).toBe(removedParagraph)

    // Preview outline and deletion navigation also map to exact destination lines.
    await wrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    const previewOutline = wrapper
      .findAll('[data-testid^="outline-item-"]')
      .find((item) => item.text().includes('概述'))
    expect(previewOutline).toBeTruthy()
    await previewOutline!.find('button').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="wiki-editor-textarea"]').exists()).toBe(true)
    expect(textareaElement(wrapper).selectionStart).toBe(expectedH2Offset)
    await wrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    const previewDeletion = wrapper
      .findAll('[data-testid^="change-nav-item-"]')
      .find(
        (item) =>
          item.attributes('data-source') === 'base' &&
          item.text().includes(removedParagraph),
      )
    expect(previewDeletion).toBeTruthy()
    await previewDeletion!.trigger('click')
    await flushPromises()
    expect(
      wrapper.get(`[data-testid="base-source-line-${removedLine}"]`).attributes('data-line-text'),
    ).toBe(removedParagraph)

    // A proposal distinct from the editor buffer maps additions to proposal lines and
    // deletions to base lines, never to the live editor textarea.
    const proposalApi = new FakeWikiApi()
    const proposalWrapper = mountEditor(proposalApi, {
      proposalId: 'prop-qc-001',
      proposalMarkdown: changed,
      proposalBaseMarkdown: original,
      proposalBaseVersion: 1,
    })
    await flushPromises()
    const proposalMarkers = assertMarkerAssociation(proposalWrapper)
    expect(
      proposalMarkers.some(
        (marker) =>
          marker.attributes('data-source') === 'proposal' &&
          marker.attributes('data-line-text') === '补充乙',
      ),
    ).toBe(true)
    expect(proposalWrapper.get('[data-testid="review-source-view"]').attributes('data-source')).toBe(
      'proposal',
    )
    const proposalOutline = proposalWrapper
      .findAll('[data-testid^="outline-item-"]')
      .find((item) => item.text().includes('概述'))
    expect(proposalOutline).toBeTruthy()
    await proposalOutline!.find('button').trigger('click')
    await flushPromises()
    const proposalH2 = proposalWrapper.get(`[data-testid="proposal-source-line-${h2Line}"]`)
    expect(proposalH2.attributes('data-line-text')).toBe('## 概述')
    expect(proposalH2.find('[data-testid="navigation-selection"]').text()).toBe('## 概述')
    expect(proposalWrapper.find('[data-testid="wiki-editor-textarea"]').exists()).toBe(false)

    await proposalWrapper.get('[data-testid="editor-view-changes"]').trigger('click')
    await flushPromises()
    const proposalDeletion = proposalWrapper
      .findAll('[data-testid^="change-nav-item-"]')
      .find(
        (item) =>
          item.attributes('data-source') === 'base' &&
          item.text().includes(removedParagraph),
      )
    expect(proposalDeletion).toBeTruthy()
    await proposalDeletion!.trigger('click')
    await flushPromises()
    const proposalBaseLine = proposalWrapper.get(
      `[data-testid="base-source-line-${removedLine}"]`,
    )
    expect(proposalBaseLine.attributes('data-line-text')).toBe(removedParagraph)
    expect(proposalBaseLine.find('[data-testid="navigation-selection"]').text()).toBe(
      removedParagraph,
    )
    expect(proposalBaseLine.attributes('data-source')).toBe('base')
    expect(proposalWrapper.find('[data-testid="wiki-editor-textarea"]').exists()).toBe(false)

    // Preview navigation for a proposal distinct from the editor buffer still maps
    // additions to proposal lines and deletions to base lines.
    await proposalWrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    const proposalPreviewOutline = proposalWrapper
      .findAll('[data-testid^="outline-item-"]')
      .find((item) => item.text().includes('概述'))
    expect(proposalPreviewOutline).toBeTruthy()
    await proposalPreviewOutline!.find('button').trigger('click')
    await flushPromises()
    const proposalPreviewH2 = proposalWrapper.get(`[data-testid="proposal-source-line-${h2Line}"]`)
    expect(proposalPreviewH2.find('[data-testid="navigation-selection"]').text()).toBe('## 概述')
    await proposalWrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    const proposalPreviewDeletion = proposalWrapper
      .findAll('[data-testid^="change-nav-item-"]')
      .find(
        (item) =>
          item.attributes('data-source') === 'base' &&
          item.text().includes(removedParagraph),
      )
    expect(proposalPreviewDeletion).toBeTruthy()
    await proposalPreviewDeletion!.trigger('click')
    await flushPromises()
    const proposalPreviewBaseLine = proposalWrapper.get(
      `[data-testid="base-source-line-${removedLine}"]`,
    )
    expect(proposalPreviewBaseLine.attributes('data-line-text')).toBe(removedParagraph)
    expect(proposalPreviewBaseLine.find('[data-testid="navigation-selection"]').text()).toBe(
      removedParagraph,
    )
    expect(proposalPreviewBaseLine.attributes('data-source')).toBe('base')
    void expectedRemovedOffset
  })

  it('QC-003 opens an in-place focused picker from @+Tab and toolbar, preserves normal Tab, and restores focus on Escape', async () => {
    const api = new FakeWikiApi({ search: async () => ({ hits: [QIMING_HIT] }) })
    const wrapper = mountEditor(api)
    await flushPromises()

    // Offset zero must not be treated as EOF.
    await typeIntoEditor(wrapper, '@')
    const textarea = textareaElement(wrapper)
    textarea.setSelectionRange(0, 0)
    await pressTab(wrapper)
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(false)
    expect(textareaValue(wrapper)).toBe('@')

    // Normal Tab elsewhere is preserved.
    await typeIntoEditor(wrapper, 'plain text')
    textareaElement(wrapper).setSelectionRange(10, 10)
    await pressTab(wrapper)
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(false)

    // Valid @keyword near the top opens and focuses a visible in-place picker.
    await typeIntoEditor(wrapper, 'intro\n@启明')
    textareaElement(wrapper).setSelectionRange(9, 9)
    await pressTab(wrapper)
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="popover-anchor"]').exists()).toBe(true)
    const popoverStyle =
      wrapper.get('[data-testid="insert-object-popover"]').attributes('style') ?? ''
    expect(popoverStyle).toContain('position: fixed')
    expect(popoverStyle).toContain('top:')
    expect(popoverStyle).toContain('left:')
    expect(wrapper.get('[data-testid="popover-anchor"]').attributes('style') ?? '').not.toContain(
      'top:',
    )
    expect(document.activeElement).toBe(
      wrapper.get('[data-testid="object-search-input"]').element,
    )

    // Escape keeps the original text and restores focus to the textarea.
    await wrapper.get('[data-testid="insert-object-popover"]').trigger('keydown', {
      key: 'Escape',
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(false)
    expect(textareaValue(wrapper)).toBe('intro\n@启明')
    expect(document.activeElement).toBe(textareaElement(wrapper))

    // Toolbar opens the picker from Changes and Final Preview.
    await wrapper.get('[data-testid="editor-view-changes"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="insert-object-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(true)
    expect(document.activeElement).toBe(
      wrapper.get('[data-testid="object-search-input"]').element,
    )
    await wrapper.get('[data-testid="insert-object-popover"]').trigger('keydown', {
      key: 'Escape',
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(false)

    await wrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="insert-object-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(true)
    expect(document.activeElement).toBe(
      wrapper.get('[data-testid="object-search-input"]').element,
    )
  })

  it('QC-003 anchors wrapped-line caret hint and picker in a narrow scrolled layout without layout shift', async () => {
    const originalOffsetTop = Object.getOwnPropertyDescriptor(
      HTMLElement.prototype,
      'offsetTop',
    )
    const originalOffsetLeft = Object.getOwnPropertyDescriptor(
      HTMLElement.prototype,
      'offsetLeft',
    )
    const originalInnerWidth = Object.getOwnPropertyDescriptor(window, 'innerWidth')
    const originalInnerHeight = Object.getOwnPropertyDescriptor(window, 'innerHeight')
    const stylePx = (style: string, prop: string): number => {
      const match = style.match(new RegExp(`${prop}:\\s*(-?[0-9.]+)px`))
      expect(match).toBeTruthy()
      return Number(match![1])
    }
    try {
      Object.defineProperty(window, 'innerWidth', { configurable: true, value: 320 })
      Object.defineProperty(window, 'innerHeight', { configurable: true, value: 480 })
      // The textarea mirror's zero-width marker reports the caret on a wrapped line.
      Object.defineProperty(HTMLElement.prototype, 'offsetTop', {
        configurable: true,
        get(this: HTMLElement) {
          return this.textContent === '\u200b' ? 76 : 0
        },
      })
      Object.defineProperty(HTMLElement.prototype, 'offsetLeft', {
        configurable: true,
        get(this: HTMLElement) {
          return this.textContent === '\u200b' ? 42 : 0
        },
      })

      const api = new FakeWikiApi({ search: async () => ({ hits: [QIMING_HIT] }) })
      const wrapper = mountEditor(api)
      await flushPromises()
      const longWrappedLine =
        '这是一段足够长的首行内容，它会在窄宽度编辑器中自动折成多行显示，用于验证镜像测量。'
      const content = `${longWrappedLine}\n@启明`
      await typeIntoEditor(wrapper, content)
      const textarea = textareaElement(wrapper)
      let scrollTopValue = 80
      let scrollLeftValue = 20
      const rect = {
        top: 120,
        left: 10,
        width: 300,
        height: 180,
        right: 310,
        bottom: 300,
        x: 10,
        y: 120,
        toJSON: () => ({}),
      } as DOMRect
      Object.defineProperty(textarea, 'getBoundingClientRect', {
        configurable: true,
        value: () => rect,
      })
      Object.defineProperty(textarea, 'clientWidth', { configurable: true, value: 300 })
      Object.defineProperty(textarea, 'scrollTop', {
        configurable: true,
        get: () => scrollTopValue,
        set: (value: number) => {
          scrollTopValue = value
        },
      })
      Object.defineProperty(textarea, 'scrollLeft', {
        configurable: true,
        get: () => scrollLeftValue,
        set: (value: number) => {
          scrollLeftValue = value
        },
      })
      const rectBeforeHint = textarea.getBoundingClientRect()
      await wrapper.get('[data-testid="wiki-editor-textarea"]').trigger('input')
      await flushPromises()

      const hint = wrapper.get('[data-testid="at-mention-hint"]')
      const hintStyle = hint.attributes('style') ?? ''
      expect(hintStyle).toContain('position: fixed')
      expect(hintStyle).toContain('pointer-events: none')
      const hintTop = stylePx(hintStyle, 'top')
      const hintLeft = stylePx(hintStyle, 'left')
      expect(hintTop).toBeGreaterThan(130)
      expect(hintTop).toBeLessThan(155)
      expect(hintLeft).toBe(33)
      expect(hintTop).toBeGreaterThanOrEqual(8)
      expect(hintTop).toBeLessThanOrEqual(440)
      expect(hintLeft).toBeGreaterThanOrEqual(8)
      expect(hintLeft).toBeLessThanOrEqual(72)
      // The non-blocking fixed hint does not alter the textarea's layout box.
      expect(textarea.getBoundingClientRect()).toEqual(rectBeforeHint)

      textarea.scrollTop = 120
      await wrapper.get('[data-testid="wiki-editor-textarea"]').trigger('scroll')
      await flushPromises()
      const scrolledHintStyle = wrapper.get('[data-testid="at-mention-hint"]').attributes('style') ?? ''
      const scrolledHintTop = stylePx(scrolledHintStyle, 'top')
      expect(scrolledHintTop).toBeLessThan(hintTop)
      expect(scrolledHintTop).toBeGreaterThanOrEqual(8)
      expect(stylePx(scrolledHintStyle, 'left')).toBe(33)

      const selectionBefore = {
        start: textarea.selectionStart,
        end: textarea.selectionEnd,
      }
      await pressTab(wrapper)
      await flushPromises()
      expect(wrapper.find('[data-testid="at-mention-hint"]').exists()).toBe(false)
      expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(true)
      const popover = wrapper.get('[data-testid="insert-object-popover"]')
      const popoverStyle = popover.attributes('style') ?? ''
      expect(popoverStyle).toContain('position: fixed')
      const popoverTop = stylePx(popoverStyle, 'top')
      const popoverLeft = stylePx(popoverStyle, 'left')
      expect(popoverTop).toBeGreaterThanOrEqual(8)
      expect(popoverTop).toBeLessThanOrEqual(152)
      expect(popoverLeft).toBe(8)
      expect(wrapper.get('[data-testid="popover-anchor"]').attributes('style') ?? '').not.toContain(
        'top:',
      )
      expect(wrapper.get('[data-testid="popover-anchor"]').attributes('style') ?? '').not.toContain(
        'left:',
      )
      expect(document.activeElement).toBe(
        wrapper.get('[data-testid="object-search-input"]').element,
      )

      textarea.scrollTop = 160
      await wrapper.get('[data-testid="wiki-editor-textarea"]').trigger('scroll')
      await flushPromises()
      const rescrolledPopoverStyle = wrapper
        .get('[data-testid="insert-object-popover"]')
        .attributes('style') ?? ''
      const rescrolledTop = stylePx(rescrolledPopoverStyle, 'top')
      expect(rescrolledTop).toBeLessThan(popoverTop)
      expect(rescrolledTop).toBeGreaterThanOrEqual(8)

      await popover.trigger('keydown', { key: 'Escape' })
      await flushPromises()
      expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(false)
      expect(textarea.value).toBe(content)
      expect(textarea.selectionStart).toBe(selectionBefore.start)
      expect(textarea.selectionEnd).toBe(selectionBefore.end)
      expect(document.activeElement).toBe(textarea)
    } finally {
      if (originalOffsetTop) {
        Object.defineProperty(HTMLElement.prototype, 'offsetTop', originalOffsetTop)
      } else {
        delete (HTMLElement.prototype as unknown as Record<string, unknown>).offsetTop
      }
      if (originalOffsetLeft) {
        Object.defineProperty(HTMLElement.prototype, 'offsetLeft', originalOffsetLeft)
      } else {
        delete (HTMLElement.prototype as unknown as Record<string, unknown>).offsetLeft
      }
      if (originalInnerWidth) {
        Object.defineProperty(window, 'innerWidth', originalInnerWidth)
      }
      if (originalInnerHeight) {
        Object.defineProperty(window, 'innerHeight', originalInnerHeight)
      }
    }
  })

  it('QC-003 keeps delayed results and relation form reachable when the viewport resizes', async () => {
    const originalInnerWidth = Object.getOwnPropertyDescriptor(window, 'innerWidth')
    const originalInnerHeight = Object.getOwnPropertyDescriptor(window, 'innerHeight')
    const stylePx = (style: string, prop: string): number => {
      const match = style.match(new RegExp(`${prop}:\\s*(-?[0-9.]+)px`))
      expect(match).toBeTruthy()
      return Number(match![1])
    }
    try {
      Object.defineProperty(window, 'innerWidth', { configurable: true, value: 320 })
      Object.defineProperty(window, 'innerHeight', { configurable: true, value: 480 })
      const pendingSearch = deferred<{ hits: typeof QIMING_HIT[] }>()
      const api = new FakeWikiApi({ search: () => pendingSearch.promise })
      const wrapper = mountEditor(api)
      await flushPromises()
      await typeIntoEditor(wrapper, '@启明')
      await pressTab(wrapper)
      await flushPromises()
      expect(wrapper.find('[data-testid="insert-object-popover"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="object-search-loading"]').exists()).toBe(true)

      pendingSearch.resolve({ hits: [QIMING_HIT] })
      await flushPromises()
      expect(wrapper.find('[data-testid="object-result-ent:qiming"]').exists()).toBe(true)
      await wrapper.get('[data-testid="object-result-ent:qiming"]').trigger('click')
      await wrapper.get('[data-testid="mode-relation"]').trigger('click')
      await flushPromises()
      expect(wrapper.find('[data-testid="relation-predicate-select"]').exists()).toBe(true)

      const popover = wrapper.get('[data-testid="insert-object-popover"]')
      const initialStyle = popover.attributes('style') ?? ''
      expect(initialStyle).toContain('display: flex')
      expect(initialStyle).toContain('overflow: hidden')
      expect(stylePx(initialStyle, 'max-height')).toBe(464)
      const body = popover.get('.popover-body')
      expect(body.find('[data-testid="object-search-input"]').exists()).toBe(true)
      expect(body.find('[data-testid="relation-predicate-select"]').exists()).toBe(true)

      Object.defineProperty(window, 'innerHeight', { configurable: true, value: 200 })
      Object.defineProperty(window, 'innerWidth', { configurable: true, value: 240 })
      window.dispatchEvent(new Event('resize'))
      await flushPromises()
      const resizedStyle = popover.attributes('style') ?? ''
      expect(stylePx(resizedStyle, 'max-height')).toBe(184)
      expect(stylePx(resizedStyle, 'top')).toBeGreaterThanOrEqual(8)
      expect(stylePx(resizedStyle, 'top')).toBeLessThanOrEqual(192)
      expect(stylePx(resizedStyle, 'left')).toBeGreaterThanOrEqual(8)
      expect(popover.get('.popover-body').find('[data-testid="relation-predicate-select"]').exists()).toBe(true)
    } finally {
      if (originalInnerWidth) {
        Object.defineProperty(window, 'innerWidth', originalInnerWidth)
      }
      if (originalInnerHeight) {
        Object.defineProperty(window, 'innerHeight', originalInnerHeight)
      }
    }
  })

  it('QC-002 searches graph-wide entities and groups results by directory', async () => {
    const hits = [
      searchHit({
        doc_id: 'ent:qiming',
        entity_id: 'ent:qiming',
        title: '启明计划',
        space_path: '/org/people',
      }),
      searchHit({
        doc_id: 'ent:spark',
        entity_id: 'ent:spark',
        title: '星火项目',
        space_path: '/org/projects',
      }),
    ]
    const api = new FakeWikiApi({ search: async () => ({ hits }) })
    const wrapper = mountEditor(api)
    await flushPromises()
    await typeIntoEditor(wrapper, '@启明')
    await pressTab(wrapper)

    expect(api.calls.search).toHaveLength(1)
    expect(api.calls.search[0]).toMatchObject({ query: '启明', kinds: ['ENTITY'] })
    expect(api.calls.search[0]).not.toHaveProperty('spacePrefix')

    const people = wrapper.get('[data-testid="object-group-/org/people"]')
    expect(people.text()).toContain('启明计划')
    const projects = wrapper.get('[data-testid="object-group-/org/projects"]')
    expect(projects.text()).toContain('星火项目')
    // Only permission-trimmed hits returned by the endpoint are rendered.
    expect(wrapper.find('[data-testid="object-result-ent:secret"]').exists()).toBe(false)
  })

  it('QC-004 relation picker uses alias names, definition directories, binary roles and emits no ledger writes', async () => {
    const imports = [
      {
        space_path: '/org/ontology',
        mode: 'EXPLICIT',
        predicate_aliases: [{ from: 'funded', to: 'sponsored' }],
      },
    ]
    const api = new FakeWikiApi({
      search: async () => ({ hits: [QIMING_HIT] }),
      getCatalog: async () => ({
        catalog: {
          spaces: {
            [SPACE_PATH]: {
              path: SPACE_PATH,
              package_visibility: 'INTERNAL',
              default_object_visibility: 'INTERNAL',
              imports,
            },
            '/org/ontology': {
              path: '/org/ontology',
              package_visibility: 'PUBLIC',
              default_object_visibility: 'PUBLIC',
              imports: [],
            },
          },
        },
      }),
      querySpace: async (req) => {
        if (req.space_path === SPACE_PATH) {
          return ontologyResponse(SPACE_PATH, [
            { name: 'partners' },
            { name: 'leads', roles: [{ name: 'source', entity_kind: 'ent' }] },
            {
              name: 'score',
              roles: [
                { name: 'source', entity_kind: 'ent' },
                { name: 'target', entity_kind: 'string' },
              ],
            },
            { name: 'oldRel', lifecycle: 'DEPRECATED' },
          ])
        }
        if (req.space_path === '/org/ontology') {
          return ontologyResponse('/org/ontology', [
            { name: 'funded', visibility: 'PUBLIC', origin_space: '/org/ontology' },
            { name: 'secretRel', visibility: 'PRIVATE', origin_space: '/org/ontology' },
          ])
        }
        return ontologyResponse(req.space_path, [])
      },
    })
    const wrapper = mountEditor(api, { canGovern: true, imports })
    await flushPromises()
    await openRelationPanel(wrapper)

    const select = wrapper.get('[data-testid="relation-predicate-select"]')
    const optionTexts = select.findAll('option').map((option) => option.text())
    expect(optionTexts.some((text) => text.includes('sponsored') && text.includes('/org/ontology'))).toBe(true)
    expect(optionTexts.some((text) => text.includes('partners') && text.includes('/org/wiki'))).toBe(true)
    expect(optionTexts.some((text) => text.includes('funded ·'))).toBe(false)
    expect(optionTexts.some((text) => text.includes('secretRel'))).toBe(false)
    expect(optionTexts.some((text) => text.includes('leads'))).toBe(false)
    expect(optionTexts.some((text) => text.includes('score'))).toBe(false)
    expect(optionTexts.some((text) => text.includes('oldRel'))).toBe(false)

    await select.setValue('sponsored')
    await wrapper.get('[data-testid="relation-phrase-input"]').setValue('资助')
    await flushPromises()
    expect(wrapper.get('[data-testid="relation-preview"]').text()).toContain(
      '[[rel:sponsored->ent:qiming|资助]]',
    )
    await wrapper.get('[data-testid="insert-relation"]').trigger('click')
    await flushPromises()
    expect(textareaValue(wrapper)).toBe('[[rel:sponsored->ent:qiming|资助]]')
    expect(api.mutationCount()).toBe(0)
    expect(api.calls.querySpace.some((req) => req.space_path === '/org/ontology')).toBe(true)
  })

  it('QC-015 uploaded blobs never become @obs ledger IDs and disclose the limitation', async () => {
    const api = new FakeWikiApi({
      search: async () => ({ hits: [QIMING_HIT] }),
      querySpace: async (req) => ontologyResponse(req.space_path, [{ name: 'partners' }]),
      uploadBlob: async () => ({
        blob_id: 'blob-uploaded',
        space_path: SPACE_PATH,
        visibility: 'INTERNAL',
        filename: 'evidence.pdf',
        title: '证据文件',
        content_type: 'application/pdf',
        media_category: 'DOCUMENT',
        size_bytes: 16,
        created_at: '2026-01-01T00:00:00Z',
      }),
    })
    const wrapper = mountEditor(api)
    await flushPromises()
    await openRelationPanel(wrapper)

    const fileInput = wrapper.get('[data-testid="evidence-file-input"]')
    const file = new File(['pdf-bytes'], 'evidence.pdf', { type: 'application/pdf' })
    Object.defineProperty(fileInput.element, 'files', {
      configurable: true,
      value: [file],
    })
    await fileInput.trigger('change')
    await flushPromises()

    expect(wrapper.get('[data-testid="evidence-uploaded"]').text()).toContain('blob-uploaded')
    expect(wrapper.get('[data-testid="evidence-upload-disclosure"]').text()).toContain(
      '不会把它绑定为账本依据',
    )
    await wrapper.get('[data-testid="relation-predicate-select"]').setValue('partners')
    await flushPromises()
    expect(wrapper.get('[data-testid="relation-preview"]').text()).not.toContain('@obs:blob-uploaded')

    // Existing valid observations remain selectable for ledger binding.
    const uploaded = wrapper.get('[data-testid="evidence-uploaded"]')
    const removeButton = uploaded.findAll('button').find((button) => button.text().includes('移除'))
    expect(removeButton).toBeTruthy()
    await removeButton!.trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="evidence-existing-select"]').setValue('o-doc')
    await flushPromises()
    expect(wrapper.get('[data-testid="relation-preview"]').text()).toContain('@obs:o-doc')
    expect(wrapper.get('[data-testid="relation-preview"]').text()).not.toContain('@obs:blob-uploaded')

    await wrapper.get('[data-testid="insert-relation"]').trigger('click')
    await flushPromises()
    expect(textareaValue(wrapper)).not.toContain('@obs:blob-uploaded')
    expect(textareaValue(wrapper)).toContain('@obs:o-doc')
    expect(api.mutationCount()).toBe(0)
  })

  it('QC-015 escapes uploaded filenames and parenthesized external evidence URLs in rendered links', async () => {
    const api = new FakeWikiApi({
      search: async () => ({ hits: [QIMING_HIT] }),
      querySpace: async (req) => ontologyResponse(req.space_path, [{ name: 'partners' }]),
      uploadBlob: async () => ({
        blob_id: 'blob-uploaded',
        space_path: SPACE_PATH,
        visibility: 'INTERNAL',
        filename: 'Agenda ].pdf',
        title: 'Agenda ].pdf',
        content_type: 'application/pdf',
        media_category: 'DOCUMENT',
        size_bytes: 16,
        created_at: '2026-01-01T00:00:00Z',
      }),
    })
    const uploadedWrapper = mountEditor(api)
    await flushPromises()
    await openRelationPanel(uploadedWrapper)
    const fileInput = uploadedWrapper.get('[data-testid="evidence-file-input"]')
    const file = new File(['pdf-bytes'], 'Agenda ].pdf', { type: 'application/pdf' })
    Object.defineProperty(fileInput.element, 'files', {
      configurable: true,
      value: [file],
    })
    await fileInput.trigger('change')
    await flushPromises()
    await uploadedWrapper.get('[data-testid="relation-predicate-select"]').setValue('partners')
    await flushPromises()
    await uploadedWrapper.get('[data-testid="insert-relation"]').trigger('click')
    await flushPromises()
    const uploadedMarkdown = textareaValue(uploadedWrapper)
    expect(uploadedMarkdown).not.toContain('@obs:blob-uploaded')
    const uploadedRendered = mount({ render: () => renderWikiMarkdown(uploadedMarkdown) })
    const uploadedLinks = uploadedRendered.findAll('a')
    expect(uploadedLinks).toHaveLength(1)
    expect(uploadedLinks[0].text()).toBe('Agenda ].pdf')
    expect(uploadedLinks[0].attributes('href')).toBe('/api/v1/blobs/blob-uploaded')

    const externalWrapper = mountEditor(api)
    await flushPromises()
    await openRelationPanel(externalWrapper)
    await externalWrapper.get('[data-testid="relation-predicate-select"]').setValue('partners')
    await externalWrapper
      .get('[data-testid="evidence-url-input"]')
      .setValue('https://example.com/report_(final).pdf')
    await flushPromises()
    await externalWrapper.get('[data-testid="insert-relation"]').trigger('click')
    await flushPromises()
    const externalMarkdown = textareaValue(externalWrapper)
    const externalRendered = mount({ render: () => renderWikiMarkdown(externalMarkdown) })
    const externalLinks = externalRendered.findAll('a')
    expect(externalLinks).toHaveLength(1)
    const externalHref = externalLinks[0].attributes('href') ?? ''
    expect(decodeURI(externalHref)).toBe('https://example.com/report_(final).pdf')
    expect(externalHref).not.toContain('](')
  })

  it('QC-020 preview mentions are jumpable readable capsules and relation capsules edit without ledger writes', async () => {
    const api = new FakeWikiApi({
      search: async () => ({ hits: [QIMING_HIT] }),
      querySpace: async (req) =>
        ontologyResponse(req.space_path, req.space_path === SPACE_PATH ? [{ name: 'partners' }] : []),
    })
    const wrapper = mountEditor(api)
    await flushPromises()
    const base = baseWiki().content_markdown
    await typeIntoEditor(wrapper, `${base}\n\n@启明`)
    const textarea = textareaElement(wrapper)
    textarea.setSelectionRange(textarea.value.length, textarea.value.length)
    await pressTab(wrapper)
    await wrapper.get('[data-testid="object-result-ent:qiming"]').trigger('click')
    await wrapper.get('[data-testid="insert-mention"]').trigger('click')
    await flushPromises()

    await wrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    const mentionCapsule = wrapper.find('.wiki-capsule--entity')
    expect(mentionCapsule.exists()).toBe(true)
    expect(mentionCapsule.text()).toContain('启明计划')
    expect(mentionCapsule.find('[data-testid="relation-capsule-edit"]').exists()).toBe(false)
    await mentionCapsule.trigger('click')
    await flushPromises()
    expect(wrapper.emitted('open-entity')?.some((args) => args[0] === 'ent:qiming')).toBe(true)

    const relationEdit = wrapper.find('[data-testid="relation-capsule-edit"]')
    expect(relationEdit.exists()).toBe(true)
    await relationEdit.trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="relation-panel"]').exists()).toBe(true)
    expect(
      (wrapper.get('[data-testid="relation-predicate-select"]').element as HTMLSelectElement).value,
    ).toBe('partners')
    expect(wrapper.get('[data-testid="insert-relation"]').attributes('disabled')).toBeUndefined()
    expect(api.mutationCount()).toBe(0)
    expect(api.calls.putWiki).toHaveLength(0)
    expect(api.calls.revokeLink).toHaveLength(0)
  })

  it('QC-024 unanchored general comments are counted, viewable and navigable', async () => {
    const general = makeComment({
      comment_id: 'c-general',
      anchor_ref: undefined as unknown as string,
      body: '总体意见：请补充背景',
    })
    const anchored = makeComment({
      comment_id: 'c-para',
      anchor_ref: 'para:1',
      body: '标题建议',
    })
    const api = new FakeWikiApi({
      listComments: async () => ({ comments: [general, anchored] }),
    })
    const wrapper = mountEditor(api, {
      proposalId: 'prop-1',
      proposalMarkdown: baseWiki().content_markdown,
      comments: [general, anchored],
    })
    await flushPromises()

    expect(wrapper.get('[data-testid="top-comment-counter"]').text()).toContain('2/2')
    expect(wrapper.find('[data-testid="general-comments-group"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="general-comments-group"]').text()).toContain(
      '总体意见：请补充背景',
    )
    const select = wrapper.get('[data-testid="comment-anchor-select"]')
    const values = select.findAll('option').map((option) => (option.element as HTMLOptionElement).value)
    expect(values).toContain('')
    expect(values).toContain('para:1')
    expect(wrapper.find('[data-testid="comment-summary-general"]').exists()).toBe(true)
    await wrapper.get('[data-testid="comment-next"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="general-comments-group"]').exists()).toBe(true)
  })
})

describe('Slice 048 QC regression: drafts, conflicts, errors and permissions', () => {
  it('QC-009 409 conflict keeps latest and stale text, blocks submit until explicit merge, and rebases version', async () => {
    let submitCalls = 0
    const api = new FakeWikiApi({
      putWiki: async (_entityId, req) => {
        submitCalls += 1
        if (submitCalls === 1) {
          throw new ApiError(409, 'STALE_WIKI_VERSION', '版本已更新')
        }
        return { document: docFixture(req.content_markdown, { version: 3 }) }
      },
    })
    const wrapper = mountEditor(api)
    await flushPromises()
    const stale = baseWiki().content_markdown.replace('启明计划由前沿实验室发起', '我的修改')
    await typeIntoEditor(wrapper, stale)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="conflict-merge-panel"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="conflict-stale-text"]').text()).toContain('我的修改')
    const submit = wrapper.get('[data-testid="submit-wiki-button"]')
    expect(submit.attributes('disabled')).toBeDefined()

    const latest = baseWiki({ version: 2, content_markdown: '最新版本内容' })
    await wrapper.setProps({ wiki: latest })
    await flushPromises()
    expect(wrapper.get('[data-testid="conflict-latest-text"]').text()).toContain('最新版本内容')
    expect(wrapper.get('[data-testid="conflict-stale-text"]').text()).toContain('我的修改')
    expect(wrapper.get('[data-testid="submit-wiki-button"]').attributes('disabled')).toBeDefined()

    await wrapper.get('[data-testid="conflict-replace-mine"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="conflict-merge-panel"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="submit-wiki-button"]').attributes('disabled')).toBeUndefined()

    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putWiki).toHaveLength(2)
    expect(api.calls.putWiki[1].req.base_version).toBe(2)
  })

  it('QC-010 edits made while a submission is in flight survive 200 and 202 responses', async () => {
    const base = baseWiki().content_markdown
    const first = `${base}\n\nfirst edit`
    const second = `${base}\n\nsecond edit`
    const pending200 = deferred<WikiPutResp>()
    const api200 = new FakeWikiApi({ putWiki: () => pending200.promise })
    const wrapper200 = mountEditor(api200)
    await flushPromises()
    await typeIntoEditor(wrapper200, first)
    await wrapper200.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(api200.calls.putWiki).toHaveLength(1)
    await typeIntoEditor(wrapper200, second)
    pending200.resolve({ document: docFixture(first) })
    await flushPromises()
    expect(textareaValue(wrapper200)).toBe(second)

    const pending202 = deferred<WikiPutResp>()
    const api202 = new FakeWikiApi({ putWiki: () => pending202.promise })
    const wrapper202 = mountEditor(api202)
    await flushPromises()
    await typeIntoEditor(wrapper202, first)
    await wrapper202.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    await typeIntoEditor(wrapper202, second)
    pending202.resolve({ proposal: proposalFixture(first, { proposal_id: 'prop-2' }) })
    await flushPromises()
    expect(textareaValue(wrapper202)).toBe(second)
    expect(api202.calls.deleteDraft).toHaveLength(0)
  })

  it('QC-011/QC-012 hydration isolates principals and surfaces newer local rescue with divergent copy', async () => {
    setSession('user:alice')
    saveLocalDraft(ENTITY_ID, 'alice newer local', 'alice summary', { unsynced: true })
    const api = new FakeWikiApi({
      getDraft: async () =>
        ({
          entity_id: ENTITY_ID,
          content_markdown: 'older server draft',
          summary: 'server summary',
          updated_at: '2020-01-01T00:00:00Z',
        }) as UserDraft,
    })
    const aliceWrapper = mountEditor(api)
    await flushPromises()
    expect(textareaValue(aliceWrapper)).toBe('alice newer local')
    expect(readLocalDraft(ENTITY_ID)?.divergent?.content_markdown).toBe('older server draft')

    setSession('user:bob')
    const bobWrapper = mountEditor(api)
    await flushPromises()
    expect(textareaValue(bobWrapper)).not.toBe('alice newer local')

    // Deliberately empty saved drafts must be restored, not ignored.
    localStorage.clear()
    const emptyApi = new FakeWikiApi({
      getDraft: async () =>
        ({
          entity_id: ENTITY_ID,
          content_markdown: '',
          summary: '清空草稿',
          updated_at: '2026-01-01T00:00:00Z',
        }) as UserDraft,
    })
    const emptyWrapper = mountEditor(emptyApi)
    await flushPromises()
    expect(textareaValue(emptyWrapper)).toBe('')
  })

  it('QC-013 successful direct publication and PR submission consume the server draft', async () => {
    const api = new FakeWikiApi({
      putDraft: async (_entityId, contentMarkdown, summary) =>
        draftFixture(contentMarkdown, summary),
      putWiki: async (_entityId, req) => ({
        document: docFixture(req.content_markdown, { version: 2 }),
      }),
    })
    const base = baseWiki().content_markdown
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()
    await typeIntoEditor(wrapper, `${base}\n\ndraft checkpoint`)
    await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putDraft).toHaveLength(1)
    await typeIntoEditor(wrapper, `${base}\n\npublished content`)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putWiki).toHaveLength(1)
    expect(api.calls.deleteDraft).toContain(ENTITY_ID)

    const prApi = new FakeWikiApi({
      putDraft: async (_entityId, contentMarkdown, summary) =>
        draftFixture(contentMarkdown, summary),
      putWiki: async (_entityId, req) => ({
        proposal: proposalFixture(req.content_markdown, { proposal_id: 'prop-3' }),
      }),
    })
    const prWrapper = mountEditor(prApi, { permission: 'non-govern' })
    await flushPromises()
    await typeIntoEditor(prWrapper, `${base}\n\ndraft checkpoint`)
    await prWrapper.get('[data-testid="save-draft-button"]').trigger('click')
    await flushPromises()
    await typeIntoEditor(prWrapper, `${base}\n\nproposed content`)
    await prWrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(prApi.calls.putWiki).toHaveLength(1)
    expect(prApi.calls.deleteDraft).toContain(ENTITY_ID)
  })

  it('QC-014 400 diagnostics force source view and visibly select the rune-accurate location after emoji', async () => {
    const content = '# 标题\n\n😀abX'
    const api = new FakeWikiApi({
      putWiki: async () => {
        throw new ApiError(400, 'INVALID_WIKI_SYNTAX', '语法错误', {
          errors: [
            {
              line: 3,
              col: 4,
              code: 'INVALID_WIKI_SYNTAX',
              message: '无法解析的语法',
            },
          ],
        })
      },
    })
    const wrapper = mountEditor(api, {
      wiki: baseWiki({ content_markdown: content }),
    })
    await flushPromises()
    await wrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="wiki-editor-textarea"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="editor-view-context"]').classes()).toContain('active')
    expect(wrapper.get('[data-testid="syntax-error-0"]').text()).toContain('第 3 行，第 4 列')
    const focusLine = wrapper.get('[data-testid="syntax-focus-line"]')
    expect(focusLine.attributes('data-line')).toBe('3')
    expect(focusLine.attributes('data-col')).toBe('4')
    expect(focusLine.attributes('data-offset')).toBe('10')
    const textarea = textareaElement(wrapper)
    expect(textarea.selectionStart).toBe(10)
    expect(textarea.selectionEnd).toBe(11)
  })

  it('QC-019 unknown permissions and historical reading disable submission and guide the user', async () => {
    const api = new FakeWikiApi()
    const unknown = mountEditor(api, { permission: 'unknown' })
    await flushPromises()
    expect(unknown.find('[data-testid="permission-unknown-notice"]').exists()).toBe(true)
    const unknownSubmit = unknown.get('[data-testid="submit-wiki-button"]')
    expect(unknownSubmit.attributes('disabled')).toBeDefined()
    expect(unknownSubmit.text()).not.toContain('提交审查')
    await unknownSubmit.trigger('click')
    await flushPromises()
    expect(api.calls.putWiki).toHaveLength(0)

    const historicalApi = new FakeWikiApi()
    const historical = mountEditor(historicalApi, { historical: true })
    await flushPromises()
    expect(historical.find('[data-testid="historical-edit-lock"]').exists()).toBe(true)
    expect(historical.get('[data-testid="submit-wiki-button"]').attributes('disabled')).toBeDefined()
    await historical.get('[data-testid="back-to-latest-button"]').trigger('click')
    await flushPromises()
    expect(historical.emitted('back-to-latest')).toBeTruthy()
  })

  it('QC-018 draft save copy is honest when local storage is the only destination or both fail', async () => {
    const api = new FakeWikiApi({
      putDraft: async () => {
        throw new Error('network down')
      },
    })
    const wrapper = mountEditor(api)
    await flushPromises()
    await typeIntoEditor(wrapper, 'local only edit')
    await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="editor-status-notice"]').text()).not.toContain('自动同步')

    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('quota exceeded')
    })
    await typeIntoEditor(wrapper, 'unsavable edit')
    await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
    await flushPromises()
    const notice = wrapper.find('[data-testid="draft-rescue-notice"]')
    if (notice.exists()) {
      expect(notice.text()).not.toContain('本地草稿已保存')
    }
    expect(wrapper.text()).not.toContain('本地草稿已保存')
  })

  it('QC-025 editor, picker and comment controls use frozen dark design tokens', () => {
    const files = [
      'src/components/wiki/WikiEditorPane.vue',
      'src/components/wiki/InsertObjectPopover.vue',
      'src/components/wiki/InlineCommentThread.vue',
    ]
    for (const file of files) {
      const source = readFileSync(resolve(process.cwd(), file), 'utf8')
      expect(source).toContain('var(--erya-')
      expect(source).not.toMatch(/#ffffff/i)
      expect(source).not.toMatch(/#f8fafc/i)
    }
  })

  it('QC-028 evidence pane opens the inspector for attachments', async () => {
    const api = new FakeWikiApi()
    const wrapper = mountEditor(api)
    await flushPromises()
    await wrapper.get('[data-testid="evidence-inspect-o-doc"]').trigger('click')
    await flushPromises()
    const inspector = wrapper.get('[data-testid="evidence-inspector"]')
    expect(inspector.text()).toContain('资助报告')
    expect(inspector.text()).toContain('跳转到原文件')
    const externalLink = inspector.find('a')
    expect(externalLink.exists()).toBe(true)
    expect(externalLink.attributes('href')).toBe('https://example.com/report.pdf')
  })
})

describe('Slice 048 QC regression: comment target availability', () => {
  it('QC-006 unavailable proposal target and failed POST keep input visibly unsent', async () => {
    const api = new FakeWikiApi()
    const unavailable = trackMounted(
      mount(InlineCommentThread, {
        props: {
          api,
          spacePath: SPACE_PATH,
          proposalId: '',
          anchorRef: 'para:1',
          comments: [],
          canComment: true,
        },
        attachTo: document.body,
      }),
    )
    await flushPromises()
    await unavailable.get('[data-testid="comment-open-composer"]').trigger('click')
    await unavailable.get('[data-testid="comment-composer-input"]').setValue('尚未发送的批注')
    await unavailable.get('[data-testid="comment-submit"]').trigger('click')
    await flushPromises()
    expect(api.calls.addComment).toHaveLength(0)
    expect(unavailable.get('[data-testid="comment-error"]').text()).toContain('尚未发送')
    expect(unavailable.find('[data-testid^="comment-item-"]').exists()).toBe(false)
    expect(
      (unavailable.get('[data-testid="comment-composer-input"]').element as HTMLTextAreaElement)
        .value,
    ).toBe('尚未发送的批注')

    const failApi = new FakeWikiApi({
      addComment: async () => {
        throw new Error('server rejected')
      },
    })
    const failed = trackMounted(
      mount(InlineCommentThread, {
        props: {
          api: failApi,
          spacePath: SPACE_PATH,
          proposalId: 'prop-1',
          anchorRef: 'para:1',
          comments: [],
          canComment: true,
        },
        attachTo: document.body,
      }),
    )
    await flushPromises()
    await failed.get('[data-testid="comment-open-composer"]').trigger('click')
    await failed.get('[data-testid="comment-composer-input"]').setValue('失败批注')
    await failed.get('[data-testid="comment-submit"]').trigger('click')
    await flushPromises()
    expect(failApi.calls.addComment).toHaveLength(1)
    expect(failed.get('[data-testid="comment-error"]').text()).toContain('尚未发布')
    expect(failed.find('[data-testid^="comment-item-"]').exists()).toBe(false)
    expect(
      (failed.get('[data-testid="comment-composer-input"]').element as HTMLTextAreaElement).value,
    ).toBe('失败批注')
  })
})

describe('Slice 048 QC round 2: context markers and proposal return', () => {
  it('QC-001 aligns wrapped scrolled markers in a gutter and returns to the personal draft with a PR selected', async () => {
    const longParagraph = '长段落'.repeat(40)
    const original = ['# 标题', '', longParagraph, '将被删除的行', '结尾'].join('\n')
    const changed = ['# 标题', '', longParagraph, '新增的行', '结尾'].join('\n')
    const api = new FakeWikiApi()
    const wrapper = mountEditor(api, { wiki: baseWiki({ content_markdown: original }) })
    await flushPromises()
    await typeIntoEditor(wrapper, changed)
    await flushPromises()

    const mirrorLines = wrapper.findAll('.editor-mirror-line')
    expect(mirrorLines).toHaveLength(5)
    const heights = [21, 21, 63, 21, 21]
    let top = 0
    mirrorLines.forEach((line, index) => {
      Object.defineProperty(line.element, 'offsetTop', { configurable: true, value: top })
      Object.defineProperty(line.element, 'offsetHeight', {
        configurable: true,
        value: heights[index],
      })
      top += heights[index]
    })
    window.dispatchEvent(new Event('resize'))
    await flushPromises()

    const wrap = wrapper.get('.context-source-wrap')
    expect(wrap.element.children[0].classList.contains('textarea-shell')).toBe(true)
    expect(wrap.element.children[1].getAttribute('data-testid')).toBe('context-revision-markers')

    const removed = wrapper.get('[data-testid="context-marker-removed-4"]')
    const added = wrapper.get('[data-testid="context-marker-added-4"]')
    expect(removed.attributes('data-source')).toBe('base')
    expect(removed.attributes('data-line-text')).toBe('将被删除的行')
    expect(added.attributes('data-source')).toBe('editor')
    expect(added.attributes('data-line-text')).toBe('新增的行')
    expect(removed.attributes('data-editor-line')).toBe('4')
    expect(added.attributes('data-editor-line')).toBe('4')

    const topOf = (el: ReturnType<typeof wrapper.get>) =>
      Number(/top:\s*([\d.]+)px/.exec(el.attributes('style') ?? '')?.[1])
    // Line 4 starts at 105px after the wrapped 3rd line (height 63px).
    expect(topOf(removed)).toBe(106)
    expect(topOf(added)).toBe(116)

    const textarea = wrapper.get('[data-testid="wiki-editor-textarea"]')
    Object.defineProperty(textarea.element, 'scrollTop', {
      configurable: true,
      writable: true,
      value: 80,
    })
    await textarea.trigger('scroll')
    await flushPromises()
    expect(wrapper.get('.context-marker-track').attributes('style')).toContain(
      'translateY(-80px)',
    )
    // Visual marker positions stay beside the scrolled line 4 (105 - 80 = 25).
    expect(topOf(removed) - 80).toBe(26)
    expect(topOf(added) - 80).toBe(36)
    wrapper.unmount()

    const originalProposal = baseWiki().content_markdown
    const removedParagraph =
      '启明计划由前沿实验室发起，声明 [[claim:funded(self, org:lab)#clm:clm-1@obs:o-doc|接受资助]]。'
    const changedProposal = originalProposal
      .replace('## 概述', '补充甲\n补充乙\n补充丙\n\n## 概述')
      .replace(`${removedParagraph}\n\n`, '')
    const personalDraft = '# 我的个人草稿\n\n个人草稿正文，不能丢失。'
    const draftApi = new FakeWikiApi({
      getDraft: async () => draftFixture(personalDraft, '个人草稿摘要'),
    })
    const proposalWrapper = mountEditor(draftApi, {
      proposalId: 'prop-qc-001-return',
      proposalMarkdown: changedProposal,
      proposalBaseMarkdown: originalProposal,
      proposalBaseVersion: 1,
    })
    await flushPromises()
    expect(proposalWrapper.find('[data-testid="review-source-view"]').exists()).toBe(true)
    expect(proposalWrapper.find('[data-testid="wiki-editor-textarea"]').exists()).toBe(false)

    const changedLines = changedProposal.split('\n')
    const originalLines = originalProposal.split('\n')
    const h2Line = changedLines.findIndex((line) => line === '## 概述') + 1
    const removedLine = originalLines.findIndex((line) => line === removedParagraph) + 1

    await proposalWrapper.get('[data-testid="editor-view-changes"]').trigger('click')
    await flushPromises()
    const outline = proposalWrapper
      .findAll('[data-testid^="outline-item-"]')
      .find((item) => item.text().includes('概述'))
    expect(outline).toBeTruthy()
    await outline!.find('button').trigger('click')
    await flushPromises()
    expect(
      proposalWrapper
        .get(`[data-testid="proposal-source-line-${h2Line}"]`)
        .find('[data-testid="navigation-selection"]')
        .text(),
    ).toBe('## 概述')

    await proposalWrapper.get('[data-testid="editor-view-changes"]').trigger('click')
    await flushPromises()
    const deletion = proposalWrapper
      .findAll('[data-testid^="change-nav-item-"]')
      .find(
        (item) =>
          item.attributes('data-source') === 'base' && item.text().includes(removedParagraph),
      )
    expect(deletion).toBeTruthy()
    await deletion!.trigger('click')
    await flushPromises()
    expect(
      proposalWrapper.get(`[data-testid="base-source-line-${removedLine}"]`).attributes('data-line-text'),
    ).toBe(removedParagraph)

    await proposalWrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    const previewOutline = proposalWrapper
      .findAll('[data-testid^="outline-item-"]')
      .find((item) => item.text().includes('概述'))
    expect(previewOutline).toBeTruthy()
    await previewOutline!.find('button').trigger('click')
    await flushPromises()
    expect(
      proposalWrapper
        .get(`[data-testid="proposal-source-line-${h2Line}"]`)
        .find('[data-testid="navigation-selection"]')
        .text(),
    ).toBe('## 概述')

    await proposalWrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    const previewDeletion = proposalWrapper
      .findAll('[data-testid^="change-nav-item-"]')
      .find(
        (item) =>
          item.attributes('data-source') === 'base' && item.text().includes(removedParagraph),
      )
    expect(previewDeletion).toBeTruthy()
    await previewDeletion!.trigger('click')
    await flushPromises()
    expect(
      proposalWrapper.get(`[data-testid="base-source-line-${removedLine}"]`).attributes('data-line-text'),
    ).toBe(removedParagraph)

    await proposalWrapper.get('[data-testid="return-to-draft-button"]').trigger('click')
    await flushPromises()
    expect(proposalWrapper.find('[data-testid="review-source-view"]').exists()).toBe(false)
    expect(textareaElement(proposalWrapper).value).toBe(personalDraft)
  })

  it('QC-001 round 3 derives the editable gutter from the draft and its own base without PR markers', async () => {
    const longDraftLine = `${'个人草稿会在窄编辑器里换行'.repeat(20)}`
    const baseLines = [
      '# 标题',
      '',
      '原始第三行内容',
      '',
      '原第五行',
      '',
      '原第七行',
      '原第八行',
      '',
      '结尾',
    ]
    const prBase = baseLines.join('\n')
    const prChanged = baseLines.map((line, index) => (index === 2 ? '修订第三行内容' : line)).join('\n')
    const personalDraft = baseLines
      .map((line, index) => (index === 7 ? longDraftLine : line))
      .join('\n')
    saveLocalDraft(ENTITY_ID, personalDraft, '个人草稿摘要', {
      unsynced: true,
      baseVersion: 1,
      baseMarkdown: prBase,
    })
    const api = new FakeWikiApi()
    const wrapper = mountEditor(api, {
      wiki: baseWiki({ version: 1, content_markdown: prBase }),
      proposalId: 'prop-qc-001-round3',
      proposalMarkdown: prChanged,
      proposalBaseMarkdown: prBase,
      proposalBaseVersion: 1,
      canGovern: true,
    })
    await flushPromises()
    await wrapper.get('[data-testid="return-to-draft-button"]').trigger('click')
    await flushPromises()
    expect(textareaElement(wrapper).value).toBe(personalDraft)

    const mirrorLines = wrapper.findAll('.editor-mirror-line')
    expect(mirrorLines).toHaveLength(baseLines.length)
    const heights = baseLines.map((_, index) => (index === 7 ? 63 : 21))
    let top = 0
    mirrorLines.forEach((line, index) => {
      Object.defineProperty(line.element, 'offsetTop', { configurable: true, value: top })
      Object.defineProperty(line.element, 'offsetHeight', { configurable: true, value: heights[index] })
      top += heights[index]
    })
    const textarea = wrapper.get('[data-testid="wiki-editor-textarea"]')
    Object.defineProperty(textarea.element, 'clientWidth', { configurable: true, value: 320 })
    window.dispatchEvent(new Event('resize'))
    await flushPromises()
    const mirror = wrapper.get('.editor-line-mirror')
    expect(mirror.attributes('style')).toContain('width: 322px')
    expect(mirror.attributes('style')).toContain('right: auto')

    const removed = wrapper.get('[data-testid="context-marker-removed-8"]')
    const added = wrapper.get('[data-testid="context-marker-added-8"]')
    expect(removed.attributes('data-source')).toBe('base')
    expect(removed.attributes('data-line-text')).toBe('原第八行')
    expect(removed.attributes('data-editor-line')).toBe('8')
    expect(added.attributes('data-source')).toBe('editor')
    expect(added.attributes('data-line-text')).toBe(longDraftLine)
    expect(added.attributes('data-editor-line')).toBe('8')
    expect(wrapper.find('[data-testid="context-marker-removed-3"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="context-marker-added-3"]').exists()).toBe(false)
    const gutterText = wrapper.get('[data-testid="context-revision-markers"]').text()
    expect(gutterText).not.toContain('修订第三行内容')
    expect(gutterText).not.toContain('原始第三行内容')

    const markerTop = (marker: ReturnType<typeof wrapper.get>): string =>
      marker.attributes('style') ?? ''
    expect(markerTop(removed)).toContain('top: 148px')
    expect(markerTop(added)).toContain('top: 158px')

    Object.defineProperty(textarea.element, 'scrollTop', {
      configurable: true,
      writable: true,
      value: 60,
    })
    await textarea.trigger('scroll')
    await flushPromises()
    expect(wrapper.get('.context-marker-track').attributes('style')).toContain('translateY(-60px)')

    await wrapper.get('[data-testid="editor-view-changes"]').trigger('click')
    await flushPromises()
    const changesDeletion = wrapper
      .findAll('[data-testid^="change-nav-item-"]')
      .find((item) => item.attributes('data-source') === 'base' && item.text().includes('原始第三行内容'))
    expect(changesDeletion).toBeTruthy()
    await changesDeletion!.trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="base-source-line-3"]').attributes('data-line-text')).toBe(
      '原始第三行内容',
    )

    await wrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    const previewDeletion = wrapper
      .findAll('[data-testid^="change-nav-item-"]')
      .find((item) => item.attributes('data-source') === 'base' && item.text().includes('原始第三行内容'))
    expect(previewDeletion).toBeTruthy()
    await previewDeletion!.trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="base-source-line-3"]').attributes('data-line-text')).toBe(
      '原始第三行内容',
    )

    await wrapper.get('[data-testid="return-to-draft-button"]').trigger('click')
    await flushPromises()
    expect(textareaElement(wrapper).value).toBe(personalDraft)
    expect(wrapper.find('[data-testid="context-marker-removed-8"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="context-marker-removed-3"]').exists()).toBe(false)
  })
})
