import type {
  GraphClaimNode,
  GraphEdge,
  GraphNode,
  GraphObservationNode,
  GraphPreviewResp,
} from './graphApi'

export type GraphNodeKind = 'entity' | 'opaque' | 'claim' | 'observation'
export type GraphStatusFilter = 'all' | 'active' | 'pending' | 'disconnected'
export type StatusBucket = 'active' | 'pending' | 'disconnected'

export interface LayoutNode {
  id: string
  kind: GraphNodeKind
  x: number
  y: number
  radius: number
  ring: number
  branchId?: string
  parentId?: string
  entityId?: string
  claimId?: string
  linkId?: string
  linkVersion?: number
  linkStatus?: string
  epistemicStatus?: string
  pendingSide?: string
  obsId?: string
  predicate?: string
  fromEntity?: string
  toEntity?: string
  status?: string
  statusBucket?: StatusBucket
  label?: string
  displayName?: string
  title?: string
  opaque?: boolean
  foldedSuperNode?: boolean
  degree?: number
  visibility?: string
  visibleSpaces?: string[]
  args?: string[]
  polarity?: string
  rootObsIds?: string[]
  supportingRootObsIds?: string[]
  refutingRootObsIds?: string[]
  standalone?: boolean
  spacePath?: string
  observation?: GraphObservationNode
}

export interface LayoutEdge {
  id: string
  from: string
  to: string
  kind: 'relation' | 'observation'
  status?: string
  statusBucket?: StatusBucket
}

export interface ExpansionRecord {
  anchorId: string
  nodes: string[]
  edges: string[]
}

export interface LayoutState {
  nodes: Record<string, LayoutNode>
  edges: LayoutEdge[]
  rootId: string
  layoutMode?: 'radial' | 'network'
  expanded: Record<string, boolean>
  childrenByParent: Record<string, string[]>
  branchAngles: Record<string, number>
  canonicalBranchAngles?: Record<string, number>
  baselineNodeIds?: Record<string, boolean>
  baselineEdgeIds?: Record<string, boolean>
  expansionLedger?: Record<string, ExpansionRecord>
}

export interface WorldBounds {
  width?: number
  height?: number
  minX?: number
  minY?: number
  maxX?: number
  maxY?: number
}

export interface ViewportTransform {
  scale: number
  x: number
  y: number
}

export interface ClippedEdge {
  x1: number
  y1: number
  x2: number
  y2: number
  angle: number
}

export const SCAN_DIRECTIONS = 24
export const RING_STEP = 120
export const RING_BASE = 20
export const ENTITY_RADIUS = 30
export const OPAQUE_RADIUS = 26
export const CLAIM_RADIUS = 16
export const OBSERVATION_RADIUS = 10
export const SUPER_NODE_RADIUS = 34
export const OBSERVATION_FLANK = 58
export const COLLISION_MARGIN = 18

export function ringRadius(ring: number): number {
  if (ring <= 0) return 0
  return RING_BASE + RING_STEP * ring
}

function normalizeAngle(angle: number): number {
  const twoPi = Math.PI * 2
  let value = angle % twoPi
  if (value < 0) value += twoPi
  return value
}

function angleDelta(from: number, to: number): number {
  const twoPi = Math.PI * 2
  let delta = (to - from) % twoPi
  if (delta > Math.PI) delta -= twoPi
  if (delta < -Math.PI) delta += twoPi
  return delta
}

export function standaloneClaimNodeId(claim: GraphClaimNode): string {
  return `claim:${claim.space_path ?? ''}:${claim.claim_id}`
}

export function edgeClaimNodeId(edge: GraphEdge): string {
  if (edge.link_id && edge.link_id.trim() !== '') {
    return `edge:${edge.link_id}`
  }
  return `edge:${edge.space_path}|${edge.from_entity}|${edge.predicate}|${edge.to_entity}`
}

export function observationNodeId(obs: GraphObservationNode, index = 0): string {
  return `obs:${obs.obs_id}:${obs.claim_id ?? obs.entity_id ?? ''}:${index}`
}

/**
 * Stable evidence-node identity across incremental responses: keyed by the
 * namespaced observation root (or claim/entity fallback) and the intended
 * diamond owner. The parent suffix is unconditional so a shared root does not
 * change ID when a second diamond joins the response.
 */
export function observationNodeKey(
  obs: GraphObservationNode,
  index: number,
  parentClaim: string,
): string {
  const root = (obs.obs_id ?? '').trim()
  if (root !== '') return `obs:${root}:${parentClaim}`
  return `${observationNodeId(obs, index)}:${parentClaim}`
}

export function linkStatusBucket(status?: string): StatusBucket | undefined {
  switch ((status ?? '').toUpperCase()) {
    case 'ACTIVE':
      return 'active'
    case 'PENDING_SOURCE':
    case 'PENDING_TARGET':
      return 'pending'
    case 'REJECTED':
    case 'REVOKED':
      return 'disconnected'
    default:
      return undefined
  }
}

export function epistemicStatusBucket(status?: string): StatusBucket | undefined {
  switch ((status ?? '').toUpperCase()) {
    case 'SUPPORTED':
      return 'active'
    case 'UNKNOWN':
    case 'CONTESTED':
      return 'pending'
    case 'REFUTED':
    case 'WITHDRAWN':
      return 'disconnected'
    default:
      return undefined
  }
}

/**
 * Governance (link) and epistemic status are independent axes. The combined
 * filter bucket keeps both visible: a contested/refuted claim is never masked
 * by an ACTIVE link. Precedence: disconnected > pending > active.
 */
export function combineStatusBucket(
  linkStatus?: string,
  epistemicStatus?: string,
  isCandidate = false,
): StatusBucket {
  const fromLink = linkStatusBucket(linkStatus)
  const fromEpistemic = epistemicStatusBucket(epistemicStatus)
  if (fromLink === 'disconnected' || fromEpistemic === 'disconnected') return 'disconnected'
  if (fromLink === 'pending' || fromEpistemic === 'pending' || isCandidate) return 'pending'
  if (fromLink === 'active' || fromEpistemic === 'active') return 'active'
  return 'active'
}

function claimStatusBucket(edge?: GraphEdge, claim?: GraphClaimNode): StatusBucket {
  if (edge) {
    return combineStatusBucket(edge.link_status, edge.epistemic_status, edge.is_candidate === true)
  }
  return combineStatusBucket(undefined, claim?.epistemic_status)
}

function nodeRadiusForEntity(node: GraphNode): number {
  if (node.opaque) return OPAQUE_RADIUS
  if (node.folded_super_node) return SUPER_NODE_RADIUS
  return ENTITY_RADIUS
}

function observationParentIds(
  obs: GraphObservationNode,
  claimNodes: Record<string, LayoutNode>,
): string[] {
  const parents = new Set<string>()
  const obsRoot = (obs.obs_id ?? '').trim()
  const obsClaim = (obs.claim_id ?? '').trim()
  const obsSpace = (obs.space_path ?? '').trim()
  for (const node of Object.values(claimNodes)) {
    if (node.kind !== 'claim') continue
    const nodeSpace = (node.spacePath ?? '').trim()
    const spaceCompatible = obsSpace === '' || nodeSpace === '' || obsSpace === nodeSpace
    if (node.standalone) {
      const claimMatch = obsClaim !== '' && node.claimId === obsClaim && spaceCompatible
      const rootMatch =
        obsRoot !== '' &&
        (node.rootObsIds ?? []).includes(obsRoot) &&
        (obsClaim === '' || node.claimId === obsClaim) &&
        spaceCompatible
      if (claimMatch || rootMatch) parents.add(node.id)
      continue
    }
    const roots = [
      ...(node.rootObsIds ?? []),
      ...(node.supportingRootObsIds ?? []),
      ...(node.refutingRootObsIds ?? []),
    ]
    if (obsRoot !== '' && roots.includes(obsRoot)) {
      parents.add(node.id)
      continue
    }
    // Exact link identity only (never an incident-edge guess): covers fixtures
    // where the fact claim_id coincides with the link_id.
    if (obsClaim !== '' && node.linkId === obsClaim && spaceCompatible) {
      parents.add(node.id)
    }
  }
  return [...parents].sort()
}

interface RawElement {
  nodes: Record<string, LayoutNode>
  edges: LayoutEdge[]
  rootId: string
  branchOrder: string[]
  branchAngles: Record<string, number>
  entityDepth: Record<string, number>
  branchOf: Record<string, string>
}

