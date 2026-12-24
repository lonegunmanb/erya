import { describe, expect, it } from 'vitest'
import type { GraphPreviewResp } from './graphApi'
import {
  SCAN_DIRECTIONS,
  branchIdsInAngularOrder,
  buildInitialLayout,
  clipEdge,
  collapseNode,
  countEdgeCrossings,
  dragNode,
  expandNode,
  fitViewport,
  matchesStatusFilter,
  polygonPoints,
  polygonSides,
  redistributeRoot,
  scanGapDirection,
} from './layoutEngine'

function normalize(angle: number): number {
  const twoPi = Math.PI * 2
  let value = angle % twoPi
  if (value < 0) value += twoPi
  return value
}

function angleDelta(from: number, to: number): number {
  let delta = normalize(to) - normalize(from)
  if (delta > Math.PI) delta -= Math.PI * 2
  if (delta < -Math.PI) delta += Math.PI * 2
  return delta
}

function minCircularGap(angles: number[]): number {
  if (angles.length < 2) return Math.PI * 2
  let minGap = Math.PI * 2
  for (let i = 0; i < angles.length; i += 1) {
    const next = i === angles.length - 1 ? angles[0] + Math.PI * 2 : angles[i + 1]
    minGap = Math.min(minGap, next - angles[i])
  }
  return minGap
}

function assertDistinctNodePositions(nodes: Array<{ x: number; y: number }>): void {
  for (let i = 0; i < nodes.length; i += 1) {
    for (let j = i + 1; j < nodes.length; j += 1) {
      expect(Math.hypot(nodes[i].x - nodes[j].x, nodes[i].y - nodes[j].y)).toBeGreaterThan(1)
    }
  }
}

function starPreview(branches: number): GraphPreviewResp {
  const nodes = [{ entity_id: 'root', label: 'Root', visible_spaces: ['/team/a'], total_degree: branches }]
  const edges = []
  for (let i = 0; i < branches; i += 1) {
    const peer = `peer-${String(i).padStart(2, '0')}`
    nodes.push({ entity_id: peer, label: peer, visible_spaces: ['/team/a'], total_degree: 1 })
    edges.push({
      space_path: '/team/a',
      from_entity: 'root',
      to_entity: peer,
      predicate: `rel_${i}`,
      link_id: `link-${i}`,
      link_version: 1,
      link_status: 'ACTIVE',
      epistemic_status: 'SUPPORTED',
    })
  }
  return {
    root_entity_id: 'root',
    nodes,
    edges,
    standalone_claims: [],
    observations: [],
  }
}

function expansionPreview(peerId: string, suffix: string): GraphPreviewResp {
  const newPeer = `new-${suffix}`
  return {
    root_entity_id: peerId,
    nodes: [
      { entity_id: peerId, label: peerId, visible_spaces: ['/team/a'], total_degree: 2 },
      { entity_id: newPeer, label: newPeer, visible_spaces: ['/team/b'], total_degree: 1 },
    ],
    edges: [
      {
        space_path: '/team/a',
        from_entity: peerId,
        to_entity: newPeer,
        predicate: `expanded_${suffix}`,
        link_id: `expanded-link-${suffix}`,
        link_version: 1,
        link_status: 'PENDING_TARGET',
        pending_side: 'TARGET',
      },
    ],
    standalone_claims: [],
    observations: [
      {
        obs_id: `obs-${suffix}`,
        entity_id: newPeer,
        claim_id: `expanded-link-${suffix}`,
        title: `Evidence ${suffix}`,
        media_category: 'DOCUMENT',
      },
    ],
  }
}

describe('layoutEngine Scheme B geometry', () => {
  it('uses strictly <= 6-sided SVG primitives and never octagons', () => {
    expect(polygonSides('entity')).toBe(6)
    expect(polygonSides('opaque')).toBe(6)
    expect(polygonSides('claim')).toBe(4)
    expect(polygonSides('observation')).toBe(0)
    expect(polygonPoints('entity', 30)).toHaveLength(6)
    expect(polygonPoints('opaque', 26)).toHaveLength(6)
    expect(polygonPoints('claim', 16)).toHaveLength(4)
    for (const kind of ['entity', 'opaque', 'claim', 'observation'] as const) {
      expect(polygonSides(kind)).toBeLessThanOrEqual(6)
      expect(polygonSides(kind)).not.toBe(8)
    }
  })

  it('lays out root, ring-1 claims, ring-2 peers, standalone claims and flank observations', () => {
    const preview: GraphPreviewResp = {
      root_entity_id: 'root',
      nodes: [
        { entity_id: 'root', label: 'Root', visible_spaces: ['/team/a'], total_degree: 2 },
        { entity_id: 'peer', label: 'Peer', visible_spaces: ['/team/a'], total_degree: 1 },
      ],
      edges: [
        {
          space_path: '/team/a',
          from_entity: 'root',
          to_entity: 'peer',
          predicate: 'works_with',
          link_id: 'link-1',
          link_version: 2,
          link_status: 'PENDING_SOURCE',
          pending_side: 'SOURCE',
        },
      ],
      standalone_claims: [
        {
          claim_id: 'claim-1',
          predicate: 'is_active',
          entity_id: 'root',
          epistemic_status: 'SUPPORTED',
        },
      ],
      observations: [
        {
          obs_id: 'obs-1',
          entity_id: 'peer',
          claim_id: 'link-1',
          title: 'Interview',
          media_category: 'AUDIO',
        },
      ],
    }
    const layout = buildInitialLayout(preview)
    expect(layout.rootId).toBe('root')
    expect(layout.nodes.root.x).toBe(0)
    expect(layout.nodes.root.y).toBe(0)
    const edgeClaim = layout.nodes['edge:link-1']
    expect(edgeClaim.kind).toBe('claim')
    expect(edgeClaim.ring).toBe(1)
    expect(edgeClaim.statusBucket).toBe('pending')
    expect(layout.nodes.peer.kind).toBe('entity')
    expect(layout.nodes.peer.ring).toBe(2)
    const standalone = Object.values(layout.nodes).find((node) => node.standalone === true)
    expect(standalone?.kind).toBe('claim')
    expect(standalone?.ring).toBe(1)
    const observation = Object.values(layout.nodes).find((node) => node.kind === 'observation')
    expect(observation?.kind).toBe('observation')
    expect(observation?.parentId).toBe('edge:link-1')
    expect(Math.hypot(observation!.x, observation!.y)).toBeGreaterThan(
      Math.hypot(edgeClaim.x, edgeClaim.y),
    )
  })

  it('renders opaque stubs as safe dashed nodes without leaking labels', () => {
    const preview: GraphPreviewResp = {
      root_entity_id: 'root',
      nodes: [
        { entity_id: 'root', label: 'Root', visible_spaces: ['/team/a'] },
        {
          entity_id: 'opaque:link-secret',
          opaque: true,
          label: 'TOP SECRET LEAK',
          visible_spaces: ['/secret'],
          total_degree: 99,
        },
      ],
      edges: [
        {
          space_path: '/team/a',
          from_entity: 'root',
          to_entity: 'opaque:link-secret',
          predicate: 'links_to',
          link_id: 'link-secret',
        },
      ],
    }
    const layout = buildInitialLayout(preview)
    const opaque = layout.nodes['opaque:link-secret']
    expect(opaque.kind).toBe('opaque')
    expect(opaque.opaque).toBe(true)
    expect(opaque.label).toBe('[无权查看]')
    expect(opaque.visibleSpaces).toBeUndefined()
    expect(JSON.stringify(opaque)).not.toContain('TOP SECRET LEAK')
    expect(JSON.stringify(opaque)).not.toContain('/secret')
  })
})

