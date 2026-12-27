import { EryaApiClient } from './client'
import { activeCredentials } from './session'
import type { CatalogResp, PackageImport, QuerySpaceResp, SpaceQueryRequest } from './wiki'
import type { SetSpaceSpawnPolicyReq, SpaceSpawnPolicyResp } from './stage7'

export type ArchiveKind = 'ALL' | 'SPACE' | 'ENTITY' | 'CLAIM'

export interface ArchivedCatalogItem {
  kind: ArchiveKind | string
  id: string
  space_path: string
  label?: string
  archived_at_seq?: number
  archived_by?: string
  archive_batch_id?: string
  archive_mode?: string
}

export interface ArchiveBinResp {
  items: ArchivedCatalogItem[]
}

export interface ArchiveSpaceReq {
  space_path: string
  confirm_path: string
  reason: string
}

export interface CreateSpaceReq {
  space_path: string
  explicit_mode?: string
  vault_fence?: boolean
}

export interface ArchiveEntitiesReq {
  space_path: string
  entity_ids: string[]
  reason: string
}

export interface RestoreArchivedReq {
  kind: 'SPACE' | 'ENTITY' | string
  id: string
  to_space_path?: string
  with_parents?: boolean
  restore_local_claims?: boolean
}

export interface MoveEntityReq {
  entity_id: string
  from_space_path: string
  to_space_path: string
  new_visibility?: string
  new_auto_accept?: boolean
}

export interface GrantPermissionReq {
  space_path: string
  subject_id: string
  perm_mask: number
}

export interface SetAgentCeilingReq {
  agent_id: string
  max_perm: number
  allowed_prefixes: string[]
}

export interface ExplorerClaim {
  id?: string
  claim_id?: string
  obs_id?: string
  predicate?: string
  arg_mention_ids?: string[]
  scalar_arg_indexes?: number[]
  polarity?: string
  author?: string
  status?: string
}

export interface PeerLinkRecord {
  link_id?: string
  source_entity_id?: string
  target_entity_id?: string
  source_space_path?: string
  target_space_path?: string
  status?: string
  origin?: string
  evidence_origin?: boolean
  origin_kind?: string
  evidence_claim_id?: string
  evidence_space_path?: string
  [key: string]: unknown
}

export interface SpaceVisibilityReq {
  space_path: string
  package_visibility: string
  default_object_visibility: string
}

export interface SetImportsReq {
  space_path: string
  imports: PackageImport[]
}

export interface SetAgentModeReq {
  space_path: string
  explicit_mode?: string | null
}

export interface SetVaultFenceReq {
  space_path: string
  vault_fence: boolean
}

export interface ExplorerEntity {
  entity_id: string
  name?: string
  object_kind?: string
  visibility: string
  auto_accept_links?: boolean
  owner_space_path?: string
}

export interface RuleTelemetryDto {
  eval_runs?: number
  derived_fact_count?: number
  wake_trigger_count?: number
}

export interface RuleDefDto {
  id: string
  mangle_clause: string
  head_predicate: string
  head_arity: number
  watches_inquiry?: boolean
  lifecycle: 'ACTIVE' | 'DRAFT_LOCAL' | 'DEPRECATED' | string
  origin_space?: string
  bound_case_id?: string
  version?: number
  telemetry?: RuleTelemetryDto
  visibility?: 'PUBLIC' | 'INTERNAL' | 'PRIVATE' | string
}

export interface ApplySpaceMutationReq {
  space_path: string
  summary: string
  idempotency_key?: string
  mutation: {
    rules?: RuleDefDto[]
  }
}

export interface ApplySpaceMutationResp {
  accepted?: boolean
  pending_id?: string
  revision?: number
  status?: string
  [key: string]: unknown
}

