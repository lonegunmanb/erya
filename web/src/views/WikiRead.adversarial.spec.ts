import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { createMemoryHistory } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError, EryaApiClient } from '../api/client'
import { resetSessionState, sessionState } from '../api/session'
import {
  HttpWikiApi,
  wikiEntityPath,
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
  type WikiObservation,
  type WikiReadResp,
} from '../api/wiki'
import MediaEvidencePlayer from '../components/wiki/MediaEvidencePlayer.vue'
import WikiInspectorPane from '../components/wiki/WikiInspectorPane.vue'
import WikiReadPane from '../components/wiki/WikiReadPane.vue'
import {
  renderWikiMarkdown,
  resolveVerifiedTocHeadings,
  validateExternalUrl,
  type WikiSelection,
} from '../components/wiki/markdown'
import { createEryaRouter } from '../router'
import { applyStreamFrame, resetTelemetryState } from '../stores/telemetry'
import WikiWorkspaceView from './WikiWorkspaceView.vue'

const ENTITY_ID = 'ent:page'
const SPACE_PATH = '/org/wiki'

const FORBIDDEN_UI_TOKENS = [
  'PeerLink',
  'OpaqueStub',
  'PermGovern',
  'UNION_EVAL',
  'WITHDRAWN',
  'VaultFence',
]

function baseWiki(overrides: Partial<WikiReadResp> = {}): WikiReadResp {
  return {
    entity_id: ENTITY_ID,
    owner_space_path: SPACE_PATH,
    version: 3,
    content_markdown: [
      '## 概述',
      '',
      '无框正文，关联 [[entity:org:lab|实验室]]，关系 [[rel:partners->org:lab#clm:clm-1#lnk:lnk-1@obs:o-audio|合作关系]]，声明 [[claim:funded(self, org:lab)#clm:clm-2@obs:o-doc|接受资助]]。',
      '',
      '受限引用 [[opaque:anon-1|[无权查看]]]、[[redacted_obs|[受限依据]]]、[[redacted_claim:anon-2|[受限声明]]] 与 [[rel:partners->opaque:anon-3@obs:redacted|合作]]。',
      '',
      '依据 [[obs:o-audio|录音]][[obs:o-doc|报告]][[obs:o-video|视频]]。',
    ].join('\n'),
    headings: [{ level: 2, id: 'h-overview', text: '概述' }],
    has_redacted_content: true,
    has_user_draft: false,
    entities: {
      [ENTITY_ID]: { name: '对抗测试条目', visibility: 'INTERNAL', space_path: SPACE_PATH },
      'org:lab': { name: '前沿实验室', visibility: 'PUBLIC', space_path: '/org/lab' },
      'org:secret': { name: '机密单位', visibility: 'PRIVATE', space_path: '/org/secret' },
    },
    claims: {
      'clm-1': { predicate: 'partners', polarity: 'POSITIVE', status: 'SUPPORTED' },
      'clm-2': { predicate: 'funded', polarity: 'POSITIVE', status: 'CONTESTED' },
    },
    links: {
      'lnk-1': { status: 'ACTIVE', version: 1, predicate: 'partners' },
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
    catalog_epoch: 1,
    space_epochs: { [SPACE_PATH]: 1 },
    budget: { max_hops: 3 },
    coverage_status: 'COMPLETE',
    input_digest: 'sha256:adversarial',
    complete: true,
    ...overrides,
  }
}

function evalWithStatus(status: string, snapshot?: EvalSnapshot): EvalResponse {
  const complete = status === 'COMPLETE'
  return {
    status,
    publishable: complete,
    manifest: makeManifest(
      complete
        ? { coverage_status: 'COMPLETE', complete: true }
        : {
            coverage_status: 'INCOMPLETE_BUDGET_EXCEEDED',
            complete: false,
            truncated_by: 'max_facts_read',
            budget: { max_hops: 3, max_facts_read: 2000 },
          },
    ),
    usage: {
      rows_read: 10,
      payload_bytes: 256,
      entities_visited: 2,
      facts_loaded: 2,
      edges_read: 3,
      truncated: !complete,
      ...(complete ? {} : { truncation_reason: 'max_facts_read' }),
    },
    snapshot,
    delegation_task_id: status === 'DELEGATED_TO_NIB' ? 'task-99' : undefined,
    cost_metrics: {
      rows_read: 10,
      payload_bytes: 256,
      actor_wait_ms: 1,
      total_elapsed_ms: 4,
    },
  }
}

function completeEval(): EvalResponse {
  const facts: GroundedFact[] = [
    {
      fact_key: 'partners(ent:page, org:lab)',
      predicate: 'partners',
      args: [ENTITY_ID, 'org:lab'],
      status: 'WITHDRAWN',
      supporting_root_obs_ids: ['o-audio'],
      refuting_root_obs_ids: [],
      proof_count: 1,
    },
    {
      fact_key: 'funded(ent:page, org:lab)',
      predicate: 'funded',
      args: [ENTITY_ID, 'org:lab'],
      status: 'SUPPORTED',
      supporting_root_obs_ids: ['o-doc'],
      refuting_root_obs_ids: [],
      proof_count: 1,
    },
  ]
  const snapshot: EvalSnapshot = {
    as_of_seq: 6,
    facts: Object.fromEntries(facts.map((fact) => [fact.fact_key, fact])),
    ordered_facts: facts,
  }
  return evalWithStatus('COMPLETE', snapshot)
}

function makeRevision(overrides: Partial<Revision> = {}): Revision {
  return {
    rev_id: 1,
    space_path: SPACE_PATH,
    author: { kind: 'USER', identity_id: 'user:alice' },
    is_bot: false,
    summary: '修订摘要',
    committed_at_seq: 5,
    ...overrides,
  }
}

function streamFrame(eventType: string, cursor: number, extra: Record<string, unknown> = {}) {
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
        ...extra,
      },
    },
  }
}

function delegatedCompletion(
  snapshot: EvalSnapshot = completeEval().snapshot!,
): AsyncEvalResult {
  return {
    prior_manifest: makeManifest({
      coverage_status: 'INCOMPLETE_BUDGET_EXCEEDED',
      complete: false,
      truncated_by: 'max_facts_read',
      budget: { max_hops: 3, max_facts_read: 2000 },
    }),
    replay_manifest: makeManifest({
      coverage_status: 'COMPLETE',
      complete: true,
      budget: { max_hops: 3, max_facts_read: 5000 },
    }),
    referenced_entity_ids: [ENTITY_ID],
    snapshot,
  }
}

interface FakeHandlers {
  getWiki?: (entityId: string) => Promise<WikiReadResp>
  evalScope?: (req: ScopeRequest) => Promise<EvalResponse>
  revalidate?: (req: ScopeRequest, res: AsyncEvalResult) => Promise<RevalidateResponse>
  querySpace?: (req: SpaceQueryRequest) => Promise<QuerySpaceResp>
  getCatalog?: () => Promise<CatalogResp>
  getInbox?: (query?: { limit?: number; entity_id?: string }) => Promise<InboxResp>
  getBlobMeta?: (blobId: string) => Promise<BlobMeta>
  resolveDelegationCompletion?: (taskId: string) => Promise<AsyncEvalResult | null>
  revokeLink?: (linkId: string, reason: string) => Promise<void>
}

class FakeWikiApi implements WikiApi {
  readonly calls = {
    evalScope: [] as ScopeRequest[],
    revalidate: [] as Array<{ current: ScopeRequest; asyncResult: AsyncEvalResult }>,
    querySpace: [] as SpaceQueryRequest[],
    getWiki: [] as string[],
    getCatalog: 0,
    getInbox: [] as Array<{ limit?: number; entity_id?: string }>,
    revokeLink: [] as Array<{ linkId: string; reason: string }>,
    resolveDelegation: [] as string[],
    updateEntitySettings: [] as Array<{ entityId: string; req: EntitySettingsRequest }>,
  }

  private lastEntityId = ENTITY_ID

  constructor(private readonly handlers: FakeHandlers = {}) {}

  getWiki(entityId: string): Promise<WikiReadResp> {
    this.calls.getWiki.push(entityId)
    this.lastEntityId = entityId
    return this.handlers.getWiki
      ? this.handlers.getWiki(entityId)
      : Promise.resolve(baseWiki({ entity_id: entityId }))
  }

  getDraft(_entityId: string): Promise<UserDraft> {
    return Promise.reject(new Error('unused'))
  }

  putDraft(_entityId: string, _content: string, _summary: string): Promise<UserDraft> {
    return Promise.reject(new Error('unused'))
  }

  deleteDraft(_entityId: string): Promise<void> {
    return Promise.resolve()
  }

  querySpace(req: SpaceQueryRequest): Promise<QuerySpaceResp> {
    this.calls.querySpace.push(req)
    return this.handlers.querySpace ? this.handlers.querySpace(req) : Promise.resolve({})
  }

  evalScope(req: ScopeRequest): Promise<EvalResponse> {
    this.calls.evalScope.push(req)
    return this.handlers.evalScope ? this.handlers.evalScope(req) : Promise.resolve(completeEval())
  }

  revalidate(current: ScopeRequest, asyncResult: AsyncEvalResult): Promise<RevalidateResponse> {
    this.calls.revalidate.push({ current, asyncResult })
    return this.handlers.revalidate
      ? this.handlers.revalidate(current, asyncResult)
      : Promise.resolve({ verdict: 'VALID', valid: true })
  }

  updateEntitySettings(entityId: string, req: EntitySettingsRequest): Promise<unknown> {
    this.calls.updateEntitySettings.push({ entityId, req })
    return Promise.resolve({})
  }

