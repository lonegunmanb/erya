import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import App from '../../App.vue'
import { clearBrowserSession, establishBrowserSession, resetSessionState } from '../../api/session'
import type { OverlayMeta } from '../../api/overlay'
import type { CatalogResp } from '../../api/wiki'
import { createEryaRouter } from '../../router'
import { setSharedCatalog } from '../../stores/catalog'
import { clearActiveOverlay, overlayState, resetOverlayState, setActiveOverlay, setOverlayWorking } from '../../stores/overlay'
import { resetWorkspaceState, setSelectedSpacePath } from '../../stores/workspace'
import CreateObjectModal from '../common/CreateObjectModal.vue'
import DirectoryNavSidebar from '../common/DirectoryNavSidebar.vue'

const space = '/markets/us-sec'
const otherSpace = '/legal/contracts'
const draftId = 'draft-server-42'
const newId = 'obj:01arz3ndektsv4rrffq69g5fav'
const addedId = 'obj:01arz3ndektsv4rrffq69g5faa'
const modifiedId = 'obj:01arz3ndektsv4rrffq69g5fab'
const removedId = 'obj:01arz3ndektsv4rrffq69g5fac'
const unchangedId = 'obj:01arz3ndektsv4rrffq69g5fad'
const name = 'SEC "10-K/A" 异常申报'
const createInOverlayLabel = '+ 在描图中新建词条'
const truncateLabel = '已展示前 500 / 763 项变更'
const overlay: OverlayMeta = {
  overlay_id: 'ov_8f2a1c001234',
  space_path: space,
  title: 'SEC 2025Q1 批量导入',
  current_rev: 3,
  status: 'DRAFT',
  working_item_count: 3,
}
const otherOverlay: OverlayMeta = { ...overlay, overlay_id: 'ov_8f2a1c009876' }
const overlayUrl = `/api/v1/overlays/${overlay.overlay_id}`
const workingUrl = `${overlayUrl}/working`
const spaces = { [otherSpace]: { path: otherSpace }, [space]: { path: space } }
const entityRegistry = Object.fromEntries([
  [modifiedId, 'NeuroOne Medical'],
  [removedId, '旧关联方 Alpha'],
  [unchangedId, 'BlackRock (底图)'],
].map(([id, label]) => [id, {
  entity_id: id, owner_space_path: space, object_kind: 'entity', name: label, visibility: 'PUBLIC',
}]))
const catalog: CatalogResp = { workspace_id: 'ws_01', catalog: { spaces, entity_registry: entityRegistry } }
const diff = {
  nodes: [
    { entity_id: addedId, status: 'ADDED' },
    { entity_id: modifiedId, status: 'MODIFIED' },
    { entity_id: removedId, status: 'REMOVED' },
  ],
  edges: [],
  truncated: true,
  total_changed_entities: 763,
}

interface WireRequest {
  method: string
  path: string
  query: Record<string, string>
  body: unknown
}

interface OverlayWorkingBody {
  ops?: Array<{
    item?: {
      kind?: string
      entity_reg?: {
        object_kind?: string
        visibility?: string
        auto_accept_links?: boolean
        [key: string]: unknown
      }
      wiki_doc?: {
        content_markdown?: string
        [key: string]: unknown
      }
    }
  }>
}

interface Deferred<T> {
  promise: Promise<T>
  resolve: (value: T) => void
  reject: (reason?: unknown) => void
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function serveApi({
  workingError,
}: {
  workingError?: { status: number; code: string; message: string }
} = {}) {
  const calls: WireRequest[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://localhost')
    const method = init?.method ?? 'GET'
    const path = url.pathname
    calls.push({
      method,
      path,
      query: Object.fromEntries(url.searchParams),
      body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined,
    })
    if (method === 'GET' && path === '/api/v1/catalog') return Response.json(catalog)
    if (method === 'GET' && path === '/api/v1/overlays') return Response.json([overlay, otherOverlay])
    if (method === 'GET' && path === overlayUrl) return Response.json(overlay)
    if (method === 'GET' && path === `${overlayUrl}/graph-diff`) return Response.json(diff)
    if (method === 'GET' && path === `/api/v1/overlays/${otherOverlay.overlay_id}/graph-diff`) {
      return Response.json({ nodes: [], edges: [], truncated: false, total_changed_entities: 0 })
    }
    if (method === 'PUT' && path === workingUrl) {
      if (workingError) {
        const { status, code, message } = workingError
        return Response.json({ code, message }, { status })
      }
      return Response.json({ staged: 2 })
    }
    if (method === 'PUT' && path === '/api/v1/drafts') {
      return Response.json({ draft_id: draftId, draft_rev: 1, entity_id: url.searchParams.get('entity_id') }, { status: 201 })
    }
    return Response.json({ code: 'UNEXPECTED_REQUEST', message: `${method} ${path}` }, { status: 404 })
  }))
  return {
    diffs: () => calls.filter(({ path }) => path.endsWith('/graph-diff')),
    writes: () => calls.filter(({ method }) => method !== 'GET'),
  }
}

function mountSidebar() {
  return mount(DirectoryNavSidebar, {
    props: { mode: 'shell', spaces, entityRegistry, activeSpacePath: space, activeEntityId: modifiedId, allowCreateSpace: true },
  })
}

async function mountModal(activeOverlay: OverlayMeta, previewEntityId = newId) {
  setActiveOverlay(activeOverlay)
  const wrapper = mount(CreateObjectModal, {
    props: { open: true, previewEntityId, defaultSpacePath: otherSpace, activeOverlay },
    attachTo: document.body,
  })
  await flushPromises()
  return wrapper
}

async function mountBaseModal(previewEntityId = newId) {
  const wrapper = mount(CreateObjectModal, {
    props: { open: true, previewEntityId, defaultSpacePath: otherSpace, activeOverlay: null },
    attachTo: document.body,
  })
  await flushPromises()
  return wrapper
}

async function mountShell(initial: string) {
  setSharedCatalog(catalog)
  setSelectedSpacePath(space)
  const router = createEryaRouter(createMemoryHistory())
  await router.push(initial)
  const wrapper = mount(App, {
    attachTo: document.body,
    global: {
      plugins: [router],
      // Keep the actual shell, HUD, sidebar, modal, and route table. The page panes
      // and telemetry have their own suites and make unrelated requests.
      stubs: { KnowledgeGraphView: true, WikiWorkspaceView: true, SpaceExplorerView: true, EventTelemetryDrawer: true },
    },
  })
  await flushPromises()
  return { wrapper, router }
}

function getButton(wrapper: Pick<VueWrapper, 'findAll'>, label: string) {
  const button = wrapper.findAll('button').find((candidate) => candidate.text() === label)
  if (!button) throw new Error(`Missing button: ${label}`)
  return button
}

async function fillEvent(
  modal: Pick<VueWrapper, 'get'>,
  eventName = name,
  visibility: 'INHERIT' | 'PUBLIC' | 'INTERNAL' | 'PRIVATE' | null = 'INTERNAL',
) {
  await modal.get('[data-testid="kind-card-entity"]').trigger('click')
  const eventCard = modal.get('[data-testid="kind-card-event"]')
  await eventCard.trigger('click')
  expect(eventCard.attributes('aria-pressed')).toBe('true')
  await modal.get('[data-testid="create-object-name"]').setValue(eventName)
  await modal.get('[data-testid="event-effective-at-input"]').setValue('2026-12-29T09:45')
  if (visibility) {
    await modal.get(`[data-testid="vis-opt-${visibility}"]`).trigger('click')
  }
}

