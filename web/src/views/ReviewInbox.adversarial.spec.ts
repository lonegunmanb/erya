import { flushPromises } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { resetSessionState, sessionState } from '../api/session'
import { resetTelemetryState } from '../stores/telemetry'
import {
  cleanupMounted,
  draft,
  importRow,
  makeCatalog,
  makeReviewApi,
  mountInbox,
  mountWorkspace,
  openInboxTab,
  openWorkspacePendingTab,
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

describe('ReviewInbox adversarial', () => {
  it('renders zero jargon or arrows across all inbox tabs', async () => {
    const catalog = makeCatalog({
      spacePath: '/org/research',
      space: { imports: [importRow('/org/other')] },
      peerLinks: {
        'link-revoked': {
          link_id: 'link-revoked',
          source_space_path: '/org/research',
          source_entity_id: 'person:source',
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
    const { api } = makeReviewApi({
      getCatalog: async () => catalog,
      getInbox: async () => ({
        items: [
          peerItem({ kind: 'PEER_LINK_SOURCE', link_id: 'link-src', version: 1 }),
          peerItem({ kind: 'PEER_LINK_TARGET', link_id: 'link-tgt', version: 2 }),
          wikiItem({
            proposal_id: 'prop-1',
            pending_ledger_adds: [
              { kind: 'rel', predicate: 'invests_in', direction: '->', entity_id: 'person:source' },
            ],
            retract_links: [{ kind: 'claim', claim_id: 'clm-1', reason: '依据已撤回' }],
          }),
        ],
      }),
      listProposals: async () => ({ proposals: [proposal()] }),
      listDrafts: async () => ({ drafts: [draft()] }),
      rollbackBot: async () => ({ accepted: true, result: { tombstone_count: 0 } }),
    })

    const wrapper = await mountInbox(api, { spacePath: '/org/research' })
    const seen: string[] = []

    seen.push(wrapper.text())
    await wrapper.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    seen.push(wrapper.text())
    await wrapper.get('[data-testid="inbox-item-2"] button').trigger('click')
    await flushPromises()
    seen.push(wrapper.text())

    for (const tab of ['drafts', 'revoked', 'rollback', 'settings']) {
      await openInboxTab(wrapper, tab)
      seen.push(wrapper.text())
    }

    const rendered = seen.join('\n')
    for (const banned of ['┄┄▶', 'POST /api/v1/', 'PeerLink', 'PermGovern', 'PENDING_SOURCE', 'PENDING_TARGET']) {
      expect(rendered).not.toContain(banned)
    }
    expect(rendered).toContain('待源目录确认')
    expect(rendered).toContain('待目标目录确认')
    expect(rendered).toContain('引入设置')
  })

  it('enforces anti-self-approval and anti-agent-approval guards in UI', async () => {
    sessionState.principalKind = 'HUMAN'
    sessionState.identityId = 'user:alice'
    const selfItem = peerItem({
      author_principal: { kind: 'USER', identity_id: 'user:alice' },
    })
    const onBehalfItem = peerItem({
      link_id: 'link-on-behalf',
      author_principal: {
        kind: 'AGENT',
        identity_id: 'agent:helper',
        on_behalf_of_user: 'user:alice',
      },
    })
    const selfWiki = wikiItem({
      proposal_id: 'prop-self',
      author_principal: { kind: 'USER', identity_id: 'user:alice' },
    })
    const { api: selfApi, calls: selfCalls } = makeReviewApi({
      getInbox: async () => ({ items: [selfItem, onBehalfItem, selfWiki] }),
      listProposals: async () => ({ proposals: [proposal({ proposal_id: 'prop-self' })] }),
    })
    const selfWrapper = await mountInbox(selfApi)
    expect(selfWrapper.get('[data-testid="approval-guard-message"]').text()).toContain(
      '不能审批自己提交的申请',
    )
    await selfWrapper.get('[data-testid="review-comment"]').setValue('自己批准')
    await flushPromises()
    expect(selfWrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeDefined()
    expect(selfWrapper.get('[data-testid="reject-button"]').attributes('disabled')).toBeDefined()
    await selfWrapper.get('[data-testid="approve-button"]').trigger('click')
    expect(selfCalls.reviewLink).toHaveLength(0)

    await selfWrapper.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    expect(selfWrapper.get('[data-testid="approval-guard-message"]').text()).toContain(
      '不能审批自己提交的申请',
    )
    expect(selfWrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeDefined()

    await selfWrapper.get('[data-testid="inbox-item-2"] button').trigger('click')
    await flushPromises()
    expect(selfWrapper.get('[data-testid="approval-guard-message"]').text()).toContain(
      '不能审批自己提交的申请',
    )
    expect(selfWrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeDefined()
    expect(selfCalls.reviewWikiProposal).toHaveLength(0)
    selfWrapper.unmount()

    sessionState.principalKind = 'AGENT'
    sessionState.identityId = 'agent:bot'
    const { api: agentApi, calls: agentCalls } = makeReviewApi({
      getCatalog: async () => makeCatalog({ spacePath: '/org/research' }),
      getInbox: async () => ({ items: [peerItem()] }),
      rollbackBot: async () => ({ accepted: true, result: { tombstone_count: 0 } }),
    })
    const agentWrapper = await mountInbox(agentApi, { spacePath: '/org/research' })
    expect(agentWrapper.get('[data-testid="approval-guard-message"]').text()).toContain(
      'AI 助手不能审批',
    )
    await agentWrapper.get('[data-testid="review-comment"]').setValue('AI 批准')
    await flushPromises()
    expect(agentWrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeDefined()
    await agentWrapper.get('[data-testid="approve-button"]').trigger('click')
    expect(agentCalls.reviewLink).toHaveLength(0)

    await openInboxTab(agentWrapper, 'rollback')
    expect(agentWrapper.get('[data-testid="rollback-guard"]').text()).toContain('人类')
    await agentWrapper.get('[data-testid="rollback-agent"]').setValue('agent:bot')
    await agentWrapper.get('[data-testid="rollback-batch"]').setValue('batch-1')
    expect(agentWrapper.get('[data-testid="preview-button"]').attributes('disabled')).toBeDefined()
    expect(agentWrapper.get('[data-testid="commit-button"]').attributes('disabled')).toBeDefined()
    await agentWrapper.get('[data-testid="preview-button"]').trigger('click')
    expect(agentCalls.rollbackBot).toHaveLength(0)

    await openInboxTab(agentWrapper, 'settings')
    expect(agentWrapper.get('[data-testid="settings-guard"]').text()).toContain('人类')
    expect(agentWrapper.get('[data-testid="settings-save-visibility"]').attributes('disabled')).toBeDefined()
    expect(agentWrapper.get('[data-testid="settings-imports-save"]').attributes('disabled')).toBeDefined()
  })

  it('clearing imports sends an empty array rather than null', async () => {
    const catalog = makeCatalog({
      spacePath: '/org/research',
      space: { imports: [importRow('/org/other')] },
    })
    const { api, calls } = makeReviewApi({
      getCatalog: async () => catalog,
    })
    const wrapper = await mountInbox(api, {
      spacePath: '/org/research',
      initialTab: 'settings',
    })
    expect(wrapper.find('[data-testid="settings-import-row-0"]').exists()).toBe(true)

    await wrapper.get('[data-testid="settings-imports-clear"]').trigger('click')
    await flushPromises()

    expect(calls.setSpaceImports).toHaveLength(1)
    const payload = calls.setSpaceImports[0]
    expect(payload.space_path).toBe('/org/research')
    expect(Array.isArray(payload.imports)).toBe(true)
    expect(payload.imports).not.toBeNull()
    expect(payload.imports).toEqual([])
    expect(wrapper.find('[data-testid="settings-imports-empty"]').exists()).toBe(true)
  })

  it('escapes XSS payloads in proposal, evidence, draft, and revoked link copy', async () => {
    const imgPayload = '<img src=x onerror=alert(1)>'
    const scriptPayload = "<script>alert('xss')</script>"
    const catalog = makeCatalog({
      spacePath: '/org/research',
      peerLinks: {
        'link-revoked': {
          link_id: 'link-revoked',
          source_space_path: '/org/research',
          source_entity_id: 'person:source',
          target_space_path: '/org/other',
          target_entity_id: 'org:target',
          predicate: imgPayload,
          status: 'REVOKED',
          revoked_by_actor: imgPayload,
          revoked_by_space: '/org/other',
          revoke_reason: scriptPayload,
        },
      },
    })
    const { api } = makeReviewApi({
      getCatalog: async () => catalog,
      getInbox: async () => ({
        items: [
          peerItem({
            summary: imgPayload,
            source: { entity_id: 'person:source', space_path: '/org/source', name: imgPayload },
            target: { entity_id: 'org:target', space_path: '/org/target', name: imgPayload },
          }),
          wikiItem({
            proposal_id: 'prop-xss',
            summary: imgPayload,
            pending_ledger_adds: [
              { kind: 'obs', observation_id: 'obs-xss', phrase: imgPayload },
            ],
            retract_links: [{ kind: 'claim', claim_id: 'clm-xss', reason: imgPayload }],
          }),
        ],
      }),
      listProposals: async () => ({
        proposals: [
          proposal({
            proposal_id: 'prop-xss',
            summary: imgPayload,
            proposed_markdown: `# 标题\n\n${scriptPayload}\n\n${imgPayload}`,
          }),
        ],
      }),
      listDrafts: async () => ({ drafts: [draft({ summary: imgPayload })] }),
    })

    const wrapper = await mountInbox(api, { spacePath: '/org/research' })
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.find('script').exists()).toBe(false)
    expect(wrapper.html()).toContain('&lt;img')

    await wrapper.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.find('script').exists()).toBe(false)
    expect(wrapper.html()).not.toContain(`<img src=x`)
    expect(wrapper.html()).not.toContain(`<script>alert('xss')</script>`)
    expect(wrapper.get('[data-testid="pending-retract-links"]').html()).toContain('&lt;img')

    await openInboxTab(wrapper, 'drafts')
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.get('[data-testid="draft-item-0"]').html()).toContain('&lt;img')

    await openInboxTab(wrapper, 'revoked')
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.find('script').exists()).toBe(false)
    expect(wrapper.get('[data-testid="revoked-item-0"]').html()).toContain('&lt;img')
    expect(wrapper.get('[data-testid="revoked-item-0"]').html()).not.toContain(
      `<script>alert('xss')</script>`,
    )
  })

  it('maps cross-space PENDING_SOURCE vs PENDING_TARGET side and trims comments on reject', async () => {
    const source = peerItem({
      kind: 'PEER_LINK_SOURCE',
      link_id: 'link-src',
      version: 5,
      space_path: '/org/source',
    })
    const target = peerItem({
      kind: 'PEER_LINK_TARGET',
      link_id: 'link-tgt',
      version: 9,
      space_path: '/org/target',
    })
    const { api, calls } = makeReviewApi({
      getInbox: async () => ({ items: [source, target] }),
    })
    const wrapper = await mountInbox(api)

    await wrapper.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="review-comment"]').setValue('  拒绝：证据不足  ')
    await wrapper.get('[data-testid="reject-button"]').trigger('click')
    await flushPromises()

    expect(calls.reviewLink).toHaveLength(1)
    expect(calls.reviewLink[0]).toEqual({
      linkId: 'link-tgt',
      req: {
        side: 'TARGET',
        expected_version: 9,
        approve: false,
        comment: '拒绝：证据不足',
      },
    })

    await wrapper.get('[data-testid="inbox-item-0"] button').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="review-comment"]').setValue('源目录驳回')
    await wrapper.get('[data-testid="reject-button"]').trigger('click')
    await flushPromises()

    expect(calls.reviewLink).toHaveLength(2)
    expect(calls.reviewLink[1]).toEqual({
      linkId: 'link-src',
      req: {
        side: 'SOURCE',
        expected_version: 5,
        approve: false,
        comment: '源目录驳回',
      },
    })
  })

  it('embeds reusable ApprovalQueuePane in WikiWorkspace pending tab with ledger mutations and working approvals', async () => {
    const wiki = wikiItem({
      proposal_id: 'prop-embed',
      unresolved_comment_count: 0,
      pending_ledger_adds: [
        { kind: 'rel', predicate: 'invests_in', direction: '->', entity_id: 'person:source' },
      ],
      retract_links: [{ kind: 'claim', claim_id: 'clm-embed', reason: '依据已撤回' }],
    })
    const peer = peerItem({
      kind: 'PEER_LINK_TARGET',
      link_id: 'link-embed',
      version: 4,
      space_path: '/org/wiki',
    })
    const { api, calls, baseCalls } = makeReviewApi({
      getInbox: async () => ({ items: [wiki, peer] }),
      listProposals: async () => ({
        proposals: [proposal({ proposal_id: 'prop-embed', proposed_markdown: '# 待审正文' })],
      }),
      reviewLink: async () => ({}),
    })
    const wrapper = await mountWorkspace(api, { canGovern: true })
    await openWorkspacePendingTab(wrapper)

    expect(wrapper.find('[data-testid="approval-queue"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="wiki-proposal-review"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="pending-ledger-adds"]').text()).toContain('invests_in')
    expect(wrapper.get('[data-testid="pending-retract-links"]').text()).toContain('clm-embed')
    const ledger = wrapper.get('[data-testid="ledger-mutations"]').element
    const approve = wrapper.get('[data-testid="approve-button"]').element
    expect(ledger.compareDocumentPosition(approve) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()

    await wrapper.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="spo-box"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="inspector-peer-status"]').text()).toContain('待目标目录确认')
    await wrapper.get('[data-testid="review-comment"]').setValue('词条目录确认')
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()

    expect(calls.reviewLink).toHaveLength(1)
    expect(calls.reviewLink[0]).toEqual({
      linkId: 'link-embed',
      req: {
        side: 'TARGET',
        expected_version: 4,
        approve: true,
        comment: '词条目录确认',
      },
    })
    expect(baseCalls.getInbox.length).toBeGreaterThanOrEqual(2)
    expect(wrapper.find('[data-testid="approval-queue"]').exists()).toBe(true)
  })

  it('blocks embedded workspace pending approvals when canGovern is false', async () => {
    const { api, calls } = makeReviewApi({
      getInbox: async () => ({ items: [peerItem({ kind: 'PEER_LINK_SOURCE', link_id: 'link-1' })] }),
    })
    const wrapper = await mountWorkspace(api, { canGovern: false })
    await openWorkspacePendingTab(wrapper)

    expect(wrapper.find('[data-testid="approval-queue"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="approval-guard-message"]').text()).toContain(
      '仅人类目录管理员可执行审批操作。',
    )
    await wrapper.get('[data-testid="review-comment"]').setValue('批准')
    await flushPromises()
    expect(wrapper.get('[data-testid="approve-button"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="approve-button"]').trigger('click')
    expect(calls.reviewLink).toHaveLength(0)
  })
})