describe('layoutEngine incremental expansion and collapse', () => {
  it('freezes 100% of existing node coordinates (0.00px drift) on + expansion', () => {
    const initial = buildInitialLayout(starPreview(4))
    const before = Object.fromEntries(
      Object.entries(initial.nodes).map(([id, node]) => [id, { x: node.x, y: node.y }]),
    )
    const expanded = expandNode(initial, expansionPreview('peer-00', 'a'), 'peer-00')
    expect(expanded.expanded['peer-00']).toBe(true)
    expect(expanded.nodes['new-a']).toBeDefined()
    expect(expanded.nodes['edge:expanded-link-a']).toBeDefined()
    for (const [id, coords] of Object.entries(before)) {
      const node = expanded.nodes[id]
      expect(node, `existing node ${id} must survive`).toBeDefined()
      expect(node.x - coords.x).toBe(0)
      expect(node.y - coords.y).toBe(0)
    }
    const newClaim = expanded.nodes['edge:expanded-link-a']
    const newPeer = expanded.nodes['new-a']
    expect(newClaim.kind).toBe('claim')
    expect(newPeer.kind).toBe('entity')
    expect(newClaim.branchId).toBe('peer-00')
    expect(newPeer.branchId).toBe('peer-00')
    expect(expanded.childrenByParent['peer-00']).toContain('edge:expanded-link-a')
    const observation = Object.values(expanded.nodes).find((node) => node.kind === 'observation')
    expect(observation).toBeDefined()
    expect(observation?.parentId).toBe('edge:expanded-link-a')
  })

  it('uses 24-direction gap scanning and picks a clear direction', () => {
    expect(SCAN_DIRECTIONS).toBe(24)
    const initial = buildInitialLayout(starPreview(6))
    const anchor = initial.nodes.root
    const { angle } = scanGapDirection(anchor, 16, initial.nodes, initial.rootId)
    expect(Number.isFinite(angle)).toBe(true)
    expect(angle).toBeGreaterThanOrEqual(0)
    expect(angle).toBeLessThan(Math.PI * 2)
  })

  it('recursively collapses the expanded subtree on − and removes dangling edges', () => {
    const initial = buildInitialLayout(starPreview(2))
    const once = expandNode(initial, expansionPreview('peer-00', 'a'), 'peer-00')
    const twice = expandNode(once, expansionPreview('new-a', 'b'), 'new-a')
    expect(twice.nodes['new-b']).toBeDefined()
    const collapsed = collapseNode(twice, 'peer-00')
    expect(collapsed.nodes.root).toBeDefined()
    expect(collapsed.nodes['peer-00']).toBeDefined()
    expect(collapsed.nodes['new-a']).toBeUndefined()
    expect(collapsed.nodes['edge:expanded-link-a']).toBeUndefined()
    expect(collapsed.nodes['new-b']).toBeUndefined()
    expect(collapsed.expanded['peer-00']).toBeUndefined()
    expect(collapsed.expanded['new-a']).toBeUndefined()
    for (const edge of collapsed.edges) {
      expect(collapsed.nodes[edge.from]).toBeDefined()
      expect(collapsed.nodes[edge.to]).toBeDefined()
    }
  })

  it('handles a 100-edge super-node and cyclic previews without infinite loops', () => {
    const big = starPreview(100)
    big.nodes[0].folded_super_node = true
    big.nodes[0].total_degree = 100
    big.edges.push({
      space_path: '/team/a',
      from_entity: 'peer-00',
      to_entity: 'peer-01',
      predicate: 'cycle_edge',
      link_id: 'cycle-1',
    })
    big.edges.push({
      space_path: '/team/a',
      from_entity: 'peer-01',
      to_entity: 'peer-00',
      predicate: 'cycle_edge_back',
      link_id: 'cycle-2',
    })
    const layout = buildInitialLayout(big)
    expect(layout.nodes.root.foldedSuperNode).toBe(true)
    expect(Object.keys(layout.nodes).length).toBeGreaterThanOrEqual(201)
    expect(layout.nodes['edge:link-99']).toBeDefined()
    expect(layout.nodes['edge:cycle-1']).toBeDefined()

    const preview = expansionPreview('root', 'cycle')
    preview.edges.push({
      space_path: '/team/a',
      from_entity: 'new-cycle',
      to_entity: 'root',
      predicate: 'back_edge',
      link_id: 'back-cycle',
    })
    const before = Object.values(layout.nodes).map((node) => ({ id: node.id, x: node.x, y: node.y }))
    const expanded = expandNode(layout, preview, 'root')
    for (const coords of before) {
      const node = expanded.nodes[coords.id]
      expect(node.x).toBe(coords.x)
      expect(node.y).toBe(coords.y)
    }
    expect(expanded.nodes['new-cycle']).toBeDefined()
  })
})

