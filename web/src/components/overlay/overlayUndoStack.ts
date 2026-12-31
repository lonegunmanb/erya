import { reactive } from 'vue'
import type { OverlayApi, OverlayComment, OverlayItemOp, OverlayMeta, OverlayRevision } from '../../api/overlay'
import { HttpOverlayApi } from '../../api/overlay'

function cloneOp(op: OverlayItemOp): OverlayItemOp {
  return JSON.parse(JSON.stringify(op)) as OverlayItemOp
}

function itemPayload(op: OverlayItemOp): Record<string, unknown> | null {
  const item = (op as Record<string, unknown>).item
  return item && typeof item === 'object' ? item as Record<string, unknown> : null
}

function canonicalItemKey(op: OverlayItemOp): string {
  const record = op as Record<string, unknown>
  const explicit = record.item_key
  if (typeof explicit === 'string' && explicit.trim() !== '') return explicit
  const item = itemPayload(op)
  if (item) {
    const kind = String(item.kind ?? '')
    if (kind === 'ENTITY_REG') {
      const reg = item.entity_reg as Record<string, unknown> | undefined
      return reg?.entity_id ? `ENTITY_REG:${String(reg.entity_id)}` : ''
    }
    if (kind === 'TOMBSTONE') {
      const tomb = item.tombstone as Record<string, unknown> | undefined
      return tomb?.id ? `TOMBSTONE:${String(tomb.id)}` : ''
    }
    if (kind === 'PEER_LINK_PROPOSE') {
      const req = item.peer_link_propose as Record<string, unknown> | undefined
      return req?.link_id ? `PEER_LINK_PROPOSE:${String(req.link_id)}` : ''
    }
    if (kind === 'PEER_LINK_REVOKE') {
      const req = item.peer_link_revoke as Record<string, unknown> | undefined
      return req?.link_id ? `PEER_LINK_REVOKE:${String(req.link_id)}` : ''
    }
  }
  // Legacy flattened fixtures are still keyed by their complete edge identity.
  const legacyKind = String(record.op ?? '')
  if (legacyKind === 'ItemEntityReg' && record.entity_id) return `ENTITY_REG:${String(record.entity_id)}`
  if (legacyKind === 'ItemTombstone') {
    const edge = record.edge_key ?? `${String(record.from_entity ?? '')}->${String(record.to_entity ?? '')}:${String(record.predicate ?? '')}`
    return `TOMBSTONE:${String(edge)}`
  }
  if (legacyKind === 'ItemPeerLinkPropose') {
    return `PEER_LINK_PROPOSE:${String(record.from_entity ?? '')}->${String(record.to_entity ?? '')}:${String(record.predicate ?? '')}:${String(record.target_space_path ?? '')}`
  }
  if (legacyKind === 'ItemPeerLinkRevoke') {
    return `PEER_LINK_REVOKE:${String(record.from_entity ?? '')}->${String(record.to_entity ?? '')}:${String(record.predicate ?? '')}:${String(record.target_space_path ?? '')}`
  }
  return ''
}

function opKey(op: OverlayItemOp): string {
  const record = op as Record<string, unknown>
  const key = canonicalItemKey(op)
  if (key !== '') return `${String(record.op ?? '')}:${key}`
  return JSON.stringify(record)
}

function sameOp(left: OverlayItemOp, right: OverlayItemOp): boolean {
  if (opKey(left) === opKey(right)) return true
  try {
    return JSON.stringify(left) === JSON.stringify(right)
  } catch {
    return false
  }
}

function removeLastOp(ops: OverlayItemOp[], target: OverlayItemOp): OverlayItemOp[] {
  const next = [...ops]
  for (let index = next.length - 1; index >= 0; index -= 1) {
    if (sameOp(next[index], target)) {
      next.splice(index, 1)
      return next
    }
  }
  return next
}

function workingNotHydratedError(): Error & { code: string } {
  const error = new Error('当前暂存改动尚未载入，请先刷新描图纸或放弃暂存后再编辑') as Error & { code: string }
  error.code = 'OVERLAY_WORKING_NOT_HYDRATED'
  return error
}

