import { ApiError, EryaApiClient } from './client'
import { activeCredentials } from './session'
import { wikiEntityPath } from './wiki'
import {
  formatCanonicalURI,
  formatDisplayURI,
  OBJECT_ID_PAYLOAD_LEN,
  OBJECT_ID_PREFIX,
} from '../utils/eryaUri'

export type ObjectKind =
  | 'entity'
  | 'event'
  | 'type'
  | 'process_definition'
  | 'process_instance'

export const ALL_OBJECT_KINDS: readonly ObjectKind[] = [
  'entity',
  'event',
  'type',
  'process_definition',
  'process_instance',
] as const

export type ObjectVisibilityChoice = 'INHERIT' | 'PUBLIC' | 'INTERNAL' | 'PRIVATE'

export interface EntityKindConfig {
  typeIds: string[]
  autoAcceptLinks: boolean
}

export interface EventKindConfig {
  eventTypeId: string
  timeMode: 'exact' | 'range'
  effectiveAt: string
  effectiveFrom: string
  effectiveTo: string
  evidenceSource: 'self_report' | 'attachment'
  evidenceAttachment: string
  strictNoAutoSpawn: boolean
}

export interface TypeKindConfig {
  parentTypeId: string
  initialProps: string[]
}

export interface ProcessDefKindConfig {
  generateSkeleton: boolean
}

export interface ProcessInstanceRoleSlot {
  role: string
  target: string
}

export interface ProcessInstanceKindConfig {
  processDefId: string
  processDefVersion: number
  roleBindings: ProcessInstanceRoleSlot[]
}

export interface CreateObjectPayload {
  object_kind: ObjectKind
  name: string
  space_path: string
  visibility: ObjectVisibilityChoice
  workspace_id: string
  entity_id: string
  canonical_uri: string
  display_uri: string
  content_markdown: string
  summary: string
  strict_no_auto_spawn?: boolean
  auto_accept_links?: boolean
  type_ids?: string[]
  event_type_id?: string
  effective_at?: string
  effective_from?: string
  effective_to?: string
  evidence_source?: 'self_report' | 'attachment'
  evidence_attachment?: string
  parent_type_id?: string
  initial_props?: string[]
  process_def_id?: string
  process_def_version?: number
  role_bindings?: ProcessInstanceRoleSlot[]
}

export interface CreatedObjectResult {
  entity_id: string
  draft_id: string
  draft_rev: number
  object_kind: ObjectKind
  space_path: string
  canonical_uri: string
  display_uri: string
  strict_no_auto_spawn?: boolean
}

export interface CreateObjectApi {
  createObject(
    payload: CreateObjectPayload,
    options?: { signal?: AbortSignal },
  ): Promise<CreatedObjectResult>
}

export type DelegationScope = 'draft:read' | 'draft:write' | 'wiki:publish'

export interface DelegationCredential {
  delegation_id: string
  owner_user_id: string
  agent_id: string
  scopes: DelegationScope[]
  draft_id?: string
  space_prefix?: string
  created_at: string
  expires_at: string
  revoked_at?: string | null
}

export interface DelegationCreateReq {
  agent_id: string
  scopes: DelegationScope[]
  draft_id?: string
  space_prefix?: string
  ttl_seconds?: number
  expires_at?: string
}

export interface IssuedDelegation {
  credential: DelegationCredential
  token: string
}

export interface DelegationsResp {
  delegations: DelegationCredential[]
}

export interface DelegationApi {
  listDelegations(options?: { signal?: AbortSignal }): Promise<DelegationsResp>
  createDelegation(
    req: DelegationCreateReq,
    options?: { signal?: AbortSignal },
  ): Promise<IssuedDelegation>
  revokeDelegation(
    delegationId: string,
    options?: { signal?: AbortSignal },
  ): Promise<DelegationCredential>
}

export type GuardTruth = 'TRUE' | 'FALSE' | 'UNKNOWN' | 'CONTESTED' | string