describe('layoutEngine angular spoke re-sorting and root drag', () => {
  it('re-sorts branches by polar angle on cross-sector drag and eliminates crossings', () => {
    const initial = buildInitialLayout(starPreview(4))
    const branchOrderBefore = branchIdsInAngularOrder(initial)
    const draggedBranch = 'peer-00'
    const targetAngle = (135 * Math.PI) / 180
    const targetX = Math.cos(targetAngle) * 260
    const targetY = Math.sin(targetAngle) * 260
    const dragged = dragNode(initial, draggedBranch, targetX, targetY)
    expect(normalize(dragged.branchAngles[draggedBranch])).toBeCloseTo(normalize(targetAngle), 4)
    const orderAfter = branchIdsInAngularOrder(dragged)
    expect(orderAfter).not.toEqual(branchOrderBefore)
    expect(orderAfter.indexOf(draggedBranch)).toBe(1)
    const sortedAngles = orderAfter.map((id) => normalize(dragged.branchAngles[id]))
    for (let i = 1; i < sortedAngles.length; i += 1) {
      expect(sortedAngles[i]).toBeGreaterThan(sortedAngles[i - 1])
    }
    const spacing = Math.PI / 2
    for (let i = 1; i < sortedAngles.length; i += 1) {
      expect(sortedAngles[i] - sortedAngles[i - 1]).toBeCloseTo(spacing, 4)
    }
    expect(dragged.nodes[draggedBranch].x).toBeCloseTo(targetX, 3)
    expect(dragged.nodes[draggedBranch].y).toBeCloseTo(targetY, 3)
    expect(countEdgeCrossings(dragged)).toBeLessThanOrEqual(countEdgeCrossings(initial))
    expect(countEdgeCrossings(dragged)).toBe(0)
    for (const [id, node] of Object.entries(initial.nodes)) {
      if (node.branchId !== draggedBranch || id === draggedBranch) continue
      const beforeAngle = Math.atan2(node.y, node.x)
      const afterAngle = Math.atan2(dragged.nodes[id].y, dragged.nodes[id].x)
      const delta = Math.atan2(
        Math.sin(afterAngle - beforeAngle),
        Math.cos(afterAngle - beforeAngle),
      )
      expect(Math.abs(delta)).toBeLessThan(Math.PI * 2)
    }
  })

  it('redistributes the root fan toward open canvas with damping', () => {
    const initial = buildInitialLayout(starPreview(4))
    const bounds = { width: 1000, height: 700 }
    const moved = redistributeRoot(initial, 80, 80, bounds, 0.65)
    expect(moved.nodes.root.x).toBe(80)
    expect(moved.nodes.root.y).toBe(80)
    expect(moved.branchAngles['peer-00']).not.toBe(initial.branchAngles['peer-00'])
    const rootDragged = dragNode(initial, 'root', 80, 80, { bounds, damping: 0.65 })
    expect(rootDragged.nodes.root.x).toBe(80)
    expect(rootDragged.nodes.root.y).toBe(80)
  })
})

describe('layoutEngine clipping and viewport', () => {
  it('clips edges to shape boundaries and keeps endpoints inside the segment', () => {
    const layout = buildInitialLayout(starPreview(1))
    const from = layout.nodes.root
    const to = layout.nodes['edge:link-0']
    const clipped = clipEdge(from, to)
    const length = Math.hypot(to.x - from.x, to.y - from.y)
    expect(Math.hypot(clipped.x1 - from.x, clipped.y1 - from.y)).toBeGreaterThan(0)
    expect(Math.hypot(clipped.x1 - from.x, clipped.y1 - from.y)).toBeLessThan(length)
    expect(Math.hypot(clipped.x2 - to.x, clipped.y2 - to.y)).toBeGreaterThan(0)
    expect(Number.isFinite(clipped.angle)).toBe(true)
  })

  it('fits the whole graph into a viewport and never returns a zero scale', () => {
    const layout = buildInitialLayout(starPreview(3))
    const transform = fitViewport(layout, 1000, 700)
    expect(transform.scale).toBeGreaterThan(0.2)
    expect(Number.isFinite(transform.x)).toBe(true)
    expect(Number.isFinite(transform.y)).toBe(true)
    const empty = buildInitialLayout({ root_entity_id: 'solo', nodes: [], edges: [] })
    expect(fitViewport(empty, 800, 600).scale).toBeGreaterThan(0)
    expect(fitViewport({ ...empty, nodes: {} }, 800, 600).scale).toBe(1)
  })
})