export interface EntityRegOpInput {
  entityId: string
  label?: string
  name?: string
  objectKind?: string
  entityKind?: string
  ownerSpacePath: string
  visibility?: string
  autoAcceptLinks?: boolean
  archived?: boolean
}

export function buildEntityRegOp(input: EntityRegOpInput): OverlayItemOp {
  const entityReg: Record<string, unknown> = {
    entity_id: input.entityId,
    owner_space_path: input.ownerSpacePath,
    object_kind: input.objectKind ?? 'entity',
  }
  if (input.visibility) entityReg.visibility = input.visibility
  if (input.autoAcceptLinks !== undefined) entityReg.auto_accept_links = input.autoAcceptLinks
  if (input.archived !== undefined) entityReg.archived = input.archived
  return {
    op: 'UPSERT',
    item_key: `ENTITY_REG:${input.entityId}`,
    item: {
      kind: 'ENTITY_REG',
      entity_reg: entityReg,
    },
  }
}

export function buildDeleteNodeOp(entityId: string): OverlayItemOp {
  return {
    op: 'DELETE',
    item_key: `ENTITY_REG:${entityId}`,
  }
}

export interface TombstoneOpInput {
  entityId?: string
  edgeKey?: string
  tombstoneId?: string
  targetKind?: string
  targetId?: string
  predicate?: string
  fromEntity?: string
  toEntity?: string
  reason?: string
  author?: Record<string, unknown>
}

export function buildTombstoneOp(input: TombstoneOpInput): OverlayItemOp {
  const edgeKey = input.edgeKey ?? `${input.fromEntity ?? ''}->${input.toEntity ?? ''}:${input.predicate ?? ''}`
  const hasEdgeIdentity = edgeKey.trim() !== '' && edgeKey !== '->:'
  const tombstoneId = input.tombstoneId ?? (hasEdgeIdentity ? edgeKey : `tombstone-${Date.now().toString(36)}`)
  const targetId = input.targetId ?? (hasEdgeIdentity ? edgeKey : tombstoneId)
  const reason = input.reason?.trim() || '撤回底图关系'
  const author = input.author ?? { kind: 'USER', identity_id: 'user:current' }
  return {
    op: 'UPSERT',
    item_key: `TOMBSTONE:${tombstoneId}`,
    item: {
      kind: 'TOMBSTONE',
      tombstone: {
        id: tombstoneId,
        target_kind: input.targetKind ?? 'CLAIM',
        target_id: targetId,
        reason,
        seq: 0,
        author,
      },
    },
  }
}

export interface PeerLinkOpInput {
  linkId?: string
  fromEntity: string
  toEntity: string
  predicate: string
  targetSpacePath?: string
  sourceSpacePath?: string
  evidenceOriginSpace?: string
  evidenceClaimId?: string
  reason?: string
}

function peerLinkId(input: PeerLinkOpInput): string {
  return input.linkId ?? `peer-${input.fromEntity}-${input.toEntity}-${input.predicate}`
}

export function buildPeerLinkProposeOp(input: PeerLinkOpInput): OverlayItemOp {
  const linkId = peerLinkId(input)
  const proposal: Record<string, unknown> = {
    link_id: linkId,
    source_space_path: input.sourceSpacePath ?? '',
    source_entity_id: input.fromEntity,
    target_space_path: input.targetSpacePath ?? '',
    target_entity_id: input.toEntity,
    predicate: input.predicate,
  }
  if (input.evidenceOriginSpace) proposal.evidence_origin_space = input.evidenceOriginSpace
  if (input.evidenceClaimId) proposal.evidence_claim_id = input.evidenceClaimId
  return {
    op: 'UPSERT',
    item_key: `PEER_LINK_PROPOSE:${linkId}`,
    item: {
      kind: 'PEER_LINK_PROPOSE',
      peer_link_propose: proposal,
    },
  }
}

export function buildPeerLinkRevokeOp(input: PeerLinkOpInput): OverlayItemOp {
  const linkId = peerLinkId(input)
  return {
    op: 'UPSERT',
    item_key: `PEER_LINK_REVOKE:${linkId}`,
    item: {
      kind: 'PEER_LINK_REVOKE',
      peer_link_revoke: {
        link_id: linkId,
        reason: input.reason?.trim() || '撤回跨目录关系',
      },
    },
  }
}

