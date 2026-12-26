import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import App from '../../App.vue'
import { createEryaRouter } from '../../router'
import { resetSessionState } from '../../api/session'
import { resetTelemetryState } from '../../stores/telemetry'
import { EryaApiClient } from '../../api/client'
import {
  buildInitialObjectMarkdown,
  describeCoverageProofGaps,
  HttpStage7Api,
  isCoverageProofComplete,
  type CreatedObjectResult,
  type CreateObjectApi,
  type CreateObjectPayload,
  type DelegationApi,
  type DelegationCreateReq,
  type DelegationCredential,
  type IssuedDelegation,
  type ProcessDiffUpgradeResp,
  type ProcessReplayApi,
  type ProcessReplayReq,
  type ProcessReplayResp,
} from '../../api/stage7'
import CreateObjectModal from './CreateObjectModal.vue'
import DelegationDrawer from './DelegationDrawer.vue'
import ProcessInstanceReplayBar from '../wiki/ProcessInstanceReplayBar.vue'

const mounted: Array<{ unmount: () => void }> = []

afterEach(() => {
  for (const w of mounted.splice(0)) {
    w.unmount()
  }
  document.body.innerHTML = ''
  resetSessionState()
  resetTelemetryState()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

const FIXED_OBJ_ID = 'obj:01j9x7k2m8p4q5r6s7t8v9w0xy'

describe('Slice 083: CreateObjectModal, DelegationDrawer, and ProcessInstanceReplayBar', () => {
  it('create_modal_switches_all_five_object_kinds_and_previews_uri', async () => {
    const receivedPayloads: CreateObjectPayload[] = []
    const mockApi: CreateObjectApi = {
      async createObject(payload): Promise<CreatedObjectResult> {
        receivedPayloads.push(payload)
        return {
          entity_id: payload.entity_id,
          draft_id: 'drf_9a4c1e8b20f1',
          draft_rev: 1,
          object_kind: payload.object_kind,
          space_path: payload.space_path,
          canonical_uri: payload.canonical_uri,
          display_uri: payload.display_uri,
          strict_no_auto_spawn: payload.strict_no_auto_spawn,
        }
      },
    }

    const wrapper = mount(CreateObjectModal, {
      props: {
        open: true,
        workspaceId: 'ws_01',
        previewEntityId: FIXED_OBJ_ID,
        api: mockApi,
      },
      attachTo: document.body,
    })
    mounted.push(wrapper)

    // Verify all 5 ObjectKind cards switch their dedicated dynamic configuration panels
    const kinds = ['entity', 'event', 'type', 'process_definition', 'process_instance'] as const
    for (const kind of kinds) {
      await wrapper.find(`[data-testid="kind-card-${kind}"]`).trigger('click')
      expect(wrapper.find(`[data-testid="kind-panel-${kind}"]`).exists()).toBe(true)
      for (const other of kinds) {
        if (other !== kind) {
          expect(wrapper.find(`[data-testid="kind-panel-${other}"]`).exists()).toBe(false)
        }
      }
    }

    // Switch back to event, type a name, verify live display_uri + canonical_uri preview
    await wrapper.find('[data-testid="kind-card-event"]').trigger('click')
    await wrapper.find('[data-testid="create-object-name"]').setValue('12-24 商铺带看')
    await nextTick()

    const displayUri = wrapper.find('[data-testid="create-object-display-uri"]').text()
    const canonicalUri = wrapper.find('[data-testid="create-object-canonical-uri"]').text()
    expect(displayUri).toContain('erya://ws_01/objects/')
    expect(displayUri).toContain(`~${FIXED_OBJ_ID}`)
    expect(canonicalUri).toContain(`erya://ws_01/objects/${FIXED_OBJ_ID}`)

    // Toggle uncertain time range and back to exact
    await wrapper.find('[data-testid="event-time-range-btn"]').trigger('click')
    expect(wrapper.find('[data-testid="event-time-range-box"]').exists()).toBe(true)
    await wrapper.find('[data-testid="event-time-exact-btn"]').trigger('click')
    expect(wrapper.find('[data-testid="event-time-exact-box"]').exists()).toBe(true)

    // Enable strict_no_auto_spawn toggle
    expect(wrapper.find('[data-testid="strict-footer-pill"]').exists()).toBe(false)
    await wrapper.find('[data-testid="strict-no-auto-spawn-toggle"]').trigger('click')
    expect(wrapper.find('[data-testid="strict-footer-pill"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="strict-footer-pill"]').text()).toContain('零自动建单')

    // Submit form
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(receivedPayloads).toHaveLength(1)
    expect(receivedPayloads[0].object_kind).toBe('event')
    expect(receivedPayloads[0].strict_no_auto_spawn).toBe(true)
    expect(receivedPayloads[0].canonical_uri).toBe(`erya://ws_01/objects/${FIXED_OBJ_ID}`)
    expect(receivedPayloads[0].display_uri).toContain(`~${FIXED_OBJ_ID}`)

    const emitted = wrapper.emitted('created')
    expect(emitted).toHaveLength(1)
    expect((emitted?.[0]?.[0] as CreatedObjectResult).draft_id).toBe('drf_9a4c1e8b20f1')
  })

  it('delegation_drawer_issues_and_revokes_scoped_credential', async () => {
    const createCalls: DelegationCreateReq[] = []
    const revokeCalls: string[] = []

    const existing: DelegationCredential = {
      delegation_id: 'dlg_old_001',
      owner_user_id: 'user:alice',
      agent_id: 'agent:codex-cli',
      scopes: ['draft:read'],
      space_prefix: '/china/shanghai/sales',
      created_at: '2026-12-24T08:00:00Z',
      expires_at: '2026-12-25T08:00:00Z',
      revoked_at: '2026-12-24T10:00:00Z',
    }

    const mockApi: DelegationApi = {
      async listDelegations() {
        return { delegations: [existing] }
      },
      async createDelegation(req): Promise<IssuedDelegation> {
        createCalls.push(req)
        return {
          token: 'erya_dlg_secret_one_time_token_xyz',
          credential: {
            delegation_id: 'dlg_new_002',
            owner_user_id: 'user:alice',
            agent_id: req.agent_id,
            scopes: req.scopes,
            draft_id: req.draft_id,
            space_prefix: req.space_prefix,
            created_at: '2026-12-26T12:00:00Z',
            expires_at: '2099-12-25T12:00:00Z',
          },
        }
      },
      async revokeDelegation(delegationId): Promise<DelegationCredential> {
        revokeCalls.push(delegationId)
        return {
          delegation_id: delegationId,
          owner_user_id: 'user:alice',
          agent_id: 'agent:claude-desktop',
          scopes: ['draft:read', 'draft:write'],
          draft_id: 'drf_9a4c1e8b20f1',
          created_at: '2026-12-24T12:00:00Z',
          expires_at: '2026-12-25T12:00:00Z',
          revoked_at: '2026-12-24T12:05:00Z',
        }
      },
    }

    const wrapper = mount(DelegationDrawer, {
      props: {
        open: true,
        ownerUserId: 'user:alice',
        activeDraftId: 'drf_9a4c1e8b20f1',
        api: mockApi,
      },
      attachTo: document.body,
    })
    mounted.push(wrapper)
    await flushPromises()

    expect(wrapper.find('[data-testid="delegation-card-dlg_old_001"]').exists()).toBe(true)

    // Issue single-draft credential with draft:read + draft:write (wiki:publish unchecked by default)
    await wrapper.find('[data-testid="delegation-issue-form"]').trigger('submit')
    await flushPromises()

    expect(createCalls).toHaveLength(1)
    expect(createCalls[0]).toEqual({
      agent_id: 'agent:claude-desktop',
      scopes: ['draft:read', 'draft:write'],
      draft_id: 'drf_9a4c1e8b20f1',
      ttl_seconds: 86400,
    })
    expect(wrapper.find('[data-testid="issued-delegation-token"]').text()).toBe(
      'erya_dlg_secret_one_time_token_xyz',
    )
    expect(wrapper.find('[data-testid="delegation-card-dlg_new_002"]').exists()).toBe(true)

    // One-click revoke refreshes card state immediately
    await wrapper.find('[data-testid="delegation-revoke-dlg_new_002"]').trigger('click')
    await flushPromises()

    expect(revokeCalls).toEqual(['dlg_new_002'])
    expect(wrapper.find('[data-testid="delegation-status-dlg_new_002"]').text()).toBe('已吊销')
    expect(wrapper.find('[data-testid="delegation-revoke-dlg_new_002"]').exists()).toBe(false)
  })

  it('process_instance_replay_bar_renders_three_known_at_answers_and_diff_upgrade', async () => {
    const replayCalls: ProcessReplayReq[] = []
    const mockApi: ProcessReplayApi = {
      async replayProcess(_entityId, req): Promise<ProcessReplayResp> {
        replayCalls.push(req)
        if (req.known_at === '2026-12-24T14:35:00Z') {
          return {
            state: '待带看',
            projections: [],
            coverage_proof: {
              window_closed: true,
              source_watermarks: { crm: 10 },
              required_watermarks: { crm: 10 },
              permissions_complete: true,
              not_truncated: true,
            },
            spawn_basis_status: 'VALID',
          }
        }
        if (req.known_at === '2026-12-24T14:40:00Z') {
          return {
            state: '已带看',
            projections: [
              {
                instance_id: 'proc:p1',
                process_def_version: 1,
                rule_id: 'tr_viewing',
                event_id: 'evt:view_301',
                prev_state_id: '待带看',
                next_state_id: '已带看',
                guard_truth: 'TRUE',
              },
            ],
            coverage_proof: {
              window_closed: true,
              source_watermarks: { crm: 12 },
              required_watermarks: { crm: 12 },
              permissions_complete: true,
              not_truncated: true,
            },
            spawn_basis_status: 'VALID',
          }
        }
        return {
          state: '待带看（301已撤销）',
          projections: [
            {
              instance_id: 'proc:p1',
              process_def_version: 1,
              rule_id: 'tr_viewing',
              event_id: 'evt:view_301_corrected',
              prev_state_id: '待带看',
              next_state_id: '待带看',
              guard_truth: 'FALSE',
            },
          ],
          coverage_proof: {
            window_closed: true,
            source_watermarks: { crm: 20 },
            required_watermarks: { crm: 20 },
            permissions_complete: true,
            not_truncated: true,
          },
          spawn_basis_status: 'NEEDS_VERIFICATION',
          spawn_record: {
            instance_id: 'proc:p1',
            rule_id: 'spawn_viewing',
            process_def_id: 'proc:lease_signing',
            process_def_version: 1,
            manifest_digest: 'sha256:' + 'a'.repeat(64),
            origin: 'AUTO_EVENT_SPAWN',
            trigger_event_id: 'evt:view_301',
            normalized_business_key: '王先生|301商铺',
            init_state_id: '待带看',
          },
        }
      },
      async diffUpgradeProcess(): Promise<ProcessDiffUpgradeResp> {
        return {
          changed_guards: [{ id: 'eligible_viewing', old_version: 1, new_version: 2 }],
          changed_roles: [],
          changed_transitions: [{ id: 'tr_viewing', change: 'MODIFIED' }],
          replay: {
            pinned: { process_def_version: 1, state: '待带看（301已撤销）', projections: [] },
            target: { process_def_version: 2, state: '待复核', projections: [] },
          },
        }
      },
    }

    const wrapper = mount(ProcessInstanceReplayBar, {
      props: {
        entityId: 'proc:p1',
        processDefLabel: '商铺租赁签约流程',
        pinnedDefVersion: 1,
        latestDefVersion: 2,
        initialEffectiveAt: '2026-12-24T14:35:00Z',
        initialKnownAt: '2026-12-25T09:10:00Z',
        knownAtPresets: [
          {
            id: 'before',
            label: '12-24 14:35 (未录入)',
            effectiveAt: '2026-12-24T14:35:00Z',
            knownAt: '2026-12-24T14:35:00Z',
          },
          {
            id: 'reported',
            label: '12-24 14:40 (当时显示)',
            effectiveAt: '2026-12-24T14:35:00Z',
            knownAt: '2026-12-24T14:40:00Z',
          },
          {
            id: 'corrected',
            label: '12-25 09:10 (更正后 · 当前)',
            effectiveAt: '2026-12-24T14:35:00Z',
            knownAt: '2026-12-25T09:10:00Z',
          },
        ],
        api: mockApi,
      },
      attachTo: document.body,
    })
    mounted.push(wrapper)
    await flushPromises()

    // Initial load: corrected state + NEEDS_VERIFICATION amber banner
    expect(wrapper.find('[data-testid="replay-current-state"]').text()).toContain('待带看（301已撤销）')
    expect(wrapper.find('[data-testid="spawn-basis-needs-verification"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="spawn-basis-needs-verification"]').text()).toContain(
      '人工报价与议价正文记录完整保留',
    )

    // Toggle SpawnRecord trace
    await wrapper.find('[data-testid="toggle-spawn-trace"]').trigger('click')
    expect(wrapper.find('[data-testid="spawn-record-trace"]').text()).toContain('evt:view_301')
    expect(wrapper.find('[data-testid="spawn-record-trace"]').text()).toContain('王先生|301商铺')

    // Preset 1: 14:35 (before report)
    await wrapper.find('[data-testid="known-at-preset-before"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="replay-current-state"]').text()).toContain('待带看')
    expect(wrapper.find('[data-testid="spawn-basis-needs-verification"]').exists()).toBe(false)

    // Preset 2: 14:40 (reported as viewed)
    await wrapper.find('[data-testid="known-at-preset-reported"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="replay-current-state"]').text()).toContain('已带看')
    expect(wrapper.find('[data-testid="replay-projection-0"]').text()).toContain('成立')

    // Diff-upgrade comparison
    await wrapper.find('[data-testid="diff-upgrade-btn"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="diff-upgrade-panel"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="diff-target-side"]').text()).toContain('待复核')
    expect(wrapper.find('[data-testid="diff-changed-guards"]').text()).toContain('eligible_viewing')
  })

  it('coverage_incomplete_blocks_asserting_not_occurred', async () => {
    // Pure helper checks across all 4 CoverageProof failure modes
    expect(
      isCoverageProofComplete({
        window_closed: true,
        source_watermarks: { crm: 10 },
        required_watermarks: { crm: 10 },
        permissions_complete: true,
        not_truncated: true,
      }),
    ).toBe(true)

    expect(
      describeCoverageProofGaps({
        window_closed: false,
        source_watermarks: { crm: 5 },
        required_watermarks: { crm: 10 },
        permissions_complete: false,
        not_truncated: false,
      }),
    ).toEqual(['窗口未结束', '数据源水位线滞后', '权限不完整', '查询已截断'])

    const mockApi: ProcessReplayApi = {
      async replayProcess(): Promise<ProcessReplayResp> {
        return {
          state: '待跟进',
          projections: [],
          coverage_proof: {
            window_closed: true,
            source_watermarks: { crm: 8 },
            required_watermarks: { crm: 15 },
            permissions_complete: true,
            not_truncated: true,
          },
          input_coverage: { complete: false, reason: 'WATERMARKS_BEHIND' },
        }
      },
      async diffUpgradeProcess(): Promise<ProcessDiffUpgradeResp> {
        throw new Error('not used')
      },
    }

    const wrapper = mount(ProcessInstanceReplayBar, {
      props: { entityId: 'proc:p2', api: mockApi },
      attachTo: document.body,
    })
    mounted.push(wrapper)
    await flushPromises()

    const warn = wrapper.find('[data-testid="coverage-incomplete-warning"]')
    expect(warn.exists()).toBe(true)
    expect(warn.text()).toContain('无法断言未发生')
    expect(warn.text()).toContain('数据源水位线滞后')
  })
})