function extractElements(resp: GraphPreviewResp): RawElement {
  const rootId = resp.root_entity_id
  const entityInputs = new Map<string, GraphNode>()
  for (const node of resp.nodes ?? []) {
    if (node && typeof node.entity_id === 'string' && node.entity_id !== '') {
      entityInputs.set(node.entity_id, node)
    }
  }

  const edges = resp.edges ?? []
  for (const edge of edges) {
    if (!entityInputs.has(edge.from_entity)) {
      entityInputs.set(edge.from_entity, { entity_id: edge.from_entity })
    }
    if (!entityInputs.has(edge.to_entity)) {
      entityInputs.set(edge.to_entity, { entity_id: edge.to_entity })
    }
  }
  for (const obs of resp.observations ?? []) {
    if (obs.entity_id && !entityInputs.has(obs.entity_id)) {
      entityInputs.set(obs.entity_id, { entity_id: obs.entity_id })
    }
  }
  if (!entityInputs.has(rootId)) {
    entityInputs.set(rootId, { entity_id: rootId })
  }

  const nodes: Record<string, LayoutNode> = {}
  for (const input of entityInputs.values()) {
    const opaque = input.opaque === true || input.entity_id.startsWith('opaque:')
    nodes[input.entity_id] = {
      id: input.entity_id,
      kind: opaque ? 'opaque' : 'entity',
      x: 0,
      y: 0,
      radius: nodeRadiusForEntity(input),
      ring: 0,
      entityId: input.entity_id,
      label: opaque ? '[无权查看]' : input.label || input.entity_id,
      displayName: opaque ? undefined : input.label?.trim() || undefined,
      opaque,
      foldedSuperNode: input.folded_super_node === true,
      degree: input.total_degree,
      visibility: opaque ? undefined : input.visibility,
      visibleSpaces: opaque ? undefined : input.visible_spaces,
      statusBucket: 'active',
    }
  }

  const entityAdjacency = new Map<string, Set<string>>()
  for (const id of entityInputs.keys()) entityAdjacency.set(id, new Set())
  for (const edge of edges) {
    entityAdjacency.get(edge.from_entity)?.add(edge.to_entity)
    entityAdjacency.get(edge.to_entity)?.add(edge.from_entity)
  }

  const entityDepth: Record<string, number> = { [rootId]: 0 }
  const branchOf: Record<string, string> = {}
  const branchOrder: string[] = []
  const queue: string[] = [rootId]
  const visited = new Set<string>([rootId])
  while (queue.length > 0) {
    const current = queue.shift() as string
    const currentDepth = entityDepth[current] ?? 0
    const currentBranch = branchOf[current]
    const neighbors = [...(entityAdjacency.get(current) ?? [])].sort()
    for (const neighbor of neighbors) {
      if (visited.has(neighbor)) continue
      visited.add(neighbor)
      entityDepth[neighbor] = currentDepth + 1
      const branch = current === rootId ? neighbor : currentBranch
      branchOf[neighbor] = branch
      if (branch && !branchOrder.includes(branch)) branchOrder.push(branch)
      queue.push(neighbor)
    }
  }

  for (const [id, node] of Object.entries(nodes)) {
    if (id === rootId) {
      node.ring = 0
      continue
    }
    const depth = entityDepth[id]
    if (depth === undefined) {
      // Unreached / disconnected entities must NEVER fall back to ring 0 (0, 0),
      // which stacks them directly on top of the root node. Give each its own spoke on ring 2.
      entityDepth[id] = 1
      branchOf[id] = id
      if (!branchOrder.includes(id)) branchOrder.push(id)
      node.ring = 2
      node.branchId = id
    } else {
      node.ring = depth * 2
      node.branchId = branchOf[id] ?? id
      if (!branchOrder.includes(node.branchId)) branchOrder.push(node.branchId)
    }
  }

  const claimNodes: Record<string, LayoutNode> = {}
  const visualEdges: LayoutEdge[] = []

  for (const edge of edges) {
    const claimId = edgeClaimNodeId(edge)
    const depthFrom = entityDepth[edge.from_entity] ?? 0
    const depthTo = entityDepth[edge.to_entity] ?? 0
    const maxDepth = Math.max(depthFrom, depthTo)
    const ring = maxDepth === 0 ? 1 : 2 * maxDepth - 1
    const branch =
      branchOf[edge.from_entity] ??
      branchOf[edge.to_entity] ??
      (edge.from_entity === rootId ? edge.to_entity : edge.from_entity)
    if (branch && !branchOrder.includes(branch)) branchOrder.push(branch)
    const bucket = claimStatusBucket(edge)
    const node: LayoutNode = {
      id: claimId,
      kind: 'claim',
      x: 0,
      y: 0,
      radius: CLAIM_RADIUS,
      ring,
      branchId: branch,
      claimId: edge.link_id ?? claimId,
      linkId: edge.link_id,
      linkVersion: edge.link_version,
      linkStatus: edge.link_status,
      epistemicStatus: edge.epistemic_status,
      pendingSide: edge.pending_side,
      predicate: edge.predicate,
      fromEntity: edge.from_entity,
      toEntity: edge.to_entity,
      status: edge.epistemic_status || edge.link_status,
      statusBucket: bucket,
      label: edge.predicate,
      rootObsIds: edge.root_obs_ids,
      supportingRootObsIds: edge.supporting_root_obs_ids,
      refutingRootObsIds: edge.refuting_root_obs_ids,
      spacePath: edge.space_path,
    }
    claimNodes[claimId] = node
    visualEdges.push({
      id: `${claimId}:from`,
      from: edge.from_entity,
      to: claimId,
      kind: 'relation',
      status: node.status,
      statusBucket: bucket,
    })
    visualEdges.push({
      id: `${claimId}:to`,
      from: claimId,
      to: edge.to_entity,
      kind: 'relation',
      status: node.status,
      statusBucket: bucket,
    })
  }

  for (const claim of resp.standalone_claims ?? []) {
    const claimId = standaloneClaimNodeId(claim)
    const anchor = claim.entity_id && entityInputs.has(claim.entity_id) ? claim.entity_id : rootId
    const anchorDepth = entityDepth[anchor] ?? 0
    const ring = anchorDepth === 0 ? 1 : 2 * anchorDepth + 1
    const branch = branchOf[anchor] ?? claimId
    if (branch && !branchOrder.includes(branch)) branchOrder.push(branch)
    const bucket = claimStatusBucket(undefined, claim)
    const node: LayoutNode = {
      id: claimId,
      kind: 'claim',
      x: 0,
      y: 0,
      radius: CLAIM_RADIUS,
      ring,
      branchId: branch,
      claimId: claim.claim_id,
      entityId: claim.entity_id ?? anchor,
      predicate: claim.predicate,
      fromEntity: claim.entity_id ?? anchor,
      args: claim.args,
      polarity: claim.polarity,
      epistemicStatus: claim.epistemic_status,
      status: claim.epistemic_status,
      statusBucket: bucket,
      label: claim.predicate,
      rootObsIds: claim.root_obs_ids,
      standalone: true,
      spacePath: claim.space_path,
    }
    claimNodes[claimId] = node
    visualEdges.push({
      id: `${claimId}:entity`,
      from: anchor,
      to: claimId,
      kind: 'relation',
      status: node.status,
      statusBucket: bucket,
    })
  }

  const observations: Record<string, LayoutNode> = {}
  const observationCounter = new Map<string, number>()
  const seenObservationKeys = new Set<string>()
  for (const obs of resp.observations ?? []) {
    const base = `${obs.obs_id}:${obs.claim_id ?? obs.entity_id ?? ''}`
    const index = observationCounter.get(base) ?? 0
    observationCounter.set(base, index + 1)
    const parentIds = observationParentIds(obs, claimNodes)
    for (const parentClaim of parentIds) {
      const parentNode = claimNodes[parentClaim]
      if (!parentNode) continue
      const obsId = observationNodeKey(obs, index, parentClaim)
      if (seenObservationKeys.has(obsId)) continue
      seenObservationKeys.add(obsId)
      const bucket = parentNode.statusBucket ?? 'active'
      const label = obs.title || obs.excerpt || obs.obs_id
      observations[obsId] = {
        id: obsId,
        kind: 'observation',
        x: 0,
        y: 0,
        radius: OBSERVATION_RADIUS,
        ring: parentNode.ring,
        branchId: parentNode.branchId,
        parentId: parentNode.id,
        obsId: obs.obs_id,
        claimId: obs.claim_id,
        entityId: obs.entity_id,
        label,
        title: obs.title,
        statusBucket: bucket,
        observation: obs,
        spacePath: obs.space_path,
      }
      // Scheme B: evidence arrows point from the observation circle to the diamond.
      visualEdges.push({
        id: `${obsId}:edge`,
        from: obsId,
        to: parentNode.id,
        kind: 'observation',
        statusBucket: bucket,
      })
    }
  }

  const allNodes: Record<string, LayoutNode> = { ...nodes, ...claimNodes, ...observations }
  const branchAngles: Record<string, number> = {}
  const count = branchOrder.length
  branchOrder.forEach((branch, index) => {
    branchAngles[branch] = -Math.PI / 2 + (index * Math.PI * 2) / Math.max(count, 1)
  })

  return {
    nodes: allNodes,
    edges: visualEdges,
    rootId,
    branchOrder,
    branchAngles,
    entityDepth,
    branchOf,
  }
}

function initialPositionElements(raw: RawElement): LayoutState {
  const nodes: Record<string, LayoutNode> = {}
  for (const [id, node] of Object.entries(raw.nodes)) {
    nodes[id] = { ...node }
  }
  const root = nodes[raw.rootId]
  if (root) {
    root.x = 0
    root.y = 0
    root.ring = 0
  }

  const grouped = new Map<string, LayoutNode[]>()
  for (const node of Object.values(nodes)) {
    if (node.id === raw.rootId) continue
    if (node.kind === 'observation') continue
    const key = `${node.branchId ?? '__root__'}|${node.ring}`
    const list = grouped.get(key) ?? []
    list.push(node)
    grouped.set(key, list)
  }

  const branchCount = Object.keys(raw.branchAngles).length
  const effectiveRingRadius = (ring: number): number => {
    if (ring <= 0) return 0
    if (branchCount <= 8) return ringRadius(ring)
    const minRing1 = Math.max(ringRadius(1), (branchCount * 96) / (Math.PI * 2))
    const step = 156
    return minRing1 + (ring - 1) * step
  }

  for (const list of grouped.values()) {
    list.sort((a, b) => a.id.localeCompare(b.id))
    const branch = list[0]?.branchId
    const baseAngle = branch && raw.branchAngles[branch] !== undefined ? raw.branchAngles[branch] : 0
    const count = list.length
    for (let i = 0; i < count; i += 1) {
      const node = list[i]
      const spread = count > 1 ? Math.min(0.22, (Math.PI * 0.5) / (count + 1)) : 0
      const angle = baseAngle + (i - (count - 1) / 2) * spread
      const radius = effectiveRingRadius(node.ring)
      node.x = Math.cos(angle) * radius
      node.y = Math.sin(angle) * radius
      node.parentId = node.parentId ?? raw.rootId
    }
  }

  const observationsByParent = new Map<string, LayoutNode[]>()
  for (const node of Object.values(nodes)) {
    if (node.kind !== 'observation') continue
    const parentId = node.parentId ?? raw.rootId
    const list = observationsByParent.get(parentId) ?? []
    list.push(node)
    observationsByParent.set(parentId, list)
  }
  for (const [parentId, list] of observationsByParent.entries()) {
    list.sort((a, b) => a.id.localeCompare(b.id))
    const parent = nodes[parentId]
    if (!parent) continue
    const baseAngle = Math.atan2(parent.y, parent.x)
    const parentRing = parent.ring
    const count = list.length
    for (let i = 0; i < count; i += 1) {
      const node = list[i]
      const flank = count === 1 ? 0.42 : -0.55 + (i * 1.1) / Math.max(count - 1, 1)
      const angle = baseAngle + flank
      const radius = effectiveRingRadius(parentRing) + OBSERVATION_FLANK
      node.x = Math.cos(angle) * radius
      node.y = Math.sin(angle) * radius
    }
  }

  // Deterministic radial collision resolution: if dense branches or many siblings
  // overlap on the same ring, push colliding non-root nodes radially outward along
  // their own spoke angle so zero nodes stack on top of each other and zero edge
  // crossings are introduced.
  const nonRoot = Object.values(nodes)
    .filter((node) => node.id !== raw.rootId)
    .sort((a, b) => a.ring - b.ring || a.id.localeCompare(b.id))
  const placed: LayoutNode[] = root ? [root] : []
  for (const node of nonRoot) {
    let angle = Math.atan2(node.y, node.x)
    let dist = Math.hypot(node.x, node.y)
    if (dist < 1e-3) {
      angle =
        node.branchId && raw.branchAngles[node.branchId] !== undefined
          ? raw.branchAngles[node.branchId]
          : 0
      dist = ringRadius(Math.max(node.ring, 1))
      node.x = Math.cos(angle) * dist
      node.y = Math.sin(angle) * dist
    }
    for (let attempt = 0; attempt < 48; attempt += 1) {
      let collided = false
      for (const other of placed) {
        const minDist = node.radius + other.radius + COLLISION_MARGIN
        if (Math.hypot(node.x - other.x, node.y - other.y) < minDist - 0.5) {
          collided = true
          break
        }
      }
      if (!collided) break
      dist += Math.max(node.radius * 2 + COLLISION_MARGIN, 48)
      node.x = Math.cos(angle) * dist
      node.y = Math.sin(angle) * dist
    }
    placed.push(node)
  }

  return {
    nodes,
    edges: raw.edges.map((edge) => ({ ...edge })),
    rootId: raw.rootId,
    expanded: {},
    childrenByParent: {},
    branchAngles: { ...raw.branchAngles },
    canonicalBranchAngles: { ...raw.branchAngles },
  }
}

export function buildInitialLayout(resp: GraphPreviewResp): LayoutState {
  const raw = extractElements(resp)
  const state = initialPositionElements(raw)
  const baselineNodeIds: Record<string, boolean> = {}
  for (const id of Object.keys(state.nodes)) baselineNodeIds[id] = true
  const baselineEdgeIds: Record<string, boolean> = {}
  for (const edge of state.edges) baselineEdgeIds[edge.id] = true
  return {
    ...state,
    layoutMode: 'radial',
    baselineNodeIds,
    baselineEdgeIds,
    expansionLedger: {},
  }
}

