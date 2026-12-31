import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, type VueWrapper } from '@vue/test-utils'
import { nextTick } from 'vue'
import SpaceSettingsPanel from '../components/space/SpaceSettingsPanel.vue'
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

describe('SpaceExplorerView', () => {
  it('supports desktop multi-select, Ctrl+X/Ctrl+V, sequential move, and drag-drop privacy redaction', async () => {
    const api = new FakeSpaceApi(makeCatalog())
    const wrapper = mountTracked(api)
    await flushPromises()

    expect(wrapper.find('[data-testid="current-space-path"]').text()).toBe('/org/research')
    expect(wrapper.findAll('[data-testid^="entity-row-"]')).toHaveLength(3)
    expect(wrapper.find('[data-testid="entity-selection-summary"]').text()).toContain('已选 0 / 3')

    await pressKey('a', { ctrlKey: true })
    expect(wrapper.find('[data-testid="entity-selection-summary"]').text()).toContain('已选 3 / 3')
    await pressKey('Escape')
    expect(wrapper.find('[data-testid="entity-selection-summary"]').text()).toContain('已选 0 / 3')

    await wrapper.find('[data-testid="entity-row-person:e1"]').trigger('click')
    await wrapper.find('[data-testid="entity-row-person:e2"]').trigger('click', { ctrlKey: true })
    expect(wrapper.find('[data-testid="entity-selection-summary"]').text()).toContain('已选 2 / 3')

    await pressKey('x', { ctrlKey: true })
    expect(wrapper.find('[data-testid="clipboard-banner"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="clipboard-banner"]').text()).toContain('剪切 2 个实体')

    await wrapper.find('[data-testid="space-node-/org/dest"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="clipboard-banner"]').exists()).toBe(true)
    await wrapper.find('[data-testid="entity-paste-button"]').trigger('click')
    await nextTick()

    expect(wrapper.find('[data-testid="move-preview"]').exists()).toBe(true)
    expect(api.moveCalls).toHaveLength(0)
    expect(wrapper.find('[data-testid="move-confirm"]').attributes('disabled')).toBeUndefined()
    await wrapper.find('[data-testid="move-confirm"]').trigger('click')
    await flushPromises()

    expect(api.moveCalls).toEqual([
      { entity_id: 'person:e1', from_space_path: '/org/research', to_space_path: '/org/dest' },
      { entity_id: 'person:e2', from_space_path: '/org/research', to_space_path: '/org/dest' },
    ])
    expect(wrapper.find('[data-testid="move-preview"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="explorer-notice"]').text()).toContain('已成功移动 2 个实体到 /org/dest')

    await wrapper.find('[data-testid="space-node-/org/research"]').trigger('click')
    await flushPromises()
    await wrapper.find('[data-testid="entity-row-person:e1"]').trigger('dragstart')
    await wrapper.find('[data-testid="space-node-/org/private"]').trigger('drop')
    await nextTick()

    const redaction = wrapper.find('[data-testid="move-private-alert"]')
    expect(redaction.exists()).toBe(true)
    expect(redaction.classes()).toContain('move-preview__redaction')
    expect(redaction.text()).toContain('移入后其他部门无权查看这 1 个实体')
    expect(redaction.text()).toContain('1 条跨目录关联')
    expect(redaction.text()).toContain('[无权查看]')

    await wrapper.find('[data-testid="move-confirm"]').trigger('click')
    await flushPromises()
    expect(api.moveCalls).toHaveLength(3)
    expect(api.moveCalls[2]).toEqual({
      entity_id: 'person:e1',
      from_space_path: '/org/research',
      to_space_path: '/org/private',
    })
  })

  it('reports partial move failures clearly while continuing sequential processing', async () => {
    const api = new FakeSpaceApi(makeCatalog(), {
      moveEntity: async (req) => {
        if (req.entity_id === 'person:e2') {
          throw Object.assign(new Error('permission denied'), { code: 'PERMISSION_DENIED', status: 403 })
        }
        return { accepted: true }
      },
    })
    const wrapper = mountTracked(api)
    await flushPromises()

    await wrapper.find('[data-testid="entity-row-person:e1"]').trigger('click')
    await wrapper.find('[data-testid="entity-row-person:e2"]').trigger('click', { ctrlKey: true })
    await pressKey('x', { ctrlKey: true })
    await wrapper.find('[data-testid="space-node-/org/dest"]').trigger('click')
    await flushPromises()
    await pressKey('v', { ctrlKey: true })
    await nextTick()
    await wrapper.find('[data-testid="move-confirm"]').trigger('click')
    await flushPromises()

    expect(api.moveCalls).toHaveLength(2)
    expect(wrapper.find('[data-testid="move-preview"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="move-partial-result"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="move-partial-summary"]').text()).toContain('成功 1 项 / 失败 1 项')
    expect(wrapper.find('[data-testid="move-succeeded-list"]').text()).toContain('person:e1')
    expect(wrapper.find('[data-testid="move-failed-list"]').text()).toContain('person:e2')
    expect(wrapper.find('[data-testid="move-failure-reason"]').text()).toContain('缺少目录管理权限')
    expect(wrapper.find('[data-testid="explorer-notice"]').text()).toContain('失败 1 项')
  })

  it('archives a space only after exact path confirmation and blocks root archive', async () => {
    const api = new FakeSpaceApi(makeCatalog())
    const wrapper = mountTracked(api, { initialSpacePath: '/org/research' })
    await flushPromises()

    await wrapper.find('[data-testid="archive-space-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="archive-confirm-pane"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="archive-impact"]').text()).toContain('3 个实体')
    expect(wrapper.find('[data-testid="archive-impact"]').text()).toContain('1 条外部关联')

    const submit = wrapper.find('[data-testid="archive-confirm-submit"]')
    expect(submit.attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="archive-confirm-input"]').setValue('/org')
    await nextTick()
    expect(wrapper.find('[data-testid="archive-path-mismatch"]').exists()).toBe(true)
    expect(submit.attributes('disabled')).toBeDefined()

    await wrapper.find('[data-testid="archive-confirm-input"]').setValue('/org/research')
    await nextTick()
    expect(wrapper.find('[data-testid="archive-path-mismatch"]').exists()).toBe(false)
    expect(submit.attributes('disabled')).toBeUndefined()
    expect(wrapper.find('[data-testid="archive-reason-input"]').element).toHaveProperty('value', '目录归档停用')

    await submit.trigger('click')
    await flushPromises()
    expect(api.archiveSpaceCalls).toEqual([
      { space_path: '/org/research', confirm_path: '/org/research', reason: '目录归档停用' },
    ])
    expect(wrapper.find('[data-testid="archive-confirm-pane"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="explorer-notice"]').text()).toContain('已移入归档回收站')

    await wrapper.find('[data-testid="space-node-/"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="archive-space-button"]').attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="archive-space-button"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="archive-confirm-pane"]').exists()).toBe(false)
    expect(api.archiveSpaceCalls).toHaveLength(1)
  })

  it('archives selected entities by dropping them onto the pinned recycle bin', async () => {
    const api = new FakeSpaceApi(makeCatalog())
    const wrapper = mountTracked(api)
    await flushPromises()

    expect(wrapper.find('[data-testid="archive-bin-target"]').text()).toContain('归档回收站 (0)')
    await wrapper.find('[data-testid="entity-row-person:e1"]').trigger('click')
    await wrapper.find('[data-testid="entity-row-person:e2"]').trigger('click', { ctrlKey: true })
    await wrapper.find('[data-testid="entity-row-person:e2"]').trigger('dragstart')
    await wrapper.find('[data-testid="archive-bin-target"]').trigger('drop')
    await flushPromises()

    expect(wrapper.find('[data-testid="archive-confirm-pane"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="archive-confirm-pane"]').text()).toContain('即将停用 2 个实体')
    expect(wrapper.find('[data-testid="archive-impact"]').text()).toContain('2 个实体')
    await wrapper.find('[data-testid="archive-confirm-submit"]').trigger('click')
    await flushPromises()

    expect(api.archiveEntitiesCalls).toEqual([
      { space_path: '/org/research', entity_ids: ['person:e1', 'person:e2'], reason: '实体归档停用' },
    ])
    expect(wrapper.find('[data-testid="explorer-notice"]').text()).toContain('已归档停用 2 个实体')
  })

  it('renders the 4-tab recycle bin with 5 columns, no inline restore buttons, and restore preview options', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/org': makeSpaceNode('/org', { archived: true, user_grants: { 'user:alice': 7 } }),
        '/org/research': makeSpaceNode('/org/research', { archived: true, user_grants: { 'user:alice': 7 } }),
        '/safe': makeSpaceNode('/safe', { user_grants: { 'user:alice': 7 } }),
        '/secret': makeSpaceNode('/secret', {
          package_visibility: 'PRIVATE',
          vault_fence: true,
          user_grants: { 'user:alice': 7 },
        }),
        '/ungoverned': makeSpaceNode('/ungoverned', {
          package_visibility: 'PRIVATE',
          vault_fence: true,
          user_grants: { 'user:bob': 7 },
        }),
      },
      entity_registry: {
        'person:e1': makeEntity('person:e1', '/org/research', { archived: true, name: '张三' }),
      },
      peer_links: {
        'link:revoked': {
          link_id: 'link:revoked',
          source_entity_id: 'person:e1',
          target_entity_id: 'person:e9',
          source_space_path: '/org/research',
          target_space_path: '/safe',
          status: 'REVOKED',
        },
      },
    })
    const api = new FakeSpaceApi(catalog)
    api.archiveItems = [
      { kind: 'SPACE', id: '/org/research', space_path: '/org/research', label: '研究目录', archived_at_seq: 8, archived_by: 'user:alice', archive_mode: 'CASCADE' },
      { kind: 'ENTITY', id: 'person:e1', space_path: '/org/research', label: '张三', archived_at_seq: 9, archived_by: 'user:alice', archive_mode: 'CASCADE' },
      { kind: 'CLAIM', id: 'claim:1', space_path: '/org/research', label: '事实记录', archived_at_seq: 7, archived_by: 'user:alice', archive_mode: 'DIRECT' },
    ]
    const wrapper = mountTracked(api, { initialSpacePath: '/' })
    await flushPromises()

    expect(wrapper.find('[data-testid="space-node-/org/research"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="archive-bin-target"]').text()).toContain('归档回收站 (3)')
    await wrapper.find('[data-testid="archive-bin-target"]').trigger('click')
    await flushPromises()

    expect(wrapper.findAll('[data-testid="archive-bin-grid"] thead th')).toHaveLength(5)
    expect(wrapper.findAll('[data-testid="archive-bin-grid"] tbody tr')).toHaveLength(3)
    expect(wrapper.findAll('[data-testid="archive-bin-grid"] tbody button')).toHaveLength(0)
    expect(wrapper.findAll('[data-testid^="bin-tab-"]')).toHaveLength(4)
    expect(wrapper.findAll('button').filter((button) => /清空|永久删除/.test(button.text()))).toHaveLength(0)
    expect(wrapper.find('[data-testid="bin-no-purge-note"]').text()).toContain('不提供彻底清除')

    await wrapper.find('[data-testid="bin-tab-ENTITY"]').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('[data-testid="archive-bin-grid"] tbody tr')).toHaveLength(1)
    await wrapper.find('[data-testid="bin-tab-ALL"]').trigger('click')
    await flushPromises()

    await wrapper.find('[data-testid="bin-search-input"]').setValue('张三')
    await wrapper.find('[data-testid="bin-search-submit"]').trigger('click')
    await flushPromises()
    expect(api.listBinCalls[api.listBinCalls.length - 1]).toMatchObject({ q: '张三' })
    expect(wrapper.findAll('[data-testid="archive-bin-grid"] tbody tr')).toHaveLength(1)
    await wrapper.find('[data-testid="bin-search-input"]').setValue('')
    await wrapper.find('[data-testid="bin-search-submit"]').trigger('click')
    await flushPromises()

    await wrapper.find('[data-testid="bin-row-person:e1"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="restore-preview"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="restore-orphan-alert"]').text()).toContain('当前已停用')
    expect(wrapper.find('[data-testid="restore-links-warning"]').text()).toContain('1 条外部关联不会自动重新连上')
    expect(wrapper.find('[data-testid="restore-links-warning"]').text()).toContain('需要对方目录管理员重新确认')

    const options = wrapper.findAll('[data-testid="restore-target-select"] option')
    const optionValues = options.map((option) => (option.element as HTMLOptionElement).value)
    expect(optionValues).toEqual(['/', '/safe', '/secret'])
    expect(optionValues).not.toContain('/ungoverned')

    await wrapper.find('[data-testid="restore-target-select"]').setValue('/secret')
    await nextTick()
    expect(wrapper.find('[data-testid="restore-private-alert"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="restore-private-alert"]').text()).toContain('[无权查看]')

    await wrapper.find('[data-testid="restore-target-select"]').setValue('/safe')
    await nextTick()
    expect(wrapper.find('[data-testid="restore-private-alert"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="restore-local-claims"]').element).toHaveProperty('checked', true)
    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()
    expect(api.restoreCalls[0]).toEqual({
      kind: 'ENTITY',
      id: 'person:e1',
      to_space_path: '/safe',
      restore_local_claims: true,
    })

    await wrapper.find('[data-testid="bin-row-person:e1"]').trigger('click')
    await nextTick()
    await wrapper.find('[data-testid="restore-with-parents-radio"]').setValue(true)
    await nextTick()
    expect(wrapper.find('[data-testid="restore-target-select"]').exists()).toBe(false)
    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()
    expect(api.restoreCalls[1]).toEqual({
      kind: 'ENTITY',
      id: 'person:e1',
      with_parents: true,
      restore_local_claims: true,
    })
  })

  it('handles 409 PATH_CONFLICT by switching to an alternate governed space and lets retry succeed', async () => {
    const catalog = bareCatalog({
      spaces: {
        '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
        '/org': makeSpaceNode('/org', { user_grants: { 'user:alice': 7 } }),
        '/org/research': makeSpaceNode('/org/research', { user_grants: { 'user:alice': 7 } }),
        '/safe': makeSpaceNode('/safe', { user_grants: { 'user:alice': 7 } }),
      },
      entity_registry: {
        'person:e1': makeEntity('person:e1', '/org/research', { archived: true, name: '张三' }),
      },
    })
    let attempts = 0
    const api = new FakeSpaceApi(catalog, {
      restoreArchived: async () => {
        attempts += 1
        if (attempts === 1) {
          throw Object.assign(new Error('path conflict'), { code: 'PATH_CONFLICT', status: 409 })
        }
        return { accepted: true }
      },
    })
    api.archiveItems = [
      { kind: 'ENTITY', id: 'person:e1', space_path: '/org/research', label: '张三', archived_at_seq: 9, archived_by: 'user:alice', archive_mode: 'DIRECT' },
    ]
    const wrapper = mountTracked(api, { initialSpacePath: '/' })
    await flushPromises()

    await wrapper.find('[data-testid="archive-bin-target"]').trigger('click')
    await flushPromises()
    await wrapper.find('[data-testid="bin-row-person:e1"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="restore-original-radio"]').element).toHaveProperty('checked', true)
    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="restore-conflict-alert"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="restore-conflict-alert"]').text()).toContain('原路径已存在同名活跃目录')
    expect(wrapper.find('[data-testid="restore-target-select"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="restore-target-select"]').element).toHaveProperty('value', '/')
    expect(wrapper.find('[data-testid="restore-confirm"]').attributes('disabled')).toBeUndefined()

    await wrapper.find('[data-testid="restore-confirm"]').trigger('click')
    await flushPromises()
    expect(api.restoreCalls).toEqual([
      { kind: 'ENTITY', id: 'person:e1', restore_local_claims: true },
      { kind: 'ENTITY', id: 'person:e1', to_space_path: '/', restore_local_claims: true },
    ])
  })

  it('renders all 7 center tabs including overlays, claims pagination, permissions, and reused settings panel', async () => {
    const api = new FakeSpaceApi(makeCatalog())
    api.claims = Array.from({ length: 25 }, (_, index) => ({
      id: `claim:${index}`,
      obs_id: `obs:${index}`,
      predicate: 'Lead',
      arg_mention_ids: ['person:e1', '项目'],
      scalar_arg_indexes: [1],
      polarity: 'POSITIVE',
    }))
    const wrapper = mountTracked(api)
    await flushPromises()

    expect(wrapper.findAll('[data-testid^="tab-"]').map((tab) => tab.text())).toEqual([
      '⬡ 实体列表',
      '◇ 声明与关系',
      'λ 推理规则',
      '◫ 描图纸 (0)',
      '■ 人类用户权限',
      '▲ AI 助手权限',
      '⚙ 目录设置',
    ])

    await wrapper.find('[data-testid="tab-claims"]').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('[data-testid^="claim-row-"]')).toHaveLength(20)
    expect(wrapper.find('[data-testid="claim-trace-0"]').attributes('href')).toBe('/wiki/person%3Ae1')
    await wrapper.find('[data-testid="claims-next"]').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('[data-testid^="claim-row-"]')).toHaveLength(5)
    expect(api.queryCalls[api.queryCalls.length - 1]).toMatchObject({ offset: 20, limit: 20 })

    await wrapper.find('[data-testid="tab-humans"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="human-row-user:direct"]').text()).toContain('本目录直授')
    expect(wrapper.find('[data-testid="human-row-user:inherited"]').text()).toContain('自上级目录继承')

    await wrapper.find('[data-testid="space-node-/org/private"]').trigger('click')
    await flushPromises()
    const blocked = wrapper.find('[data-testid="human-row-user:vaulted"]')
    expect(blocked.classes()).toContain('member-row--blocked')
    expect(blocked.text()).toContain('🔒 被私有隔离拦截（不可继承）')

    await wrapper.find('[data-testid="tab-agents"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="agent-row-agent:helper"]').exists()).toBe(true)
    await wrapper.find('[data-testid="space-node-/org/readonly"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="agent-row-agent:helper"]').text()).toContain('只读')
    await wrapper.find('[data-testid="agent-ceiling-select-agent:helper"]').setValue('1')
    await wrapper.find('[data-testid="agent-save-agent:helper"]').trigger('click')
    await flushPromises()
    expect(api.setAgentCeilingCalls[0]).toEqual({
      agent_id: 'agent:helper',
      max_perm: 1,
      allowed_prefixes: ['/'],
    })

    await wrapper.find('[data-testid="tab-settings"]').trigger('click')
    await flushPromises()
    expect(wrapper.findComponent(SpaceSettingsPanel).exists()).toBe(true)
    expect(wrapper.find('[data-testid="space-settings-panel"]').exists()).toBe(true)
  })
})