/**
 * 5-Probe Adversarial Matrix Mapping:
 * - Probe 1 (Sibling Entrypoints & Teardown): escape_and_unmount_clean_up_listeners_and_reject_blank_submit
 * - Probe 2 (Shared Container / Key-Space & Scope Isolation): delegation_scope_modes_are_mutually_exclusive_and_publish_separated
 * - Probe 3 (Independent Oracle & Zero Agent UI / XSS): zero_agent_chat_controls_and_xss_inputs_rendered_as_inert_text
 * - Probe 4 (Fault-Rollback Purity, In-Flight Cancellation & Context Switch): stale_replay_dropped_owner_switch_clears_secret_and_failed_revoke_preserves_state
 * - Probe 5 (Zero-Bypass External Seam & Production Assembly): app_shell_end_to_end_create_modal_through_http_fetch_and_router
 */
describe('CreateAndDelegation_Adversarial', () => {
  it('Probe 1: escape_and_unmount_clean_up_listeners_and_reject_blank_submit', async () => {
    const createSpy = vi.fn()
    const onClose = vi.fn()
    const wrapper = mount(CreateObjectModal, {
      props: {
        open: true,
        api: { createObject: createSpy },
        onClose,
      },
      attachTo: document.body,
    })
    mounted.push(wrapper)

    // Blank name must fail validation without calling API
    await wrapper.find('[data-testid="create-object-name"]').setValue('   ')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(createSpy).not.toHaveBeenCalled()
    expect(wrapper.find('[data-testid="create-object-error"]').text()).toContain('请输入词条名称')

    // Escape closes modal
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    expect(onClose).toHaveBeenCalledTimes(1)

    // After unmount, Escape does not emit again
    wrapper.unmount()
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('Probe 2: delegation_scope_modes_are_mutually_exclusive_and_publish_separated', async () => {
    const calls: DelegationCreateReq[] = []
    const mockApi: DelegationApi = {
      async listDelegations() {
        return { delegations: [] }
      },
      async createDelegation(req): Promise<IssuedDelegation> {
        calls.push(req)
        return {
          token: 'erya_dlg_space_only',
          credential: {
            delegation_id: 'dlg_space_1',
            owner_user_id: 'user:alice',
            agent_id: req.agent_id,
            scopes: req.scopes,
            space_prefix: req.space_prefix,
            created_at: '2026-12-24T00:00:00Z',
            expires_at: '2026-12-25T00:00:00Z',
          },
        }
      },
      async revokeDelegation(): Promise<DelegationCredential> {
        throw new Error('unused')
      },
    }

    const wrapper = mount(DelegationDrawer, {
      props: {
        open: true,
        ownerUserId: 'user:alice',
        activeDraftId: 'drf_secret_other',
        activeSpacePath: '/china/shanghai/sales',
        api: mockApi,
      },
      attachTo: document.body,
    })
    mounted.push(wrapper)
    await flushPromises()

    // Switch to space mode: draft_id must NOT be sent in payload
    await wrapper.find('[data-testid="delegation-mode-space"]').setValue(true)
    await wrapper.find('[data-testid="delegation-issue-form"]').trigger('submit')
    await flushPromises()

    expect(calls).toHaveLength(1)
    expect(calls[0].space_prefix).toBe('/china/shanghai/sales')
    expect(calls[0].draft_id).toBeUndefined()
    expect(calls[0].scopes).not.toContain('wiki:publish')
  })

  it('Probe 3: zero_agent_chat_controls_and_xss_inputs_rendered_as_inert_text', async () => {
    const xssPayload = '<img src=x onerror=alert(1)><script>window.__xss=1</script>'

    const modal = mount(CreateObjectModal, {
      props: { open: true, previewEntityId: FIXED_OBJ_ID },
      attachTo: document.body,
    })
    mounted.push(modal)

    await modal.find('[data-testid="create-object-name"]').setValue(xssPayload)
    await nextTick()

    const drawer = mount(DelegationDrawer, {
      props: {
        open: true,
        ownerUserId: xssPayload,
        api: {
          async listDelegations() {
            return {
              delegations: [
                {
                  delegation_id: 'dlg_xss',
                  owner_user_id: xssPayload,
                  agent_id: xssPayload,
                  scopes: ['draft:read'],
                  draft_id: 'drf_1',
                  created_at: '2026-12-24T00:00:00Z',
                  expires_at: '2026-12-25T00:00:00Z',
                },
              ],
            }
          },
          async createDelegation() {
            throw new Error('unused')
          },
          async revokeDelegation() {
            throw new Error('unused')
          },
        },
      },
      attachTo: document.body,
    })
    mounted.push(drawer)

    const replay = mount(ProcessInstanceReplayBar, {
      props: {
        entityId: 'proc:xss',
        api: {
          async replayProcess(): Promise<ProcessReplayResp> {
            return {
              state: xssPayload,
              projections: [],
              coverage_proof: {
                window_closed: true,
                source_watermarks: { s: 1 },
                required_watermarks: { s: 1 },
                permissions_complete: true,
                not_truncated: true,
              },
            }
          },
          async diffUpgradeProcess() {
            throw new Error('unused')
          },
        },
      },
      attachTo: document.body,
    })
    mounted.push(replay)
    await flushPromises()

    // Independent DOM oracle: zero injected <img> or <script> elements
    expect(document.body.querySelectorAll('img')).toHaveLength(0)
    expect(document.body.querySelectorAll('script')).toHaveLength(0)
    expect(replay.find('[data-testid="replay-current-state"]').text()).toContain(xssPayload)

    // Red Line: zero embedded Agent chat/prompt/AI trigger controls
    const allText = `${modal.text()} ${drawer.text()} ${replay.text()}`
    expect(allText).not.toMatch(/发送给\s*AI|让\s*Agent\s*帮|AI\s*对话|聊天框|Ask\s*Agent/i)
    expect(document.body.querySelectorAll('textarea')).toHaveLength(0)
  })

  it('Probe 4: stale_replay_dropped_owner_switch_clears_secret_and_failed_revoke_preserves_state', async () => {
    // 4A: Out-of-order replay response must not clobber newer cut
    let resolveFirst!: (val: ProcessReplayResp) => void
    let resolveSecond!: (val: ProcessReplayResp) => void
    let callCount = 0

    const replayApi: ProcessReplayApi = {
      replayProcess(): Promise<ProcessReplayResp> {
        callCount += 1
        if (callCount === 1) {
          return new Promise((r) => {
            resolveFirst = r
          })
        }
        return new Promise((r) => {
          resolveSecond = r
        })
      },
      async diffUpgradeProcess() {
        throw new Error('unused')
      },
    }

    const replayWrapper = mount(ProcessInstanceReplayBar, {
      props: { entityId: 'proc:race', autoLoad: false, api: replayApi },
      attachTo: document.body,
    })
    mounted.push(replayWrapper)

    await replayWrapper.find('[data-testid="known-at-preset-before"]').trigger('click')
    await replayWrapper.find('[data-testid="known-at-preset-reported"]').trigger('click')

    // Second finishes first, then stale first finishes late
    resolveSecond({
      state: '较新切面状态',
      projections: [],
      coverage_proof: {
        window_closed: true,
        source_watermarks: { a: 1 },
        required_watermarks: { a: 1 },
        permissions_complete: true,
        not_truncated: true,
      },
    })
    await flushPromises()
    expect(replayWrapper.find('[data-testid="replay-current-state"]').text()).toContain('较新切面状态')

    resolveFirst({
      state: '过期的旧切面状态',
      projections: [],
      coverage_proof: {
        window_closed: true,
        source_watermarks: { a: 1 },
        required_watermarks: { a: 1 },
        permissions_complete: true,
        not_truncated: true,
      },
    })
    await flushPromises()
    expect(replayWrapper.find('[data-testid="replay-current-state"]').text()).toContain('较新切面状态')
    expect(replayWrapper.find('[data-testid="replay-current-state"]').text()).not.toContain('过期的旧切面状态')

    // 4B: Failed revoke must NOT mutate credential to revoked; owner switch clears plaintext secret
    const delegationApi: DelegationApi = {
      async listDelegations() {
        return {
          delegations: [
            {
              delegation_id: 'dlg_keep',
              owner_user_id: 'user:alice',
              agent_id: 'agent:claude',
              scopes: ['draft:read'],
              draft_id: 'drf_1',
              created_at: '2026-12-26T00:00:00Z',
              expires_at: '2099-12-25T00:00:00Z',
            },
          ],
        }
      },
      async createDelegation(req): Promise<IssuedDelegation> {
        return {
          token: 'erya_dlg_ephemeral_secret_alice',
          credential: {
            delegation_id: 'dlg_issued',
            owner_user_id: 'user:alice',
            agent_id: req.agent_id,
            scopes: req.scopes,
            draft_id: req.draft_id,
            created_at: '2026-12-24T00:00:00Z',
            expires_at: '2026-12-25T00:00:00Z',
          },
        }
      },
      async revokeDelegation() {
        throw new Error('后端吊销失败')
      },
    }

    const drawerWrapper = mount(DelegationDrawer, {
      props: {
        open: true,
        ownerUserId: 'user:alice',
        activeDraftId: 'drf_1',
        api: delegationApi,
      },
      attachTo: document.body,
    })
    mounted.push(drawerWrapper)
    await flushPromises()

    await drawerWrapper.find('[data-testid="delegation-revoke-dlg_keep"]').trigger('click')
    await flushPromises()
    expect(drawerWrapper.find('[data-testid="delegation-revoke-error"]').text()).toContain('后端吊销失败')
    // Credential remains active (revoke button still present)
    expect(drawerWrapper.find('[data-testid="delegation-revoke-dlg_keep"]').exists()).toBe(true)

    // Issue a token, then switch ownerUserId -> secret must be wiped immediately
    await drawerWrapper.find('[data-testid="delegation-issue-form"]').trigger('submit')
    await flushPromises()
    expect(drawerWrapper.find('[data-testid="issued-delegation-token"]').exists()).toBe(true)

    await drawerWrapper.setProps({ ownerUserId: 'user:bob' })
    await flushPromises()
    expect(drawerWrapper.find('[data-testid="issued-delegation-token"]').exists()).toBe(false)
  })

  it('Probe 5: app_shell_end_to_end_create_modal_through_http_fetch_and_router', async () => {
    const fetchCalls: Array<{ url: string; method: string; body?: string }> = []
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        fetchCalls.push({ url, method, body: typeof init?.body === 'string' ? init.body : undefined })
        if (url.startsWith('/api/v1/drafts') && method === 'PUT') {
          const parsed = new URL(url, 'http://localhost')
          const entityId = parsed.searchParams.get('entity_id') || FIXED_OBJ_ID
          return new Response(
            JSON.stringify({
              draft_id: 'drf_e2e_wire_01',
              draft_rev: 1,
              entity_id: entityId,
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        if (url.startsWith('/api/v1/wiki/') && method === 'GET') {
          const eid = decodeURIComponent(url.slice('/api/v1/wiki/'.length).split('?')[0] || FIXED_OBJ_ID)
          return new Response(
            JSON.stringify({
              entity_id: eid,
              owner_space_path: '/china/shanghai/sales',
              version: 1,
              content_markdown: '# 12-26 实地签约\n',
              headings: [{ level: 1, id: '12-26', text: '12-26 实地签约' }],
              has_redacted_content: false,
              has_user_draft: true,
              entities: { [eid]: { name: '12-26 实地签约', visibility: 'INTERNAL', space_path: '/china/shanghai/sales' } },
              claims: {},
              links: {},
              observations: {},
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        return new Response(JSON.stringify({}), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }),
    )

    const router = createEryaRouter(createMemoryHistory())
    await router.push('/wiki')
    await router.isReady()
    const wrapper = mount(App, {
      global: { plugins: [router] },
      attachTo: document.body,
    })
    mounted.push(wrapper)
    await flushPromises()

    // Open CreateObjectModal from App shell button
    await wrapper.find('[data-testid="hud-create-object-btn"]').trigger('click')
    expect(wrapper.find('[data-testid="create-object-modal"]').exists()).toBe(true)

    await wrapper.find('[data-testid="create-object-name"]').setValue('12-26 实地签约')
    await wrapper.find('[data-testid="strict-no-auto-spawn-toggle"]').trigger('click')
    await wrapper.find('[data-testid="create-object-modal"] form').trigger('submit')
    await flushPromises()

    const draftPut = fetchCalls.find((c) => c.method === 'PUT' && c.url.startsWith('/api/v1/drafts'))
    expect(draftPut).toBeDefined()
    const wireBody = JSON.parse(draftPut!.body || '{}') as Record<string, unknown>
    expect(wireBody.object_kind).toBe('event')
    expect(wireBody.strict_no_auto_spawn).toBe(true)

    // Modal closes and router navigates to /wiki/<entity_id>?tab=edit&draft_id=drf_e2e_wire_01
    expect(wrapper.find('[data-testid="create-object-modal"]').exists()).toBe(false)
    expect(router.currentRoute.value.name).toBe('wiki')
    expect(router.currentRoute.value.query.tab).toBe('edit')
    expect(router.currentRoute.value.query.draft_id).toBe('drf_e2e_wire_01')
  })
})

describe('QC Round 1 Regression Suite (QC-001..QC-011)', () => {
  it('QC-001 (DRAFT-CAS): sends expected_rev: 0 and rejects responses missing authoritative draft_id', async () => {
    const entity = FIXED_OBJ_ID
    const okApi = new HttpStage7Api(
      new EryaApiClient({
        fetchImpl: async (url, init) => {
          expect(String(url)).toContain('/api/v1/drafts?entity_id=')
          const body = JSON.parse(String(init?.body)) as Record<string, unknown>
          expect(body.expected_rev).toBe(0)
          return Response.json({ entity_id: entity, draft_id: 'drf_server_auth_01', draft_rev: 1 })
        },
      }),
    )
    const created = await okApi.createObject({
      object_kind: 'entity',
      name: 'Review',
      space_path: '/review',
      visibility: 'INHERIT',
      workspace_id: 'ws_01',
      entity_id: entity,
      canonical_uri: `erya://ws_01/objects/${entity}`,
      display_uri: `erya://ws_01/objects/Review~${entity}`,
      content_markdown: '# Review',
      summary: 'Create review',
    })
    expect(created.draft_id).toBe('drf_server_auth_01')

    const missingIdApi = new HttpStage7Api(
      new EryaApiClient({
        fetchImpl: async () => Response.json({ entity_id: entity, draft_rev: 1 }, { status: 200 }),
      }),
    )
    await expect(
      missingIdApi.createObject({
        object_kind: 'entity',
        name: 'Review',
        space_path: '/review',
        visibility: 'INHERIT',
        workspace_id: 'ws_01',
        entity_id: entity,
        canonical_uri: `erya://ws_01/objects/${entity}`,
        display_uri: `erya://ws_01/objects/Review~${entity}`,
        content_markdown: '# Review',
        summary: 'Create review',
      }),
    ).rejects.toThrow(/draft_id/)
  })

  it('QC-002 (DRAFT-EDITOR): opens matching unpublished draft and rejects mismatched entity draft', async () => {
    const id = FIXED_OBJ_ID
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (url.startsWith('/api/v1/wiki/')) {
          return Response.json({ code: 'NOT_FOUND', message: 'not found' }, { status: 404 })
        }
        if (url.startsWith('/api/v1/drafts/drf_match_01')) {
          return Response.json({
            entity_id: id,
            draft_id: 'drf_match_01',
            draft_rev: 3,
            content_markdown: '# Unpublished Draft Content',
            summary: 'draft',
            updated_at: '2026-12-26T00:00:00Z',
            diagnostics: [],
            publishable: true,
            outline: [],
          })
        }
        if (url.startsWith('/api/v1/drafts/drf_mismatch_02')) {
          return Response.json({
            entity_id: 'obj:01differententity00000000000',
            draft_id: 'drf_mismatch_02',
            draft_rev: 2,
            content_markdown: '# SECRET OTHER ENTITY DRAFT',
            summary: 'other',
            updated_at: '2026-12-26T00:00:00Z',
            diagnostics: [],
            publishable: true,
            outline: [],
          })
        }
        return Response.json({
          catalog: {
            spaces: { '/review': { path: '/review' } },
            entity_registry: { [id]: { entity_id: id, owner_space_path: '/review', object_kind: 'entity' } },
          },
        })
      }),
    )

    // Matching entity draft opens editor with its actual draft_id, draft_rev, and content
    const router1 = createEryaRouter(createMemoryHistory())
    await router1.push({ name: 'wiki', params: { entityId: id }, query: { tab: 'edit', draft_id: 'drf_match_01' } })
    await router1.isReady()
    const w1 = mount(App, { global: { plugins: [router1] }, attachTo: document.body })
    mounted.push(w1)
    await flushPromises()
    expect(w1.find('[data-testid="tab-edit-panel"]').exists()).toBe(true)
    expect(w1.text()).toContain('Unpublished Draft Content')

    // Mismatched entity draft must NOT render any draft content
    const router2 = createEryaRouter(createMemoryHistory())
    await router2.push({ name: 'wiki', params: { entityId: id }, query: { tab: 'edit', draft_id: 'drf_mismatch_02' } })
    await router2.isReady()
    const w2 = mount(App, { global: { plugins: [router2] }, attachTo: document.body })
    mounted.push(w2)
    await flushPromises()
    expect(w2.find('[data-testid="tab-edit-panel"]').exists()).toBe(false)
    expect(w2.text()).not.toContain('SECRET OTHER ENTITY DRAFT')
  })

  it('QC-003 (DRAFT-GRAMMAR): generates valid typed metadata, property/transition refs, and decimal @N binding', () => {
    const typeMd = buildInitialObjectMarkdown({
      object_kind: 'type',
      name: 'Review contract',
      entity_id: FIXED_OBJ_ID,
      initial_props: ['review_status'],
    })
    expect(typeMd).toContain(`[[type_meta:${FIXED_OBJ_ID}|Review contract]]`)
    expect(typeMd).toContain('[[prop:review_status->type:string|review_status]]')

    const procMd = buildInitialObjectMarkdown({
      object_kind: 'process_definition',
      name: 'Review workflow',
      entity_id: FIXED_OBJ_ID,
      generate_skeleton: true,
    })
    expect(procMd).toContain(`[[process_meta:${FIXED_OBJ_ID}|Review workflow]]`)
    expect(procMd).toContain('[[transition:complete(pending->done)@on:type:event|完成处理]]')

    const instMd = buildInitialObjectMarkdown({
      object_kind: 'process_instance',
      name: 'Review instance',
      entity_id: FIXED_OBJ_ID,
      process_def_id: 'process:review',
      process_def_version: 5,
    })
    expect(instMd).toContain('[[process_bind:process:review@5|process:review@5]]')
    expect(instMd).not.toContain('@v5')
  })

  it('QC-004 (CREATE-CATALOG): production modal uses deployed /review policy, process:review v5, and non-demo authority', async () => {
    const putBodies: Array<Record<string, unknown>> = []
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        if (url.startsWith('/api/v1/catalog')) {
          return Response.json({
            workspace_id: 'ws_prod_review',
            catalog: {
              spaces: {
                '/review': {
                  path: '/review',
                  default_object_visibility: 'PRIVATE',
                  vault_fence: true,
                },
              },
              entity_registry: {
                'process:review': {
                  entity_id: 'process:review',
                  object_kind: 'process_definition',
                  owner_space_path: '/review',
                },
              },
              semantic_manifests: {
                'sha256:abc': {
                  process_def_id: 'process:review',
                  process_def_version: 5,
                },
              },
            },
          })
        }
        if (url.startsWith('/api/v1/drafts') && method === 'PUT') {
          putBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>)
          const parsed = new URL(url, 'http://localhost')
          return Response.json({
            entity_id: parsed.searchParams.get('entity_id') || FIXED_OBJ_ID,
            draft_id: 'drf_review_05',
            draft_rev: 1,
          })
        }
        return Response.json({ code: 'NOT_FOUND' }, { status: 404 })
      }),
    )

    const router = createEryaRouter(createMemoryHistory())
    await router.push('/wiki')
    await router.isReady()
    const w = mount(App, { global: { plugins: [router] }, attachTo: document.body })
    mounted.push(w)
    await flushPromises()

    await w.get('[data-testid="hud-create-object-btn"]').trigger('click')
    await flushPromises()

    const spaceOptions = w.findAll('[data-testid="create-object-space"] option').map((o) => o.attributes('value'))
    expect(spaceOptions).toContain('/review')
    await w.get('[data-testid="create-object-space"]').setValue('/review')
    expect(w.get('[data-testid="vis-opt-INHERIT"]').text()).toContain('封闭私有')
    expect(w.get('[data-testid="create-object-canonical-uri"]').text()).toContain('erya://ws_prod_review/objects/')

    await w.get('[data-testid="kind-card-process_instance"]').trigger('click')
    await w.get('[data-testid="create-object-name"]').setValue('合同复核单')
    const defOptions = w.findAll('[data-testid="process-instance-def-select"] option')
    const v5Idx = defOptions.findIndex((o) => o.text().includes('process:review') && o.text().includes('@v5'))
    expect(v5Idx).toBeGreaterThanOrEqual(0)
    await w.get('[data-testid="process-instance-def-select"]').setValue(String(v5Idx))

    await w.get('[data-testid="create-object-modal"] form').trigger('submit')
    await flushPromises()

    expect(putBodies).toHaveLength(1)
    expect(putBodies[0].space_path).toBe('/review')
    expect(putBodies[0].process_def_id).toBe('process:review')
    expect(putBodies[0].process_def_version).toBe(5)
    expect(String(putBodies[0].content_markdown)).toContain('[[process_bind:process:review@5|')
  })

  it('QC-005 (REPLAY-VERSION): displays real v5 binding, requests v7 when available, and suppresses guessed upgrade when unavailable', async () => {
    const diffCalls: Array<{ target_def_version: number }> = []
    const api: ProcessReplayApi = {
      replayProcess: vi.fn().mockResolvedValue({
        state: 'approved',
        projections: [],
        spawn_record: {
          instance_id: 'process:review-29',
          rule_id: 'spawn_review',
          process_def_id: 'process:review',
          process_def_version: 5,
          manifest_digest: 'sha256:' + 'a'.repeat(64),
          origin: 'AUTO_EVENT_SPAWN',
          trigger_event_id: 'evt:1',
        },
      }),
      diffUpgradeProcess: vi.fn(async (_id, req) => {
        diffCalls.push({ target_def_version: req.target_def_version })
        return {
          changed_guards: [],
          changed_roles: [],
          changed_transitions: [],
          replay: {
            pinned: { process_def_version: 5, state: 'approved', projections: [] },
            target: { process_def_version: 7, state: 'approved_v7', projections: [] },
          },
        }
      }),
    }

    const wWithUpgrade = mount(ProcessInstanceReplayBar, {
      props: { entityId: 'process:review-29', latestDefVersion: 7, api },
      attachTo: document.body,
    })
    mounted.push(wWithUpgrade)
    await flushPromises()

    expect(wWithUpgrade.get('[data-testid="replay-pinned-version"]').text()).toContain('@v5')
    expect(wWithUpgrade.get('[data-testid="diff-upgrade-btn"]').text()).toContain('v7')
    await wWithUpgrade.get('[data-testid="diff-upgrade-btn"]').trigger('click')
    await flushPromises()
    expect(diffCalls).toEqual([{ target_def_version: 7 }])

    const wNoUpgrade = mount(ProcessInstanceReplayBar, {
      props: { entityId: 'process:review-29', api },
      attachTo: document.body,
    })
    mounted.push(wNoUpgrade)
    await flushPromises()
    expect(wNoUpgrade.get('[data-testid="replay-pinned-version"]').text()).toContain('@v5')
    expect(wNoUpgrade.find('[data-testid="diff-upgrade-btn"]').exists()).toBe(false)
  })

  it('QC-006 (REPLAY-SNAPSHOT): sends verified_snapshot_id snap-verified-1 from production replay mount', async () => {
    const replayCalls: ProcessReplayReq[] = []
    const api: ProcessReplayApi = {
      replayProcess: vi.fn(async (_id, req) => {
        replayCalls.push(req)
        return { state: 'approved', projections: [] }
      }),
      diffUpgradeProcess: vi.fn(),
    }

    const w = mount(ProcessInstanceReplayBar, {
      props: { entityId: 'process:review-29', autoLoad: false, api },
      attachTo: document.body,
    })
    mounted.push(w)

    const snapControl = w.get('[data-testid="replay-snapshot-select"]')
    await snapControl.setValue('snap-verified-1')
    await w.get('[data-testid="replay-run-btn"]').trigger('click')
    await flushPromises()

    expect(replayCalls).toHaveLength(1)
    expect(replayCalls[0].verified_snapshot_id).toBe('snap-verified-1')
  })

  it('QC-007 (REPLAY-CAUSAL): renders dimension, rule, and supporting claims while keeping article quotation prose identical across cuts', async () => {
    const api: ProcessReplayApi = {
      replayProcess: vi
        .fn()
        .mockResolvedValueOnce({
          state: 'approved',
          projections: [
            {
              instance_id: 'process:review-29',
              process_def_version: 5,
              dimension: 'legal',
              rule_id: 'legal_approval',
              event_id: 'evt:approval',
              prev_state_id: 'pending',
              next_state_id: 'approved',
              guard_truth: 'TRUE',
              supporting_claim_ids: ['claim:review-pass'],
            },
          ],
        })
        .mockResolvedValueOnce({
          state: 'pending',
          projections: [],
        }),
      diffUpgradeProcess: vi.fn(),
    }

    const host = mount(
      {
        components: { ProcessInstanceReplayBar },
        data: () => ({ api }),
        template: `
          <div>
            <ProcessInstanceReplayBar entity-id="process:review-29" :api="api" />
            <article data-testid="article-quote">经理人工报价：月租 4.8 万，免租期 15 天</article>
          </div>
        `,
      },
      { attachTo: document.body },
    )
    mounted.push(host)
    await flushPromises()

    const causalText = host.get('[data-testid="replay-projections"]').text()
    expect(causalText).toContain('legal')
    expect(causalText).toContain('legal_approval')
    expect(causalText).toContain('claim:review-pass')
    const quoteCut1 = host.get('[data-testid="article-quote"]').text()

    await host.get('[data-testid="known-at-preset-before"]').trigger('click')
    await flushPromises()
    expect(host.get('[data-testid="article-quote"]').text()).toBe(quoteCut1)
  })

  it('QC-008 (REPLAY-STALE-CUT): clears prior cut state when a new cut times out', async () => {
    const api: ProcessReplayApi = {
      replayProcess: vi
        .fn()
        .mockResolvedValueOnce({ state: 'approved-cut-A', projections: [] })
        .mockRejectedValueOnce(new Error('EVAL_TIMEOUT')),
      diffUpgradeProcess: vi.fn(),
    }

    const w = mount(ProcessInstanceReplayBar, {
      props: { entityId: 'process:review-29', api },
      attachTo: document.body,
    })
    mounted.push(w)
    await flushPromises()
    expect(w.get('[data-testid="replay-current-state"]').text()).toContain('approved-cut-A')

    await w.get('[data-testid="known-at-preset-before"]').trigger('click')
    await flushPromises()
    expect(w.get('[data-testid="replay-error"]').text()).toContain('EVAL_TIMEOUT')
    expect(w.get('[data-testid="replay-current-state"]').text()).not.toContain('approved-cut-A')
  })

  it('QC-009 (DELEGATION-LIFECYCLE): ignores delayed issuance after drawer close and does not populate reopened drawer', async () => {
    let finishIssue!: (val: IssuedDelegation) => void
    const api: DelegationApi = {
      listDelegations: vi.fn().mockResolvedValue({ delegations: [] }),
      createDelegation: vi.fn(
        () =>
          new Promise<IssuedDelegation>((resolve) => {
            finishIssue = resolve
          }),
      ),
      revokeDelegation: vi.fn(),
    }

    const w = mount(DelegationDrawer, {
      props: { open: true, ownerUserId: 'user:reviewer', activeDraftId: 'drf_01', api },
      attachTo: document.body,
    })
    mounted.push(w)
    await flushPromises()

    await w.get('[data-testid="delegation-issue-form"]').trigger('submit')
    await w.setProps({ open: false })

    finishIssue({
      token: 'erya_dlg_stale_secret',
      credential: {
        delegation_id: 'dlg_stale_closed',
        owner_user_id: 'user:reviewer',
        agent_id: 'agent:claude-desktop',
        scopes: ['draft:read'],
        draft_id: 'drf_01',
        created_at: '2026-12-26T00:00:00Z',
        expires_at: '2099-01-01T00:00:00Z',
      },
    })
    await flushPromises()
    expect(w.emitted('issued')).toBeUndefined()

    await w.setProps({ open: true })
    await flushPromises()
    expect(w.find('[data-testid="delegation-card-dlg_stale_closed"]').exists()).toBe(false)
    expect(w.find('[data-testid="issued-delegation-token"]').exists()).toBe(false)
  })

  it('QC-010 (DELEGATION-LIST-RACE): older GET cannot erase newly issued row or undo revoke', async () => {
    // Part A: delayed empty initial GET arrives after successful issuance
    let finishInitialList!: (val: { delegations: DelegationCredential[] }) => void
    const issuedCred: DelegationCredential = {
      delegation_id: 'dlg_race_new',
      owner_user_id: 'user:reviewer',
      agent_id: 'agent:claude-desktop',
      scopes: ['draft:read', 'draft:write'],
      draft_id: 'drf_race',
      created_at: '2026-12-26T00:00:00Z',
      expires_at: '2099-01-01T00:00:00Z',
    }
    const apiIssueRace: DelegationApi = {
      listDelegations: vi.fn(
        () =>
          new Promise<{ delegations: DelegationCredential[] }>((resolve) => {
            finishInitialList = resolve
          }),
      ),
      createDelegation: vi.fn().mockResolvedValue({ token: 'erya_dlg_tok', credential: issuedCred }),
      revokeDelegation: vi.fn(),
    }

    const w1 = mount(DelegationDrawer, {
      props: { open: true, ownerUserId: 'user:reviewer', activeDraftId: 'drf_race', api: apiIssueRace },
      attachTo: document.body,
    })
    mounted.push(w1)

    await w1.get('[data-testid="delegation-issue-form"]').trigger('submit')
    await flushPromises()
    finishInitialList({ delegations: [] })
    await flushPromises()
    expect(w1.find('[data-testid="delegation-card-dlg_race_new"]').exists()).toBe(true)
    expect(w1.find('[data-testid="delegation-revoke-dlg_race_new"]').exists()).toBe(true)

    // Part B: delayed pre-revoke GET arrives after successful revoke
    let finishPreRevokeList!: (val: { delegations: DelegationCredential[] }) => void
    const activeRow: DelegationCredential = {
      delegation_id: 'dlg_race_rev',
      owner_user_id: 'user:reviewer',
      agent_id: 'agent:claude-desktop',
      scopes: ['draft:read'],
      draft_id: 'drf_race',
      created_at: '2026-12-26T00:00:00Z',
      expires_at: '2099-01-01T00:00:00Z',
    }
    const apiRevokeRace: DelegationApi = {
      listDelegations: vi
        .fn()
        .mockResolvedValueOnce({ delegations: [activeRow] })
        .mockImplementationOnce(
          () =>
            new Promise((resolve) => {
              finishPreRevokeList = resolve
            }),
        ),
      createDelegation: vi.fn(),
      revokeDelegation: vi.fn().mockResolvedValue({
        ...activeRow,
        revoked_at: '2026-12-26T01:00:00Z',
      }),
    }

    const w2 = mount(DelegationDrawer, {
      props: { open: true, ownerUserId: 'user:reviewer', activeDraftId: 'drf_race', api: apiRevokeRace },
      attachTo: document.body,
    })
    mounted.push(w2)
    await flushPromises()
    await w2.get('[data-testid="delegation-revoke-dlg_race_rev"]').trigger('click')
    await flushPromises()
    finishPreRevokeList?.({ delegations: [activeRow] })
    await flushPromises()
    expect(w2.get('[data-testid="delegation-status-dlg_race_rev"]').text()).toBe('已吊销')
  })

  it('QC-011 (DELEGATION-EXPIRY): counts only strictly future unrevoked credentials as active', async () => {
    vi.useFakeTimers()
    try {
      vi.setSystemTime(new Date('2026-06-01T12:00:00.000Z'))
      const rows: DelegationCredential[] = [
        {
          delegation_id: 'dlg_before',
          owner_user_id: 'user:reviewer',
          agent_id: 'agent:a',
          scopes: ['draft:read'],
          draft_id: 'drf_1',
          created_at: '2026-06-01T00:00:00Z',
          expires_at: '2026-06-01T11:59:59.999Z',
        },
        {
          delegation_id: 'dlg_exact',
          owner_user_id: 'user:reviewer',
          agent_id: 'agent:b',
          scopes: ['draft:read'],
          draft_id: 'drf_1',
          created_at: '2026-06-01T00:00:00Z',
          expires_at: '2026-06-01T12:00:00.000Z',
        },
        {
          delegation_id: 'dlg_after',
          owner_user_id: 'user:reviewer',
          agent_id: 'agent:c',
          scopes: ['draft:read'],
          draft_id: 'drf_1',
          created_at: '2026-06-01T00:00:00Z',
          expires_at: '2026-06-01T12:00:00.001Z',
        },
      ]
      const api: DelegationApi = {
        listDelegations: async () => ({ delegations: rows }),
        createDelegation: vi.fn(),
        revokeDelegation: vi.fn(),
      }
      const w = mount(DelegationDrawer, {
        props: { open: true, ownerUserId: 'user:reviewer', api },
        attachTo: document.body,
      })
      mounted.push(w)
      await flushPromises()

      expect(w.get('[data-testid="delegation-count-header"]').text()).toContain('生效 1 / 共 3')
      expect(w.get('[data-testid="delegation-status-dlg_before"]').text()).toBe('已过期')
      expect(w.get('[data-testid="delegation-status-dlg_exact"]').text()).toBe('已过期')
      expect(w.find('[data-testid="delegation-revoke-dlg_after"]').exists()).toBe(true)
    } finally {
      vi.useRealTimers()
    }
  })
})