  getBlobMeta(blobId: string): Promise<BlobMeta> {
    return this.handlers.getBlobMeta
      ? this.handlers.getBlobMeta(blobId)
      : Promise.reject(new Error('unused'))
  }

  getCatalog(): Promise<CatalogResp> {
    this.calls.getCatalog += 1
    if (this.handlers.getCatalog) {
      return this.handlers.getCatalog()
    }
    return Promise.resolve({
      catalog: {
        spaces: { [SPACE_PATH]: { user_grants: {} } },
        entity_registry: {
          [this.lastEntityId]: {
            entity_id: this.lastEntityId,
            owner_space_path: SPACE_PATH,
            auto_accept_links: false,
          },
        },
      },
    })
  }

  getInbox(query?: { limit?: number; entity_id?: string }): Promise<InboxResp> {
    this.calls.getInbox.push(query ?? {})
    return this.handlers.getInbox ? this.handlers.getInbox(query) : Promise.resolve({ items: [] })
  }

  resolveDelegationCompletion(taskId: string): Promise<AsyncEvalResult | null> {
    this.calls.resolveDelegation.push(taskId)
    return this.handlers.resolveDelegationCompletion
      ? this.handlers.resolveDelegationCompletion(taskId)
      : Promise.resolve(null)
  }

  revokeLink(linkId: string, reason: string): Promise<void> {
    this.calls.revokeLink.push({ linkId, reason })
    return this.handlers.revokeLink
      ? this.handlers.revokeLink(linkId, reason)
      : Promise.resolve()
  }
}

const mounted: VueWrapper[] = []

interface MountOptions {
  canGovern?: boolean | null
  delegationCompletions?: DelegationCompletionSource
}

