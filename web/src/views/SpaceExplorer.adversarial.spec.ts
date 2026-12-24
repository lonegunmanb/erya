import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, type VueWrapper } from '@vue/test-utils'
import { nextTick } from 'vue'
import {
  FakeSpaceApi,
  bareCatalog,
  makeCatalog,
  makeEntity,
  makeSpaceNode,
  mountExplorer,
} from './spaceExplorerHarness'

const wrappers: VueWrapper[] = []

afterEach(() => {
  for (const wrapper of wrappers.splice(0)) {
    wrapper.unmount()
  }
  localStorage.clear()
})

function mountTracked(api: FakeSpaceApi, options: { identity?: string; principalKind?: string; initialSpacePath?: string } = {}): VueWrapper {
  const wrapper = mountExplorer(api, options)
  wrappers.push(wrapper)
  return wrapper
}

async function pressKey(key: string, init: KeyboardEventInit = {}): Promise<void> {
  window.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, ...init }))
  await nextTick()
}

describe('SpaceExplorer adversarial', () => {
  it('blocks batch move when target or source governance is missing and never calls move API', async () => {
    const restricted = makeCatalog()
    const dest = (restricted as any).catalog.spaces['/org/dest']
    dest.package_visibility = 'PRIVATE'
    dest.vault_fence = true
    dest.user_grants = {}
    const blockedApi = new FakeSpaceApi(restricted)
    const blocked = mountTracked(blockedApi)
    await flushPromises()

    await blocked.find('[data-testid="entity-row-person:e1"]').trigger('click')
    await blocked.find('[data-testid="entity-row-person:e2"]').trigger('click', { ctrlKey: true })
    await pressKey('x', { ctrlKey: true })
    await blocked.find('[data-testid="space-node-/org/dest"]').trigger('click')
    await flushPromises()
    await pressKey('v', { ctrlKey: true })
    await nextTick()

    expect(blocked.find('[data-testid="move-guard"]').text()).toContain('你不是 /org/dest 的目录管理员')
    expect(blocked.find('[data-testid="move-guard"]').text()).toContain('同时拥有原目录和目标目录的管理权限')
    expect(blocked.find('[data-testid="move-confirm"]').attributes('disabled')).toBeDefined()
    await blocked.find('[data-testid="move-confirm"]').trigger('click')
    await flushPromises()
    expect(blockedApi.moveCalls).toHaveLength(0)
    blocked.unmount()

    const sourceCatalog = makeCatalog()
    ;(sourceCatalog as any).catalog.spaces['/org/dest'].user_grants['user:bob'] = 7
    const sourceApi = new FakeSpaceApi(sourceCatalog)
    const noSourceGovern = mountTracked(sourceApi, { identity: 'user:bob' })
    await flushPromises()
    await noSourceGovern.find('[data-testid="entity-row-person:e1"]').trigger('click')
    await pressKey('x', { ctrlKey: true })
    await noSourceGovern.find('[data-testid="space-node-/org/dest"]').trigger('click')
    await flushPromises()
    await pressKey('v', { ctrlKey: true })
    await nextTick()
    expect(noSourceGovern.find('[data-testid="move-guard"]').text()).toContain('你不是 /org/research 的目录管理员')
    expect(noSourceGovern.find('[data-testid="move-confirm"]').attributes('disabled')).toBeDefined()
    await noSourceGovern.find('[data-testid="move-confirm"]').trigger('click')
    await flushPromises()
    expect(sourceApi.moveCalls).toHaveLength(0)
  })

  it('keeps archived spaces out of the active tree and disables with-parents restore when ancestor governance is missing', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: {} }),
        '/org': makeSpaceNode('/org', { archived: true, user_grants: { 'user:alice': 7 } }),
        '/org/research': makeSpaceNode('/org/research', { archived: true, user_grants: { 'user:alice': 7 } }),
        '/safe': makeSpaceNode('/safe', { user_grants: { 'user:alice': 7 } }),
      },
      entity_registry: {
        'person:e1': makeEntity('person:e1', '/org/research', { archived: true, name: '张三' }),
      },
    })
    const api = new FakeSpaceApi(catalog)
    api.archiveItems = [
      { kind: 'ENTITY', id: 'person:e1', space_path: '/org/research', label: '张三', archived_at_seq: 3, archived_by: 'user:alice', archive_mode: 'CASCADE' },
    ]
    const wrapper = mountTracked(api, { initialSpacePath: '/' })
    await flushPromises()

    expect(wrapper.find('[data-testid="space-node-/"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="space-node-/safe"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="space-node-/org"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="space-node-/org/research"]').exists()).toBe(false)

    await wrapper.find('[data-testid="archive-bin-target"]').trigger('click')
    await flushPromises()
    await wrapper.find('[data-testid="bin-row-person:e1"]').trigger('click')
    await nextTick()

    expect(wrapper.find('[data-testid="restore-orphan-alert"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="restore-with-parents-radio"]').attributes('disabled')).toBeDefined()
    expect(wrapper.find('[data-testid="restore-with-parents-guard"]').text()).toBe(
      '你缺少上级目录的管理权限，请选择恢复到你有管理权的其他活跃目录',
    )
    expect(wrapper.find('[data-testid="restore-target-select"]').element).toHaveProperty('value', '/safe')
    expect(wrapper.find('[data-testid="restore-confirm"]').attributes('disabled')).toBeUndefined()
  })

  it('disables restore confirmation while a 409 path conflict still targets the original path', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:bob': 7 } }),
        '/org': makeSpaceNode('/org', { user_grants: { 'user:bob': 7 } }),
        '/org/research': makeSpaceNode('/org/research', { user_grants: { 'user:alice': 7 } }),
      },
      entity_registry: {
        'person:e1': makeEntity('person:e1', '/org/research', { archived: true, name: '张三' }),
      },
    })
    const api = new FakeSpaceApi(catalog, {
      restoreArchived: async () => {
        throw Object.assign(new Error('path conflict'), { code: 'PATH_CONFLICT', status: 409 })
      },
    })
    api.archiveItems = [
      { kind: 'ENTITY', id: 'person:e1', space_path: '/org/research', label: '张三', archived_at_seq: 3, archived_by: 'user:alice', archive_mode: 'DIRECT' },
    ]
    const wrapper = mountTracked(api, { initialSpacePath: '/org/research' })
    await flushPromises()

    await wrapper.find('[data-testid="archive-bin-target"]').trigger('click')
    await flushPromises()
    await wrapper.find('[data-testid="bin-row-person:e1"]').trigger('click')
    await nextTick()
    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="restore-conflict-alert"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="restore-target-select"]').element).toHaveProperty('value', '/org/research')
    expect(wrapper.find('[data-testid="restore-confirm"]').attributes('disabled')).toBeDefined()
    expect(api.restoreCalls).toHaveLength(1)
  })

  it('never renders developer jargon or physical purge actions across all tabs, bin, and restore preview', async () => {
    const catalog = makeCatalog()
    ;(catalog as any).catalog.spaces['/org/research'].archived = true
    const api = new FakeSpaceApi(catalog)
    api.archiveItems = [
      { kind: 'SPACE', id: '/org/research', space_path: '/org/research', label: '研究目录', archived_at_seq: 2, archived_by: 'user:alice', archive_mode: 'CASCADE' },
      { kind: 'ENTITY', id: 'person:e1', space_path: '/org/research', label: '张三', archived_at_seq: 3, archived_by: 'user:alice', archive_mode: 'CASCADE' },
      { kind: 'CLAIM', id: 'claim:1', space_path: '/org/research', label: '事实记录', archived_at_seq: 4, archived_by: 'user:alice', archive_mode: 'DIRECT' },
    ]
    const wrapper = mountTracked(api, { initialSpacePath: '/org' })
    await flushPromises()

    const jargon = /PeerLink|WITHDRAWN|PermGovern|VaultFence|PENDING_SOURCE|PENDING_TARGET|POST \/api\/v1|静默复活|握手|哑对象/
    for (const tab of ['entities', 'claims', 'humans', 'agents', 'settings']) {
      await wrapper.find(`[data-testid="tab-${tab}"]`).trigger('click')
      await flushPromises()
      expect(wrapper.text()).not.toMatch(jargon)
    }

    await wrapper.find('[data-testid="archive-bin-target"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).not.toMatch(jargon)
    expect(wrapper.text()).not.toContain('静默')
    expect(wrapper.findAll('button').filter((button) => /清空|永久删除|彻底清除/.test(button.text()))).toHaveLength(0)
    expect(wrapper.find('[data-testid="bin-no-purge-note"]').text()).toContain('不提供彻底清除')

    await wrapper.find('[data-testid="bin-row-person:e1"]').trigger('click')
    await nextTick()
    expect(wrapper.text()).not.toMatch(jargon)
    expect(wrapper.find('[data-testid="restore-links-warning"]').text()).toContain('不会自动重新连上')
    expect(wrapper.text()).not.toMatch(/自动复活|悄悄恢复/)
  })

  it('surfaces archive API failures without dismissing the confirmation pane', async () => {
    const api = new FakeSpaceApi(makeCatalog(), {
      archiveSpace: async () => {
        throw Object.assign(new Error('denied'), { code: 'PERMISSION_DENIED', status: 403 })
      },
    })
    const wrapper = mountTracked(api, { initialSpacePath: '/org' })
    await flushPromises()

    await wrapper.find('[data-testid="archive-space-button"]').trigger('click')
    await flushPromises()
    await wrapper.find('[data-testid="archive-confirm-input"]').setValue('/org')
    await nextTick()
    await wrapper.find('[data-testid="archive-confirm-submit"]').trigger('click')
    await flushPromises()

    expect(api.archiveSpaceCalls).toHaveLength(1)
    expect(wrapper.find('[data-testid="archive-confirm-pane"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="archive-error"]').text()).toBe('缺少目录管理权限')
  })
})
