import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, type VueWrapper } from '@vue/test-utils'
import { nextTick } from 'vue'
import {
  FakeSpaceApi,
  bareCatalog,
  makeEntity,
  makeSpaceNode,
  mountExplorer,
} from './spaceExplorerHarness'
import { resetSessionState, sessionState } from '../api/session'
import type { ArchivedCatalogItem } from '../api/spaceApi'

const wrappers: VueWrapper[] = []

afterEach(() => {
  for (const wrapper of wrappers.splice(0)) {
    wrapper.unmount()
  }
  resetSessionState()
  localStorage.clear()
})

function mountTracked(
  api: FakeSpaceApi,
  options: {
    identity?: string
    principalKind?: string
    initialSpacePath?: string
    authenticated?: boolean
  } = {},
): VueWrapper {
  const wrapper = mountExplorer(api, options)
  wrappers.push(wrapper)
  return wrapper
}

function deferred<T>() {
  let resolve!: (value: T | PromiseLike<T>) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

async function pressKey(key: string, init: KeyboardEventInit = {}): Promise<void> {
  window.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, ...init }))
  await nextTick()
}

function archivedItem(overrides: Partial<ArchivedCatalogItem> & { kind: ArchivedCatalogItem['kind']; id: string }): ArchivedCatalogItem {
  return {
    label: overrides.id,
    space_path: overrides.id,
    archive_batch_id: 'batch-1',
    archived_at_seq: 1,
    archived_by: 'user:alice',
    archive_mode: 'CASCADE',
    ...overrides,
  } as ArchivedCatalogItem
}