async function mountWiki(api: WikiApi, initial?: string, options: MountOptions = {}) {
  const router = createEryaRouter(createMemoryHistory())
  const path = initial ?? `/wiki/${encodeURIComponent(ENTITY_ID)}`
  await router.push(path)
  await router.isReady()
  const props: Record<string, unknown> = {
    api,
    delegationCompletions: options.delegationCompletions,
  }
  if (options.canGovern !== null) {
    props.canGovern = options.canGovern ?? true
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

function renderHost(markdown: string) {
  return mount(
    defineComponent({
      name: 'AdversarialMarkdownHost',
      setup() {
        return () => renderWikiMarkdown(markdown, {})
      },
    }),
  )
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

beforeEach(() => {
  resetTelemetryState()
  resetSessionState()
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
  resetSessionState()
  delete (window as unknown as Record<string, unknown>).__eryaXss
  vi.restoreAllMocks()
})

describe('WikiRead adversarial security', () => {
  it('blocks XSS payloads in prose and links through markdown-it html:false + VNode rendering', () => {
    const payload = [
      '<script>window.__eryaXss = 1</script>',
      '<img src=x onerror="window.__eryaXss = 2">',
      '<iframe src="javascript:window.__eryaXss=3"></iframe>',
      '[恶意链接](javascript:window.__eryaXss=4)',
      '[大小写混用](JaVaScRiPt:window.__eryaXss=5)',
      '[数据链接](data:text/html;base64,PHNjcmlwdD53aW5kb3cuX19lcnlhWHNzPTY8L3NjcmlwdD4=)',
      '[vb 链接](vbscript:msgbox(1))',
      '[文件链接](file:///etc/passwd)',
      '[协议相对](//evil.example/steal)',
      '[正常链接](https://example.com/doc)',
      '[相对链接](/spaces)',
      '[页内锚点](#概述)',
    ].join('\n\n')

    const wrapper = renderHost(payload)
    mounted.push(wrapper)

    expect((window as unknown as Record<string, unknown>).__eryaXss).toBeUndefined()
    expect(wrapper.findAll('script, img, iframe, object, embed').length).toBe(0)
    expect(wrapper.html()).toContain('&lt;script&gt;')
    for (const anchor of wrapper.findAll('a')) {
      const href = anchor.attributes('href') ?? ''
      expect(href).not.toMatch(/^\s*(javascript|data|vbscript|file):/i)
      expect(href.startsWith('//')).toBe(false)
    }
    const safeHrefs = wrapper.findAll('a').map((anchor) => anchor.attributes('href'))
    expect(safeHrefs).toContain('https://example.com/doc')
    expect(safeHrefs).toContain('/spaces')
    expect(safeHrefs).toContain('#%E6%A6%82%E8%BF%B0')
  })

  it('escapes injection in observation title, timestamp labels and external URL', async () => {
    const malicious: WikiObservation = {
      title: '<img src=x onerror="window.__eryaXss=9">',
      media_category: 'DOCUMENT',
      external_url: 'javascript:window.__eryaXss=10',
      timestamps: [{ label: '<script>window.__eryaXss=11</script>', offset_sec: 5 }],
    }
    const wrapper = mount(MediaEvidencePlayer, {
      props: { observation: malicious, observationId: 'o-xss' },
    })
    mounted.push(wrapper)
    await flushPromises()

    expect((window as unknown as Record<string, unknown>).__eryaXss).toBeUndefined()
    expect(wrapper.findAll('script, img, iframe').length).toBe(0)
    expect(wrapper.find('a.media-evidence__link').exists()).toBe(false)
    expect(wrapper.find('.media-evidence__blocked').text()).toBe('外部链接不可用')
    expect(wrapper.text()).toContain('<img src=x onerror="window.__eryaXss=9">')
    expect(wrapper.text()).toContain('<script>window.__eryaXss=11</script>')
  })

  it('rejects dangerous protocols and accepts only http/https ExternalURL values', () => {
    const rejected = [
      'javascript:alert(1)',
      'JaVaScRiPt:alert(1)',
      ' javascript:alert(1)',
      'java\nscript:alert(1)',
      'data:text/html,<script>alert(1)</script>',
      'file:///etc/passwd',
      'vbscript:msgbox(1)',
      '//evil.example/file',
      '/relative/path',
      'mailto:someone@example.com',
      '',
      '   ',
    ]
    for (const raw of rejected) {
      expect(validateExternalUrl(raw), raw).toBeNull()
    }
    expect(validateExternalUrl('http://example.com/a')).toBe('http://example.com/a')
    expect(validateExternalUrl('https://example.com/a.pdf')).toBe('https://example.com/a.pdf')
    expect(validateExternalUrl('  https://example.com/a.pdf  ')).toBe('https://example.com/a.pdf')
  })

  it('embeds audio/video via same-origin blob URLs with timestamp seeking and blocks malicious externals', async () => {
    const video: WikiObservation = {
      title: '视频依据',
      media_category: 'VIDEO',
      blob_id: 'blob/video 1',
      external_url: 'data:text/html,<script>window.__eryaXss=1</script>',
      timestamps: [{ label: '关键画面', offset_sec: 75 }],
    }
    const wrapper = mount(MediaEvidencePlayer, {
      props: { observation: video, observationId: 'o-video' },
    })
    mounted.push(wrapper)
    await flushPromises()

    expect(wrapper.find('a.media-evidence__link[href^="javascript"]').exists()).toBe(false)
    expect(wrapper.find('a.media-evidence__link[href^="data:"]').exists()).toBe(false)
    const videoEl = wrapper.find('video')
    expect(videoEl.exists()).toBe(true)
    expect(videoEl.attributes('src')).toBe('/api/v1/blobs/blob%2Fvideo%201')
    expect(videoEl.attributes('src')?.startsWith('/api/v1/blobs/')).toBe(true)
    expect(videoEl.attributes('controls')).toBeDefined()
    expect(videoEl.attributes('preload')).toBe('metadata')

    let currentTimeValue = 0
    Object.defineProperty(videoEl.element, 'currentTime', {
      configurable: true,
      get: () => currentTimeValue,
      set: (value: number) => {
        currentTimeValue = value
      },
    })
    await wrapper.find('.media-evidence__stamp').trigger('click')
    expect(currentTimeValue).toBe(75)
    expect(HTMLMediaElement.prototype.play).toHaveBeenCalled()

    const audio: WikiObservation = {
      title: '音频依据',
      media_category: 'AUDIO',
      blob_id: 'blob-audio-2',
      timestamps: [],
    }
    const audioWrapper = mount(MediaEvidencePlayer, {
      props: { observation: audio, observationId: 'o-audio-2' },
    })
    mounted.push(audioWrapper)
    const audioEl = audioWrapper.find('audio')
    expect(audioEl.exists()).toBe(true)
    expect(audioEl.attributes('src')).toBe('/api/v1/blobs/blob-audio-2')
    expect(audioWrapper.find('video').exists()).toBe(false)
  })

  it('never renders redacted/opaque references as withdrawn and leaks no opaque identifiers', () => {
    const markdown = [
      '受限 [[opaque:anon-1|[无权查看]]] 与 [[redacted_obs|[受限依据]]] 与 [[redacted_claim:anon-2|[受限声明]]]。',
      '',
      '关系 [[rel:partners->opaque:anon-3@obs:redacted|合作]] 和 [[rel:partners->opaque:l-active#lnk:l-active@obs:redacted|披露]]。',
      '',
      '声明 [[claim:funded(self, org:lab)@obs:redacted|接受资助]]，依据 [[obs:redacted|受限依据]]。',
    ].join('\n')
    const wrapper = renderHost(markdown)
    mounted.push(wrapper)
    const text = wrapper.text()
    const html = wrapper.html()

    expect(text).toContain('[无权查看]')
    expect(text).toContain('[⊘ 受限依据]')
    expect(text).toContain('[⊘ 受限声明]')
    expect(text).not.toContain('已撤回')
    expect(text).not.toContain('WITHDRAWN')
    for (const leak of ['anon-', 'opaque:', 'redacted_obs', 'redacted_claim']) {
      expect(text, leak).not.toContain(leak)
      expect(html, leak).not.toContain(leak)
    }
    expect(html).not.toContain('data-observation-id="redacted"')
    expect(html).not.toContain('obs:redacted')
  })

  it('keeps all main-workspace copy human-readable and maps WITHDRAWN facts to Chinese', async () => {
    const api = new FakeWikiApi({
      querySpace: (req) => {
        if (req.kind === 'REVISIONS') {
          return Promise.resolve({
            revisions: [
              makeRevision({
                rev_id: 2,
                is_bot: true,
                author: { kind: 'AGENT', identity_id: 'agent:scribe' },
                summary: '自动整理关系',
              }),
              makeRevision({ rev_id: 1, summary: '人工修订' }),
            ],
            total: 2,
            has_more: false,
          })
        }
        if (req.kind === 'REVISION_DIFF') {
          return Promise.resolve({
            diff: {
              from_rev_id: 1,
              to_rev_id: 2,
              changes: [
                {
                  fact_key: 'partners(ent:page, org:lab)',
                  before_status: 'WITHDRAWN',
                  after_status: 'SUPPORTED',
                  added_roots: ['o-doc'],
                  removed_roots: ['o-audio'],
                },
              ],
            },
          })
        }
        return Promise.resolve({})
      },
    })
    const { wrapper } = await mountWiki(api)

    const assertHumanCopy = () => {
      const text = wrapper.text()
      for (const token of FORBIDDEN_UI_TOKENS) {
        expect(text, token).not.toContain(token)
      }
    }

    assertHumanCopy()

    // Eval COMPLETE with a WITHDRAWN fact renders human status, not raw token.
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="eval-complete"]').text()).toContain('已撤回')
    expect(wrapper.find('[data-testid="eval-complete"]').text()).toContain('已证实')
    assertHumanCopy()

    // Inspector relations/entity/evidence tabs.
    await wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    assertHumanCopy()
    const tabs = wrapper.findAll('.wiki-inspector__tab')
    for (const index of [1, 2]) {
      await tabs[index].trigger('click')
      await flushPromises()
      assertHumanCopy()
    }

    // History and diff tabs.
    await wrapper.find('[data-testid="tab-history"]').trigger('click')
    await flushPromises()
    assertHumanCopy()
    await wrapper.find('input[data-rev-id="1"]').setValue(true)
    await wrapper.find('input[data-rev-id="2"]').setValue(true)
    await wrapper.find('[data-testid="compare-revisions"]').trigger('click')
    await flushPromises()
    const diff = wrapper.find('[data-testid="revision-diff"]')
    expect(diff.exists()).toBe(true)
    expect(diff.text()).toContain('已撤回')
    expect(diff.text()).toContain('已证实')
    assertHumanCopy()
  })

  it('never presents INCOMPLETE_BUDGET_EXCEEDED or DELEGATED_TO_NIB as conflict-free', async () => {
    const incompleteApi = new FakeWikiApi({
      evalScope: () => Promise.resolve(evalWithStatus('INCOMPLETE_BUDGET_EXCEEDED')),
    })
    const incomplete = await mountWiki(incompleteApi)
    await incomplete.wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    const incompleteBanner = incomplete.wrapper.find('[data-testid="eval-incomplete"]')
    expect(incompleteBanner.exists()).toBe(true)
    expect(incompleteBanner.text()).not.toContain('无冲突')
    expect(incompleteBanner.text()).not.toContain('冲突')
    expect(incompleteBanner.text()).not.toContain('关联推演完成')
    expect(incomplete.wrapper.text()).not.toContain('无冲突')
    expect(incomplete.wrapper.text()).not.toContain('INCOMPLETE_BUDGET_EXCEEDED')
    expect(incomplete.wrapper.text()).not.toContain('DELEGATED_TO_NIB')
    expect(incomplete.wrapper.find('[data-testid="eval-complete"]').exists()).toBe(false)

    const delegatedApi = new FakeWikiApi({
      evalScope: () => Promise.resolve(evalWithStatus('DELEGATED_TO_NIB')),
    })
    const delegated = await mountWiki(delegatedApi)
    await delegated.wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    const delegatedBanner = delegated.wrapper.find('[data-testid="eval-delegated"]')
    expect(delegatedBanner.exists()).toBe(true)
    expect(delegatedBanner.text()).not.toContain('DELEGATED_TO_NIB')
    expect(delegatedBanner.text()).not.toContain('无冲突')
    expect(delegated.wrapper.text()).not.toContain('无冲突')
    expect(delegated.wrapper.text()).not.toContain('关联推演完成')
  })

  it('ignores non-delegation WS events and revalidates only on delegation_completed', async () => {
    const api = new FakeWikiApi({
      evalScope: () => Promise.resolve(evalWithStatus('DELEGATED_TO_NIB')),
      revalidate: () => Promise.resolve({ verdict: 'VALID', valid: true }),
    })
    const { wrapper } = await mountWiki(api, undefined, {
      delegationCompletions: { 'task-99': delegatedCompletion() },
    })
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()

    for (const type of [
      'erya.space.config_changed',
      'erya.space.peer_link_changed',
      'erya.revision.committed',
    ]) {
      applyStreamFrame(streamFrame(type, 10, { target_id: 'task-99' }))
      await flushPromises()
    }
    expect(api.calls.revalidate).toHaveLength(0)

    // A completion for an unrelated task must be ignored.
    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 11, { target_id: 'task-other' }))
    await flushPromises()
    expect(api.calls.revalidate).toHaveLength(0)

    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 12, { target_id: 'task-99' }))
    await flushPromises()
    await flushPromises()
    expect(api.calls.revalidate).toHaveLength(1)
    const submitted = api.calls.revalidate[0].asyncResult
    expect(submitted.snapshot?.as_of_seq).toBe(6)
    expect(submitted.prior_manifest?.coverage_status).toBe('INCOMPLETE_BUDGET_EXCEEDED')
    expect(submitted.prior_manifest?.truncated_by).toBe('max_facts_read')
    expect(submitted.prior_manifest?.budget?.max_facts_read).toBe(2000)
    expect(submitted.replay_manifest?.coverage_status).toBe('COMPLETE')
    expect(submitted.replay_manifest?.complete).toBe(true)
    expect(submitted.replay_manifest?.budget?.max_facts_read).toBe(5000)
    expect(api.calls.revalidate[0].current.budget?.max_facts_read).toBe(5000)
    expect(api.calls.evalScope).toHaveLength(1)
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="eval-revalidation"]').text()).toContain(
      '后台深度推演已完成，结果校验通过',
    )
  })

  it('keeps historical as-of mode locked and reports snapshot failures without re-enabling eval', async () => {
    const api = new FakeWikiApi({
      querySpace: () => Promise.reject(new ApiError(500, 'INTERNAL', 'snapshot unavailable')),
    })
    const { wrapper } = await mountWiki(api)

    expect(wrapper.find('[data-testid="eval-run"]').attributes('disabled')).toBeUndefined()
    await wrapper.find('[data-testid="as-of-seq"]').setValue('5')
    await wrapper.find('.wiki-toc__asof-form').trigger('submit')
    await flushPromises()

    expect(wrapper.find('.wiki-banner--error').text()).toBe('加载历史快照失败，请稍后重试')
    expect(wrapper.find('[data-testid="as-of-lock-banner"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="eval-run"]').attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(api.calls.evalScope).toHaveLength(0)

    await wrapper.find('[data-testid="back-to-latest"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('.wiki-banner--error').exists()).toBe(false)
    expect(wrapper.find('[data-testid="eval-run"]').attributes('disabled')).toBeUndefined()
  })

  it('ignores a slow stale wiki response that resolves after navigating to another entity', async () => {
    const first = deferred<WikiReadResp>()
    const second = deferred<WikiReadResp>()
    const api = new FakeWikiApi({
      getWiki: (entityId) => (entityId === 'ent:first' ? first.promise : second.promise),
    })
    const { wrapper, router } = await mountWiki(api, '/wiki/ent:first')

    await router.push('/wiki/ent:second')
    await flushPromises()
    second.resolve(
      baseWiki({
        entity_id: 'ent:second',
        entities: {
          'ent:second': { name: '第二词条', visibility: 'INTERNAL', space_path: SPACE_PATH },
        },
      }),
    )
    await flushPromises()
    expect(wrapper.find('.wiki-header__title').text()).toBe('第二词条')

    // Stale first response resolves last and must not overwrite the active entity.
    first.resolve(
      baseWiki({
        entity_id: 'ent:first',
        entities: {
          'ent:first': { name: '第一词条', visibility: 'PRIVATE', space_path: '/org/old' },
        },
      }),
    )
    await flushPromises()
    expect(wrapper.find('.wiki-header__title').text()).toBe('第二词条')
    expect(wrapper.find('.wiki-header__breadcrumb').text()).toContain(SPACE_PATH)
    expect(wrapper.find('.wiki-header__breadcrumb').text()).not.toContain('/org/old')
  })

  it('renders 404 and 403 as the same generic unauthorized empty state', async () => {
    for (const status of [404, 403]) {
      const api = new FakeWikiApi({
        getWiki: () => Promise.reject(new ApiError(status, 'NOT_FOUND', 'hidden')),
        getCatalog: () => Promise.resolve({ catalog: { spaces: {}, entity_registry: {} } }),
      })
      const { wrapper } = await mountWiki(api)
      const empty = wrapper.find('[data-testid="wiki-not-found"]')
      expect(empty.exists()).toBe(true)
      expect(empty.text()).toContain('词条不存在或无权查看')
      expect(wrapper.text()).not.toContain('无权限访问')
      expect(wrapper.text()).not.toContain('不存在该词条')
    }
  })
})