export type SpawnBasisStatus =
  | 'VALID'
  | 'SUPPORTED_BY_OTHER_BASIS'
  | 'NEEDS_VERIFICATION'
  | string

export interface CoverageProof {
  window_closed: boolean
  source_watermarks?: Record<string, number>
  required_watermarks?: Record<string, number>
  permissions_complete: boolean
  not_truncated: boolean
}

export interface InputCoverage {
  complete: boolean
  outcome?: string
  reason?: string
}

export interface SpawnRoleBinding {
  role: string
  target_id: string
}

export interface SpawnRecord {
  instance_id: string
  operation_id?: string
  rule_id: string
  process_def_id: string
  process_def_version: number
  manifest_digest: string
  origin: string
  trigger_event_id: string
  trigger_event_kind?: string
  normalized_business_key?: string
  init_state_id?: string
  role_bindings?: SpawnRoleBinding[]
  supporting_root_obs_ids?: string[]
  recorded_at?: string
  recorded_seq?: number
}

export interface TransitionProjection {
  instance_id: string
  process_def_id?: string
  process_def_version: number
  dimension?: string
  rule_id: string
  event_id: string
  prev_state_id?: string
  next_state_id?: string
  guard_truth?: GuardTruth
  input_coverage?: InputCoverage
  supporting_claim_ids?: string[]
}

export interface ProcessReplayReq {
  effective_at: string
  known_at: string
  verified_snapshot_id?: string
  dimension?: string
}

export interface ProcessReplayResp {
  canonical_uri?: string
  display_uri?: string
  manifest_canonical_uri?: string
  manifest_display_uri?: string
  state: string
  projections: TransitionProjection[]
  coverage_proof?: CoverageProof | null
  input_coverage?: InputCoverage | null
  guard_truth?: Record<string, GuardTruth>
  held_candidates?: string[]
  disputed_root_obs_ids?: string[]
  conflict?: boolean
  spawn_record?: SpawnRecord | null
  spawn_basis_status?: SpawnBasisStatus
}

export interface ProcessDiffUpgradeReq {
  target_def_version: number
  effective_at: string
  known_at: string
}

export interface ProcessChangedGuard {
  id: string
  old_version: number
  new_version: number
}

export interface ProcessChangedRole {
  name: string
  old_type_id?: string
  new_type_id?: string
}

export interface ProcessChangedTransition {
  id?: string
  old_id?: string
  change: string
  old_from_state?: string
  old_to_state?: string
  old_event_kind?: string
  old_guard_rule_id?: string
  old_match_clause?: string
  new_from_state?: string
  new_to_state?: string
  new_event_kind?: string
  new_guard_rule_id?: string
  new_match_clause?: string
}

export interface ProcessReplaySide {
  process_def_version: number
  state: string
  projections: TransitionProjection[]
}

export interface ProcessDiffUpgradeResp {
  changed_guards: ProcessChangedGuard[]
  changed_roles: ProcessChangedRole[]
  changed_transitions: ProcessChangedTransition[]
  replay: {
    pinned?: ProcessReplaySide | null
    target?: ProcessReplaySide | null
  }
}

export interface ProcessReplayApi {
  replayProcess(
    entityId: string,
    req: ProcessReplayReq,
    options?: { signal?: AbortSignal },
  ): Promise<ProcessReplayResp>
  diffUpgradeProcess(
    entityId: string,
    req: ProcessDiffUpgradeReq,
    options?: { signal?: AbortSignal },
  ): Promise<ProcessDiffUpgradeResp>
}

export type SpawnEffectKind =
  | 'CREATE_INSTANCE'
  | 'ADVANCE_EXISTING'
  | 'AMBIGUOUS'
  | 'BLOCKED'
  | 'NO_OP'
  | string