export interface SpaceExplorerApi {
  getCatalog(options?: { signal?: AbortSignal }): Promise<CatalogResp>
  createSpace?(req: CreateSpaceReq): Promise<unknown>
  querySpace(req: SpaceQueryRequest, options?: { signal?: AbortSignal }): Promise<QuerySpaceResp>
  applySpaceMutation?(req: ApplySpaceMutationReq): Promise<ApplySpaceMutationResp>
  moveEntity(req: MoveEntityReq): Promise<unknown>
  archiveSpace(req: ArchiveSpaceReq): Promise<unknown>
  archiveEntities(req: ArchiveEntitiesReq): Promise<unknown>
  listArchiveBin(
    query?: { kind?: ArchiveKind; q?: string; limit?: number },
    options?: { signal?: AbortSignal },
  ): Promise<ArchiveBinResp>
  restoreArchived(req: RestoreArchivedReq): Promise<unknown>
  setSpaceVisibility(req: SpaceVisibilityReq): Promise<unknown>
  setSpaceImports(req: SetImportsReq): Promise<unknown>
  setAgentMode(req: SetAgentModeReq): Promise<unknown>
  setVaultFence(req: SetVaultFenceReq): Promise<unknown>
  getSpaceSpawnPolicy?(
    spacePath: string,
    options?: { signal?: AbortSignal },
  ): Promise<SpaceSpawnPolicyResp>
  setSpaceSpawnPolicy?(req: SetSpaceSpawnPolicyReq): Promise<SpaceSpawnPolicyResp>
  setGrant(req: GrantPermissionReq): Promise<unknown>
  setAgentCeiling(req: SetAgentCeilingReq): Promise<unknown>
}

export class HttpSpaceApi implements SpaceExplorerApi {
  private readonly client: EryaApiClient

  constructor(client?: EryaApiClient) {
    this.client =
      client ??
      new EryaApiClient({
        getCredentials: () => activeCredentials(),
      })
  }

  getCatalog(options: { signal?: AbortSignal } = {}): Promise<CatalogResp> {
    return this.client.request<CatalogResp>('GET', '/api/v1/catalog', { signal: options.signal })
  }

  createSpace(req: CreateSpaceReq): Promise<unknown> {
    return this.client.request<unknown>('POST', '/api/v1/spaces', { body: req })
  }

  querySpace(
    req: SpaceQueryRequest,
    options: { signal?: AbortSignal } = {},
  ): Promise<QuerySpaceResp> {
    return this.client.request<QuerySpaceResp>('POST', '/api/v1/spaces/query', {
      body: req,
      signal: options.signal,
    })
  }

  applySpaceMutation(req: ApplySpaceMutationReq): Promise<ApplySpaceMutationResp> {
    return this.client.request<ApplySpaceMutationResp>('POST', '/api/v1/spaces/mutations', {
      body: req,
    })
  }

  moveEntity(req: MoveEntityReq): Promise<unknown> {
    return this.client.request<unknown>('POST', '/api/v1/entities/move', { body: req })
  }

  archiveSpace(req: ArchiveSpaceReq): Promise<unknown> {
    return this.client.request<unknown>('POST', '/api/v1/spaces/archive', { body: req })
  }

  archiveEntities(req: ArchiveEntitiesReq): Promise<unknown> {
    return this.client.request<unknown>('POST', '/api/v1/entities/archive', { body: req })
  }

  listArchiveBin(
    query: { kind?: ArchiveKind; q?: string; limit?: number } = {},
    options: { signal?: AbortSignal } = {},
  ): Promise<ArchiveBinResp> {
    const params = new URLSearchParams()
    if (query.kind) params.set('kind', query.kind)
    if (query.q) params.set('q', query.q)
    if (query.limit !== undefined && Number.isFinite(query.limit)) {
      params.set('limit', String(Math.trunc(query.limit)))
    }
    return this.client.request<ArchiveBinResp>('GET', '/api/v1/archive-bin', {
      params: params.size > 0 ? params : undefined,
      signal: options.signal,
    })
  }

  restoreArchived(req: RestoreArchivedReq): Promise<unknown> {
    return this.client.request<unknown>('POST', '/api/v1/archive-bin/restore', { body: req })
  }