describe('layoutEngine QC regression guards', () => {
  it('attaches observations only to the exact matching diamonds and points circle -> diamond', () => {
    const preview: GraphPreviewResp = {
      root_entity_id: 'root',
      nodes: [
        { entity_id: 'root', label: 'Root', visible_spaces: ['/t'], total_degree: 2 },
        { entity_id: 'a', label: 'A', visible_spaces: ['/t'], total_degree: 1 },
        { entity_id: 'b', label: 'B', visible_spaces: ['/t'], total_degree: 1 },
      ],
      edges: [
        {
          space_path: '/t',
          from_entity: 'root',
          to_entity: 'a',
          predicate: 'rel_a',
          link_id: 'link-a',
          link_version: 1,
          link_status: 'ACTIVE',
          epistemic_status: 'SUPPORTED',
          root_obs_ids: ['obs-shared'],
        },
        {
          space_path: '/t',
          from_entity: 'root',
          to_entity: 'b',
          predicate: 'rel_b',
          link_id: 'link-b',
          link_version: 1,
          link_status: 'ACTIVE',
          epistemic_status: 'SUPPORTED',
          root_obs_ids: ['obs-b', 'obs-shared'],
        },
      ],
      standalone_claims: [
        {
          claim_id: 'clm-c',
          predicate: 'note',
          entity_id: 'root',
          epistemic_status: 'CONTESTED',
          root_obs_ids: ['obs-c'],
          space_path: '/t',
        },
      ],
      observations: [
        { obs_id: 'obs-shared', space_path: '/t', claim_id: 'fact-shared', title: 'Shared' },
        { obs_id: 'obs-b', space_path: '/t', claim_id: 'fact-b', title: 'B only' },
        { obs_id: 'obs-c', space_path: '/t', claim_id: 'clm-c', title: 'Standalone' },
      ],
    }
    const layout = buildInitialLayout(preview)
    const claimA = Object.values(layout.nodes).find((n) => n.kind === 'claim' && n.linkId === 'link-a')!
    const claimB = Object.values(layout.nodes).find((n) => n.kind === 'claim' && n.linkId === 'link-b')!
    const standalone = Object.values(layout.nodes).find(
      (n) => n.kind === 'claim' && n.standalone === true && n.claimId === 'clm-c',
    )!
    const obsNodes = Object.values(layout.nodes).filter((n) => n.kind === 'observation')
    const sharedNodes = obsNodes.filter((n) => n.obsId === 'obs-shared')
    expect(sharedNodes.map((n) => n.parentId).sort()).toEqual([claimA.id, claimB.id].sort())
    expect(obsNodes.filter((n) => n.obsId === 'obs-b').map((n) => n.parentId)).toEqual([claimB.id])
    expect(obsNodes.filter((n) => n.obsId === 'obs-c').map((n) => n.parentId)).toEqual([standalone.id])
    for (const obs of obsNodes) {
      expect(obs.parentId).not.toBeUndefined()
      const obsEdge = layout.edges.find((e) => e.kind === 'observation' && e.from === obs.id)
      expect(obsEdge).toBeDefined()
      expect(obsEdge!.to).toBe(obs.parentId)
    }
  })

  it('keeps shared peers while any contributing expansion remains and removes them on last collapse', () => {
    const initial = starPreview(2)
    const stateA = buildInitialLayout(initial)
    const respA: GraphPreviewResp = {
      root_entity_id: 'peer-00',
      nodes: [
        { entity_id: 'peer-00', label: 'peer-00', visible_spaces: ['/t'], total_degree: 2 },
        { entity_id: 'shared', label: 'Shared', visible_spaces: ['/t'], total_degree: 2 },
      ],
      edges: [
        {
          space_path: '/t',
          from_entity: 'peer-00',
          to_entity: 'shared',
          predicate: 'via_a',
          link_id: 'link-a-shared',
          link_status: 'ACTIVE',
        },
      ],
      standalone_claims: [],
      observations: [],
    }
    const respB: GraphPreviewResp = {
      root_entity_id: 'peer-01',
      nodes: [
        { entity_id: 'peer-01', label: 'peer-01', visible_spaces: ['/t'], total_degree: 2 },
        { entity_id: 'shared', label: 'Shared', visible_spaces: ['/t'], total_degree: 2 },
      ],
      edges: [
        {
          space_path: '/t',
          from_entity: 'peer-01',
          to_entity: 'shared',
          predicate: 'via_b',
          link_id: 'link-b-shared',
          link_status: 'ACTIVE',
        },
      ],
      standalone_claims: [],
      observations: [],
    }
    const expandedA = expandNode(stateA, respA, 'peer-00')
    const both = expandNode(expandedA, respB, 'peer-01')
    expect(both.nodes.shared).toBeDefined()
    expect(both.expanded['peer-00']).toBe(true)
    expect(both.expanded['peer-01']).toBe(true)
    const afterCollapseA = collapseNode(both, 'peer-00')
    expect(afterCollapseA.expanded['peer-00']).toBeFalsy()
    expect(afterCollapseA.expanded['peer-01']).toBe(true)
    expect(afterCollapseA.nodes.shared).toBeDefined()
    expect(Object.values(afterCollapseA.nodes).some((n) => n.linkId === 'link-b-shared')).toBe(true)
    expect(Object.values(afterCollapseA.nodes).some((n) => n.linkId === 'link-a-shared')).toBe(false)
    const afterCollapseB = collapseNode(afterCollapseA, 'peer-01')
    expect(afterCollapseB.expanded['peer-01']).toBeFalsy()
    expect(afterCollapseB.nodes.shared).toBeUndefined()
    expect(Object.values(afterCollapseB.nodes).some((n) => n.linkId === 'link-b-shared')).toBe(false)
  })

  it('preserves hop-ring radii and branch grouping when dragging a branch across sectors', () => {
    const initial = buildInitialLayout(starPreview(2))
    const claimBefore = Object.values(initial.nodes).find((n) => n.linkId === 'link-0')!
    const peerBefore = initial.nodes['peer-00']
    const rClaimBefore = Math.hypot(claimBefore.x, claimBefore.y)
    const rPeerBefore = Math.hypot(peerBefore.x, peerBefore.y)
    const dragged = dragNode(initial, 'peer-00', 12, 8)
    const claimAfter = Object.values(dragged.nodes).find((n) => n.linkId === 'link-0')!
    const peerAfter = dragged.nodes['peer-00']
    expect(Math.hypot(claimAfter.x, claimAfter.y)).toBeCloseTo(rClaimBefore, 4)
    expect(Math.hypot(peerAfter.x, peerAfter.y)).toBeCloseTo(rPeerBefore, 4)
    const a0 = Math.atan2(claimBefore.y, claimBefore.x)
    const b0 = Math.atan2(peerBefore.y, peerBefore.x)
    const a1 = Math.atan2(claimAfter.y, claimAfter.x)
    const b1 = Math.atan2(peerAfter.y, peerAfter.x)
    const delta0 = Math.atan2(Math.sin(b0 - a0), Math.cos(b0 - a0))
    const delta1 = Math.atan2(Math.sin(b1 - a1), Math.cos(b1 - a1))
    expect(Math.abs(delta1 - delta0)).toBeLessThan(0.3)
  })

  it('fits the damped root fan inside the passed visible world bounds', () => {
    const initial = buildInitialLayout(starPreview(4))
    const bounds = { minX: 0, minY: 0, maxX: 500, maxY: 400 }
    const moved = dragNode(initial, 'root', 20, 20, { bounds, damping: 0.65 })
    for (const node of Object.values(moved.nodes)) {
      expect(node.x).toBeGreaterThanOrEqual(-1)
      expect(node.y).toBeGreaterThanOrEqual(-1)
      expect(node.x).toBeLessThanOrEqual(500)
      expect(node.y).toBeLessThanOrEqual(400)
    }
  })

  it('keeps governance and epistemic state separate for ACTIVE links with disputed evidence', () => {
    const preview = starPreview(2)
    preview.edges[0].epistemic_status = 'CONTESTED'
    preview.edges[1].epistemic_status = 'REFUTED'
    const layout = buildInitialLayout(preview)
    const contested = Object.values(layout.nodes).find((n) => n.linkId === 'link-0')!
    const refuted = Object.values(layout.nodes).find((n) => n.linkId === 'link-1')!
    expect(contested.linkStatus).toBe('ACTIVE')
    expect(contested.epistemicStatus).toBe('CONTESTED')
    expect(contested.statusBucket).toBe('pending')
    expect(matchesStatusFilter(contested, 'pending')).toBe(true)
    expect(refuted.linkStatus).toBe('ACTIVE')
    expect(refuted.epistemicStatus).toBe('REFUTED')
    expect(refuted.statusBucket).toBe('disconnected')
    expect(matchesStatusFilter(refuted, 'disconnected')).toBe(true)
  })

  it('keeps shared-root evidence stable and owned by its intended diamond across + expansion (QC-002)', () => {
    const initial: GraphPreviewResp = {
      root_entity_id: 'root',
      nodes: [
        { entity_id: 'root', label: 'Root', visible_spaces: ['/t'], total_degree: 1 },
        { entity_id: 'a', label: 'A', visible_spaces: ['/t'], total_degree: 1 },
      ],
      edges: [
        {
          space_path: '/t',
          from_entity: 'root',
          to_entity: 'a',
          predicate: 'rel_a',
          link_id: 'link-a',
          link_version: 1,
          link_status: 'ACTIVE',
          epistemic_status: 'SUPPORTED',
          root_obs_ids: ['obs-shared'],
        },
      ],
      standalone_claims: [],
      observations: [
        {
          obs_id: 'obs-shared',
          space_path: '/t',
          claim_id: 'fact-shared-a',
          title: 'Shared root evidence',
        },
      ],
    }
    const state = buildInitialLayout(initial)
    const claimA = Object.values(state.nodes).find((n) => n.kind === 'claim' && n.linkId === 'link-a')!
    const oldObs = Object.values(state.nodes).find((n) => n.kind === 'observation')!
    expect(oldObs.parentId).toBe(claimA.id)
    const oldObsId = oldObs.id

    const expansion: GraphPreviewResp = {
      root_entity_id: 'a',
      nodes: [
        { entity_id: 'a', label: 'A', visible_spaces: ['/t'], total_degree: 2 },
        { entity_id: 'b', label: 'B', visible_spaces: ['/t'], total_degree: 1 },
      ],
      edges: [
        {
          space_path: '/t',
          from_entity: 'a',
          to_entity: 'b',
          predicate: 'rel_b',
          link_id: 'link-b',
          link_version: 1,
          link_status: 'ACTIVE',
          epistemic_status: 'SUPPORTED',
          root_obs_ids: ['obs-shared'],
        },
      ],
      standalone_claims: [],
      observations: [
        {
          obs_id: 'obs-shared',
          space_path: '/t',
          claim_id: 'fact-shared-b',
          title: 'Shared root evidence',
        },
      ],
    }
    const expanded = expandNode(state, expansion, 'a')
    const claimB = Object.values(expanded.nodes).find((n) => n.kind === 'claim' && n.linkId === 'link-b')!
    const sharedObs = Object.values(expanded.nodes).filter(
      (n) => n.kind === 'observation' && n.obsId === 'obs-shared',
    )
    expect(sharedObs).toHaveLength(2)
    expect(expanded.nodes[oldObsId]).toBeDefined()
    expect(expanded.nodes[oldObsId].parentId).toBe(claimA.id)
    expect(expanded.nodes[oldObsId].parentId).not.toBe('a')
    const newObs = sharedObs.find((n) => n.id !== oldObsId)!
    expect(newObs.parentId).toBe(claimB.id)
    const arrowsToA = expanded.edges.filter(
      (e) => e.kind === 'observation' && e.to === claimA.id,
    )
    expect(arrowsToA).toHaveLength(1)
    expect(arrowsToA[0].from).toBe(oldObsId)
    const arrowsToB = expanded.edges.filter(
      (e) => e.kind === 'observation' && e.to === claimB.id,
    )
    expect(arrowsToB).toHaveLength(1)
    expect(arrowsToB[0].from).toBe(newObs.id)
    for (const obs of sharedObs) {
      const edge = expanded.edges.find((e) => e.kind === 'observation' && e.from === obs.id)
      expect(edge?.to).toBe(obs.parentId)
    }
    const repeated = expandNode(expanded, expansion, 'a')
    expect(repeated.nodes[oldObsId].id).toBe(oldObsId)
    expect(Object.keys(repeated.nodes).sort()).toEqual(Object.keys(expanded.nodes).sort())
  })

  it('removes dependent expansion chains on collapse unless independently reachable (QC-003)', () => {
    const baseline: GraphPreviewResp = {
      root_entity_id: 'R',
      nodes: [
        { entity_id: 'R', label: 'R', visible_spaces: ['/t'], total_degree: 1 },
        { entity_id: 'S', label: 'S', visible_spaces: ['/t'], total_degree: 2 },
        { entity_id: 'A', label: 'A', visible_spaces: ['/t'], total_degree: 2 },
      ],
      edges: [
        {
          space_path: '/t',
          from_entity: 'R',
          to_entity: 'S',
          predicate: 'rel_rs',
          link_id: 'link-rs',
          link_status: 'ACTIVE',
        },
        {
          space_path: '/t',
          from_entity: 'S',
          to_entity: 'A',
          predicate: 'rel_sa',
          link_id: 'link-sa',
          link_status: 'ACTIVE',
        },
      ],
      standalone_claims: [],
      observations: [],
    }
    const oneHop = (from: string, to: string, suffix: string): GraphPreviewResp => ({
      root_entity_id: from,
      nodes: [
        { entity_id: from, label: from, visible_spaces: ['/t'], total_degree: 2 },
        { entity_id: to, label: to, visible_spaces: ['/t'], total_degree: 2 },
      ],
      edges: [
        {
          space_path: '/t',
          from_entity: from,
          to_entity: to,
          predicate: `rel_${suffix}`,
          link_id: `link-${suffix}`,
          link_status: 'ACTIVE',
        },
      ],
      standalone_claims: [],
      observations: [],
    })
    let state = buildInitialLayout(baseline)
    state = expandNode(state, oneHop('A', 'B', 'ab'), 'A')
    state = expandNode(state, oneHop('B', 'C', 'bc'), 'B')
    state = expandNode(state, oneHop('C', 'D', 'cd'), 'C')
    expect(state.nodes.B).toBeDefined()
    expect(state.nodes.C).toBeDefined()
    expect(state.nodes.D).toBeDefined()
    expect(state.expanded.A).toBe(true)
    expect(state.expanded.B).toBe(true)
    expect(state.expanded.C).toBe(true)

    const collapsed = collapseNode(state, 'A')
    expect(collapsed.nodes.R).toBeDefined()
    expect(collapsed.nodes.S).toBeDefined()
    expect(collapsed.nodes.A).toBeDefined()
    expect(collapsed.nodes.B).toBeUndefined()
    expect(collapsed.nodes.C).toBeUndefined()
    expect(collapsed.nodes.D).toBeUndefined()
    expect(collapsed.expanded.A).toBeFalsy()
    expect(collapsed.expanded.B).toBeFalsy()
    expect(collapsed.expanded.C).toBeFalsy()
    expect(collapsed.edges.some((e) => e.id.includes('link-ab'))).toBe(false)
    expect(collapsed.edges.some((e) => e.id.includes('link-bc'))).toBe(false)
    expect(collapsed.edges.some((e) => e.id.includes('link-cd'))).toBe(false)
  })

  it('keeps root spokes separated across repeated drags after + and preserves hop rings on branch drag (QC-004)', () => {
    const initial = buildInitialLayout(starPreview(3))
    const rootExpansion: GraphPreviewResp = {
      root_entity_id: 'root',
      nodes: [
        { entity_id: 'root', label: 'Root', visible_spaces: ['/team/a'], total_degree: 4 },
        { entity_id: 'new-peer', label: 'New', visible_spaces: ['/team/a'], total_degree: 1 },
      ],
      edges: [
        {
          space_path: '/team/a',
          from_entity: 'root',
          to_entity: 'new-peer',
          predicate: 'rel_new',
          link_id: 'link-new',
          link_status: 'ACTIVE',
        },
      ],
      standalone_claims: [],
      observations: [],
    }
    const expanded = expandNode(initial, rootExpansion, 'root')
    expect(expanded.branchAngles['new-peer']).toBeDefined()
    expect(expanded.canonicalBranchAngles?.['new-peer']).toBeDefined()
    const initialAngles = Object.values(expanded.branchAngles)
    expect(new Set(initialAngles.map((a) => a.toFixed(4))).size).toBe(initialAngles.length)

    const bounds = { minX: 0, minY: 0, maxX: 900, maxY: 700 }
    let dragged = expanded
    for (let i = 0; i < 10; i += 1) {
      dragged = dragNode(dragged, 'root', 100 + i * 6, 80 + i * 4, { bounds, damping: 0.65 })
    }
    const root = dragged.nodes.root
    const angles = Object.values(dragged.nodes)
      .filter((n) => n.id !== 'root' && n.kind === 'entity')
      .map((n) => normalize(Math.atan2(n.y - root.y, n.x - root.x)))
      .sort((a, b) => a - b)
    let minGap = Math.PI * 2
    for (let i = 0; i < angles.length; i += 1) {
      const next = i === angles.length - 1 ? angles[0] + Math.PI * 2 : angles[i + 1]
      minGap = Math.min(minGap, next - angles[i])
    }
    expect(minGap).toBeGreaterThan(0.1)

    const chain: GraphPreviewResp = {
      root_entity_id: 'root',
      nodes: [
        { entity_id: 'root', label: 'Root', visible_spaces: ['/t'], total_degree: 1 },
        { entity_id: 'peer1', label: 'P1', visible_spaces: ['/t'], total_degree: 2 },
        { entity_id: 'peer2', label: 'P2', visible_spaces: ['/t'], total_degree: 1 },
      ],
      edges: [
        {
          space_path: '/t',
          from_entity: 'root',
          to_entity: 'peer1',
          predicate: 'rel1',
          link_id: 'link-1',
          link_status: 'ACTIVE',
        },
        {
          space_path: '/t',
          from_entity: 'peer1',
          to_entity: 'peer2',
          predicate: 'rel2',
          link_id: 'link-2',
          link_status: 'ACTIVE',
        },
      ],
      standalone_claims: [],
      observations: [],
    }
    const chainLayout = buildInitialLayout(chain)
    const beforeClaim1 = Object.values(chainLayout.nodes).find((n) => n.linkId === 'link-1')!
    const beforePeer1 = chainLayout.nodes.peer1
    const beforeClaim2 = Object.values(chainLayout.nodes).find((n) => n.linkId === 'link-2')!
    const beforePeer2 = chainLayout.nodes.peer2
    const draggedBranch = dragNode(chainLayout, 'peer1', 0, 200)
    const afterClaim1 = Object.values(draggedBranch.nodes).find((n) => n.linkId === 'link-1')!
    const afterPeer1 = draggedBranch.nodes.peer1
    const afterClaim2 = Object.values(draggedBranch.nodes).find((n) => n.linkId === 'link-2')!
    const afterPeer2 = draggedBranch.nodes.peer2
    const radius = (n: { x: number; y: number }) => Math.hypot(n.x, n.y)
    expect(radius(afterClaim1)).toBeCloseTo(radius(beforeClaim1), 4)
    expect(radius(afterPeer1)).toBeCloseTo(radius(beforePeer1), 4)
    expect(radius(afterClaim2)).toBeCloseTo(radius(beforeClaim2), 4)
    expect(radius(afterPeer2)).toBeCloseTo(radius(beforePeer2), 4)
    expect(radius(afterPeer2)).toBeGreaterThan(radius(afterPeer1))
    expect(radius(afterClaim2)).toBeGreaterThan(radius(afterClaim1))
  })

  it('fits a separated root fan inside every corner of world bounds across repeated drags after + (QC-004)', () => {
    const initial = buildInitialLayout(starPreview(4))
    const rootExpansion: GraphPreviewResp = {
      root_entity_id: 'root',
      nodes: [
        { entity_id: 'root', label: 'Root', visible_spaces: ['/team/a'], total_degree: 5 },
        { entity_id: 'new-peer', label: 'New', visible_spaces: ['/team/a'], total_degree: 1 },
      ],
      edges: [
        {
          space_path: '/team/a',
          from_entity: 'root',
          to_entity: 'new-peer',
          predicate: 'rel_new',
          link_id: 'link-new',
          link_status: 'ACTIVE',
        },
      ],
      standalone_claims: [],
      observations: [],
    }
    const bounds = { minX: 0, minY: 0, maxX: 900, maxY: 700 }
    const corners: Array<[number, number]> = [
      [885, 685],
      [15, 685],
      [885, 15],
      [15, 15],
    ]
    let state = expandNode(initial, rootExpansion, 'root')
    for (const [cx, cy] of corners) {
      for (let i = 0; i < 12; i += 1) {
        state = dragNode(state, 'root', cx, cy, { bounds, damping: 0.65 })
      }
      const root = state.nodes.root
      expect(root.x).toBeCloseTo(cx, 5)
      expect(root.y).toBeCloseTo(cy, 5)
      for (const node of Object.values(state.nodes)) {
        if (node.id === 'root') continue
        expect(node.x - node.radius).toBeGreaterThanOrEqual(bounds.minX - 1e-3)
        expect(node.x + node.radius).toBeLessThanOrEqual(bounds.maxX + 1e-3)
        expect(node.y - node.radius).toBeGreaterThanOrEqual(bounds.minY - 1e-3)
        expect(node.y + node.radius).toBeLessThanOrEqual(bounds.maxY + 1e-3)
      }
      const peers = Object.values(state.nodes).filter(
        (node) => node.id !== 'root' && node.kind === 'entity',
      )
      const angles = peers
        .map((node) => normalize(Math.atan2(node.y - root.y, node.x - root.x)))
        .sort((a, b) => a - b)
      let minGap = Math.PI * 2
      for (let i = 0; i < angles.length; i += 1) {
        const next = i === angles.length - 1 ? angles[0] + Math.PI * 2 : angles[i + 1]
        minGap = Math.min(minGap, next - angles[i])
      }
      expect(minGap).toBeGreaterThan(0.15)
      for (const peer of peers) {
        const branchId = peer.branchId
        const claims = Object.values(state.nodes).filter(
          (node) => node.kind === 'claim' && node.branchId === branchId,
        )
        for (const claim of claims) {
          const claimRadius = Math.hypot(claim.x - root.x, claim.y - root.y)
          const peerRadius = Math.hypot(peer.x - root.x, peer.y - root.y)
          expect(claimRadius).toBeLessThan(peerRadius)
        }
      }
    }
  })

  it('keeps a single drag at a corner inside bounds and preserves grouped descendant rings on cross-sector branch drag (QC-004)', () => {
    const bounds = { minX: 0, minY: 0, maxX: 900, maxY: 700 }
    const single = dragNode(buildInitialLayout(starPreview(4)), 'root', 885, 685, {
      bounds,
      damping: 0.65,
    })
    for (const node of Object.values(single.nodes)) {
      if (node.id === 'root') continue
      expect(node.x - node.radius).toBeGreaterThanOrEqual(bounds.minX - 1e-3)
      expect(node.x + node.radius).toBeLessThanOrEqual(bounds.maxX + 1e-3)
      expect(node.y - node.radius).toBeGreaterThanOrEqual(bounds.minY - 1e-3)
      expect(node.y + node.radius).toBeLessThanOrEqual(bounds.maxY + 1e-3)
    }

    const starExpansion: GraphPreviewResp = {
      root_entity_id: 'root',
      nodes: [
        { entity_id: 'root', label: 'Root', visible_spaces: ['/t'], total_degree: 3 },
        { entity_id: 'extra-peer', label: 'Extra', visible_spaces: ['/t'], total_degree: 1 },
      ],
      edges: [
        {
          space_path: '/t',
          from_entity: 'root',
          to_entity: 'extra-peer',
          predicate: 'rel_extra',
          link_id: 'link-extra',
          link_status: 'ACTIVE',
        },
      ],
      standalone_claims: [],
      observations: [],
    }
    let tree = expandNode(buildInitialLayout(starPreview(3)), starExpansion, 'root')
    const expansionA = (from: string, to: string): GraphPreviewResp => ({
      root_entity_id: from,
      nodes: [
        { entity_id: from, label: from, visible_spaces: ['/t'], total_degree: 2 },
        { entity_id: to, label: to, visible_spaces: ['/t'], total_degree: 1 },
      ],
      edges: [
        {
          space_path: '/t',
          from_entity: from,
          to_entity: to,
          predicate: `rel_${from}_${to}`,
          link_id: `link-${from}-${to}`,
          link_status: 'ACTIVE',
        },
      ],
      standalone_claims: [],
      observations: [],
    })
    tree = expandNode(tree, expansionA('peer-00', 'child-a'), 'peer-00')
    tree = expandNode(tree, expansionA('child-a', 'child-b'), 'child-a')
    const branchId = tree.nodes['peer-00'].branchId!
    const grouped = Object.values(tree.nodes).filter(
      (node) => node.id !== 'root' && node.branchId === branchId,
    )
    const rootBefore = tree.nodes.root
    const beforeRadii = new Map(
      grouped.map((node) => [
        node.id,
        Math.hypot(node.x - rootBefore.x, node.y - rootBefore.y),
      ]),
    )
    const beforeAngleOffsets = new Map(
      grouped.map((node) => [
        node.id,
        normalize(
          Math.atan2(node.y - rootBefore.y, node.x - rootBefore.x) -
            Math.atan2(tree.nodes['peer-00'].y - rootBefore.y, tree.nodes['peer-00'].x - rootBefore.x),
        ),
      ]),
    )
    const dragged = dragNode(tree, 'peer-00', -200, 0)
    const rootAfter = dragged.nodes.root
    for (const node of grouped) {
      const moved = dragged.nodes[node.id]
      expect(
        Math.hypot(moved.x - rootAfter.x, moved.y - rootAfter.y),
      ).toBeCloseTo(beforeRadii.get(node.id)!, 4)
      const offset = normalize(
        Math.atan2(moved.y - rootAfter.y, moved.x - rootAfter.x) -
          Math.atan2(
            dragged.nodes['peer-00'].y - rootAfter.y,
            dragged.nodes['peer-00'].x - rootAfter.x,
          ),
      )
      expect(angleDelta(beforeAngleOffsets.get(node.id)!, offset)).toBeCloseTo(0, 4)
    }
    const peer0Radius = Math.hypot(
      dragged.nodes['peer-00'].x - rootAfter.x,
      dragged.nodes['peer-00'].y - rootAfter.y,
    )
    const childARadius = Math.hypot(
      dragged.nodes['child-a'].x - rootAfter.x,
      dragged.nodes['child-a'].y - rootAfter.y,
    )
    const childBRadius = Math.hypot(
      dragged.nodes['child-b'].x - rootAfter.x,
      dragged.nodes['child-b'].y - rootAfter.y,
    )
    expect(peer0Radius).toBeLessThan(childARadius)
    expect(childARadius).toBeLessThan(childBRadius)
    const peerDirections = Object.values(dragged.nodes)
      .filter(
        (node) =>
          node.id !== 'root' && node.kind === 'entity' && node.branchId && node.parentId === 'root',
      )
      .map((node) => normalize(Math.atan2(node.y - rootAfter.y, node.x - rootAfter.x)))
      .sort((a, b) => a - b)
    for (let i = 1; i < peerDirections.length; i += 1) {
      expect(peerDirections[i] - peerDirections[i - 1]).toBeGreaterThan(0.15)
    }
  })

  it('keeps all five root spokes separated after a single corner drag without repeated calls (QC-004)', () => {
    const bounds = { minX: -450, minY: -350, maxX: 450, maxY: 350 }
    const initial = buildInitialLayout(starPreview(5))
    const dragged = dragNode(initial, 'root', 435, 335, { bounds })
    const root = dragged.nodes.root
    expect(root.x).toBeCloseTo(435, 5)
    expect(root.y).toBeCloseTo(335, 5)
    for (const node of Object.values(dragged.nodes)) {
      if (node.id === 'root') continue
      expect(node.x - node.radius).toBeGreaterThanOrEqual(bounds.minX - 1e-3)
      expect(node.x + node.radius).toBeLessThanOrEqual(bounds.maxX + 1e-3)
      expect(node.y - node.radius).toBeGreaterThanOrEqual(bounds.minY - 1e-3)
      expect(node.y + node.radius).toBeLessThanOrEqual(bounds.maxY + 1e-3)
    }
    const peers = Object.values(dragged.nodes).filter(
      (node) => node.id !== 'root' && node.kind === 'entity',
    )
    expect(peers).toHaveLength(5)
    const peerAngles = peers
      .map((node) => normalize(Math.atan2(node.y - root.y, node.x - root.x)))
      .sort((a, b) => a - b)
    expect(minCircularGap(peerAngles)).toBeGreaterThan(0.15)
    assertDistinctNodePositions(peers)
    const claims = Object.values(dragged.nodes).filter((node) => node.kind === 'claim')
    expect(claims).toHaveLength(5)
    assertDistinctNodePositions(claims)
    for (const peer of peers) {
      const branchClaims = claims.filter((claim) => claim.branchId === peer.branchId)
      for (const claim of branchClaims) {
        expect(Math.hypot(claim.x - root.x, claim.y - root.y)).toBeLessThan(
          Math.hypot(peer.x - root.x, peer.y - root.y),
        )
      }
    }
  })

  it('keeps all six root spokes separated after a single corner drag following + expansion (QC-004)', () => {
    const bounds = { minX: -450, minY: -350, maxX: 450, maxY: 350 }
    const initial = buildInitialLayout(starPreview(5))
    const rootExpansion: GraphPreviewResp = {
      root_entity_id: 'root',
      nodes: [
        { entity_id: 'root', label: 'Root', visible_spaces: ['/team/a'], total_degree: 6 },
        { entity_id: 'new-peer', label: 'New', visible_spaces: ['/team/a'], total_degree: 1 },
      ],
      edges: [
        {
          space_path: '/team/a',
          from_entity: 'root',
          to_entity: 'new-peer',
          predicate: 'rel_new',
          link_id: 'link-new',
          link_status: 'ACTIVE',
        },
      ],
      standalone_claims: [],
      observations: [],
    }
    const expanded = expandNode(initial, rootExpansion, 'root')
    const dragged = dragNode(expanded, 'root', 435, 335, { bounds })
    const root = dragged.nodes.root
    expect(root.x).toBeCloseTo(435, 5)
    expect(root.y).toBeCloseTo(335, 5)
    for (const node of Object.values(dragged.nodes)) {
      if (node.id === 'root') continue
      expect(node.x - node.radius).toBeGreaterThanOrEqual(bounds.minX - 1e-3)
      expect(node.x + node.radius).toBeLessThanOrEqual(bounds.maxX + 1e-3)
      expect(node.y - node.radius).toBeGreaterThanOrEqual(bounds.minY - 1e-3)
      expect(node.y + node.radius).toBeLessThanOrEqual(bounds.maxY + 1e-3)
    }
    const peers = Object.values(dragged.nodes).filter(
      (node) => node.id !== 'root' && node.kind === 'entity',
    )
    expect(peers).toHaveLength(6)
    const peerAngles = peers
      .map((node) => normalize(Math.atan2(node.y - root.y, node.x - root.x)))
      .sort((a, b) => a - b)
    expect(minCircularGap(peerAngles)).toBeGreaterThan(0.15)
    assertDistinctNodePositions(peers)
    const claims = Object.values(dragged.nodes).filter((node) => node.kind === 'claim')
    expect(claims).toHaveLength(6)
    assertDistinctNodePositions(claims)
    for (const peer of peers) {
      const branchClaims = claims.filter((claim) => claim.branchId === peer.branchId)
      for (const claim of branchClaims) {
        expect(Math.hypot(claim.x - root.x, claim.y - root.y)).toBeLessThan(
          Math.hypot(peer.x - root.x, peer.y - root.y),
        )
      }
    }
  })

  it('places every newly revealed peer and diamond at a distinct selectable center on folded hub expansion (QC-017)', () => {
    const foldedPreview = (peerCount: number, folded: boolean): GraphPreviewResp => {
      const nodes: GraphPreviewResp['nodes'] = [
        {
          entity_id: 'root',
          label: 'Hub',
          visible_spaces: ['/team/a'],
          total_degree: 100,
          folded_super_node: folded,
        },
      ]
      const edges: GraphPreviewResp['edges'] = []
      for (let i = 0; i < peerCount; i += 1) {
        const peer = `peer-${String(i).padStart(3, '0')}`
        nodes.push({ entity_id: peer, label: peer, visible_spaces: ['/team/a'], total_degree: 1 })
        edges.push({
          space_path: '/team/a',
          from_entity: 'root',
          to_entity: peer,
          predicate: `rel_${i}`,
          link_id: `link-${i}`,
          link_version: 1,
          link_status: 'ACTIVE',
          epistemic_status: 'SUPPORTED',
        })
      }
      return {
        root_entity_id: 'root',
        nodes,
        edges,
        standalone_claims: [],
        observations: [],
      }
    }
    const baseline = buildInitialLayout(foldedPreview(50, true))
    expect(Object.keys(baseline.nodes)).toHaveLength(101)
    const baselineCoords = new Map(
      Object.entries(baseline.nodes).map(([id, node]) => [id, { x: node.x, y: node.y }]),
    )
    const expanded = expandNode(baseline, foldedPreview(100, false), 'root')
    expect(Object.keys(expanded.nodes)).toHaveLength(201)
    for (const [id, coord] of baselineCoords) {
      expect(expanded.nodes[id].x - coord.x).toBe(0)
      expect(expanded.nodes[id].y - coord.y).toBe(0)
    }
    const newPeers = Object.values(expanded.nodes).filter(
      (node) => node.kind === 'entity' && node.id !== 'root' && !baselineCoords.has(node.id),
    )
    const newClaims = Object.values(expanded.nodes).filter(
      (node) => node.kind === 'claim' && !baselineCoords.has(node.id),
    )
    expect(newPeers).toHaveLength(50)
    expect(newClaims).toHaveLength(50)
    const newSelectable = [...newPeers, ...newClaims]
    assertDistinctNodePositions(newSelectable)
    const baselineNodes = Object.values(baseline.nodes)
    for (const node of newSelectable) {
      for (const baselineNode of baselineNodes) {
        expect(
          Math.hypot(node.x - baselineNode.x, node.y - baselineNode.y),
        ).toBeGreaterThan(1)
      }
    }
    const collapsed = collapseNode(expanded, 'root')
    expect(Object.keys(collapsed.nodes).sort()).toEqual(Object.keys(baseline.nodes).sort())
    for (const [id, coord] of baselineCoords) {
      expect(collapsed.nodes[id].x).toBe(coord.x)
      expect(collapsed.nodes[id].y).toBe(coord.y)
    }
    expect(collapsed.expanded.root).toBeUndefined()
  })
})