export interface SpawnProposalEffect {
  process_def_id: string
  process_def_version: number
  manifest_digest?: string
  rule_id: string
  trigger_event_id: string
  normalized_business_key?: string
  effect_kind: SpawnEffectKind
  target_instance_id?: string
  init_state_id?: string
  candidate_instance_ids?: string[]
  reason?: string
}

export interface SpawnProposalSummary {
  event_entity_id: string
  space_path: string
  strict_no_auto_spawn?: boolean
  policy_allowed: boolean
  policy_reason?: string
  effects: SpawnProposalEffect[]
}

export interface SpawnEffectDrift {
  process_def_id: string
  rule_id: string
  normalized_business_key?: string
  before?: SpawnProposalEffect | null
  after?: SpawnProposalEffect | null
  reason: string
}

export interface SpawnProposalDriftDetails {
  proposal_id: string
  before: SpawnProposalSummary
  after: SpawnProposalSummary
  drifts: SpawnEffectDrift[]
  fresh_preview_digest: string
}

export interface SpawnProposalPreviewResp {
  proposal_id: string
  spawn_summary: SpawnProposalSummary
  preview_digest: string
  live_summary?: SpawnProposalSummary | null
  drifted?: boolean
  editor_principal?: string
  delegation_id?: string
  reviewer_principal?: string
  bound_obs_ids?: string[]
}

export interface SpaceSpawnPolicyResp {
  space_path: string
  allow_auto_spawn: boolean
}

export interface SetSpaceSpawnPolicyReq {
  space_path: string
  allow_auto_spawn: boolean
}

export interface SemanticManifestSummary {
  process_def_id: string
  from_version?: number
  to_version: number
  manifest_digest?: string
  changed_guards?: ProcessChangedGuard[]
  changed_roles?: ProcessChangedRole[]
  changed_transitions?: ProcessChangedTransition[]
  affected_instance_count?: number
  summary?: string
}

export interface SpawnGovernanceApi {
  getSpaceSpawnPolicy(
    spacePath: string,
    options?: { signal?: AbortSignal },
  ): Promise<SpaceSpawnPolicyResp>
  setSpaceSpawnPolicy(
    req: SetSpaceSpawnPolicyReq,
    options?: { signal?: AbortSignal },
  ): Promise<SpaceSpawnPolicyResp>
  getProposalSpawnPreview(
    proposalId: string,
    options?: { signal?: AbortSignal },
  ): Promise<SpawnProposalPreviewResp>
  repreviewProposal(
    proposalId: string,
    options?: { signal?: AbortSignal },
  ): Promise<SpawnProposalPreviewResp>
}

const CROCKFORD_LOWER = '0123456789abcdefghjkmnpqrstvwxyz'

/**
 * Generates a valid canonical 128-bit Crockford Base32 object ID (`obj:<26 chars>`),
 * respecting `eryaUri.ts` first-character range (`0`-`7`).
 */
export function generateCanonicalObjectId(randomBytes?: Uint8Array): string {
  const bytes = randomBytes ?? new Uint8Array(OBJECT_ID_PAYLOAD_LEN)
  if (!randomBytes) {
    if (typeof globalThis.crypto !== 'undefined' && typeof globalThis.crypto.getRandomValues === 'function') {
      globalThis.crypto.getRandomValues(bytes)
    } else {
      for (let i = 0; i < bytes.length; i++) {
        bytes[i] = Math.floor(Math.random() * 256)
      }
    }
  }
  let payload = String(bytes[0] % 8)
  for (let i = 1; i < OBJECT_ID_PAYLOAD_LEN; i++) {
    payload += CROCKFORD_LOWER[bytes[i] % CROCKFORD_LOWER.length]
  }
  return `${OBJECT_ID_PREFIX}${payload}`
}

export function previewObjectURIs(
  workspaceId: string,
  entityId: string,
  displayName: string,
): { canonicalUri: string; displayUri: string } {
  const ws = workspaceId.trim() || 'ws_01'
  const ref = {
    workspace_id: ws,
    kind: 'objects' as const,
    entity_id: entityId,
  }
  const canonicalUri = formatCanonicalURI(ref)
  const displayUri = formatDisplayURI(ref, displayName.trim())
  return { canonicalUri, displayUri }
}

