import { flushPromises } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../../api/client'
import { resetSessionState, sessionState } from '../../api/session'
import type { UserDraft, WikiDocument, WikiPutResp } from '../../api/wiki'
import { resetTelemetryState } from '../../stores/telemetry'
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
  typeIntoEditor,
} from './editorTestHarness'
import {
  canSpaceReferenceObject,
  clearLocalDraft,
  currentDraftPrincipal,
  diffLines,
  foldDiffRows,
  localDraftKey,
  readLocalDraft,
  readLocalDraftProvenance,
  saveLocalDraft,
} from './editor'

const docFixture = (content: string, overrides: Record<string, unknown> = {}) =>
  makeDocument(content, overrides) as unknown as WikiDocument
const draftFixture = (contentMarkdown: string, summary: string) =>
  ({
    entity_id: ENTITY_ID,
    content_markdown: contentMarkdown,
    summary,
    updated_at: '2026-01-01T00:00:00Z',
    owner_user_id: 'user:alice',
  }) as UserDraft
const absentDraft = {
  entity_id: ENTITY_ID,
  content_markdown: '',
  summary: '',
  updated_at: '',
  owner_user_id: 'user:alice',
} as UserDraft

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
  sessionState.authenticated = true
  sessionState.identityId = identityId
  sessionState.principalKind = 'HUMAN'
  sessionState.signOutUnconfirmed = false
  sessionState.suspended = false
  sessionState.epoch += 1
}

const textareaValue = (wrapper: ReturnType<typeof mountEditor>) =>
  (wrapper.get('[data-testid="wiki-editor-textarea"]').element as HTMLTextAreaElement).value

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

describe('Slice 048 QC rework: relation dictionary and edit flow', () => {
  it('QC-004 does not re-add a person-to-person predicate after choosing an organization', async () => {
    const bob = searchHit({
      doc_id: 'person:bob',
      entity_id: 'person:bob',
      title: '鲍勃',
      space_path: SPACE_PATH,
    })
    const acme = searchHit({
      doc_id: 'org:acme',
      entity_id: 'org:acme',
      title: '顶点组织',
      space_path: '/org/companies',
    })
    const api = new FakeWikiApi({
      search: async (query) => ({ hits: query.query.includes('acme') ? [acme] : [bob] }),
      querySpace: async (req) =>
        ontologyResponse(req.space_path, [
          {
            name: 'knows',
            roles: [
              { name: 'source', entity_kind: 'person' },
              { name: 'target', entity_kind: 'person' },
            ],
          },
          {
            name: 'works_at',
            roles: [
              { name: 'source', entity_kind: 'person' },
              { name: 'target', entity_kind: 'org' },
            ],
          },
        ]),
    })
    const relationSource = '[[rel:knows->person:bob#lnk:lnk-1@obs:o-doc|认识]]'
    const wiki = baseWiki({
      entity_id: 'person:alice',
      content_markdown: `# Alice\n\n${relationSource}`,
      entities: {
        'person:alice': { name: 'Alice', visibility: 'PUBLIC', space_path: SPACE_PATH },
        'person:bob': { name: '鲍勃', visibility: 'PUBLIC', space_path: SPACE_PATH },
        'org:acme': { name: '顶点组织', visibility: 'PUBLIC', space_path: '/org/companies' },
      },
    })
    const wrapper = mountEditor(api, { wiki, canGovern: true })
    await flushPromises()
    await wrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="relation-capsule-edit"]').trigger('click')
    await flushPromises()
    expect(
      (wrapper.get('[data-testid="relation-predicate-select"]').element as HTMLSelectElement).value,
    ).toBe('knows')

    await wrapper.get('[data-testid="object-search-input"]').setValue('acme')
    await wrapper.get('[data-testid="object-search-submit"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="object-result-org:acme"]').trigger('click')
    await flushPromises()
    let options = wrapper
      .get('[data-testid="relation-predicate-select"]')
      .findAll('option')
      .map((option) => (option.element as HTMLOptionElement).value)
    expect(options).toContain('works_at')
    expect(options).not.toContain('knows')
    expect(wrapper.get('[data-testid="insert-relation"]').attributes('disabled')).toBeDefined()

    await wrapper.get('[data-testid="object-search-input"]').setValue('bob')
    await wrapper.get('[data-testid="object-search-submit"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="object-result-person:bob"]').trigger('click')
    await flushPromises()
    options = wrapper
      .get('[data-testid="relation-predicate-select"]')
      .findAll('option')
      .map((option) => (option.element as HTMLOptionElement).value)
    expect(options).toContain('knows')
    expect(wrapper.get('[data-testid="insert-relation"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="relation-predicate-select"]').setValue('knows')
    await flushPromises()
    expect(wrapper.get('[data-testid="insert-relation"]').attributes('disabled')).toBeUndefined()
  })

  it('QC-022 matches production term visibility and live readable import nodes', async () => {
    const imports = [
      { space_path: '/org/ref', mode: 'EXPLICIT' },
      { space_path: '/org/archived', mode: 'EXPLICIT' },
    ]
    const api = new FakeWikiApi({
      search: async () => ({ hits: [QIMING_HIT] }),
      getCatalog: async () => ({
        catalog: {
          spaces: {
            [SPACE_PATH]: { path: SPACE_PATH, imports },
            '/org/ref': {
              path: '/org/ref',
              package_visibility: 'PUBLIC',
              default_object_visibility: 'PUBLIC',
              imports: [],
            },
            '/org/archived': {
              path: '/org/archived',
              archived: true,
              package_visibility: 'PUBLIC',
              default_object_visibility: 'PUBLIC',
              imports: [],
            },
          },
        },
      }),
      querySpace: async (req) => {
        if (req.space_path === '/org/ref') {
          return ontologyResponse('/org/ref', [
            { name: 'legacyUnscoped', origin_space: '/org/ref' },
            { name: 'explicitPublic', visibility: 'PUBLIC', origin_space: '/org/ref' },
            { name: 'explicitPrivate', visibility: 'PRIVATE', origin_space: '/org/ref' },
          ])
        }
        if (req.space_path === '/org/archived') {
          return ontologyResponse('/org/archived', [
            { name: 'archivedRel', visibility: 'PUBLIC', origin_space: '/org/archived' },
          ])
        }
        return ontologyResponse(req.space_path, [{ name: 'partners' }])
      },
    })
    const wrapper = mountEditor(api, { canGovern: true, imports })
    await flushPromises()
    await typeIntoEditor(wrapper, '@启明')
    await pressTab(wrapper)
    await wrapper.get('[data-testid="object-result-ent:qiming"]').trigger('click')
    await wrapper.get('[data-testid="mode-relation"]').trigger('click')
    await flushPromises()
    const options = wrapper
      .get('[data-testid="relation-predicate-select"]')
      .findAll('option')
      .map((option) => option.text())
    expect(options.some((text) => text.includes('explicitPublic'))).toBe(true)
    expect(options.some((text) => text.includes('legacyUnscoped'))).toBe(false)
    expect(options.some((text) => text.includes('explicitPrivate'))).toBe(false)
    expect(options.some((text) => text.includes('archivedRel'))).toBe(false)
    expect(api.calls.querySpace.some((req) => req.space_path === '/org/archived')).toBe(false)
    expect(canSpaceReferenceObject('/org/ref/sub', '/org/ref', 'PUBLIC', 'INTERNAL')).toBe(true)
  })

  it('QC-030 edits the exact bound relation span, preserves bindings on phrase-only edits, and does not reuse bindings after a target change', async () => {
    const other = searchHit({
      doc_id: 'org:other',
      entity_id: 'org:other',
      title: '另一组织',
      space_path: '/org/companies',
    })
    const api = new FakeWikiApi({
      search: async () => ({ hits: [other] }),
      querySpace: async (req) =>
        ontologyResponse(req.space_path, [
          {
            name: 'partners',
            roles: [
              { name: 'source', entity_kind: 'ent' },
              { name: 'target', entity_kind: 'org' },
            ],
          },
        ]),
    })
    const bound = '[[rel:partners->org:lab#lnk:lnk-1@obs:o-doc|合作关系]]'
    const content = [
      '# 启明计划',
      '',
      '```',
      bound,
      '```',
      '',
      `实际关系 ${bound}。`,
    ].join('\n')
    const wrapper = mountEditor(api, {
      wiki: baseWiki({ content_markdown: content }),
      canGovern: true,
    })
    await flushPromises()
    await wrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="relation-capsule-edit"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="relation-phrase-input"]').setValue('战略合作')
    await flushPromises()
    await wrapper.get('[data-testid="insert-relation"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="retract-confirm-dialog"]').exists()).toBe(false)
    const edited = textareaValue(wrapper)
    expect(edited).toContain('```\n' + bound + '\n```')
    expect(edited).toContain('实际关系 [[rel:partners->org:lab#lnk:lnk-1@obs:o-doc|战略合作]]。')
    expect(api.calls.putWiki).toHaveLength(0)
    expect(api.calls.revokeLink).toHaveLength(0)
    expect(api.mutationCount()).toBe(0)

    await wrapper.get('[data-testid="editor-view-preview"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="relation-capsule-edit"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="object-search-input"]').setValue('other')
    await wrapper.get('[data-testid="object-search-submit"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="object-result-org:other"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="relation-predicate-select"]').setValue('partners')
    await flushPromises()
    await wrapper.get('[data-testid="insert-relation"]').trigger('click')
    await flushPromises()
    const changed = textareaValue(wrapper)
    expect(changed).toContain('[[rel:partners->org:other|')
    expect(changed).not.toContain('org:other#lnk:lnk-1')
    expect(changed).not.toContain('org:other@obs:o-doc')
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="retract-confirm-dialog"]').exists()).toBe(true)
    expect(api.calls.putWiki).toHaveLength(0)
  })
})