function pointToSegmentDistance(
  px: number,
  py: number,
  ax: number,
  ay: number,
  bx: number,
  by: number,
): number {
  const dx = bx - ax
  const dy = by - ay
  const lenSq = dx * dx + dy * dy
  if (lenSq <= 1e-9) return Math.hypot(px - ax, py - ay)
  const t = Math.max(0, Math.min(1, ((px - ax) * dx + (py - ay) * dy) / lenSq))
  return Math.hypot(px - (ax + t * dx), py - (ay + t * dy))
}

function countEntityEdgeCrossings(
  pos: Record<string, { x: number; y: number }>,
  pairs: Array<[string, string]>,
): number {
  let crossings = 0
  for (let i = 0; i < pairs.length; i += 1) {
    const [a1, b1] = pairs[i]
    const p1 = pos[a1]
    const q1 = pos[b1]
    if (!p1 || !q1) continue
    for (let j = i + 1; j < pairs.length; j += 1) {
      const [a2, b2] = pairs[j]
      if (a1 === a2 || a1 === b2 || b1 === a2 || b1 === b2) continue
      const p2 = pos[a2]
      const q2 = pos[b2]
      if (!p2 || !q2) continue
      if (segmentsIntersect(p1, q1, p2, q2)) crossings += 1
    }
  }
  return crossings
}

function placeBetweenEndpoints(
  claims: LayoutNode[],
  fromPos: { x: number; y: number },
  toPos: { x: number; y: number },
  spacing = 68,
): void {
  const midX = (fromPos.x + toPos.x) / 2
  const midY = (fromPos.y + toPos.y) / 2
  const dx = toPos.x - fromPos.x
  const dy = toPos.y - fromPos.y
  const len = Math.hypot(dx, dy)
  const nx = len > 1e-6 ? -dy / len : 0
  const ny = len > 1e-6 ? dx / len : 1
  const ordered = [...claims].sort((a, b) => a.id.localeCompare(b.id))
  const count = ordered.length
  for (let i = 0; i < count; i += 1) {
    const offset = (i - (count - 1) / 2) * spacing
    ordered[i].x = midX + nx * offset
    ordered[i].y = midY + ny * offset
  }
}

interface NodeAABB {
  halfW: number
  halfH: number
}

function realNodeAABB(node: LayoutNode): NodeAABB {
  if (node.kind === 'entity' || node.kind === 'opaque') {
    // Hexagon + '+' badge + wide horizontal Chinese label underneath.
    return { halfW: 86, halfH: 50 }
  }
  if (node.kind === 'claim') {
    return { halfW: 54, halfH: 26 }
  }
  return { halfW: 48, halfH: 20 }
}

function allPairsShortestPaths(
  compIds: string[],
  adj: Map<string, Set<string>>,
): number[][] {
  const n = compIds.length
  const indexOf = new Map<string, number>()
  compIds.forEach((id, i) => indexOf.set(id, i))
  const dist: number[][] = Array.from({ length: n }, () => Array<number>(n).fill(n))
  for (let s = 0; s < n; s += 1) {
    dist[s][s] = 0
    const q: number[] = [s]
    let head = 0
    while (head < q.length) {
      const u = q[head++]
      const d = dist[s][u]
      for (const nbrId of adj.get(compIds[u]) ?? []) {
        const v = indexOf.get(nbrId)
        if (v !== undefined && dist[s][v] > d + 1) {
          dist[s][v] = d + 1
          q.push(v)
        }
      }
    }
  }
  return dist
}

/**
 * Deterministic Stress Majorization (Gansner–Koren–North 2004):
 * Maps graph-theoretic shortest-path distances to target geometric distances
 * with monotonic energy descent, unfolding triangles/rings cleanly without
 * spring oscillation.
 */
function layoutComponentStressMajorization(
  compIds: string[],
  compPairs: Array<[string, string]>,
  adj: Map<string, Set<string>>,
  pairClaims: Map<string, LayoutNode[]>,
): Record<string, { x: number; y: number }> {
  const n = compIds.length
  const pos: Record<string, { x: number; y: number }> = {}
  const idealEdge = 215

  if (n === 1) {
    pos[compIds[0]] = { x: 0, y: 0 }
    return pos
  }
  if (n === 2) {
    const [a, b] = compIds
    const [lo, hi] = a < b ? [a, b] : [b, a]
    const parallel = pairClaims.get(`${lo}||${hi}`)?.length ?? 1
    const span = idealEdge + Math.max(0, parallel - 1) * 28
    pos[a] = { x: -span / 2, y: 0 }
    pos[b] = { x: span / 2, y: 0 }
    return pos
  }
  if (n === 3) {
    // 3-node triangle or 3-node chain: crisp symmetric geometry.
    const isTriangle = compPairs.length >= 3
    if (isTriangle) {
      const r = idealEdge / Math.sqrt(3)
      compIds.forEach((id, i) => {
        const angle = -Math.PI / 2 + (i * Math.PI * 2) / 3
        pos[id] = { x: Math.cos(angle) * r, y: Math.sin(angle) * r }
      })
    } else {
      const center = compIds.find((id) => (adj.get(id)?.size ?? 0) === 2) ?? compIds[1]
      const ends = compIds.filter((id) => id !== center)
      pos[ends[0]] = { x: -idealEdge, y: 0 }
      pos[center] = { x: 0, y: 0 }
      pos[ends[1]] = { x: idealEdge, y: 0 }
    }
    return pos
  }

  // For very large components (> 200 entities), skip O(n^2) all-pairs stress
  // majorization and lay out deterministically in O(n) BFS concentric rings
  // so the browser main thread never freezes.
  if (n > 200) {
    const orderedLarge: string[] = []
    const depthOf = new Map<string, number>()
    const seedLarge = [...compIds].sort(
      (a, b) => (adj.get(b)?.size ?? 0) - (adj.get(a)?.size ?? 0) || a.localeCompare(b),
    )[0]
    depthOf.set(seedLarge, 0)
    const qLarge = [seedLarge]
    let head = 0
    while (head < qLarge.length) {
      const cur = qLarge[head++]
      const d = depthOf.get(cur) ?? 0
      orderedLarge.push(cur)
      for (const nbr of [...(adj.get(cur) ?? [])].sort()) {
        if (!depthOf.has(nbr)) {
          depthOf.set(nbr, d + 1)
          qLarge.push(nbr)
        }
      }
    }
    const byLayer = new Map<number, string[]>()
    for (const id of orderedLarge) {
      const d = depthOf.get(id) ?? 0
      const list = byLayer.get(d) ?? []
      list.push(id)
      byLayer.set(d, list)
    }
    let radius = 0
    for (const [layer, ids] of [...byLayer.entries()].sort((a, b) => a[0] - b[0])) {
      if (layer === 0 && ids.length === 1) {
        pos[ids[0]] = { x: 0, y: 0 }
        continue
      }
      const neededR = Math.max(radius + 190, (ids.length * 165) / (Math.PI * 2))
      radius = neededR
      ids.forEach((id, idx) => {
        const angle = -Math.PI / 2 + (idx * Math.PI * 2) / ids.length
        pos[id] = { x: Math.cos(angle) * radius * 1.15, y: Math.sin(angle) * radius * 0.85 }
      })
    }
    return pos
  }

  // Deterministic BFS ordering on an initial ellipse to start near planar.
  const ordered: string[] = []
  const seen = new Set<string>()
  const seed = [...compIds].sort(
    (a, b) => (adj.get(b)?.size ?? 0) - (adj.get(a)?.size ?? 0) || a.localeCompare(b),
  )[0]
  seen.add(seed)
  const queue = [seed]
  while (queue.length > 0) {
    const cur = queue.shift() as string
    ordered.push(cur)
    const nbrs = [...(adj.get(cur) ?? [])].sort()
    for (const nbr of nbrs) {
      if (!seen.has(nbr)) {
        seen.add(nbr)
        queue.push(nbr)
      }
    }
  }

  const initR = Math.max(idealEdge * 0.75, (n * 95) / (Math.PI * 2))
  const xs = new Array<number>(n)
  const ys = new Array<number>(n)
  ordered.forEach((_, i) => {
    const angle = -Math.PI / 2 + (i * Math.PI * 2) / n
    xs[i] = Math.cos(angle) * initR * 1.15
    ys[i] = Math.sin(angle) * initR * 0.85
  })

  const graphDist = allPairsShortestPaths(ordered, adj)

  // Compute target distances D[i][j] and weights W[i][j] = 1 / D^2.
  const targetD: number[][] = Array.from({ length: n }, () => Array<number>(n).fill(0))
  const weightW: number[][] = Array.from({ length: n }, () => Array<number>(n).fill(0))
  for (let i = 0; i < n; i += 1) {
    for (let j = i + 1; j < n; j += 1) {
      const hops = graphDist[i][j]
      let baseLen = idealEdge
      if (hops === 1) {
        const [lo, hi] = ordered[i] < ordered[j] ? [ordered[i], ordered[j]] : [ordered[j], ordered[i]]
        const parallel = pairClaims.get(`${lo}||${hi}`)?.length ?? 1
        baseLen = idealEdge + Math.max(0, parallel - 1) * 28
      }
      const d = hops * baseLen
      const w = 1 / (d * d)
      targetD[i][j] = d
      targetD[j][i] = d
      weightW[i][j] = w
      weightW[j][i] = w
    }
  }

  // Monotonic Stress Majorization (adaptive iteration budget to keep < 25ms).
  const stressIters = n <= 60 ? 45 : n <= 120 ? 22 : 12
  for (let iter = 0; iter < stressIters; iter += 1) {
    for (let i = 0; i < n; i += 1) {
      let sumW = 0
      let sumX = 0
      let sumY = 0
      for (let j = 0; j < n; j += 1) {
        if (i === j) continue
        const w = weightW[i][j]
        const d = targetD[i][j]
        const dx = xs[i] - xs[j]
        const dy = ys[i] - ys[j]
        const curDist = Math.hypot(dx, dy)
        sumW += w
        if (curDist > 1e-6) {
          sumX += w * (xs[j] + (d * dx) / curDist)
          sumY += w * (ys[j] + (d * dy) / curDist)
        } else {
          const fallbackAngle = ((i * 7 + j * 13) % 24) * ((Math.PI * 2) / 24)
          sumX += w * (xs[j] + d * Math.cos(fallbackAngle))
          sumY += w * (ys[j] + d * Math.sin(fallbackAngle))
        }
      }
      if (sumW > 1e-12) {
        xs[i] = sumX / sumW
        ys[i] = sumY / sumW
      }
    }
  }

  ordered.forEach((id, i) => {
    pos[id] = { x: xs[i], y: ys[i] }
  })

  // 2-opt crossing reduction on small/medium components only (strict O(E^2) budget guard
  // so dense graphs never stall the main thread).
  if (compPairs.length <= 80) {
    let currentCrossings = countEntityEdgeCrossings(pos, compPairs)
    let evalBudget = 200
    for (let pass = 0; pass < 4 && currentCrossings > 0 && evalBudget > 0; pass += 1) {
      let improved = false
      for (let i = 0; i < compPairs.length && currentCrossings > 0 && evalBudget > 0; i += 1) {
        for (let j = i + 1; j < compPairs.length && currentCrossings > 0 && evalBudget > 0; j += 1) {
          const [a1, b1] = compPairs[i]
          const [a2, b2] = compPairs[j]
          if (a1 === a2 || a1 === b2 || b1 === a2 || b1 === b2) continue
          if (!segmentsIntersect(pos[a1], pos[b1], pos[a2], pos[b2])) continue
          const candidates: Array<[string, string]> = [
            [b1, a2],
            [b1, b2],
            [a1, a2],
            [a1, b2],
          ]
          for (const [u, v] of candidates) {
            if (evalBudget <= 0) break
            evalBudget -= 1
            const tmp = pos[u]
            pos[u] = pos[v]
            pos[v] = tmp
            const nextCrossings = countEntityEdgeCrossings(pos, compPairs)
            if (nextCrossings < currentCrossings) {
              currentCrossings = nextCrossings
              improved = true
              break
            }
            pos[v] = pos[u]
            pos[u] = tmp
          }
        }
      }
      if (!improved) break
    }
  }

  // Push entities away from unrelated edges & enforce real rectangular AABB separation
  // (wide horizontal Chinese labels need larger horizontal clearance than vertical).
  const entityHalfW = 92
  const entityHalfH = 56
  const minEdgeClearance = 68
  const aabbPasses = n <= 60 ? 24 : n <= 120 ? 10 : 6
  const checkEdgeClearance = compPairs.length <= 120
  for (let pass = 0; pass < aabbPasses; pass += 1) {
    let moved = false
    if (checkEdgeClearance) {
      for (const id of ordered) {
        const p = pos[id]
        for (const [u, v] of compPairs) {
          if (id === u || id === v) continue
          const a = pos[u]
          const b = pos[v]
          const dist = pointToSegmentDistance(p.x, p.y, a.x, a.y, b.x, b.y)
          if (dist < minEdgeClearance) {
            const sx = b.x - a.x
            const sy = b.y - a.y
            const sLen = Math.max(Math.hypot(sx, sy), 1)
            const t = Math.max(0, Math.min(1, ((p.x - a.x) * sx + (p.y - a.y) * sy) / (sLen * sLen)))
            const projX = a.x + t * sx
            const projY = a.y + t * sy
            let nx = p.x - projX
            let ny = p.y - projY
            const nLen = Math.hypot(nx, ny)
            if (nLen < 1e-3) {
              nx = -sy / sLen
              ny = sx / sLen
            } else {
              nx /= nLen
              ny /= nLen
            }
            const push = (minEdgeClearance - dist) * 0.55
            p.x += nx * push
            p.y += ny * push
            moved = true
          }
        }
      }
    }
    for (let i = 0; i < n; i += 1) {
      const pu = pos[ordered[i]]
      for (let j = i + 1; j < n; j += 1) {
        const pv = pos[ordered[j]]
        const dx = pu.x - pv.x
        const dy = pu.y - pv.y
        const ox = entityHalfW * 2 - Math.abs(dx)
        const oy = entityHalfH * 2 - Math.abs(dy)
        if (ox > 0 && oy > 0) {
          if (ox < oy) {
            const sign = dx >= 0 ? 1 : -1
            const shift = (ox + 6) * 0.5
            pu.x += sign * shift
            pv.x -= sign * shift
          } else {
            const sign = dy >= 0 ? 1 : -1
            const shift = (oy + 6) * 0.5
            pu.y += sign * shift
            pv.y -= sign * shift
          }
          moved = true
        }
      }
    }
    if (!moved) break
  }

  return pos
}