describe('WikiRead QC regressions', () => {
  it('QC-001 preserves literal namespace colons through HttpWikiApi and keeps 404 generic', async () => {
    expect(wikiEntityPath('person:alice')).toBe('person:alice')
    expect(wikiEntityPath('person:alice/notes')).toBe('person:alice%2Fnotes')
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url === '/api/v1/wiki/person:alice') {
        return new Response(JSON.stringify(baseWiki({ entity_id: 'person:alice' })), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      return new Response(JSON.stringify({ code: 'NOT_FOUND', message: 'hidden' }), {
        status: 404,
        headers: { 'Content-Type': 'application/json' },
      })
    })
    const client = new EryaApiClient({
      baseUrl: '',
      fetchImpl: fetchMock as unknown as typeof fetch,
      getCredentials: () => undefined,
    })
    const api = new HttpWikiApi(client)
    const wiki = await api.getWiki('person:alice')
    expect(wiki.entity_id).toBe('person:alice')
    const requestedUrl = String(fetchMock.mock.calls[0][0])
    expect(requestedUrl).toBe('/api/v1/wiki/person:alice')
    expect(requestedUrl).not.toContain('%3A')
    await expect(api.getWiki('person:secret')).rejects.toMatchObject({ status: 404 })

    const deniedApi = new FakeWikiApi({
      getWiki: () => Promise.reject(new ApiError(404, 'NOT_FOUND', 'hidden')),
      getCatalog: () => Promise.resolve({ catalog: { spaces: {}, entity_registry: {} } }),
    })
    const { wrapper } = await mountWiki(deniedApi)
    expect(wrapper.find('[data-testid="wiki-not-found"]').text()).toContain(
      '词条不存在或无权查看',
    )
  })

  it('QC-007 maps headings by source position across list layouts and highlights on scroll', async () => {
    const markdown = ['Introdução', '2. ## 列表内标题', '', '## 下一步'].join('\n')
    const headings = [
      { level: 2, id: 'h-in-list', text: '列表内标题' },
      { level: 2, id: 'h-next', text: '下一步' },
    ]
    const host = mount(
      defineComponent({
        name: 'HeadingMappingHost',
        setup() {
          return () =>
            renderWikiMarkdown(markdown, {
              headings,
              hydration: baseWiki(),
              currentEntityId: ENTITY_ID,
            })
        },
      }),
    )
    mounted.push(host)
    const h2s = host.findAll('h2')
    expect(h2s.map((node) => node.attributes('id'))).toEqual(['h-in-list', 'h-next'])
    expect(h2s.every((node) => node.attributes('data-heading-mismatch') === undefined)).toBe(true)

    const disagreement = mount(
      defineComponent({
        name: 'HeadingMismatchHost',
        setup() {
          return () =>
            renderWikiMarkdown('标题\n-', {
              headings: [{ level: 2, id: 'h-server', text: '服务标题' }],
              hydration: baseWiki(),
              currentEntityId: ENTITY_ID,
            })
        },
      }),
    )
    mounted.push(disagreement)
    const mismatch = disagreement.find('h2')
    expect(mismatch.attributes('data-heading-mismatch')).toBe('true')
    expect(mismatch.attributes('id')).not.toBe('h-server')

    const readPane = mount(WikiReadPane, {
      props: {
        markdown: '## 一\n\n内容\n\n## 二\n\n内容',
        hydration: baseWiki(),
        currentEntityId: ENTITY_ID,
        version: 3,
        historical: false,
        asOfSeq: null,
        headings: [
          { level: 2, id: 'h-one', text: '一' },
          { level: 2, id: 'h-two', text: '二' },
        ],
        evalResult: null,
        evalBusy: false,
      },
      attachTo: document.body,
    })
    mounted.push(readPane)
    await flushPromises()
    const domHeadings = readPane.findAll('.wiki-prose h2[id]')
    expect(domHeadings.map((node) => node.attributes('id'))).toEqual(['h-one', 'h-two'])
    Object.defineProperty(domHeadings[0].element, 'offsetTop', {
      configurable: true,
      value: 0,
    })
    Object.defineProperty(domHeadings[1].element, 'offsetTop', {
      configurable: true,
      value: 220,
    })
    const proseRoot = readPane.element as HTMLElement
    proseRoot.scrollTop = 260
    await proseRoot.dispatchEvent(new Event('scroll'))
    await flushPromises()
    const activeEvents = readPane.emitted('heading-active') ?? []
    expect(activeEvents[activeEvents.length - 1]).toEqual(['h-two'])
  })

  it('QC-008 shows inline restricted evidence for isolated redacted relation and claim bindings', () => {
    for (const markdown of [
      '[[rel:partners->org:lab@obs:redacted|合作关系]]',
      '[[claim:funded(self, org:lab)@obs:redacted|接受资助]]',
    ]) {
      const wrapper = renderHost(markdown)
      mounted.push(wrapper)
      const text = wrapper.text()
      const html = wrapper.html()
      expect(text, markdown).toContain('[⊘ 受限依据]')
      expect(text, markdown).not.toContain('已撤回')
      expect(text, markdown).not.toContain('WITHDRAWN')
      expect(text, markdown).not.toContain('@obs:')
      expect(text, markdown).not.toContain('redacted')
      expect(html, markdown).not.toContain('data-observation-id="redacted"')
    }
  })

  it('QC-009 renders authored direction and matches provenance by exact ordered tuple only', async () => {
    const facts: GroundedFact[] = [
      {
        fact_key: 'funded(org:lab, ent:page)',
        predicate: 'funded',
        args: ['org:lab', ENTITY_ID],
        status: 'SUPPORTED',
        supporting_root_obs_ids: ['o-fund'],
        refuting_root_obs_ids: [],
        proof_count: 1,
      },
      {
        fact_key: 'funded(ent:page, org:lab)',
        predicate: 'funded',
        args: [ENTITY_ID, 'org:lab'],
        status: 'SUPPORTED',
        supporting_root_obs_ids: ['o-outgoing'],
        refuting_root_obs_ids: ['o-refute'],
        proof_count: 1,
      },
      {
        fact_key: 'funded(org:lab, ent:other)',
        predicate: 'funded',
        args: ['org:lab', 'ent:other'],
        status: 'SUPPORTED',
        supporting_root_obs_ids: ['o-other'],
        refuting_root_obs_ids: [],
        proof_count: 1,
      },
    ]
    const incoming: WikiSelection = {
      kind: 'rel',
      predicate: 'funded',
      direction: '<-',
      targetEntityId: 'org:lab',
      targetName: '前沿实验室',
      linkId: 'lnk-1',
      observationId: 'o-doc',
    }
    const wrapper = mount(WikiInspectorPane, {
      props: {
        selection: incoming,
        hydration: baseWiki(),
        currentEntityId: ENTITY_ID,
        canGovern: true,
        facts,
      },
    })
    mounted.push(wrapper)
    await flushPromises()
    const rowValue = (label: string) => {
      const row = wrapper.findAll('tr').find((tr) => tr.find('th').text() === label)
      return row?.find('td').text() ?? ''
    }
    expect(rowValue('主体')).toBe('前沿实验室')
    expect(rowValue('客体')).toBe('对抗测试条目')
    expect(wrapper.find('.wiki-inspector__roots').text()).toContain('正面根证据 ×1')
    expect(wrapper.find('.wiki-inspector__roots').text()).toContain('反证根证据 ×0')

    await wrapper.setProps({
      selection: { ...incoming, direction: '->' },
    })
    await flushPromises()
    expect(rowValue('主体')).toBe('对抗测试条目')
    expect(rowValue('客体')).toBe('前沿实验室')
    expect(wrapper.find('.wiki-inspector__roots').text()).toContain('反证根证据 ×1')

    await wrapper.setProps({
      selection: {
        kind: 'claim',
        predicate: 'funded',
        args: [
          { kind: 'SELF', value: '' },
          { kind: 'ENTITY', value: 'org:lab' },
        ],
      },
    })
    await flushPromises()
    expect(wrapper.find('.wiki-inspector__roots').text()).toContain('正面根证据 ×1')
    expect(wrapper.find('.wiki-inspector__roots').text()).not.toContain('×2')

    await wrapper.setProps({
      selection: {
        kind: 'rel',
        predicate: 'partners',
        direction: '->',
        targetEntityId: 'org:other',
        targetName: '其他单位',
      },
    })
    await flushPromises()
    expect(wrapper.find('.wiki-inspector__roots').text()).toContain('正面根证据 不可用')
    expect(wrapper.find('.wiki-inspector__roots').text()).toContain('反证根证据 不可用')

    await wrapper.setProps({
      selection: {
        kind: 'rel',
        predicate: 'partners',
        direction: '->',
        targetEntityId: 'org:lab',
        targetName: '前沿实验室',
      },
      facts: [
        ...facts,
        {
          fact_key: 'partners(ent:page, org:lab)',
          predicate: 'partners',
          args: [ENTITY_ID, 'org:lab'],
          status: 'SUPPORTED',
          supporting_root_obs_ids: [],
          refuting_root_obs_ids: [],
          proof_count: 1,
        },
      ],
    })
    await flushPromises()
    expect(wrapper.find('.wiki-inspector__roots').text()).toContain('正面根证据 ×0')
    expect(wrapper.find('.wiki-inspector__roots').text()).toContain('反证根证据 ×0')
  })

  it('QC-006/012 resolves human admin grants from catalog and clears prior state on session change', async () => {
    sessionState.authenticated = true
    sessionState.identityId = 'user:admin'
    sessionState.principalKind = 'user'
    sessionState.generation = 1

    const adminWiki = baseWiki()
    adminWiki.entities[ENTITY_ID] = { name: '管理员词条', visibility: 'INTERNAL', space_path: SPACE_PATH }
    const adminApi = new FakeWikiApi({
      getWiki: () => Promise.resolve(adminWiki),
      getCatalog: () =>
        Promise.resolve({
          catalog: {
            spaces: {
              '/': { user_grants: {} },
              '/org': { user_grants: {} },
              [SPACE_PATH]: { user_grants: { 'user:admin': 4, 'user:reader': 1 } },
            },
            entity_registry: {
              [ENTITY_ID]: {
                entity_id: ENTITY_ID,
                owner_space_path: SPACE_PATH,
                auto_accept_links: true,
              },
            },
          },
        }),
    })
    const admin = await mountWiki(adminApi, undefined, { canGovern: null })
    const toggle = admin.wrapper.find('[data-testid="auto-accept-toggle"]')
    expect((toggle.element as HTMLInputElement).checked).toBe(true)
    expect(toggle.attributes('disabled')).toBeUndefined()

    // Reader without the governance bit cannot govern and is fail-closed.
    const readerName = '读者词条'
    const readerWiki = baseWiki({
      entity_id: ENTITY_ID,
      entities: {
        ...baseWiki().entities,
        [ENTITY_ID]: { name: readerName, visibility: 'PUBLIC', space_path: SPACE_PATH },
      },
    })
    sessionState.identityId = 'user:reader'
    sessionState.generation = 2
    const readerApi = new FakeWikiApi({
      getWiki: () => Promise.resolve(readerWiki),
      getCatalog: () =>
        Promise.resolve({
          catalog: {
            spaces: {
              '/': { user_grants: {} },
              '/org': { user_grants: {} },
              [SPACE_PATH]: { user_grants: { 'user:reader': 1 } },
            },
            entity_registry: {
              [ENTITY_ID]: {
                entity_id: ENTITY_ID,
                owner_space_path: SPACE_PATH,
                auto_accept_links: true,
              },
            },
          },
        }),
    })
    const reader = await mountWiki(readerApi, undefined, { canGovern: null })
    expect(
      (reader.wrapper.find('[data-testid="auto-accept-toggle"]').element as HTMLInputElement)
        .checked,
    ).toBe(true)
    expect(reader.wrapper.find('[data-testid="auto-accept-toggle"]').attributes('disabled')).toBeDefined()
    await reader.wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    expect(reader.wrapper.find('[data-testid="revoke-link-open"]').exists()).toBe(false)
    expect(admin.wrapper.text()).not.toContain(FORBIDDEN_UI_TOKENS[0])

    // Identity replacement while a fresh load is pending clears old content immediately.
    let replaceCalls = 0
    const replacePending = deferred<WikiReadResp>()
    const replaceApi = new FakeWikiApi({
      getWiki: () => {
        replaceCalls += 1
        if (replaceCalls === 1) {
          return Promise.resolve(adminWiki)
        }
        return replacePending.promise
      },
    })
    const current = await mountWiki(replaceApi, undefined, { canGovern: null })
    expect(current.wrapper.find('.wiki-header__title').text()).toBe('管理员词条')
    expect(current.wrapper.find('.wiki-prose').exists()).toBe(true)
    sessionState.identityId = 'user:next'
    sessionState.generation = 3
    await flushPromises()
    expect(current.wrapper.find('.wiki-header__title').exists()).toBe(false)
    expect(current.wrapper.find('[data-testid="wiki-loading"]').exists()).toBe(true)
    expect(current.wrapper.text()).not.toContain('管理员词条')
    replacePending.resolve(
      baseWiki({
        entities: {
          [ENTITY_ID]: { name: '新身份词条', visibility: 'PUBLIC', space_path: SPACE_PATH },
        },
      }),
    )
    await flushPromises()
    expect(current.wrapper.find('.wiki-header__title').text()).toBe('新身份词条')

    // Sign-out clears prior content and never shows it while unauthorized load rejects.
    let signOutCalls = 0
    const signOutPending = deferred<WikiReadResp>()
    const signOutApi = new FakeWikiApi({
      getWiki: () => {
        signOutCalls += 1
        if (signOutCalls === 1) {
          return Promise.resolve(
            baseWiki({
              entities: {
                [ENTITY_ID]: { name: '旧身份词条', visibility: 'PUBLIC', space_path: SPACE_PATH },
              },
            }),
          )
        }
        return signOutPending.promise
      },
    })
    sessionState.authenticated = true
    sessionState.identityId = 'user:reader'
    sessionState.principalKind = 'user'
    sessionState.generation = 4
    const signedIn = await mountWiki(signOutApi, undefined, { canGovern: null })
    expect(signedIn.wrapper.find('.wiki-header__title').text()).toBe('旧身份词条')
    sessionState.authenticated = false
    sessionState.identityId = ''
    sessionState.principalKind = ''
    sessionState.generation = 5
    await flushPromises()
    expect(signedIn.wrapper.find('.wiki-header__title').exists()).toBe(false)
    expect(signedIn.wrapper.text()).not.toContain('旧身份词条')
    signOutPending.reject(new ApiError(401, 'UNAUTHENTICATED', 'session required'))
    await flushPromises()
    expect(signedIn.wrapper.text()).not.toContain('旧身份词条')
  })

  it('QC-013 shows pending inbox items and never claims none when inbox fails', async () => {
    const pendingApi = new FakeWikiApi({
      getInbox: () =>
        Promise.resolve({
          items: [
            {
              kind: 'WIKI_PROPOSAL',
              space_path: SPACE_PATH,
              entity_id: ENTITY_ID,
              summary: '补充引用',
              proposal_id: 'prop-1',
            },
          ],
        }),
    })
    const withPending = await mountWiki(pendingApi)
    const warning = withPending.wrapper.find('[data-testid="flagged-revs"]')
    expect(warning.exists()).toBe(true)
    expect(warning.text()).toContain('当前词条有 1 项待审修改或外部连入申请')
    await withPending.wrapper.find('[data-testid="flagged-review-link"]').trigger('click')
    expect(withPending.wrapper.find('[data-testid="tab-pending"]').classes()).toContain('is-active')

    const failingApi = new FakeWikiApi({
      getInbox: () => Promise.reject(new ApiError(500, 'INTERNAL', 'boom')),
    })
    const withError = await mountWiki(failingApi)
    const failure = withError.wrapper.find('[data-testid="flagged-revs"]')
    expect(failure.exists()).toBe(true)
    expect(failure.text()).toContain('待审项加载失败')
    expect(failure.text()).not.toContain('暂无')
    expect(withError.wrapper.find('[data-testid="tab-pending"]').text()).toContain('不可用')
  })

  it('QC-014 gates live mutations and clearly labels latest prose in historical mode', async () => {
    const api = new FakeWikiApi({
      querySpace: (req) => {
        if (req.kind === 'EVAL_SNAPSHOT') {
          return Promise.resolve({
            snapshot: {
              as_of_seq: (req.eval_opts as { AsOfSeq?: number } | undefined)?.AsOfSeq ?? 0,
              facts: {},
              ordered_facts: [],
            },
          })
        }
        return Promise.resolve({})
      },
      evalScope: () => Promise.resolve(completeEval()),
    })
    const { wrapper } = await mountWiki(api)
    const toggle = wrapper.find('[data-testid="auto-accept-toggle"]')
    expect(toggle.attributes('disabled')).toBeUndefined()
    await wrapper.find('[data-testid="as-of-seq"]').setValue('4')
    await wrapper.find('.wiki-toc__asof-form').trigger('submit')
    await flushPromises()

    expect(toggle.attributes('disabled')).toBeDefined()
    expect(wrapper.find('[data-testid="historical-prose-context"]').text()).toContain(
      '当前上下文：以下正文为最新版本内容，不代表所选历史序号 #4 的历史正文',
    )
    expect(wrapper.find('[data-testid="eval-run"]').attributes('disabled')).toBeDefined()
    await wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="revoke-link-open"]').exists()).toBe(false)
    // Direct DOM manipulation of the disabled switch cannot trigger a mutation.
    ;(toggle.element as HTMLInputElement).checked = true
    await toggle.trigger('change')
    await flushPromises()
    expect(api.calls.updateEntitySettings).toHaveLength(0)
    expect(api.calls.evalScope).toHaveLength(0)
  })

  it('QC-015 resolves media category from blob metadata when absent and ignores stale metadata', async () => {
    const first = deferred<BlobMeta>()
    const second = deferred<BlobMeta>()
    const api = new FakeWikiApi({
      getBlobMeta: (blobId) => (blobId === 'blob-a' ? first.promise : second.promise),
    })
    const meta = (blobId: string, category: string): BlobMeta => ({
      blob_id: blobId,
      space_path: SPACE_PATH,
      visibility: 'INTERNAL',
      filename: `${blobId}.bin`,
      content_type: category === 'AUDIO' ? 'audio/mpeg' : 'video/mp4',
      media_category: category,
      size_bytes: 1024,
      created_at: '2026-01-01T00:00:00Z',
    })
    const wrapper = mount(MediaEvidencePlayer, {
      props: {
        observation: { title: '无类别音频', blob_id: 'blob-a', timestamps: [] },
        observationId: 'o-a',
        api,
      },
    })
    mounted.push(wrapper)
    await flushPromises()
    expect(wrapper.find('audio').exists()).toBe(false)

    await wrapper.setProps({
      observation: { title: '无类别视频', blob_id: 'blob-b', timestamps: [] },
      observationId: 'o-b',
    })
    first.resolve(meta('blob-a', 'AUDIO'))
    await flushPromises()
    expect(wrapper.find('audio').exists()).toBe(false)
    expect(wrapper.find('video').exists()).toBe(false)

    second.resolve(meta('blob-b', 'VIDEO'))
    await flushPromises()
    const video = wrapper.find('video')
    expect(video.exists()).toBe(true)
    expect(video.attributes('src')).toBe('/api/v1/blobs/blob-b')
    expect(video.attributes('controls')).toBeDefined()
    expect(video.attributes('preload')).toBe('metadata')
  })

  it('QC-004 revalidates a completed adapter task after max_facts_read exhaustion with a sufficient replay budget', async () => {
    const api = new FakeWikiApi({
      evalScope: () => Promise.resolve(evalWithStatus('DELEGATED_TO_NIB')),
      revalidate: () => Promise.resolve({ verdict: 'VALID', valid: true }),
    })
    const { wrapper } = await mountWiki(api, undefined, {
      delegationCompletions: { 'task-99': delegatedCompletion() },
    })
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-delegated"]').exists()).toBe(true)
    expect(api.calls.evalScope[0].budget?.max_facts_read).toBe(2000)

    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 20, { target_id: 'task-99' }))
    await flushPromises()
    await flushPromises()
    expect(api.calls.revalidate).toHaveLength(1)
    const { current, asyncResult } = api.calls.revalidate[0]
    expect(current).toEqual({
      ...api.calls.evalScope[0],
      budget: { ...api.calls.evalScope[0].budget, max_facts_read: 5000 },
    })
    expect(current.budget?.max_facts_read).toBe(5000)
    expect(asyncResult.prior_manifest?.coverage_status).toBe('INCOMPLETE_BUDGET_EXCEEDED')
    expect(asyncResult.prior_manifest?.complete).toBe(false)
    expect(asyncResult.prior_manifest?.truncated_by).toBe('max_facts_read')
    expect(asyncResult.prior_manifest?.budget?.max_facts_read).toBe(2000)
    expect(asyncResult.replay_manifest?.coverage_status).toBe('COMPLETE')
    expect(asyncResult.replay_manifest?.complete).toBe(true)
    expect(asyncResult.replay_manifest?.budget?.max_facts_read).toBe(5000)
    expect(asyncResult.snapshot?.as_of_seq).toBe(6)
    const serialized = JSON.parse(JSON.stringify(api.calls.revalidate[0]))
    expect(serialized.current.budget.max_facts_read).toBe(5000)
    expect(serialized.current.complete).toBeUndefined()
    expect(serialized.asyncResult.prior_manifest.coverage_status).toBe(
      'INCOMPLETE_BUDGET_EXCEEDED',
    )
    expect(serialized.asyncResult.prior_manifest.truncated_by).toBe('max_facts_read')
    expect(serialized.asyncResult.replay_manifest.coverage_status).toBe('COMPLETE')
    expect(serialized.asyncResult.replay_manifest.complete).toBe(true)
    expect(serialized.asyncResult.snapshot.as_of_seq).toBe(6)
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="eval-revalidation"]').text()).toContain(
      '后台深度推演已完成，结果校验通过',
    )
  })

  it('QC-005 retires a prior delegation when a new eval starts and ignores late completions', async () => {
    const runB = deferred<EvalResponse>()
    let evalCalls = 0
    const api = new FakeWikiApi({
      evalScope: () => {
        evalCalls += 1
        if (evalCalls === 1) {
          return Promise.resolve(evalWithStatus('DELEGATED_TO_NIB'))
        }
        if (evalCalls === 2) {
          return runB.promise
        }
        return Promise.resolve(completeEval())
      },
      revalidate: () => Promise.resolve({ verdict: 'VALID', valid: true }),
    })
    const { wrapper } = await mountWiki(api, undefined, {
      delegationCompletions: { 'task-99': delegatedCompletion() },
    })
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-delegated"]').exists()).toBe(true)

    // Run B starts while its response is still pending; run A's delegation is retired immediately.
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(api.calls.evalScope).toHaveLength(2)
    expect(wrapper.find('[data-testid="eval-delegated"]').exists()).toBe(false)

    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 21, { target_id: 'task-99' }))
    await flushPromises()
    await flushPromises()
    expect(api.calls.revalidate).toHaveLength(0)

    runB.resolve(completeEval())
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="eval-delegated"]').exists()).toBe(false)

    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 22, { target_id: 'task-99' }))
    await flushPromises()
    expect(api.calls.revalidate).toHaveLength(0)
  })

  it('QC-005 ignores a late eval response from an entity that was navigated away from', async () => {
    const runA = deferred<EvalResponse>()
    let evalCalls = 0
    const api = new FakeWikiApi({
      getWiki: (entityId) =>
        Promise.resolve(
          baseWiki({
            entity_id: entityId,
            entities: {
              ...baseWiki().entities,
              [entityId]: { name: `词条 ${entityId}`, visibility: 'INTERNAL', space_path: SPACE_PATH },
            },
          }),
        ),
      evalScope: () => {
        evalCalls += 1
        if (evalCalls === 1) {
          return runA.promise
        }
        return Promise.resolve(completeEval())
      },
      revalidate: () => Promise.resolve({ verdict: 'VALID', valid: true }),
    })
    const { wrapper, router } = await mountWiki(api, '/wiki/ent:first')
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()

    await router.push('/wiki/ent:second')
    await flushPromises()
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(true)

    runA.resolve(evalWithStatus('DELEGATED_TO_NIB'))
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-delegated"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(true)

    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 23, { target_id: 'task-99' }))
    await flushPromises()
    expect(api.calls.revalidate).toHaveLength(0)
  })

  it('QC-005 fences a permission-denied reload notice to that exact reload and entity', async () => {
    const reloadWiki = deferred<WikiReadResp>()
    let wikiCalls = 0
    const api = new FakeWikiApi({
      getWiki: (entityId) => {
        wikiCalls += 1
        if (wikiCalls === 1) {
          return Promise.resolve(baseWiki())
        }
        if (wikiCalls === 2) {
          return reloadWiki.promise
        }
        return Promise.resolve(
          baseWiki({
            entity_id: entityId,
            entities: {
              'ent:second': { name: '第二词条', visibility: 'INTERNAL', space_path: SPACE_PATH },
            },
          }),
        )
      },
      evalScope: () => Promise.resolve(evalWithStatus('DELEGATED_TO_NIB')),
      revalidate: () => Promise.resolve({ verdict: 'PERMISSION_DENIED', valid: false }),
    })
    const { wrapper, router } = await mountWiki(api, undefined, {
      delegationCompletions: { 'task-99': delegatedCompletion() },
    })
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    applyStreamFrame(streamFrame('erya.eval.delegation_completed', 24, { target_id: 'task-99' }))
    await flushPromises()
    await flushPromises()
    expect(api.calls.revalidate).toHaveLength(1)
    expect(api.calls.getWiki).toHaveLength(2)

    await router.push('/wiki/ent:second')
    await flushPromises()
    expect(wrapper.find('.wiki-header__title').text()).toBe('第二词条')

    reloadWiki.resolve(baseWiki())
    await flushPromises()
    expect(wrapper.find('.wiki-header__title').text()).toBe('第二词条')
    expect(wrapper.text()).not.toContain('权限已变更')
  })

  it('QC-007 matches server headings by text and suppresses unverified anchors across parser disagreement', async () => {
    const markdown = '标题\n-\n\n## 下一步'
    const serverHeadings = [{ level: 2, id: 'h2-1', text: '下一步' }]
    const verified = resolveVerifiedTocHeadings(markdown, serverHeadings)
    expect(verified).toEqual([{ level: 2, id: 'h2-1', text: '下一步' }])

    const host = mount(
      defineComponent({
        name: 'DisagreementHeadingHost',
        setup() {
          return () => renderWikiMarkdown(markdown, { headings: serverHeadings })
        },
      }),
    )
    mounted.push(host)
    const headings = host.findAll('h2')
    expect(headings).toHaveLength(2)
    const ids = headings.map((node) => node.attributes('id'))
    expect(new Set(ids).size).toBe(ids.length)
    expect(ids).toContain('h2-1')
    const real = headings.find((node) => node.attributes('id') === 'h2-1')
    const local = headings.find((node) => node.attributes('id') !== 'h2-1')
    expect(real?.text()).toBe('下一步')
    expect(local?.text()).toBe('标题')
    expect(local?.attributes('id')).toMatch(/^wiki-local-/)
    expect(local?.attributes('data-heading-mismatch')).toBe('true')
    expect(real?.attributes('data-heading-mismatch')).toBeUndefined()

    const pane = mount(WikiReadPane, {
      props: {
        markdown,
        hydration: baseWiki(),
        currentEntityId: ENTITY_ID,
        version: 3,
        historical: false,
        asOfSeq: null,
        headings: serverHeadings,
        evalResult: null,
        evalBusy: false,
      },
      attachTo: document.body,
    })
    mounted.push(pane)
    await flushPromises()
    const domHeadings = pane.findAll('.wiki-prose h2[id]')
    expect(domHeadings).toHaveLength(2)
    const domReal = domHeadings.find((node) => node.attributes('id') === 'h2-1')
    const domLocal = domHeadings.find((node) => node.attributes('id') !== 'h2-1')
    expect(domReal?.text()).toBe('下一步')
    expect(domLocal).toBeDefined()
    Object.defineProperty(domLocal!.element, 'offsetTop', { configurable: true, value: 0 })
    Object.defineProperty(domReal!.element, 'offsetTop', { configurable: true, value: 220 })
    const root = pane.element as HTMLElement
    root.scrollTop = 10
    await root.dispatchEvent(new Event('scroll'))
    await flushPromises()
    let events = pane.emitted('heading-active') ?? []
    expect(events[events.length - 1]).toEqual(['h2-1'])
    root.scrollTop = 260
    await root.dispatchEvent(new Event('scroll'))
    await flushPromises()
    events = pane.emitted('heading-active') ?? []
    expect(events[events.length - 1]).toEqual(['h2-1'])
    expect(events.every(([id]) => id === 'h2-1')).toBe(true)
    const vm = pane.vm as unknown as { scrollToHeading: (id: string) => boolean }
    expect(vm.scrollToHeading(domLocal!.attributes('id')!)).toBe(false)
    expect(vm.scrollToHeading('h2-1')).toBe(true)
  })

  it('QC-007 normalizes corpus-style redacted and primitive headings and keeps H3 scroll-spy on the enclosing H2', async () => {
    const redacted =
      '````\n## 假标题\n```\n## 仍在代码中\n````\n## 关于 [[opaque:anon-1|[无权查看]]]\n## Next'
    const redactedHeadings = [
      { level: 2, id: 'h2-1', text: '关于 [无权查看]' },
      { level: 2, id: 'h2-2', text: 'Next' },
    ]
    expect(resolveVerifiedTocHeadings(redacted, redactedHeadings)).toEqual(redactedHeadings)

    const visible =
      '## [[entity:org:b|Group]] [[rel:partners->org:b@obs:o-public|works with]] [[claim:partners(self, org:b)|Agreement]] [[obs:o-public|Source]]'
    const visibleHeadings = [{ level: 2, id: 'h2-1', text: 'Group works with Agreement Source' }]
    expect(resolveVerifiedTocHeadings(visible, visibleHeadings)).toEqual(visibleHeadings)

    const markdown = '## 概述\n\n### 子节\n\n## 证据'
    const serverHeadings = [
      { level: 2, id: 'h2-1', text: '概述' },
      { level: 3, id: 'h3-1', text: '子节' },
      { level: 2, id: 'h2-2', text: '证据' },
    ]
    expect(resolveVerifiedTocHeadings(markdown, serverHeadings)).toEqual(serverHeadings)

    const pane = mount(WikiReadPane, {
      props: {
        markdown,
        hydration: baseWiki(),
        currentEntityId: ENTITY_ID,
        version: 3,
        historical: false,
        asOfSeq: null,
        headings: serverHeadings,
        evalResult: null,
        evalBusy: false,
      },
      attachTo: document.body,
    })
    mounted.push(pane)
    await flushPromises()
    const domH2 = pane.findAll('.wiki-prose h2[id]')
    const domH3 = pane.findAll('.wiki-prose h3[id]')
    expect(domH2.map((node) => node.attributes('id'))).toEqual(['h2-1', 'h2-2'])
    expect(domH3.map((node) => node.attributes('id'))).toEqual(['h3-1'])
    Object.defineProperty(domH2[0].element, 'offsetTop', { configurable: true, value: 0 })
    Object.defineProperty(domH3[0].element, 'offsetTop', { configurable: true, value: 100 })
    Object.defineProperty(domH2[1].element, 'offsetTop', { configurable: true, value: 300 })
    const root = pane.element as HTMLElement
    root.scrollTop = 140
    await root.dispatchEvent(new Event('scroll'))
    await flushPromises()
    let events = pane.emitted('heading-active') ?? []
    expect(events[events.length - 1]).toEqual(['h2-1'])
    root.scrollTop = 320
    await root.dispatchEvent(new Event('scroll'))
    await flushPromises()
    events = pane.emitted('heading-active') ?? []
    expect(events[events.length - 1]).toEqual(['h2-2'])
  })

  it('QC-007 preserves heading line mapping after a multiline Wiki reference', async () => {
    const markdown = 'Intro [[entity:org:b|Partner\norganization]].\n\n## Overview\n## Sources'
    const serverHeadings = [
      { level: 2, id: 'h2-1', text: 'Overview' },
      { level: 2, id: 'h2-2', text: 'Sources' },
    ]
    expect(resolveVerifiedTocHeadings(markdown, serverHeadings)).toEqual(serverHeadings)

    const host = mount(
      defineComponent({
        name: 'MultilineReferenceHeadingHost',
        setup() {
          return () => renderWikiMarkdown(markdown, { headings: serverHeadings })
        },
      }),
    )
    mounted.push(host)
    const rendered = host.findAll('h2')
    expect(rendered.map((node) => node.attributes('id'))).toEqual(['h2-1', 'h2-2'])
    expect(rendered.map((node) => node.text())).toEqual(['Overview', 'Sources'])

    const pane = mount(WikiReadPane, {
      props: {
        markdown,
        hydration: baseWiki(),
        currentEntityId: ENTITY_ID,
        version: 3,
        historical: false,
        asOfSeq: null,
        headings: serverHeadings,
        evalResult: null,
        evalBusy: false,
      },
      attachTo: document.body,
    })
    mounted.push(pane)
    await flushPromises()
    const domHeadings = pane.findAll('.wiki-prose h2[id]')
    expect(domHeadings.map((node) => node.attributes('id'))).toEqual(['h2-1', 'h2-2'])
    expect(domHeadings.map((node) => node.text())).toEqual(['Overview', 'Sources'])
    const vm = pane.vm as unknown as { scrollToHeading: (id: string) => boolean }
    expect(vm.scrollToHeading('h2-1')).toBe(true)
    expect(vm.scrollToHeading('h2-2')).toBe(true)
    const events = pane.emitted('heading-active') ?? []
    expect(events[events.length - 1]).toEqual(['h2-2'])
  })

  it('QC-009 derives claim conclusion from the exact evaluated fact and hides live hydration in history', async () => {
    const refutedFact: GroundedFact = {
      fact_key: 'partners(ent:page, org:lab)',
      predicate: 'partners',
      args: [ENTITY_ID, 'org:lab'],
      status: 'REFUTED',
      supporting_root_obs_ids: [],
      refuting_root_obs_ids: ['o-video'],
      proof_count: 1,
    }
    const claimSelection: WikiSelection = {
      kind: 'claim',
      predicate: 'partners',
      claimId: 'clm-1',
      args: [
        { kind: 'SELF', value: '' },
        { kind: 'ENTITY', value: 'org:lab' },
      ],
      observationId: 'o-doc',
    }
    const wrapper = mount(WikiInspectorPane, {
      props: {
        selection: claimSelection,
        hydration: baseWiki(),
        currentEntityId: ENTITY_ID,
        canGovern: true,
        facts: [refutedFact],
      },
    })
    mounted.push(wrapper)
    await flushPromises()
    expect(wrapper.find('[data-testid="inspector-conclusion"]').text()).toContain('当前结论：已证伪')
    expect(wrapper.find('[data-testid="inspector-conclusion"]').text()).not.toContain('已证实')
    expect(wrapper.find('.wiki-inspector__roots').text()).toContain('正面根证据 ×0')
    expect(wrapper.find('.wiki-inspector__roots').text()).toContain('反证根证据 ×1')
    expect(wrapper.find('[data-testid="inspector-authored-claim"]').text()).toContain(
      '最新声明记录：已证实',
    )

    await wrapper.setProps({
      facts: [
        {
          ...refutedFact,
          status: 'CONTESTED',
          supporting_root_obs_ids: ['o-audio'],
          refuting_root_obs_ids: ['o-video'],
        },
      ],
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="inspector-conclusion"]').text()).toContain('当前结论：存在争议')
    expect(wrapper.find('[data-testid="inspector-authored-claim"]').text()).toContain(
      '最新声明记录：已证实',
    )

    await wrapper.setProps({ historical: true, facts: [refutedFact] })
    await flushPromises()
    expect(wrapper.find('[data-testid="inspector-conclusion"]').text()).toContain('当前结论：已证伪')
    expect(wrapper.find('[data-testid="inspector-authored-claim"]').exists()).toBe(false)

    await wrapper.setProps({ historical: true, facts: [] })
    await flushPromises()
    expect(wrapper.find('[data-testid="inspector-conclusion"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="inspector-authored-claim"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('已证实')
  })

  it('QC-011 keeps REVISION_DIFF authoritative and labels current-ontology context separately', async () => {
    const revisions = [
      makeRevision({ rev_id: 11, committed_at_seq: 11 }),
      makeRevision({ rev_id: 12, committed_at_seq: 12 }),
    ]
    const api = new FakeWikiApi({
      querySpace: (req) => {
        if (req.kind === 'REVISIONS') {
          const offset = req.offset ?? 0
          const limit = req.limit ?? 10
          const slice = revisions.slice(offset, offset + limit)
          return Promise.resolve({
            revisions: slice,
            total: revisions.length,
            has_more: offset + slice.length < revisions.length,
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
          const facts: GroundedFact[] = [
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
              fact_key: 'eligible(ent:page)',
              predicate: 'eligible',
              args: [ENTITY_ID],
              status: 'SUPPORTED',
              supporting_root_obs_ids: ['o-rule'],
              refuting_root_obs_ids: [],
              proof_count: 1,
            },
          ]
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
    const { wrapper } = await mountWiki(api)
    await wrapper.find('[data-testid="tab-history"]').trigger('click')
    await flushPromises()
    await wrapper.find('input[data-rev-id="11"]').setValue(true)
    await wrapper.find('input[data-rev-id="12"]').setValue(true)
    await flushPromises()
    await wrapper.find('[data-testid="compare-revisions"]').trigger('click')
    await flushPromises()

    let rows = wrapper.findAll('.wiki-diff__row')
    expect(rows).toHaveLength(2)
    const partners = rows.find((row) => row.text().includes('partners(ent:page, org:lab)'))!
    expect(partners.classes()).not.toContain('is-context')
    expect(partners.find('.wiki-diff__before').text()).toContain('已证实')
    expect(partners.find('.wiki-diff__after').text()).toContain('已证伪')
    expect(partners.find('.wiki-diff__after').text()).toContain('新增根证据：o-video')
    expect(
      partners.find('.wiki-diff__after .wiki-diff__status').attributes('data-status'),
    ).toBe('REFUTED')
    const eligible = rows.find((row) => row.text().includes('eligible(ent:page)'))!
    expect(eligible.classes()).toContain('is-context')
    expect(eligible.text()).toContain('当前本体上下文')
    expect(eligible.text()).not.toContain('未变更')
    expect(eligible.find('.wiki-diff__before').text()).toContain('当前快照（前）')
    expect(eligible.find('.wiki-diff__after').text()).toContain('当前快照（后）')
    expect(eligible.find('.wiki-diff__before').text()).toContain('当前本体根证据：o-rule')
    expect(eligible.find('.wiki-diff__after').text()).toContain('当前本体根证据：o-rule')
    expect(wrapper.find('[data-testid="diff-current-ontology-note"]').exists()).toBe(true)

    await wrapper.find('[data-testid="diff-changes-only"]').trigger('click')
    await flushPromises()
    rows = wrapper.findAll('.wiki-diff__row')
    expect(rows).toHaveLength(1)
    expect(rows[0].text()).toContain('partners(ent:page, org:lab)')
    expect(rows[0].text()).not.toContain('当前本体上下文')
    expect(wrapper.find('[data-testid="diff-current-ontology-note"]').exists()).toBe(false)
  })

  it('QC-012 resolves inherited governance, vault fences, and peer-link endpoint authorization', async () => {
    sessionState.authenticated = true
    sessionState.identityId = 'user:admin'
    sessionState.principalKind = 'user'
    sessionState.generation = 20

    const wiki = baseWiki()
    wiki.entities[ENTITY_ID] = {
      name: '管理员词条',
      visibility: 'INTERNAL',
      space_path: SPACE_PATH,
    }
    const catalogFor = (overrides: Record<string, unknown> = {}) => ({
      catalog: {
        spaces: {
          '/': { user_grants: { 'user:admin': 4 } },
          '/org': { user_grants: {} },
          [SPACE_PATH]: { user_grants: { 'user:reader': 1 } },
          '/org/partner': { user_grants: { 'user:reader': 4 } },
        },
        entity_registry: {
          [ENTITY_ID]: {
            entity_id: ENTITY_ID,
            owner_space_path: SPACE_PATH,
            auto_accept_links: true,
          },
        },
        peer_links: {
          'lnk-1': {
            source_space_path: SPACE_PATH,
            target_space_path: '/org/partner',
          },
        },
        ...overrides,
      },
    })

    const inherited = await mountWiki(
      new FakeWikiApi({
        getWiki: () => Promise.resolve(wiki),
        getCatalog: () => Promise.resolve(catalogFor()),
      }),
      undefined,
      { canGovern: null },
    )
    const inheritedToggle = inherited.wrapper.find('[data-testid="auto-accept-toggle"]')
    expect((inheritedToggle.element as HTMLInputElement).checked).toBe(true)
    expect(inheritedToggle.attributes('disabled')).toBeUndefined()

    const serverShapedCatalog = {
      catalog: {
        ...catalogFor().catalog,
        spaces: {
          '/org': { user_grants: { 'user:admin': 4 } },
          [SPACE_PATH]: { user_grants: {} },
          '/org/partner': { user_grants: {} },
        },
      },
    }
    const serverShaped = await mountWiki(
      new FakeWikiApi({
        getWiki: () => Promise.resolve(wiki),
        getCatalog: () => Promise.resolve(serverShapedCatalog),
      }),
      undefined,
      { canGovern: null },
    )
    const serverShapedToggle = serverShaped.wrapper.find('[data-testid="auto-accept-toggle"]')
    expect((serverShapedToggle.element as HTMLInputElement).checked).toBe(true)
    expect(serverShapedToggle.attributes('disabled')).toBeUndefined()
    await serverShaped.wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    expect(serverShaped.wrapper.find('[data-testid="revoke-link-open"]').exists()).toBe(true)

    const fencedCatalog = {
      catalog: {
        ...catalogFor().catalog,
        spaces: {
          '/': { user_grants: { 'user:admin': 4 } },
          '/org': { user_grants: {} },
          [SPACE_PATH]: { vault_fence: true, user_grants: { 'user:reader': 1 } },
          '/org/partner': { vault_fence: true, user_grants: {} },
        },
      },
    }
    const fenced = await mountWiki(
      new FakeWikiApi({
        getWiki: () => Promise.resolve(wiki),
        getCatalog: () => Promise.resolve(fencedCatalog),
      }),
      undefined,
      { canGovern: null },
    )
    expect(
      fenced.wrapper.find('[data-testid="auto-accept-toggle"]').attributes('disabled'),
    ).toBeDefined()
    await fenced.wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    expect(fenced.wrapper.find('[data-testid="revoke-link-open"]').exists()).toBe(false)

    sessionState.identityId = 'user:reader'
    sessionState.generation = 21
    const peerGoverned = await mountWiki(
      new FakeWikiApi({
        getWiki: () => Promise.resolve(wiki),
        getCatalog: () => Promise.resolve(catalogFor()),
      }),
      undefined,
      { canGovern: null },
    )
    expect(
      peerGoverned.wrapper.find('[data-testid="auto-accept-toggle"]').attributes('disabled'),
    ).toBeDefined()
    await peerGoverned.wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    expect(peerGoverned.wrapper.find('[data-testid="revoke-link-open"]').exists()).toBe(true)

    sessionState.identityId = 'user:admin'
    sessionState.generation = 22
    const missingEndpoint = await mountWiki(
      new FakeWikiApi({
        getWiki: () => Promise.resolve(wiki),
        getCatalog: () =>
          Promise.resolve(
            catalogFor({
              peer_links: {
                'lnk-1': { source_space_path: SPACE_PATH },
              },
            }),
          ),
      }),
      undefined,
      { canGovern: null },
    )
    await missingEndpoint.wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    expect(missingEndpoint.wrapper.find('[data-testid="revoke-link-open"]').exists()).toBe(false)
  })

  it('QC-016 applies a deferred successful revoke to live caches across a mode switch while preserving history', async () => {
    const revoke = deferred<void>()
    const api = new FakeWikiApi({
      querySpace: (req) => {
        if (req.kind === 'EVAL_SNAPSHOT') {
          return Promise.resolve({
            snapshot: {
              as_of_seq: Number(req.eval_opts?.AsOfSeq ?? 0),
              facts: {},
              ordered_facts: [],
            },
          })
        }
        return Promise.resolve({})
      },
      revokeLink: () => revoke.promise,
    })
    const { wrapper } = await mountWiki(api)
    await wrapper.find('[data-testid="eval-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(true)

    await wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    await wrapper.find('[data-testid="revoke-link-open"]').trigger('click')
    await wrapper.find('[data-testid="revoke-reason"]').setValue('双方已终止合作')
    await wrapper.find('.wiki-inspector__revoke-form').trigger('submit')
    await flushPromises()
    expect(api.calls.revokeLink).toEqual([{ linkId: 'lnk-1', reason: '双方已终止合作' }])

    await wrapper.find('[data-testid="as-of-seq"]').setValue('4')
    await wrapper.find('.wiki-toc__asof-form').trigger('submit')
    await flushPromises()
    expect(wrapper.find('[data-testid="as-of-snapshot"]').exists()).toBe(true)

    revoke.resolve()
    await flushPromises()
    expect(wrapper.find('[data-testid="as-of-snapshot"]').exists()).toBe(true)

    await wrapper.find('[data-testid="back-to-latest"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="eval-complete"]').exists()).toBe(false)
    await wrapper.find('.wiki-capsule--rel').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="inspector-relations"]').text()).toContain('关联状态：已断开')
    expect(wrapper.find('[data-testid="revoke-link-open"]').exists()).toBe(false)
  })

  it('QC-023 labels a capped inbox page as a lower bound instead of an exact count', async () => {
    const items = Array.from({ length: 50 }, (_, index) => ({
      kind: 'WIKI_PROPOSAL' as const,
      space_path: SPACE_PATH,
      entity_id: ENTITY_ID,
      summary: `待审 ${index + 1}`,
      proposal_id: `prop-${index + 1}`,
    }))
    const api = new FakeWikiApi({ getInbox: () => Promise.resolve({ items }) })
    const { wrapper } = await mountWiki(api)
    expect(api.calls.getInbox[0]?.limit).toBe(50)
    expect(wrapper.find('[data-testid="tab-pending"]').text()).toBe('待审核 (50+)')
    expect(wrapper.text()).toContain('至少 50 项')
    await wrapper.find('[data-testid="tab-pending"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('至少 50 项待审内容')
  })
})
