import { mount, type VueWrapper } from '@vue/test-utils'
import SpaceExplorerView from './SpaceExplorerView.vue'
import { resetSessionState, sessionState } from '../api/session'
import type {
  ArchiveBinResp,
  ArchiveEntitiesReq,
  ArchiveKind,
  ArchiveSpaceReq,
  ArchivedCatalogItem,
  GrantPermissionReq,
  MoveEntityReq,
  RestoreArchivedReq,
  SetAgentCeilingReq,
  SetAgentModeReq,
  SetImportsReq,
  SetVaultFenceReq,
  SpaceExplorerApi,
  SpaceVisibilityReq,
} from '../api/spaceApi'
import type { CatalogResp, QuerySpaceResp, SpaceQueryRequest } from '../api/wiki'

export interface FakeApiHandlers {
  getCatalog?: (options?: { signal?: AbortSignal }) => Promise<CatalogResp>
  moveEntity?: (req: MoveEntityReq) => Promise<unknown>
  archiveSpace?: (req: ArchiveSpaceReq) => Promise<unknown>
  archiveEntities?: (req: ArchiveEntitiesReq) => Promise<unknown>
  restoreArchived?: (req: RestoreArchivedReq) => Promise<unknown>
  listArchiveBin?: (query: { kind?: ArchiveKind; q?: string; limit?: number }) => Promise<ArchiveBinResp>
  querySpace?: (req: SpaceQueryRequest, options?: { signal?: AbortSignal }) => Promise<QuerySpaceResp>
  setAgentCeiling?: (req: SetAgentCeilingReq) => Promise<unknown>
}

export class FakeSpaceApi implements SpaceExplorerApi {
  catalog: CatalogResp
  archiveItems: ArchivedCatalogItem[] = []
  claims: any[] = []
  handlers: FakeApiHandlers = {}

  moveCalls: MoveEntityReq[] = []
  archiveSpaceCalls: ArchiveSpaceReq[] = []
  archiveEntitiesCalls: ArchiveEntitiesReq[] = []
  restoreCalls: RestoreArchivedReq[] = []
  queryCalls: SpaceQueryRequest[] = []
  listBinCalls: Array<{ kind?: ArchiveKind; q?: string; limit?: number }> = []
  setAgentCeilingCalls: SetAgentCeilingReq[] = []
  setGrantCalls: GrantPermissionReq[] = []
  settingsCalls: Array<unknown> = []
  getCatalogCalls = 0

  constructor(catalog: CatalogResp, handlers: FakeApiHandlers = {}) {
    this.catalog = catalog
    this.handlers = handlers
  }

  async getCatalog(options?: { signal?: AbortSignal }): Promise<CatalogResp> {
    this.getCatalogCalls += 1
    if (this.handlers.getCatalog) return this.handlers.getCatalog(options)
    return this.catalog
  }

  async querySpace(req: SpaceQueryRequest, options?: { signal?: AbortSignal }): Promise<QuerySpaceResp> {
    this.queryCalls.push(req)
    if (this.handlers.querySpace) return this.handlers.querySpace(req, options)
    const offset = typeof req.offset === 'number' ? req.offset : 0
    const limit = typeof req.limit === 'number' ? req.limit : 20
    const hasSpaceTags = this.claims.some((claim) => typeof claim?.space_path === 'string')
    const pool = hasSpaceTags
      ? this.claims.filter((claim) => claim?.space_path === req.space_path)
      : this.claims
    const rows = pool.slice(offset, offset + limit)
    const hasMore = offset + rows.length < pool.length
    return {
      claims: rows,
      total: pool.length,
      has_more: hasMore,
      next_offset: hasMore ? offset + rows.length : undefined,
    } as unknown as QuerySpaceResp
  }

  async moveEntity(req: MoveEntityReq): Promise<unknown> {
    this.moveCalls.push(req)
    if (this.handlers.moveEntity) return this.handlers.moveEntity(req)
    return { accepted: true }
  }