function largestOpenSectorAngle(blockedAngles: number[], fallbackAngle = -Math.PI / 2): number {
  if (blockedAngles.length === 0) return fallbackAngle
  const sorted = blockedAngles.map((a) => normalizeAngle(a)).sort((a, b) => a - b)
  let bestGap = -1
  let bestMid = fallbackAngle
  for (let i = 0; i < sorted.length; i += 1) {
    const curr = sorted[i]
    const next = i === sorted.length - 1 ? sorted[0] + Math.PI * 2 : sorted[i + 1]
    const gap = next - curr
    if (gap > bestGap) {
      bestGap = gap
      bestMid = normalizeAngle(curr + gap / 2)
    }
  }
  return bestMid
}

/**
 * 5-Stage Industrial Graph Layout Pipeline for multi-entity space graphs:
 * Stage 1: Graph Coarsening & Satellite Pinning (strip degree-1 observations &
 *          collapse 2-entity diamonds into virtual entity-entity edges).
 * Stage 2: O(V+E) Connected Components Split (each component laid out in its
 *          own local frame; isolated entities collected into a compact Orphan Grid).
 * Stage 3: Stress Majorization + 2-opt crossing reduction + real rectangular
 *          AABB overlap removal (hexagon + wide horizontal Chinese label).
 * Stage 4: 16:9 Skyline / Shelf 2D Component Packing (65%+ canvas density).
 * Stage 5: Midpoint diamond pinning + largest-open-sector satellite placement.
 */
export function buildNetworkLayout(resp: GraphPreviewResp): LayoutState {
  const raw = extractElements(resp)
  const nodes: Record<string, LayoutNode> = {}
  for (const [id, node] of Object.entries(raw.nodes)) {
    nodes[id] = { ...node }
  }

  const entityIds = Object.values(nodes)
    .filter((n) => n.kind === 'entity' || n.kind === 'opaque')
    .map((n) => n.id)
    .sort()

  // Stage 1: Coarsen 2-entity claims into virtual entity-entity edges & collect satellites.
  const pairSet = new Set<string>()
  const entityPairs: Array<[string, string]> = []
  const adj = new Map<string, Set<string>>()
  for (const id of entityIds) adj.set(id, new Set())

  const pairClaims = new Map<string, LayoutNode[]>()
  const standaloneClaimsByOwner = new Map<string, LayoutNode[]>()
  for (const node of Object.values(nodes)) {
    if (node.kind !== 'claim') continue
    const a = node.fromEntity
    const b = node.toEntity
    if (!node.standalone && a && b && a !== b && nodes[a] && nodes[b]) {
      const [lo, hi] = a < b ? [a, b] : [b, a]
      const key = `${lo}||${hi}`
      const list = pairClaims.get(key) ?? []
      list.push(node)
      pairClaims.set(key, list)
      if (!pairSet.has(key)) {
        pairSet.add(key)
        entityPairs.push([lo, hi])
        adj.get(lo)?.add(hi)
        adj.get(hi)?.add(lo)
      }
    } else {
      const owner = node.entityId ?? node.fromEntity ?? raw.rootId
      const list = standaloneClaimsByOwner.get(owner) ?? []
      list.push(node)
      standaloneClaimsByOwner.set(owner, list)
    }
  }

  const obsByParent = new Map<string, LayoutNode[]>()
  for (const node of Object.values(nodes)) {
    if (node.kind !== 'observation') continue
    const parentId = node.parentId ?? raw.rootId
    const list = obsByParent.get(parentId) ?? []
    list.push(node)
    obsByParent.set(parentId, list)
  }

  // Stage 2: O(V+E) Connected Components Split.
  const visited = new Set<string>()
  const components: string[][] = []
  const orphanEntities: string[] = []
  for (const id of entityIds) {
    if (visited.has(id)) continue
    visited.add(id)
    if ((adj.get(id)?.size ?? 0) === 0 && !(standaloneClaimsByOwner.get(id)?.length)) {
      orphanEntities.push(id)
      continue
    }
    const comp: string[] = []
    const q = [id]
    while (q.length > 0) {
      const cur = q.shift() as string
      comp.push(cur)
      for (const nbr of [...(adj.get(cur) ?? [])].sort()) {
        if (!visited.has(nbr)) {
          visited.add(nbr)
          q.push(nbr)
        }
      }
    }
    components.push(comp)
  }

  interface PackedBox {
    nodeIds: string[]
    minX: number
    minY: number
    width: number
    height: number
    area: number
  }

  const boxes: PackedBox[] = []

  // Stage 3: Independently lay out each connected component + pin its local diamonds & satellites.
  for (const comp of components) {
    const compSet = new Set(comp)
    const compPairs = entityPairs.filter(([u, v]) => compSet.has(u) && compSet.has(v))
    const localPos = layoutComponentStressMajorization(comp, compPairs, adj, pairClaims)

    const compNodeIds: string[] = []
    const localPlaced: LayoutNode[] = []
    for (const id of comp) {
      const p = localPos[id] ?? { x: 0, y: 0 }
      nodes[id].x = p.x
      nodes[id].y = p.y
      nodes[id].ring = id === raw.rootId ? 0 : 2
      compNodeIds.push(id)
      localPlaced.push(nodes[id])
    }

    // Pin 2-entity relation diamonds directly at the midpoint (perpendicularly fanned if parallel).
    const localDiamonds: LayoutNode[] = []
    for (const [u, v] of compPairs) {
      const key = `${u}||${v}`
      const claims = pairClaims.get(key) ?? []
      if (claims.length === 0) continue
      placeBetweenEndpoints(claims, nodes[u], nodes[v], 50)
      for (const claim of claims) {
        compNodeIds.push(claim.id)
        localPlaced.push(claim)
        localDiamonds.push(claim)
      }
    }

    // Pin standalone claims in the largest open angular sector around their owner entity.
    for (const id of comp) {
      const owner = nodes[id]
      const scList = (standaloneClaimsByOwner.get(id) ?? []).sort((a, b) => a.id.localeCompare(b.id))
      const incidentAngles: number[] = []
      for (const nbr of adj.get(id) ?? []) {
        const pn = nodes[nbr]
        if (pn) incidentAngles.push(Math.atan2(pn.y - owner.y, pn.x - owner.x))
      }
      for (const claim of scList) {
        const openAngle = largestOpenSectorAngle(incidentAngles, -Math.PI / 2)
        claim.x = owner.x + Math.cos(openAngle) * 96
        claim.y = owner.y + Math.sin(openAngle) * 96
        incidentAngles.push(openAngle)
        compNodeIds.push(claim.id)
        localPlaced.push(claim)
        localDiamonds.push(claim)
      }
    }

    // Pin degree-1 observation satellites along the largest open angular sector of their parent diamond.
    for (const diamond of localDiamonds) {
      const obsList = (obsByParent.get(diamond.id) ?? []).sort((a, b) => a.id.localeCompare(b.id))
      if (obsList.length === 0) continue
      const blocked: number[] = []
      if (diamond.fromEntity && nodes[diamond.fromEntity]) {
        const f = nodes[diamond.fromEntity]
        blocked.push(Math.atan2(f.y - diamond.y, f.x - diamond.x))
      }
      if (diamond.toEntity && nodes[diamond.toEntity]) {
        const t = nodes[diamond.toEntity]
        blocked.push(Math.atan2(t.y - diamond.y, t.x - diamond.x))
      }
      if (localPlaced.length <= 200) {
        for (const other of localPlaced) {
          if (other.id === diamond.id) continue
          const d = Math.hypot(other.x - diamond.x, other.y - diamond.y)
          if (d > 1 && d < 140) {
            blocked.push(Math.atan2(other.y - diamond.y, other.x - diamond.x))
          }
        }
      }
      const baseAngle = largestOpenSectorAngle(blocked, -Math.PI / 2)
      const count = obsList.length
      obsList.forEach((obs, idx) => {
        const spread = count === 1 ? 0 : (idx - (count - 1) / 2) * 0.48
        const angle = baseAngle + spread
        const r = 50 + (idx % 2) * 14
        obs.x = diamond.x + Math.cos(angle) * r
        obs.y = diamond.y + Math.sin(angle) * r
        compNodeIds.push(obs.id)
        localPlaced.push(obs)
      })
    }

    // Compute real rectangular bounding box of this component (including labels).
    let minX = Number.POSITIVE_INFINITY
    let minY = Number.POSITIVE_INFINITY
    let maxX = Number.NEGATIVE_INFINITY
    let maxY = Number.NEGATIVE_INFINITY
    for (const id of compNodeIds) {
      const node = nodes[id]
      const box = realNodeAABB(node)
      minX = Math.min(minX, node.x - box.halfW)
      minY = Math.min(minY, node.y - box.halfH)
      maxX = Math.max(maxX, node.x + box.halfW)
      maxY = Math.max(maxY, node.y + box.halfH)
    }
    const width = Math.max(maxX - minX, 160)
    const height = Math.max(maxY - minY, 100)
    boxes.push({ nodeIds: compNodeIds, minX, minY, width, height, area: width * height })
  }

  // Pack isolated / orphan single entities into a clean compact Orphan Grid Tray box.
  if (orphanEntities.length > 0) {
    const cols = Math.min(orphanEntities.length, Math.max(2, Math.ceil(Math.sqrt(orphanEntities.length * 1.6))))
    const cellW = 190
    const cellH = 108
    const orphanIds: string[] = []
    orphanEntities.forEach((id, idx) => {
      const col = idx % cols
      const row = Math.floor(idx / cols)
      nodes[id].x = col * cellW
      nodes[id].y = row * cellH
      nodes[id].ring = id === raw.rootId ? 0 : 2
      orphanIds.push(id)
    })
    let minX = Number.POSITIVE_INFINITY
    let minY = Number.POSITIVE_INFINITY
    let maxX = Number.NEGATIVE_INFINITY
    let maxY = Number.NEGATIVE_INFINITY
    for (const id of orphanIds) {
      const node = nodes[id]
      const box = realNodeAABB(node)
      minX = Math.min(minX, node.x - box.halfW)
      minY = Math.min(minY, node.y - box.halfH)
      maxX = Math.max(maxX, node.x + box.halfW)
      maxY = Math.max(maxY, node.y + box.halfH)
    }
    boxes.push({
      nodeIds: orphanIds,
      minX,
      minY,
      width: Math.max(maxX - minX, 180),
      height: Math.max(maxY - minY, 100),
      area: (maxX - minX) * (maxY - minY),
    })
  }

  // Stage 4: 16:9 Shelf / Skyline 2D Component Packing (largest component first).
  boxes.sort((a, b) => b.area - a.area)
  const packGap = 52
  const totalArea = boxes.reduce((sum, b) => sum + (b.width + packGap) * (b.height + packGap), 0)
  const maxBoxWidth = boxes.reduce((m, b) => Math.max(m, b.width), 0)
  const targetRowWidth = Math.max(maxBoxWidth, Math.sqrt(totalArea * 1.65))

  let cursorX = 0
  let cursorY = 0
  let rowHeight = 0
  for (const box of boxes) {
    if (cursorX > 0 && cursorX + box.width > targetRowWidth) {
      cursorX = 0
      cursorY += rowHeight + packGap
      rowHeight = 0
    }
    const shiftX = cursorX - box.minX
    const shiftY = cursorY - box.minY
    for (const id of box.nodeIds) {
      nodes[id].x += shiftX
      nodes[id].y += shiftY
    }
    cursorX += box.width + packGap
    rowHeight = Math.max(rowHeight, box.height)
  }

  // Center the entire packed scene around (0, 0).
  const allPlaced = Object.values(nodes)
  if (allPlaced.length > 0) {
    let minX = Number.POSITIVE_INFINITY
    let minY = Number.POSITIVE_INFINITY
    let maxX = Number.NEGATIVE_INFINITY
    let maxY = Number.NEGATIVE_INFINITY
    for (const node of allPlaced) {
      minX = Math.min(minX, node.x)
      minY = Math.min(minY, node.y)
      maxX = Math.max(maxX, node.x)
      maxY = Math.max(maxY, node.y)
    }
    const cx = (minX + maxX) / 2
    const cy = (minY + maxY) / 2
    for (const node of allPlaced) {
      node.x -= cx
      node.y -= cy
    }
  }

  const baselineNodeIds: Record<string, boolean> = {}
  for (const id of Object.keys(nodes)) baselineNodeIds[id] = true
  const baselineEdgeIds: Record<string, boolean> = {}
  for (const edge of raw.edges) baselineEdgeIds[edge.id] = true

  return {
    nodes,
    edges: raw.edges.map((edge) => ({ ...edge })),
    rootId: raw.rootId,
    layoutMode: 'network',
    expanded: {},
    childrenByParent: {},
    branchAngles: {},
    canonicalBranchAngles: {},
    baselineNodeIds,
    baselineEdgeIds,
    expansionLedger: {},
  }
}

