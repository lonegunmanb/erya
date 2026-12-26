import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { createMemoryHistory } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/client'
import { resetSessionState } from '../api/session'
import {
  type AsyncEvalResult,
  type BlobMeta,
  type CatalogResp,
  type DelegationCompletionSource,
  type EntitySettingsRequest,
  type EvalResponse,
  type EvalSnapshot,
  type GroundedFact,
  type InboxResp,
  type QuerySpaceResp,
  type RevalidateResponse,
  type Revision,
  type ScopeRequest,
  type SnapshotManifest,
  type SpaceQueryRequest,
  type UserDraft,
  type WikiApi,
  type WikiReadResp,
} from '../api/wiki'
import {
  parseWikiMarkdown,
  renderWikiMarkdown,
  resolveVerifiedTocHeadings,
  type ParsedPrimitive,
} from '../components/wiki/markdown'
import { createEryaRouter } from '../router'
import { applyStreamFrame, resetTelemetryState } from '../stores/telemetry'
import WikiWorkspaceView from './WikiWorkspaceView.vue'

const ENTITY_ID = 'ent:page'
const SPACE_PATH = '/org/wiki'

// ---------------------------------------------------------------------------
// Grammar corpus alignment fixtures
// ---------------------------------------------------------------------------

interface CorpusArg {
  kind: string
  value: string
}

interface CorpusPrimitive {
  raw: string
  kind: string
  start: number
  end: number
  line: number
  col: number
  entity_id?: string
  predicate?: string
  direction?: string
  claim_id?: string
  link_id?: string
  observation_id?: string
  text?: string
  negative?: boolean
  args?: CorpusArg[]
}

interface CorpusParseEntry {
  name: string
  markdown: string
  predicate_arities?: Record<string, number>
  primitives: CorpusPrimitive[]
}

interface CorpusInvalidEntry {
  name: string
  markdown: string
  predicate_arities?: Record<string, number>
  diagnostic: { line: number; col: number; code?: string }
}

interface CorpusRedactionEntry {
  name: string
  markdown: string
  entity_id?: string
  redacted_markdown: string
  has_redacted: boolean
  forbidden?: string[]
  headings?: Array<{ level: number; id: string; text: string }>
}

interface GrammarCorpus {
  version: number
  parsing: CorpusParseEntry[]
  commonmark: CorpusParseEntry[]
  invalid: CorpusInvalidEntry[]
  redaction: CorpusRedactionEntry[]
}

const corpusPath = resolve(process.cwd(), '../internal/collab/testdata/grammar_corpus.json')
const corpus = JSON.parse(readFileSync(corpusPath, 'utf8')) as GrammarCorpus

function normalizePrimitive(prim: ParsedPrimitive): CorpusPrimitive {
  const out: CorpusPrimitive = {
    raw: prim.raw,
    kind: prim.kind,
    start: prim.start,
    end: prim.end,
    line: prim.line,
    col: prim.col,
  }
  if (prim.entity_id !== undefined) out.entity_id = prim.entity_id
  if (prim.predicate !== undefined) out.predicate = prim.predicate
  if (prim.direction !== undefined) out.direction = prim.direction
  if (prim.claim_id !== undefined) out.claim_id = prim.claim_id
  if (prim.link_id !== undefined) out.link_id = prim.link_id
  if (prim.observation_id !== undefined) out.observation_id = prim.observation_id
  if (prim.text !== undefined && prim.text !== '') out.text = prim.text
  if (prim.negative === true) out.negative = true
  if (prim.args !== undefined) out.args = prim.args
  return out
}

function headingDomText(el: Element): string {
  let out = ''
  el.childNodes.forEach((node) => {
    if (node.nodeType === 3) {
      out += node.textContent ?? ''
    } else if (node.nodeType === 1) {
      const element = node as Element
      if (element.classList.contains('wiki-glyph')) {
        return
      }
      if (element.nodeName === 'BR') {
        out += ' '
        return
      }
      out += headingDomText(element)
    }
  })
  return out
}

// ---------------------------------------------------------------------------
// Wiki / eval / history fixtures
// ---------------------------------------------------------------------------

function baseWiki(overrides: Partial<WikiReadResp> = {}): WikiReadResp {
  return {
    entity_id: ENTITY_ID,
    owner_space_path: SPACE_PATH,
    version: 7,
    content_markdown: [
      '## 概述',
      '',
      '这是无框连续正文，关联实体 [[entity:org:lab|实验室]]，关系 [[rel:partners->org:lab#clm:clm-1#lnk:lnk-1@obs:o-audio|合作关系]]。',
      '',
      '### 子节',
      '',
      '## 证据',
      '',
      '声明 [[claim:funded(self, org:lab)#clm:clm-2@obs:o-doc|接受资助]]，原始依据 [[obs:o-audio|录音]][[obs:o-doc|报告]][[obs:o-video|视频]]。',
    ].join('\n'),
    headings: [
      { level: 2, id: 'h-overview', text: '概述' },
      { level: 3, id: 'h-sub', text: '子节' },
      { level: 2, id: 'h-evidence', text: '证据' },
    ],
    has_redacted_content: false,
    has_user_draft: true,
    entities: {
      [ENTITY_ID]: { name: '示例条目', visibility: 'INTERNAL', space_path: SPACE_PATH },
      'org:lab': { name: '前沿实验室', visibility: 'PUBLIC', space_path: '/org/lab' },
    },
    claims: {
      'clm-1': { predicate: 'partners', polarity: 'POSITIVE', status: 'SUPPORTED' },
      'clm-2': { predicate: 'funded', polarity: 'POSITIVE', status: 'CONTESTED' },
    },
    links: {
      'lnk-1': { status: 'ACTIVE', version: 2, predicate: 'partners' },
    },
    observations: {
      'o-audio': {
        title: '关键录音',
        media_category: 'AUDIO',
        blob_id: 'blob-audio-1',
        timestamps: [{ label: '关键证词', offset_sec: 125 }],
      },
      'o-doc': {
        title: '资助报告',
        media_category: 'DOCUMENT',
        external_url: 'https://example.com/report.pdf',
        timestamps: [],
      },
      'o-video': {
        title: '现场视频',
        media_category: 'VIDEO',
        blob_id: 'blob-video-1',
        timestamps: [{ label: '入场', offset_sec: 30 }],
      },
    },
    ...overrides,
  }
}

function makeManifest(overrides: Partial<SnapshotManifest> = {}): SnapshotManifest {
  return {
    scope_mode: 'ROOTS',
    viewer_space: SPACE_PATH,
    root_entity_ids: [ENTITY_ID],
    expand_hops: 3,
    catalog_epoch: 3,
    space_epochs: { [SPACE_PATH]: 5 },
    budget: { max_hops: 3 },
    coverage_status: 'COMPLETE',
    input_digest: 'sha256:abc',
    complete: true,
    ...overrides,
  }
}

function completeEval(): EvalResponse {
  const facts: Record<string, GroundedFact> = {
    'partners(ent:page, org:lab)': {
      fact_key: 'partners(ent:page, org:lab)',
      predicate: 'partners',
      args: [ENTITY_ID, 'org:lab'],
      status: 'SUPPORTED',
      supporting_root_obs_ids: ['o-audio', 'o-audio'],
      refuting_root_obs_ids: ['o-video'],
      proof_count: 1,
    },
    'funded(ent:page, org:lab)': {
      fact_key: 'funded(ent:page, org:lab)',
      predicate: 'funded',
      args: [ENTITY_ID, 'org:lab'],
      status: 'CONTESTED',
      supporting_root_obs_ids: ['o-doc'],
      refuting_root_obs_ids: [],
      proof_count: 1,
    },
  }
  const snapshot: EvalSnapshot = {
    as_of_seq: 12,
    facts,
    ordered_facts: Object.values(facts),
  }
  return {
    status: 'COMPLETE',
    publishable: true,
    manifest: makeManifest(),
    usage: {
      rows_read: 12,
      payload_bytes: 512,
      entities_visited: 2,
      facts_loaded: 2,
      edges_read: 4,
      truncated: false,
    },
    snapshot,
    cost_metrics: {
      rows_read: 12,
      payload_bytes: 512,
      actor_wait_ms: 4,
      total_elapsed_ms: 11,
    },
  }
}

function incompleteEval(): EvalResponse {
  const base = completeEval()
  return {
    ...base,
    status: 'INCOMPLETE_BUDGET_EXCEEDED',
    publishable: false,
    manifest: makeManifest({
      coverage_status: 'TRUNCATED',
      complete: false,
      truncated_by: 'max_facts_read',
    }),
    usage: { ...base.usage, truncated: true, truncation_reason: 'max_facts_read' },
    snapshot: undefined,
  }
}

function delegatedEval(): EvalResponse {
  const base = completeEval()
  return {
    ...base,
    status: 'DELEGATED_TO_NIB',
    publishable: false,
    manifest: makeManifest({
      coverage_status: 'INCOMPLETE_BUDGET_EXCEEDED',
      complete: false,
      truncated_by: 'max_facts_read',
      budget: { max_hops: 3, max_facts_read: 2000 },
    }),
    snapshot: undefined,
    delegation_task_id: 'task-42',
    retry_hint: '后台完成后自动刷新',
  }
}

function makeRevision(overrides: Partial<Revision> = {}): Revision {
  return {
    rev_id: 1,
    space_path: SPACE_PATH,
    author: { kind: 'USER', identity_id: 'user:alice' },
    is_bot: false,
    summary: '修订摘要',
    committed_at_seq: 10,
    ...overrides,
  }
}