  async archiveSpace(req: ArchiveSpaceReq): Promise<unknown> {
    this.archiveSpaceCalls.push(req)
    if (this.handlers.archiveSpace) return this.handlers.archiveSpace(req)
    return { accepted: true }
  }

  async archiveEntities(req: ArchiveEntitiesReq): Promise<unknown> {
    this.archiveEntitiesCalls.push(req)
    if (this.handlers.archiveEntities) return this.handlers.archiveEntities(req)
    return { accepted: true }
  }

  async listArchiveBin(query: { kind?: ArchiveKind; q?: string; limit?: number } = {}): Promise<ArchiveBinResp> {
    this.listBinCalls.push(query)
    if (this.handlers.listArchiveBin) return this.handlers.listArchiveBin(query)
    let items = [...this.archiveItems]
    if (query.kind && query.kind !== 'ALL') {
      items = items.filter((item) => item.kind === query.kind)
    }
    const q = (query.q ?? '').trim().toLowerCase()
    if (q !== '') {
      items = items.filter((item) =>
        [item.label ?? '', item.id, item.space_path, item.archived_by ?? '']
          .join(' ')
          .toLowerCase()
          .includes(q),
      )
    }
    return { items }
  }

  async restoreArchived(req: RestoreArchivedReq): Promise<unknown> {
    this.restoreCalls.push(req)
    if (this.handlers.restoreArchived) return this.handlers.restoreArchived(req)
    return { accepted: true }
  }

  async setSpaceVisibility(req: SpaceVisibilityReq): Promise<unknown> {
    this.settingsCalls.push({ kind: 'visibility', req })
    return { accepted: true }
  }

  async setSpaceImports(req: SetImportsReq): Promise<unknown> {
    this.settingsCalls.push({ kind: 'imports', req })
    return { accepted: true }
  }

  async setAgentMode(req: SetAgentModeReq): Promise<unknown> {
    this.settingsCalls.push({ kind: 'agentMode', req })
    return { accepted: true }
  }

  async setVaultFence(req: SetVaultFenceReq): Promise<unknown> {
    this.settingsCalls.push({ kind: 'vaultFence', req })
    return { accepted: true }
  }

  async setGrant(req: GrantPermissionReq): Promise<unknown> {
    this.setGrantCalls.push(req)
    return { accepted: true }
  }

  async setAgentCeiling(req: SetAgentCeilingReq): Promise<unknown> {
    this.setAgentCeilingCalls.push(req)
    if (this.handlers.setAgentCeiling) return this.handlers.setAgentCeiling(req)
    return { accepted: true }
  }
}

export function makeSpaceNode(path: string, overrides: Record<string, any> = {}): Record<string, any> {
  return {
    path,
    package_visibility: 'INTERNAL',
    default_object_visibility: 'INTERNAL',
    explicit_agent_mode: '',
    vault_fence: false,
    imports: [],
    user_grants: {},
    archived: false,
    ...overrides,
  }
}

export function makeEntity(
  entityId: string,
  ownerSpacePath: string,
  overrides: Record<string, any> = {},
): Record<string, any> {
  return {
    entity_id: entityId,
    name: entityId,
    owner_space_path: ownerSpacePath,
    visibility: 'INTERNAL',
    auto_accept_links: false,
    archived: false,
    ...overrides,
  }
}