export function buildInitialObjectMarkdown(payload: {
  object_kind: ObjectKind
  name: string
  entity_id?: string
  strict_no_auto_spawn?: boolean
  type_ids?: string[]
  event_type_id?: string
  effective_at?: string
  effective_from?: string
  effective_to?: string
  parent_type_id?: string
  initial_props?: string[]
  generate_skeleton?: boolean
  process_def_id?: string
  process_def_version?: number
  role_bindings?: ProcessInstanceRoleSlot[]
}): string {
  const title = payload.name.trim() || '未命名词条'
  const lines: string[] = [`# ${title}`, '']
  switch (payload.object_kind) {
    case 'entity':
      if (payload.type_ids && payload.type_ids.length > 0) {
        lines.push('## 所属类型')
        for (const tid of payload.type_ids) {
          lines.push(`- [[entity:${tid}|${tid}]]`)
        }
        lines.push('')
      }
      lines.push('## 概要', '')
      break
    case 'event':
      lines.push('## 事件概要')
      if (payload.event_type_id) {
        lines.push(`事件类型：[[entity:${payload.event_type_id}|${payload.event_type_id}]]`)
      }
      if (payload.effective_at) {
        lines.push(`发生时刻：${payload.effective_at}`)
      } else if (payload.effective_from || payload.effective_to) {
        lines.push(`发生区间：[${payload.effective_from || '?'}, ${payload.effective_to || '?'}]`)
      }
      if (payload.strict_no_auto_spawn) {
        lines.push('建单策略：严格模式（仅录入事件，不触发自动建单）')
      }
      lines.push('')
      break
    case 'type': {
      const typeMetaId = normalizeTypedRefId(payload.entity_id, 'type:custom')
      lines.push('## 类型元数据')
      lines.push(`[[type_meta:${typeMetaId}|${title}]]`)
      if (payload.parent_type_id) {
        lines.push(`父类型：[[entity:${payload.parent_type_id}|${payload.parent_type_id}]]`)
      }
      if (payload.initial_props && payload.initial_props.length > 0) {
        lines.push('', '## 属性定义')
        for (const prop of payload.initial_props) {
          const clean = prop.trim()
          if (clean) {
            lines.push(`- ${formatPropPrimitive(clean)}`)
          }
        }
      }
      lines.push('')
      break
    }
    case 'process_definition': {
      const procMetaId = normalizeTypedRefId(payload.entity_id, 'process:custom')
      lines.push('## 流程元数据')
      lines.push(`[[process_meta:${procMetaId}|${title}]]`)
      if (payload.generate_skeleton !== false) {
        lines.push(
          '',
          '## 状态节点',
          '[[state:pending*initial|待处理]] [[state:done*terminal|已完成]]',
          '',
          '## 迁移规则',
          '[[transition:complete(pending->done)@on:type:event|完成处理]]',
        )
      }
      lines.push('')
      break
    }
    case 'process_instance':
      lines.push('## 过程绑定')
      if (payload.process_def_id) {
        const ver =
          payload.process_def_version && Number.isFinite(payload.process_def_version) && payload.process_def_version > 0
            ? Math.trunc(payload.process_def_version)
            : 1
        lines.push(`[[process_bind:${payload.process_def_id}@${ver}|${payload.process_def_id}@${ver}]]`)
      }
      if (payload.role_bindings && payload.role_bindings.length > 0) {
        lines.push('', '## 角色绑定')
        for (const slot of payload.role_bindings) {
          if (slot.role.trim() && slot.target.trim()) {
            lines.push(`- ${slot.role.trim()}：${slot.target.trim()}`)
          }
        }
      }
      lines.push('')
      break
  }
  return lines.join('\n')
}