function streamFrame(
  eventType: string,
  cursor: number,
  extraEvent: Record<string, unknown> = {},
) {
  return {
    kind: 'event',
    journal_epoch: 1,
    next_cursor: cursor,
    record: {
      cursor,
      journal_epoch: 1,
      event: {
        type: eventType,
        space_path: SPACE_PATH,
        summary: '事件通知',
        ...extraEvent,
      },
    },
  }
}

function completedDelegation(taskId = 'task-42'): AsyncEvalResult {
  return {
    prior_manifest: delegatedEval().manifest,
    replay_manifest: makeManifest({
      coverage_status: 'COMPLETE',
      complete: true,
      budget: { max_hops: 3, max_facts_read: 5000 },
      input_digest: `sha256:replay-${taskId}`,
    }),
    referenced_entity_ids: [ENTITY_ID, 'org:lab'],
    snapshot: completeEval().snapshot,
  }
}

// ---------------------------------------------------------------------------
// Fake WikiApi
// ---------------------------------------------------------------------------

interface ApiCallLog {
  getWiki: Array<{ entityId: string; version?: number }>
  evalScope: ScopeRequest[]
  revalidate: Array<{ current: ScopeRequest; asyncResult: AsyncEvalResult }>
  querySpace: SpaceQueryRequest[]
  updateSettings: Array<{ entityId: string; req: EntitySettingsRequest }>
  revokeLink: Array<{ linkId: string; reason: string }>
  getCatalog: number
  getInbox: Array<{ space?: string; entity_id?: string; kind?: string; limit?: number }>
  resolveDelegation: string[]
  getBlobMeta: string[]
}

interface FakeHandlers {
  getWiki?: (entityId: string, version?: number, signal?: AbortSignal) => Promise<WikiReadResp>
  evalScope?: (req: ScopeRequest, signal?: AbortSignal) => Promise<EvalResponse>
  revalidate?: (req: ScopeRequest, res: AsyncEvalResult) => Promise<RevalidateResponse>
  querySpace?: (req: SpaceQueryRequest, signal?: AbortSignal) => Promise<QuerySpaceResp>
  updateSettings?: (entityId: string, req: EntitySettingsRequest) => Promise<unknown>
  revokeLink?: (linkId: string, reason: string) => Promise<void>
  getCatalog?: (signal?: AbortSignal) => Promise<CatalogResp>
  getInbox?: (
    query: { space?: string; entity_id?: string; kind?: string; limit?: number },
    signal?: AbortSignal,
  ) => Promise<InboxResp>
  resolveDelegationCompletion?: (
    taskId: string,
  ) => Promise<AsyncEvalResult | null> | AsyncEvalResult | null
  getBlobMeta?: (blobId: string, signal?: AbortSignal) => Promise<BlobMeta>
}

class FakeWikiApi implements WikiApi {
  readonly calls: ApiCallLog = {
    getWiki: [],
    evalScope: [],
    revalidate: [],
    querySpace: [],
    updateSettings: [],
    revokeLink: [],
    getCatalog: 0,
    getInbox: [],
    resolveDelegation: [],
    getBlobMeta: [],
  }

  private readonly handlers: FakeHandlers
  lastEntityId = ENTITY_ID

  constructor(handlers: FakeHandlers = {}) {
    this.handlers = handlers
  }

  getWiki(
    entityId: string,
    options: { version?: number; signal?: AbortSignal } = {},
  ): Promise<WikiReadResp> {
    this.lastEntityId = entityId
    this.calls.getWiki.push({ entityId, version: options.version })
    return this.handlers.getWiki
      ? this.handlers.getWiki(entityId, options.version, options.signal)
      : Promise.resolve(baseWiki())
  }

  getDraft(
    _entityId: string,
    _options: { signal?: AbortSignal } = {},
  ): Promise<UserDraft> {
    return Promise.reject(new Error('getDraft is not used'))
  }

  putDraft(_entityId: string, _contentMarkdown: string, _summary: string): Promise<UserDraft> {
    return Promise.reject(new Error('putDraft is not used'))
  }

  deleteDraft(_entityId: string): Promise<void> {
    return Promise.resolve()
  }

  querySpace(
    req: SpaceQueryRequest,
    options: { signal?: AbortSignal } = {},
  ): Promise<QuerySpaceResp> {
    this.calls.querySpace.push(req)
    return this.handlers.querySpace
      ? this.handlers.querySpace(req, options.signal)
      : Promise.resolve({})
  }

  evalScope(req: ScopeRequest, options: { signal?: AbortSignal } = {}): Promise<EvalResponse> {
    this.calls.evalScope.push(req)
    return this.handlers.evalScope
      ? this.handlers.evalScope(req, options.signal)
      : Promise.resolve(completeEval())
  }

  revalidate(
    current: ScopeRequest,
    asyncResult: AsyncEvalResult,
    _options: { signal?: AbortSignal } = {},
  ): Promise<RevalidateResponse> {
    this.calls.revalidate.push({ current, asyncResult })
    return this.handlers.revalidate
      ? this.handlers.revalidate(current, asyncResult)
      : Promise.resolve({ verdict: 'VALID', valid: true })
  }

  updateEntitySettings(entityId: string, req: EntitySettingsRequest): Promise<unknown> {
    this.calls.updateSettings.push({ entityId, req })
    return this.handlers.updateSettings
      ? this.handlers.updateSettings(entityId, req)
      : Promise.resolve({})
  }

  getBlobMeta(blobId: string, options: { signal?: AbortSignal } = {}): Promise<BlobMeta> {
    this.calls.getBlobMeta.push(blobId)
    return this.handlers.getBlobMeta
      ? this.handlers.getBlobMeta(blobId, options.signal)
      : Promise.reject(new Error('getBlobMeta is not used'))
  }

  revokeLink(linkId: string, reason: string): Promise<void> {
    this.calls.revokeLink.push({ linkId, reason })
    return this.handlers.revokeLink
      ? this.handlers.revokeLink(linkId, reason)
      : Promise.resolve()
  }

  getCatalog(options: { signal?: AbortSignal } = {}): Promise<CatalogResp> {
    this.calls.getCatalog += 1
    if (this.handlers.getCatalog) {
      return this.handlers.getCatalog(options.signal)
    }
    const id = this.lastEntityId
    return Promise.resolve({
      catalog: {
        spaces: { [SPACE_PATH]: { path: SPACE_PATH, user_grants: {} } },
        entity_registry: {
          [id]: {
            entity_id: id,
            owner_space_path: SPACE_PATH,
            auto_accept_links: false,
          },
        },
      },
    })
  }

  getInbox(
    query: { space?: string; entity_id?: string; kind?: string; limit?: number } = {},
    options: { signal?: AbortSignal } = {},
  ): Promise<InboxResp> {
    this.calls.getInbox.push(query)
    if (this.handlers.getInbox) {
      return this.handlers.getInbox(query, options.signal)
    }
    return Promise.resolve({ items: [] })
  }

  async resolveDelegationCompletion(taskId: string): Promise<AsyncEvalResult | null> {
    this.calls.resolveDelegation.push(taskId)
    if (this.handlers.resolveDelegationCompletion) {
      return await this.handlers.resolveDelegationCompletion(taskId)
    }
    return null
  }
}

// ---------------------------------------------------------------------------
// Mount helpers
// ---------------------------------------------------------------------------

const mounted: VueWrapper[] = []

async function mountWiki(
  api: WikiApi,
  options: {
    entityId?: string | null
    canGovern?: boolean | null
    initial?: string
    delegationCompletions?: DelegationCompletionSource
  } = {},
) {
  const router = createEryaRouter(createMemoryHistory())
  const initial =
    options.initial ??
    (options.entityId === null
      ? '/wiki'
      : `/wiki/${encodeURIComponent(options.entityId ?? ENTITY_ID)}`)
  await router.push(initial)
  await router.isReady()
  const props: Record<string, unknown> = { api }
  if (options.canGovern !== null) {
    props.canGovern = options.canGovern ?? true
  }
  if (options.delegationCompletions !== undefined) {
    props.delegationCompletions = options.delegationCompletions
  }
  const wrapper = mount(WikiWorkspaceView, {
    props,
    global: { plugins: [router] },
    attachTo: document.body,
  })
  mounted.push(wrapper)
  await flushPromises()
  return { wrapper, router }
}

beforeEach(() => {
  resetSessionState()
  resetTelemetryState()
  Object.defineProperty(HTMLMediaElement.prototype, 'play', {
    configurable: true,
    writable: true,
    value: vi.fn(() => Promise.resolve()),
  })
})

afterEach(() => {
  for (const wrapper of mounted.splice(0)) {
    wrapper.unmount()
  }
  document.body.innerHTML = ''
  resetTelemetryState()
  vi.restoreAllMocks()
})

// ---------------------------------------------------------------------------
// 1. Grammar corpus alignment (Go parser <-> frontend parser & renderer)
// ---------------------------------------------------------------------------

