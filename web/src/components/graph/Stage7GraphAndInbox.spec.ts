import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory } from 'vue-router'
import { createEryaRouter } from '../../router'
import GraphCanvas, { type GraphGlyphKind, type GraphNodeStage7Meta } from './GraphCanvas.vue'
import GraphLegendBar from './GraphLegendBar.vue'
import type { GraphApi, GraphPreviewResp } from './graphApi'
import { buildInitialLayout, dragNode, expandNode } from './layoutEngine'
import KnowledgeGraphView from '../../views/KnowledgeGraphView.vue'
import SpawnDriftReviewCard from '../inbox/SpawnDriftReviewCard.vue'
import ReviewInboxView from '../../views/ReviewInboxView.vue'
import SpaceObjectKindFilter from '../space/SpaceObjectKindFilter.vue'
import SpaceExplorerView from '../../views/SpaceExplorerView.vue'
import SpaceSettingsPanel from '../space/SpaceSettingsPanel.vue'
import { ApiError, EryaApiClient } from '../../api/client'
import { resetSessionState, sessionState } from '../../api/session'
import {
  HttpStage7Api,
  parseSpawnDriftDetails,
  type SemanticManifestSummary,
  type SpawnProposalDriftDetails,
  type SpawnProposalPreviewResp,
} from '../../api/stage7'
import { HttpSpaceApi, type SpaceExplorerApi } from '../../api/spaceApi'
import { HttpWikiApi, type CatalogResp, type InboxItem, type WikiApi } from '../../api/wiki'

const mounted: VueWrapper[] = []

function setSession(creds: { principalKind: string; identityId: string }): void {
  sessionState.principalKind = creds.principalKind
  sessionState.identityId = creds.identityId
  sessionState.authenticated = true
  sessionState.signOutUnconfirmed = false
  sessionState.suspended = false
  sessionState.generation += 1
}

function track<T extends VueWrapper>(wrapper: T): T {
  mounted.push(wrapper)
  return wrapper
}

function polygonVertexCount(pointsAttr: string | undefined): number {
  if (!pointsAttr) return 0
  return pointsAttr
    .trim()
    .split(/\s+/)
    .filter((pair) => pair.includes(',')).length
}

function buildFiveKindGraph() {
  const preview: GraphPreviewResp = {
    root_entity_id: 'entity:acme',
    nodes: [
      {
        entity_id: 'entity:acme',
        label: 'Acme Corp',
        visible_spaces: ['/sales'],
        visibility: 'PUBLIC',
        total_degree: 4,
      },
      {
        entity_id: 'event:visit-301',
        label: '带看 301',
        visible_spaces: ['/sales'],
        visibility: 'INTERNAL',
        total_degree: 2,
      },
      {
        entity_id: 'type:customer',
        label: '客户类型',
        visible_spaces: ['/sales'],
        visibility: 'PUBLIC',
        total_degree: 100,
      },
      {
        entity_id: 'pdef:lease',
        label: '签约流程',
        visible_spaces: ['/sales'],
        visibility: 'PUBLIC',
        total_degree: 2,
      },
      {
        entity_id: 'pinst:lease-01',
        label: '301签约实例',
        visible_spaces: ['/sales'],
        visibility: 'INTERNAL',
        total_degree: 2,
      },
    ],
    edges: [
      {
        space_path: '/sales',
        from_entity: 'entity:acme',
        to_entity: 'event:visit-301',
        predicate: 'attended',
        link_id: 'lnk-1',
        link_status: 'ACTIVE',
      },
      {
        space_path: '/sales',
        from_entity: 'entity:acme',
        to_entity: 'type:customer',
        predicate: 'instance_of',
        link_id: 'lnk-2',
        link_status: 'ACTIVE',
      },
      {
        space_path: '/sales',
        from_entity: 'event:visit-301',
        to_entity: 'pinst:lease-01',
        predicate: 'part_of',
        link_id: 'lnk-3',
        link_status: 'ACTIVE',
      },
      {
        space_path: '/sales',
        from_entity: 'pinst:lease-01',
        to_entity: 'pdef:lease',
        predicate: 'process_bind',
        link_id: 'lnk-4',
        link_status: 'ACTIVE',
      },
    ],
    standalone_claims: [],
    observations: [
      {
        obs_id: 'obs-1',
        space_path: '/sales',
        claim_id: 'edge:lnk-1',
        title: '带看记录表.pdf',
        media_category: 'DOCUMENT',
      },
    ],
  }

  const nodeMetaById: Record<string, GraphNodeStage7Meta> = {
    'entity:acme': { objectKind: 'entity', autoAcceptLinks: true },
    'event:visit-301': { objectKind: 'event' },
    'type:customer': { objectKind: 'type', propSummary: 'name, tier' },
    'pdef:lease': { objectKind: 'process_definition' },
    'pinst:lease-01': {
      objectKind: 'process_instance',
      processVersion: 2,
      stateLabel: '已带看',
      spawnBasisStatus: 'NEEDS_VERIFICATION',
    },
  }

  return { layout: buildInitialLayout(preview), nodeMetaById }
}

function sampleDriftDetails(
  overrides: Partial<SpawnProposalDriftDetails> = {},
): SpawnProposalDriftDetails {
  return {
    proposal_id: 'prop-spawn-1',
    before: {
      event_entity_id: 'event:visit-301',
      space_path: '/sales',
      policy_allowed: true,
      effects: [
        {
          process_def_id: 'pdef:lease',
          process_def_version: 1,
          rule_id: 'spawn_lease',
          trigger_event_id: 'event:visit-301',
          normalized_business_key: 'cust:wang|prop:301',
          effect_kind: 'CREATE_INSTANCE',
          target_instance_id: 'P1',
          init_state_id: 'scheduled',
        },
      ],
    },
    after: {
      event_entity_id: 'event:visit-301',
      space_path: '/sales',
      policy_allowed: true,
      effects: [
        {
          process_def_id: 'pdef:lease',
          process_def_version: 1,
          rule_id: 'spawn_lease',
          trigger_event_id: 'event:visit-301',
          normalized_business_key: 'cust:wang|prop:301',
          effect_kind: 'ADVANCE_EXISTING',
          target_instance_id: 'P2',
        },
      ],
    },
    drifts: [
      {
        process_def_id: 'pdef:lease',
        rule_id: 'spawn_lease',
        normalized_business_key: 'cust:wang|prop:301',
        reason: 'EFFECT_KIND_CHANGED',
      },
    ],
    fresh_preview_digest: 'sha256:fresh-p2-digest',
    ...overrides,
  }
}

function sampleCatalogWithFiveKinds(): CatalogResp {
  return {
    catalog: {
      spaces: {
        '/': {
          path: '/',
          package_visibility: 'PUBLIC',
          default_object_visibility: 'INTERNAL',
          user_grants: { 'user:admin': 7 },
        },
        '/sales': {
          path: '/sales',
          package_visibility: 'INTERNAL',
          default_object_visibility: 'INTERNAL',
          allow_auto_spawn: true,
          user_grants: { 'user:admin': 7 },
        },
      },
      entity_registry: {
        'entity:acme': {
          entity_id: 'entity:acme',
          name: 'Acme',
          object_kind: 'entity',
          owner_space_path: '/sales',
          visibility: 'PUBLIC',
          auto_accept_links: true,
        },
        'event:visit-301': {
          entity_id: 'event:visit-301',
          name: '301 带看',
          object_kind: 'event',
          owner_space_path: '/sales',
          visibility: 'INTERNAL',
        },
        'type:customer': {
          entity_id: 'type:customer',
          name: '客户',
          object_kind: 'type',
          owner_space_path: '/sales',
          visibility: 'PUBLIC',
        },
        'pdef:lease': {
          entity_id: 'pdef:lease',
          name: '签约流程定义',
          object_kind: 'process_definition',
          owner_space_path: '/sales',
          visibility: 'PUBLIC',
        },
        'pinst:lease-01': {
          entity_id: 'pinst:lease-01',
          name: '301 签约实例',
          object_kind: 'process_instance',
          owner_space_path: '/sales',
          visibility: 'INTERNAL',
        },
      },
      peer_links: {},
    },
    allowed_prefixes: ['/', '/sales'],
  }
}

afterEach(() => {
  for (const wrapper of mounted.splice(0)) wrapper.unmount()
  document.body.innerHTML = ''
  resetSessionState()
  setSession({
    principalKind: 'USER',
    identityId: 'user:admin',
  })
})