/** Graph-level undo/redo stack with a zero-residue working buffer synchronizer. */
export class OverlayUndoStack {
  private readonly workingOpsState = reactive<OverlayItemOp[]>([])
  private readonly undoState = reactive<OverlayItemOp[]>([])
  private readonly redoState = reactive<OverlayItemOp[]>([])
  private readonly runtimeState = reactive({
    serverWorkingCount: 0,
    workingHydrated: true,
    unsyncedWorkingOps: null as OverlayItemOp[] | null,
    spacePath: '',
  })
  private mutationTail: Promise<void> = Promise.resolve()

  constructor(
    private readonly api: Pick<OverlayApi, 'discardOverlayWorking' | 'putOverlayWorking'>,
    private readonly overlayId: string,
    spacePath = '',
  ) {
    this.spacePath = spacePath
  }

  get undoStack(): OverlayItemOp[] {
    return this.undoState
  }

  get redoStack(): OverlayItemOp[] {
    return this.redoState
  }

  get workingOps(): OverlayItemOp[] {
    return this.workingOpsState
  }

  set workingOps(ops: OverlayItemOp[]) {
    this.workingOpsState.splice(0, this.workingOpsState.length, ...ops)
  }

  get serverWorkingCount(): number {
    return this.runtimeState.serverWorkingCount
  }

  set serverWorkingCount(value: number) {
    this.runtimeState.serverWorkingCount = value
  }

  get workingHydrated(): boolean {
    return this.runtimeState.workingHydrated
  }

  set workingHydrated(value: boolean) {
    this.runtimeState.workingHydrated = value
  }

  get unsyncedWorkingOps(): OverlayItemOp[] | null {
    return this.runtimeState.unsyncedWorkingOps
  }

  set unsyncedWorkingOps(value: OverlayItemOp[] | null) {
    this.runtimeState.unsyncedWorkingOps = value
  }

  get spacePath(): string {
    return this.runtimeState.spacePath
  }

  set spacePath(value: string) {
    this.runtimeState.spacePath = value
  }

  get canUndo(): boolean {
    return this.undoStack.length > 0
  }

  get canRedo(): boolean {
    return this.redoStack.length > 0
  }

  get syncPending(): boolean {
    return this.unsyncedWorkingOps !== null
  }

  get hasUnsyncedChanges(): boolean {
    return this.syncPending
  }

  get workingCount(): number {
    return this.workingHydrated ? this.workingOps.length : this.serverWorkingCount
  }

  set workingCount(value: number) {
    const count = Number.isFinite(value) ? Math.max(0, Math.floor(value)) : 0
    this.serverWorkingCount = count
    this.workingHydrated = this.workingOps.length > 0
  }

  hydrateFromMeta(meta: OverlayMeta): void {
    if (typeof meta.space_path === 'string' && meta.space_path.trim() !== '') {
      this.spacePath = meta.space_path
    }
    const inlineOps = (meta as Record<string, unknown>).working_ops
    if (Array.isArray(inlineOps)) {
      this.hydrateWorkingOps(inlineOps as OverlayItemOp[])
      return
    }
    const rawCount = typeof meta.working_item_count === 'number'
      ? meta.working_item_count
      : typeof meta.working_count === 'number' ? meta.working_count : null
    const count = rawCount !== null && Number.isFinite(rawCount)
      ? Math.max(0, Math.floor(rawCount))
      : null
    if (this.syncPending) {
      if (count !== null) this.serverWorkingCount = count
      return
    }
    if (count !== null) {
      if (this.workingHydrated && this.workingOps.length === count) {
        this.serverWorkingCount = count
        return
      }
      this.serverWorkingCount = count
      this.workingHydrated = count === 0 && this.workingOps.length === 0
      return
    }
    if (typeof meta.has_working_changes === 'boolean') {
      if (meta.has_working_changes) {
        if (this.workingHydrated && this.workingOps.length > 0) {
          this.serverWorkingCount = this.workingOps.length
          return
        }
        this.serverWorkingCount = Math.max(1, this.workingOps.length)
        this.workingHydrated = false
      } else if (this.workingOps.length === 0) {
        this.serverWorkingCount = 0
        this.workingHydrated = true
      } else {
        this.serverWorkingCount = 0
        this.workingHydrated = false
      }
      return
    }
    if (this.workingOps.length > 0) {
      this.serverWorkingCount = this.workingOps.length
      this.workingHydrated = true
    }
  }

