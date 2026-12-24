import { flushPromises } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { ApiError } from '../api/client'
import { resetSessionState, sessionState } from '../api/session'
import { resetTelemetryState } from '../stores/telemetry'
import {
  cleanupMounted,
  draft,
  ENTITY_ID,
  importRow,
  makeCatalog,
  makeReviewApi,
  mountInbox,
  openInboxTab,
  peerItem,
  proposal,
  wikiItem,
} from './reviewInboxHarness'

beforeEach(() => {
  cleanupMounted()
  resetSessionState()
  resetTelemetryState()
  localStorage.clear()
  sessionState.principalKind = 'HUMAN'
  sessionState.identityId = 'user:reviewer'
})

afterEach(() => {
  cleanupMounted()
})

describe('ReviewInboxView', () => {
  it('approval queue distinguishes PENDING_SOURCE vs PENDING_TARGET, sends side + expected_version + comment, and surfaces wiki proposal ledger mutations above approve', async () => {
    const source = peerItem({
      kind: 'PEER_LINK_SOURCE',
      link_id: 'link-src',
      version: 3,
      space_path: '/org/source',
    })
    const target = peerItem({
      kind: 'PEER_LINK_TARGET',
      link_id: 'link-tgt',
      version: 2,
      is_modification_review: true,
      space_path: '/org/target',
    })
    const wiki = wikiItem({
      proposal_id: 'prop-9',
      unresolved_comment_count: 1,
      pending_ledger_adds: [
        {
          kind: 'rel',
          predicate: 'invests_in',
          direction: '->',
          entity_id: 'person:source',
          args: [{ kind: 'ENTITY', value: 'org:target' }],
          observation_id: 'obs-1',
        },
        { kind: 'obs', observation_id: 'obs-2', phrase: '合作备忘录' },
      ],
      retract_links: [
        { kind: 'claim', claim_id: 'clm-1', reason: '依据已撤回' },
        { kind: 'link', link_id: 'lnk-7', reason: '关系过时' },
      ],
    })

    const { api, calls, baseCalls } = makeReviewApi({
      getInbox: async () => ({ items: [source, target, wiki] }),
      listProposals: async () => ({
        proposals: [
          proposal({
            proposal_id: 'prop-9',
            summary: '补充合作背景',
            proposed_markdown: '# 新正文\n\n详细内容',
          }),
        ],
      }),
      reviewWikiProposal: async (proposalId) => ({
        proposal: proposal({ proposal_id: proposalId }),
      }),
    })

    const wrapper = await mountInbox(api, { spacePath: '/org/research' })

    expect(wrapper.get('[data-testid="approval-count"]').text()).toContain('3')
    expect(wrapper.get('[data-testid="peer-status"]').text()).toContain('待源目录确认')
    expect(wrapper.get('[data-testid="inspector-peer-status"]').text()).toContain('待源目录确认')
    expect(wrapper.get('[data-testid="spo-subject"]').text()).toContain('启明创投二期基金')
    expect(wrapper.get('[data-testid="spo-predicate"]').text()).toContain('invests_in')
    expect(wrapper.get('[data-testid="spo-object"]').text()).toContain('浦东星河实业有限公司')

    expect(wrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-testid="reject-button"]').attributes('disabled')).toBeDefined()

    await wrapper.get('[data-testid="review-comment"]').setValue('同意源目录审核')
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()

    expect(calls.reviewLink).toHaveLength(1)
    expect(calls.reviewLink[0]).toEqual({
      linkId: 'link-src',
      req: {
        side: 'SOURCE',
        expected_version: 3,
        approve: true,
        comment: '同意源目录审核',
      },
    })

    await wrapper.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="inbox-item-1"] [data-testid="peer-status"]').text()).toContain(
      '待目标目录确认 · 修改重审 v1 → v2',
    )
    expect(wrapper.get('[data-testid="inspector-peer-status"]').text()).toContain(
      '待目标目录确认 · 修改重审 v1 → v2',
    )

    await wrapper.get('[data-testid="review-comment"]').setValue('目标目录确认通过')
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()

    expect(calls.reviewLink).toHaveLength(2)
    expect(calls.reviewLink[1]).toEqual({
      linkId: 'link-tgt',
      req: {
        side: 'TARGET',
        expected_version: 2,
        approve: true,
        comment: '目标目录确认通过',
      },
    })

    await wrapper.get('[data-testid="inbox-item-2"] button').trigger('click')
    await flushPromises()

    expect(baseCalls.listProposals).toHaveLength(1)
    expect(baseCalls.listProposals[0].query.entity_id).toBe(ENTITY_ID)
    expect(wrapper.get('[data-testid="proposal-markdown"]').text()).toContain('详细内容')
    expect(wrapper.get('[data-testid="unresolved-comment-warning"]').text()).toContain('1')
    expect(wrapper.get('[data-testid="pending-ledger-adds"]').text()).toContain('invests_in')
    expect(wrapper.get('[data-testid="pending-ledger-adds"]').text()).toContain('obs-2')
    expect(wrapper.get('[data-testid="pending-retract-links"]').text()).toContain('clm-1')
    expect(wrapper.get('[data-testid="pending-retract-links"]').text()).toContain('依据已撤回')
    expect(wrapper.get('[data-testid="pending-retract-links"]').text()).toContain('lnk-7')
    expect(wrapper.get('[data-testid="pending-retract-links"]').text()).toContain('关系过时')

    const ledgerElement = wrapper.get('[data-testid="ledger-mutations"]').element
    const approveElement = wrapper.get('[data-testid="approve-button"]').element
    expect(
      ledgerElement.compareDocumentPosition(approveElement) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()

    await wrapper.get('[data-testid="review-comment"]').setValue('建议内容已核对')
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()

    expect(calls.reviewWikiProposal).toHaveLength(1)
    expect(calls.reviewWikiProposal[0]).toEqual({
      proposalId: 'prop-9',
      req: { approve: true, comment: '建议内容已核对' },
    })
    expect(calls.reviewLink).toHaveLength(2)
  })

  it('SpaceSettingsPanel parses 409 PREDICATE_CONFLICT details.conflicts, collects aliases, and retries imports save', async () => {
    const catalog = makeCatalog({
      spacePath: '/org/research',
      space: { imports: [importRow('/org/other')] },
    })
    let attempts = 0
    const { api, calls } = makeReviewApi({
      getCatalog: async () => catalog,
      setSpaceImports: async () => {
        attempts += 1
        if (attempts === 1) {
          throw new ApiError(409, 'PREDICATE_CONFLICT', 'predicate conflict', {
            conflicts: [{ predicate: 'partners', spaces: ['/org/other'] }],
          })
        }
        return {}
      },
    })

    const wrapper = await mountInbox(api, {
      spacePath: '/org/research',
      initialTab: 'settings',
    })

    expect(wrapper.find('[data-testid="space-settings-panel"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="settings-import-row-0"]').exists()).toBe(true)
    expect(
      (wrapper.get('[data-testid="settings-import-space-0"]').element as HTMLInputElement).value,
    ).toBe('/org/other')

    await wrapper.get('[data-testid="settings-imports-save"]').trigger('click')
    await flushPromises()

    expect(calls.setSpaceImports).toHaveLength(1)
    expect(calls.setSpaceImports[0]).toEqual({
      space_path: '/org/research',
      imports: [{ space_path: '/org/other', mode: 'ONTOLOGY_AND_RULES' }],
    })
    expect(wrapper.find('[data-testid="predicate-conflict-dialog"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="conflict-row-0"]').text()).toContain('partners')
    expect(wrapper.get('[data-testid="conflict-row-0"]').text()).toContain('/org/other')

    expect(wrapper.get('[data-testid="conflict-resolve"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="conflict-alias-0"]').setValue('partners')
    expect(wrapper.get('[data-testid="conflict-resolve"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-testid="conflict-validation"]').text().trim().length).toBeGreaterThan(0)

    await wrapper.get('[data-testid="conflict-alias-0"]').setValue('partners_v2')
    await flushPromises()
    expect(wrapper.get('[data-testid="conflict-resolve"]').attributes('disabled')).toBeUndefined()
    await wrapper.get('[data-testid="conflict-resolve"]').trigger('click')
    await flushPromises()

    expect(calls.setSpaceImports).toHaveLength(2)
    expect(calls.setSpaceImports[1].space_path).toBe('/org/research')
    expect(calls.setSpaceImports[1].imports).toHaveLength(1)
    expect(calls.setSpaceImports[1].imports[0].predicate_aliases).toEqual({
      partners: 'partners_v2',
    })
    expect(wrapper.find('[data-testid="predicate-conflict-dialog"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="settings-alert"]').text()).toContain('已保存')
  })

  it('BotRollbackPane previews with dry_run true before committing dry_run false with a mandatory reason', async () => {
    const { api, calls } = makeReviewApi({
      rollbackBot: async (req) => ({
        accepted: true,
        result: {
          tombstone_count: 7,
          rolled_back_rev_ids: [11, 12],
          skipped_approved_ids: [13],
          flagged_receipt_ids: req.req.dry_run ? ['rcpt-1'] : undefined,
          reopened_inquiries: req.req.dry_run ? ['inq-1'] : undefined,
        },
      }),
    })

    const wrapper = await mountInbox(api, {
      spacePath: '/org/research',
      initialTab: 'rollback',
    })

    expect(wrapper.find('[data-testid="bot-rollback-pane"]').exists()).toBe(true)
    expect(
      (wrapper.get('[data-testid="rollback-space"]').element as HTMLInputElement).value,
    ).toBe('/org/research')
    await wrapper.get('[data-testid="rollback-agent"]').setValue('agent:rogue')
    await wrapper.get('[data-testid="rollback-batch"]').setValue('batch-7')
    await wrapper.get('[data-testid="preview-button"]').trigger('click')
    await flushPromises()

    expect(calls.rollbackBot).toHaveLength(1)
    expect(calls.rollbackBot[0].space_path).toBe('/org/research')
    expect(calls.rollbackBot[0].req).toMatchObject({
      agent_identity: 'agent:rogue',
      batch_id: 'batch-7',
      reason: '预览回退范围',
      include_human_approved: false,
      dry_run: true,
    })
    expect(wrapper.get('[data-testid="preview-tombstone-count"]').text()).toContain('7')
    expect(wrapper.get('[data-testid="preview-rolled-back-revs"]').text()).toContain('11')
    expect(wrapper.get('[data-testid="preview-rolled-back-revs"]').text()).toContain('12')
    expect(wrapper.get('[data-testid="preview-skipped-approved"]').text()).toContain('13')
    expect(wrapper.get('[data-testid="preview-flagged-receipts"]').text()).toContain('rcpt-1')
    expect(wrapper.get('[data-testid="preview-reopened-inquiries"]').text()).toContain('inq-1')

    expect(wrapper.get('[data-testid="commit-button"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="rollback-reason"]').setValue('污染数据回退')
    await flushPromises()
    expect(wrapper.get('[data-testid="commit-button"]').attributes('disabled')).toBeUndefined()
    await wrapper.get('[data-testid="commit-button"]').trigger('click')
    await flushPromises()

    expect(calls.rollbackBot).toHaveLength(2)
    expect(calls.rollbackBot[1].req).toMatchObject({
      agent_identity: 'agent:rogue',
      batch_id: 'batch-7',
      reason: '污染数据回退',
      include_human_approved: false,
      dry_run: false,
    })
    expect(calls.rollbackBot.map((call) => call.req.dry_run)).toEqual([true, false])
    expect(wrapper.find('[data-testid="rollback-committed-result"]').exists()).toBe(true)
  })

  it('lists drafts with continue/delete actions and shows revoked links with relaunch links', async () => {
    const catalog = makeCatalog({
      spacePath: '/org/wiki',
      peerLinks: {
        'link-revoked': {
          link_id: 'link-revoked',
          source_space_path: '/org/wiki',
          source_entity_id: ENTITY_ID,
          target_space_path: '/org/other',
          target_entity_id: 'org:target',
          predicate: 'invests_in',
          status: 'REVOKED',
          revoked_by_actor: 'user:admin',
          revoked_by_space: '/org/other',
          revoke_reason: '合作终止',
        },
      },
    })
    const { api, baseCalls } = makeReviewApi({
      getCatalog: async () => catalog,
      listDrafts: async () => ({ drafts: [draft()] }),
    })

    const draftsWrapper = await mountInbox(api, { initialTab: 'drafts' })
    expect(draftsWrapper.find('[data-testid="drafts-pane"]').exists()).toBe(true)
    expect(draftsWrapper.get('[data-testid="draft-item-0"]').text()).toContain(ENTITY_ID)
    expect(draftsWrapper.get('[data-testid="draft-item-0"]').text()).toContain('草稿摘要')
    const continueLink = draftsWrapper.get('[data-testid="draft-continue-0"]')
    expect(continueLink.attributes('href')).toContain(`/wiki/${encodeURIComponent(ENTITY_ID)}`)
    expect(continueLink.attributes('href')).toContain('tab=edit')

    await draftsWrapper.get('[data-testid="draft-delete-0"]').trigger('click')
    expect(baseCalls.deleteDraft).toHaveLength(0)
    expect(draftsWrapper.get('[data-testid="draft-delete-0"]').text()).toContain('确认废弃')
    await draftsWrapper.get('[data-testid="draft-delete-0"]').trigger('click')
    await flushPromises()
    expect(baseCalls.deleteDraft).toEqual([ENTITY_ID])
    expect(draftsWrapper.find('[data-testid="draft-item-0"]').exists()).toBe(false)

    const revokedWrapper = await mountInbox(api, { initialTab: 'revoked' })
    expect(revokedWrapper.find('[data-testid="revoked-links-pane"]').exists()).toBe(true)
    expect(revokedWrapper.get('[data-testid="revoked-notice"]').text()).toContain('不可直接撤销')
    expect(revokedWrapper.get('[data-testid="revoked-item-0"]').text()).toContain('invests_in')
    expect(revokedWrapper.get('[data-testid="revoked-item-0"]').text()).toContain('user:admin')
    expect(revokedWrapper.get('[data-testid="revoked-item-0"]').text()).toContain('合作终止')
    const relaunch = revokedWrapper.get('[data-testid="revoke-relaunch-0"]')
    expect(relaunch.attributes('href')).toContain(`/wiki/${encodeURIComponent(ENTITY_ID)}`)
    expect(relaunch.attributes('href')).toContain('action=link')
    expect(relaunch.attributes('href')).toContain('target=org:target')
  })

  it('applies and clears space/entity scope capsules and forwards scope to inbox queries', async () => {
    const { api, baseCalls } = makeReviewApi({
      getInbox: async () => ({ items: [peerItem()] }),
    })
    const wrapper = await mountInbox(api)

    expect(wrapper.find('[data-testid="scope-global"]').exists()).toBe(true)
    await wrapper.get('[data-testid="scope-space-input"]').setValue('/org/research')
    await wrapper.get('[data-testid="scope-entity-input"]').setValue('person:source')
    await wrapper.get('[data-testid="scope-apply"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-testid="scope-space-capsule"]').text()).toContain('/org/research')
    expect(wrapper.get('[data-testid="scope-entity-capsule"]').text()).toContain('person:source')
    const lastQuery = baseCalls.getInbox[baseCalls.getInbox.length - 1]
    expect(lastQuery.space).toBe('/org/research')
    expect(lastQuery.entity_id).toBe('person:source')

    await wrapper.get('[data-testid="clear-scope"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="scope-global"]').exists()).toBe(true)
    const clearedQuery = baseCalls.getInbox[baseCalls.getInbox.length - 1]
    expect(clearedQuery.space).toBeUndefined()
    expect(clearedQuery.entity_id).toBeUndefined()

    await wrapper.get('[data-testid="scope-space-input"]').setValue('/org/research')
    await wrapper.get('[data-testid="scope-apply"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="scope-clear-all"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="scope-global"]').exists()).toBe(true)
  })

  it('blocks approve, reject, revoke, and bot rollback when comment or reason is empty or whitespace', async () => {
    const { api, calls, baseCalls } = makeReviewApi({
      getInbox: async () => ({ items: [peerItem()] }),
      rollbackBot: async () => ({ accepted: true, result: { tombstone_count: 0 } }),
    })
    const wrapper = await mountInbox(api, { spacePath: '/org/research' })

    expect(wrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-testid="reject-button"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="review-comment"]').setValue('   ')
    await flushPromises()
    expect(wrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-testid="reject-button"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await wrapper.get('[data-testid="reject-button"]').trigger('click')
    expect(calls.reviewLink).toHaveLength(0)

    expect(wrapper.get('[data-testid="revoke-button"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="revoke-reason"]').setValue('   ')
    await flushPromises()
    expect(wrapper.get('[data-testid="revoke-button"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="revoke-button"]').trigger('click')
    expect(baseCalls.revokeLink).toHaveLength(0)

    await openInboxTab(wrapper, 'rollback')
    await wrapper.get('[data-testid="rollback-agent"]').setValue('agent:rogue')
    await wrapper.get('[data-testid="rollback-batch"]').setValue('batch-7')
    await wrapper.get('[data-testid="preview-button"]').trigger('click')
    await flushPromises()
    expect(calls.rollbackBot).toHaveLength(1)
    expect(wrapper.get('[data-testid="commit-button"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="rollback-reason"]').setValue('   ')
    await flushPromises()
    expect(wrapper.get('[data-testid="commit-button"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="commit-button"]').trigger('click')
    expect(calls.rollbackBot).toHaveLength(1)
  })

  it('handles 409 STALE_LINK_VERSION by refreshing the latest version with a human-readable alert', async () => {
    let inboxCalls = 0
    const { api, calls, baseCalls } = makeReviewApi({
      getInbox: async () => {
        inboxCalls += 1
        return {
          items: [
            peerItem({
              kind: 'PEER_LINK_SOURCE',
              link_id: 'link-src',
              version: inboxCalls === 1 ? 1 : 2,
            }),
          ],
        }
      },
      reviewLink: async () => {
        if (calls.reviewLink.length === 1) {
          throw new ApiError(409, 'STALE_LINK_VERSION', 'stale link version')
        }
        return {}
      },
    })
    const wrapper = await mountInbox(api)

    await wrapper.get('[data-testid="review-comment"]').setValue('批准')
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-testid="review-alert"]').text()).toBe(
      '对方刚刚修改了该申请内容，已为你刷新最新版本，请重新确认后再审批。',
    )
    expect(baseCalls.getInbox).toHaveLength(2)
    expect((wrapper.get('[data-testid="review-comment"]').element as HTMLTextAreaElement).value).toBe(
      '',
    )
    expect(wrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeDefined()

    await wrapper.get('[data-testid="review-comment"]').setValue('重新确认批准')
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()
    expect(calls.reviewLink).toHaveLength(2)
    expect(calls.reviewLink[1].req.expected_version).toBe(2)
  })

  it('handles 409 STALE_WIKI_VERSION by refreshing the latest proposal with a human-readable alert', async () => {
    let inboxCalls = 0
    const { api, calls, baseCalls } = makeReviewApi({
      getInbox: async () => {
        inboxCalls += 1
        return {
          items: [
            wikiItem({
              proposal_id: 'prop-9',
              unresolved_comment_count: 0,
            }),
          ],
        }
      },
      listProposals: async () => ({
        proposals: [
          proposal({
            proposal_id: 'prop-9',
            proposed_markdown: inboxCalls === 1 ? '# 旧正文' : '# 最新正文',
          }),
        ],
      }),
      reviewWikiProposal: async () => {
        if (calls.reviewWikiProposal.length === 1) {
          throw new ApiError(409, 'STALE_WIKI_VERSION', 'stale wiki version')
        }
        return { proposal: proposal({ proposal_id: 'prop-9' }) }
      },
    })
    const wrapper = await mountInbox(api)

    await wrapper.get('[data-testid="review-comment"]').setValue('批准词条')
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-testid="review-alert"]').text()).toBe(
      '该词条刚刚被修改，已为你刷新最新版本，请重新确认后再审批。',
    )
    expect(baseCalls.getInbox).toHaveLength(2)
    expect(wrapper.get('[data-testid="proposal-markdown"]').text()).toContain('最新正文')
    expect((wrapper.get('[data-testid="review-comment"]').element as HTMLTextAreaElement).value).toBe(
      '',
    )

    await wrapper.get('[data-testid="review-comment"]').setValue('重新确认词条')
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()
    expect(calls.reviewWikiProposal).toHaveLength(2)
    expect(calls.reviewWikiProposal[1].req).toEqual({
      approve: true,
      comment: '重新确认词条',
    })
  })
})