describe('Wiki grammar corpus alignment', () => {
  for (const entry of [...corpus.parsing, ...corpus.commonmark]) {
    it(`parses primitive layout identically: ${entry.name}`, () => {
      const result = parseWikiMarkdown(entry.markdown, entry.predicate_arities ?? {})
      expect(result.diagnostics).toEqual([])
      expect(result.primitives.map(normalizePrimitive)).toEqual(entry.primitives)
    })
  }

  for (const entry of corpus.invalid) {
    it(`reports the same diagnostic location: ${entry.name}`, () => {
      const result = parseWikiMarkdown(entry.markdown, entry.predicate_arities ?? {})
      expect(result.diagnostics.length).toBeGreaterThanOrEqual(1)
      expect(result.diagnostics[0].line).toBe(entry.diagnostic.line)
      expect(result.diagnostics[0].col).toBe(entry.diagnostic.col)
      if (entry.diagnostic.code) {
        expect(result.diagnostics[0].code).toBe(entry.diagnostic.code)
      }
    })
  }

  for (const entry of corpus.redaction) {
    it(`renders server-redacted markdown without leaks: ${entry.name}`, () => {
      const wrapper = mount(
        defineComponent({
          name: 'RedactionCorpusHost',
          setup() {
            return () => renderWikiMarkdown(entry.redacted_markdown, {})
          },
        }),
      )
      try {
        const text = wrapper.text()
        const html = wrapper.html()
        for (const forbidden of entry.forbidden ?? []) {
          expect(text).not.toContain(forbidden)
          expect(html).not.toContain(forbidden)
        }
        if (entry.has_redacted) {
          expect(text).not.toContain('已撤回')
          expect(text).not.toContain('WITHDRAWN')
        }
        expect(text).not.toContain('anon-')
      } finally {
        wrapper.unmount()
      }
    })
  }

  for (const entry of corpus.redaction.filter(
    (item) => item.headings !== undefined && item.headings.length > 0,
  )) {
    it(`verifies server heading labels and DOM anchors: ${entry.name}`, () => {
      const headings = entry.headings ?? []
      expect(resolveVerifiedTocHeadings(entry.redacted_markdown, headings)).toEqual(headings)

      const wrapper = mount(
        defineComponent({
          name: 'RedactionHeadingHost',
          setup() {
            return () => renderWikiMarkdown(entry.redacted_markdown, { headings })
          },
        }),
      )
      try {
        const domHeadings = wrapper.findAll(
          '.wiki-prose h1[id], .wiki-prose h2[id], .wiki-prose h3[id], .wiki-prose h4[id], .wiki-prose h5[id], .wiki-prose h6[id]',
        )
        expect(domHeadings).toHaveLength(headings.length)
        const domIds = domHeadings.map((node) => node.attributes('id'))
        expect(new Set(domIds).size).toBe(domIds.length)
        for (const heading of headings) {
          const anchor = wrapper.find(`h${heading.level}[id="${heading.id}"]`)
          expect(anchor.exists()).toBe(true)
          const text = headingDomText(anchor.element).replace(/\s+/g, ' ').trim()
          if (entry.name === 'visible_markdown_and_all_four_heading_labels') {
            expect(text).toContain('Group')
            expect(text).toContain('works with')
            expect(text).toContain('Agreement')
          } else {
            expect(text).toBe(heading.text)
          }
        }
      } finally {
        wrapper.unmount()
      }
    })
  }
})

// ---------------------------------------------------------------------------
// 2. Happy path: read pane, TOC, frameless prose, 3-tab inspector, media
// ---------------------------------------------------------------------------

describe('Wiki read workspace happy path', () => {
  it('renders frameless prose with post-redacted H2 TOC and right-side 3-tab inspector', async () => {
    const api = new FakeWikiApi()
    const { wrapper } = await mountWiki(api)

    expect(api.calls.getWiki.map((call) => call.entityId)).toEqual([ENTITY_ID])
    expect(wrapper.find('[data-testid="wiki-workspace"]').exists()).toBe(true)
    expect(wrapper.find('.wiki-header__title').text()).toBe('示例条目')
    expect(wrapper.find('.wiki-header__visibility').text()).toBe('内部')
    expect(wrapper.find('.wiki-header__breadcrumb').text()).toContain(SPACE_PATH)
    expect(wrapper.find('.wiki-header__move').attributes('href')).toBe('/spaces')
    expect(wrapper.find('[data-testid="flagged-revs"]').text()).toContain('1 份未提交的个人草稿')
    expect(wrapper.findAll('.wiki-header__tab').map((tab) => tab.text())).toEqual([
      '阅读',
      '✎ 编辑',
      '待审核 (0)',
      '历史',
    ])

    // Only H2 headings appear in the TOC sidebar.
    const tocLinks = wrapper.findAll('.wiki-toc__link')
    expect(tocLinks.map((link) => link.text())).toEqual(['概述', '证据'])
    await tocLinks[1].trigger('click')
    expect(wrapper.findAll('.wiki-toc__link')[1].classes()).toContain('is-active')

    // Frameless continuous prose (no card wrapper) with the four primitives.
    const prose = wrapper.find('.wiki-prose')
    expect(prose.exists()).toBe(true)
    expect(prose.findAll('p').length).toBeGreaterThanOrEqual(2)
    expect(prose.text()).toContain('这是无框连续正文')
    expect(wrapper.find('.wiki-card').exists()).toBe(false)

    expect(wrapper.find('.wiki-capsule--entity').text()).toContain('⬡ 前沿实验室')
    const relCapsule = wrapper.find('.wiki-capsule--rel')
    expect(relCapsule.text()).toContain('合作关系 · ⬡ 前沿实验室')
    expect(relCapsule.classes()).toContain('is-linked')
    const claimCapsules = wrapper.findAll('.wiki-capsule--claim')
    expect(claimCapsules).toHaveLength(1)
    expect(claimCapsules[0].text()).toContain('接受资助')
    expect(claimCapsules[0].text()).toContain('存在争议')
    expect(
      wrapper.findAll('.wiki-obs-ref .wiki-capsule--obs').map((node) => node.text()),
    ).toEqual(['[1]', '[2]', '[3]'])

    // Fixed right-side 3-tab inspector.
    expect(wrapper.findAll('.wiki-inspector__tab').map((tab) => tab.text())).toEqual([
      '◇ 关系溯源',
      '⬡ 实体预览',
      '◉ 原始依据',
    ])
    expect(wrapper.find('[data-testid="inspector-relations"]').text()).toContain(
      '点击正文中的关系、实体或依据标记开始溯源',
    )

    // Entity capsule -> entity preview tab.
    await wrapper.find('.wiki-capsule--entity').trigger('click')
    await flushPromises()
    const entityPanel = wrapper.find('[data-testid="inspector-entity"]')
    expect(entityPanel.text()).toContain('前沿实验室')
    expect(entityPanel.text()).toContain('/org/lab')
    expect(entityPanel.text()).toContain('公开')
    expect(entityPanel.text()).toContain('打开完整词条 →')
    expect(entityPanel.text()).toContain('在关联图谱中展开')

    // Relation capsule -> relation provenance tab with SPO + link status.
    await relCapsule.trigger('click')
    await flushPromises()
    const relationsPanel = wrapper.find('[data-testid="inspector-relations"]')
    expect(relationsPanel.text()).toContain('示例条目')
    expect(relationsPanel.text()).toContain('partners')
    expect(relationsPanel.text()).toContain('前沿实验室')
    expect(relationsPanel.text()).toContain('关联状态：已生效')
    expect(relationsPanel.text()).toContain('最新声明记录：已证实')
    expect(relationsPanel.text()).not.toContain('当前结论：已证实')
    expect(wrapper.find('[data-testid="revoke-link-open"]').exists()).toBe(true)

    // Claim capsule -> relation provenance tab renders claim status.
    await claimCapsules[0].trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="inspector-relations"]').text()).toContain('存在争议')

    // Audio observation -> same-origin Range player with timestamp jump.
    const audioRef = wrapper.find('.wiki-obs-ref[data-observation-id="o-audio"] button')
    await audioRef.trigger('click')
    await flushPromises()
    let player = wrapper.find('[data-testid="inspector-evidence"] .media-evidence')
    expect(player.exists()).toBe(true)
    expect(player.text()).toContain('关键录音')
    expect(player.text()).toContain('音频')
    expect(player.find('video').exists()).toBe(false)
    const audioEl = player.find('audio')
    expect(audioEl.exists()).toBe(true)
    expect(audioEl.attributes('src')).toBe('/api/v1/blobs/blob-audio-1')
    expect(audioEl.attributes('controls')).toBeDefined()

    const stamp = player.find('.media-evidence__stamp')
    expect(stamp.text()).toContain('02:05')
    expect(stamp.text()).toContain('关键证词')
    const audioNode = audioEl.element as HTMLAudioElement
    let currentTimeValue = 0
    Object.defineProperty(audioNode, 'currentTime', {
      configurable: true,
      get: () => currentTimeValue,
      set: (value: number) => {
        currentTimeValue = value
      },
    })
    await stamp.trigger('click')
    expect(currentTimeValue).toBe(125)
    expect(HTMLMediaElement.prototype.play).toHaveBeenCalled()

    // Document observation -> external direct link, no embedded media.
    const docRef = wrapper.find('.wiki-obs-ref[data-observation-id="o-doc"] button')
    await docRef.trigger('click')
    await flushPromises()
    player = wrapper.find('[data-testid="inspector-evidence"] .media-evidence')
    expect(player.find('audio').exists()).toBe(false)
    expect(player.find('video').exists()).toBe(false)
    const docLink = player.find('a.media-evidence__link')
    expect(docLink.attributes('href')).toBe('https://example.com/report.pdf')
    expect(docLink.attributes('target')).toBe('_blank')
    expect(docLink.attributes('rel')).toBe('noopener noreferrer')
    expect(docLink.text()).toBe('↗ 跳转到原文件')
    expect(player.text()).toContain('文档')

    // Video observation -> same-origin video player.
    const videoRef = wrapper.find('.wiki-obs-ref[data-observation-id="o-video"] button')
    await videoRef.trigger('click')
    await flushPromises()
    player = wrapper.find('[data-testid="inspector-evidence"] .media-evidence')
    expect(player.find('audio').exists()).toBe(false)
    const videoEl = player.find('video')
    expect(videoEl.exists()).toBe(true)
    expect(videoEl.attributes('src')).toBe('/api/v1/blobs/blob-video-1')
    expect(player.text()).toContain('现场视频')
    expect(player.text()).toContain('视频')
  })

  it('opens entity targets and expands the graph from the inspector', async () => {
    const api = new FakeWikiApi()
    const { wrapper, router } = await mountWiki(api)

    await wrapper.find('.wiki-capsule--entity').trigger('click')
    await flushPromises()
    const openButton = wrapper
      .findAll('[data-testid="inspector-entity"] button')
      .find((button) => button.text().includes('打开完整词条'))
    expect(openButton).toBeDefined()
    await openButton?.trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.params.entityId).toBe('org:lab')
    expect(api.calls.getWiki.map((call) => call.entityId)).toEqual([ENTITY_ID, 'org:lab'])

    const secondApi = new FakeWikiApi()
    const second = await mountWiki(secondApi)
    await second.wrapper.find('.wiki-capsule--entity').trigger('click')
    await flushPromises()
    const graphButton = second.wrapper
      .findAll('[data-testid="inspector-entity"] button')
      .find((button) => button.text().includes('在关联图谱中展开'))
    expect(graphButton).toBeDefined()
    await graphButton?.trigger('click')
    await flushPromises()
    expect(second.router.currentRoute.value.path).toBe('/graph')
    expect(second.router.currentRoute.value.query.entity).toBe('org:lab')
  })

  it('wires auto-accept toggle and single-sided link revocation for human admins', async () => {
    const api = new FakeWikiApi()
    const { wrapper } = await mountWiki(api, { canGovern: true })

    const toggle = wrapper.find('[data-testid="auto-accept-toggle"]')
    expect((toggle.element as HTMLInputElement).checked).toBe(false)
    await toggle.setValue(true)
    await flushPromises()
    expect(api.calls.updateSettings).toEqual([
      {
        entityId: ENTITY_ID,
        req: { space_path: SPACE_PATH, auto_accept_links: true },
      },
    ])

    await wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    await wrapper.find('[data-testid="revoke-link-open"]').trigger('click')
    expect(wrapper.find('[data-testid="revoke-impact"]').text()).toContain(
      '影响范围：仅断开此条跨目录关联',
    )
    expect(wrapper.find('[data-testid="revoke-link-confirm"]').attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="revoke-reason"]').setValue('双方已终止合作')
    await wrapper.find('.wiki-inspector__revoke-form').trigger('submit')
    await flushPromises()
    expect(api.calls.revokeLink).toEqual([{ linkId: 'lnk-1', reason: '双方已终止合作' }])
    expect(wrapper.find('.wiki-toast').text()).toBe('已断开关联')
    // A successful disconnect no longer appears active or offers revoke again.
    expect(wrapper.find('[data-testid="revoke-link-open"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="inspector-relations"]').text()).toContain('关联状态：已断开')
  })

  it('disables admin controls for non-admins and surfaces Chinese 403 copy', async () => {
    const nonAdminApi = new FakeWikiApi()
    const nonAdmin = await mountWiki(nonAdminApi, { canGovern: false })
    expect(
      nonAdmin.wrapper.find('[data-testid="auto-accept-toggle"]').attributes('disabled'),
    ).toBeDefined()
    await nonAdmin.wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    expect(nonAdmin.wrapper.find('[data-testid="revoke-link-open"]').exists()).toBe(false)

    const forbidden = () => Promise.reject(new ApiError(403, 'FORBIDDEN', 'forbidden'))
    const adminApi = new FakeWikiApi({ updateSettings: forbidden, revokeLink: forbidden })
    const admin = await mountWiki(adminApi, { canGovern: true })
    const toggle = admin.wrapper.find('[data-testid="auto-accept-toggle"]')
    await toggle.setValue(true)
    await flushPromises()
    expect(admin.wrapper.find('.wiki-toast--error').text()).toBe('仅目录人类管理员可修改此设置')
    expect((toggle.element as HTMLInputElement).checked).toBe(false)

    await admin.wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    await admin.wrapper.find('[data-testid="revoke-link-open"]').trigger('click')
    await admin.wrapper.find('[data-testid="revoke-reason"]').setValue('请求断开')
    await admin.wrapper.find('.wiki-inspector__revoke-form').trigger('submit')
    await flushPromises()
    expect(admin.wrapper.find('.wiki-toast:not(.wiki-toast--error)').text()).toBe(
      '仅目录人类管理员可断开关联',
    )
  })
})