export function makeCatalog(): CatalogResp {
  const spaces: Record<string, any> = {
    '/': makeSpaceNode('/', { user_grants: { 'user:alice': 7 } }),
    '/org': makeSpaceNode('/org', {
      user_grants: {
        'user:alice': 7,
        'user:inherited': 3,
        'user:vaulted': 3,
        'agent:root': 1,
      },
    }),
    '/org/research': makeSpaceNode('/org/research', {
      explicit_agent_mode: 'REVIEW_REQUIRED',
      imports: [{ source_space_path: '/ontologies', prefix: 'org', version: 1 }],
      user_grants: {
        'user:alice': 7,
        'user:direct': 3,
        'agent:helper': 7,
      },
    }),
    '/org/dest': makeSpaceNode('/org/dest', { user_grants: { 'user:alice': 7 } }),
    '/org/private': makeSpaceNode('/org/private', {
      package_visibility: 'PRIVATE',
      vault_fence: true,
      user_grants: { 'user:alice': 7 },
    }),
    '/org/readonly': makeSpaceNode('/org/readonly', {
      explicit_agent_mode: 'READ_ONLY',
      user_grants: { 'user:alice': 7 },
    }),
    '/safe': makeSpaceNode('/safe', { user_grants: { 'user:alice': 7 } }),
    '/secret': makeSpaceNode('/secret', {
      package_visibility: 'PRIVATE',
      vault_fence: true,
      user_grants: { 'user:alice': 7 },
    }),
  }
  const entity_registry: Record<string, any> = {
    'person:e1': makeEntity('person:e1', '/org/research', { name: '张三' }),
    'person:e2': makeEntity('person:e2', '/org/research', { name: '李四' }),
    'person:e3': makeEntity('person:e3', '/org/research', { name: '王五' }),
    'person:e4': makeEntity('person:e4', '/org/private', { name: '隐私条目', visibility: 'PRIVATE' }),
    'person:e5': makeEntity('person:e5', '/org/dest', { name: '外部伙伴' }),
    'person:e6': makeEntity('person:e6', '/safe', { name: '安全区条目' }),
  }
  const peer_links: Record<string, any> = {
    'link:active': {
      link_id: 'link:active',
      source_entity_id: 'person:e1',
      target_entity_id: 'person:e5',
      source_space_path: '/org/research',
      target_space_path: '/org/dest',
      status: 'ACTIVE',
    },
    'link:revoked': {
      link_id: 'link:revoked',
      source_entity_id: 'person:e1',
      target_entity_id: 'person:e2',
      source_space_path: '/org/research',
      target_space_path: '/org/research',
      status: 'REVOKED',
    },
  }
  return {
    catalog: {
      spaces,
      entity_registry,
      peer_links,
      agent_ceilings: {
        'agent:helper': { agent_id: 'agent:helper', max_perm: 7, allowed_prefixes: ['/'] },
        'agent:root': { agent_id: 'agent:root', max_perm: 1, allowed_prefixes: ['/org'] },
      },
    },
    allowed_prefixes: ['/'],
    denied_vault_fences: [],
  } as unknown as CatalogResp
}

export function bareCatalog(overrides: {
  spaces?: Record<string, any>
  entity_registry?: Record<string, any>
  peer_links?: Record<string, any>
  agent_ceilings?: Record<string, any>
  allowed_prefixes?: string[]
  denied_vault_fences?: string[]
}): CatalogResp {
  return {
    catalog: {
      spaces: overrides.spaces ?? {},
      entity_registry: overrides.entity_registry ?? {},
      peer_links: overrides.peer_links ?? {},
      agent_ceilings: overrides.agent_ceilings ?? {},
    },
    allowed_prefixes: overrides.allowed_prefixes ?? ['/'],
    denied_vault_fences: overrides.denied_vault_fences ?? [],
  } as unknown as CatalogResp
}

export function mountExplorer(
  api: FakeSpaceApi,
  options: { identity?: string; principalKind?: string; initialSpacePath?: string; authenticated?: boolean } = {},
): VueWrapper {
  resetSessionState()
  sessionState.authenticated = options.authenticated ?? true
  sessionState.principalKind = options.principalKind ?? 'HUMAN'
  sessionState.identityId = options.identity ?? 'user:alice'
  return mount(SpaceExplorerView, {
    props: {
      api,
      initialSpacePath: options.initialSpacePath ?? '/org/research',
    },
    attachTo: document.body,
  })
}