describe('SpaceExplorerView QC regressions', () => {
  it('QC-001 scopes data to the authenticated session epoch and clears on sign-out', async () => {
    const aliceCatalog = bareCatalog({
      spaces: { '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }) },
      entity_registry: { 'alice:e': makeEntity('alice:e', '/', { name: 'Alice Entity' }) },
    })
    const bobCatalog = bareCatalog({
      spaces: { '/': makeSpaceNode('/', { user_grants: { 'user:bob': 7 } }) },
      entity_registry: { 'bob:e': makeEntity('bob:e', '/', { name: 'Bob Entity' }) },
    })
    const alicePending = deferred<typeof aliceCatalog>()
    const bobPending = deferred<typeof bobCatalog>()
    const aliceLate = deferred<typeof aliceCatalog>()
    const pending = [alicePending, bobPending, aliceLate]
    const api = new FakeSpaceApi(aliceCatalog, {})
    api.handlers.getCatalog = () => {
      const next = pending.shift()
      return next ? next.promise : Promise.resolve(bobCatalog)
    }

    const wrapper = mountTracked(api, { authenticated: false, initialSpacePath: '/' })
    await flushPromises()
    expect(api.getCatalogCalls).toBe(0)

    sessionState.authenticated = true
    sessionState.identityId = 'user:alice'
    sessionState.principalKind = 'USER'
    sessionState.epoch += 1
    await nextTick()
    await flushPromises()
    expect(api.getCatalogCalls).toBe(1)

    alicePending.resolve(aliceCatalog)
    await flushPromises()
    expect(wrapper.find('[data-testid="entity-row-alice:e"]').exists()).toBe(true)
    await wrapper.find('[data-testid="entity-row-alice:e"]').trigger('click')
    expect(wrapper.find('[data-testid="entity-selection-summary"]').text()).toContain('已选 1')

    sessionState.identityId = 'user:bob'
    sessionState.epoch += 1
    await nextTick()
    await flushPromises()
    expect(api.getCatalogCalls).toBe(2)

    bobPending.resolve(bobCatalog)
    await flushPromises()
    expect(wrapper.find('[data-testid="entity-row-bob:e"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="entity-row-alice:e"]').exists()).toBe(false)

    // Start an Alice request, then switch to Bob while Alice's response is still pending.
    sessionState.identityId = 'user:alice'
    sessionState.epoch += 1
    await nextTick()
    await flushPromises()
    expect(api.getCatalogCalls).toBe(3)

    sessionState.identityId = 'user:bob'
    sessionState.epoch += 1
    await nextTick()
    await flushPromises()
    expect(api.getCatalogCalls).toBe(4)

    // A late Alice response must be discarded after the session switched to Bob.
    aliceLate.resolve(aliceCatalog)
    await flushPromises()
    expect(wrapper.find('[data-testid="entity-row-bob:e"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="entity-row-alice:e"]').exists()).toBe(false)

    await wrapper.find('[data-testid="entity-row-bob:e"]').trigger('click')
    expect(wrapper.find('[data-testid="entity-selection-summary"]').text()).toContain('已选 1')

    resetSessionState()
    await nextTick()
    await flushPromises()
    expect(wrapper.find('[data-testid="entity-row-bob:e"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="space-node-/"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="entity-selection-summary"]').text()).toContain('已选 0')
  })

  it('QC-002 resolves fence-local grants, blocks readable-but-ungoverned fenced targets, and reports effective human grants', async () => {
    const fenceCatalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/fence': makeSpaceNode('/fence', { vault_fence: true, user_grants: { 'user:alice': 7 } }),
        '/fence/sub': makeSpaceNode('/fence/sub', { user_grants: {} }),
        '/dest': makeSpaceNode('/dest', { user_grants: { 'user:alice': 7 } }),
      },
      entity_registry: { 'person:f1': makeEntity('person:f1', '/fence/sub') },
    })
    const api = new FakeSpaceApi(fenceCatalog)
    const wrapper = mountTracked(api, { initialSpacePath: '/fence/sub' })
    await flushPromises()

    await wrapper.find('[data-testid="entity-row-person:f1"]').trigger('click')
    await pressKey('x', { ctrlKey: true })
    await wrapper.find('[data-testid="space-node-/dest"]').trigger('click')
    await flushPromises()
    await pressKey('v', { ctrlKey: true })
    await nextTick()
    expect(wrapper.find('[data-testid="move-preview"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="move-confirm"]').attributes('disabled')).toBeUndefined()
    await wrapper.find('[data-testid="move-confirm"]').trigger('click')
    await flushPromises()
    expect(api.moveCalls).toEqual([
      { entity_id: 'person:f1', from_space_path: '/fence/sub', to_space_path: '/dest' },
    ])

    const fencedDestCatalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/src': makeSpaceNode('/src', { user_grants: { 'user:alice': 7 } }),
        '/fenced': makeSpaceNode('/fenced', { vault_fence: true, user_grants: { 'user:alice': 1 } }),
      },
      entity_registry: { 'person:s1': makeEntity('person:s1', '/src') },
    })
    const fencedApi = new FakeSpaceApi(fencedDestCatalog)
    const fencedWrapper = mountTracked(fencedApi, { initialSpacePath: '/src' })
    await flushPromises()
    await fencedWrapper.find('[data-testid="entity-row-person:s1"]').trigger('click')
    await pressKey('x', { ctrlKey: true })
    await fencedWrapper.find('[data-testid="space-node-/fenced"]').trigger('click')
    await flushPromises()
    await pressKey('v', { ctrlKey: true })
    await nextTick()
    expect(fencedWrapper.find('[data-testid="move-preview"]').exists()).toBe(true)
    expect(fencedWrapper.find('[data-testid="move-confirm"]').attributes('disabled')).toBeDefined()
    await fencedWrapper.find('[data-testid="move-confirm"]').trigger('click')
    await flushPromises()
    expect(fencedApi.moveCalls).toHaveLength(0)

    const humanCatalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: {} }),
        '/org': makeSpaceNode('/org', { user_grants: { 'user:alice': 4 } }),
        '/org/sub': makeSpaceNode('/org/sub', { user_grants: { 'user:alice': 1 } }),
      },
    })
    const humanApi = new FakeSpaceApi(humanCatalog)
    const humanWrapper = mountTracked(humanApi, { initialSpacePath: '/org/sub' })
    await flushPromises()
    await humanWrapper.find('[data-testid="tab-humans"]').trigger('click')
    await nextTick()
    const row = humanWrapper.find('[data-testid="human-row-user:alice"]')
    expect(row.exists()).toBe(true)
    expect(row.text()).toContain('可管理')
    expect(row.text()).toContain('本目录直授（含继承权限）')
  })

  it('QC-003 keeps partial move results after navigation/Escape and retries only failed items', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/src': makeSpaceNode('/src', { user_grants: { 'user:alice': 7 } }),
        '/dst': makeSpaceNode('/dst', { user_grants: { 'user:alice': 7 } }),
      },
      entity_registry: {
        'person:a': makeEntity('person:a', '/src'),
        'person:b': makeEntity('person:b', '/src'),
      },
    })
    const api = new FakeSpaceApi(catalog)
    const firstMove = deferred<unknown>()
    let call = 0
    api.handlers.moveEntity = async () => {
      call += 1
      if (call === 1) return firstMove.promise
      const err = new Error('目标目录刚刚被修改') as Error & { code?: string }
      err.code = 'CONFLICT'
      throw err
    }
    const wrapper = mountTracked(api, { initialSpacePath: '/src' })
    await flushPromises()

    await wrapper.find('[data-testid="entity-row-person:a"]').trigger('click')
    await wrapper.find('[data-testid="entity-row-person:b"]').trigger('click', { ctrlKey: true })
    await pressKey('x', { ctrlKey: true })
    await wrapper.find('[data-testid="space-node-/dst"]').trigger('click')
    await flushPromises()
    await pressKey('v', { ctrlKey: true })
    await nextTick()
    await wrapper.find('[data-testid="move-confirm"]').trigger('click')
    await nextTick()

    await pressKey('Escape')
    await wrapper.find('[data-testid="space-node-/src"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="move-partial-result"]').exists()).toBe(false)

    firstMove.resolve({ accepted: true })
    await flushPromises()

    expect(wrapper.find('[data-testid="move-partial-result"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="move-succeeded-list"]').text()).toContain('person:a')
    expect(wrapper.find('[data-testid="move-failed-list"]').text()).toContain('person:b')
    expect(wrapper.find('[data-testid="move-confirm"]').text()).toContain('重试失败项 1 个实体')

    await wrapper.find('[data-testid="move-confirm"]').trigger('click')
    await flushPromises()
    expect(api.moveCalls.map((item) => item.entity_id)).toEqual(['person:a', 'person:b', 'person:b'])
  })

  it('QC-004 sends allowed_prefixes on ceiling edit/mount and blocks unsafe trimmed edits', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/a': makeSpaceNode('/a', { user_grants: { 'user:alice': 7, 'agent:helper': 7 } }),
      },
      agent_ceilings: {
        'agent:helper': { agent_id: 'agent:helper', max_perm: 7, allowed_prefixes: ['/a', '/b'] },
      },
      allowed_prefixes: ['/'],
    })
    const api = new FakeSpaceApi(catalog)
    const wrapper = mountTracked(api, { initialSpacePath: '/a' })
    await flushPromises()
    await wrapper.find('[data-testid="tab-agents"]').trigger('click')
    await nextTick()

    const select = wrapper.find('[data-testid="agent-ceiling-select-agent:helper"]')
    await select.setValue('1')
    await wrapper.find('[data-testid="agent-save-agent:helper"]').trigger('click')
    await flushPromises()
    expect(api.setAgentCeilingCalls).toEqual([
      { agent_id: 'agent:helper', max_perm: 1, allowed_prefixes: ['/a', '/b'] },
    ])

    await wrapper.find('[data-testid="agent-mount-id"]').setValue('agent:new')
    await wrapper.find('[data-testid="agent-mount-submit"]').trigger('click')
    await flushPromises()
    expect(api.setAgentCeilingCalls[1]).toEqual({
      agent_id: 'agent:new',
      max_perm: 3,
      allowed_prefixes: ['/a'],
    })

    // Caller-trimmed catalog scope cannot prove the full existing scope: block edit.
    api.catalog.allowed_prefixes = ['/a']
    await wrapper.find('[data-testid="agent-save-agent:helper"]').trigger('click')
    await flushPromises()
    expect(api.setAgentCeilingCalls).toHaveLength(2)
    expect(wrapper.find('[data-testid="explorer-notice"]').text()).toContain('已阻止修改')
  })

  it('QC-005 separates agent scope, ceiling and inherited effective permissions', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/a': makeSpaceNode('/a', { user_grants: { 'user:alice': 7, 'agent:helper': 7 } }),
        '/a/sub': makeSpaceNode('/a/sub', { explicit_agent_mode: 'READ_ONLY', user_grants: { 'user:alice': 7 } }),
        '/b': makeSpaceNode('/b', { user_grants: { 'user:alice': 7 } }),
      },
      agent_ceilings: {
        'agent:helper': { agent_id: 'agent:helper', max_perm: 7, allowed_prefixes: ['/a'] },
      },
    })
    const api = new FakeSpaceApi(catalog)
    const wrapper = mountTracked(api, { initialSpacePath: '/a/sub' })
    await flushPromises()
    await wrapper.find('[data-testid="tab-agents"]').trigger('click')
    await nextTick()
    const row = wrapper.find('[data-testid="agent-row-agent:helper"]')
    expect(row.exists()).toBe(true)
    expect(row.find('[data-testid="agent-scope"]').text()).toBe('/a')
    expect(row.find('[data-testid="agent-effective-permission"]').text()).toBe('只读')

    await wrapper.find('[data-testid="space-node-/b"]').trigger('click')
    await flushPromises()
    const unrelated = wrapper.find('[data-testid="agent-row-agent:helper"]')
    expect(unrelated.exists()).toBe(true)
    expect(unrelated.attributes('data-mounted-here')).toBe('false')
    expect(unrelated.find('[data-testid="agent-not-mounted"]').exists()).toBe(true)
    expect(unrelated.find('[data-testid="agent-effective-permission"]').text()).toBe('无权限')
  })

  it('QC-006 decodes real claim wire shape, resolves non-scalar mentions, links provenance and lists active relations', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/org/research': makeSpaceNode('/org/research', { user_grants: { 'user:alice': 7 } }),
        '/target': makeSpaceNode('/target', { user_grants: { 'user:alice': 7 } }),
      },
      entity_registry: {
        'entity:alpha': makeEntity('entity:alpha', '/org/research', { name: 'Alpha' }),
        'entity:beta': makeEntity('entity:beta', '/target', { name: 'Beta' }),
        '项目': makeEntity('项目', '/org/research', { name: '不应解析' }),
      },
      peer_links: {
        'link:to-target': {
          link_id: 'link:to-target',
          source_entity_id: 'entity:alpha',
          target_entity_id: 'entity:beta',
          source_space_path: '/org/research',
          target_space_path: '/target',
          status: 'ACTIVE',
        },
        'link:revoked': {
          link_id: 'link:revoked',
          source_entity_id: 'entity:alpha',
          target_entity_id: 'entity:beta',
          source_space_path: '/org/research',
          target_space_path: '/target',
          status: 'REVOKED',
        },
      },
    })
    const api = new FakeSpaceApi(catalog)
    api.claims = [
      {
        id: 'claim-alpha',
        obs_id: 'obs:1',
        predicate: 'Lead',
        arg_mention_ids: ['entity:alpha', '项目'],
        scalar_arg_indexes: [1],
        polarity: 'POSITIVE',
        space_path: '/org/research',
      } as any,
    ]
    const wrapper = mountTracked(api, { initialSpacePath: '/org/research' })
    await flushPromises()
    await wrapper.find('[data-testid="tab-claims"]').trigger('click')
    await flushPromises()

    const claimRow = wrapper.find('[data-testid="claim-row-0"]')
    expect(claimRow.exists()).toBe(true)
    expect(claimRow.text()).toContain('Lead')
    expect(claimRow.text()).toContain('Alpha，项目')
    expect(claimRow.text()).not.toContain('不应解析')
    const trace = wrapper.find('[data-testid="claim-trace-0"]')
    expect(trace.exists()).toBe(true)
    expect(trace.attributes('href')).toBe('/wiki/entity%3Aalpha')

    expect(wrapper.find('[data-testid="relation-row-0"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="relation-row-0"]').text()).toContain('Alpha')
    expect(wrapper.find('[data-testid="relation-row-0"]').text()).toContain('Beta')
    expect(wrapper.find('[data-testid="relation-row-0"]').text()).toContain('/target')
    expect(wrapper.find('[data-testid="relation-row-1"]').exists()).toBe(false)
  })

  it('QC-007 counts subtree claims, evidence-origin links and claim membership, and gates pending/failed impact', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/p': makeSpaceNode('/p', { user_grants: { 'user:alice': 7 } }),
        '/p/child': makeSpaceNode('/p/child', { user_grants: { 'user:alice': 7 } }),
        '/ext': makeSpaceNode('/ext', { user_grants: { 'user:alice': 7 } }),
      },
      entity_registry: {
        'p1': makeEntity('p1', '/p'),
        'p2': makeEntity('p2', '/p/child'),
        'ext1': makeEntity('ext1', '/ext'),
        'ext2': makeEntity('ext2', '/ext'),
      },
      peer_links: {
        'link:inside': {
          link_id: 'link:inside',
          source_entity_id: 'p1',
          target_entity_id: 'p2',
          source_space_path: '/p',
          target_space_path: '/p/child',
          status: 'ACTIVE',
        },
        'link:evidence': {
          link_id: 'link:evidence',
          source_entity_id: 'ext1',
          target_entity_id: 'ext2',
          source_space_path: '/ext',
          target_space_path: '/ext',
          evidence_origin_space: '/p/child',
          status: 'ACTIVE',
        },
      },
    })
    const api = new FakeSpaceApi(catalog)
    api.claims = [
      {
        id: 'claim-child',
        obs_id: 'obs:child',
        predicate: 'Evidence',
        arg_mention_ids: ['p2', '项目'],
        scalar_arg_indexes: [1],
        polarity: 'POSITIVE',
        space_path: '/p/child',
      } as any,
    ]
    const wrapper = mountTracked(api, { initialSpacePath: '/p' })
    await flushPromises()
    await wrapper.find('[data-testid="archive-space-button"]').trigger('click')
    await flushPromises()
    const impact = wrapper.find('[data-testid="archive-impact"]')
    expect(impact.attributes('data-impact-loading')).toBe('false')
    expect(impact.attributes('data-impact-incomplete')).toBe('false')
    expect(impact.text()).toContain('1 条事实记录')
    expect(impact.text()).toContain('2 条外部关联')

    const entityCatalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/p': makeSpaceNode('/p', { user_grants: { 'user:alice': 7 } }),
      },
      entity_registry: {
        'A': makeEntity('A', '/p'),
        'B': makeEntity('B', '/p'),
      },
    })
    const entityApi = new FakeSpaceApi(entityCatalog)
    entityApi.claims = [
      {
        id: 'claim-ab',
        obs_id: 'obs:ab',
        predicate: 'Rel',
        arg_mention_ids: ['A', 'B'],
        scalar_arg_indexes: [],
        polarity: 'POSITIVE',
        space_path: '/p',
      } as any,
    ]
    const entityWrapper = mountTracked(entityApi, { initialSpacePath: '/p' })
    await flushPromises()
    await entityWrapper.find('[data-testid="entity-row-B"]').trigger('click')
    await entityWrapper.find('[data-testid="entity-archive-button"]').trigger('click')
    await flushPromises()
    expect(entityWrapper.find('[data-testid="archive-impact"]').text()).toContain('1 条事实记录')

    const pendingCatalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/p': makeSpaceNode('/p', { user_grants: { 'user:alice': 7 } }),
      },
    })
    const pendingApi = new FakeSpaceApi(pendingCatalog)
    const pending = deferred<any>()
    pendingApi.handlers.querySpace = () => pending.promise
    const pendingWrapper = mountTracked(pendingApi, { initialSpacePath: '/p' })
    await flushPromises()
    await pendingWrapper.find('[data-testid="archive-space-button"]').trigger('click')
    await nextTick()
    await pendingWrapper.find('[data-testid="archive-confirm-input"]').setValue('/p')
    await pendingWrapper.find('[data-testid="archive-reason-input"]').setValue('清理')
    expect(pendingWrapper.find('[data-testid="archive-impact-loading"]').exists()).toBe(true)
    expect(pendingWrapper.find('[data-testid="archive-impact"]').text()).not.toContain('0 条事实记录')
    expect(pendingWrapper.find('[data-testid="archive-confirm-submit"]').attributes('disabled')).toBeDefined()

    pending.reject(new Error('投影失败'))
    await flushPromises()
    expect(pendingWrapper.find('[data-testid="archive-impact-incomplete"]').exists()).toBe(true)
    expect(pendingWrapper.find('[data-testid="archive-impact"]').text()).toContain('无法确认精确数量')
    expect(pendingWrapper.find('[data-testid="archive-confirm-submit"]').attributes('disabled')).toBeDefined()
  })

  it('QC-008 restores archived origins using catalog plus bin metadata and gates with-parents on active parent governance', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/team': makeSpaceNode('/team', { user_grants: { 'user:alice': 7 } }),
      },
    })
    const api = new FakeSpaceApi(catalog)
    api.archiveItems = [
      archivedItem({ kind: 'SPACE', id: '/team/old', space_path: '/team/old', archive_batch_id: 'b1', archived_at_seq: 1 }),
      archivedItem({ kind: 'ENTITY', id: 'person:old', label: 'Old Entity', space_path: '/team/old', archive_batch_id: 'b1', archived_at_seq: 1 }),
    ]
    const wrapper = mountTracked(api, { initialSpacePath: '/' })
    await flushPromises()
    await wrapper.find('[data-testid="archive-bin-target"]').trigger('click')
    await flushPromises()

    await wrapper.find('[data-testid="bin-row-/team/old"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="restore-original-radio"]').attributes('disabled')).toBeUndefined()
    expect(wrapper.find('[data-testid="restore-confirm"]').attributes('disabled')).toBeUndefined()
    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()
    expect(api.restoreCalls[0]).toEqual({
      kind: 'SPACE',
      id: '/team/old',
      restore_local_claims: true,
    })

    await wrapper.find('[data-testid="bin-row-person:old"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="restore-orphan-alert"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="restore-with-parents-radio"]').attributes('disabled')).toBeUndefined()
    expect(wrapper.find('[data-testid="restore-redirect-radio"]').exists()).toBe(true)

    await wrapper.find('[data-testid="restore-with-parents-radio"]').trigger('change')
    await nextTick()
    expect(wrapper.find('[data-testid="restore-confirm"]').attributes('disabled')).toBeUndefined()
    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()
    expect(api.restoreCalls[1]).toEqual({
      kind: 'ENTITY',
      id: 'person:old',
      with_parents: true,
      restore_local_claims: true,
    })

    await wrapper.find('[data-testid="bin-row-person:old"]').trigger('click')
    await nextTick()
    await wrapper.find('[data-testid="restore-redirect-radio"]').trigger('change')
    await nextTick()
    await wrapper.find('[data-testid="restore-target-select"]').setValue('/team')
    await nextTick()
    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()
    expect(api.restoreCalls[2]).toEqual({
      kind: 'ENTITY',
      id: 'person:old',
      to_space_path: '/team',
      restore_local_claims: true,
    })

    const restrictedCatalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/team': makeSpaceNode('/team', { vault_fence: true, user_grants: { 'user:alice': 1 } }),
      },
    })
    const restrictedApi = new FakeSpaceApi(restrictedCatalog)
    restrictedApi.archiveItems = [
      archivedItem({ kind: 'SPACE', id: '/team/old', space_path: '/team/old', archive_batch_id: 'b1', archived_at_seq: 1 }),
      archivedItem({ kind: 'ENTITY', id: 'person:old', label: 'Old Entity', space_path: '/team/old', archive_batch_id: 'b1', archived_at_seq: 1 }),
    ]
    const restrictedWrapper = mountTracked(restrictedApi, { initialSpacePath: '/' })
    await flushPromises()
    await restrictedWrapper.find('[data-testid="archive-bin-target"]').trigger('click')
    await flushPromises()
    await restrictedWrapper.find('[data-testid="bin-row-person:old"]').trigger('click')
    await nextTick()
    expect(restrictedWrapper.find('[data-testid="restore-with-parents-radio"]').attributes('disabled')).toBeDefined()
    expect(restrictedWrapper.find('[data-testid="restore-with-parents-guard"]').exists()).toBe(true)
  })

  it('QC-009 keeps SPACE path conflicts visible without redirect submission while ENTITY conflicts retry to /safe', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/reports': makeSpaceNode('/reports', { user_grants: { 'user:alice': 7 } }),
        '/safe': makeSpaceNode('/safe', { user_grants: { 'user:alice': 7 } }),
      },
      entity_registry: { 'person:r': makeEntity('person:r', '/reports') },
    })
    const api = new FakeSpaceApi(catalog)
    api.archiveItems = [
      archivedItem({ kind: 'SPACE', id: '/reports', space_path: '/reports', archive_batch_id: 'old-batch', archived_at_seq: 1 }),
      archivedItem({ kind: 'ENTITY', id: 'person:r', label: 'Report Entity', space_path: '/reports', archive_batch_id: 'old-batch', archived_at_seq: 1 }),
    ]
    api.handlers.restoreArchived = async (req) => {
      if (req.kind === 'SPACE' || !req.to_space_path) {
        const err = new Error('原路径冲突') as Error & { code?: string }
        err.code = 'PATH_CONFLICT'
        throw err
      }
      return { accepted: true }
    }
    const wrapper = mountTracked(api, { initialSpacePath: '/' })
    await flushPromises()
    await wrapper.find('[data-testid="archive-bin-target"]').trigger('click')
    await flushPromises()

    await wrapper.find('[data-testid="bin-row-/reports"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="restore-redirect-radio"]').exists()).toBe(false)
    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()
    expect(api.restoreCalls).toHaveLength(1)
    expect(wrapper.find('[data-testid="restore-conflict-alert"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="restore-space-conflict-guidance"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="restore-redirect-radio"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="restore-confirm"]').attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()
    expect(api.restoreCalls).toHaveLength(1)

    await wrapper.find('[data-testid="bin-row-person:r"]').trigger('click')
    await nextTick()
    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()
    expect(api.restoreCalls).toHaveLength(2)
    expect(wrapper.find('[data-testid="restore-conflict-alert"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="restore-redirect-radio"]').exists()).toBe(true)
    await wrapper.find('[data-testid="restore-target-select"]').setValue('/safe')
    await nextTick()
    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()
    expect(api.restoreCalls[2]).toEqual({
      kind: 'ENTITY',
      id: 'person:r',
      to_space_path: '/safe',
      restore_local_claims: true,
    })
  })

  it('QC-010 uses the validated right-pane plan for toolbar restore and refreshes/reports partial multi-restore', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/safe': makeSpaceNode('/safe', { user_grants: { 'user:alice': 7 } }),
      },
    })
    const api = new FakeSpaceApi(catalog)
    api.archiveItems = [
      archivedItem({ kind: 'SPACE', id: '/old', space_path: '/old', archive_batch_id: 'b0', archived_at_seq: 0 }),
      archivedItem({ kind: 'ENTITY', id: 'person:orphan', label: 'Orphan', space_path: '/old', archive_batch_id: 'b0', archived_at_seq: 1 }),
    ]
    const wrapper = mountTracked(api, { initialSpacePath: '/' })
    await flushPromises()
    await wrapper.find('[data-testid="archive-bin-target"]').trigger('click')
    await flushPromises()

    await wrapper.find('[data-testid="bin-row-person:orphan"]').trigger('click')
    await nextTick()
    const select = wrapper.find('[data-testid="restore-target-select"]')
    expect(select.exists()).toBe(true)
    expect((select.element as HTMLSelectElement).value).toBe('/')
    await select.setValue('/safe')
    await wrapper.find('[data-testid="restore-local-claims"]').setValue(false)
    await nextTick()
    await wrapper.find('[data-testid="bin-restore-selected"]').trigger('click')
    await flushPromises()
    expect(api.restoreCalls[0]).toEqual({
      kind: 'ENTITY',
      id: 'person:orphan',
      to_space_path: '/safe',
      restore_local_claims: false,
    })

    const multiCatalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/team': makeSpaceNode('/team', { user_grants: { 'user:alice': 7 } }),
      },
      entity_registry: {
        'person:one': makeEntity('person:one', '/team'),
        'person:two': makeEntity('person:two', '/team'),
      },
    })
    const multiApi = new FakeSpaceApi(multiCatalog)
    multiApi.archiveItems = [
      archivedItem({ kind: 'ENTITY', id: 'person:one', label: 'One', space_path: '/team', archive_batch_id: 'b1', archived_at_seq: 1 }),
      archivedItem({ kind: 'ENTITY', id: 'person:two', label: 'Two', space_path: '/team', archive_batch_id: 'b1', archived_at_seq: 2 }),
    ]
    multiApi.handlers.restoreArchived = async (req) => {
      if (req.id === 'person:two') {
        const err = new Error('原路径冲突') as Error & { code?: string }
        err.code = 'PATH_CONFLICT'
        throw err
      }
      multiApi.archiveItems = multiApi.archiveItems.filter(
        (item) => !(item.kind === req.kind && item.id === req.id),
      )
      return { accepted: true }
    }
    const multiWrapper = mountTracked(multiApi, { initialSpacePath: '/team' })
    await flushPromises()
    await multiWrapper.find('[data-testid="archive-bin-target"]').trigger('click')
    await flushPromises()
    await multiWrapper.find('[data-testid="bin-checkbox-person:one"]').trigger('click')
    await multiWrapper.find('[data-testid="bin-checkbox-person:two"]').trigger('click')
    await nextTick()
    await multiWrapper.find('[data-testid="bin-restore-selected"]').trigger('click')
    await nextTick()
    expect(multiWrapper.find('[data-testid="multi-restore-review"]').exists()).toBe(true)
    await multiWrapper.find('[data-testid="multi-restore-confirm"]').trigger('click')
    await flushPromises()

    expect(multiApi.restoreCalls.map((item) => item.id)).toEqual(['person:one', 'person:two'])
    expect(multiWrapper.find('[data-testid="bin-row-person:one"]').exists()).toBe(false)
    expect(multiWrapper.find('[data-testid="bin-row-person:two"]').exists()).toBe(true)
    expect(multiWrapper.find('[data-testid="multi-restore-outcome"]').text()).toContain('成功 1 项，失败 1 项')
    expect(
      multiWrapper.find('[data-testid="multi-restore-plan-ENTITY|person:two|/team|b1"]').exists(),
    ).toBe(true)

    await multiWrapper.find('[data-testid="multi-restore-confirm"]').trigger('click')
    await flushPromises()
    expect(multiApi.restoreCalls.map((item) => item.id)).toEqual(['person:one', 'person:two', 'person:two'])
  })

  it('QC-012 discards stale claims, archive impact and bin search responses', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/a': makeSpaceNode('/a', { user_grants: { 'user:alice': 7 } }),
        '/b': makeSpaceNode('/b', { user_grants: { 'user:alice': 7 } }),
        '/p': makeSpaceNode('/p', { user_grants: { 'user:alice': 7 } }),
        '/q': makeSpaceNode('/q', { user_grants: { 'user:alice': 7 } }),
      },
      entity_registry: { 'b1': makeEntity('b1', '/b') },
    })
    const api = new FakeSpaceApi(catalog)
    const claimA = deferred<any>()
    const claimB = deferred<any>()
    api.handlers.querySpace = (req) => {
      if (req.space_path === '/a') return claimA.promise
      if (req.space_path === '/b') return claimB.promise
      return Promise.resolve({ claims: [], total: 0, has_more: false })
    }
    const wrapper = mountTracked(api, { initialSpacePath: '/a' })
    await flushPromises()
    await wrapper.find('[data-testid="tab-claims"]').trigger('click')
    await nextTick()
    await wrapper.find('[data-testid="space-node-/b"]').trigger('click')
    await flushPromises()

    claimB.resolve({
      claims: [
        { id: 'claim-b', obs_id: 'o1', predicate: 'B', arg_mention_ids: ['b1'], scalar_arg_indexes: [], polarity: 'POSITIVE' },
      ],
      total: 1,
      has_more: false,
    })
    await flushPromises()
    claimA.resolve({
      claims: [
        { id: 'claim-a', obs_id: 'o2', predicate: 'A', arg_mention_ids: ['a1'], scalar_arg_indexes: [], polarity: 'POSITIVE' },
      ],
      total: 1,
      has_more: false,
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="current-space-path"]').text()).toBe('/b')
    expect(wrapper.find('[data-testid="claims-table"]').text()).toContain('B')
    expect(wrapper.find('[data-testid="claims-table"]').text()).not.toContain('A')

    const impactP = deferred<any>()
    const impactQ = deferred<any>()
    const impactApi = new FakeSpaceApi(catalog)
    impactApi.handlers.querySpace = (req) => {
      if (req.space_path === '/p') return impactP.promise
      if (req.space_path === '/q') return impactQ.promise
      return Promise.resolve({ claims: [], total: 0, has_more: false })
    }
    const impactWrapper = mountTracked(impactApi, { initialSpacePath: '/p' })
    await flushPromises()
    await impactWrapper.find('[data-testid="archive-space-button"]').trigger('click')
    await nextTick()
    await impactWrapper.find('[data-testid="archive-cancel"]').trigger('click')
    await nextTick()
    await impactWrapper.find('[data-testid="space-node-/q"]').trigger('click')
    await flushPromises()
    await impactWrapper.find('[data-testid="archive-space-button"]').trigger('click')
    await nextTick()

    impactQ.resolve({
      claims: [{ id: 'q1', obs_id: 'o', predicate: 'Q', arg_mention_ids: ['x'], scalar_arg_indexes: [], polarity: 'POSITIVE' }],
      total: 1,
      has_more: false,
    })
    await flushPromises()
    impactP.resolve({
      claims: [
        { id: 'p1', obs_id: 'o', predicate: 'P', arg_mention_ids: ['y'], scalar_arg_indexes: [], polarity: 'POSITIVE' },
        { id: 'p2', obs_id: 'o', predicate: 'P2', arg_mention_ids: ['z'], scalar_arg_indexes: [], polarity: 'POSITIVE' },
      ],
      total: 2,
      has_more: false,
    })
    await flushPromises()
    expect(impactWrapper.find('[data-testid="archive-confirm-pane"]').text()).toContain('/q')
    expect(impactWrapper.find('[data-testid="archive-impact"]').text()).toContain('0 条事实记录')

    const oldSearch = deferred<any>()
    const newSearch = deferred<any>()
    const binApi = new FakeSpaceApi(catalog)
    binApi.archiveItems = [
      archivedItem({ kind: 'ENTITY', id: 'person:old', label: 'Old Row', space_path: '/a', archive_batch_id: 'b1', archived_at_seq: 1 }),
      archivedItem({ kind: 'ENTITY', id: 'person:new', label: 'New Row', space_path: '/b', archive_batch_id: 'b2', archived_at_seq: 2 }),
    ]
    binApi.handlers.listArchiveBin = (query) => {
      if (query.q === 'old') return oldSearch.promise
      if (query.q === 'new') return newSearch.promise
      return Promise.resolve({ items: binApi.archiveItems })
    }
    const binWrapper = mountTracked(binApi, { initialSpacePath: '/' })
    await flushPromises()
    await binWrapper.find('[data-testid="archive-bin-target"]').trigger('click')
    await flushPromises()
    await binWrapper.find('[data-testid="bin-search-input"]').setValue('old')
    await binWrapper.find('[data-testid="bin-search-submit"]').trigger('click')
    await nextTick()
    await binWrapper.find('[data-testid="bin-search-input"]').setValue('new')
    await binWrapper.find('[data-testid="bin-search-submit"]').trigger('click')
    await nextTick()

    newSearch.resolve({ items: [binApi.archiveItems[1]] })
    await flushPromises()
    oldSearch.resolve({ items: [binApi.archiveItems[0]] })
    await flushPromises()
    expect((binWrapper.find('[data-testid="bin-search-input"]').element as HTMLInputElement).value).toBe('new')
    expect(binWrapper.find('[data-testid="bin-row-person:new"]').exists()).toBe(true)
    expect(binWrapper.find('[data-testid="bin-row-person:old"]').exists()).toBe(false)
  })

  it('QC-013 keys duplicate archived directory batches independently and disables unaddressable restore', async () => {
    const catalog = bareCatalog({
      spaces: { '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }) },
    })
    const api = new FakeSpaceApi(catalog)
    api.archiveItems = [
      archivedItem({ kind: 'SPACE', id: '/reports', space_path: '/reports', archive_batch_id: 'batch-old', archived_at_seq: 1 }),
      archivedItem({ kind: 'SPACE', id: '/reports', space_path: '/reports', archive_batch_id: 'batch-new', archived_at_seq: 2 }),
    ]
    const wrapper = mountTracked(api, { initialSpacePath: '/' })
    await flushPromises()
    await wrapper.find('[data-testid="archive-bin-target"]').trigger('click')
    await flushPromises()

    const rows = wrapper.findAll('[data-testid="bin-row-/reports"]')
    expect(rows).toHaveLength(2)
    expect(rows[0].attributes('data-unaddressable')).toBe('true')
    expect(rows[1].attributes('data-unaddressable')).toBe('false')

    await rows[0].trigger('click')
    await nextTick()
    expect(wrapper.findAll('[data-testid="bin-row-/reports"]')[0].classes()).toContain('bin-row--selected')
    expect(wrapper.findAll('[data-testid="bin-row-/reports"]')[1].classes()).not.toContain('bin-row--selected')
    expect(wrapper.find('[data-testid="restore-confirm"]').attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()
    expect(api.restoreCalls).toHaveLength(0)

    await wrapper.findAll('[data-testid="bin-row-/reports"]')[1].trigger('click')
    await nextTick()
    expect(wrapper.findAll('[data-testid="bin-row-/reports"]')[1].classes()).toContain('bin-row--selected')
    expect(wrapper.findAll('[data-testid="bin-row-/reports"]')[0].classes()).not.toContain('bin-row--selected')
    expect(wrapper.find('[data-testid="restore-confirm"]').attributes('disabled')).toBeUndefined()
    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()
    expect(api.restoreCalls).toHaveLength(1)
    expect(api.restoreCalls[0]).toEqual({ kind: 'SPACE', id: '/reports', restore_local_claims: true })
  })

  it('QC-014 counts only post-move external redacted links and distinguishes normal/private drop hover', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/src': makeSpaceNode('/src', { user_grants: { 'user:alice': 7 } }),
        '/dest': makeSpaceNode('/dest', { package_visibility: 'PRIVATE', user_grants: { 'user:alice': 7 } }),
        '/external': makeSpaceNode('/external', { user_grants: { 'user:alice': 7 } }),
      },
      entity_registry: {
        'person:a': makeEntity('person:a', '/src', { name: 'A' }),
        'person:b': makeEntity('person:b', '/dest', { name: 'B' }),
        'person:c': makeEntity('person:c', '/external', { name: 'C' }),
      },
      peer_links: {
        'link:internal': {
          link_id: 'link:internal',
          source_entity_id: 'person:a',
          target_entity_id: 'person:b',
          source_space_path: '/src',
          target_space_path: '/dest',
          status: 'ACTIVE',
        },
        'link:external': {
          link_id: 'link:external',
          source_entity_id: 'person:a',
          target_entity_id: 'person:c',
          source_space_path: '/src',
          target_space_path: '/external',
          status: 'ACTIVE',
        },
        'link:revoked': {
          link_id: 'link:revoked',
          source_entity_id: 'person:a',
          target_entity_id: 'person:c',
          source_space_path: '/src',
          target_space_path: '/external',
          status: 'REVOKED',
        },
      },
    })
    const api = new FakeSpaceApi(catalog)
    const wrapper = mountTracked(api, { initialSpacePath: '/src' })
    await flushPromises()

    await wrapper.find('[data-testid="entity-row-person:a"]').trigger('click')
    await wrapper.find('[data-testid="entity-row-person:a"]').trigger('dragstart')
    await wrapper.find('[data-testid="space-node-/dest"]').trigger('dragenter')
    await nextTick()
    expect(wrapper.find('[data-testid="space-node-/dest"]').attributes('data-drop-hover')).toBe('private')
    expect(wrapper.find('[data-testid="tree-drop-hint"]').text()).toContain('私有目录')
    await wrapper.find('[data-testid="space-node-/dest"]').trigger('dragleave')
    await nextTick()
    expect(wrapper.find('[data-testid="space-node-/dest"]').attributes('data-drop-hover')).toBe('')

    await wrapper.find('[data-testid="space-node-/external"]').trigger('dragenter')
    await nextTick()
    expect(wrapper.find('[data-testid="space-node-/external"]').attributes('data-drop-hover')).toBe('normal')
    expect(wrapper.find('[data-testid="tree-drop-hint"]').text()).toBe('移入此目录')
    await wrapper.find('[data-testid="space-node-/external"]').trigger('dragleave')
    await nextTick()

    await wrapper.find('[data-testid="space-node-/dest"]').trigger('dragenter')
    await nextTick()
    await wrapper.find('[data-testid="space-node-/dest"]').trigger('drop')
    await nextTick()
    expect(wrapper.find('[data-testid="space-node-/dest"]').attributes('data-drop-hover')).toBe('')
    expect(wrapper.find('[data-testid="move-preview"]').exists()).toBe(true)
    const alert = wrapper.find('[data-testid="move-private-alert"]')
    expect(alert.exists()).toBe(true)
    expect(alert.text()).toContain('1 条跨目录关联')
  })
})