describe('Stage 7 Slice 084 — Graph v3.0, Inbox Drift & Space Kind', () => {
  it('graph_renders_all_five_object_kinds_with_straight_edges_and_svg_legend', async () => {
    const { layout, nodeMetaById } = buildFiveKindGraph()
    const hiddenKinds: GraphGlyphKind[] = []

    const legend = track(
      mount(GraphLegendBar, {
        props: { hiddenKinds },
      }),
    )

    // 7 compact SVG glyphs, every polygon strictly <= 6 edges.
    const legendButtons = legend.findAll('[data-legend-kind]')
    expect(legendButtons).toHaveLength(7)
    for (const poly of legend.findAll('polygon')) {
      const vertices = polygonVertexCount(poly.attributes('points'))
      expect(vertices).toBeGreaterThanOrEqual(3)
      expect(vertices).toBeLessThanOrEqual(6)
    }

    const canvas = track(
      mount(GraphCanvas, {
        props: { layout, nodeMetaById, hiddenKinds, width: 1000, height: 700 },
        attachTo: document.body,
      }),
    )

    // All 5 ObjectKind glyphs render with their dedicated shapes.
    expect(canvas.find('[data-testid="graph-shape-hexagon"]').exists()).toBe(true)
    expect(canvas.find('[data-testid="graph-shape-flag"]').exists()).toBe(true)
    expect(canvas.find('[data-testid="graph-shape-uml"]').exists()).toBe(true)
    expect(canvas.find('[data-testid="graph-shape-pdef"]').exists()).toBe(true)
    expect(canvas.find('[data-testid="graph-shape-pinst"]').exists()).toBe(true)

    // Entity auto_accept_links uses ⇄ badge (NOT ⚡).
    const autoAcceptBadge = canvas.get('[data-testid="graph-auto-accept-badge"]')
    expect(autoAcceptBadge.text().trim()).toBe('⇄')
    expect(canvas.get('[data-testid="graph-event-bolt"]').text().trim()).toBe('⚡')

    // Process instance shows underlined UML name, @v2 badge, and NEEDS_VERIFICATION top bar.
    expect(canvas.get('[data-testid="graph-pinst-name"]').attributes('text-decoration')).toBe(
      'underline',
    )
    expect(canvas.get('[data-testid="graph-pinst-version"]').text().trim()).toBe('@v2')
    expect(canvas.find('[data-testid="graph-pinst-needs-verification"]').exists()).toBe(true)

    // Every polygon in GraphCanvas is strictly <= 6 edges.
    for (const poly of canvas.findAll('polygon')) {
      const vertices = polygonVertexCount(poly.attributes('points'))
      expect(vertices).toBeGreaterThanOrEqual(3)
      expect(vertices).toBeLessThanOrEqual(6)
    }

    // All edges are straight <line> elements; zero curved <path> elements in edges group.
    const edgeLines = canvas.findAll('.graph-canvas__edges line[data-testid="graph-edge"]')
    expect(edgeLines.length).toBeGreaterThan(0)
    expect(canvas.findAll('.graph-canvas__edges path')).toHaveLength(0)

    // Legend toggle filters kind visibility in GraphCanvas.
    await legend.get('[data-testid="legend-toggle-event"]').trigger('click')
    const emittedHidden = legend.emitted('update:hiddenKinds')?.[0]?.[0] as GraphGlyphKind[]
    expect(emittedHidden).toContain('event')
    await canvas.setProps({ hiddenKinds: emittedHidden })
    expect(canvas.find('[data-testid="graph-node-event:visit-301"]').exists()).toBe(false)
    expect(canvas.find('[data-testid="graph-node-entity:acme"]').exists()).toBe(true)

    // Straight-line drag works seamlessly.
    const rootNode = canvas.get('[data-testid="graph-node-entity:acme"]')
    await rootNode.trigger('pointerdown', { button: 0, clientX: 500, clientY: 350 })
    window.dispatchEvent(new MouseEvent('pointermove', { clientX: 580, clientY: 390 }))
    window.dispatchEvent(new MouseEvent('pointerup', { clientX: 580, clientY: 390 }))
    const dragEvents = canvas.emitted('drag-node')
    expect(dragEvents && dragEvents.length).toBeGreaterThan(0)
    expect(canvas.emitted('drag-end')).toHaveLength(1)
  })

  it('type_node_never_expands_same_kind_instances_in_graph', () => {
    const { layout, nodeMetaById } = buildFiveKindGraph()
    const canvas = track(
      mount(GraphCanvas, {
        props: { layout, nodeMetaById },
      }),
    )

    // UML «type» node MUST NOT render an expand/collapse toggle button.
    expect(canvas.find('[data-testid="graph-node-type:customer"]').exists()).toBe(true)
    expect(canvas.find('[data-testid="graph-toggle-type:customer"]').exists()).toBe(false)

    // Non-type nodes preserve infinite +/− expand toggle.
    expect(canvas.find('[data-testid="graph-toggle-entity:acme"]').exists()).toBe(true)
    expect(canvas.find('[data-testid="graph-toggle-event:visit-301"]').exists()).toBe(true)
    expect(canvas.find('[data-testid="graph-toggle-pdef:lease"]').exists()).toBe(true)
    expect(canvas.find('[data-testid="graph-toggle-pinst:lease-01"]').exists()).toBe(true)
  })

  it('inbox_handles_409_spawn_proposal_drifted_with_repreview_gate', async () => {
    setSession({ principalKind: 'USER', identityId: 'user:admin' })
    const drift = sampleDriftDetails()
    const preview: SpawnProposalPreviewResp = {
      proposal_id: 'prop-spawn-1',
      spawn_summary: drift.before,
      preview_digest: 'sha256:old-p1-digest',
    }
    const reviewSpy = vi
      .fn()
      .mockRejectedValueOnce(
        new ApiError(409, 'SPAWN_PROPOSAL_DRIFTED', 'spawn proposal drifted', drift),
      )
      .mockResolvedValueOnce({
        proposal: {
          proposal_id: 'prop-spawn-1',
          entity_id: 'event:visit-301',
          base_version: 1,
          proposed_markdown: '# 301 带看',
          retract_links: [],
          pending_ledger_adds: [],
          summary: '新增带看事件',
          status: 'APPROVED',
          created_at: '2026-12-26T10:00:00Z',
        },
      })
    const repreviewSpy = vi.fn().mockResolvedValue({
      proposal_id: 'prop-spawn-1',
      spawn_summary: drift.after,
      live_summary: drift.after,
      preview_digest: drift.fresh_preview_digest,
      drifted: false,
    })

    const api = {
      getCatalog: vi.fn().mockResolvedValue(sampleCatalogWithFiveKinds()),
      getInbox: vi.fn().mockResolvedValue({ items: [] }),
      reviewWikiProposal: reviewSpy,
      repreviewProposal: repreviewSpy,
    } as unknown as WikiApi

    const wrapper = track(
      mount(ReviewInboxView, {
        props: {
          api,
          spawnProposalId: 'prop-spawn-1',
          spawnPreview: preview,
        },
      }),
    )
    await flushPromises()

    // Initial preview shows CREATE_INSTANCE P1 and enabled direct approve button.
    expect(wrapper.get('[data-testid="spawn-effect-preview"]').text()).toContain('新建过程实例')
    expect(wrapper.get('[data-testid="spawn-effect-preview"]').text()).toContain('P1')
    expect(
      (wrapper.get('[data-testid="spawn-direct-approve-btn"]').element as HTMLButtonElement)
        .disabled,
    ).toBe(false)

    // Attempt direct approval -> backend returns 409 SPAWN_PROPOSAL_DRIFTED.
    await wrapper.get('[data-testid="spawn-direct-approve-btn"]').trigger('click')
    await flushPromises()

    // Dual-column drift comparison appears; direct approve is DISABLED.
    expect(wrapper.find('[data-testid="spawn-drift-comparison"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="spawn-drift-before"]').text()).toContain('新建过程实例')
    expect(wrapper.get('[data-testid="spawn-drift-before"]').text()).toContain('P1')
    expect(wrapper.get('[data-testid="spawn-drift-after"]').text()).toContain('推进已有实例')
    expect(wrapper.get('[data-testid="spawn-drift-after"]').text()).toContain('P2')
    expect(
      (wrapper.get('[data-testid="spawn-direct-approve-btn"]').element as HTMLButtonElement)
        .disabled,
    ).toBe(true)
    expect(
      (
        wrapper.get('[data-testid="spawn-confirm-drifted-approve-btn"]')
          .element as HTMLButtonElement
      ).disabled,
    ).toBe(true)

    // Re-preview & confirm enables drifted approval button and submits fresh digest + after summary.
    await wrapper.get('[data-testid="spawn-repreview-confirm-btn"]').trigger('click')
    await flushPromises()
    expect(repreviewSpy).toHaveBeenCalledWith('prop-spawn-1')
    expect(
      (
        wrapper.get('[data-testid="spawn-confirm-drifted-approve-btn"]')
          .element as HTMLButtonElement
      ).disabled,
    ).toBe(false)

    await wrapper.get('[data-testid="spawn-confirm-drifted-approve-btn"]').trigger('click')
    await flushPromises()

    expect(reviewSpy).toHaveBeenCalledTimes(2)
    expect(reviewSpy).toHaveBeenLastCalledWith(
      'prop-spawn-1',
      expect.objectContaining({
        approve: true,
        preview_digest: 'sha256:fresh-p2-digest',
        confirmed_spawn_summary: drift.after,
      }),
    )
    expect(wrapper.get('[data-testid="inbox-decision-notice"]').text()).toContain('已按最新建单效果完成审批')
  })

  it('inbox_renders_semantic_manifest_upgrade_summary_ce22', () => {
    const manifestSummary: SemanticManifestSummary = {
      process_def_id: 'pdef:lease',
      from_version: 1,
      to_version: 2,
      manifest_digest: 'sha256:manifest-v2',
      affected_instance_count: 14,
      summary: '升级带看守卫规则并新增经纪人角色约束',
      changed_guards: [{ id: 'guard_visit_confirmed', old_version: 1, new_version: 2 }],
      changed_roles: [{ name: 'broker', old_type_id: 'type:person', new_type_id: 'type:agent' }],
      changed_transitions: [{ id: 't_visit', change: 'MODIFIED' }],
    }

    const card = track(
      mount(SpawnDriftReviewCard, {
        props: { manifestSummary },
      }),
    )

    expect(card.get('[data-testid="manifest-version-badge"]').text()).toContain('v1 → v2')
    expect(card.get('[data-testid="manifest-affected-count"]').text().trim()).toBe('14')
    expect(card.get('[data-testid="manifest-changed-guards"]').text()).toContain(
      'guard_visit_confirmed',
    )
    expect(card.get('[data-testid="manifest-changed-roles"]').text()).toContain('broker')
    expect(card.get('[data-testid="manifest-changed-transitions"]').text()).toContain('t_visit')
  })

  it('space_kind_filter_and_auto_spawn_policy_toggle_work', async () => {
    setSession({ principalKind: 'USER', identityId: 'user:admin' })
    const getPolicySpy = vi
      .fn()
      .mockResolvedValue({ space_path: '/sales', allow_auto_spawn: true })
    const setPolicySpy = vi
      .fn()
      .mockResolvedValue({ space_path: '/sales', allow_auto_spawn: false })

    const spaceApi = {
      getCatalog: vi.fn().mockResolvedValue(sampleCatalogWithFiveKinds()),
      querySpace: vi.fn().mockResolvedValue({ claims: [], has_more: false }),
      listArchiveBin: vi.fn().mockResolvedValue({ items: [] }),
      moveEntity: vi.fn(),
      archiveSpace: vi.fn(),
      archiveEntities: vi.fn(),
      restoreArchived: vi.fn(),
      setSpaceVisibility: vi.fn(),
      setSpaceImports: vi.fn(),
      setAgentMode: vi.fn(),
      setVaultFence: vi.fn(),
      setGrant: vi.fn(),
      setAgentCeiling: vi.fn(),
      getSpaceSpawnPolicy: getPolicySpy,
      setSpaceSpawnPolicy: setPolicySpy,
    } as unknown as SpaceExplorerApi

    const wrapper = track(
      mount(SpaceExplorerView, {
        props: {
          api: spaceApi,
          initialSpacePath: '/sales',
        },
      }),
    )
    await flushPromises()

    // Filter pills show all 5 ObjectKind counts + total.
    expect(wrapper.findComponent(SpaceObjectKindFilter).exists()).toBe(true)
    expect(wrapper.get('[data-testid="space-kind-count-all"]').text().trim()).toBe('5')
    expect(wrapper.get('[data-testid="space-kind-count-event"]').text().trim()).toBe('1')
    expect(wrapper.findAll('[data-testid^="entity-row-"]')).toHaveLength(5)

    // Filter to events only -> 1 row.
    await wrapper.get('[data-testid="space-kind-pill-event"]').trigger('click')
    expect(wrapper.findAll('[data-testid^="entity-row-"]')).toHaveLength(1)
    expect(wrapper.find('[data-testid="entity-row-event:visit-301"]').exists()).toBe(true)

    // Filter to process_definition -> 1 row.
    await wrapper.get('[data-testid="space-kind-pill-process_definition"]').trigger('click')
    expect(wrapper.findAll('[data-testid^="entity-row-"]')).toHaveLength(1)
    expect(wrapper.find('[data-testid="entity-row-pdef:lease"]').exists()).toBe(true)

    // Reset to all -> 5 rows.
    await wrapper.get('[data-testid="space-kind-pill-all"]').trigger('click')
    expect(wrapper.findAll('[data-testid^="entity-row-"]')).toHaveLength(5)

    // Switch to settings tab and toggle space-level allow_auto_spawn.
    await wrapper.get('[data-testid="tab-settings"]').trigger('click')
    await flushPromises()
    expect(getPolicySpy).toHaveBeenCalledWith('/sales', undefined)

    const checkbox = wrapper.get('[data-testid="settings-allow-auto-spawn"]')
    expect((checkbox.element as HTMLInputElement).checked).toBe(true)
    await checkbox.setValue(false)
    await wrapper.get('[data-testid="settings-save-auto-spawn"]').trigger('click')
    await flushPromises()

    expect(setPolicySpy).toHaveBeenCalledWith({
      space_path: '/sales',
      allow_auto_spawn: false,
    })
    expect(wrapper.get('[data-testid="settings-alert"]').text()).toContain('已关闭本目录事件自动建单')
  })

  it('space_auto_spawn_policy_blocks_agent_and_non_admin', () => {
    const panel = track(
      mount(SpaceSettingsPanel, {
        props: {
          spacePath: '/sales',
          catalog: sampleCatalogWithFiveKinds(),
          canGovern: true,
          currentPrincipalKind: 'AGENT',
        },
      }),
    )

    expect(
      (panel.get('[data-testid="settings-allow-auto-spawn"]').element as HTMLInputElement).disabled,
    ).toBe(true)
    expect(
      (panel.get('[data-testid="settings-save-auto-spawn"]').element as HTMLButtonElement).disabled,
    ).toBe(true)
  })
})