function normalizeTypedRefId(raw: string | undefined, fallback: string): string {
  const trimmed = raw?.trim() ?? ''
  if (trimmed !== '' && trimmed.includes(':') && !trimmed.startsWith(':') && !trimmed.endsWith(':')) {
    return trimmed
  }
  return fallback
}

function formatPropPrimitive(raw: string): string {
  const arrowIdx = raw.indexOf('->')
  if (arrowIdx > 0 && arrowIdx + 2 < raw.length) {
    const name = raw.slice(0, arrowIdx).trim()
    const target = normalizeTypedRefId(raw.slice(arrowIdx + 2), 'type:string')
    return `[[prop:${name}->${target}|${name}]]`
  }
  return `[[prop:${raw}->type:string|${raw}]]`
}

export function isDelegationCredentialActive(
  cred: Pick<DelegationCredential, 'revoked_at' | 'expires_at'>,
  nowMs = Date.now(),
): boolean {
  if (cred.revoked_at) {
    return false
  }
  const expiresMs = Date.parse(cred.expires_at)
  if (!Number.isFinite(expiresMs)) {
    return false
  }
  return nowMs < expiresMs
}

export function isCoverageProofComplete(proof?: CoverageProof | null): boolean {
  return describeCoverageProofGaps(proof).length === 0
}

/**
 * Mirrors `domain.CoverageProof.ToInputCoverage()` fail-closed semantics:
 * all four conditions (closed window, complete non-lagging watermarks,
 * complete permissions, not truncated) must hold before asserting non-occurrence.
 */
export function describeCoverageProofGaps(proof?: CoverageProof | null): string[] {
  if (!proof) {
    return ['缺少覆盖证明']
  }
  const gaps: string[] = []
  if (!proof.window_closed) {
    gaps.push('窗口未结束')
  }
  const required = proof.required_watermarks ?? {}
  const actual = proof.source_watermarks ?? {}
  const requiredKeys = Object.keys(required).sort()
  if (requiredKeys.length === 0 || Object.keys(actual).length === 0) {
    gaps.push('数据源水位线缺失')
  } else {
    let missing = false
    let behind = false
    for (const src of requiredKeys) {
      if (typeof actual[src] !== 'number') {
        missing = true
      } else if (actual[src] < required[src]) {
        behind = true
      }
    }
    if (missing) {
      gaps.push('数据源水位线缺失')
    }
    if (behind) {
      gaps.push('数据源水位线滞后')
    }
  }
  if (!proof.permissions_complete) {
    gaps.push('权限不完整')
  }
  if (!proof.not_truncated) {
    gaps.push('查询已截断')
  }
  return gaps
}

export function guardTruthLabel(truth?: GuardTruth): string {
  switch (truth) {
    case 'TRUE':
      return '成立'
    case 'FALSE':
      return '不成立'
    case 'UNKNOWN':
      return '待定 · 信息不足'
    case 'CONTESTED':
      return '有争议 · 已挂起'
    default:
      return '待定 · 信息不足'
  }
}

export function spawnBasisStatusLabel(status?: SpawnBasisStatus): string {
  switch (status) {
    case 'VALID':
      return '建单依据有效'
    case 'SUPPORTED_BY_OTHER_BASIS':
      return '其他独立依据支撑'
    case 'NEEDS_VERIFICATION':
      return '建单依据待核实（已暂停自动推进）'
    default:
      return ''
  }
}

export function delegationScopeLabel(scope: DelegationScope | string): string {
  switch (scope) {
    case 'draft:read':
      return '草稿只读'
    case 'draft:write':
      return '草稿可写'
    case 'wiki:publish':
      return '允许提交发布'
    default:
      return scope
  }
}