async function fillEntity(
  modal: Pick<VueWrapper, 'get'>,
  entityName: string,
  visibility: 'INHERIT' | 'PUBLIC' | 'INTERNAL' | 'PRIVATE' | null = 'INTERNAL',
) {
  const entityCard = modal.get('[data-testid="kind-card-entity"]')
  await entityCard.trigger('click')
  expect(entityCard.attributes('aria-pressed')).toBe('true')
  await modal.get('[data-testid="create-object-name"]').setValue(entityName)
  if (visibility) {
    await modal.get(`[data-testid="vis-opt-${visibility}"]`).trigger('click')
  }
}

async function switchOverlayFromHud(wrapper: Pick<VueWrapper, 'get'>, overlayId: string) {
  await wrapper.get('[data-testid="overlay-switcher"]').trigger('click')
  await flushPromises()
  await wrapper.get(`[data-testid="overlay-row-${overlayId}"]`).trigger('click')
  await flushPromises()
}

async function submit(modal: Pick<VueWrapper, 'get'>) {
  await modal.get('[data-testid="create-object-submit"]').trigger('click')
  await flushPromises()
}

function expectBlocked(modal: VueWrapper, error: string | RegExp) {
  expect(modal.get('[role="dialog"]').isVisible()).toBe(true)
  expect(modal.get('[data-testid="create-object-error"]').text()).toMatch(error)
  expect(modal.emitted('close')).toBeUndefined()
  expect(modal.emitted('created')).toBeUndefined()
  expect(modal.emitted('created-in-overlay')).toBeUndefined()
  expect(overlayState.workingCount).toBe(overlay.working_item_count)
}