describe('Slice 048 QC rework: diff bounds, drafts and threads', () => {
  it('QC-023 handles a first-line change with a long shared suffix in order and folds it in concentrated view', () => {
    const lines = Array.from(
      { length: 6000 },
      (_, index) => `| row ${index} | generated reference | value-${index % 97} |`,
    )
    const original = lines.join('\n')
    const changed = ['| row changed | generated reference | value-0 |', ...lines.slice(1)].join('\n')
    const rows = diffLines(original, changed)
    expect(rows).toHaveLength(6001)
    expect(rows[0]).toMatchObject({ kind: 'removed', text: lines[0] })
    expect(rows[1]).toMatchObject({ kind: 'added', text: '| row changed | generated reference | value-0 |' })
    expect(rows[2]).toMatchObject({ kind: 'same', text: lines[1] })
    expect(rows[6000]).toMatchObject({ kind: 'same', text: lines[5999] })
    const folded = foldDiffRows(rows, 2)
    expect(folded.some((row) => row.kind === 'fold')).toBe(true)
    expect(folded.length).toBeLessThan(rows.length)
    expect(diffLines(original, original).every((row) => row.kind === 'same')).toBe(true)
  })

  it('QC-010 preserves text and summary edits made while a downgraded 202 rescue PUT is pending, and reports storage failure honestly', async () => {
    const base = baseWiki().content_markdown
    const pending = deferred<UserDraft>()
    let stored: UserDraft | null = null
    const api = new FakeWikiApi({
      putWiki: async () => {
        throw new ApiError(202, 'PERMISSION_DOWNGRADED', '权限已变化')
      },
      putDraft: async (_entity, content, summary) => {
        const draft = draftFixture(content, summary)
        pending.promise.then(() => {
          stored = draft
        })
        return await pending.promise
      },
      getDraft: async () => stored ?? absentDraft,
    })
    const wrapper = mountEditor(api)
    await flushPromises()
    await typeIntoEditor(wrapper, `${base}\n\nrescue snapshot`)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putDraft).toHaveLength(1)
    await typeIntoEditor(wrapper, `${base}\n\nnewer edit after rescue started`)
    await wrapper.get('[data-testid="summary-input"]').setValue('最新摘要')
    pending.resolve(draftFixture(`${base}\n\nrescue snapshot`, '词条修订'))
    await flushPromises()
    expect(textareaValue(wrapper)).toBe(`${base}\n\nnewer edit after rescue started`)

    const remounted = mountEditor(api)
    await flushPromises()
    expect(textareaValue(remounted)).toBe(`${base}\n\nnewer edit after rescue started`)
    expect(
      (remounted.get('[data-testid="summary-input"]').element as HTMLInputElement).value,
    ).toBe('最新摘要')

    // Summary-only edits during a pending rescue are detected too.
    localStorage.clear()
    stored = null
    const summaryPending = deferred<UserDraft>()
    const summaryApi = new FakeWikiApi({
      putWiki: async () => {
        throw new ApiError(202, 'PERMISSION_DOWNGRADED', '权限已变化')
      },
      putDraft: async (_entity, content, summary) => {
        const draft = draftFixture(content, summary)
        summaryPending.promise.then(() => {
          stored = draft
        })
        return await summaryPending.promise
      },
      getDraft: async () => stored ?? absentDraft,
    })
    const summaryWrapper = mountEditor(summaryApi)
    await flushPromises()
    await wrapper.get('[data-testid="summary-input"]')
    await typeIntoEditor(summaryWrapper, `${base}\n\nsnapshot`)
    await summaryWrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    await summaryWrapper.get('[data-testid="summary-input"]').setValue('仅摘要更新')
    summaryPending.resolve(draftFixture(`${base}\n\nsnapshot`, '词条修订'))
    await flushPromises()
    const summaryRemount = mountEditor(summaryApi)
    await flushPromises()
    expect(
      (summaryRemount.get('[data-testid="summary-input"]').element as HTMLInputElement).value,
    ).toBe('仅摘要更新')

    // Local storage failure must not claim local persistence.
    localStorage.clear()
    const failingStorage = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('quota exceeded')
    })
    const failPending = deferred<UserDraft>()
    const failApi = new FakeWikiApi({
      putWiki: async () => {
        throw new ApiError(202, 'PERMISSION_DOWNGRADED', '权限已变化')
      },
      putDraft: async () => await failPending.promise,
    })
    const failWrapper = mountEditor(failApi)
    await flushPromises()
    await typeIntoEditor(failWrapper, `${base}\n\nfirst`)
    await failWrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    await typeIntoEditor(failWrapper, `${base}\n\nsecond`)
    failPending.resolve(draftFixture(`${base}\n\nfirst`, '词条修订'))
    await flushPromises()
    const notice = failWrapper.get('[data-testid="draft-rescue-notice"]').text()
    expect(notice).toContain('本地存储不可用')
    expect(notice).not.toContain('已保存在此浏览器本地')
    failingStorage.mockRestore()
  })

  it('QC-011 isolates user:Lee Kim from user:Lee_Kim and fences deferred saves across sign-out', async () => {
    setSession('user:Lee Kim')
    const firstKey = localDraftKey(ENTITY_ID, currentDraftPrincipal())
    expect(saveLocalDraft(ENTITY_ID, 'Lee Kim draft', '摘要', { unsynced: true })).toBe(true)
    setSession('user:Lee_Kim')
    const secondKey = localDraftKey(ENTITY_ID, currentDraftPrincipal())
    expect(secondKey).not.toBe(firstKey)
    expect(readLocalDraft(ENTITY_ID)).toBeNull()
    clearLocalDraft(ENTITY_ID)
    const api = new FakeWikiApi({ getDraft: async () => absentDraft })
    const second = mountEditor(api)
    await flushPromises()
    expect(textareaValue(second)).not.toBe('Lee Kim draft')
    setSession('user:Lee Kim')
    expect(readLocalDraft(ENTITY_ID)?.content_markdown).toBe('Lee Kim draft')

    const pending = deferred<UserDraft>()
    const saveApi = new FakeWikiApi({
      putDraft: async () => await pending.promise,
    })
    const saver = mountEditor(saveApi)
    await flushPromises()
    await typeIntoEditor(saver, 'deferred by Lee Kim')
    await saver.get('[data-testid="save-draft-button"]').trigger('click')
    await flushPromises()
    setSession('user:Lee_Kim')
    expect(readLocalDraft(ENTITY_ID)).toBeNull()
    pending.resolve(draftFixture('deferred by Lee Kim', '词条修订'))
    await flushPromises()
    expect(readLocalDraft(ENTITY_ID)).toBeNull()
    setSession('user:Lee Kim')
    expect(readLocalDraft(ENTITY_ID)?.content_markdown).toBe('Lee Kim draft')
  })

  it('QC-012 preserves divergent server/local copies across reopen and restores an intentionally empty candidate', async () => {
    setSession('user:alice')
    saveLocalDraft(ENTITY_ID, 'local rescue at A', 'local A', {
      unsynced: true,
      savedAt: '2026-01-01T00:00:00Z',
    })
    const serverDraft = {
      entity_id: ENTITY_ID,
      content_markdown: 'server draft at B',
      summary: 'server B',
      updated_at: '2026-06-01T00:00:00Z',
      owner_user_id: 'user:alice',
    } as UserDraft
    const api = new FakeWikiApi({ getDraft: async () => serverDraft ?? absentDraft })
    const first = mountEditor(api)
    await flushPromises()
    expect(textareaValue(first)).toBe('server draft at B')
    expect(first.find('[data-testid="divergent-draft-choice"]').exists()).toBe(true)
    await first.get('[data-testid="restore-divergent-draft"]').trigger('click')
    await flushPromises()
    expect(textareaValue(first)).toBe('local rescue at A')

    // Reopen twice without choosing and verify both copies remain recoverable.
    localStorage.clear()
    saveLocalDraft(ENTITY_ID, 'local rescue at A', 'local A', {
      unsynced: true,
      savedAt: '2026-01-01T00:00:00Z',
    })
    for (let attempt = 0; attempt < 2; attempt += 1) {
      const reopened = mountEditor(api)
      await flushPromises()
      expect(textareaValue(reopened)).toBe('server draft at B')
      expect(reopened.find('[data-testid="divergent-draft-choice"]').exists()).toBe(true)
      await reopened.get('[data-testid="restore-divergent-draft"]').trigger('click')
      await flushPromises()
      expect(textareaValue(reopened)).toBe('local rescue at A')
      reopened.unmount()
      saveLocalDraft(ENTITY_ID, 'local rescue at A', 'local A', {
        unsynced: true,
        savedAt: '2026-01-01T00:00:00Z',
      })
    }

    // An intentionally empty newer server candidate is still recoverable.
    localStorage.clear()
    saveLocalDraft(ENTITY_ID, 'local before empty', 'local', {
      unsynced: true,
      savedAt: '2026-01-01T00:00:00Z',
    })
    const emptyApi = new FakeWikiApi({
      getDraft: async () =>
        ({
          entity_id: ENTITY_ID,
          content_markdown: '',
          summary: '清空正文',
          updated_at: '2026-06-01T00:00:00Z',
        }) as UserDraft,
    })
    const emptyWrapper = mountEditor(emptyApi)
    await flushPromises()
    expect(textareaValue(emptyWrapper)).toBe('')
    expect(emptyWrapper.find('[data-testid="divergent-draft-choice"]').exists()).toBe(true)
    await emptyWrapper.get('[data-testid="restore-divergent-draft"]').trigger('click')
    await flushPromises()
    expect(textareaValue(emptyWrapper)).toBe('local before empty')
  })

  it('QC-013 does not delete a newer checkpoint saved during Wiki PUT, discloses DELETE failure, and keeps a 202 rescue discoverable', async () => {
    const base = baseWiki().content_markdown
    const putPending = deferred<WikiPutResp>()
    let serverDraft: UserDraft | null = null
    const api = new FakeWikiApi({
      putWiki: async () => await putPending.promise,
      putDraft: async (_entity, content, summary) => {
        serverDraft = draftFixture(content, summary)
        return serverDraft
      },
      getDraft: async () => serverDraft ?? absentDraft,
    })
    const wrapper = mountEditor(api, { canGovern: true })
    await flushPromises()
    await typeIntoEditor(wrapper, `${base}\n\npublishing snapshot`)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    await typeIntoEditor(wrapper, `${base}\n\nnewer checkpoint`)
    await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putDraft).toHaveLength(1)
    putPending.resolve({ document: docFixture(`${base}\n\npublishing snapshot`, { version: 2 }) })
    await flushPromises()
    expect(api.calls.deleteDraft).toHaveLength(0)

    const reopened = mountEditor(api)
    await flushPromises()
    expect(textareaValue(reopened)).toBe(`${base}\n\nnewer checkpoint`)

    // DELETE failure records a consumed marker and never silently rehydrates.
    localStorage.clear()
    let deletedDraft: UserDraft | null = null
    const deleteFailApi = new FakeWikiApi({
      putDraft: async (_entity, content, summary) => {
        deletedDraft = draftFixture(content, summary)
        return deletedDraft
      },
      putWiki: async (_entity, req) => ({
        document: docFixture(req.content_markdown, { version: 2 }),
      }),
      deleteDraft: async () => {
        throw new Error('delete failed')
      },
      getDraft: async () => deletedDraft ?? absentDraft,
    })
    const deleteWrapper = mountEditor(deleteFailApi, { canGovern: true })
    await flushPromises()
    await typeIntoEditor(deleteWrapper, `${base}\n\nconsumed checkpoint`)
    await deleteWrapper.get('[data-testid="save-draft-button"]').trigger('click')
    await flushPromises()
    await typeIntoEditor(deleteWrapper, `${base}\n\nfinal published`)
    await deleteWrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(deleteFailApi.calls.deleteDraft).toHaveLength(1)
    expect(deleteWrapper.find('[data-testid="draft-cleanup-warning"]').exists()).toBe(true)
    const deleteReopened = mountEditor(deleteFailApi, { canGovern: true })
    await flushPromises()
    expect(textareaValue(deleteReopened)).toBe(base)
    expect(deleteReopened.find('[data-testid="draft-cleanup-warning"]').exists()).toBe(true)

    // A downgraded 202 leaves its rescue draft discoverable.
    localStorage.clear()
    let rescued: UserDraft | null = null
    const downgradeApi = new FakeWikiApi({
      putWiki: async () => {
        throw new ApiError(202, 'PERMISSION_DOWNGRADED', '权限已变化')
      },
      putDraft: async (_entity, content, summary) => {
        rescued = draftFixture(content, summary)
        return rescued
      },
      getDraft: async () => rescued ?? absentDraft,
    })
    const downgrade = mountEditor(downgradeApi)
    await flushPromises()
    await typeIntoEditor(downgrade, `${base}\n\ndowngraded rescue`)
    await downgrade.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(downgrade.emitted('saved-draft')).toBeTruthy()
    const downgradeReopen = mountEditor(downgradeApi)
    await flushPromises()
    expect(textareaValue(downgradeReopen)).toBe(`${base}\n\ndowngraded rescue`)
  })

  it('QC-029 resolving or replying to one thread keeps sibling threads, general roots and anchorless replies intact', async () => {
    const proposalMarkdown = ['# 标题', '', '第一段', '', '第二段'].join('\n')
    const roots = [
      makeComment({
        comment_id: 'c1',
        target_id: 'prop-1',
        anchor_ref: 'para:1',
        body: '第一段批注',
        resolved: false,
      }),
      makeComment({
        comment_id: 'c2',
        target_id: 'prop-1',
        anchor_ref: 'para:2',
        body: '第二段批注',
        resolved: false,
      }),
      makeComment({
        comment_id: 'cg',
        target_id: 'prop-1',
        anchor_ref: undefined as unknown as string,
        body: '总体批注',
        resolved: false,
      }),
    ]
    let comments = [...roots]
    const api = new FakeWikiApi({
      listComments: async () => ({ comments }),
      resolveComment: async (_targetId, commentId, req) => {
        const existing = comments.find((item) => item.comment_id === commentId)!
        const updated = { ...existing, resolved: req.resolved }
        comments = comments.map((item) => (item.comment_id === commentId ? updated : item))
        return updated
      },
      addComment: async (targetId, req) => {
        const reply = makeComment({
          comment_id: 'reply-1',
          target_id: targetId,
          parent_comment_id: req.parent_comment_id,
          anchor_ref: req.anchor_ref ?? undefined,
          body: req.body,
        })
        comments = [...comments, reply]
        return reply
      },
    })
    const wrapper = mountEditor(api, {
      proposalId: 'prop-1',
      proposalMarkdown,
      proposalBaseMarkdown: proposalMarkdown,
      proposalBaseVersion: 1,
      comments: roots,
    })
    await flushPromises()
    await wrapper.get('[data-testid="comment-reply-c1"]').trigger('click')
    await wrapper.get('[data-testid="comment-reply-input-c1"]').setValue('回复第一段')
    await wrapper.get('[data-testid="comment-reply-submit-c1"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="comment-item-c1"]').text()).toContain('回复第一段')
    expect(wrapper.find('[data-testid="reply-item-reply-1"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="comment-item-c2"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="comment-item-cg"]').exists()).toBe(true)

    await wrapper.get('[data-testid="comment-resolve-c1"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="comment-item-c2"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="comment-item-cg"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="general-comments-group"]').text()).toContain('总体批注')
    expect(wrapper.get('[data-testid="unresolved-comments-counter"]').text()).toContain('2')

    const selectValues = wrapper
      .get('[data-testid="comment-anchor-select"]')
      .findAll('option')
      .map((option) => (option.element as HTMLOptionElement).value)
    expect(selectValues).toContain('para:2')
    expect(selectValues).toContain('')
  })

  it('QC-012 keeps unsynced A across newer server B then C remounts and restores both exact copies', async () => {
    setSession('user:alice')
    const serverB = {
      ...draftFixture('server B', 'summary B'),
      updated_at: '2099-06-01T00:00:00Z',
    } as UserDraft
    const serverC = {
      ...draftFixture('server C', 'summary C'),
      updated_at: '2099-07-01T00:00:00Z',
    } as UserDraft
    let currentServer: UserDraft = serverB
    const api = new FakeWikiApi({ getDraft: async () => currentServer })

    saveLocalDraft(ENTITY_ID, 'local rescue A', 'summary A', {
      unsynced: true,
      savedAt: '2020-01-01T00:00:00Z',
    })
    const first = mountEditor(api)
    await flushPromises()
    expect(textareaValue(first)).toBe('server B')
    expect(first.find('[data-testid="divergent-draft-choice"]').exists()).toBe(true)
    first.unmount()

    currentServer = serverC
    const second = mountEditor(api)
    await flushPromises()
    expect(textareaValue(second)).toBe('server C')
    expect(
      (second.get('[data-testid="summary-input"]').element as HTMLInputElement).value,
    ).toBe('summary C')
    expect(second.find('[data-testid="divergent-draft-choice"]').exists()).toBe(true)
    second.unmount()

    const third = mountEditor(api)
    await flushPromises()
    expect(textareaValue(third)).toBe('server C')
    expect(
      (third.get('[data-testid="summary-input"]').element as HTMLInputElement).value,
    ).toBe('summary C')
    expect(third.find('[data-testid="divergent-draft-choice"]').exists()).toBe(true)
    await third.get('[data-testid="restore-divergent-draft"]').trigger('click')
    await flushPromises()
    expect(textareaValue(third)).toBe('local rescue A')
    expect(
      (third.get('[data-testid="summary-input"]').element as HTMLInputElement).value,
    ).toBe('summary A')

    // Intentionally empty unsynced A must survive the same B -> C remount sequence.
    localStorage.clear()
    saveLocalDraft(ENTITY_ID, '', 'empty A', {
      unsynced: true,
      savedAt: '2020-01-01T00:00:00Z',
    })
    currentServer = serverB
    const emptyFirst = mountEditor(api)
    await flushPromises()
    expect(textareaValue(emptyFirst)).toBe('server B')
    emptyFirst.unmount()

    currentServer = serverC
    const emptySecond = mountEditor(api)
    await flushPromises()
    expect(textareaValue(emptySecond)).toBe('server C')
    expect(emptySecond.find('[data-testid="divergent-draft-choice"]').exists()).toBe(true)
    await emptySecond.get('[data-testid="restore-divergent-draft"]').trigger('click')
    await flushPromises()
    expect(textareaValue(emptySecond)).toBe('')
    expect(
      (emptySecond.get('[data-testid="summary-input"]').element as HTMLInputElement).value,
    ).toBe('empty A')
  })

  it('QC-013 serializes a newer Save behind a pending cleanup DELETE and recovers only the newer checkpoint', async () => {
    const base = baseWiki().content_markdown
    for (const mode of ['document', 'proposal'] as const) {
      localStorage.clear()
      let serverDraft: UserDraft | null = null
      const deletePending = deferred<void>()
      const api = new FakeWikiApi({
        putDraft: async (_entity, content, summary) => {
          serverDraft = draftFixture(content, summary)
          return serverDraft
        },
        putWiki: async (_entity, req) =>
          mode === 'document'
            ? ({ document: docFixture(req.content_markdown, { version: 2 }) } as WikiPutResp)
            : ({
                proposal: makeProposal(req.content_markdown, {
                  proposal_id: 'prop-1',
                  base_version: 1,
                }),
              } as unknown as WikiPutResp),
        deleteDraft: async () => {
          await deletePending.promise
          serverDraft = null
        },
        getDraft: async () => serverDraft ?? absentDraft,
      })
      const wrapper = mountEditor(api, { canGovern: mode === 'document' })
      await flushPromises()
      await typeIntoEditor(wrapper, `${base}\n\ncheckpoint old`)
      await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
      await flushPromises()
      expect(api.calls.putDraft).toHaveLength(1)

      await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
      await flushPromises()
      expect(api.calls.deleteDraft).toHaveLength(1)

      await typeIntoEditor(wrapper, `${base}\n\ncheckpoint newer`)
      await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
      await flushPromises()
      // The newer Save is serialized behind the still-pending cleanup DELETE.
      expect(api.calls.putDraft).toHaveLength(1)

      deletePending.resolve()
      await flushPromises()
      expect(api.calls.putDraft).toHaveLength(2)
      expect((serverDraft as UserDraft | null)?.content_markdown).toContain('checkpoint newer')
      wrapper.unmount()

      const reopened = mountEditor(api, {
        wiki: baseWiki({ version: mode === 'document' ? 2 : 1 }),
        canGovern: mode === 'document',
      })
      await flushPromises()
      expect(textareaValue(reopened)).toContain('checkpoint newer')
      expect(textareaValue(reopened)).not.toContain('checkpoint old')
    }
  })

  it('QC-010 preserves text, summary-only and failed-storage edits made while cleanup DELETE is pending', async () => {
    const base = baseWiki().content_markdown
    const setup = (mode: 'document' | 'proposal') => {
      let serverDraft: UserDraft | null = null
      const deletePending = deferred<void>()
      const api = new FakeWikiApi({
        putDraft: async (_entity, content, summary) => {
          serverDraft = draftFixture(content, summary)
          return serverDraft
        },
        putWiki: async (_entity, req) =>
          mode === 'document'
            ? ({ document: docFixture(req.content_markdown, { version: 2 }) } as WikiPutResp)
            : ({
                proposal: makeProposal(req.content_markdown, {
                  proposal_id: 'prop-1',
                  base_version: 1,
                }),
              } as unknown as WikiPutResp),
        deleteDraft: async () => {
          await deletePending.promise
          serverDraft = null
        },
        getDraft: async () => serverDraft ?? absentDraft,
      })
      return { api, deletePending }
    }

    // 200 path: text and summary edits while DELETE is pending.
    {
      localStorage.clear()
      const { api, deletePending } = setup('document')
      const wrapper = mountEditor(api, { canGovern: true })
      await flushPromises()
      await typeIntoEditor(wrapper, `${base}\n\ncheckpoint`)
      await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
      await flushPromises()
      await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
      await flushPromises()
      expect(api.calls.deleteDraft).toHaveLength(1)
      await typeIntoEditor(wrapper, `${base}\n\nedit during cleanup`)
      await wrapper.get('[data-testid="summary-input"]').setValue('摘要 during cleanup')
      deletePending.resolve()
      await flushPromises()
      wrapper.unmount()
      const reopened = mountEditor(api, { wiki: baseWiki({ version: 2 }), canGovern: true })
      await flushPromises()
      expect(textareaValue(reopened)).toContain('edit during cleanup')
      expect(
        (reopened.get('[data-testid="summary-input"]').element as HTMLInputElement).value,
      ).toBe('摘要 during cleanup')
      reopened.unmount()
    }

    // Ordinary 202 path: summary-only edit while DELETE is pending.
    {
      localStorage.clear()
      const { api, deletePending } = setup('proposal')
      const wrapper = mountEditor(api)
      await flushPromises()
      await typeIntoEditor(wrapper, `${base}\n\ncheckpoint`)
      await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
      await flushPromises()
      await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
      await flushPromises()
      expect(api.calls.deleteDraft).toHaveLength(1)
      await wrapper.get('[data-testid="summary-input"]').setValue('仅摘要修改')
      deletePending.resolve()
      await flushPromises()
      wrapper.unmount()
      const reopened = mountEditor(api)
      await flushPromises()
      expect(
        (reopened.get('[data-testid="summary-input"]').element as HTMLInputElement).value,
      ).toBe('仅摘要修改')
      reopened.unmount()
    }

    // Failed local storage must not claim the newer snapshot was persisted.
    {
      localStorage.clear()
      const { api, deletePending } = setup('document')
      const wrapper = mountEditor(api, { canGovern: true })
      await flushPromises()
      await typeIntoEditor(wrapper, `${base}\n\ncheckpoint`)
      await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
      await flushPromises()
      await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
      await flushPromises()
      await typeIntoEditor(wrapper, `${base}\n\nedit without storage`)
      vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
        throw new Error('quota exceeded')
      })
      deletePending.resolve()
      await flushPromises()
      const notice = wrapper.get('[data-testid="draft-rescue-notice"]')
      expect(notice.text()).toContain('尚未保存到草稿')
      expect(notice.text()).toContain('本地存储不可用')
      expect(notice.text()).not.toContain('本地草稿已保存')
      expect(notice.text()).not.toContain('已保留为本地未保存草稿')
    }
  })

  it('QC-009 blocks stale prose after newer hydration, persists provenance, and merges on reopen', async () => {
    const v1 = ['# 词条', '', '段落 A', '', '段落 B', '', '结尾'].join('\n')
    const v2 = v1.replace('段落 B', '段落 B（最新版本修改）')
    const staleEdit = v1.replace('段落 A', '段落 A（我的修改）')
    let serverDraft: UserDraft | null = null
    const api = new FakeWikiApi({
      putDraft: async (_entity, content, summary) => {
        serverDraft = draftFixture(content, summary)
        return serverDraft
      },
      getDraft: async () => serverDraft ?? absentDraft,
    })
    const wrapper = mountEditor(api, {
      wiki: baseWiki({ version: 1, content_markdown: v1 }),
      canGovern: true,
    })
    await flushPromises()
    await typeIntoEditor(wrapper, staleEdit)
    await wrapper.setProps({ wiki: baseWiki({ version: 2, content_markdown: v2 }) })
    await flushPromises()
    expect(wrapper.find('[data-testid="conflict-merge-panel"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="submit-wiki-button"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putWiki).toHaveLength(0)

    await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putDraft).toHaveLength(1)
    expect(api.calls.putDraft[0].contentMarkdown).toContain('段落 A（我的修改）')
    expect(readLocalDraftProvenance(ENTITY_ID, currentDraftPrincipal())?.base_version).toBe(1)
    wrapper.unmount()

    // Reopen with the real server draft DTO (no base_version field) and v2.
    const reopened = mountEditor(api, {
      wiki: baseWiki({ version: 2, content_markdown: v2 }),
      canGovern: true,
    })
    await flushPromises()
    expect(reopened.find('[data-testid="conflict-merge-panel"]').exists()).toBe(true)
    expect(reopened.get('[data-testid="submit-wiki-button"]').attributes('disabled')).toBeDefined()
    await reopened.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putWiki).toHaveLength(0)

    await reopened.get('[data-testid="conflict-merge-mine"]').trigger('click')
    await flushPromises()
    const merged = textareaValue(reopened)
    expect(merged).toContain('段落 A（我的修改）')
    expect(merged).toContain('段落 B（最新版本修改）')
    expect(reopened.get('[data-testid="submit-wiki-button"]').attributes('disabled')).toBeUndefined()
  })

  it('QC-029 cycles unresolved proposed and deleted/base anchors in proposal Context and fences a held initial comments GET', async () => {
    const baseText = ['# 标题', '', '保留段落', '', '删除段落', '', '结尾'].join('\n')
    const propText = ['# 标题', '', '保留段落', '', '新增段落', '', '结尾'].join('\n')
    const roots = [
      makeComment({
        comment_id: 'c-base',
        target_id: 'prop-1',
        anchor_ref: 'base:line:5',
        body: '原文删除批注',
        resolved: false,
      }),
      makeComment({
        comment_id: 'c-prop',
        target_id: 'prop-1',
        anchor_ref: 'proposal:line:5',
        body: '修订新增批注',
        resolved: false,
      }),
    ]
    const api = new FakeWikiApi({ listComments: async () => ({ comments: roots }) })
    const wrapper = mountEditor(api, {
      proposalId: 'prop-1',
      proposalMarkdown: propText,
      proposalBaseMarkdown: baseText,
      proposalBaseVersion: 1,
      comments: roots,
    })
    await flushPromises()
    expect(wrapper.get('[data-testid="unresolved-comments-counter"]').text()).toContain('2')
    const seen = new Set<string>()
    for (let i = 0; i < 4; i += 1) {
      await wrapper.get('[data-testid="comment-next"]').trigger('click')
      await flushPromises()
      const baseCard = wrapper.find('[data-testid="proposal-anchor-base:line:5"]')
      if (baseCard.exists()) {
        seen.add('base')
        expect(wrapper.get('[data-testid="review-source-view"]').attributes('data-source')).toBe(
          'base',
        )
        expect(baseCard.text()).toContain('原文删除批注')
      }
      const propCard = wrapper.find('[data-testid="proposal-anchor-proposal:line:5"]')
      if (propCard.exists()) {
        seen.add('proposal')
        expect(wrapper.get('[data-testid="review-source-view"]').attributes('data-source')).toBe(
          'proposal',
        )
        expect(propCard.text()).toContain('修订新增批注')
      }
    }
    expect(seen).toEqual(new Set(['base', 'proposal']))
    wrapper.unmount()

    // Hold the initial comments GET, create a thread on the same PR, then resolve with an
    // earlier empty snapshot: the new thread and unresolved count must survive.
    const pending = deferred<{ comments: ReturnType<typeof makeComment>[] }>()
    const heldApi = new FakeWikiApi({
      listComments: () => pending.promise,
      addComment: async (targetId, req) =>
        makeComment({
          comment_id: 'c-new',
          target_id: targetId,
          anchor_ref: req.anchor_ref ?? 'para:1',
          body: req.body,
          resolved: false,
        }),
    })
    const held = mountEditor(heldApi, {
      proposalId: 'prop-1',
      proposalMarkdown: propText,
      proposalBaseMarkdown: baseText,
      proposalBaseVersion: 1,
      comments: [],
    })
    await flushPromises()
    await held.get('[data-testid="comment-open-composer"]').trigger('click')
    await held.get('[data-testid="comment-composer-input"]').setValue('新批注')
    await held.get('[data-testid="comment-submit"]').trigger('click')
    await flushPromises()
    expect(held.find('[data-testid="comment-item-c-new"]').exists()).toBe(true)
    expect(held.get('[data-testid="unresolved-comments-counter"]').text()).toContain('1')
    pending.resolve({ comments: [] })
    await flushPromises()
    expect(held.find('[data-testid="comment-item-c-new"]').exists()).toBe(true)
    expect(held.get('[data-testid="unresolved-comments-counter"]').text()).toContain('1')
  })

  it('QC-009 round 3 merges the refined conflict buffer with the latest hydration and persists it', async () => {
    const v1 = ['# 词条', '', '段落 A', '', '段落 B', '', '结尾'].join('\n')
    const v2 = v1.replace('段落 B', '段落 B（最新版本修改）')
    const staleEdit = v1.replace('段落 A', '段落 A（我的修改）')
    const refinedStale = v1.replace(
      '段落 A',
      '段落 A（我的修改·冲突面板打开后继续细化）',
    )
    const refinedA = '段落 A（我的修改·冲突面板打开后继续细化）'
    const latestB = '段落 B（最新版本修改）'
    let serverDraft: UserDraft | null = null
    const api = new FakeWikiApi({
      getDraft: async () => serverDraft ?? absentDraft,
      putDraft: async (_entity, content, summary) => {
        serverDraft = draftFixture(content, summary)
        return serverDraft
      },
      putWiki: async (_entity, req) =>
        ({ document: docFixture(req.content_markdown, { version: 3 }) } as WikiPutResp),
    })
    const wrapper = mountEditor(api, {
      wiki: baseWiki({ version: 1, content_markdown: v1 }),
      canGovern: true,
    })
    await flushPromises()
    typeIntoEditor(wrapper, staleEdit)
    await flushPromises()
    await wrapper.setProps({ wiki: baseWiki({ version: 2, content_markdown: v2 }) })
    await flushPromises()
    expect(wrapper.find('[data-testid="conflict-merge-panel"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="submit-wiki-button"]').attributes('disabled')).toBeDefined()

    typeIntoEditor(wrapper, refinedStale)
    await flushPromises()
    expect(wrapper.get('[data-testid="conflict-stale-text"]').text()).toContain(
      '冲突面板打开后继续细化',
    )
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putWiki).toHaveLength(0)

    await wrapper.get('[data-testid="conflict-merge-mine"]').trigger('click')
    await flushPromises()
    expect(textareaValue(wrapper)).toContain(refinedA)
    expect(textareaValue(wrapper)).toContain(latestB)

    await wrapper.get('[data-testid="save-draft-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putDraft).toHaveLength(1)
    expect(api.calls.putDraft[0].contentMarkdown).toContain(refinedA)
    expect(api.calls.putDraft[0].contentMarkdown).toContain(latestB)
    expect((serverDraft as UserDraft | null)?.content_markdown).toContain(refinedA)
    expect((serverDraft as UserDraft | null)?.content_markdown).toContain(latestB)

    expect(api.calls.putWiki).toHaveLength(0)
    await wrapper.get('[data-testid="submit-wiki-button"]').trigger('click')
    await flushPromises()
    expect(api.calls.putWiki).toHaveLength(1)
    expect(api.calls.putWiki[0].req.content_markdown).toContain(refinedA)
    expect(api.calls.putWiki[0].req.content_markdown).toContain(latestB)
  })

  it('QC-012 round 3 keeps rescue A intact across dirty v2 hydration and newer server C remounts', async () => {
    setSession('user:alice')
    const v1 = ['# 词条', '', '段落 B', '', '结尾'].join('\n')
    const v2 = v1.replace('段落 B', '段落 B（v2 已发布修改）')
    const bodyB = v1.replace('段落 B', '段落 B（服务器草稿 B）')
    const summaryB = '摘要 B'
    const bodyC = v1.replace('段落 B', '段落 B（服务器草稿 C）')
    const summaryC = '摘要 C'

    const readRescue = () => {
      const key = Object.keys(localStorage).find((candidate) =>
        candidate.startsWith('erya.wiki.rescue.'),
      )
      return key ? JSON.parse(localStorage.getItem(key) ?? 'null') : null
    }

    const runScenario = async (bodyA: string, summaryA: string) => {
      localStorage.clear()
      let failPut = false
      let serverDraft: UserDraft = {
        ...draftFixture(bodyB, summaryB),
        updated_at: '2026-01-01T00:00:00Z',
      }
      const api = new FakeWikiApi({
        getDraft: async () => serverDraft,
        putDraft: async (_entity, content, summary) => {
          if (failPut) throw new Error('network down')
          serverDraft = {
            ...draftFixture(content, summary),
            updated_at: '2026-02-01T00:00:00Z',
          }
          return serverDraft
        },
      })
      const initial = mountEditor(api, {
        wiki: baseWiki({ version: 1, content_markdown: v1 }),
      })
      await flushPromises()
      typeIntoEditor(initial, bodyB)
      await initial.get('[data-testid="summary-input"]').setValue(summaryB)
      await initial.get('[data-testid="save-draft-button"]').trigger('click')
      await flushPromises()
      expect(api.calls.putDraft).toHaveLength(1)
      expect(serverDraft.content_markdown).toBe(bodyB)
      expect(serverDraft.summary).toBe(summaryB)

      failPut = true
      typeIntoEditor(initial, bodyA)
      await initial.get('[data-testid="summary-input"]').setValue(summaryA)
      await initial.get('[data-testid="save-draft-button"]').trigger('click')
      await flushPromises()
      expect(readRescue()?.content_markdown).toBe(bodyA)
      expect(readRescue()?.summary).toBe(summaryA)
      initial.unmount()

      // Another browser resaves the same B body and summary with a newer timestamp.
      serverDraft = {
        ...draftFixture(bodyB, summaryB),
        updated_at: '2099-06-01T00:00:00Z',
      }
      const first = mountEditor(api, {
        wiki: baseWiki({ version: 1, content_markdown: v1 }),
      })
      await flushPromises()
      expect(textareaValue(first)).toBe(bodyB)
      expect(
        (first.get('[data-testid="summary-input"]').element as HTMLInputElement).value,
      ).toBe(summaryB)
      expect(first.find('[data-testid="divergent-draft-choice"]').exists()).toBe(true)
      expect(readRescue()?.content_markdown).toBe(bodyA)
      expect(readRescue()?.summary).toBe(summaryA)

      // Hydrate published v2 on the same pane without editing or choosing.
      await first.setProps({ wiki: baseWiki({ version: 2, content_markdown: v2 }) })
      await flushPromises()
      expect(first.find('[data-testid="divergent-draft-choice"]').exists()).toBe(true)
      expect(readRescue()?.content_markdown).toBe(bodyA)
      expect(readRescue()?.summary).toBe(summaryA)
      first.unmount()

      serverDraft = {
        ...draftFixture(bodyC, summaryC),
        updated_at: '2099-07-01T00:00:00Z',
      }
      const second = mountEditor(api, {
        wiki: baseWiki({ version: 2, content_markdown: v2 }),
      })
      await flushPromises()
      expect(textareaValue(second)).toBe(bodyC)
      expect(
        (second.get('[data-testid="summary-input"]').element as HTMLInputElement).value,
      ).toBe(summaryC)
      expect(second.find('[data-testid="divergent-draft-choice"]').exists()).toBe(true)
      second.unmount()

      const third = mountEditor(api, {
        wiki: baseWiki({ version: 2, content_markdown: v2 }),
      })
      await flushPromises()
      expect(textareaValue(third)).toBe(bodyC)
      expect(
        (third.get('[data-testid="summary-input"]').element as HTMLInputElement).value,
      ).toBe(summaryC)
      expect(third.find('[data-testid="divergent-draft-choice"]').exists()).toBe(true)
      await third.get('[data-testid="restore-divergent-draft"]').trigger('click')
      await flushPromises()
      expect(textareaValue(third)).toBe(bodyA)
      expect(
        (third.get('[data-testid="summary-input"]').element as HTMLInputElement).value,
      ).toBe(summaryA)
      third.unmount()
    }

    await runScenario(v1.replace('段落 B', '段落 B（本地救援 A）'), '摘要 A')
    await runScenario('', '空摘要 A')
  })

  it('QC-029 round 3 cycling from the returned draft reopens the source card and restores the draft', async () => {
    const baseText = ['# 标题', '', '保留段落', '', '删除段落', '', '结尾'].join('\n')
    const propText = ['# 标题', '', '保留段落', '', '新增段落', '', '结尾'].join('\n')
    const personalDraft = '# 我的草稿\n\n不能被批注导航覆盖。'
    const roots = [
      makeComment({
        comment_id: 'c-prop-r3',
        target_id: 'prop-1',
        anchor_ref: 'proposal:line:5',
        body: '修订新增批注',
        resolved: false,
      }),
      makeComment({
        comment_id: 'c-base-r3',
        target_id: 'prop-1',
        anchor_ref: 'base:line:5',
        body: '原文删除批注',
        resolved: false,
      }),
    ]
    const api = new FakeWikiApi({
      getDraft: async () => draftFixture(personalDraft, '个人草稿摘要'),
      listComments: async () => ({ comments: roots }),
    })
    const scrolled: Element[] = []
    Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', {
      configurable: true,
      value: function scrollIntoView(this: HTMLElement) {
        scrolled.push(this)
      },
    })
    const wrapper = mountEditor(api, {
      proposalId: 'prop-1',
      proposalMarkdown: propText,
      proposalBaseMarkdown: baseText,
      proposalBaseVersion: 1,
      comments: roots,
    })
    await flushPromises()
    await wrapper.get('[data-testid="return-to-draft-button"]').trigger('click')
    await flushPromises()
    expect(textareaValue(wrapper)).toBe(personalDraft)
    expect(wrapper.find('[data-testid="review-source-view"]').exists()).toBe(false)

    scrolled.length = 0
    await wrapper.get('[data-testid="comment-next"]').trigger('click')
    await flushPromises()
    const firstSource = wrapper.get('[data-testid="review-source-view"]').attributes('data-source')
    const firstCardId =
      firstSource === 'base' ? 'proposal-anchor-base:line:5' : 'proposal-anchor-proposal:line:5'
    const firstCard = wrapper.get(`[data-testid="${firstCardId}"]`)
    expect(firstCard.text()).toContain(firstSource === 'base' ? '原文删除批注' : '修订新增批注')
    expect(scrolled).toContain(firstCard.element)
    expect(wrapper.find('[data-testid="wiki-editor-textarea"]').exists()).toBe(false)

    scrolled.length = 0
    await wrapper.get('[data-testid="comment-next"]').trigger('click')
    await flushPromises()
    const secondSource = wrapper.get('[data-testid="review-source-view"]').attributes('data-source')
    expect(secondSource).not.toBe(firstSource)
    const secondCardId =
      secondSource === 'base' ? 'proposal-anchor-base:line:5' : 'proposal-anchor-proposal:line:5'
    const secondCard = wrapper.get(`[data-testid="${secondCardId}"]`)
    expect(secondCard.text()).toContain(secondSource === 'base' ? '原文删除批注' : '修订新增批注')
    expect(scrolled).toContain(secondCard.element)

    await wrapper.get('[data-testid="return-to-draft-button"]').trigger('click')
    await flushPromises()
    expect(textareaValue(wrapper)).toBe(personalDraft)
    expect(wrapper.find('[data-testid="review-source-view"]').exists()).toBe(false)
  })
})