function cloneLedger(source?: Record<string, ExpansionRecord>): Record<string, ExpansionRecord> {
  const copy: Record<string, ExpansionRecord> = {}
  if (!source) return copy
  for (const [key, record] of Object.entries(source)) {
    copy[key] = {
      anchorId: record.anchorId,
      nodes: [...record.nodes],
      edges: [...record.edges],
    }
  }
  return copy
}

interface ResolvedBounds {
  minX: number
  minY: number
  maxX: number
  maxY: number
  width: number
  height: number
  cx: number
  cy: number
}

function resolveBounds(bounds?: WorldBounds): ResolvedBounds {
  const fallbackWidth = 1000
  const fallbackHeight = 700
  if (!bounds) {
    return {
      minX: 0,
      minY: 0,
      maxX: fallbackWidth,
      maxY: fallbackHeight,
      width: fallbackWidth,
      height: fallbackHeight,
      cx: fallbackWidth / 2,
      cy: fallbackHeight / 2,
    }
  }
  const width = bounds.width ?? (bounds.maxX ?? fallbackWidth) - (bounds.minX ?? 0)
  const height = bounds.height ?? (bounds.maxY ?? fallbackHeight) - (bounds.minY ?? 0)
  const minX = bounds.minX ?? 0
  const minY = bounds.minY ?? 0
  const maxX = bounds.maxX ?? minX + width
  const maxY = bounds.maxY ?? minY + height
  return {
    minX,
    minY,
    maxX,
    maxY,
    width: maxX - minX,
    height: maxY - minY,
    cx: (minX + maxX) / 2,
    cy: (minY + maxY) / 2,
  }
}

function clearanceScore(
  anchor: LayoutNode,
  direction: number,
  probeRadius: number,
  existing: Record<string, LayoutNode>,
  rootId: string,
): number {
  const probeDistances = [
    anchor.radius + probeRadius + 54,
    anchor.radius + probeRadius + 126,
  ]
  let minClearance = Number.POSITIVE_INFINITY
  for (const distance of probeDistances) {
    const px = anchor.x + Math.cos(direction) * distance
    const py = anchor.y + Math.sin(direction) * distance
    for (const node of Object.values(existing)) {
      if (node.id === anchor.id || node.id === rootId) continue
      const gap =
        Math.hypot(px - node.x, py - node.y) - (probeRadius + node.radius + COLLISION_MARGIN)
      if (gap < minClearance) minClearance = gap
    }
  }
  let minAngleDiff = Math.PI
  for (const node of Object.values(existing)) {
    if (node.id === anchor.id) continue
    const dx = node.x - anchor.x
    const dy = node.y - anchor.y
    if (Math.hypot(dx, dy) > 620) continue
    const nodeAngle = Math.atan2(dy, dx)
    const diff = Math.abs(angleDelta(direction, nodeAngle))
    if (diff < minAngleDiff) minAngleDiff = diff
  }
  return minClearance + minAngleDiff * 36
}

export function scanGapDirection(
  anchor: LayoutNode,
  probeRadius: number,
  existing: Record<string, LayoutNode>,
  rootId: string,
  startIndex = 0,
): { angle: number; index: number } {
  let bestIndex = startIndex % SCAN_DIRECTIONS
  let bestScore = Number.NEGATIVE_INFINITY
  for (let step = 0; step < SCAN_DIRECTIONS; step += 1) {
    const index = (startIndex + step) % SCAN_DIRECTIONS
    const angle = (index * Math.PI * 2) / SCAN_DIRECTIONS
    const score = clearanceScore(anchor, angle, probeRadius, existing, rootId)
    if (score > bestScore + 1e-9) {
      bestScore = score
      bestIndex = index
    }
  }
  return { angle: (bestIndex * Math.PI * 2) / SCAN_DIRECTIONS, index: bestIndex }
}

interface BranchPlanNode {
  id: string
  meta: LayoutNode
  x: number
  y: number
  traversalParent: string
}

interface BranchPlacement {
  angle: number
  index: number
  rootDistance: number
  plans: BranchPlanNode[]
  score: number
}

function buildBranchPlan(
  anchor: LayoutNode,
  anchorId: string,
  rootChildId: string,
  angle: number,
  rootDistance: number,
  subtree: { order: string[]; parent: Record<string, string> },
  rawNodes: Record<string, LayoutNode>,
  newIds: Set<string>,
  placedGlobal: Set<string>,
): BranchPlanNode[] {
  const rootMeta = rawNodes[rootChildId]
  if (!rootMeta || placedGlobal.has(rootChildId)) return []
  const parentMap = { ...subtree.parent }
  if (!parentMap[rootChildId]) parentMap[rootChildId] = anchorId
  const order = [rootChildId, ...subtree.order]
  const plans: BranchPlanNode[] = []
  const positions: Record<string, { x: number; y: number; radius: number }> = {}
  const localPlaced = new Set<string>()
  const rootX = anchor.x + Math.cos(angle) * rootDistance
  const rootY = anchor.y + Math.sin(angle) * rootDistance
  plans.push({ id: rootChildId, meta: rootMeta, x: rootX, y: rootY, traversalParent: anchorId })
  positions[rootChildId] = { x: rootX, y: rootY, radius: rootMeta.radius }
  localPlaced.add(rootChildId)

  for (const id of order) {
    if (!localPlaced.has(id)) continue
    const parentPos = positions[id]
    if (!parentPos) continue
    const children = order.filter(
      (candidate) => parentMap[candidate] === id && newIds.has(candidate),
    )
    children.sort((a, b) => a.localeCompare(b))
    children.forEach((childId, childIndex) => {
      const childMeta = rawNodes[childId]
      if (!childMeta) return
      const spreadCount = children.length
      const flank =
        childMeta.kind === 'observation'
          ? spreadCount === 1
            ? 0.45
            : -0.6 + (childIndex * 1.2) / Math.max(spreadCount - 1, 1)
          : (childIndex - (spreadCount - 1) / 2) * 0.28
      if (placedGlobal.has(childId) || localPlaced.has(childId)) return
      const parentDistance = Math.hypot(parentPos.x - anchor.x, parentPos.y - anchor.y)
      const parentAngle =
        parentDistance > 1e-6
          ? Math.atan2(parentPos.y - anchor.y, parentPos.x - anchor.x)
          : angle
      const childAngle = parentAngle + flank
      const step =
        childMeta.kind === 'observation'
          ? parentPos.radius + childMeta.radius + 34
          : childMeta.kind === 'claim'
            ? parentPos.radius + childMeta.radius + 72
            : parentPos.radius + childMeta.radius + 96
      const distance =
        childMeta.kind === 'observation'
          ? Math.max(parentDistance, 72) + step
          : parentDistance + step
      const cx = anchor.x + Math.cos(childAngle) * distance
      const cy = anchor.y + Math.sin(childAngle) * distance
      positions[childId] = { x: cx, y: cy, radius: childMeta.radius }
      localPlaced.add(childId)
      plans.push({ id: childId, meta: childMeta, x: cx, y: cy, traversalParent: id })
    })
  }
  return plans
}