  setSpaceVisibility(req: SpaceVisibilityReq): Promise<unknown> {
    return this.client.request<unknown>('PUT', '/api/v1/spaces/visibility', { body: req })
  }

  setSpaceImports(req: SetImportsReq): Promise<unknown> {
    return this.client.request<unknown>('PUT', '/api/v1/spaces/imports', {
      body: { space_path: req.space_path, imports: Array.isArray(req.imports) ? req.imports : [] },
    })
  }

  setAgentMode(req: SetAgentModeReq): Promise<unknown> {
    return this.client.request<unknown>('PUT', '/api/v1/spaces/mode', { body: req })
  }

  setVaultFence(req: SetVaultFenceReq): Promise<unknown> {
    return this.client.request<unknown>('PUT', '/api/v1/spaces/vault-fence', { body: req })
  }

  getSpaceSpawnPolicy(
    spacePath: string,
    options: { signal?: AbortSignal } = {},
  ): Promise<SpaceSpawnPolicyResp> {
    const params = new URLSearchParams()
    params.set('space_path', spacePath)
    return this.client.request<SpaceSpawnPolicyResp>('GET', '/api/v1/spaces/spawn-policy', {
      params,
      signal: options.signal,
    })
  }

  setSpaceSpawnPolicy(req: SetSpaceSpawnPolicyReq): Promise<SpaceSpawnPolicyResp> {
    return this.client.request<SpaceSpawnPolicyResp>('PUT', '/api/v1/spaces/spawn-policy', {
      body: req,
    })
  }

  setGrant(req: GrantPermissionReq): Promise<unknown> {
    return this.client.request<unknown>('PUT', '/api/v1/spaces/grants', { body: req })
  }

  setAgentCeiling(req: SetAgentCeilingReq): Promise<unknown> {
    return this.client.request<unknown>('PUT', '/api/v1/agents/ceilings', { body: req })
  }
}

export function maskHasGovern(mask: number | undefined): boolean {
  return ((mask ?? 0) & 4) !== 0
}

export function permissionLabel(mask: number | undefined): string {
  const value = mask ?? 0
  if ((value & 4) !== 0) return '可管理'
  if ((value & 2) !== 0) return '可写入'
  if ((value & 1) !== 0) return '只读'
  return '无权限'
}

export function archiveRowKey(item: ArchivedCatalogItem): string {
  return [item.kind, item.id, item.space_path ?? '', item.archive_batch_id ?? ''].join('|')
}

export function isEvidenceOriginLink(link: Record<string, unknown> | undefined | null): boolean {
  if (!link) return false
  if (link.evidence_origin === true) return true
  const origin = String(link.origin ?? link.origin_kind ?? link.source_kind ?? '').toUpperCase()
  return origin === 'EVIDENCE' || origin === 'EVIDENCE_ORIGIN'
}

export function archiveKindLabel(kind: string): string {
  switch (kind) {
    case 'SPACE':
      return '目录'
    case 'ENTITY':
      return '实体'
    case 'CLAIM':
      return '已撤回声明'
    default:
      return '归档案卷'
  }
}

export function archiveModeLabel(mode?: string): string {
  return mode === 'CASCADE' ? '随目录一并停用' : '单独停用'
}

export function normalizeErrorMessage(error: unknown): string {
  if (error && typeof error === 'object') {
    const record = error as { code?: string; status?: number; message?: string }
    switch (record.code) {
      case 'PERMISSION_DENIED':
        return '缺少目录管理权限'
      case 'GOVERNANCE_HUMAN_ONLY':
        return '仅人类目录管理员可以执行该操作'
      case 'ENTITY_NOT_FOUND':
        return '实体不存在或无权访问'
      case 'INVALID_INPUT':
        return '输入内容无效，请检查后重试'
      case 'PATH_CONFLICT':
        return '原路径已存在同名活跃目录'
      default:
        break
    }
    if (typeof record.message === 'string' && record.message.trim() !== '') {
      return record.message
    }
  }
  return '操作失败，请稍后重试'
}