// ---------------------------------------------------------------------------
// 3. Eval states, WS revalidation, 409 conflict
// ---------------------------------------------------------------------------

describe('Wiki eval mode, three-state banners and async revalidation', () => {
  it('runs ROOTS/DIRECTORY evals and renders COMPLETE and INCOMPLETE_BUDGET_EXCEEDED states', async () => {
    const responses = [completeEval(), completeEval(), incompleteEval()]
    const api = new FakeWikiApi({
      evalScope: () => {
        const next = responses.shift()
        if (!next) {
          return Promise.reject(new Error('unexpected eval request'))
        }
        return Promise.resolve(next)
      },
    })
    const { wrapper } = await mountWiki(api)

    // Default ROOTS + 3 hops.
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(api.calls.evalScope).toHaveLength(1)
    expect(api.calls.evalScope[0]).toEqual({
      mode: 'ROOTS',
      viewer_space_path: SPACE_PATH,
      root_entity_ids: [ENTITY_ID],
      budget: {
        max_hops: 3,
        max_facts_read: 2000,
        max_visited_entities: 256,
        max_edges_read: 1024,
      },
    })

    const complete = wrapper.find('[data-testid="eval-complete"]')
    expect(complete.exists()).toBe(true)
    expect(complete.text()).toContain('关联推演完成')
    expect(complete.text()).toContain('已证实 1')
    expect(complete.text()).toContain('存在争议 1')
    expect(complete.text()).toContain('partners(ent:page, org:lab)')
    expect(complete.text()).toContain('已证实 · 支持根证据 ×1 · 反证根证据 ×1')
    expect(complete.text()).toContain('存在争议 · 支持根证据 ×1 · 反证根证据 ×0')

    // Inspector folds independent positive/negative root witnesses with dedupe.
    await wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    const relations = wrapper.find('[data-testid="inspector-relations"]').text()
    expect(relations).toContain('正面根证据 ×1')
    expect(relations).toContain('反证根证据 ×1')

    // DIRECTORY mode + custom hop count.
    await wrapper.find('[data-testid="eval-mode"]').setValue('DIRECTORY')
    await wrapper.find('[data-testid="eval-hops"]').setValue('5')
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(api.calls.evalScope).toHaveLength(2)
    expect(api.calls.evalScope[1]).toEqual({
      mode: 'DIRECTORY',
      viewer_space_path: SPACE_PATH,
      root_entity_ids: undefined,
      budget: {
        max_hops: 5,
        max_facts_read: 2000,
        max_visited_entities: 256,
        max_edges_read: 1024,
      },
    })

    // INCOMPLETE must show the amber warning and never claim conflict-free.
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(api.calls.evalScope).toHaveLength(3)
    const incomplete = wrapper.find('[data-testid="eval-incomplete"]')
    expect(incomplete.exists()).toBe(true)
    expect(incomplete.text()).toContain('当前关联范围超出单次快速推演上限')
    expect(incomplete.text()).toContain('结果可能不完整（未查全所有反证）')
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('无冲突')
    expect(wrapper.text()).not.toContain('关联推演完成')
  })

  it('correlates WS delegation completion with the active task and revalidates with the completed result', async () => {
    const api = new FakeWikiApi({
      evalScope: () => Promise.resolve(delegatedEval()),
      revalidate: () => Promise.resolve({ verdict: 'VALID', valid: true }),
    })
    const completed = completedDelegation('task-42')
    const { wrapper } = await mountWiki(api, {
      delegationCompletions: { 'task-42': completed },
    })

    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    const delegated = wrapper.find('[data-testid="eval-delegated"]')
    expect(delegated.exists()).toBe(true)
    expect(delegated.text()).toContain('已交由后台深度推演')
    expect(delegated.text()).toContain('#task-42')

    applyStreamFrame(streamFrame('erya.space.config_changed', 8))
    await flushPromises()
    expect(api.calls.revalidate).toHaveLength(0)

    // A completion for a different task must not touch the active delegation.
    applyStreamFrame(
      streamFrame('erya.eval.delegation_completed', 9, { target_id: 'task-other' }),
    )
    await flushPromises()
    expect(api.calls.revalidate).toHaveLength(0)

    applyStreamFrame(
      streamFrame('erya.eval.delegation_completed', 10, { target_id: 'task-42' }),
    )
    await flushPromises()
    await flushPromises()

    expect(api.calls.revalidate).toHaveLength(1)
    const revalidation = api.calls.revalidate[0]
    expect(revalidation.current).toEqual({
      ...api.calls.evalScope[0],
      budget: { ...api.calls.evalScope[0].budget, max_facts_read: 5000 },
    })
    expect(api.calls.evalScope[0].budget?.max_facts_read).toBe(2000)
    expect(revalidation.current.budget?.max_facts_read).toBe(5000)
    expect(revalidation.asyncResult.prior_manifest).toEqual(delegatedEval().manifest)
    expect(revalidation.asyncResult.prior_manifest.coverage_status).toBe(
      'INCOMPLETE_BUDGET_EXCEEDED',
    )
    expect(revalidation.asyncResult.prior_manifest.truncated_by).toBe('max_facts_read')
    expect(revalidation.asyncResult.prior_manifest.budget?.max_facts_read).toBe(2000)
    expect(revalidation.asyncResult.replay_manifest).toEqual(completed.replay_manifest)
    expect(revalidation.asyncResult.replay_manifest?.coverage_status).toBe('COMPLETE')
    expect(revalidation.asyncResult.replay_manifest?.complete).toBe(true)
    expect(revalidation.asyncResult.replay_manifest?.budget?.max_facts_read).toBe(5000)
    expect(revalidation.asyncResult.snapshot).toEqual(completeEval().snapshot)
    expect(revalidation.asyncResult.referenced_entity_ids).toEqual([ENTITY_ID, 'org:lab'])
    const serialized = JSON.parse(JSON.stringify(revalidation))
    expect(serialized.current.budget.max_facts_read).toBe(5000)
    expect(serialized.current.complete).toBeUndefined()
    expect(serialized.asyncResult.prior_manifest.coverage_status).toBe(
      'INCOMPLETE_BUDGET_EXCEEDED',
    )
    expect(serialized.asyncResult.prior_manifest.truncated_by).toBe('max_facts_read')
    expect(serialized.asyncResult.replay_manifest.coverage_status).toBe('COMPLETE')
    expect(serialized.asyncResult.replay_manifest.complete).toBe(true)
    // The completed result is validated in place: no second /eval request.
    expect(api.calls.evalScope).toHaveLength(1)
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="eval-revalidation"]').text()).toContain(
      '后台深度推演已完成，结果校验通过',
    )
  })

  it('never claims success when the completed delegation payload is unavailable', async () => {
    const api = new FakeWikiApi({
      evalScope: () => Promise.resolve(delegatedEval()),
    })
    const { wrapper } = await mountWiki(api)

    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    applyStreamFrame(
      streamFrame('erya.eval.delegation_completed', 9, { target_id: 'task-42' }),
    )
    await flushPromises()
    await flushPromises()

    expect(api.calls.revalidate).toHaveLength(0)
    expect(api.calls.evalScope).toHaveLength(1)
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="eval-delegated"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="eval-revalidation"]').text()).toContain(
      '客户端未取回完整推演结果',
    )
  })

  it('offers re-eval on STALE_MUST_REEVAL and reloads on PERMISSION_DENIED', async () => {
    const staleResponses = [delegatedEval(), completeEval()]
    const staleApi = new FakeWikiApi({
      evalScope: () => {
        const next = staleResponses.shift()
        return next ? Promise.resolve(next) : Promise.reject(new Error('unexpected eval'))
      },
      revalidate: () => Promise.resolve({ verdict: 'STALE_MUST_REEVAL', valid: false }),
    })
    const stale = await mountWiki(staleApi, {
      delegationCompletions: { 'task-42': completedDelegation('task-42') },
    })

    await stale.wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    applyStreamFrame(
      streamFrame('erya.eval.delegation_completed', 11, { target_id: 'task-42' }),
    )
    await flushPromises()
    await flushPromises()
    expect(staleApi.calls.revalidate).toHaveLength(1)
    expect(staleApi.calls.evalScope).toHaveLength(1)
    expect(stale.wrapper.find('[data-testid="eval-revalidation"]').text()).toContain(
      '推演期间数据已有更新，点击重新计算',
    )
    await stale.wrapper.find('[data-testid="eval-revalidation"] [data-testid="eval-retry"]').trigger('click')
    await flushPromises()
    expect(staleApi.calls.evalScope).toHaveLength(2)
    expect(staleApi.calls.evalScope[1].budget?.max_facts_read).toBe(5000)
    expect(stale.wrapper.find('[data-testid="eval-complete"]').exists()).toBe(true)

    const deniedApi = new FakeWikiApi({
      evalScope: () => Promise.resolve(delegatedEval()),
      revalidate: () => Promise.resolve({ verdict: 'PERMISSION_DENIED', valid: false }),
    })
    const denied = await mountWiki(deniedApi, {
      delegationCompletions: { 'task-42': completedDelegation('task-42') },
    })
    await denied.wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    applyStreamFrame(
      streamFrame('erya.eval.delegation_completed', 12, { target_id: 'task-42' }),
    )
    await flushPromises()
    await flushPromises()
    expect(deniedApi.calls.getWiki).toHaveLength(2)
    expect(denied.wrapper.find('[data-testid="eval-revalidation"]').text()).toContain(
      '权限已变更，已按当前权限重新加载',
    )
    expect(denied.wrapper.find('[data-testid="eval-delegated"]').exists()).toBe(false)
  })

  it('recovers from a 409 SNAPSHOT_CONFLICT with one-click retry', async () => {
    let attempts = 0
    const api = new FakeWikiApi({
      evalScope: () => {
        attempts += 1
        if (attempts === 1) {
          return Promise.reject(new ApiError(409, 'SNAPSHOT_CONFLICT', 'snapshot conflict'))
        }
        return Promise.resolve(completeEval())
      },
    })
    const { wrapper } = await mountWiki(api)

    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(api.calls.evalScope).toHaveLength(1)
    const conflict = wrapper.find('[data-testid="eval-conflict"]')
    expect(conflict.exists()).toBe(true)
    expect(conflict.text()).toContain('内容刚刚更新，请重新推演以获取最新结论。')
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(false)

    await conflict.find('[data-testid="eval-retry"]').trigger('click')
    await flushPromises()
    expect(api.calls.evalScope).toHaveLength(2)
    expect(wrapper.find('[data-testid="eval-conflict"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(true)
  })

  it('renders Chinese eval errors for permission and server failures', async () => {
    let attempts = 0
    const api = new FakeWikiApi({
      evalScope: () => {
        attempts += 1
        if (attempts === 1) {
          return Promise.reject(new ApiError(403, 'FORBIDDEN', 'nope'))
        }
        return Promise.reject(new ApiError(500, 'INTERNAL', 'boom'))
      },
    })
    const { wrapper } = await mountWiki(api)
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-error"]').text()).toBe(
      '当前无权推演该范围，请确认访问权限',
    )
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-error"]').text()).toBe('推演失败，请稍后重试')
  })
})