function scoreBranchPlan(
  plans: BranchPlanNode[],
  existingList: LayoutNode[],
  anchor: LayoutNode,
): { minGap: number; score: number } {
  let minGap = Number.POSITIVE_INFINITY
  for (const plan of plans) {
    for (const node of existingList) {
      if (node.id === plan.id) continue
      const gap =
        Math.hypot(plan.x - node.x, plan.y - node.y) - (plan.meta.radius + node.radius)
      if (gap < minGap) minGap = gap
    }
  }
  for (let i = 0; i < plans.length; i += 1) {
    for (let j = i + 1; j < plans.length; j += 1) {
      const gap =
        Math.hypot(plans[i].x - plans[j].x, plans[i].y - plans[j].y) -
        (plans[i].meta.radius + plans[j].meta.radius)
      if (gap < minGap) minGap = gap
    }
  }
  const rootPlan = plans[0]
  const planAngle = Math.atan2(rootPlan.y - anchor.y, rootPlan.x - anchor.x)
  let minAngleDiff = Math.PI
  for (const node of existingList) {
    if (node.id === anchor.id) continue
    const dx = node.x - anchor.x
    const dy = node.y - anchor.y
    if (Math.hypot(dx, dy) > 620) continue
    const nodeAngle = Math.atan2(dy, dx)
    const diff = Math.abs(angleDelta(planAngle, nodeAngle))
    if (diff < minAngleDiff) minAngleDiff = diff
  }
  return { minGap, score: minGap + minAngleDiff * 36 }
}

function findBranchPlacement(
  anchor: LayoutNode,
  anchorId: string,
  rootChildId: string,
  subtree: { order: string[]; parent: Record<string, string> },
  rawNodes: Record<string, LayoutNode>,
  newIds: Set<string>,
  existing: Record<string, LayoutNode>,
  scanStart: number,
  placedGlobal: Set<string>,
): BranchPlacement | null {
  const rootMeta = rawNodes[rootChildId]
  if (!rootMeta || placedGlobal.has(rootChildId)) return null
  const baseDistance =
    anchor.radius + rootMeta.radius + (rootMeta.kind === 'observation' ? 30 : 56)
  const existingList = Object.values(existing)
  const maxRings = 64
  let fallback: BranchPlacement | null = null
  for (let ring = 0; ring < maxRings; ring += 1) {
    const rootDistance = baseDistance + ring * RING_STEP
    let ringBest: BranchPlacement | null = null
    for (let step = 0; step < SCAN_DIRECTIONS; step += 1) {
      const index = (((scanStart + step) % SCAN_DIRECTIONS) + SCAN_DIRECTIONS) % SCAN_DIRECTIONS
      const angle = (index * Math.PI * 2) / SCAN_DIRECTIONS
      const plans = buildBranchPlan(
        anchor,
        anchorId,
        rootChildId,
        angle,
        rootDistance,
        subtree,
        rawNodes,
        newIds,
        placedGlobal,
      )
      if (plans.length === 0) continue
      const { minGap, score } = scoreBranchPlan(plans, existingList, anchor)
      const candidate: BranchPlacement = { angle, index, rootDistance, plans, score }
      if (!fallback || score > fallback.score + 1e-9) fallback = candidate
      if (minGap >= COLLISION_MARGIN) {
        if (!ringBest || score > ringBest.score + 1e-9) ringBest = candidate
      }
    }
    if (ringBest) return ringBest
  }
  return fallback
}

function collectNewSubtree(
  startId: string,
  newIds: Set<string>,
  edges: LayoutEdge[],
): { order: string[]; parent: Record<string, string> } {
  const order: string[] = []
  const parent: Record<string, string> = {}
  const visited = new Set<string>()
  const queue: string[] = [startId]
  visited.add(startId)
  while (queue.length > 0) {
    const current = queue.shift() as string
    const neighbors = edges
      .filter((edge) => edge.from === current || edge.to === current)
      .map((edge) => (edge.from === current ? edge.to : edge.from))
    for (const neighbor of neighbors) {
      if (visited.has(neighbor)) continue
      if (!newIds.has(neighbor)) continue
      visited.add(neighbor)
      parent[neighbor] = current
      order.push(neighbor)
      queue.push(neighbor)
    }
  }
  return { order, parent }
}

export function expandNode(
  state: LayoutState,
  resp: GraphPreviewResp,
  anchorId: string,
): LayoutState {
  const anchor = state.nodes[anchorId]
  if (!anchor) return state
  const raw = extractElements(resp)
  const existingIds = new Set(Object.keys(state.nodes))
  const newIds = new Set<string>()
  for (const id of Object.keys(raw.nodes)) {
    if (!existingIds.has(id)) newIds.add(id)
  }

  const nodes: Record<string, LayoutNode> = {}
  for (const [id, node] of Object.entries(state.nodes)) {
    nodes[id] = { ...node }
  }
  const edges = state.edges.map((edge) => ({ ...edge }))
  const childrenByParent: Record<string, string[]> = {}
  for (const [key, list] of Object.entries(state.childrenByParent)) {
    childrenByParent[key] = [...list]
  }
  const expanded = { ...state.expanded }
  const branchAngles = { ...state.branchAngles }
  const canonicalBranchAngles = { ...(state.canonicalBranchAngles ?? state.branchAngles) }
  const baselineNodeIds = state.baselineNodeIds
    ? { ...state.baselineNodeIds }
    : Object.fromEntries(Object.keys(state.nodes).map((id) => [id, true]))
  const baselineEdgeIds = state.baselineEdgeIds
    ? { ...state.baselineEdgeIds }
    : Object.fromEntries(state.edges.map((edge) => [edge.id, true]))
  const expansionLedger = cloneLedger(state.expansionLedger)

  const newEdges = raw.edges.filter((edge) => !edges.some((existing) => existing.id === edge.id))
  for (const edge of newEdges) edges.push({ ...edge })
  const addedSomething = newIds.size > 0 || newEdges.length > 0

  const rootAnchor = anchorId === state.rootId
  const resolveBranch = (meta: LayoutNode): string => {
    if (meta.kind === 'observation' && meta.parentId && nodes[meta.parentId]?.branchId) {
      return nodes[meta.parentId]!.branchId as string
    }
    if (rootAnchor) {
      if (meta.branchId) return meta.branchId
      return anchor.id
    }
    return anchor.branchId ?? anchor.id
  }

  const directRoots = new Set<string>()
  for (const edge of raw.edges) {
    if (edge.from === anchorId && newIds.has(edge.to)) directRoots.add(edge.to)
    if (edge.to === anchorId && newIds.has(edge.from)) directRoots.add(edge.from)
  }
  const observationPlacements: string[] = []
  for (const id of newIds) {
    const meta = raw.nodes[id]
    if (meta?.kind !== 'observation') continue
    const ownerId = meta.parentId
    if (ownerId && newIds.has(ownerId)) continue
    if (ownerId && nodes[ownerId]) {
      observationPlacements.push(id)
      continue
    }
    directRoots.add(id)
  }
  if (directRoots.size === 0 && observationPlacements.length === 0) {
    for (const id of newIds) {
      if (raw.nodes[id]?.kind !== 'observation') directRoots.add(id)
    }
  }

  const orderedRoots = [...directRoots].sort((a, b) => a.localeCompare(b))
  let scanStart = Math.floor(
    normalizeAngle((state.branchAngles[anchorId] ?? Math.atan2(anchor.y, anchor.x)) - Math.PI / 2) /
      ((Math.PI * 2) / SCAN_DIRECTIONS),
  )
  const placedGlobal = new Set<string>()

  for (const rootChildId of orderedRoots) {
    const rootMeta = raw.nodes[rootChildId]
    if (!rootMeta) continue
    const subtree = collectNewSubtree(rootChildId, newIds, raw.edges)
    const placement = findBranchPlacement(
      anchor,
      anchorId,
      rootChildId,
      subtree,
      raw.nodes,
      newIds,
      nodes,
      scanStart,
      placedGlobal,
    )
    if (!placement) continue
    const { angle, index, plans } = placement
    scanStart = (index + 1) % SCAN_DIRECTIONS

    if (rootAnchor) {
      const branch = rootMeta.branchId ?? rootChildId
      if (branchAngles[branch] === undefined) {
        branchAngles[branch] = angle
        canonicalBranchAngles[branch] = angle
      }
    }

    for (const plan of plans) {
      if (placedGlobal.has(plan.id)) continue
      const meta = raw.nodes[plan.id]
      if (!meta) continue
      const branch = resolveBranch(meta)
      const evidenceOwner =
        meta.kind === 'observation' ? (meta.parentId ?? plan.traversalParent) : plan.traversalParent
      nodes[plan.id] = {
        ...meta,
        x: plan.x,
        y: plan.y,
        parentId: evidenceOwner,
        branchId: branch,
      }
      placedGlobal.add(plan.id)
      const list = childrenByParent[plan.traversalParent] ?? []
      if (!list.includes(plan.id)) list.push(plan.id)
      childrenByParent[plan.traversalParent] = list
    }
  }

  const rootCenter = nodes[state.rootId] ?? anchor
  for (const id of observationPlacements) {
    const meta = raw.nodes[id]
    if (!meta) continue
    const ownerId = meta.parentId
    if (!ownerId) continue
    const owner = nodes[ownerId]
    if (!owner) continue
    const ownerAngle = Math.atan2(owner.y - rootCenter.y, owner.x - rootCenter.x)
    const ownerRadius = Math.hypot(owner.x - rootCenter.x, owner.y - rootCenter.y)
    const siblings = Object.values(nodes).filter(
      (candidate) => candidate.kind === 'observation' && candidate.parentId === ownerId,
    ).length
    const flank = siblings === 0 ? 0.42 : 0.42 + siblings * 0.55
    const angle = ownerAngle + flank
    const radius = ownerRadius + OBSERVATION_FLANK
    const branch = resolveBranch(meta)
    nodes[id] = {
      ...meta,
      x: rootCenter.x + Math.cos(angle) * radius,
      y: rootCenter.y + Math.sin(angle) * radius,
      parentId: ownerId,
      branchId: branch,
    }
    const list = childrenByParent[ownerId] ?? []
    if (!list.includes(id)) list.push(id)
    childrenByParent[ownerId] = list
  }

  if (!addedSomething) return state

  expansionLedger[anchorId] = {
    anchorId,
    nodes: Object.keys(raw.nodes).filter((id) => id !== anchorId && nodes[id] !== undefined),
    edges: raw.edges.map((edge) => edge.id).filter((id) => edges.some((edge) => edge.id === id)),
  }
  expanded[anchorId] = true
  if (!childrenByParent[anchorId]) childrenByParent[anchorId] = []

  return {
    nodes,
    edges,
    rootId: state.rootId,
    expanded,
    childrenByParent,
    branchAngles,
    canonicalBranchAngles,
    baselineNodeIds,
    baselineEdgeIds,
    expansionLedger,
  }
}