  hydrateWorkingOps(ops: OverlayItemOp[]): void {
    this.workingOps = ops.map(cloneOp)
    this.undoStack.length = 0
    this.undoStack.push(...ops.map(cloneOp))
    this.redoStack.length = 0
    this.serverWorkingCount = ops.length
    this.workingHydrated = true
    this.unsyncedWorkingOps = null
  }

  private ensureWritable(): void {
    if (!this.workingHydrated) {
      throw workingNotHydratedError()
    }
  }

  private enqueueMutation<T>(task: () => Promise<T>): Promise<T> {
    const run = this.mutationTail.then(task, task)
    this.mutationTail = run.then(() => undefined, () => undefined)
    return run
  }

  private async syncWorkingOpsNow(ops: OverlayItemOp[]): Promise<void> {
    const nextOps = ops.map(cloneOp)
    const previousOps = this.workingOps.map(cloneOp)
    const previousHydrated = this.workingHydrated
    const previousServerCount = this.serverWorkingCount

    await this.api.discardOverlayWorking(this.overlayId)
    if (nextOps.length === 0) {
      this.workingOps = []
      this.workingHydrated = true
      this.serverWorkingCount = 0
      this.unsyncedWorkingOps = null
      return
    }
    try {
      await this.api.putOverlayWorking(this.overlayId, nextOps)
    } catch (error) {
      let recovered = false
      if (previousOps.length > 0) {
        try {
          await this.api.putOverlayWorking(this.overlayId, previousOps)
          recovered = true
        } catch {
          recovered = false
        }
      } else if (previousHydrated && previousServerCount === 0) {
        recovered = true
      }
      this.workingOps = previousOps
      this.workingHydrated = previousHydrated
      this.serverWorkingCount = previousServerCount
      if (recovered) {
        this.unsyncedWorkingOps = null
      } else if (previousOps.length > 0) {
        this.unsyncedWorkingOps = previousOps.map(cloneOp)
      } else {
        this.unsyncedWorkingOps = null
      }
      throw error
    }
    this.workingOps = nextOps
    this.workingHydrated = true
    this.serverWorkingCount = nextOps.length
    this.unsyncedWorkingOps = null
  }

  async syncWorkingOps(ops: OverlayItemOp[]): Promise<void> {
    return this.enqueueMutation(() => this.syncWorkingOpsNow(ops))
  }

  async retryWorkingSync(): Promise<void> {
    return this.enqueueMutation(async () => {
      this.ensureWritable()
      const pending = this.unsyncedWorkingOps
      if (!pending) return
      await this.syncWorkingOpsNow(pending)
    })
  }

  async pushOp(op: OverlayItemOp): Promise<void> {
    return this.enqueueMutation(async () => {
      this.ensureWritable()
      const nextOps = [...this.workingOps, cloneOp(op)]
      await this.syncWorkingOpsNow(nextOps)
      this.undoStack.push(cloneOp(op))
      this.redoStack.length = 0
    })
  }

  async undo(): Promise<OverlayItemOp | null> {
    return this.enqueueMutation(async () => {
      if (this.undoStack.length === 0) return null
      this.ensureWritable()
      const op = this.undoStack[this.undoStack.length - 1]
      const remaining = removeLastOp(this.workingOps, op)
      await this.syncWorkingOpsNow(remaining)
      this.undoStack.pop()
      this.redoStack.push(cloneOp(op))
      return op
    })
  }