export function spawnEffectKindLabel(kind?: SpawnEffectKind): string {
  switch (kind) {
    case 'CREATE_INSTANCE':
      return '新建过程实例'
    case 'ADVANCE_EXISTING':
      return '推进已有实例'
    case 'AMBIGUOUS':
      return '多候选歧义挂起'
    case 'BLOCKED':
      return '策略或守卫拦截'
    case 'NO_OP':
      return '不触发建单'
    default:
      return '未知建单效果'
  }
}

export function spawnDriftReasonLabel(reason?: string): string {
  switch (reason) {
    case 'POLICY_CHANGED':
      return '自动建单策略已变更'
    case 'EFFECT_KIND_CHANGED':
      return '建单动作已变化'
    case 'TARGET_INSTANCE_CHANGED':
      return '目标过程实例已变化'
    case 'DEFINITION_CHANGED':
      return '过程定义版本或清单已变化'
    case 'RULE_ADDED':
      return '新增命中的建单规则'
    case 'RULE_REMOVED':
      return '原建单规则不再命中'
    case 'CANDIDATES_CHANGED':
      return '候选过程实例集合已变化'
    default:
      return reason ? `建单目标发生变化（${reason}）` : '建单预览已过时'
  }
}

export function parseSpawnDriftDetails(details: unknown): SpawnProposalDriftDetails | null {
  if (!details || typeof details !== 'object') return null
  const record = details as Partial<SpawnProposalDriftDetails>
  if (
    typeof record.proposal_id !== 'string' ||
    !record.before ||
    typeof record.before !== 'object' ||
    !record.after ||
    typeof record.after !== 'object'
  ) {
    return null
  }
  return {
    proposal_id: record.proposal_id,
    before: {
      event_entity_id: String(record.before.event_entity_id ?? ''),
      space_path: String(record.before.space_path ?? ''),
      strict_no_auto_spawn: Boolean(record.before.strict_no_auto_spawn),
      policy_allowed: Boolean(record.before.policy_allowed),
      policy_reason: record.before.policy_reason,
      effects: Array.isArray(record.before.effects) ? record.before.effects : [],
    },
    after: {
      event_entity_id: String(record.after.event_entity_id ?? ''),
      space_path: String(record.after.space_path ?? ''),
      strict_no_auto_spawn: Boolean(record.after.strict_no_auto_spawn),
      policy_allowed: Boolean(record.after.policy_allowed),
      policy_reason: record.after.policy_reason,
      effects: Array.isArray(record.after.effects) ? record.after.effects : [],
    },
    drifts: Array.isArray(record.drifts) ? record.drifts : [],
    fresh_preview_digest:
      typeof record.fresh_preview_digest === 'string' ? record.fresh_preview_digest : '',
  }
}