export function collapseNode(state: LayoutState, nodeId: string): LayoutState {
  if (!state.nodes[nodeId]) return state
  const baselineNodeIds = state.baselineNodeIds
    ? { ...state.baselineNodeIds }
    : Object.fromEntries(Object.keys(state.nodes).map((id) => [id, true]))
  const baselineEdgeIds = state.baselineEdgeIds
    ? { ...state.baselineEdgeIds }
    : Object.fromEntries(state.edges.map((edge) => [edge.id, true]))
  const expanded: Record<string, boolean> = { ...state.expanded }
  delete expanded[nodeId]
  const expansionLedger = cloneLedger(state.expansionLedger)
  delete expansionLedger[nodeId]

  const liveNodes = new Set<string>()
  for (const [id, isBaseline] of Object.entries(baselineNodeIds)) {
    if (isBaseline) liveNodes.add(id)
  }
  liveNodes.add(state.rootId)
  const liveEdges = new Set<string>()
  for (const edge of state.edges) {
    if (baselineEdgeIds[edge.id]) {
      liveEdges.add(edge.id)
      liveNodes.add(edge.from)
      liveNodes.add(edge.to)
    }
  }

  const processed = new Set<string>()
  let changed = true
  while (changed) {
    changed = false
    for (const [anchorId, record] of Object.entries(expansionLedger)) {
      if (!expanded[anchorId] || processed.has(anchorId)) continue
      if (!liveNodes.has(anchorId)) continue
      processed.add(anchorId)
      for (const id of record.nodes) {
        if (state.nodes[id]) liveNodes.add(id)
      }
      for (const edgeId of record.edges) {
        const edge = state.edges.find((candidate) => candidate.id === edgeId)
        if (!edge) continue
        liveEdges.add(edgeId)
        liveNodes.add(edge.from)
        liveNodes.add(edge.to)
      }
      changed = true
    }
  }

  for (const anchorId of Object.keys(expanded)) {
    if (!expanded[anchorId]) continue
    if (!liveNodes.has(anchorId) || !processed.has(anchorId)) {
      delete expanded[anchorId]
      delete expansionLedger[anchorId]
    }
  }

  const nodes: Record<string, LayoutNode> = {}
  for (const [id, node] of Object.entries(state.nodes)) {
    if (liveNodes.has(id)) nodes[id] = { ...node }
  }
  const edges = state.edges
    .filter((edge) => liveEdges.has(edge.id) && nodes[edge.from] && nodes[edge.to])
    .map((edge) => ({ ...edge }))
  const childrenByParent: Record<string, string[]> = {}
  for (const [key, list] of Object.entries(state.childrenByParent)) {
    if (!nodes[key]) continue
    const filtered = list.filter((id) => nodes[id])
    if (filtered.length > 0) childrenByParent[key] = filtered
  }
  return {
    nodes,
    edges,
    rootId: state.rootId,
    expanded,
    childrenByParent,
    branchAngles: { ...state.branchAngles },
    canonicalBranchAngles: state.canonicalBranchAngles
      ? { ...state.canonicalBranchAngles }
      : undefined,
    baselineNodeIds,
    baselineEdgeIds,
    expansionLedger,
  }
}

function liveBranchIds(state: LayoutState, nodes: Record<string, LayoutNode>): string[] {
  const ids = new Set<string>()
  for (const node of Object.values(nodes)) {
    if (node.id === state.rootId) continue
    if (node.branchId) ids.add(node.branchId)
  }
  return [...ids].sort((a, b) => a.localeCompare(b))
}

function branchCanonicalAngle(
  state: LayoutState,
  branchId: string,
  nodes: Record<string, LayoutNode>,
): number {
  const canonical = state.canonicalBranchAngles?.[branchId]
  if (canonical !== undefined) return canonical
  const fromState = state.branchAngles[branchId]
  if (fromState !== undefined) return fromState
  const root = nodes[state.rootId]
  const member = Object.values(nodes).find(
    (node) => node.id !== state.rootId && node.branchId === branchId,
  )
  if (root && member) return Math.atan2(member.y - root.y, member.x - root.x)
  return 0
}

function branchFitsAtAngle(
  nodes: Record<string, LayoutNode>,
  root: LayoutNode,
  branchId: string,
  currentAngle: number,
  targetAngle: number,
  bounds: ResolvedBounds,
): boolean {
  const delta = angleDelta(currentAngle, targetAngle)
  const cos = Math.cos(delta)
  const sin = Math.sin(delta)
  const eps = 1e-6
  for (const current of Object.values(nodes)) {
    if (current.id === root.id || current.branchId !== branchId) continue
    const rx = current.x - root.x
    const ry = current.y - root.y
    const nx = root.x + rx * cos - ry * sin
    const ny = root.y + rx * sin + ry * cos
    if (
      nx - current.radius < bounds.minX - eps ||
      nx + current.radius > bounds.maxX + eps ||
      ny - current.radius < bounds.minY - eps ||
      ny + current.radius > bounds.maxY + eps
    ) {
      return false
    }
  }
  return true
}

function maxFeasibleDelta(
  fitsDelta: (delta: number) => boolean,
  sign: 1 | -1,
  limit: number,
): number {
  if (limit <= 0) return 0
  const steps = 24
  let prev = 0
  for (let i = 1; i <= steps; i += 1) {
    const magnitude = (limit * i) / steps
    if (fitsDelta(sign * magnitude)) {
      prev = magnitude
      continue
    }
    let lo = prev
    let hi = magnitude
    for (let k = 0; k < 24; k += 1) {
      const mid = (lo + hi) / 2
      if (fitsDelta(sign * mid)) lo = mid
      else hi = mid
    }
    return lo
  }
  return limit
}

const SPOKE_GAP_FACTOR = 0.9

// Projects preferred spoke deltas onto ordered slots with at least `minGap`
// separation inside [low, high]. Bounded isotonic regression (PAVA on the
// gap-shifted deltas, then clamped to the common feasible band) is the exact
// least-squares projection, so repeated drags converge to stable slots instead
// of compounding compression or stacking at the sector edges.
function projectOrderedDeltas(
  preferred: number[],
  low: number,
  high: number,
  minGap: number,
): number[] {
  const count = preferred.length
  if (count === 0) return []
  const clamp = (value: number): number => Math.min(high, Math.max(low, value))
  if (count === 1) return [clamp(preferred[0])]
  const gap = Math.min(minGap, (high - low) / (count - 1))
  const means: number[] = []
  const weights: number[] = []
  for (let index = 0; index < count; index += 1) {
    means.push(preferred[index] - index * gap)
    weights.push(1)
    while (means.length >= 2) {
      const last = means.length - 1
      if (means[last - 1] <= means[last]) break
      const totalWeight = weights[last - 1] + weights[last]
      means[last - 1] =
        (means[last - 1] * weights[last - 1] + means[last] * weights[last]) / totalWeight
      weights[last - 1] = totalWeight
      means.pop()
      weights.pop()
    }
  }
  const lowerBound = low
  const upperBound = high - (count - 1) * gap
  const ordered: number[] = []
  for (let block = 0; block < means.length; block += 1) {
    const value = Math.min(upperBound, Math.max(lowerBound, means[block]))
    for (let k = 0; k < weights[block]; k += 1) ordered.push(value)
  }
  return ordered.map((value, index) => value + index * gap)
}

export function dragNode(
  state: LayoutState,
  nodeId: string,
  x: number,
  y: number,
  options: { bounds?: WorldBounds; damping?: number } = {},
): LayoutState {
  const node = state.nodes[nodeId]
  if (!node) return state
  const nodes: Record<string, LayoutNode> = {}
  for (const [id, current] of Object.entries(state.nodes)) nodes[id] = { ...current }
  const base = {
    ...state,
    edges: state.edges.map((edge) => ({ ...edge })),
    expanded: { ...state.expanded },
    childrenByParent: cloneChildren(state.childrenByParent),
  }

  // In network layout mode, every node drags freely to (x, y); dragging an entity
  // keeps its incident 2-entity relation diamonds neatly centered between endpoints.
  if (state.layoutMode === 'network') {
    const moved = nodes[nodeId]
    const dx = x - moved.x
    const dy = y - moved.y
    moved.x = x
    moved.y = y
    if (moved.kind === 'entity' || moved.kind === 'opaque') {
      const incidentPairs = new Map<string, LayoutNode[]>()
      for (const candidate of Object.values(nodes)) {
        if (candidate.kind !== 'claim') continue
        if (candidate.standalone && (candidate.entityId === nodeId || candidate.fromEntity === nodeId)) {
          candidate.x += dx
          candidate.y += dy
          continue
        }
        const a = candidate.fromEntity
        const b = candidate.toEntity
        if (!candidate.standalone && a && b && a !== b && (a === nodeId || b === nodeId) && nodes[a] && nodes[b]) {
          const [lo, hi] = a < b ? [a, b] : [b, a]
          const key = `${lo}||${hi}`
          const list = incidentPairs.get(key) ?? []
          list.push(candidate)
          incidentPairs.set(key, list)
        }
      }
      for (const [key, claims] of incidentPairs.entries()) {
        const [u, v] = key.split('||')
        const pu = nodes[u]
        const pv = nodes[v]
        if (pu && pv) placeBetweenEndpoints(claims, pu, pv, 52)
      }
    }
    return { ...base, nodes, branchAngles: { ...state.branchAngles } }
  }

  if (nodeId === state.rootId) {
    const dx = x - node.x
    const dy = y - node.y
    for (const current of Object.values(nodes)) {
      current.x += dx
      current.y += dy
    }
    const root = nodes[state.rootId]
    const branchIds = liveBranchIds(state, nodes)
    const branchAngles: Record<string, number> = { ...state.branchAngles }
    const canonicalBranchAngles: Record<string, number> = {
      ...(state.canonicalBranchAngles ?? state.branchAngles),
    }
    for (const id of branchIds) {
      canonicalBranchAngles[id] = branchCanonicalAngle(state, id, nodes)
    }
    if (options.bounds && branchIds.length > 0) {
      const bounds = resolveBounds(options.bounds)
      const openAngle = normalizeAngle(Math.atan2(bounds.cy - root.y, bounds.cx - root.x))
      const damping = Math.min(1, Math.max(0, options.damping ?? 0.65))
      let commonMinus = Math.PI
      let commonPlus = Math.PI
      let sectorFeasible = true
      for (const id of branchIds) {
        const currentAngle = state.branchAngles[id] ?? canonicalBranchAngles[id]
        const fitsDelta = (delta: number): boolean =>
          branchFitsAtAngle(
            nodes,
            root,
            id,
            currentAngle,
            normalizeAngle(openAngle + delta),
            bounds,
          )
        if (!fitsDelta(0)) {
          sectorFeasible = false
          break
        }
        commonPlus = maxFeasibleDelta(fitsDelta, 1, commonPlus)
        commonMinus = maxFeasibleDelta(fitsDelta, -1, commonMinus)
      }
      if (!sectorFeasible) {
        commonMinus = Math.PI
        commonPlus = Math.PI
      }
      const width = commonMinus + commonPlus
      const fullCircle = width >= Math.PI * 2 - 1e-6
      const ordered = [...branchIds].sort((a, b) => {
        const da = angleDelta(openAngle, canonicalBranchAngles[a])
        const db = angleDelta(openAngle, canonicalBranchAngles[b])
        if (Math.abs(da - db) > 1e-9) return da - db
        return a.localeCompare(b)
      })
      const count = Math.max(ordered.length, 1)
      const step = width / count
      const preferred = ordered.map((id, index) => {
        const oldAngle = state.branchAngles[id] ?? canonicalBranchAngles[id]
        const slotDelta = -commonMinus + step * (index + 0.5)
        const targetAngle = normalizeAngle(openAngle + slotDelta)
        const dampedAngle = normalizeAngle(
          oldAngle + angleDelta(oldAngle, targetAngle) * damping,
        )
        return angleDelta(openAngle, dampedAngle)
      })
      let projected: number[]
      if (fullCircle) {
        const gap = SPOKE_GAP_FACTOR * ((Math.PI * 2) / count)
        const inset = gap / 2
        projected = projectOrderedDeltas(
          preferred,
          -Math.PI + inset,
          Math.PI - inset,
          gap,
        )
      } else if (sectorFeasible) {
        const gap = SPOKE_GAP_FACTOR * (width / count)
        projected = projectOrderedDeltas(preferred, -commonMinus, commonPlus, gap)
      } else {
        projected = preferred.map((value) => value)
      }
      ordered.forEach((id, index) => {
        const oldAngle = state.branchAngles[id] ?? canonicalBranchAngles[id]
        const nextAngle = normalizeAngle(openAngle + projected[index])
        const delta = angleDelta(oldAngle, nextAngle)
        if (Math.abs(delta) > 1e-9) {
          rotateBranches(nodes, state.rootId, new Set([id]), delta)
        }
        branchAngles[id] = nextAngle
      })
    }
    return { ...base, nodes, branchAngles, canonicalBranchAngles }
  }

  if (node.kind === 'observation' || !node.branchId) {
    nodes[nodeId].x = x
    nodes[nodeId].y = y
    return { ...base, nodes, branchAngles: { ...state.branchAngles } }
  }

  const root = nodes[state.rootId]
  const branchId = node.branchId
  const newAngle = normalizeAngle(Math.atan2(y - root.y, x - root.x))
  const branchIds = liveBranchIds(state, nodes)
  if (!branchIds.includes(branchId)) branchIds.push(branchId)
  const oldAngles: Record<string, number> = {}
  for (const id of branchIds) {
    oldAngles[id] = state.branchAngles[id] ?? branchCanonicalAngle(state, id, nodes)
  }
  const targetAngles = { ...oldAngles, [branchId]: newAngle }
  const sorted = [...branchIds].sort(
    (a, b) => normalizeAngle(targetAngles[a]) - normalizeAngle(targetAngles[b]),
  )
  const draggedIndex = sorted.indexOf(branchId)
  const count = sorted.length
  const step = (Math.PI * 2) / Math.max(count, 1)
  const baseAngle = newAngle - draggedIndex * step
  const nextAngles: Record<string, number> = {}
  sorted.forEach((id, index) => {
    nextAngles[id] = normalizeAngle(baseAngle + index * step)
  })

  for (const id of branchIds) {
    const delta = angleDelta(oldAngles[id], nextAngles[id])
    if (Math.abs(delta) > 1e-9) {
      rotateBranches(nodes, state.rootId, new Set([id]), delta)
    }
  }

  // Zero-radius rescue: if a non-root node was ever positioned at the root center,
  // place it on its hop ring along the dragged angle so it can never stay stuck at (0, 0).
  const dragged = nodes[nodeId]
  if (Math.hypot(dragged.x - root.x, dragged.y - root.y) < 1e-3) {
    const rescueRadius = ringRadius(Math.max(dragged.ring, 1))
    dragged.x = root.x + Math.cos(nextAngles[branchId]) * rescueRadius
    dragged.y = root.y + Math.sin(nextAngles[branchId]) * rescueRadius
  }

  return {
    ...base,
    nodes,
    branchAngles: nextAngles,
    canonicalBranchAngles: { ...nextAngles },
  }
}