// ---------------------------------------------------------------------------
// 4. History tab: paginated revisions and side-by-side diff
// ---------------------------------------------------------------------------

describe('Wiki history tab', () => {
  function snapshotFactsFor(seq: number): GroundedFact[] | null {
    if (seq === 11) {
      return [
        {
          fact_key: 'funded(ent:page, org:lab)',
          predicate: 'funded',
          args: [ENTITY_ID, 'org:lab'],
          status: 'SUPPORTED',
          supporting_root_obs_ids: ['o-doc'],
          refuting_root_obs_ids: [],
          proof_count: 1,
        },
        {
          fact_key: 'partners(ent:page, org:lab)',
          predicate: 'partners',
          args: [ENTITY_ID, 'org:lab'],
          status: 'SUPPORTED',
          supporting_root_obs_ids: ['o-audio'],
          refuting_root_obs_ids: [],
          proof_count: 1,
        },
        {
          fact_key: 'stable(ent:page)',
          predicate: 'stable',
          args: [ENTITY_ID],
          status: 'SUPPORTED',
          supporting_root_obs_ids: ['o-stable'],
          refuting_root_obs_ids: [],
          proof_count: 1,
        },
      ]
    }
    if (seq === 12) {
      return [
        {
          fact_key: 'funded(ent:page, org:lab)',
          predicate: 'funded',
          args: [ENTITY_ID, 'org:lab'],
          status: 'SUPPORTED',
          supporting_root_obs_ids: ['o-doc'],
          refuting_root_obs_ids: [],
          proof_count: 1,
        },
        {
          fact_key: 'partners(ent:page, org:lab)',
          predicate: 'partners',
          args: [ENTITY_ID, 'org:lab'],
          status: 'SUPPORTED',
          supporting_root_obs_ids: ['o-audio'],
          refuting_root_obs_ids: [],
          proof_count: 1,
        },
        {
          fact_key: 'stable(ent:page)',
          predicate: 'stable',
          args: [ENTITY_ID],
          status: 'SUPPORTED',
          supporting_root_obs_ids: ['o-stable'],
          refuting_root_obs_ids: [],
          proof_count: 1,
        },
      ]
    }
    return null
  }

  function chronologicalRevisions(total: number): Revision[] {
    return Array.from({ length: total }, (_, index) => {
      const revId = index + 1
      if (revId === 11) {
        return makeRevision({
          rev_id: 11,
          author: { kind: 'USER', identity_id: 'user:alice' },
          is_bot: false,
          summary: '补充资助报告',
          committed_at_seq: 11,
          added_obs_ids: ['o-doc'],
          added_claim_ids: ['clm-1'],
          added_link_ids: ['lnk-1'],
          added_tombstone_ids: ['t-9'],
          approved_by: {
            reviewer: { kind: 'USER', identity_id: 'user:bob' },
            decision: 'APPROVED',
            comment: '引用充分',
            reviewed_seq: 10,
          },
        })
      }
      if (revId === 12) {
        return makeRevision({
          rev_id: 12,
          author: { kind: 'AGENT', identity_id: 'agent:scribe' },
          is_bot: true,
          batch_id: 'batch-7',
          summary: '自动整理关系',
          committed_at_seq: 12,
        })
      }
      if (revId === 1) {
        return makeRevision({
          rev_id: 1,
          author: { kind: 'USER', identity_id: 'user:carol' },
          summary: '早期修订',
          committed_at_seq: 1,
        })
      }
      return makeRevision({
        rev_id: revId,
        author: { kind: 'USER', identity_id: 'user:carol' },
        summary: `修订 #${revId}`,
        committed_at_seq: revId,
      })
    })
  }

  function historyApi(total = 12) {
    const rows = chronologicalRevisions(total)
    return new FakeWikiApi({
      querySpace: (req) => {
        if (req.kind === 'REVISIONS') {
          const offset = req.offset ?? 0
          const limit = req.limit ?? 10
          const slice = rows.slice(offset, offset + limit)
          return Promise.resolve({
            revisions: slice,
            total,
            has_more: offset + slice.length < total,
            next_offset: offset + slice.length,
          })
        }
        if (req.kind === 'REVISION_DIFF') {
          return Promise.resolve({
            diff: {
              from_rev_id: req.from_rev_id ?? 0,
              to_rev_id: req.to_rev_id ?? 0,
              changes: [
                {
                  fact_key: 'partners(ent:page, org:lab)',
                  before_status: 'SUPPORTED',
                  after_status: 'REFUTED',
                  added_roots: ['o-video'],
                  removed_roots: ['o-audio'],
                },
              ],
            },
          })
        }
        if (req.kind === 'EVAL_SNAPSHOT') {
          const seq = Number(req.eval_opts?.AsOfSeq ?? 0)
          const facts = snapshotFactsFor(seq)
          if (!facts) {
            return Promise.reject(new ApiError(404, 'NOT_FOUND', 'snapshot missing'))
          }
          return Promise.resolve({
            snapshot: {
              as_of_seq: seq,
              facts: Object.fromEntries(facts.map((fact) => [fact.fact_key, fact])),
              ordered_facts: facts,
            },
          })
        }
        return Promise.resolve({})
      },
    })
  }

  it('loads newest-first pages, renders full/changed fact diff, and jumps to as-of view', async () => {
    const api = historyApi()
    const { wrapper } = await mountWiki(api)

    expect(wrapper.find('[data-testid="tab-history"]').text()).toBe('历史')
    await wrapper.find('[data-testid="tab-history"]').trigger('click')
    await flushPromises()

    // First request probes the server total; the page window is mapped onto
    // the ascending server slice and reversed client-side.
    expect(api.calls.querySpace[0]).toEqual({
      space_path: SPACE_PATH,
      kind: 'REVISIONS',
      offset: 0,
      limit: 1,
    })
    expect(api.calls.querySpace[1]).toEqual({
      space_path: SPACE_PATH,
      kind: 'REVISIONS',
      offset: 2,
      limit: 10,
    })
    expect(wrapper.find('[data-testid="wiki-history-pane"]').exists()).toBe(true)
    expect(wrapper.find('.wiki-history__subtitle').text()).toContain('共 12 条修订')
    expect(wrapper.find('.wiki-history__subtitle').text()).toContain('第 1–10 条')
    expect(wrapper.find('[data-testid="tab-history"]').text()).toBe('历史 (12)')

    let items = wrapper.findAll('.wiki-history__item')
    expect(items).toHaveLength(10)
    expect(items[0].text()).toContain('版本 #12')
    expect(items[1].text()).toContain('版本 #11')
    expect(items[9].text()).toContain('版本 #3')
    expect(items[0].find('.wiki-history__glyph').text()).toBe('▲')
    expect(items[0].find('.wiki-history__bot-tag').text()).toBe('[BOT]')
    expect(items[0].text()).toContain('agent:scribe')
    expect(items[0].text()).toContain('提交序号 #12')
    expect(items[0].text()).toContain('自动整理关系')
    expect(items[0].find('.wiki-history__action').exists()).toBe(false)
    expect(items[1].find('.wiki-history__glyph').text()).toBe('■')
    expect(items[1].find('.wiki-history__bot-tag').exists()).toBe(false)
    expect(items[1].text()).toContain('user:alice')
    expect(items[1].findAll('.wiki-history__action').map((node) => node.text())).toEqual([
      '新增依据',
      '新增声明',
      '关联变更',
      '移除记录',
      '审批记录',
    ])
    expect(items[1].find('.wiki-history__approval').text()).toContain('审批：已批准')
    expect(items[1].find('.wiki-history__approval').text()).toContain('user:bob')
    expect(items[1].find('.wiki-history__approval').text()).toContain('引用充分')

    // Next page maps to the oldest ascending window and lists it newest-first.
    await wrapper.find('[data-testid="revisions-next"]').trigger('click')
    await flushPromises()
    expect(api.calls.querySpace[2]).toEqual({
      space_path: SPACE_PATH,
      kind: 'REVISIONS',
      offset: 0,
      limit: 2,
    })
    items = wrapper.findAll('.wiki-history__item')
    expect(items).toHaveLength(2)
    expect(items[0].text()).toContain('版本 #2')
    expect(items[0].text()).toContain('修订 #2')
    expect(items[1].text()).toContain('版本 #1')
    expect(items[1].text()).toContain('早期修订')
    expect(wrapper.find('.wiki-history__subtitle').text()).toContain('第 11–12 条')
    expect(wrapper.find('[data-testid="revisions-next"]').attributes('disabled')).toBeDefined()
    expect(wrapper.find('[data-testid="revisions-prev"]').attributes('disabled')).toBeUndefined()

    await wrapper.find('[data-testid="revisions-prev"]').trigger('click')
    await flushPromises()
    expect(api.calls.querySpace[3]).toEqual({
      space_path: SPACE_PATH,
      kind: 'REVISIONS',
      offset: 2,
      limit: 10,
    })
    items = wrapper.findAll('.wiki-history__item')
    expect(items).toHaveLength(10)

    // Select two revisions and render the fact comparison.
    expect(wrapper.find('[data-testid="compare-revisions"]').attributes('disabled')).toBeDefined()
    await wrapper.find('input[data-rev-id="11"]').setValue(true)
    await wrapper.find('input[data-rev-id="12"]').setValue(true)
    await flushPromises()
    expect(
      wrapper.find('[data-testid="compare-revisions"]').attributes('disabled'),
    ).toBeUndefined()
    await wrapper.find('[data-testid="compare-revisions"]').trigger('click')
    await flushPromises()
    expect(api.calls.querySpace[4]).toEqual({
      space_path: SPACE_PATH,
      kind: 'REVISION_DIFF',
      from_rev_id: 11,
      to_rev_id: 12,
    })
    expect(api.calls.querySpace[5]).toEqual({
      space_path: SPACE_PATH,
      kind: 'EVAL_SNAPSHOT',
      eval_opts: { AsOfSeq: 11 },
    })
    expect(api.calls.querySpace[6]).toEqual({
      space_path: SPACE_PATH,
      kind: 'EVAL_SNAPSHOT',
      eval_opts: { AsOfSeq: 12 },
    })

    const diff = wrapper.find('[data-testid="revision-diff"]')
    expect(diff.exists()).toBe(true)
    expect(diff.find('.wiki-diff__title').text()).toBe('版本 #11 → 版本 #12')
    expect(diff.find('.wiki-diff__scope').text()).toBe(
      '事实对比（变更以修订差异为准；当前生效规则快照仅作上下文参考）',
    )
    expect(diff.find('[data-testid="diff-current-ontology-note"]').exists()).toBe(true)
    let rows = diff.findAll('.wiki-diff__row')
    expect(rows).toHaveLength(3)
    expect(rows[0].text()).toContain('funded(ent:page, org:lab)')
    expect(rows[0].classes()).toContain('is-context')
    expect(rows[0].classes()).not.toContain('is-unchanged')
    expect(rows[0].find('[data-testid="diff-current-context"]').text()).toBe('当前本体上下文')
    expect(rows[0].text()).not.toContain('未变更')
    expect(rows[0].find('.wiki-diff__before').text()).toContain('当前快照（前）')
    expect(rows[0].find('.wiki-diff__before').text()).toContain('当前本体根证据：o-doc')
    expect(rows[0].find('.wiki-diff__after').text()).toContain('当前快照（后）')
    expect(rows[0].find('.wiki-diff__after').text()).toContain('当前本体根证据：o-doc')
    expect(rows[1].text()).toContain('partners(ent:page, org:lab)')
    expect(rows[1].classes()).not.toContain('is-context')
    expect(rows[1].classes()).not.toContain('is-unchanged')
    expect(rows[1].find('.wiki-diff__before').text()).toContain('已证实')
    expect(rows[1].find('.wiki-diff__before').text()).toContain('移除根证据：o-audio')
    expect(rows[1].find('.wiki-diff__after').text()).toContain('已证伪')
    expect(rows[1].find('.wiki-diff__after').text()).toContain('新增根证据：o-video')
    expect(
      rows[1].find('.wiki-diff__after .wiki-diff__status').attributes('data-status'),
    ).toBe('REFUTED')
    expect(rows[2].text()).toContain('stable(ent:page)')
    expect(rows[2].classes()).toContain('is-context')
    expect(rows[2].text()).toContain('当前本体上下文')
    expect(rows[2].find('.wiki-diff__before').text()).toContain('当前本体根证据：o-stable')
    expect(rows[2].find('.wiki-diff__after').text()).toContain('当前本体根证据：o-stable')

    await wrapper.find('[data-testid="diff-changes-only"]').trigger('click')
    rows = wrapper.findAll('.wiki-diff__row')
    expect(rows).toHaveLength(1)
    expect(rows[0].text()).toContain('partners(ent:page, org:lab)')
    expect(rows[0].text()).not.toContain('当前本体上下文')
    expect(rows[0].find('.wiki-diff__before').text()).toContain('移除根证据：o-audio')
    expect(rows[0].find('.wiki-diff__after').text()).toContain('新增根证据：o-video')
    expect(wrapper.find('.wiki-diff__unchanged').exists()).toBe(false)
    expect(wrapper.find('[data-testid="diff-current-ontology-note"]').exists()).toBe(false)
    await wrapper.find('[data-testid="diff-full"]').trigger('click')
    expect(wrapper.findAll('.wiki-diff__row')).toHaveLength(3)

    // One-click jump into single-directory historical as-of view.
    await wrapper
      .findAll('.wiki-history__jump')
      .find((button) => button.text().includes('查看该历史版本'))
      ?.trigger('click')
    await flushPromises()
    expect(api.calls.querySpace[api.calls.querySpace.length - 1]).toEqual({
      space_path: SPACE_PATH,
      kind: 'EVAL_SNAPSHOT',
      eval_opts: { AsOfSeq: 12 },
    })
    expect(wrapper.find('[data-testid="tab-read"]').classes()).toContain('is-active')
    expect(wrapper.find('[data-testid="as-of-lock-banner"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="as-of-snapshot"]').text()).toContain('历史序号 #12')
    expect(wrapper.find('[data-testid="eval-run"]').attributes('disabled')).toBeDefined()
  })

  it('pages 23 chronological server revisions newest-first without gaps or duplicates', async () => {
    const api = historyApi(23)
    const { wrapper } = await mountWiki(api, { canGovern: true })
    await wrapper.find('[data-testid="tab-history"]').trigger('click')
    await flushPromises()

    const expectedPages = [
      { offset: 13, limit: 10 },
      { offset: 3, limit: 10 },
      { offset: 0, limit: 3 },
    ]
    const seen: number[] = []
    for (let page = 0; page < expectedPages.length; page++) {
      if (page > 0) {
        await wrapper.find('[data-testid="revisions-next"]').trigger('click')
        await flushPromises()
      }
      expect(api.calls.querySpace[page + 1]).toEqual({
        space_path: SPACE_PATH,
        kind: 'REVISIONS',
        ...expectedPages[page],
      })
      const items = wrapper.findAll('.wiki-history__item')
      for (const item of items) {
        const match = item.find('.wiki-history__rev-id').text().match(/#(\d+)/)
        seen.push(Number(match?.[1] ?? 0))
      }
    }
    expect(seen).toEqual(Array.from({ length: 23 }, (_, index) => 23 - index))
    expect(wrapper.find('.wiki-history__subtitle').text()).toContain('第 21–23 条')
    expect(wrapper.find('[data-testid="revisions-next"]').attributes('disabled')).toBeDefined()
  })

  it('keeps unchanged facts out of changes-only mode and flags missing snapshots explicitly', async () => {
    const rows = chronologicalRevisions(12)
    const api = new FakeWikiApi({
      querySpace: (req) => {
        if (req.kind === 'REVISIONS') {
          const offset = req.offset ?? 0
          const limit = req.limit ?? 10
          const slice = rows.slice(offset, offset + limit)
          return Promise.resolve({
            revisions: slice,
            total: rows.length,
            has_more: offset + slice.length < rows.length,
          })
        }
        if (req.kind === 'REVISION_DIFF') {
          return Promise.resolve({
            diff: {
              from_rev_id: req.from_rev_id ?? 0,
              to_rev_id: req.to_rev_id ?? 0,
              changes: [
                {
                  fact_key: 'partners(ent:page, org:lab)',
                  before_status: 'SUPPORTED',
                  after_status: 'REFUTED',
                  added_roots: ['o-video'],
                  removed_roots: ['o-audio'],
                },
              ],
            },
          })
        }
        if (req.kind === 'EVAL_SNAPSHOT') {
          const seq = Number(req.eval_opts?.AsOfSeq ?? 0)
          return Promise.resolve({
            snapshot: { as_of_seq: seq + 1, facts: {}, ordered_facts: [] },
          })
        }
        return Promise.resolve({})
      },
    })
    const { wrapper } = await mountWiki(api)
    await wrapper.find('[data-testid="tab-history"]').trigger('click')
    await flushPromises()
    await wrapper.find('input[data-rev-id="11"]').setValue(true)
    await wrapper.find('input[data-rev-id="12"]').setValue(true)
    await wrapper.find('[data-testid="compare-revisions"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="diff-snapshot-notice"]').text()).toBe(
      '未能加载授权版本快照，完整对比仅显示修订差异中的事实变更。',
    )
    await wrapper.find('[data-testid="diff-changes-only"]').trigger('click')
    const rowsView = wrapper.findAll('.wiki-diff__row')
    expect(rowsView).toHaveLength(1)
    expect(rowsView[0].text()).toContain('partners(ent:page, org:lab)')
  })

  it('shows a retryable Chinese error when revision history fails to load', async () => {
    const api = new FakeWikiApi({
      querySpace: () => Promise.reject(new ApiError(500, 'INTERNAL', 'boom')),
    })
    const { wrapper } = await mountWiki(api)
    await wrapper.find('[data-testid="tab-history"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('.wiki-history__error').text()).toBe('加载修订历史失败，请稍后重试')
    expect(wrapper.find('.wiki-history__subtitle').text()).toContain('修订总数暂不可用')
    expect(wrapper.find('[data-testid="tab-history"]').text()).toBe('历史')
  })
})

// ---------------------------------------------------------------------------
// 5. Historical as-of mode locks cross-dir eval
// ---------------------------------------------------------------------------

describe('Wiki historical as-of mode', () => {
  const asOfFact: GroundedFact = {
    fact_key: 'partners(ent:page, org:lab)',
    predicate: 'partners',
    args: [ENTITY_ID, 'org:lab'],
    status: 'SUPPORTED',
    supporting_root_obs_ids: ['o-audio', 'o-doc'],
    refuting_root_obs_ids: ['o-video'],
    proof_count: 2,
  }

  it('locks cross-dir eval controls when viewing historical as-of version', async () => {
    const api = new FakeWikiApi({
      querySpace: (req) => {
        const seq = Number(req.eval_opts?.AsOfSeq ?? 0)
        return Promise.resolve({
          snapshot: { as_of_seq: seq, facts: { [asOfFact.fact_key]: asOfFact }, ordered_facts: [asOfFact] },
        })
      },
    })
    const { wrapper } = await mountWiki(api)

    expect(wrapper.find('[data-testid="eval-run"]').attributes('disabled')).toBeUndefined()

    // Invalid as-of input is ignored.
    await wrapper.find('[data-testid="as-of-seq"]').setValue('abc')
    await wrapper.find('.wiki-toc__asof-form').trigger('submit')
    await flushPromises()
    expect(api.calls.querySpace).toHaveLength(0)

    await wrapper.find('[data-testid="as-of-seq"]').setValue('4')
    await wrapper.find('.wiki-toc__asof-form').trigger('submit')
    await flushPromises()
    // The frozen REST decoder binds the Go field name AsOfSeq (no json tag).
    expect(api.calls.querySpace).toEqual([
      { space_path: SPACE_PATH, kind: 'EVAL_SNAPSHOT', eval_opts: { AsOfSeq: 4 } },
    ])
    expect(wrapper.find('[data-testid="as-of-snapshot"]').text()).toContain(
      '历史序号 #4 · 本目录推演快照',
    )
    expect(wrapper.find('[data-testid="as-of-lock-banner"]').text()).toContain(
      '历史回看仅覆盖本目录，切回“最新”即可恢复跨目录关联推演',
    )
    expect(wrapper.find('.wiki-toc__lock').text()).toContain(
      '历史回看仅覆盖本目录，切回“最新”即可恢复跨目录关联推演',
    )

    const runButton = wrapper.find('[data-testid="eval-run"]')
    expect(runButton.attributes('disabled')).toBeDefined()
    await runButton.trigger('click')
    await flushPromises()
    expect(api.calls.evalScope).toHaveLength(0)

    // Historical snapshot drives inspector provenance roots.
    await wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    const relations = wrapper.find('[data-testid="inspector-relations"]').text()
    expect(relations).toContain('正面根证据 ×2')
    expect(relations).toContain('反证根证据 ×1')

    // Back to latest restores cross-dir eval.
    await wrapper.find('[data-testid="back-to-latest"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="as-of-lock-banner"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="eval-run"]').attributes('disabled')).toBeUndefined()
  })

  it('rejects mismatched snapshots and reports request failures instead of labelling latest data as historical', async () => {
    const mismatch = new FakeWikiApi({
      querySpace: (req) => {
        const seq = Number(req.eval_opts?.AsOfSeq ?? 0)
        return Promise.resolve({
          // Server ignored or rewrote the sequence: must not be shown as seq 4.
          snapshot: { as_of_seq: seq + 1, facts: { [asOfFact.fact_key]: asOfFact }, ordered_facts: [asOfFact] },
        })
      },
    })
    const mismatchView = await mountWiki(mismatch)
    await mismatchView.wrapper.find('[data-testid="as-of-seq"]').setValue('4')
    await mismatchView.wrapper.find('.wiki-toc__asof-form').trigger('submit')
    await flushPromises()

    expect(mismatchView.wrapper.find('[data-testid="as-of-snapshot"]').exists()).toBe(false)
    expect(mismatchView.wrapper.text()).toContain(
      '未能获取该版本序号对应的历史快照，请确认版本序号后重试',
    )
    expect(mismatchView.wrapper.find('.wiki-read__version').text()).toContain('序号 #4')
    await mismatchView.wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    expect(mismatchView.wrapper.find('[data-testid="inspector-relations"]').text()).toContain(
      '正面根证据 不可用',
    )

    const failing = new FakeWikiApi({
      querySpace: () => Promise.reject(new ApiError(500, 'INTERNAL', 'snapshot failed')),
    })
    const failingView = await mountWiki(failing)
    await failingView.wrapper.find('[data-testid="as-of-seq"]').setValue('4')
    await failingView.wrapper.find('.wiki-toc__asof-form').trigger('submit')
    await flushPromises()
    expect(failingView.wrapper.find('[data-testid="as-of-snapshot"]').exists()).toBe(false)
    expect(failingView.wrapper.text()).toContain('加载历史快照失败，请稍后重试')
  })

  it('hides live eval state in historical mode and blocks delegation eval starts until latest', async () => {
    const api = new FakeWikiApi({
      evalScope: () => Promise.resolve(delegatedEval()),
      revalidate: () => Promise.resolve({ verdict: 'VALID', valid: true }),
      querySpace: (req) => {
        const seq = Number(req.eval_opts?.AsOfSeq ?? 0)
        const historicalFact: GroundedFact = {
          fact_key: 'historical(ent:page)',
          predicate: 'historical',
          args: [ENTITY_ID],
          status: 'SUPPORTED',
          supporting_root_obs_ids: ['o-stable'],
          refuting_root_obs_ids: [],
          proof_count: 1,
        }
        return Promise.resolve({
          snapshot: {
            as_of_seq: seq,
            facts: { [historicalFact.fact_key]: historicalFact },
            ordered_facts: [historicalFact],
          },
        })
      },
    })
    const { wrapper } = await mountWiki(api, {
      delegationCompletions: { 'task-42': completedDelegation('task-42') },
    })

    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-delegated"]').exists()).toBe(true)

    await wrapper.find('[data-testid="as-of-seq"]').setValue('4')
    await wrapper.find('.wiki-toc__asof-form').trigger('submit')
    await flushPromises()
    // Live eval banners never render under a historical sequence label.
    expect(wrapper.find('[data-testid="eval-delegated"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="as-of-snapshot"]').text()).toContain(
      '历史序号 #4 · 本目录推演快照',
    )

    // A completion arriving while reading history cannot launch revalidation/eval.
    applyStreamFrame(
      streamFrame('erya.eval.delegation_completed', 20, { target_id: 'task-42' }),
    )
    await flushPromises()
    await flushPromises()
    expect(api.calls.revalidate).toHaveLength(0)
    expect(api.calls.evalScope).toHaveLength(1)

    // Back to latest allows the completion callback to revalidate in place.
    await wrapper.find('[data-testid="back-to-latest"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-delegated"]').exists()).toBe(true)
    applyStreamFrame(
      streamFrame('erya.eval.delegation_completed', 21, { target_id: 'task-42' }),
    )
    await flushPromises()
    await flushPromises()
    expect(api.calls.revalidate).toHaveLength(1)
    expect(api.calls.evalScope).toHaveLength(1)
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(true)
  })

  it('fences out-of-order historical snapshot responses across sequence changes', async () => {
    const pending = new Map<number, { resolve: (value: QuerySpaceResp) => void; seq: number }>()
    const api = new FakeWikiApi({
      querySpace: (req) => {
        const seq = Number(req.eval_opts?.AsOfSeq ?? 0)
        return new Promise<QuerySpaceResp>((resolve) => {
          pending.set(seq, { resolve, seq })
        })
      },
    })
    const { wrapper } = await mountWiki(api)
    const input = wrapper.find('[data-testid="as-of-seq"]')

    await input.setValue('4')
    await wrapper.find('.wiki-toc__asof-form').trigger('submit')
    await input.setValue('9')
    await wrapper.find('.wiki-toc__asof-form').trigger('submit')
    expect(pending.has(4)).toBe(true)
    expect(pending.has(9)).toBe(true)
    expect(wrapper.find('[data-testid="as-of-snapshot"]').exists()).toBe(false)

    pending.get(9)!.resolve({
      snapshot: { as_of_seq: 9, facts: { [asOfFact.fact_key]: asOfFact }, ordered_facts: [asOfFact] },
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="as-of-snapshot"]').text()).toContain('历史序号 #9')

    // Late arrival of sequence 4 must not overwrite sequence 9.
    pending.get(4)!.resolve({
      snapshot: { as_of_seq: 4, facts: {}, ordered_facts: [] },
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="as-of-snapshot"]').text()).toContain('历史序号 #9')
    expect(wrapper.find('.wiki-read__version').text()).toContain('序号 #9')
  })
})

// ---------------------------------------------------------------------------
// 6. Error & empty states
// ---------------------------------------------------------------------------

describe('Wiki workspace error and empty states', () => {
  it.each([
    { status: 404, code: 'NOT_FOUND' },
    { status: 403, code: 'FORBIDDEN' },
  ])('404/403 on unauthorized direct URL renders generic empty state ($status)', async ({ status, code }) => {
    const api = new FakeWikiApi({
      getWiki: () => Promise.reject(new ApiError(status, code, 'secret detail ent:missing')),
      getCatalog: () => Promise.resolve({ catalog: { spaces: {}, entity_registry: {} } }),
    })
    const { wrapper } = await mountWiki(api)
    const empty = wrapper.find('[data-testid="wiki-not-found"]')
    expect(empty.exists()).toBe(true)
    expect(empty.text()).toContain('词条不存在或无权查看')
    expect(wrapper.text()).not.toContain('secret detail')
    expect(wrapper.text()).not.toContain('ent:missing')
    expect(wrapper.find('.wiki-header').exists()).toBe(false)
  })

  it('opens an editable v0 shell on 404 when entity exists in fresh catalog, but rejects stale cache on revocation', async () => {
    const readableApi = new FakeWikiApi({
      getWiki: () => Promise.reject(new ApiError(404, 'NOT_FOUND', 'wiki not found')),
      getCatalog: () =>
        Promise.resolve({
          catalog: {
            spaces: { '/poi/s1e04': { path: '/poi/s1e04' } },
            entity_registry: {
              [ENTITY_ID]: {
                owner_space_path: '/poi/s1e04',
                visibility: 'INTERNAL',
              },
            },
          },
        }),
    })
    const { wrapper: okWrapper } = await mountWiki(readableApi)
    expect(okWrapper.find('[data-testid="wiki-not-found"]').exists()).toBe(false)
    expect(okWrapper.find('.wiki-header').exists()).toBe(true)
    expect(okWrapper.find('.wiki-header__breadcrumb').text()).toContain('/poi/s1e04')

    // Now simulate permission revocation: sharedCatalogState still has the entity cached,
    // but fresh getCatalog() omits it -> MUST render generic wiki-not-found (zero stale leak).
    const revokedApi = new FakeWikiApi({
      getWiki: () => Promise.reject(new ApiError(404, 'NOT_FOUND', 'wiki not found')),
      getCatalog: () => Promise.resolve({ catalog: { spaces: {}, entity_registry: {} } }),
    })
    const { wrapper: revokedWrapper } = await mountWiki(revokedApi)
    expect(revokedWrapper.find('[data-testid="wiki-not-found"]').exists()).toBe(true)
    expect(revokedWrapper.find('.wiki-header').exists()).toBe(false)
  })

  it('shows a retryable Chinese error for server failures', async () => {
    let attempts = 0
    const api = new FakeWikiApi({
      getWiki: () => {
        attempts += 1
        if (attempts === 1) {
          return Promise.reject(new ApiError(500, 'INTERNAL', 'boom'))
        }
        return Promise.resolve(baseWiki())
      },
    })
    const { wrapper } = await mountWiki(api)
    expect(wrapper.find('[data-testid="wiki-error"]').text()).toContain(
      '加载词条失败，请稍后重试',
    )
    await wrapper.find('[data-testid="wiki-error"] button').trigger('click')
    await flushPromises()
    expect(attempts).toBe(2)
    expect(wrapper.find('.wiki-header').exists()).toBe(true)
  })

  it('renders the empty selection state at /wiki and reloads on entity change', async () => {
    const api = new FakeWikiApi()
    const { wrapper, router } = await mountWiki(api, { initial: '/wiki' })
    expect(wrapper.find('[data-testid="wiki-no-selection"]').exists()).toBe(true)
    expect(api.calls.getWiki).toHaveLength(0)

    await router.push(`/wiki/${encodeURIComponent('ent:other')}`)
    await flushPromises()
    expect(api.calls.getWiki.map((call) => call.entityId)).toEqual(['ent:other'])
    expect(wrapper.find('.wiki-header').exists()).toBe(true)
  })
})