beforeEach(() => {
  resetOverlayState()
  resetWorkspaceState()
  resetSessionState()
  setSharedCatalog(null)
})
enableAutoUnmount(afterEach)
afterEach(() => {
  resetOverlayState()
  resetWorkspaceState()
  resetSessionState()
  setSharedCatalog(null)
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('Slice 099: fused directory sidebar and overlay object creation', () => {
  it('sidebar_fetches_graph_diff_merges_entities_and_keeps_create_space_intact', async () => {
    const api = serveApi()
    setActiveOverlay({ ...overlay })
    const sidebar = mountSidebar()
    await flushPromises()

    // Bounded graph-diff drives the badges and the truncation notice.
    expect(api.diffs()).toEqual([{
      method: 'GET', path: `${overlayUrl}/graph-diff`,
      query: { diff_only: 'true', include_working: 'true', max_nodes: '500' }, body: undefined,
    }])
    expect(sidebar.get('.badge.b-ice').text()).toBe('融合视图')
    expect(sidebar.text()).toContain(`📁 ${space}`)
    expect(sidebar.text()).toContain(truncateLabel)
    const folder = sidebar.get(`[data-space-path="${space}"]`).element.closest('[role="treeitem"]')!
    for (const { id, mark, badge } of [
      { id: addedId, mark: '+', badge: 'ov-add' },
      { id: modifiedId, mark: '~', badge: 'ov-mod' },
      { id: removedId, mark: '-', badge: 'ov-del' },
    ]) {
      const rows = folder.querySelectorAll(`[data-entity-id="${id}"]`)
      expect(rows, id).toHaveLength(1)
      expect(rows[0].closest('li')?.querySelector(`.ov-mark.${badge}`)?.textContent?.trim()).toBe(mark)
    }
    const baseRow = sidebar.get(`[data-entity-id="${unchangedId}"]`)
    expect(baseRow.text()).toContain('BlackRock (底图)')
    expect(baseRow.element.closest('li')?.querySelector('.ov-mark')).toBeNull()
    await sidebar.get(`[data-entity-id="${addedId}"]`).trigger('click')
    expect(sidebar.emitted('select-entity')).toEqual([[addedId]])

    const legacyCreate = sidebar.get('[data-testid="shell-create-space-btn"]')
    expect(legacyCreate.text()).toBe('+ 目录')
    await legacyCreate.trigger('click')
    const form = sidebar.get('[data-testid="shell-create-space-form"]')
    await form.get('input[aria-label="新目录路径"]').setValue(`${space}/filings`)
    await form.trigger('submit')
    expect(sidebar.emitted('create-space')).toEqual([[{ space_path: `${space}/filings` }]])
    expect(sidebar.emitted('open-create-object')).toBeUndefined()
    await getButton(sidebar, createInOverlayLabel).trigger('click')
    expect(sidebar.emitted('open-create-object')).toEqual([[]])
    expect(sidebar.emitted('create-space')).toHaveLength(1)
  })

  it('refreshes the diff for revision, working count and overlay ID changes, then clears overlay rows on exit', async () => {
    const api = serveApi()
    setActiveOverlay({ ...overlay })
    const sidebar = mountSidebar()
    await flushPromises()
    // Reload the diff on each independent store change.
    expect(api.diffs()).toHaveLength(1)
    expect(sidebar.get(`[data-entity-id="${addedId}"]`).isVisible()).toBe(true)

    overlayState.activeOverlay!.current_rev = 4
    await flushPromises()
    expect(api.diffs().map(({ path }) => path)).toEqual(Array(2).fill(`${overlayUrl}/graph-diff`))
    setOverlayWorking([], 5)
    await flushPromises()
    expect(api.diffs().map(({ path }) => path)).toEqual(Array(3).fill(`${overlayUrl}/graph-diff`))

    // Keep the revision and working count fixed to isolate the ID watcher.
    setActiveOverlay({ ...otherOverlay, current_rev: 4, working_item_count: 5 })
    await flushPromises()
    expect(api.diffs()).toHaveLength(4)
    expect(api.diffs()[3].path).toBe(`/api/v1/overlays/${otherOverlay.overlay_id}/graph-diff`)
    expect(sidebar.find(`[data-entity-id="${addedId}"]`).exists()).toBe(false)
    expect(sidebar.text()).not.toContain(truncateLabel)

    clearActiveOverlay()
    await flushPromises()
    expect(api.diffs()).toHaveLength(4)
    expect(sidebar.text()).not.toContain('融合视图')
    expect(sidebar.get(`[data-entity-id="${unchangedId}"]`).isVisible()).toBe(true)
  })

  it('create_object_modal_in_overlay_mode_writes_exact_working_ops', async () => {
    const api = serveApi()
    const modal = await mountModal(overlay)
    await fillEvent(modal)
    const directory = modal.get<HTMLSelectElement>('[data-testid="create-object-space"]').element
    const ui = {
      title: modal.get('#create-object-title').text(),
      text: modal.text().replace(/\s+/g, ' '),
      directory: { disabled: directory.disabled, value: directory.value },
      cta: modal.get('[data-testid="create-object-submit"]').text(),
    }
    expect(modal.findAll('[data-testid^="kind-card-"]').map((card) => card.attributes('data-testid'))).toEqual([
      'kind-card-entity', 'kind-card-event', 'kind-card-type', 'kind-card-process_definition', 'kind-card-process_instance',
    ])
    expect(modal.get('[data-testid="create-object-canonical-uri"]').text()).toContain(`erya://ws_01/objects/${newId}`)
    expect(api.writes()).toEqual([])
    await submit(modal)

    // Send only the two working ops; POST /entities and Stage 7 drafts are forbidden.
    expect(api.writes()).toEqual([{
      method: 'PUT', path: workingUrl, query: {}, body: { ops: [
        {
          op: 'UPSERT', item_key: `ENTITY_REG:${newId}`, item: {
            kind: 'ENTITY_REG', entity_reg: {
              entity_id: newId, owner_space_path: space, object_kind: 'event', visibility: 'INTERNAL', name,
            },
          },
        },
        {
          op: 'UPSERT', item_key: `WIKI_DOC:${newId}`, item: {
            kind: 'WIKI_DOC', wiki_doc: {
              entity_id: newId, base_version: 0, deleted: false, summary: `创建事件：${name}`,
              content_markdown: `# ${name}\n\n## 事件概要\n事件类型：[[entity:type:viewing|type:viewing]]\n发生时刻：2026-12-29T09:45\n`,
            },
          },
        },
      ] },
    }])
    expect(ui.title).toContain(createInOverlayLabel)
    expect(ui.text).toMatch(new RegExp(`🔒\\s*写入目标：描图纸 \\[${overlay.title}\\]\\s*· 目录已锁定\\s*${space}\\s*（不修改底图）`))
    expect(ui.directory).toEqual({ disabled: true, value: space })
    expect(ui.text).toContain('将暂存至当前描图纸 Working Buffer，审批 Apply 前不修改底图')
    expect(ui.cta).toBe('✓ 创建并加入描图纸')
    expect(overlayState.workingCount).toBe((overlay.working_item_count ?? 0) + 2)
    expect(overlayState.workingOps).toHaveLength(2)
    expect(modal.emitted('created')).toBeUndefined()
    expect(modal.emitted('created-in-overlay')).toEqual([[{
      overlay_id: overlay.overlay_id, entity_id: newId, name, object_kind: 'event', space_path: space,
    }]])
  })

  it.each(['graph', 'wiki', 'spaces'] as const)('routes a successful overlay creation from /%s', async (origin) => {
    const api = serveApi()
    const start = `/${origin}?overlay=${overlay.overlay_id}&space=${encodeURIComponent(space)}`
    const { wrapper, router } = await mountShell(start)
    const push = vi.spyOn(router, 'push')
    const replace = vi.spyOn(router, 'replace')
    const sidebar = wrapper.getComponent(DirectoryNavSidebar)
    const modal = wrapper.getComponent(CreateObjectModal)
    expect(overlayState.activeOverlayId).toBe(overlay.overlay_id)
    expect(modal.find('[role="dialog"]').exists()).toBe(false)
    // Wire the sidebar and HUD to the locked modal, then route from its result.
    if (origin === 'graph') {
      await getButton(sidebar, createInOverlayLabel).trigger('click')
    } else {
      await wrapper.get('[data-testid="hud-create-object-btn"]').trigger('click')
    }
    const title = modal.get('#create-object-title').text()
    await fillEvent(modal)
    await submit(modal)

    const writes = api.writes()
    expect(writes).toEqual([expect.objectContaining({ method: 'PUT', path: workingUrl })])
    expect(title).toContain(createInOverlayLabel)
    const { ops } = writes[0].body as { ops: Array<{ item: { entity_reg?: { entity_id: string } } }> }
    const entityId = ops.find(({ item }) => item.entity_reg)?.item.entity_reg?.entity_id
    expect(entityId).toMatch(/^obj:[0-7][0-9a-hjkmnp-tv-z]{25}$/)
    expect(modal.find('[role="dialog"]').exists()).toBe(false)
    const current = router.currentRoute.value
    expect(current.params.entityId).toBe(entityId)
    const wikiLink = () => wrapper.findAll('a').find((link) => link.text() === '打开词条编辑器')
    if (origin === 'graph') {
      expect(current.name).toBe('graph')
      const query = { overlay: overlay.overlay_id, space }
      expect(current.query).toEqual(query)
      expect(replace).toHaveBeenCalledExactlyOnceWith({ name: 'graph', params: { entityId }, query })
      expect(push).not.toHaveBeenCalled()
      const link = wikiLink()
      expect(link?.isVisible()).toBe(true)
      expect(link?.attributes('href')).toBe(`/wiki/${entityId}?overlay=${overlay.overlay_id}`)
    } else {
      expect(current.path).toBe(`/wiki/${entityId}`)
      const query = { overlay: overlay.overlay_id }
      expect(current.query).toEqual(query)
      expect(push).toHaveBeenCalledExactlyOnceWith({ name: 'wiki', params: { entityId }, query })
      expect(replace).not.toHaveBeenCalled()
      expect(wikiLink()).toBeUndefined()
    }
  })
})

describe('Slice 099 Adversarial', () => {
  // Probe 1: Sidebar create-space interleaves with overlay create; the base shell still creates drafts.
  // Probe 2: An existing ID in either the base registry or the active diff blocks a write.
  // Probe 3: Independently count requests and assert the store, events, and actual route after submission.
  // Probe 4: Terminal and rejected writes keep the form open and leave the working count unchanged.
  // Probe 5: Real shell and HTTP clients serialize the two ops, including explicit zero and UTF-8 text.
  it('preserves editable directory and Stage 7 private draft navigation in base mode', async () => {
    const api = serveApi()
    const { wrapper, router } = await mountShell('/wiki')
    expect(overlayState.activeOverlay).toBeNull()
    await wrapper.get('[data-testid="hud-create-object-btn"]').trigger('click')
    await flushPromises()
    const modal = wrapper.getComponent(CreateObjectModal)
    expect(modal.get('#create-object-title').text()).toContain('+ 新建词条')
    expect(modal.text()).not.toContain('写入目标：描图纸')
    expect(modal.get('[data-testid="create-object-submit"]').text()).toBe('创建并进入编辑 →')
    const directory = modal.get<HTMLSelectElement>('[data-testid="create-object-space"]')
    expect(directory.element.disabled).toBe(false)
    expect(directory.element.value).toBe(otherSpace)
    await directory.setValue(space)
    await fillEvent(modal)
    await submit(modal)

    const current = router.currentRoute.value
    expect(current.name).toBe('wiki')
    expect(current.params.entityId).toMatch(/^obj:/)
    expect(current.query).toEqual({ tab: 'edit', draft_id: draftId })
    expect(api.writes()).toEqual([{
      method: 'PUT', path: '/api/v1/drafts', query: { entity_id: current.params.entityId },
      body: expect.objectContaining({ expected_rev: 0, object_kind: 'event', space_path: space, visibility: 'INTERNAL' }),
    }])
    expect(api.diffs()).toEqual([])
    expect(modal.find('[role="dialog"]').exists()).toBe(false)
  })

  it.each(['APPLIED', 'DISCARDED'])('blocks terminal overlay %s locally', async (status) => {
    const api = serveApi()
    const modal = await mountModal({ ...overlay, status })
    await fillEvent(modal)
    await submit(modal)

    // A terminal overlay must reject the valid form before any mutation.
    expect(api.writes()).toEqual([])
    expectBlocked(modal, /只读|归档|新建描图/)
  })

  it.each([
    { status: 400, code: 'INVALID_WIKI_SYNTAX', message: '第 3 行：Wiki 标记无效' },
    { status: 409, code: 'OVERLAY_TERMINAL', message: '此描图纸已终结，请退出只读归档' },
  ])('retains the form on HTTP $status $code without a base write', async (workingError) => {
    const api = serveApi({ workingError })
    const modal = await mountModal(overlay)
    await fillEvent(modal)
    await submit(modal)

    // Display the server rejection inline and keep the entered values.
    expect(api.writes()).toEqual([expect.objectContaining({ method: 'PUT', path: workingUrl })])
    expectBlocked(modal, workingError.message)
    expect(modal.get<HTMLInputElement>('[data-testid="create-object-name"]').element.value).toBe(name)
  })

  it.each([
    { source: 'base catalog ID', previewId: unchangedId, inputName: name },
    { source: 'overlay-only ID', previewId: addedId, inputName: name },
    { source: 'base catalog name with a different ID', previewId: newId, inputName: 'BlackRock (底图)' },
  ])('blocks a collision from the $source before mutating either store', async ({ previewId, inputName }) => {
    const api = serveApi()
    // The overlay-only candidate is present in the real sidebar's diff, not in the catalog.
    setActiveOverlay({ ...overlay })
    const sidebar = mountSidebar()
    const modal = await mountModal(overlay, previewId)
    await fillEvent(modal, inputName)
    expect(modal.get('[data-testid="create-object-canonical-uri"]').text()).toContain(previewId)
    await submit(modal)

    // Check the catalog and active diff before sending a write.
    expect(api.writes()).toEqual([])
    expectBlocked(modal, /重名|冲突|重复|已存在|已被占用/)
    if (previewId === addedId) {
      expect(api.diffs()).not.toHaveLength(0)
      expect(sidebar.get(`[data-entity-id="${addedId}"]`).isVisible()).toBe(true)
    }
  })
})

describe('Slice 099 QC Round 1 Regressions', () => {
  const qcCatalog: CatalogResp = {
    workspace_id: 'ws_01',
    catalog: { spaces, entity_registry: {} },
  }

  it('keeps creation gated on a pending overlay route and then writes only to that overlay', async () => {
    const target: OverlayMeta = { ...overlay, overlay_id: 'ov_qc001pending' }
    const pendingOverlay = deferred<Response>()
    const writes: Array<{ method: string; path: string }> = []
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://localhost')
      const method = init?.method ?? 'GET'
      const path = url.pathname
      if (method !== 'GET') writes.push({ method, path })
      if (path === '/api/v1/catalog') return Response.json(qcCatalog)
      if (path === '/api/v1/overlays') return Response.json([target])
      if (path === `/api/v1/overlays/${target.overlay_id}`) return pendingOverlay.promise
      if (path === `/api/v1/overlays/${target.overlay_id}/graph-diff`) {
        return Response.json({ nodes: [], edges: [], truncated: false, total_changed_entities: 0 })
      }
      if (method === 'PUT' && path === `/api/v1/overlays/${target.overlay_id}/working`) {
        return Response.json({ staged: 2 })
      }
      if (method === 'PUT' && path === '/api/v1/drafts') {
        return Response.json({ draft_id: draftId, draft_rev: 1, entity_id: url.searchParams.get('entity_id') }, { status: 201 })
      }
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    const { wrapper } = await mountShell(`/graph?overlay=${target.overlay_id}`)
    await wrapper.get('[data-testid="hud-create-object-btn"]').trigger('click')
    await flushPromises()
    const modal = wrapper.getComponent(CreateObjectModal)
    expect(modal.get('[data-testid="create-object-overlay-gate"]').text()).toContain('正在加载描图纸元数据')
    expect(modal.find('[data-testid="create-object-name"]').exists()).toBe(false)
    expect(modal.find('[data-testid="create-object-submit"]').exists()).toBe(false)
    expect(writes).toEqual([])

    pendingOverlay.resolve(Response.json(target))
    await flushPromises()
    await flushPromises()
    expect(modal.find('[data-testid="create-object-overlay-gate"]').exists()).toBe(false)
    await fillEvent(modal)
    await submit(modal)

    expect(writes).toEqual([{ method: 'PUT', path: `/api/v1/overlays/${target.overlay_id}/working` }])
    expect(modal.emitted('created-in-overlay')).toEqual([[
      expect.objectContaining({
        overlay_id: target.overlay_id,
        entity_id: expect.stringMatching(/^obj:[0-7][0-9a-hjkmnp-tv-z]{25}$/),
        name,
        object_kind: 'event',
        space_path: space,
      }),
    ]])
  })

  it('keeps base creation closed after overlay metadata 404 until the query is removed', async () => {
    const target: OverlayMeta = { ...overlay, overlay_id: 'ov_qc001missing' }
    const writes: Array<{ method: string; path: string }> = []
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://localhost')
      const method = init?.method ?? 'GET'
      const path = url.pathname
      if (method !== 'GET') writes.push({ method, path })
      if (path === '/api/v1/catalog') return Response.json(qcCatalog)
      if (path === '/api/v1/overlays') return Response.json([])
      if (path === `/api/v1/overlays/${target.overlay_id}`) {
        return Response.json({ code: 'NOT_FOUND', message: 'overlay missing' }, { status: 404 })
      }
      if (method === 'PUT' && path === '/api/v1/drafts') {
        return Response.json({ draft_id: draftId, draft_rev: 1, entity_id: url.searchParams.get('entity_id') }, { status: 201 })
      }
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    const { wrapper, router } = await mountShell(`/graph?overlay=${target.overlay_id}`)
    await wrapper.get('[data-testid="hud-create-object-btn"]').trigger('click')
    await flushPromises()
    const modal = wrapper.getComponent(CreateObjectModal)
    expect(modal.get('[data-testid="create-object-overlay-gate"]').text()).toContain('描图纸加载失败')
    expect(modal.find('[data-testid="create-object-submit"]').exists()).toBe(false)
    expect(writes).toEqual([])

    await router.push({ name: 'graph' })
    await flushPromises()
    expect(modal.find('[data-testid="create-object-overlay-gate"]').exists()).toBe(false)
    await fillEvent(modal)
    await submit(modal)

    expect(writes).toEqual([{ method: 'PUT', path: '/api/v1/drafts' }])
  })

  it('fences a submission awaiting catalog validation after switching overlay A to B', async () => {
    const overlayA: OverlayMeta = { ...overlay, overlay_id: 'ov_qc002valid_a', working_item_count: 3 }
    const overlayB: OverlayMeta = { ...overlay, overlay_id: 'ov_qc002valid_b', working_item_count: 7 }
    const catalogRead = deferred<Response>()
    const writes: string[] = []
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), 'http://localhost').pathname
      const method = init?.method ?? 'GET'
      if (path === '/api/v1/catalog') return catalogRead.promise
      if (path.endsWith('/graph-diff')) {
        return Response.json({ nodes: [], edges: [], truncated: false, total_changed_entities: 0 })
      }
      if (method === 'PUT' && path.endsWith('/working')) {
        writes.push(path)
        return Response.json({ staged: 2 })
      }
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    const modal = await mountModal(overlayA)
    await fillEvent(modal)
    await modal.get('[data-testid="create-object-submit"]').trigger('click')
    await flushPromises()

    setActiveOverlay(overlayB)
    await modal.setProps({ activeOverlay: overlayB })
    await flushPromises()
    catalogRead.resolve(Response.json(qcCatalog))
    await flushPromises()
    await flushPromises()

    expect(writes).toEqual([])
    expect(overlayState.workingCount).toBe(7)
    expect(overlayState.workingOps).toEqual([])
    expect(modal.emitted('created-in-overlay')).toBeUndefined()
  })

  it('ignores an overlay A PUT completion after switching to overlay B', async () => {
    const overlayA: OverlayMeta = { ...overlay, overlay_id: 'ov_qc002put_a', working_item_count: 3 }
    const overlayB: OverlayMeta = { ...overlay, overlay_id: 'ov_qc002put_b', space_path: otherSpace, working_item_count: 7 }
    const putRead = deferred<Response>()
    const writes: string[] = []
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), 'http://localhost').pathname
      const method = init?.method ?? 'GET'
      if (path === '/api/v1/catalog') return Response.json(qcCatalog)
      if (path.endsWith('/graph-diff')) {
        return Response.json({ nodes: [], edges: [], truncated: false, total_changed_entities: 0 })
      }
      if (method === 'PUT' && path.endsWith('/working')) {
        writes.push(path)
        return putRead.promise
      }
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    const modal = await mountModal(overlayA)
    await fillEvent(modal)
    await modal.get('[data-testid="create-object-submit"]').trigger('click')
    await flushPromises()
    expect(writes).toEqual([`/api/v1/overlays/${overlayA.overlay_id}/working`])

    setActiveOverlay(overlayB)
    await modal.setProps({ activeOverlay: overlayB })
    await flushPromises()
    putRead.resolve(Response.json({ staged: 2 }))
    await flushPromises()
    await flushPromises()

    expect(overlayState.workingCount).toBe(7)
    expect(overlayState.workingOps).toEqual([])
    expect(modal.emitted('created-in-overlay')).toBeUndefined()
    expect(modal.emitted('created')).toBeUndefined()
  })

  it('emits the serialized kind when the kind changes during an unchanged overlay PUT', async () => {
    const putRead = deferred<Response>()
    let body: OverlayWorkingBody | undefined
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), 'http://localhost').pathname
      const method = init?.method ?? 'GET'
      if (path === '/api/v1/catalog') return Response.json(qcCatalog)
      if (path.endsWith('/graph-diff')) {
        return Response.json({ nodes: [], edges: [], truncated: false, total_changed_entities: 0 })
      }
      if (method === 'PUT' && path.endsWith('/working')) {
        body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
        return putRead.promise
      }
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    const modal = await mountModal(overlay)
    await fillEvent(modal)
    await modal.get('[data-testid="create-object-submit"]').trigger('click')
    await flushPromises()
    expect(body?.ops?.[0]?.item?.entity_reg?.object_kind).toBe('event')

    await modal.get('[data-testid="kind-card-entity"]').trigger('click')
    putRead.resolve(Response.json({ staged: 2 }))
    await flushPromises()
    await flushPromises()

    expect(modal.emitted('created-in-overlay')).toEqual([[{
      overlay_id: overlay.overlay_id,
      entity_id: newId,
      name,
      object_kind: 'event',
      space_path: space,
    }]])
  })

  it.each(['overlay', 'base'] as const)(
    'blocks a duplicate %s title resolved from production wire reads',
    async (source) => {
      const duplicateName = 'Existing SEC event'
      const baseId = unchangedId
      const targetId = addedId
      let puts = 0
      let overlayDetailReads = 0
      let baseWikiReads = 0
      vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = new URL(String(input), 'http://localhost')
        const method = init?.method ?? 'GET'
        const path = url.pathname
        const decodedPath = decodeURIComponent(path)
        if (path === '/api/v1/catalog') {
          return Response.json({
            workspace_id: 'ws_01',
            catalog: {
              spaces,
              entity_registry: source === 'base'
                ? {
                    [baseId]: {
                      entity_id: baseId,
                      owner_space_path: space,
                      object_kind: 'entity',
                      visibility: 'PUBLIC',
                    },
                  }
                : {},
            },
          })
        }
        if (path.endsWith('/graph-diff')) {
          return Response.json({
            nodes: source === 'overlay' ? [{ entity_id: targetId, status: 'ADDED' }] : [],
            edges: [],
            truncated: false,
            total_changed_entities: source === 'overlay' ? 1 : 0,
          })
        }
        if (method === 'PUT' && path.endsWith('/working')) {
          puts++
          return Response.json({ staged: 2 })
        }
        if (decodedPath.includes('/entities/') && decodedPath.endsWith(targetId)) {
          overlayDetailReads++
          return Response.json({
            object_kind: 'event',
            owner_space_path: space,
            visibility: 'INTERNAL',
            content_markdown: `# ${duplicateName}\n\n## 事件概要`,
            base_markdown: '',
            base_version: 0,
            deleted: false,
          })
        }
        if (decodedPath.includes('/api/v1/wiki/') && decodedPath.includes(baseId)) {
          baseWikiReads++
          return Response.json({
            entity_id: baseId,
            owner_space_path: space,
            version: 1,
            content_markdown: `# ${duplicateName}\n\nbase body`,
            headings: [],
            has_redacted_content: false,
            has_user_draft: false,
            entities: {},
            claims: {},
            links: {},
            observations: {},
          })
        }
        return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
      }))

      const modal = await mountModal(overlay, newId)
      await fillEvent(modal, duplicateName)
      await submit(modal)

      expect(puts).toBe(0)
      expectBlocked(modal, /重名|冲突|重复|已存在|已被占用/)
      if (source === 'overlay') {
        expect(overlayDetailReads).toBeGreaterThan(0)
      } else {
        expect(baseWikiReads).toBeGreaterThan(0)
      }
    },
  )

  it('fails closed on a graph-diff read error and rechecks the recovered diff before writing', async () => {
    let diffCalls = 0
    let puts = 0
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), 'http://localhost').pathname
      const method = init?.method ?? 'GET'
      if (path === '/api/v1/catalog') return Response.json(qcCatalog)
      if (path.endsWith('/graph-diff')) {
        diffCalls++
        if (diffCalls === 1) {
          return Response.json(
            { code: 'OVERLAY_STORE_UNAVAILABLE', message: 'overlay read temporarily unavailable' },
            { status: 503 },
          )
        }
        return Response.json({
          nodes: [{ entity_id: addedId, status: 'ADDED' }],
          edges: [],
          truncated: false,
          total_changed_entities: 1,
        })
      }
      if (method === 'PUT' && path.endsWith('/working')) {
        puts++
        return Response.json({ staged: 2 })
      }
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    const modal = await mountModal(overlay, addedId)
    await fillEvent(modal)
    await submit(modal)

    expect(diffCalls).toBeGreaterThanOrEqual(2)
    expect(puts).toBe(0)
    expectBlocked(modal, /冲突|已存在|重名|预检/)
  })

  it('blocks mutation when catalog preflight fails until it recovers into an empty registry', async () => {
    let healthy = false
    let puts = 0
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), 'http://localhost').pathname
      const method = init?.method ?? 'GET'
      if (path === '/api/v1/catalog') {
        return healthy
          ? Response.json(qcCatalog)
          : Response.json({ code: 'UNAVAILABLE', message: 'catalog temporarily unavailable' }, { status: 503 })
      }
      if (path.endsWith('/graph-diff')) {
        return Response.json({ nodes: [], edges: [], truncated: false, total_changed_entities: 0 })
      }
      if (method === 'PUT' && path.endsWith('/working')) {
        puts++
        return Response.json({ staged: 2 })
      }
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    const modal = await mountModal(overlay)
    await fillEvent(modal)
    await submit(modal)
    expect(puts).toBe(0)
    expectBlocked(modal, /目录注册表|重名预检失败|服务不可用/)

    healthy = true
    await submit(modal)
    expect(puts).toBe(1)
    expect(overlayState.workingCount).toBe((overlay.working_item_count ?? 0) + 2)
  })

  it.each([
    { packageVisibility: 'PUBLIC', defaultVisibility: 'PRIVATE', choice: null, expected: 'PRIVATE', label: '封闭私有' },
    { packageVisibility: 'PUBLIC', defaultVisibility: 'PUBLIC', choice: null, expected: 'PUBLIC', label: '公开' },
    { packageVisibility: 'PUBLIC', defaultVisibility: 'PRIVATE', choice: 'PUBLIC' as const, expected: 'PUBLIC', label: '封闭私有' },
  ])(
    'resolves Inherit visibility to $expected for a $packageVisibility package ($defaultVisibility default)',
    async ({ packageVisibility, defaultVisibility, choice, expected, label }) => {
      let body: OverlayWorkingBody | undefined
      vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = new URL(String(input), 'http://localhost').pathname
        const method = init?.method ?? 'GET'
        if (path === '/api/v1/catalog') {
          return Response.json({
            workspace_id: 'ws_01',
            catalog: {
              spaces: {
                [space]: {
                  path: space,
                  package_visibility: packageVisibility,
                  default_object_visibility: defaultVisibility,
                },
              },
              entity_registry: {},
            },
          })
        }
        if (path.endsWith('/graph-diff')) {
          return Response.json({ nodes: [], edges: [], truncated: false, total_changed_entities: 0 })
        }
        if (method === 'PUT' && path.endsWith('/working')) {
          body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
          return Response.json({ staged: 2 })
        }
        return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
      }))

      const modal = await mountModal(overlay)
      expect(modal.get('[data-testid="vis-opt-INHERIT"]').text()).toContain(label)
      await fillEvent(modal, name, choice)
      await submit(modal)

      expect(body?.ops?.[0]?.item?.entity_reg?.visibility).toBe(expected)
    },
  )

  it('keeps an archived overlay directory authoritative when the catalog omits it', async () => {
    const archived: OverlayMeta = { ...overlay, overlay_id: 'ov_qc006locked', status: 'APPLIED' }
    const catalogRead = deferred<Response>()
    let writes = 0
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), 'http://localhost').pathname
      const method = init?.method ?? 'GET'
      if (path === '/api/v1/catalog') return catalogRead.promise
      if (path.endsWith('/graph-diff')) {
        return Response.json({ nodes: [], edges: [], truncated: false, total_changed_entities: 0 })
      }
      if (method === 'PUT' && path.endsWith('/working')) {
        writes++
        return Response.json({ staged: 2 })
      }
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    const modal = await mountModal(archived)
    const directory = () => modal.get<HTMLSelectElement>('[data-testid="create-object-space"]')
    expect(directory().element.disabled).toBe(true)
    expect(directory().element.value).toBe(space)
    expect(modal.get('[data-testid="create-object-overlay-lock"]').text()).toContain(space)

    catalogRead.resolve(Response.json({
      workspace_id: 'ws_01',
      catalog: { spaces: { '/legal': { path: '/legal' } }, entity_registry: {} },
    }))
    await flushPromises()
    expect(directory().element.disabled).toBe(true)
    expect(directory().element.value).toBe(space)
    expect(directory().findAll('option').map((option) => option.text())).toContain(space)
    expect(modal.get('[data-testid="create-object-overlay-lock"]').text()).toContain(space)

    await fillEvent(modal)
    await submit(modal)
    expect(writes).toBe(0)
    expectBlocked(modal, /只读|归档|新建描图/)
  })

  it('clears the previous overlay snapshot while switching and ignores stale A diffs', async () => {
    const overlayA: OverlayMeta = { ...overlay, overlay_id: 'ov_qc007a', title: 'Overlay A' }
    const overlayB: OverlayMeta = { ...overlay, overlay_id: 'ov_qc007b', title: 'Overlay B', current_rev: 3 }
    const bAdded = 'obj:01arz3ndektsv4rrffq69g5fae'
    let aDiffCalls = 0
    const oldADiff = deferred<Response>()
    const bDiff = deferred<Response>()
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), 'http://localhost')
      const path = url.pathname
      const decodedPath = decodeURIComponent(path)
      if (path === '/api/v1/catalog') return Response.json(qcCatalog)
      if (path === '/api/v1/overlays') return Response.json([overlayA, overlayB])
      if (path === `/api/v1/overlays/${overlayA.overlay_id}`) return Response.json(overlayA)
      if (path === `/api/v1/overlays/${overlayB.overlay_id}`) return Response.json(overlayB)
      if (path === `/api/v1/overlays/${overlayA.overlay_id}/graph-diff`) {
        aDiffCalls++
        if (aDiffCalls === 1) {
          return Response.json({
            nodes: [{ entity_id: addedId, status: 'ADDED' }],
            edges: [],
            truncated: true,
            total_changed_entities: 763,
          })
        }
        return oldADiff.promise
      }
      if (path === `/api/v1/overlays/${overlayB.overlay_id}/graph-diff`) return bDiff.promise
      if (decodedPath.includes('/entities/') && decodedPath.endsWith(addedId)) {
        return Response.json({
          object_kind: 'event',
          owner_space_path: space,
          visibility: 'INTERNAL',
          content_markdown: '# A-only row',
          base_version: 0,
        })
      }
      if (decodedPath.includes('/entities/') && decodedPath.endsWith(bAdded)) {
        return Response.json({
          object_kind: 'process_definition',
          owner_space_path: space,
          visibility: 'INTERNAL',
          content_markdown: '# B-only row',
          base_version: 0,
        })
      }
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    const { wrapper, router } = await mountShell(`/graph?overlay=${overlayA.overlay_id}`)
    await flushPromises()
    await flushPromises()
    const sidebar = wrapper.getComponent(DirectoryNavSidebar)
    const row = (entityId: string) => sidebar.find(`[data-entity-id="${entityId}"]`)
    expect(row(addedId).exists()).toBe(true)
    expect(sidebar.find('[data-testid="directory-nav-truncate"]').exists()).toBe(true)

    overlayState.activeOverlay!.current_rev = 4
    await flushPromises()
    expect(aDiffCalls).toBe(2)

    await switchOverlayFromHud(wrapper, overlayB.overlay_id)
    expect(router.currentRoute.value.query.overlay).toBe(overlayB.overlay_id)
    expect(row(addedId).exists()).toBe(false)
    expect(sidebar.find('.ov-mark').exists()).toBe(false)
    expect(sidebar.find('[data-testid="directory-nav-truncate"]').exists()).toBe(false)

    bDiff.resolve(Response.json({
      nodes: [{ entity_id: bAdded, status: 'ADDED' }],
      edges: [],
      truncated: false,
      total_changed_entities: 1,
    }))
    await flushPromises()
    await flushPromises()
    expect(row(bAdded).exists()).toBe(true)
    expect(row(addedId).exists()).toBe(false)
    expect(sidebar.find('[data-testid="directory-nav-truncate"]').exists()).toBe(false)

    oldADiff.resolve(Response.json({
      nodes: [{ entity_id: addedId, status: 'ADDED' }],
      edges: [],
      truncated: true,
      total_changed_entities: 763,
    }))
    await flushPromises()
    await flushPromises()
    expect(row(bAdded).exists()).toBe(true)
    expect(row(addedId).exists()).toBe(false)
    expect(sidebar.find('[data-testid="directory-nav-truncate"]').exists()).toBe(false)
  })

  it('hydrates overlay row titles and kinds from entity detail and filters by title', async () => {
    const processId = 'obj:01arz3ndektsv4rrffq69g5fae'
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), 'http://localhost')
      const path = decodeURIComponent(url.pathname)
      if (url.pathname === `/api/v1/overlays/${overlay.overlay_id}/graph-diff`) {
        return Response.json({
          nodes: [
            { entity_id: addedId, status: 'ADDED' },
            { entity_id: processId, status: 'ADDED' },
          ],
          edges: [],
          truncated: false,
          total_changed_entities: 2,
        })
      }
      if (path.includes('/entities/') && path.endsWith(addedId)) {
        return Response.json({
          object_kind: 'event',
          owner_space_path: space,
          visibility: 'INTERNAL',
          content_markdown: '# SEC filing event\n\nbody',
          base_version: 0,
        })
      }
      if (path.includes('/entities/') && path.endsWith(processId)) {
        return Response.json({
          object_kind: 'process_definition',
          owner_space_path: space,
          visibility: 'INTERNAL',
          content_markdown: '# Lease signing process\n\nbody',
          base_version: 0,
        })
      }
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    setActiveOverlay({ ...overlay })
    const sidebar = mountSidebar()
    await flushPromises()
    await flushPromises()

    const eventRow = sidebar.get(`[data-entity-id="${addedId}"]`)
    expect(eventRow.text()).toContain('SEC filing event')
    expect(eventRow.get('.dir-nav__glyph').classes()).toContain('is-event')
    expect(eventRow.get('.dir-nav__glyph').text()).toBe('⚡')
    expect(eventRow.get('.ov-mark.ov-add').text()).toBe('+')

    const processRow = sidebar.get(`[data-entity-id="${processId}"]`)
    expect(processRow.text()).toContain('Lease signing process')
    expect(processRow.get('.dir-nav__glyph').classes()).toContain('is-process-def')
    expect(processRow.get('.dir-nav__glyph').text()).toBe('◫')
    expect(processRow.get('.ov-mark.ov-add').text()).toBe('+')

    const filter = sidebar.get('[data-testid="directory-nav-filter"]')
    await filter.setValue('lease signing')
    expect(sidebar.find(`[data-entity-id="${processId}"]`).exists()).toBe(true)
    expect(sidebar.find(`[data-entity-id="${addedId}"]`).exists()).toBe(false)
    await filter.setValue('SEC filing')
    expect(sidebar.find(`[data-entity-id="${addedId}"]`).exists()).toBe(true)
    expect(sidebar.find(`[data-entity-id="${processId}"]`).exists()).toBe(false)
  })

  it('clears private overlay rows, toast and delayed data at a session boundary', async () => {
    const privateOverlay: OverlayMeta = { ...overlay, overlay_id: 'ov_qc009private', title: 'Private overlay' }
    let signedIn = false
    let diffCalls = 0
    const delayedDiff = deferred<Response>()
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://localhost')
      const method = init?.method ?? 'GET'
      const path = url.pathname
      const decodedPath = decodeURIComponent(path)
      if (path === '/api/v1/auth/session') {
        if (method === 'POST') signedIn = true
        if (method === 'DELETE') signedIn = false
        return Response.json({})
      }
      if (path === '/api/v1/catalog') return Response.json(catalog)
      if (path === '/api/v1/overlays') return Response.json(signedIn ? [privateOverlay] : [])
      if (!signedIn) {
        return Response.json({ code: 'NOT_FOUND', message: 'overlay not found' }, { status: 404 })
      }
      if (path === `/api/v1/overlays/${privateOverlay.overlay_id}`) return Response.json(privateOverlay)
      if (path === `/api/v1/overlays/${privateOverlay.overlay_id}/graph-diff`) {
        diffCalls++
        if (diffCalls <= 2) {
          return Response.json({
            nodes: [{ entity_id: addedId, status: 'ADDED' }],
            edges: [],
            truncated: false,
            total_changed_entities: 1,
          })
        }
        return delayedDiff.promise
      }
      if (decodedPath.includes('/entities/') && decodedPath.endsWith(addedId)) {
        return Response.json({
          object_kind: 'event',
          owner_space_path: space,
          visibility: 'INTERNAL',
          content_markdown: '# Existing filing',
          base_version: 0,
        })
      }
      if (method === 'PUT' && path === `/api/v1/overlays/${privateOverlay.overlay_id}/working`) {
        return Response.json({ staged: 2 })
      }
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    await establishBrowserSession({ identityId: 'user:alice', principalKind: 'USER', token: 'fixture-only' })
    const { wrapper } = await mountShell(`/graph?overlay=${privateOverlay.overlay_id}`)
    await flushPromises()
    await flushPromises()
    const row = `[data-entity-id="${addedId}"]`
    expect(wrapper.find(row).exists()).toBe(true)

    await wrapper.get('[data-testid="hud-create-object-btn"]').trigger('click')
    const modal = wrapper.getComponent(CreateObjectModal)
    await fillEvent(modal, 'Private new filing')
    await submit(modal)
    expect(wrapper.find('[data-testid="overlay-create-toast"]').exists()).toBe(true)
    expect(diffCalls).toBeGreaterThanOrEqual(3)

    await clearBrowserSession()
    await flushPromises()
    await flushPromises()
    expect(wrapper.find(row).exists()).toBe(false)
    expect(wrapper.find('[data-testid="overlay-create-toast"]').exists()).toBe(false)

    delayedDiff.resolve(Response.json({
      nodes: [{ entity_id: addedId, status: 'ADDED' }],
      edges: [],
      truncated: false,
      total_changed_entities: 1,
    }))
    await flushPromises()
    await flushPromises()
    expect(wrapper.find(row).exists()).toBe(false)
    expect(wrapper.find('[data-testid="overlay-create-toast"]').exists()).toBe(false)
  })

  it('closes an open overlay create modal at a session boundary', async () => {
    const privateOverlay: OverlayMeta = { ...overlay, overlay_id: 'ov_qc009modal', title: 'Private modal overlay' }
    let signedIn = false
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), 'http://localhost').pathname
      const method = init?.method ?? 'GET'
      if (path === '/api/v1/auth/session') {
        if (method === 'POST') signedIn = true
        if (method === 'DELETE') signedIn = false
        return Response.json({})
      }
      if (path === '/api/v1/catalog') return Response.json(catalog)
      if (path === '/api/v1/overlays') return Response.json(signedIn ? [privateOverlay] : [])
      if (!signedIn) {
        return Response.json({ code: 'NOT_FOUND', message: 'overlay not found' }, { status: 404 })
      }
      if (path === `/api/v1/overlays/${privateOverlay.overlay_id}`) return Response.json(privateOverlay)
      if (path.endsWith('/graph-diff')) {
        return Response.json({ nodes: [], edges: [], truncated: false, total_changed_entities: 0 })
      }
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    await establishBrowserSession({ identityId: 'user:alice', principalKind: 'USER', token: 'fixture-only' })
    const { wrapper } = await mountShell(`/graph?overlay=${privateOverlay.overlay_id}`)
    await wrapper.get('[data-testid="hud-create-object-btn"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="create-object-modal"]').exists()).toBe(true)

    await clearBrowserSession()
    await flushPromises()
    await flushPromises()
    expect(wrapper.find('[data-testid="create-object-modal"]').exists()).toBe(false)
    expect(overlayState.activeOverlay).toBeNull()
  })

  it('preserves overlay event attachment and entity auto-accept in the staged working ops', async () => {
    const reference = 'https://example.test/sec/filing.pdf'
    let eventBody: OverlayWorkingBody | undefined
    let entityBody: OverlayWorkingBody | undefined
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), 'http://localhost').pathname
      const method = init?.method ?? 'GET'
      if (path === '/api/v1/catalog') return Response.json(qcCatalog)
      if (path.endsWith('/graph-diff')) {
        return Response.json({ nodes: [], edges: [], truncated: false, total_changed_entities: 0 })
      }
      if (method === 'PUT' && path.endsWith('/working')) {
        const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
        if (eventBody === undefined) eventBody = body
        else entityBody = body
        return Response.json({ staged: 2 })
      }
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    const eventModal = await mountModal(overlay)
    await fillEvent(eventModal, 'SEC filing event')
    await eventModal.get('input[type="radio"][value="attachment"]').setValue(true)
    await eventModal.get('[data-testid="event-attachment-input"]').setValue(reference)
    await submit(eventModal)
    const eventDocs = eventBody?.ops?.find((op) => op.item?.kind === 'WIKI_DOC')
    expect(eventDocs?.item?.wiki_doc?.content_markdown).toContain('## 原始依据')
    expect(eventDocs?.item?.wiki_doc?.content_markdown).toContain(reference)

    const entityModal = await mountModal(overlay)
    await fillEntity(entityModal, 'Auto-accept overlay entity')
    await entityModal.get('[data-testid="auto-accept-links-toggle"]').trigger('click')
    await submit(entityModal)
    const entityReg = entityBody?.ops?.find((op) => op.item?.kind === 'ENTITY_REG')
    expect(entityReg?.item?.entity_reg?.auto_accept_links).toBe(true)
  })

  it('keeps evidence attachment and auto-accept controls in base Stage 7 payloads', async () => {
    const api = serveApi()
    const reference = 'https://example.test/base.pdf'
    const eventModal = await mountBaseModal()
    await fillEvent(eventModal)
    await eventModal.get('input[type="radio"][value="attachment"]').setValue(true)
    await eventModal.get('[data-testid="event-attachment-input"]').setValue(reference)
    await submit(eventModal)

    const entityModal = await mountBaseModal()
    await fillEntity(entityModal, 'Base auto-accept entity')
    await entityModal.get('[data-testid="auto-accept-links-toggle"]').trigger('click')
    await submit(entityModal)

    const writes = api.writes()
    expect(writes).toHaveLength(2)
    expect(writes[0]).toEqual(expect.objectContaining({
      method: 'PUT',
      path: '/api/v1/drafts',
      body: expect.objectContaining({ evidence_source: 'attachment', evidence_attachment: reference }),
    }))
    expect(writes[1]).toEqual(expect.objectContaining({
      method: 'PUT',
      path: '/api/v1/drafts',
      body: expect.objectContaining({ object_kind: 'entity', auto_accept_links: true }),
    }))
  })

  it('publishes the signed-in overlay list while fencing a delayed anonymous response', async () => {
    const anonList = deferred<Response>()
    const signedInList = deferred<Response>()
    let signedIn = false
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), 'http://localhost').pathname
      const method = init?.method ?? 'GET'
      if (path === '/api/v1/auth/session') {
        if (method === 'POST') signedIn = true
        return Response.json({})
      }
      if (path === '/api/v1/catalog') return Response.json(catalog)
      if (path === '/api/v1/overlays') return signedIn ? signedInList.promise : anonList.promise
      return Response.json({ code: 'NOT_FOUND', message: path }, { status: 404 })
    }))

    const { wrapper } = await mountShell(`/graph?space=${space}`)
    await flushPromises()
    await establishBrowserSession({ identityId: 'user:alice', principalKind: 'USER', token: 'fixture-only' })
    await flushPromises()

    signedInList.resolve(Response.json([overlay]))
    await flushPromises()
    await wrapper.get('[data-testid="overlay-switcher"]').trigger('click')
    expect(wrapper.find(`[data-testid="overlay-row-${overlay.overlay_id}"]`).exists()).toBe(true)

    anonList.resolve(Response.json([otherOverlay]))
    await flushPromises()
    expect(wrapper.find(`[data-testid="overlay-row-${overlay.overlay_id}"]`).exists()).toBe(true)
    expect(wrapper.find(`[data-testid="overlay-row-${otherOverlay.overlay_id}"]`).exists()).toBe(false)
  })

  it('preserves literal trailing hashes in overlay titles and strips valid ATX closing sequences', async () => {
    const csharpId = addedId
    const releaseId = 'obj:01arz3ndektsv4rrffq69g5faf'
    let puts = 0
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://localhost')
      const method = init?.method ?? 'GET'
      const decodedPath = decodeURIComponent(url.pathname)
      if (url.pathname === '/api/v1/catalog') {
        return Response.json({ workspace_id: 'ws_01', catalog: { spaces, entity_registry: {} } })
      }
      if (url.pathname === `/api/v1/overlays/${overlay.overlay_id}/graph-diff`) {
        return Response.json({
          nodes: [
            { entity_id: csharpId, status: 'ADDED' },
            { entity_id: releaseId, status: 'ADDED' },
          ],
          edges: [],
          truncated: false,
          total_changed_entities: 2,
        })
      }
      if (decodedPath.includes('/entities/') && decodedPath.endsWith(csharpId)) {
        return Response.json({
          object_kind: 'event',
          owner_space_path: space,
          visibility: 'INTERNAL',
          content_markdown: '# C#\n\n## 事件概要',
          base_markdown: '',
          base_version: 0,
          deleted: false,
        })
      }
      if (decodedPath.includes('/entities/') && decodedPath.endsWith(releaseId)) {
        return Response.json({
          object_kind: 'entity',
          owner_space_path: space,
          visibility: 'INTERNAL',
          content_markdown: '# Release ###\n\nbody',
          base_markdown: '',
          base_version: 0,
          deleted: false,
        })
      }
      if (method === 'PUT' && url.pathname === `/api/v1/overlays/${overlay.overlay_id}/working`) {
        puts++
        return Response.json({ staged: 2 })
      }
      return Response.json({ code: 'NOT_FOUND', message: decodedPath }, { status: 404 })
    }))

    const modal = await mountModal(overlay, newId)
    await fillEvent(modal, 'C#')
    await submit(modal)
    expect(puts).toBe(0)
    expectBlocked(modal, /重名|冲突|重复|已存在/)

    setActiveOverlay({ ...overlay })
    const sidebar = mountSidebar()
    await flushPromises()
    await flushPromises()
    expect(sidebar.get(`[data-entity-id="${csharpId}"] .dir-nav__entity-label`).text()).toBe('C#')
    expect(sidebar.get(`[data-entity-id="${releaseId}"] .dir-nav__entity-label`).text()).toBe('Release')
  })
})