function cloneChildren(source: Record<string, string[]>): Record<string, string[]> {
  const copy: Record<string, string[]> = {}
  for (const [key, list] of Object.entries(source)) copy[key] = [...list]
  return copy
}

function rotateBranches(
  nodes: Record<string, LayoutNode>,
  rootId: string,
  branchIds: Set<string>,
  delta: number,
): void {
  const root = nodes[rootId]
  if (!root) return
  const cos = Math.cos(delta)
  const sin = Math.sin(delta)
  for (const node of Object.values(nodes)) {
    if (node.id === rootId) continue
    if (!node.branchId || !branchIds.has(node.branchId)) continue
    const dx = node.x - root.x
    const dy = node.y - root.y
    node.x = root.x + dx * cos - dy * sin
    node.y = root.y + dx * sin + dy * cos
  }
}

export function redistributeRoot(
  state: LayoutState,
  rootX: number,
  rootY: number,
  bounds: WorldBounds,
  damping = 0.65,
): LayoutState {
  return dragNode(state, state.rootId, rootX, rootY, { bounds, damping })
}

export function matchesStatusFilter(node: LayoutNode, filter: GraphStatusFilter): boolean {
  if (filter === 'all') return true
  if (node.kind === 'entity' || node.kind === 'opaque') return true
  return (node.statusBucket ?? 'active') === filter
}

export function fitViewport(
  state: LayoutState,
  width: number,
  height: number,
  padding = 48,
): ViewportTransform {
  const nodes = Object.values(state.nodes)
  if (nodes.length === 0 || width <= 0 || height <= 0) {
    return { scale: 1, x: width / 2, y: height / 2 }
  }
  let minX = Number.POSITIVE_INFINITY
  let minY = Number.POSITIVE_INFINITY
  let maxX = Number.NEGATIVE_INFINITY
  let maxY = Number.NEGATIVE_INFINITY
  for (const node of nodes) {
    minX = Math.min(minX, node.x - node.radius)
    minY = Math.min(minY, node.y - node.radius)
    maxX = Math.max(maxX, node.x + node.radius)
    maxY = Math.max(maxY, node.y + node.radius)
  }
  const contentWidth = Math.max(maxX - minX, 1)
  const contentHeight = Math.max(maxY - minY, 1)
  const scale = Math.max(
    0.2,
    Math.min((width - padding * 2) / contentWidth, (height - padding * 2) / contentHeight, 1.8),
  )
  const centerX = (minX + maxX) / 2
  const centerY = (minY + maxY) / 2
  return {
    scale,
    x: width / 2 - centerX * scale,
    y: height / 2 - centerY * scale,
  }
}

export function polygonSides(kind: GraphNodeKind): number {
  if (kind === 'entity' || kind === 'opaque') return 6
  if (kind === 'claim') return 4
  return 0
}

export function polygonPoints(kind: GraphNodeKind, radius: number): Array<{ x: number; y: number }> {
  if (kind === 'entity' || kind === 'opaque') {
    const points: Array<{ x: number; y: number }> = []
    for (let i = 0; i < 6; i += 1) {
      const angle = -Math.PI / 2 + (i * Math.PI) / 3
      points.push({ x: Math.cos(angle) * radius, y: Math.sin(angle) * radius })
    }
    return points
  }
  if (kind === 'claim') {
    return [
      { x: 0, y: -radius },
      { x: radius, y: 0 },
      { x: 0, y: radius },
      { x: -radius, y: 0 },
    ]
  }
  return []
}

export function polygonPointsAttr(kind: GraphNodeKind, radius: number): string {
  return polygonPoints(kind, radius)
    .map((point) => `${point.x.toFixed(2)},${point.y.toFixed(2)}`)
    .join(' ')
}

export function boundaryDistance(
  kind: GraphNodeKind,
  radius: number,
  dirX: number,
  dirY: number,
): number {
  const length = Math.hypot(dirX, dirY)
  if (length <= 1e-9) return radius
  const dx = dirX / length
  const dy = dirY / length
  if (kind === 'observation') return radius
  const points = polygonPoints(kind, radius)
  if (points.length === 0) return radius
  let best = Number.POSITIVE_INFINITY
  for (let i = 0; i < points.length; i += 1) {
    const p1 = points[i]
    const p2 = points[(i + 1) % points.length]
    const sx = p2.x - p1.x
    const sy = p2.y - p1.y
    const denom = dx * sy - dy * sx
    if (Math.abs(denom) <= 1e-9) continue
    const t = (p1.x * sy - p1.y * sx) / denom
    const u = (p1.x * dy - p1.y * dx) / denom
    if (t > 0 && u >= -1e-6 && u <= 1 + 1e-6 && t < best) best = t
  }
  return Number.isFinite(best) ? best : radius
}

export function clipEdge(from: LayoutNode, to: LayoutNode): ClippedEdge {
  const dx = to.x - from.x
  const dy = to.y - from.y
  const length = Math.hypot(dx, dy)
  if (length <= 1e-9) {
    return { x1: from.x, y1: from.y, x2: to.x, y2: to.y, angle: 0 }
  }
  const ux = dx / length
  const uy = dy / length
  const start = boundaryDistance(from.kind, from.radius, ux, uy) + 3
  const end = boundaryDistance(to.kind, to.radius, -ux, -uy) + 3
  const clampedStart = Math.min(start, length * 0.45)
  const clampedEnd = Math.min(end, length * 0.45)
  return {
    x1: from.x + ux * clampedStart,
    y1: from.y + uy * clampedStart,
    x2: to.x - ux * clampedEnd,
    y2: to.y - uy * clampedEnd,
    angle: Math.atan2(uy, ux),
  }
}

function segmentsIntersect(
  a: { x: number; y: number },
  b: { x: number; y: number },
  c: { x: number; y: number },
  d: { x: number; y: number },
): boolean {
  const orient = (
    p: { x: number; y: number },
    q: { x: number; y: number },
    r: { x: number; y: number },
  ): number => (q.x - p.x) * (r.y - p.y) - (q.y - p.y) * (r.x - p.x)
  const o1 = orient(a, b, c)
  const o2 = orient(a, b, d)
  const o3 = orient(c, d, a)
  const o4 = orient(c, d, b)
  return o1 * o2 < 0 && o3 * o4 < 0
}

export function countEdgeCrossings(state: LayoutState): number {
  const relationEdges = state.edges.filter((edge) => edge.kind === 'relation')
  const segments = relationEdges
    .map((edge) => {
      const from = state.nodes[edge.from]
      const to = state.nodes[edge.to]
      if (!from || !to) return null
      const clipped = clipEdge(from, to)
      return {
        edge,
        a: { x: clipped.x1, y: clipped.y1 },
        b: { x: clipped.x2, y: clipped.y2 },
      }
    })
    .filter((segment): segment is NonNullable<typeof segment> => segment !== null)
  let crossings = 0
  for (let i = 0; i < segments.length; i += 1) {
    for (let j = i + 1; j < segments.length; j += 1) {
      const first = segments[i]
      const second = segments[j]
      if (
        first.edge.from === second.edge.from ||
        first.edge.from === second.edge.to ||
        first.edge.to === second.edge.from ||
        first.edge.to === second.edge.to
      ) {
        continue
      }
      if (segmentsIntersect(first.a, first.b, second.a, second.b)) crossings += 1
    }
  }
  return crossings
}

export function branchIdsInAngularOrder(state: LayoutState): string[] {
  return Object.keys(state.branchAngles).sort(
    (a, b) => normalizeAngle(state.branchAngles[a]) - normalizeAngle(state.branchAngles[b]),
  )
}
