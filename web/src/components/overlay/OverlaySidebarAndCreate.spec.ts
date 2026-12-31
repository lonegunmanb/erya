import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import App from '../../App.vue'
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
    props: { open: true, previewEntityId, defaultSpacePath: otherSpace },
    // Pass the parent binding through Vue; it becomes a prop when Slice 099 lands.
    attrs: { activeOverlay },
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

async function fillEvent(modal: Pick<VueWrapper, 'get'>, eventName = name) {
  await modal.get('[data-testid="kind-card-entity"]').trigger('click')
  const eventCard = modal.get('[data-testid="kind-card-event"]')
  await eventCard.trigger('click')
  expect(eventCard.attributes('aria-pressed')).toBe('true')
  await modal.get('[data-testid="create-object-name"]').setValue(eventName)
  await modal.get('[data-testid="event-effective-at-input"]').setValue('2026-12-29T09:45')
  await modal.get('[data-testid="vis-opt-INTERNAL"]').trigger('click')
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
  setSharedCatalog(null)
})
enableAutoUnmount(afterEach)
afterEach(() => {
  resetOverlayState()
  resetWorkspaceState()
  setSharedCatalog(null)
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

// The pending rows were run red against the real components before being skipped.
// Remove the skips when the corresponding Slice 099 behavior lands.
describe('Slice 099: fused directory sidebar and overlay object creation', () => {
  it.skip('sidebar_fetches_graph_diff_merges_entities_and_keeps_create_space_intact', async () => {
    const api = serveApi()
    setActiveOverlay({ ...overlay })
    const sidebar = mountSidebar()
    await flushPromises()

    // PENDING_IMPL: bounded graph-diff drives the badges and the truncation notice.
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

  it.skip('refreshes the diff for revision, working count and overlay ID changes, then clears overlay rows on exit', async () => {
    const api = serveApi()
    setActiveOverlay({ ...overlay })
    const sidebar = mountSidebar()
    await flushPromises()
    // PENDING_IMPL: reload the diff on each independent store change.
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

  it.skip('create_object_modal_in_overlay_mode_writes_exact_working_ops', async () => {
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

    // PENDING_IMPL: send only the two working ops; POST /entities and Stage 7 drafts are forbidden.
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
    expect(overlayState.workingCount).toBeGreaterThan(overlay.working_item_count!)
    expect(modal.emitted('created')).toBeUndefined()
    expect(modal.emitted('created-in-overlay')).toEqual([[{
      overlay_id: overlay.overlay_id, entity_id: newId, name, object_kind: 'event', space_path: space,
    }]])
  })

  it.skip.each(['graph', 'wiki', 'spaces'] as const)('routes a successful overlay creation from /%s', async (origin) => {
    const api = serveApi()
    const start = `/${origin}?overlay=${overlay.overlay_id}&space=${encodeURIComponent(space)}`
    const { wrapper, router } = await mountShell(start)
    const push = vi.spyOn(router, 'push')
    const replace = vi.spyOn(router, 'replace')
    const sidebar = wrapper.getComponent(DirectoryNavSidebar)
    const modal = wrapper.getComponent(CreateObjectModal)
    expect(overlayState.activeOverlayId).toBe(overlay.overlay_id)
    expect(modal.find('[role="dialog"]').exists()).toBe(false)
    // PENDING_IMPL: wire the sidebar and HUD to the locked modal, then route from its result.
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

  it.skip.each(['APPLIED', 'DISCARDED'])('blocks terminal overlay %s locally', async (status) => {
    const api = serveApi()
    const modal = await mountModal({ ...overlay, status })
    await fillEvent(modal)
    await submit(modal)

    // PENDING_IMPL: a terminal overlay must reject the valid form before any mutation.
    expect(api.writes()).toEqual([])
    expectBlocked(modal, /只读|归档|新建描图/)
  })

  it.skip.each([
    { status: 400, code: 'INVALID_WIKI_SYNTAX', message: '第 3 行：Wiki 标记无效' },
    { status: 409, code: 'OVERLAY_TERMINAL', message: '此描图纸已终结，请退出只读归档' },
  ])('retains the form on HTTP $status $code without a base write', async (workingError) => {
    const api = serveApi({ workingError })
    const modal = await mountModal(overlay)
    await fillEvent(modal)
    await submit(modal)

    // PENDING_IMPL: display the server rejection inline and keep the entered values.
    expect(api.writes()).toEqual([expect.objectContaining({ method: 'PUT', path: workingUrl })])
    expectBlocked(modal, workingError.message)
    expect(modal.get<HTMLInputElement>('[data-testid="create-object-name"]').element.value).toBe(name)
  })

  it.skip.each([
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

    // PENDING_IMPL: check the catalog and active diff before sending a write.
    expect(api.writes()).toEqual([])
    expectBlocked(modal, /重名|冲突|重复|已存在|已被占用/)
    if (previewId === addedId) {
      expect(api.diffs()).not.toHaveLength(0)
      expect(sidebar.get(`[data-entity-id="${addedId}"]`).isVisible()).toBe(true)
    }
  })
})