export class HttpStage7Api
  implements CreateObjectApi, DelegationApi, ProcessReplayApi, SpawnGovernanceApi
{
  private readonly client: EryaApiClient

  constructor(client?: EryaApiClient) {
    this.client = client ?? new EryaApiClient({ getCredentials: () => activeCredentials() })
  }

  async createObject(
    payload: CreateObjectPayload,
    options: { signal?: AbortSignal } = {},
  ): Promise<CreatedObjectResult> {
    const params = new URLSearchParams()
    params.set('entity_id', payload.entity_id)
    const draft = await this.client.request<{
      draft_id?: string
      draft_rev?: number
      entity_id?: string
      canonical_uri?: string
      display_uri?: string
    }>('PUT', '/api/v1/drafts', {
      params,
      body: {
        expected_rev: 0,
        content_markdown: payload.content_markdown,
        summary: payload.summary,
        object_kind: payload.object_kind,
        space_path: payload.space_path,
        visibility: payload.visibility === 'INHERIT' ? undefined : payload.visibility,
        strict_no_auto_spawn: payload.strict_no_auto_spawn,
        auto_accept_links: payload.auto_accept_links,
        type_ids: payload.type_ids,
        event_type_id: payload.event_type_id,
        effective_at: payload.effective_at,
        effective_from: payload.effective_from,
        effective_to: payload.effective_to,
        evidence_source: payload.evidence_source,
        evidence_attachment: payload.evidence_attachment,
        parent_type_id: payload.parent_type_id,
        initial_props: payload.initial_props,
        process_def_id: payload.process_def_id,
        process_def_version: payload.process_def_version,
        role_bindings: payload.role_bindings,
      },
      signal: options.signal,
    })
    const authoritativeDraftId =
      typeof draft?.draft_id === 'string' ? draft.draft_id.trim() : ''
    if (!authoritativeDraftId) {
      throw new ApiError(502, 'INVALID_RESPONSE', '服务未返回有效的草稿标识 (draft_id)')
    }
    return {
      entity_id: draft?.entity_id || payload.entity_id,
      draft_id: authoritativeDraftId,
      draft_rev: typeof draft?.draft_rev === 'number' ? draft.draft_rev : 1,
      object_kind: payload.object_kind,
      space_path: payload.space_path,
      canonical_uri: draft?.canonical_uri || payload.canonical_uri,
      display_uri: draft?.display_uri || payload.display_uri,
      strict_no_auto_spawn: payload.strict_no_auto_spawn,
    }
  }

  listDelegations(options: { signal?: AbortSignal } = {}): Promise<DelegationsResp> {
    return this.client.request<DelegationsResp>('GET', '/api/v1/auth/delegations', {
      signal: options.signal,
    })
  }

  createDelegation(
    req: DelegationCreateReq,
    options: { signal?: AbortSignal } = {},
  ): Promise<IssuedDelegation> {
    return this.client.request<IssuedDelegation>('POST', '/api/v1/auth/delegations', {
      body: req,
      signal: options.signal,
    })
  }

  revokeDelegation(
    delegationId: string,
    options: { signal?: AbortSignal } = {},
  ): Promise<DelegationCredential> {
    return this.client.request<DelegationCredential>(
      'DELETE',
      `/api/v1/auth/delegations/${encodeURIComponent(delegationId)}`,
      { signal: options.signal },
    )
  }

  replayProcess(
    entityId: string,
    req: ProcessReplayReq,
    options: { signal?: AbortSignal } = {},
  ): Promise<ProcessReplayResp> {
    return this.client.request<ProcessReplayResp>(
      'POST',
      `/api/v1/processes/${wikiEntityPath(entityId)}/replay`,
      { body: req, signal: options.signal },
    )
  }

  diffUpgradeProcess(
    entityId: string,
    req: ProcessDiffUpgradeReq,
    options: { signal?: AbortSignal } = {},
  ): Promise<ProcessDiffUpgradeResp> {
    return this.client.request<ProcessDiffUpgradeResp>(
      'POST',
      `/api/v1/processes/${wikiEntityPath(entityId)}/diff-upgrade`,
      { body: req, signal: options.signal },
    )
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

  setSpaceSpawnPolicy(
    req: SetSpaceSpawnPolicyReq,
    options: { signal?: AbortSignal } = {},
  ): Promise<SpaceSpawnPolicyResp> {
    return this.client.request<SpaceSpawnPolicyResp>('PUT', '/api/v1/spaces/spawn-policy', {
      body: req,
      signal: options.signal,
    })
  }

  getProposalSpawnPreview(
    proposalId: string,
    options: { signal?: AbortSignal } = {},
  ): Promise<SpawnProposalPreviewResp> {
    return this.client.request<SpawnProposalPreviewResp>(
      'GET',
      `/api/v1/wiki/proposals/${encodeURIComponent(proposalId)}/spawn-preview`,
      { signal: options.signal },
    )
  }

  repreviewProposal(
    proposalId: string,
    options: { signal?: AbortSignal } = {},
  ): Promise<SpawnProposalPreviewResp> {
    return this.client.request<SpawnProposalPreviewResp>(
      'POST',
      `/api/v1/wiki/proposals/${encodeURIComponent(proposalId)}/repreview`,
      { signal: options.signal },
    )
  }
}