/**
 * 5-Probe Adversarial Matrix (Stage 7 Slice 084):
 * - Probe 1 (Sibling Entrypoints & State Interleaving): graph_expand_freeze_and_drag_interleaving_zero_curves
 * - Probe 2 (Shared Container & Key-Space Collision): keyspace_collision_across_kinds_and_unknown_kind_fallback
 * - Probe 3 (Independent Oracles & Lifecycle Survival): wire_boundary_http_spy_and_double_drift_resets_reconfirm
 * - Probe 4 (Fault-Rollback Purity & Context Switch): stale_inflight_spawn_policy_and_session_switch_isolation
 * - Probe 5 (Zero-Bypass External Seam & Boundary-Hostile Inputs): hostile_409_payloads_and_utf8_space_paths
 */
describe('Stage7GraphAndInbox_Adversarial', () => {
  it('Probe 1: graph_expand_freeze_and_drag_interleaving_zero_curves', async () => {
    const { layout, nodeMetaById } = buildFiveKindGraph()
    const frozenBefore = Object.fromEntries(
      Object.values(layout.nodes).map((n) => [n.id, { x: n.x, y: n.y }]),
    )

    // Expand entity:acme with a new neighbor -> existing nodes stay 0.00px frozen.
    const expanded = expandNode(
      layout,
      {
        root_entity_id: 'entity:acme',
        nodes: [
          { entity_id: 'entity:acme', label: 'Acme Corp', visible_spaces: ['/sales'] },
          { entity_id: 'entity:partner', label: 'Partner Co', visible_spaces: ['/sales'] },
        ],
        edges: [
          {
            space_path: '/sales',
            from_entity: 'entity:acme',
            to_entity: 'entity:partner',
            predicate: 'partner_of',
            link_id: 'lnk-new',
            link_status: 'ACTIVE',
          },
        ],
        standalone_claims: [],
        observations: [],
      },
      'entity:acme',
    )

    for (const [id, coords] of Object.entries(frozenBefore)) {
      expect(expanded.nodes[id].x).toBe(coords.x)
      expect(expanded.nodes[id].y).toBe(coords.y)
    }

    // Interleave dragNode + legend hiding -> zero curved edges, valid layout.
    const dragged = dragNode(expanded, 'entity:partner', 320, -180)
    const canvas = track(
      mount(GraphCanvas, {
        props: {
          layout: dragged,
          nodeMetaById,
          hiddenKinds: ['type'],
        },
      }),
    )
    expect(canvas.find('[data-testid="graph-node-type:customer"]').exists()).toBe(false)
    expect(canvas.find('[data-testid="graph-node-entity:partner"]').exists()).toBe(true)
    expect(canvas.findAll('.graph-canvas__edges path')).toHaveLength(0)
  })

  it('Probe 2: keyspace_collision_across_kinds_and_unknown_kind_fallback', async () => {
    const { layout, nodeMetaById } = buildFiveKindGraph()
    // Ensure entity auto_accept_links uses ⇄ and never collides with event ⚡ glyph.
    const canvas = track(
      mount(GraphCanvas, {
        props: { layout, nodeMetaById },
      }),
    )
    const entityNode = canvas.get('[data-testid="graph-node-entity:acme"]')
    expect(entityNode.text()).toContain('⇄')
    expect(entityNode.text()).not.toContain('⚡')

    // Unknown object_kind in SpaceExplorerView falls back to entity bucket without dropping rows.
    const cat = sampleCatalogWithFiveKinds()
    cat.catalog!.entity_registry!['entity:legacy'] = {
      entity_id: 'entity:legacy',
      name: 'Legacy Entry',
      object_kind: 'custom_unknown_kind',
      owner_space_path: '/sales',
      visibility: 'INTERNAL',
    }
    const spaceApi = {
      getCatalog: vi.fn().mockResolvedValue(cat),
      querySpace: vi.fn().mockResolvedValue({ claims: [], has_more: false }),
      listArchiveBin: vi.fn().mockResolvedValue({ items: [] }),
    } as unknown as SpaceExplorerApi
    const explorer = track(
      mount(SpaceExplorerView, {
        props: { api: spaceApi, initialSpacePath: '/sales' },
      }),
    )
    await flushPromises()
    expect(explorer.get('[data-testid="space-kind-count-all"]').text().trim()).toBe('6')
    expect(explorer.get('[data-testid="space-kind-count-entity"]').text().trim()).toBe('2')
  })

  it('Probe 3: wire_boundary_http_spy_and_double_drift_resets_reconfirm', async () => {
    // Independent fetch spy across real HttpStage7Api, HttpWikiApi, and HttpSpaceApi wire boundaries.
    const calls: Array<{ url: string; method: string; body?: string }> = []
    const fetchSpy = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      const body = typeof init?.body === 'string' ? init.body : undefined
      calls.push({ url, method, body })
      if (url.includes('/api/v1/spaces/spawn-policy')) {
        return new Response(JSON.stringify({ space_path: '/sales', allow_auto_spawn: false }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      return new Response(
        JSON.stringify({
          proposal_id: 'prop-1',
          spawn_summary: sampleDriftDetails().after,
          preview_digest: 'sha256:wire-digest',
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    })

    const client = new EryaApiClient({ fetchImpl: fetchSpy as unknown as typeof fetch })
    const stage7Api = new HttpStage7Api(client)
    const spaceApi = new HttpSpaceApi(client)
    const wikiApi = new HttpWikiApi(client)

    const pol = await stage7Api.getSpaceSpawnPolicy('/sales')
    expect(pol.allow_auto_spawn).toBe(false)
    await spaceApi.setSpaceSpawnPolicy({ space_path: '/sales', allow_auto_spawn: false })
    await wikiApi.repreviewProposal('prop-1')

    expect(calls[0]).toMatchObject({
      method: 'GET',
      url: '/api/v1/spaces/spawn-policy?space_path=%2Fsales',
    })
    expect(calls[1]).toMatchObject({
      method: 'PUT',
      url: '/api/v1/spaces/spawn-policy',
      body: JSON.stringify({ space_path: '/sales', allow_auto_spawn: false }),
    })
    expect(calls[2]).toMatchObject({
      method: 'POST',
      url: '/api/v1/wiki/proposals/prop-1/repreview',
    })

    // Killable guard check: a second drift with a new fresh_preview_digest MUST reset reconfirmation.
    const drift1 = sampleDriftDetails({ fresh_preview_digest: 'sha256:digest-1' })
    const card = track(
      mount(SpawnDriftReviewCard, {
        props: { drift: drift1 },
      }),
    )
    await card.get('[data-testid="spawn-repreview-confirm-btn"]').trigger('click')
    expect(
      (
        card.get('[data-testid="spawn-confirm-drifted-approve-btn"]')
          .element as HTMLButtonElement
      ).disabled,
    ).toBe(false)

    // Second drift arrives before user clicks confirm -> must re-lock confirm button!
    await card.setProps({
      drift: sampleDriftDetails({ fresh_preview_digest: 'sha256:digest-2' }),
    })
    expect(
      (
        card.get('[data-testid="spawn-confirm-drifted-approve-btn"]')
          .element as HTMLButtonElement
      ).disabled,
    ).toBe(true)
  })

  it('Probe 4: stale_inflight_spawn_policy_and_session_switch_isolation', async () => {
    // 4a. In-flight getSpaceSpawnPolicy from /space-a resolves late after switching to /space-b.
    let resolveA!: (value: { space_path: string; allow_auto_spawn: boolean }) => void
    const getPolicy = vi.fn((spacePath: string) => {
      if (spacePath === '/space-a') {
        return new Promise<{ space_path: string; allow_auto_spawn: boolean }>((resolve) => {
          resolveA = resolve
        })
      }
      return Promise.resolve({ space_path: '/space-b', allow_auto_spawn: true })
    })
    const setPolicy = vi.fn().mockRejectedValue(new ApiError(500, 'INTERNAL', 'write failed'))

    const api = {
      getCatalog: vi.fn().mockResolvedValue(sampleCatalogWithFiveKinds()),
      getSpaceSpawnPolicy: getPolicy,
      setSpaceSpawnPolicy: setPolicy,
    } as unknown as WikiApi

    const panel = track(
      mount(SpaceSettingsPanel, {
        props: {
          api,
          spacePath: '/space-a',
          catalog: sampleCatalogWithFiveKinds(),
          canGovern: true,
        },
      }),
    )

    // Switch immediately to /space-b before /space-a resolves.
    await panel.setProps({ spacePath: '/space-b' })
    await flushPromises()
    expect(
      (panel.get('[data-testid="settings-allow-auto-spawn"]').element as HTMLInputElement).checked,
    ).toBe(true)

    // Late resolution from /space-a with allow_auto_spawn=false MUST NOT clobber /space-b.
    resolveA({ space_path: '/space-a', allow_auto_spawn: false })
    await flushPromises()
    expect(
      (panel.get('[data-testid="settings-allow-auto-spawn"]').element as HTMLInputElement).checked,
    ).toBe(true)

    // Failed write shows error and emits no 'saved' event.
    await panel.get('[data-testid="settings-save-auto-spawn"]').trigger('click')
    await flushPromises()
    expect(panel.emitted('saved')).toBeUndefined()
    expect(panel.get('[data-testid="settings-alert"]').text()).toContain('write failed')

    // 4b. Principal switch in ReviewInboxView clears active 409 drift card.
    const drift = sampleDriftDetails()
    const inboxApi = {
      getCatalog: vi.fn().mockResolvedValue(sampleCatalogWithFiveKinds()),
      getInbox: vi.fn().mockResolvedValue({ items: [] }),
      reviewWikiProposal: vi
        .fn()
        .mockRejectedValueOnce(
          new ApiError(409, 'SPAWN_PROPOSAL_DRIFTED', 'drifted', drift),
        ),
    } as unknown as WikiApi
    const inbox = track(
      mount(ReviewInboxView, {
        props: {
          api: inboxApi,
          spawnProposalId: 'prop-spawn-1',
          spawnPreview: {
            proposal_id: 'prop-spawn-1',
            spawn_summary: drift.before,
            preview_digest: 'sha256:old',
          },
        },
      }),
    )
    await flushPromises()
    await inbox.get('[data-testid="spawn-direct-approve-btn"]').trigger('click')
    await flushPromises()
    expect(inbox.find('[data-testid="spawn-drift-comparison"]').exists()).toBe(true)

    // Switch session to another user -> drift state MUST clear immediately.
    setSession({ principalKind: 'USER', identityId: 'user:other' })
    expect(sessionState.identityId).toBe('user:other')
    await flushPromises()
    expect(inbox.find('[data-testid="spawn-drift-comparison"]').exists()).toBe(false)
  })

  it('Probe 5: hostile_409_payloads_and_utf8_space_paths', async () => {
    // Malformed 409 details fail closed to null without throwing.
    expect(parseSpawnDriftDetails(null)).toBeNull()
    expect(parseSpawnDriftDetails('corrupted')).toBeNull()
    expect(parseSpawnDriftDetails({ proposal_id: 'p1', before: {} })).toBeNull()

    // Non-ASCII UTF-8 space path round-trips cleanly through HttpStage7Api URL encoding.
    let seenUrl = ''
    const fetchSpy = vi.fn(async (input: RequestInfo | URL) => {
      seenUrl = String(input)
      return new Response(
        JSON.stringify({ space_path: '/华东/签约', allow_auto_spawn: true }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    })
    const stage7Api = new HttpStage7Api(
      new EryaApiClient({ fetchImpl: fetchSpy as unknown as typeof fetch }),
    )
    const resp = await stage7Api.getSpaceSpawnPolicy('/华东/签约')
    expect(resp.allow_auto_spawn).toBe(true)
    expect(seenUrl).toBe('/api/v1/spaces/spawn-policy?space_path=%2F%E5%8D%8E%E4%B8%9C%2F%E7%AD%BE%E7%BA%A6')
  })
})

describe('Stage 7 Slice 084 — QC Blocker Regression Suite (QC-001..QC-010)', () => {
  it('QC-001: production KnowledgeGraphView renders all 5 kinds, ⇄ badge, v2 NEEDS_VERIFICATION pinst, no type expansion, and no opaque metadata lookup', async () => {
    setSession({ principalKind: 'USER', identityId: 'user:admin' })
    const router = createEryaRouter(createMemoryHistory())
    await router.push('/graph/' + encodeURIComponent('entity:acme'))
    await router.isReady()

    const catalog = sampleCatalogWithFiveKinds()
    catalog.catalog!.entity_registry!['pinst:lease-01'] = {
      ...catalog.catalog!.entity_registry!['pinst:lease-01'],
      process_def_version: 2,
      current_state: '已带看',
      spawn_basis_status: 'NEEDS_VERIFICATION',
    }
    // Decoy entry for an opaque node that must NEVER be read.
    catalog.catalog!.entity_registry!['opaque:secret'] = {
      entity_id: 'opaque:secret',
      object_kind: 'event',
      owner_space_path: '/secret',
      visibility: 'PRIVATE',
    }

    const getWikiSpy = vi.fn().mockRejectedValue(new ApiError(404, 'NOT_FOUND', 'missing'))
    const previewSpy = vi.fn().mockResolvedValue({
      root_entity_id: 'entity:acme',
      nodes: [
        { entity_id: 'entity:acme', label: 'Acme', visible_spaces: ['/sales'], visibility: 'PUBLIC', total_degree: 5 },
        { entity_id: 'event:visit-301', label: '301 带看', visible_spaces: ['/sales'], visibility: 'INTERNAL', total_degree: 2 },
        { entity_id: 'type:customer', label: '客户', visible_spaces: ['/sales'], visibility: 'PUBLIC', total_degree: 50 },
        { entity_id: 'pdef:lease', label: '签约流程', visible_spaces: ['/sales'], visibility: 'PUBLIC', total_degree: 2 },
        { entity_id: 'pinst:lease-01', label: '301 签约实例', visible_spaces: ['/sales'], visibility: 'INTERNAL', total_degree: 2 },
        { entity_id: 'opaque:secret', opaque: true, visible_spaces: [], total_degree: 1 },
      ],
      edges: [
        { space_path: '/sales', from_entity: 'entity:acme', to_entity: 'event:visit-301', predicate: 'attended', link_status: 'ACTIVE' },
        { space_path: '/sales', from_entity: 'entity:acme', to_entity: 'type:customer', predicate: 'is_a', link_status: 'ACTIVE' },
        { space_path: '/sales', from_entity: 'event:visit-301', to_entity: 'pinst:lease-01', predicate: 'part_of', link_status: 'ACTIVE' },
        { space_path: '/sales', from_entity: 'pinst:lease-01', to_entity: 'pdef:lease', predicate: 'process_bind', link_status: 'ACTIVE' },
        { space_path: '/sales', from_entity: 'entity:acme', to_entity: 'opaque:secret', predicate: 'related', link_status: 'ACTIVE' },
      ],
      visible_footprints: [{ space_path: '/sales' }],
      restricted_refs: 1,
    })

    const api = {
      getCatalog: vi.fn().mockResolvedValue(catalog),
      preview: previewSpy,
      getWiki: getWikiSpy,
      evalScope: vi.fn().mockResolvedValue({ status: 'COMPLETE', publishable: true, manifest: {}, usage: {} }),
    } as unknown as GraphApi

    const w = track(
      mount(KnowledgeGraphView, {
        props: { api },
        global: { plugins: [router] },
      }),
    )
    await flushPromises()

    expect(w.get('[data-testid="graph-node-entity:acme"]').attributes('data-object-kind')).toBe('entity')
    expect(w.get('[data-testid="graph-node-event:visit-301"]').attributes('data-object-kind')).toBe('event')
    expect(w.get('[data-testid="graph-node-type:customer"]').attributes('data-object-kind')).toBe('type')
    expect(w.get('[data-testid="graph-node-pdef:lease"]').attributes('data-object-kind')).toBe('process_definition')
    expect(w.get('[data-testid="graph-node-pinst:lease-01"]').attributes('data-object-kind')).toBe('process_instance')

    expect(w.find('[data-testid="graph-shape-hexagon"]').exists()).toBe(true)
    expect(w.find('[data-testid="graph-shape-flag"]').exists()).toBe(true)
    expect(w.find('[data-testid="graph-shape-uml"]').exists()).toBe(true)
    expect(w.find('[data-testid="graph-shape-pdef"]').exists()).toBe(true)
    expect(w.find('[data-testid="graph-shape-pinst"]').exists()).toBe(true)

    expect(w.get('[data-testid="graph-auto-accept-badge"]').text().trim()).toBe('⇄')
    expect(w.get('[data-testid="graph-pinst-version"]').text().trim()).toBe('@v2')
    expect(w.get('[data-testid="graph-pinst-state"]').text().trim()).toBe('已带看')
    expect(w.find('[data-testid="graph-pinst-needs-verification"]').exists()).toBe(true)

    // Type node has no reverse expand toggle.
    expect(w.find('[data-testid="graph-toggle-type:customer"]').exists()).toBe(false)

    // Opaque node does not leak catalog kind or trigger metadata lookup.
    const opaqueNode = w.get('[data-testid="graph-node-opaque:secret"]')
    expect(opaqueNode.attributes('data-node-kind')).toBe('opaque')
    expect(opaqueNode.attributes('data-object-kind')).toBeUndefined()
    await opaqueNode.trigger('click')
    await flushPromises()
    expect(getWikiSpy.mock.calls.some((call) => call[0] === 'opaque:secret')).toBe(false)
  })

  it('QC-002: production legend toggles event visibility, preserves state across close/reopen, and restores exact coordinates', async () => {
    setSession({ principalKind: 'USER', identityId: 'user:admin' })
    const router = createEryaRouter(createMemoryHistory())
    await router.push('/graph/' + encodeURIComponent('entity:acme'))
    await router.isReady()

    const api = {
      getCatalog: vi.fn().mockResolvedValue(sampleCatalogWithFiveKinds()),
      preview: vi.fn().mockResolvedValue({
        root_entity_id: 'entity:acme',
        nodes: [
          { entity_id: 'entity:acme', label: 'Acme', visible_spaces: ['/sales'], total_degree: 1 },
          { entity_id: 'event:visit-301', label: '301 带看', visible_spaces: ['/sales'], total_degree: 1 },
        ],
        edges: [
          { space_path: '/sales', from_entity: 'entity:acme', to_entity: 'event:visit-301', predicate: 'attended', link_id: 'lnk-ev', link_status: 'ACTIVE' },
        ],
        visible_footprints: [{ space_path: '/sales' }],
      }),
    } as unknown as GraphApi

    const w = track(
      mount(KnowledgeGraphView, {
        props: { api },
        global: { plugins: [router] },
      }),
    )
    await flushPromises()

    const origEventTransform = w.get('[data-testid="graph-node-event:visit-301"]').attributes('transform')
    const origEntityTransform = w.get('[data-testid="graph-node-entity:acme"]').attributes('transform')
    const initialEdgeCount = w.findAll('[data-testid="graph-edge"]').length
    expect(initialEdgeCount).toBeGreaterThan(0)

    // Click event chip -> hides event and its incident edge.
    const eventChip = w.get('[data-testid="legend-toggle-event"]')
    expect(eventChip.attributes('aria-pressed')).toBe('true')
    await eventChip.trigger('click')
    expect(eventChip.attributes('aria-pressed')).toBe('false')
    expect(w.find('[data-testid="graph-node-event:visit-301"]').exists()).toBe(false)
    expect(w.findAll('[data-testid="graph-edge"]').length).toBeLessThan(initialEdgeCount)

    // Close and reopen legend -> filter state persists.
    await w.get('[data-testid="legend-close"]').trigger('click')
    expect(w.find('[data-testid="graph-legend"]').exists()).toBe(false)
    await w.get('[data-testid="legend-toggle"]').trigger('click')
    expect(w.get('[data-testid="legend-toggle-event"]').attributes('aria-pressed')).toBe('false')
    expect(w.find('[data-testid="graph-node-event:visit-301"]').exists()).toBe(false)

    // Restore event kind -> reappears at exact original coordinates.
    await w.get('[data-testid="legend-toggle-event"]').trigger('click')
    expect(w.get('[data-testid="legend-toggle-event"]').attributes('aria-pressed')).toBe('true')
    expect(w.get('[data-testid="graph-node-event:visit-301"]').attributes('transform')).toBe(origEventTransform)
    expect(w.get('[data-testid="graph-node-entity:acme"]').attributes('transform')).toBe(origEntityTransform)
    expect(w.findAll('[data-testid="graph-edge"]').length).toBe(initialEdgeCount)
  })

  it('QC-004: normal routed inbox fetches GET spawn-preview and follows selection across two event proposals', async () => {
    setSession({ principalKind: 'USER', identityId: 'user:admin' })
    const prop1: InboxItem = {
      kind: 'WIKI_PROPOSAL',
      proposal_id: 'prop-e1',
      entity_id: 'event:e1',
      space_path: '/sales',
      summary: '第一次带看',
      author_principal: { kind: 'USER', identity_id: 'user:editor' },
    }
    const prop2: InboxItem = {
      kind: 'WIKI_PROPOSAL',
      proposal_id: 'prop-e2',
      entity_id: 'event:e2',
      space_path: '/sales',
      summary: '第二次带看',
      author_principal: { kind: 'USER', identity_id: 'user:editor' },
    }
    const previewSpy = vi.fn(async (proposalId: string) =>
      proposalId === 'prop-e1'
        ? {
            proposal_id: 'prop-e1',
            preview_digest: 'd1',
            spawn_summary: {
              event_entity_id: 'event:e1',
              space_path: '/sales',
              policy_allowed: true,
              effects: [
                {
                  process_def_id: 'pdef:lease',
                  process_def_version: 2,
                  rule_id: 'r1',
                  trigger_event_id: 'event:e1',
                  normalized_business_key: '301',
                  effect_kind: 'CREATE_INSTANCE',
                  target_instance_id: 'P1',
                },
              ],
            },
          }
        : {
            proposal_id: 'prop-e2',
            preview_digest: 'd2',
            spawn_summary: {
              event_entity_id: 'event:e2',
              space_path: '/sales',
              policy_allowed: true,
              effects: [
                {
                  process_def_id: 'pdef:lease',
                  process_def_version: 3,
                  rule_id: 'r2',
                  trigger_event_id: 'event:e2',
                  normalized_business_key: '402',
                  effect_kind: 'ADVANCE_EXISTING',
                  target_instance_id: 'P2',
                },
              ],
            },
          },
    )

    const api = {
      getCatalog: vi.fn().mockResolvedValue({
        catalog: {
          spaces: { '/sales': { path: '/sales' } },
          entity_registry: {
            'event:e1': { entity_id: 'event:e1', object_kind: 'event', owner_space_path: '/sales' },
            'event:e2': { entity_id: 'event:e2', object_kind: 'event', owner_space_path: '/sales' },
          },
        },
      }),
      getInbox: vi.fn().mockResolvedValue({ items: [prop1, prop2] }),
      getProposalSpawnPreview: previewSpy,
    } as unknown as WikiApi

    const w = track(mount(ReviewInboxView, { props: { api } }))
    await flushPromises()

    expect(previewSpy).toHaveBeenCalledWith('prop-e1')
    const p1Text = w.get('[data-testid="spawn-effect-preview"]').text()
    expect(p1Text).toContain('P1')
    expect(p1Text).toContain('@v2')
    expect(p1Text).toContain('301')

    // Select second event proposal -> fetches prop-e2 and updates preview.
    await w.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    expect(previewSpy).toHaveBeenCalledWith('prop-e2')
    const p2Text = w.get('[data-testid="spawn-effect-preview"]').text()
    expect(p2Text).toContain('P2')
    expect(p2Text).toContain('@v3')
    expect(p2Text).toContain('402')
  })

  it('QC-005: ordinary queue Approve stays locked for drifted proposal A after card dismiss, while Reject A and Approve B still work', async () => {
    setSession({ principalKind: 'USER', identityId: 'user:admin' })
    const propA: InboxItem = {
      kind: 'WIKI_PROPOSAL',
      proposal_id: 'prop-A',
      entity_id: 'event:e1',
      space_path: '/sales',
      summary: '提案 A',
      author_principal: { kind: 'USER', identity_id: 'user:editor' },
    }
    const propB: InboxItem = {
      kind: 'WIKI_PROPOSAL',
      proposal_id: 'prop-B',
      entity_id: 'event:e2',
      space_path: '/sales',
      summary: '提案 B',
      author_principal: { kind: 'USER', identity_id: 'user:editor' },
    }
    let items = [propA, propB]
    const driftA = sampleDriftDetails({ proposal_id: 'prop-A' })
    const reviewSpy = vi.fn(async (proposalId: string, req: { approve: boolean }) => {
      if (proposalId === 'prop-A' && req.approve) {
        throw new ApiError(409, 'SPAWN_PROPOSAL_DRIFTED', 'drifted', driftA)
      }
      items = items.filter((it) => it.proposal_id !== proposalId)
      return {}
    })

    const api = {
      getCatalog: vi.fn().mockResolvedValue(sampleCatalogWithFiveKinds()),
      getInbox: vi.fn(async () => ({ items: [...items] })),
      getProposalSpawnPreview: vi.fn().mockResolvedValue({
        proposal_id: 'prop-A',
        spawn_summary: driftA.before,
        preview_digest: 'old',
      }),
      reviewWikiProposal: reviewSpy,
    } as unknown as WikiApi

    const w = track(mount(ReviewInboxView, { props: { api } }))
    await flushPromises()

    // Approve A -> 409 drift.
    await w.get('[data-testid="review-comment"]').setValue('审核 A')
    await w.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()
    expect(w.find('[data-testid="spawn-drift-comparison"]').exists()).toBe(true)

    // Dismiss drift card -> ordinary Approve for A MUST remain disabled.
    await w.get('[data-testid="spawn-card-dismiss"]').trigger('click')
    expect(w.find('[data-testid="spawn-drift-comparison"]').exists()).toBe(false)
    expect((w.get('[data-testid="approve-button"]').element as HTMLButtonElement).disabled).toBe(true)
    await w.get('[data-testid="approve-button"]').trigger('click')
    expect(reviewSpy).toHaveBeenCalledTimes(1)

    // Switch to B -> Approve for B works.
    await w.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    await w.get('[data-testid="review-comment"]').setValue('批准 B')
    expect((w.get('[data-testid="approve-button"]').element as HTMLButtonElement).disabled).toBe(false)
    await w.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()
    expect(reviewSpy).toHaveBeenCalledWith('prop-B', expect.objectContaining({ approve: true }))

    // Back to A (now sole item) -> Approve still disabled, Reject works!
    await w.get('[data-testid="inbox-item-0"] button').trigger('click')
    await flushPromises()
    await w.get('[data-testid="review-comment"]').setValue('驳回 A')
    expect((w.get('[data-testid="approve-button"]').element as HTMLButtonElement).disabled).toBe(true)
    expect((w.get('[data-testid="reject-button"]').element as HTMLButtonElement).disabled).toBe(false)
    await w.get('[data-testid="reject-button"]').trigger('click')
    await flushPromises()
    expect(reviewSpy).toHaveBeenCalledWith('prop-A', expect.objectContaining({ approve: false }))
  })

  it('QC-006: failed re-preview (503) keeps confirm disabled; retry with digest B unlocks approval using digest B', async () => {
    setSession({ principalKind: 'USER', identityId: 'user:admin' })
    const propA: InboxItem = {
      kind: 'WIKI_PROPOSAL',
      proposal_id: 'prop-A',
      entity_id: 'event:e1',
      space_path: '/sales',
      summary: '提案 A',
      author_principal: { kind: 'USER', identity_id: 'user:editor' },
    }
    const driftA = sampleDriftDetails({ proposal_id: 'prop-A', fresh_preview_digest: 'digest-A' })
    const reviewSpy = vi
      .fn()
      .mockRejectedValueOnce(new ApiError(409, 'SPAWN_PROPOSAL_DRIFTED', 'drifted', driftA))
      .mockResolvedValueOnce({})
    const repreviewSpy = vi
      .fn()
      .mockRejectedValueOnce(new ApiError(503, 'SERVICE_UNAVAILABLE', 'unavailable'))
      .mockResolvedValueOnce({
        proposal_id: 'prop-A',
        spawn_summary: driftA.after,
        live_summary: driftA.after,
        preview_digest: 'digest-B',
      })

    const api = {
      getCatalog: vi.fn().mockResolvedValue(sampleCatalogWithFiveKinds()),
      getInbox: vi.fn().mockResolvedValue({ items: [propA] }),
      getProposalSpawnPreview: vi.fn().mockResolvedValue({
        proposal_id: 'prop-A',
        spawn_summary: driftA.before,
        preview_digest: 'old',
      }),
      reviewWikiProposal: reviewSpy,
      repreviewProposal: repreviewSpy,
    } as unknown as WikiApi

    const w = track(mount(ReviewInboxView, { props: { api } }))
    await flushPromises()
    await w.get('[data-testid="review-comment"]').setValue('审核 A')
    await w.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()

    // First re-preview fails with 503 -> confirm MUST stay disabled and send zero approvals.
    await w.get('[data-testid="spawn-repreview-confirm-btn"]').trigger('click')
    await flushPromises()
    expect(
      (w.get('[data-testid="spawn-confirm-drifted-approve-btn"]').element as HTMLButtonElement)
        .disabled,
    ).toBe(true)
    expect(w.get('[data-testid="spawn-review-error"]').text()).toContain('unavailable')
    await w.get('[data-testid="spawn-confirm-drifted-approve-btn"]').trigger('click')
    expect(reviewSpy).toHaveBeenCalledTimes(1)

    // Retry succeeds with digest-B -> confirm unlocks and submits digest-B.
    await w.get('[data-testid="spawn-repreview-confirm-btn"]').trigger('click')
    await flushPromises()
    expect(
      (w.get('[data-testid="spawn-confirm-drifted-approve-btn"]').element as HTMLButtonElement)
        .disabled,
    ).toBe(false)
    await w.get('[data-testid="spawn-confirm-drifted-approve-btn"]').trigger('click')
    await flushPromises()
    expect(reviewSpy).toHaveBeenLastCalledWith(
      'prop-A',
      expect.objectContaining({
        approve: true,
        preview_digest: 'digest-B',
        confirmed_spawn_summary: driftA.after,
      }),
    )
  })

  it('QC-007: late 409 and late re-preview responses are ignored after reviewer or proposal switch', async () => {
    setSession({ principalKind: 'USER', identityId: 'reviewer-A' })
    const propA: InboxItem = {
      kind: 'WIKI_PROPOSAL',
      proposal_id: 'prop-A',
      entity_id: 'event:e1',
      space_path: '/sales',
      summary: '提案 A',
      author_principal: { kind: 'USER', identity_id: 'user:editor' },
    }
    const propB: InboxItem = {
      kind: 'WIKI_PROPOSAL',
      proposal_id: 'prop-B',
      entity_id: 'event:e2',
      space_path: '/sales',
      summary: '提案 B',
      author_principal: { kind: 'USER', identity_id: 'user:editor' },
    }
    const driftA = sampleDriftDetails({ proposal_id: 'prop-A', fresh_preview_digest: 'digest-A' })

    // Part 1: defer 409 for reviewer A, switch to reviewer B, then reject deferred 409.
    let rejectReview!: (err: unknown) => void
    const api1 = {
      getCatalog: vi.fn().mockResolvedValue(sampleCatalogWithFiveKinds()),
      getInbox: vi.fn(async () => ({
        items: sessionState.identityId === 'reviewer-A' ? [propA] : [],
      })),
      getProposalSpawnPreview: vi.fn().mockResolvedValue({
        proposal_id: 'prop-A',
        spawn_summary: driftA.before,
        preview_digest: 'old',
      }),
      reviewWikiProposal: vi.fn(() => new Promise((_res, rej) => { rejectReview = rej })),
    } as unknown as WikiApi

    const w1 = track(mount(ReviewInboxView, { props: { api: api1 } }))
    await flushPromises()
    await w1.get('[data-testid="review-comment"]').setValue('审核')
    await w1.get('[data-testid="approve-button"]').trigger('click')
    setSession({ principalKind: 'USER', identityId: 'reviewer-B' })
    await flushPromises()
    rejectReview(new ApiError(409, 'SPAWN_PROPOSAL_DRIFTED', 'drifted', driftA))
    await flushPromises()
    expect(w1.find('[data-testid="spawn-drift-comparison"]').exists()).toBe(false)

    // Part 2: defer re-preview for prop-A, switch to prop-B, then resolve re-preview.
    setSession({ principalKind: 'USER', identityId: 'reviewer-A' })
    let resolveRepreview!: (val: SpawnProposalPreviewResp) => void
    const api2 = {
      getCatalog: vi.fn().mockResolvedValue(sampleCatalogWithFiveKinds()),
      getInbox: vi.fn().mockResolvedValue({ items: [propA, propB] }),
      getProposalSpawnPreview: vi.fn(async (pid: string) => ({
        proposal_id: pid,
        spawn_summary: { ...driftA.before, effects: [] },
        preview_digest: `init-${pid}`,
      })),
      reviewWikiProposal: vi
        .fn()
        .mockRejectedValueOnce(new ApiError(409, 'SPAWN_PROPOSAL_DRIFTED', 'drifted', driftA)),
      repreviewProposal: vi.fn(
        () => new Promise<SpawnProposalPreviewResp>((res) => { resolveRepreview = res }),
      ),
    } as unknown as WikiApi

    const w2 = track(mount(ReviewInboxView, { props: { api: api2 } }))
    await flushPromises()
    await w2.get('[data-testid="review-comment"]').setValue('审核 A')
    await w2.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()
    await w2.get('[data-testid="spawn-repreview-confirm-btn"]').trigger('click')

    // Switch to proposal B while A's re-preview is in flight.
    await w2.get('[data-testid="inbox-item-1"] button').trigger('click')
    await flushPromises()
    resolveRepreview({
      proposal_id: 'prop-A',
      spawn_summary: driftA.after,
      live_summary: driftA.after,
      preview_digest: 'stale-A-digest',
    })
    await flushPromises()
    // Proposal B must NOT show A's drift comparison or P2 preview.
    expect(w2.find('[data-testid="spawn-drift-comparison"]').exists()).toBe(false)
    expect(w2.get('[data-testid="spawn-effect-preview"]').text()).not.toContain('P2')
  })

  it('QC-008: successful drift confirmation removes completed row, keeps second row, and drops pending count to 1', async () => {
    setSession({ principalKind: 'USER', identityId: 'user:admin' })
    const propA: InboxItem = {
      kind: 'WIKI_PROPOSAL',
      proposal_id: 'prop-A',
      entity_id: 'event:e1',
      space_path: '/sales',
      summary: '提案 A',
      author_principal: { kind: 'USER', identity_id: 'user:editor' },
    }
    const propB: InboxItem = {
      kind: 'WIKI_PROPOSAL',
      proposal_id: 'prop-B',
      entity_id: 'event:e2',
      space_path: '/sales',
      summary: '提案 B',
      author_principal: { kind: 'USER', identity_id: 'user:editor' },
    }
    const driftA = sampleDriftDetails({ proposal_id: 'prop-A', fresh_preview_digest: 'fresh-A' })
    let committedA = false
    const api = {
      getCatalog: vi.fn().mockResolvedValue(sampleCatalogWithFiveKinds()),
      getInbox: vi.fn(async () => ({ items: committedA ? [propB] : [propA, propB] })),
      getProposalSpawnPreview: vi.fn().mockResolvedValue({
        proposal_id: 'prop-A',
        spawn_summary: driftA.before,
        preview_digest: 'old',
      }),
      reviewWikiProposal: vi.fn(async (_id: string, req: { preview_digest?: string }) => {
        if (!req.preview_digest) {
          throw new ApiError(409, 'SPAWN_PROPOSAL_DRIFTED', 'drifted', driftA)
        }
        committedA = true
        return {}
      }),
      repreviewProposal: vi.fn().mockResolvedValue({
        proposal_id: 'prop-A',
        spawn_summary: driftA.after,
        live_summary: driftA.after,
        preview_digest: 'fresh-A',
      }),
    } as unknown as WikiApi

    const w = track(mount(ReviewInboxView, { props: { api } }))
    await flushPromises()
    expect(w.get('[data-testid="inbox-badge-pending"]').text().trim()).toBe('2')

    await w.get('[data-testid="review-comment"]').setValue('审核 A')
    await w.get('[data-testid="approve-button"]').trigger('click')
    await flushPromises()
    await w.get('[data-testid="spawn-repreview-confirm-btn"]').trigger('click')
    await flushPromises()
    await w.get('[data-testid="spawn-confirm-drifted-approve-btn"]').trigger('click')
    await flushPromises()

    expect(committedA).toBe(true)
    expect(w.get('[data-testid="inbox-badge-pending"]').text().trim()).toBe('1')
    expect(w.findAll('[data-testid^="inbox-item-"]')).toHaveLength(1)
    expect(w.get('[data-testid="inbox-item-0"]').text()).toContain('提案 B')
  })

  it('QC-009: Ctrl+A and shift-range selection after kind filtering exclude hidden type rows from move and archive', async () => {
    setSession({ principalKind: 'USER', identityId: 'user:admin' })
    const cat: CatalogResp = {
      catalog: {
        spaces: {
          '/': { path: '/', package_visibility: 'PUBLIC', user_grants: { 'user:admin': 7 } },
          '/sales': { path: '/sales', package_visibility: 'INTERNAL', user_grants: { 'user:admin': 7 } },
          '/ops': { path: '/ops', package_visibility: 'INTERNAL', user_grants: { 'user:admin': 7 } },
        },
        entity_registry: {
          'a-event:1': { entity_id: 'a-event:1', name: '事件 1', object_kind: 'event', owner_space_path: '/sales', visibility: 'INTERNAL' },
          'b-type:1': { entity_id: 'b-type:1', name: '隐藏类型', object_kind: 'type', owner_space_path: '/sales', visibility: 'PUBLIC' },
          'c-event:2': { entity_id: 'c-event:2', name: '事件 2', object_kind: 'event', owner_space_path: '/sales', visibility: 'INTERNAL' },
        },
        peer_links: {},
      },
      allowed_prefixes: ['/', '/sales', '/ops'],
    }
    const moveSpy = vi.fn().mockResolvedValue({})
    const archiveSpy = vi.fn().mockResolvedValue({})
    const spaceApi = {
      getCatalog: vi.fn().mockResolvedValue(cat),
      querySpace: vi.fn().mockResolvedValue({ claims: [], has_more: false }),
      listArchiveBin: vi.fn().mockResolvedValue({ items: [] }),
      moveEntity: moveSpy,
      archiveEntities: archiveSpy,
    } as unknown as SpaceExplorerApi

    const w = track(
      mount(SpaceExplorerView, {
        props: { api: spaceApi, initialSpacePath: '/sales' },
      }),
    )
    await flushPromises()

    // Filter to events -> only a-event:1 and c-event:2 visible (b-type:1 hidden between them).
    await w.get('[data-testid="space-kind-pill-event"]').trigger('click')
    expect(w.findAll('[data-testid^="entity-row-"]')).toHaveLength(2)

    // Ctrl+A selects only the 2 visible event rows.
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', ctrlKey: true }))
    await flushPromises()
    expect(w.get('[data-testid="entity-selection-summary"]').text()).toContain('2 / 2')

    // Clear with Esc, then Shift-range from a-event:1 to c-event:2 -> still 2 / 2 (no b-type:1).
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    await w.get('[data-testid="entity-row-a-event:1"]').trigger('click')
    await w.get('[data-testid="entity-row-c-event:2"]').trigger('click', { shiftKey: true })
    await flushPromises()
    expect(w.get('[data-testid="entity-selection-summary"]').text()).toContain('2 / 2')

    // Archive selected -> exact IDs exclude b-type:1.
    await w.get('[data-testid="entity-archive-button"]').trigger('click')
    await flushPromises()
    await w.get('[data-testid="archive-reason-input"]').setValue('批量清理事件')
    await w.get('[data-testid="archive-confirm-submit"]').trigger('click')
    await flushPromises()
    expect(archiveSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        entity_ids: ['a-event:1', 'c-event:2'],
      }),
    )

    // Re-select via Shift-range, cut + paste into /ops -> moveEntity called only for events.
    await w.get('[data-testid="entity-row-a-event:1"]').trigger('click')
    await w.get('[data-testid="entity-row-c-event:2"]').trigger('click', { shiftKey: true })
    await w.get('[data-testid="entity-cut-button"]').trigger('click')
    await w.get('[data-testid="space-node-/ops"]').trigger('click')
    await flushPromises()
    await w.get('[data-testid="clipboard-paste"]').trigger('click')
    await flushPromises()
    await w.get('[data-testid="move-confirm"]').trigger('click')
    await flushPromises()
    expect(moveSpy.mock.calls.map((c) => c[0].entity_id)).toEqual(['a-event:1', 'c-event:2'])
  })

  it('QC-010: failed space policy GET disables saving stale value; failed PUT restores persisted value', async () => {
    setSession({ principalKind: 'USER', identityId: 'user:admin' })
    const cat: CatalogResp = {
      catalog: {
        spaces: {
          '/sales': { path: '/sales', package_visibility: 'INTERNAL' },
          '/ops': { path: '/ops', package_visibility: 'INTERNAL' },
        },
      },
    }
    const getPolicy = vi.fn(async (spacePath: string) => {
      if (spacePath === '/ops') {
        throw new ApiError(503, 'SERVICE_UNAVAILABLE', 'unavailable')
      }
      return { space_path: spacePath, allow_auto_spawn: false }
    })
    const setPolicy = vi
      .fn()
      .mockRejectedValue(new ApiError(503, 'SERVICE_UNAVAILABLE', 'save unavailable'))

    const api = {
      getSpaceSpawnPolicy: getPolicy,
      setSpaceSpawnPolicy: setPolicy,
    } as unknown as WikiApi

    const w = track(
      mount(SpaceSettingsPanel, {
        props: { spacePath: '/sales', catalog: cat, api, canGovern: true },
      }),
    )
    await flushPromises()

    // Loaded /sales = false.
    const checkbox = w.get('[data-testid="settings-allow-auto-spawn"]')
    expect((checkbox.element as HTMLInputElement).checked).toBe(false)
    expect((w.get('[data-testid="settings-save-auto-spawn"]').element as HTMLButtonElement).disabled).toBe(false)

    // Toggle to true and return PUT failure -> checkbox reverts to false (not shown as persisted true).
    await checkbox.setValue(true)
    await w.get('[data-testid="settings-save-auto-spawn"]').trigger('click')
    await flushPromises()
    expect(w.get('[data-testid="settings-alert"]').text()).toContain('save unavailable')
    expect((w.get('[data-testid="settings-allow-auto-spawn"]').element as HTMLInputElement).checked).toBe(false)

    // Switch to /ops where GET fails with 503 -> save button & checkbox disabled, error shown.
    await w.setProps({ spacePath: '/ops' })
    await flushPromises()
    expect((w.get('[data-testid="settings-save-auto-spawn"]').element as HTMLButtonElement).disabled).toBe(true)
    expect((w.get('[data-testid="settings-allow-auto-spawn"]').element as HTMLInputElement).disabled).toBe(true)
    expect(w.get('[data-testid="settings-auto-spawn-error"]').text()).toContain('unavailable')
  })
})