  async redo(): Promise<OverlayItemOp | null> {
    return this.enqueueMutation(async () => {
      if (this.redoStack.length === 0) return null
      this.ensureWritable()
      const op = this.redoStack[this.redoStack.length - 1]
      await this.syncWorkingOpsNow([...this.workingOps, cloneOp(op)])
      this.redoStack.pop()
      this.undoStack.push(cloneOp(op))
      return op
    })
  }

  reset(): void {
    this.undoStack.length = 0
    this.redoStack.length = 0
    this.workingOps = []
    this.serverWorkingCount = 0
    this.workingHydrated = true
    this.unsyncedWorkingOps = null
  }

  async createNode(input: EntityRegOpInput): Promise<OverlayItemOp> {
    const op = buildEntityRegOp({
      ...input,
      ownerSpacePath: input.ownerSpacePath || this.spacePath,
    })
    await this.pushOp(op)
    return op
  }

  async removeNode(entityId: string): Promise<OverlayItemOp> {
    const op = buildDeleteNodeOp(entityId)
    await this.pushOp(op)
    return op
  }

  async retractEdge(input: TombstoneOpInput): Promise<OverlayItemOp> {
    const op = buildTombstoneOp(input)
    await this.pushOp(op)
    return op
  }

  async restoreEdge(input: TombstoneOpInput): Promise<OverlayItemOp | null> {
    return this.enqueueMutation(async () => {
      this.ensureWritable()
      const probe = buildTombstoneOp(input)
      const index = this.workingOps.findIndex((entry) => sameOp(entry, probe))
      if (index === -1) return null
      const removed = this.workingOps[index]
      const remaining = this.workingOps.filter((_, entryIndex) => entryIndex !== index)
      await this.syncWorkingOpsNow(remaining)
      const undoIndex = this.undoStack.findIndex((entry) => sameOp(entry, removed))
      if (undoIndex !== -1) this.undoStack.splice(undoIndex, 1)
      return removed
    })
  }

  async proposePeerLink(input: PeerLinkOpInput): Promise<OverlayItemOp> {
    const op = buildPeerLinkProposeOp({
      ...input,
      sourceSpacePath: input.sourceSpacePath || this.spacePath,
    })
    await this.pushOp(op)
    return op
  }

  async revokePeerLink(input: PeerLinkOpInput): Promise<OverlayItemOp> {
    const op = buildPeerLinkRevokeOp(input)
    await this.pushOp(op)
    return op
  }
}

export type OverlayControlTab = 'description' | 'comments' | 'versions'

export interface OverlayControlSession {
  overlayId: string
  api: OverlayApi
  stack: OverlayUndoStack
  revisions: OverlayRevision[]
  comments: OverlayComment[]
  activeTab: OverlayControlTab
  revisionsLoaded: boolean
  commentsLoaded: boolean
}

const sessions = new Map<string, OverlayControlSession>()

export function reactiveStack(stack: OverlayUndoStack): OverlayUndoStack {
  return reactive(stack) as OverlayUndoStack
}

export function getOverlayControlSession(
  overlayId: string,
  options: { api?: OverlayApi; stack?: OverlayUndoStack; workingOps?: OverlayItemOp[] } = {},
): OverlayControlSession {
  const existing = sessions.get(overlayId)
  if (existing) {
    if (options.api && existing.api !== options.api) existing.api = options.api
    if (options.stack) {
      const proxied = reactiveStack(options.stack)
      if (existing.stack !== proxied) existing.stack = proxied
    }
    if (options.workingOps && existing.stack.workingOps.length === 0) {
      existing.stack.hydrateWorkingOps(options.workingOps)
    }
    return existing
  }
  const api = options.api ?? new HttpOverlayApi()
  const stack = options.stack ? reactiveStack(options.stack) : reactiveStack(new OverlayUndoStack(api, overlayId))
  if (options.workingOps && stack.workingOps.length === 0) {
    stack.hydrateWorkingOps(options.workingOps)
  }
  const session = reactive({
    overlayId,
    api,
    stack,
    revisions: [],
    comments: [],
    activeTab: 'description',
    revisionsLoaded: false,
    commentsLoaded: false,
  }) as unknown as OverlayControlSession
  sessions.set(overlayId, session)
  return session
}

export function resetOverlayControlSessions(): void {
  sessions.clear()
}
