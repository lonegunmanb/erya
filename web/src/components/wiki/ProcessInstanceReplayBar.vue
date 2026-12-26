<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import {
  describeCoverageProofGaps,
  guardTruthLabel,
  HttpStage7Api,
  spawnBasisStatusLabel,
  type ProcessDiffUpgradeResp,
  type ProcessReplayApi,
  type ProcessReplayResp,
} from '../../api/stage7'

export interface KnownAtPreset {
  id: string
  label: string
  effectiveAt?: string
  knownAt: string
}

export interface VerifiedSnapshotOption {
  id: string
  label: string
}

const props = withDefaults(
  defineProps<{
    entityId: string
    processDefLabel?: string
    pinnedDefVersion?: number
    latestDefVersion?: number
    initialEffectiveAt?: string
    initialKnownAt?: string
    knownAtPresets?: KnownAtPreset[]
    verifiedSnapshots?: VerifiedSnapshotOption[]
    api?: ProcessReplayApi
    autoLoad?: boolean
  }>(),
  {
    processDefLabel: '',
    pinnedDefVersion: undefined,
    latestDefVersion: undefined,
    initialEffectiveAt: '',
    initialKnownAt: '',
    knownAtPresets: undefined,
    verifiedSnapshots: () => [],
    autoLoad: true,
  },
)

const emit = defineEmits<{
  (e: 'replayed', resp: ProcessReplayResp): void
  (e: 'diff-loaded', resp: ProcessDiffUpgradeResp): void
}>()

const fallbackApi = new HttpStage7Api()
const apiClient = computed<ProcessReplayApi>(() => props.api ?? fallbackApi)

function defaultViewingTimestamp(): string {
  return new Date().toISOString().replace(/\.\d{3}Z$/, 'Z')
}

function buildDefaultPresets(anchorIso: string): KnownAtPreset[] {
  const anchorMs = Date.parse(anchorIso)
  const baseMs = Number.isFinite(anchorMs) ? anchorMs : Date.now()
  const iso = (ms: number) => new Date(ms).toISOString().replace(/\.\d{3}Z$/, 'Z')
  return [
    {
      id: 'before',
      label: '24 小时前',
      effectiveAt: iso(baseMs - 86_400_000),
      knownAt: iso(baseMs - 86_400_000),
    },
    {
      id: 'reported',
      label: '1 小时前',
      effectiveAt: iso(baseMs - 3_600_000),
      knownAt: iso(baseMs - 3_600_000),
    },
    {
      id: 'corrected',
      label: '当前切面',
      effectiveAt: iso(baseMs),
      knownAt: iso(baseMs),
    },
  ]
}

const initialAnchor = props.initialKnownAt || props.initialEffectiveAt || defaultViewingTimestamp()
const effectivePresets = computed<KnownAtPreset[]>(() =>
  props.knownAtPresets && props.knownAtPresets.length > 0
    ? props.knownAtPresets
    : buildDefaultPresets(initialAnchor),
)

const effectiveAt = ref(props.initialEffectiveAt || initialAnchor)
const knownAt = ref(props.initialKnownAt || initialAnchor)
const verifiedSnapshotId = ref('')
const activePresetId = ref(
  effectivePresets.value[effectivePresets.value.length - 1]?.id ?? '',
)

const replayLoading = ref(false)
const replayError = ref('')
const replayResult = ref<ProcessReplayResp | null>(null)
const replayResultCut = ref<{ effectiveAt: string; knownAt: string } | null>(null)
const showSpawnTrace = ref(false)

const diffLoading = ref(false)
const diffError = ref('')
const diffResult = ref<ProcessDiffUpgradeResp | null>(null)

let replaySeq = 0
let diffSeq = 0
let replayController: AbortController | null = null
let diffController: AbortController | null = null

const effectivePinnedVersion = computed<number | undefined>(() => {
  const fromSpawn = replayResult.value?.spawn_record?.process_def_version
  if (typeof fromSpawn === 'number' && fromSpawn > 0) {
    return fromSpawn
  }
  const fromProj = replayResult.value?.projections?.find(
    (p) => typeof p.process_def_version === 'number' && p.process_def_version > 0,
  )?.process_def_version
  if (typeof fromProj === 'number' && fromProj > 0) {
    return fromProj
  }
  if (typeof props.pinnedDefVersion === 'number' && props.pinnedDefVersion > 0) {
    return props.pinnedDefVersion
  }
  return undefined
})

const effectiveProcessDefLabel = computed(
  () =>
    replayResult.value?.spawn_record?.process_def_id ||
    replayResult.value?.projections?.[0]?.process_def_id ||
    props.processDefLabel ||
    '过程定义',
)

const validUpgradeTarget = computed<number | undefined>(() => {
  if (
    typeof effectivePinnedVersion.value === 'number' &&
    typeof props.latestDefVersion === 'number' &&
    props.latestDefVersion > effectivePinnedVersion.value
  ) {
    return props.latestDefVersion
  }
  return undefined
})

const hasUpgradeAvailable = computed(() => validUpgradeTarget.value !== undefined)

const coverageGaps = computed(() => {
  const resp = replayResult.value
  if (!resp) {
    return []
  }
  if (!resp.coverage_proof && !resp.input_coverage) {
    return []
  }
  const gaps = resp.coverage_proof ? describeCoverageProofGaps(resp.coverage_proof) : []
  if (gaps.length > 0) {
    return gaps
  }
  if (resp.input_coverage && !resp.input_coverage.complete) {
    return [resp.input_coverage.reason || '覆盖证明不完整']
  }
  return []
})

const hasIncompleteCoverage = computed(() => coverageGaps.value.length > 0)

const isNeedsVerification = computed(
  () => replayResult.value?.spawn_basis_status === 'NEEDS_VERIFICATION',
)

const currentStateText = computed(() => {
  if (replayLoading.value) {
    return '回放计算中…'
  }
  if (replayError.value && !replayResult.value) {
    return '回放失败（无当前切面结果）'
  }
  return replayResult.value?.state || '未回放'
})

async function runReplay(): Promise<void> {
  if (!props.entityId.trim()) {
    return
  }
  replayController?.abort()
  const controller = new AbortController()
  replayController = controller
  const seq = ++replaySeq
  // Clear prior cut result so a failed new cut never attributes the old state as current (QC-008).
  replayResult.value = null
  replayResultCut.value = null
  replayLoading.value = true
  replayError.value = ''

  const requestedEffectiveAt = effectiveAt.value.trim()
  const requestedKnownAt = knownAt.value.trim()
  const snapshotId = verifiedSnapshotId.value.trim()

  try {
    const resp = await apiClient.value.replayProcess(
      props.entityId,
      {
        effective_at: requestedEffectiveAt,
        known_at: requestedKnownAt,
        verified_snapshot_id: snapshotId || undefined,
      },
      { signal: controller.signal },
    )
    if (seq !== replaySeq || controller.signal.aborted) {
      return
    }
    replayResult.value = resp
    replayResultCut.value = { effectiveAt: requestedEffectiveAt, knownAt: requestedKnownAt }
    emit('replayed', resp)
  } catch (error) {
    if ((error as { name?: string } | null)?.name === 'AbortError' || seq !== replaySeq) {
      return
    }
    replayResult.value = null
    replayResultCut.value = null
    replayError.value =
      error instanceof Error && error.message ? error.message : '双时态回放请求失败'
  } finally {
    if (seq === replaySeq) {
      replayLoading.value = false
      if (replayController === controller) {
        replayController = null
      }
    }
  }
}

async function selectPreset(preset: KnownAtPreset): Promise<void> {
  activePresetId.value = preset.id
  if (preset.effectiveAt) {
    effectiveAt.value = preset.effectiveAt
  }
  knownAt.value = preset.knownAt
  await runReplay()
}

async function runDiffUpgrade(): Promise<void> {
  const targetVer = validUpgradeTarget.value
  if (!props.entityId.trim() || targetVer === undefined) {
    return
  }
  diffController?.abort()
  const controller = new AbortController()
  diffController = controller
  const seq = ++diffSeq
  diffLoading.value = true
  diffError.value = ''

  try {
    const resp = await apiClient.value.diffUpgradeProcess(
      props.entityId,
      {
        target_def_version: targetVer,
        effective_at: effectiveAt.value.trim(),
        known_at: knownAt.value.trim(),
      },
      { signal: controller.signal },
    )
    if (seq !== diffSeq || controller.signal.aborted) {
      return
    }
    diffResult.value = resp
    emit('diff-loaded', resp)
  } catch (error) {
    if ((error as { name?: string } | null)?.name === 'AbortError' || seq !== diffSeq) {
      return
    }
    diffError.value =
      error instanceof Error && error.message ? error.message : '升级版本对比失败'
  } finally {
    if (seq === diffSeq) {
      diffLoading.value = false
      if (diffController === controller) {
        diffController = null
      }
    }
  }
}

watch(
  () => props.entityId,
  () => {
    replayResult.value = null
    replayResultCut.value = null
    diffResult.value = null
    replayError.value = ''
    diffError.value = ''
    showSpawnTrace.value = false
    if (props.autoLoad && props.entityId.trim()) {
      void runReplay()
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  replayController?.abort()
  diffController?.abort()
  replayController = null
  diffController = null
})
</script>

<template>
  <section
    class="replay-bar"
    aria-label="过程实例双时态回放与版本对比"
    data-testid="process-instance-replay-bar"
  >
    <!-- SpawnBasisStatus Amber Pause Banner (CE-21) -->
    <div
      v-if="isNeedsVerification"
      class="basis-banner basis-banner--amber"
      role="status"
      data-testid="spawn-basis-needs-verification"
    >
      <div class="basis-banner__copy">
        <strong>⚠ {{ spawnBasisStatusLabel(replayResult?.spawn_basis_status) }}</strong>
        <span>
          原始触发依据已变更或撤回；系统仅重算自动推导状态并暂停自动推进，人工报价与议价正文记录完整保留。
        </span>
      </div>
      <button
        type="button"
        class="btn-amber"
        data-testid="toggle-spawn-trace"
        @click="showSpawnTrace = !showSpawnTrace"
      >
        {{ showSpawnTrace ? '收起触发溯源' : '查看触发溯源' }}
      </button>
    </div>

    <div
      v-else-if="replayResult?.spawn_basis_status"
      class="basis-strip"
      data-testid="spawn-basis-strip"
    >
      <span class="basis-pill">
        {{ spawnBasisStatusLabel(replayResult.spawn_basis_status) }}
      </span>
      <button
        v-if="replayResult.spawn_record"
        type="button"
        class="btn-link"
        data-testid="toggle-spawn-trace"
        @click="showSpawnTrace = !showSpawnTrace"
      >
        {{ showSpawnTrace ? '收起建单记录' : '查看建单记录' }}
      </button>
    </div>

    <!-- Immutable SpawnRecord Provenance Details -->
    <div
      v-if="showSpawnTrace && replayResult?.spawn_record"
      class="spawn-trace"
      data-testid="spawn-record-trace"
    >
      <div class="spawn-trace__row">
        <span>触发事件：<code>{{ replayResult.spawn_record.trigger_event_id }}</code></span>
        <span>建单规则：<code>{{ replayResult.spawn_record.rule_id }}</code></span>
        <span>
          锁定定义：<code>{{ replayResult.spawn_record.process_def_id }}@v{{ replayResult.spawn_record.process_def_version }}</code>
        </span>
        <span v-if="replayResult.spawn_record.init_state_id">
          初始态：<code>{{ replayResult.spawn_record.init_state_id }}</code>
        </span>
      </div>
      <div v-if="replayResult.spawn_record.normalized_business_key" class="spawn-trace__key">
        业务主键：<code>{{ replayResult.spawn_record.normalized_business_key }}</code>
      </div>
    </div>

    <!-- Top Status & Version Comparison Strip -->
    <div class="replay-header">
      <div class="replay-header__left">
        <span class="state-pill" data-testid="replay-current-state">
          当前状态：{{ currentStateText }}
        </span>
        <span class="ver-pill" data-testid="replay-pinned-version">
          ▣ {{ effectiveProcessDefLabel }}
          <template v-if="effectivePinnedVersion !== undefined">
            @v{{ effectivePinnedVersion }}
          </template>
        </span>
        <span v-if="replayResultCut" class="readonly-pill tabular" data-testid="replay-result-cut">
          切面：{{ replayResultCut.effectiveAt }} / {{ replayResultCut.knownAt }}
        </span>
        <span class="readonly-pill">仅只读回放 · 零建单副作用</span>
      </div>
      <div class="replay-header__right">
        <button
          v-if="hasUpgradeAvailable && validUpgradeTarget !== undefined"
          type="button"
          class="btn-sm"
          :disabled="diffLoading"
          data-testid="diff-upgrade-btn"
          @click="runDiffUpgrade"
        >
          {{ diffLoading ? '对比中…' : `对比升级到 v${validUpgradeTarget}` }}
        </button>
      </div>
    </div>

    <!-- Bitemporal Controls: effective_at x known_at -->
    <div class="temporal-controls">
      <div class="preset-row" role="group" aria-label="知识截止预设切面">
        <span class="ctrl-lbl">知识截止切面：</span>
        <button
          v-for="preset in effectivePresets"
          :key="preset.id"
          type="button"
          class="t-step"
          :class="{ 'is-active': activePresetId === preset.id }"
          :data-testid="`known-at-preset-${preset.id}`"
          @click="selectPreset(preset)"
        >
          {{ preset.label }}
        </button>
      </div>

      <div class="cut-inputs">
        <label class="cut-field">
          <span class="ctrl-lbl">业务有效时间 (effective_at)</span>
          <input
            v-model="effectiveAt"
            class="t-input mono tabular"
            type="text"
            data-testid="replay-effective-at-input"
          />
        </label>
        <label class="cut-field">
          <span class="ctrl-lbl">知识截止时间 (known_at)</span>
          <input
            v-model="knownAt"
            class="t-input mono tabular"
            type="text"
            data-testid="replay-known-at-input"
          />
        </label>
        <label class="cut-field">
          <span class="ctrl-lbl">已验证快照 (verified_snapshot_id)</span>
          <select
            v-if="verifiedSnapshots.length > 0"
            v-model="verifiedSnapshotId"
            class="t-select mono"
            data-testid="replay-snapshot-select"
          >
            <option value="">不使用快照</option>
            <option v-for="snap in verifiedSnapshots" :key="snap.id" :value="snap.id">
              {{ snap.label }}
            </option>
          </select>
          <input
            v-else
            v-model="verifiedSnapshotId"
            class="t-input mono"
            type="text"
            placeholder="可选：输入快照 ID（如 snap-verified-1）"
            data-testid="replay-snapshot-select"
          />
        </label>
        <button
          type="button"
          class="btn-primary"
          :disabled="replayLoading"
          data-testid="replay-run-btn"
          @click="runReplay"
        >
          {{ replayLoading ? '回放中…' : '执行回放' }}
        </button>
      </div>
    </div>

    <!-- CoverageProof Fail-Closed Warning (CE-13) -->
    <div
      v-if="hasIncompleteCoverage"
      class="coverage-warn"
      role="alert"
      data-testid="coverage-incomplete-warning"
    >
      <strong>⚠ 无法断言未发生：</strong>
      <span>{{ coverageGaps.join(' / ') }}</span>
    </div>

    <p v-if="replayError" class="err-box" role="alert" data-testid="replay-error">
      {{ replayError }}
    </p>

    <!-- Transition Projections & Causal Evidence Chain (QC-007) -->
    <div
      v-if="replayResult && replayResult.projections.length > 0"
      class="projections-list"
      data-testid="replay-projections"
    >
      <div class="sec-kicker">因果迁移依据链 ({{ replayResult.projections.length }})</div>
      <div
        v-for="(proj, idx) in replayResult.projections"
        :key="`${proj.rule_id}-${proj.event_id}-${idx}`"
        class="proj-item"
        :data-testid="`replay-projection-${idx}`"
      >
        <div class="proj-item__main">
          <span v-if="proj.dimension" class="dim-badge mono">维度: {{ proj.dimension }}</span>
          <span class="mono">
            {{ proj.prev_state_id || '?' }} → {{ proj.next_state_id || '?' }}
          </span>
          <span class="proj-event mono">⚡ {{ proj.event_id }}</span>
          <span v-if="proj.rule_id" class="proj-rule mono">规则: {{ proj.rule_id }}</span>
          <span class="truth-badge" :class="`is-${(proj.guard_truth || 'UNKNOWN').toLowerCase()}`">
            {{ guardTruthLabel(proj.guard_truth) }}
          </span>
        </div>
        <div
          v-if="proj.supporting_claim_ids && proj.supporting_claim_ids.length > 0"
          class="proj-claims mono"
        >
          支持声明：{{ proj.supporting_claim_ids.join(', ') }}
        </div>
      </div>
    </div>

    <!-- Held Candidates / Disputed Roots -->
    <div
      v-if="replayResult && (replayResult.held_candidates?.length || replayResult.disputed_root_obs_ids?.length)"
      class="held-strip"
      data-testid="replay-held-strip"
    >
      <span v-if="replayResult.held_candidates?.length">
        挂起候选迁移：<code>{{ replayResult.held_candidates.join(', ') }}</code>
      </span>
      <span v-if="replayResult.disputed_root_obs_ids?.length">
        争议原始依据：<code>{{ replayResult.disputed_root_obs_ids.join(', ') }}</code>
      </span>
    </div>

    <!-- Diff-Upgrade Comparison Panel -->
    <p v-if="diffError" class="err-box" role="alert" data-testid="diff-upgrade-error">
      {{ diffError }}
    </p>
    <div
      v-if="diffResult"
      class="diff-panel"
      data-testid="diff-upgrade-panel"
    >
      <div class="diff-panel__hd">
        <strong>
          语义升级对比：v{{ effectivePinnedVersion ?? '?' }} → v{{ validUpgradeTarget ?? '?' }}
        </strong>
        <button type="button" class="btn-link" @click="diffResult = null">关闭对比</button>
      </div>
      <div class="diff-sides">
        <div class="diff-side" data-testid="diff-pinned-side">
          <div class="diff-side__lbl">
            当前锁定版 (v{{ diffResult.replay.pinned?.process_def_version ?? effectivePinnedVersion ?? '?' }})
          </div>
          <div class="diff-side__state">{{ diffResult.replay.pinned?.state || '—' }}</div>
        </div>
        <div class="diff-side diff-side--target" data-testid="diff-target-side">
          <div class="diff-side__lbl">
            目标升级版 (v{{ diffResult.replay.target?.process_def_version ?? validUpgradeTarget ?? '?' }})
          </div>
          <div class="diff-side__state">{{ diffResult.replay.target?.state || '—' }}</div>
        </div>
      </div>
      <div v-if="diffResult.changed_guards.length > 0" class="diff-changes" data-testid="diff-changed-guards">
        <span>变更守卫：</span>
        <code v-for="g in diffResult.changed_guards" :key="g.id">
          {{ g.id }} (v{{ g.old_version }} → v{{ g.new_version }})
        </code>
      </div>
      <div v-if="diffResult.changed_transitions.length > 0" class="diff-changes" data-testid="diff-changed-transitions">
        <span>变更迁移：</span>
        <code v-for="(tr, idx) in diffResult.changed_transitions" :key="tr.id || idx">
          {{ tr.id || tr.old_id }} [{{ tr.change }}]
        </code>
      </div>
    </div>
  </section>
</template>

<style scoped>
.replay-bar {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px 14px;
  margin-bottom: 12px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-surface);
}

.basis-banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 8px 12px;
  border: 1px solid var(--erya-signal-amber);
  background: var(--erya-signal-amber-tint);
  font-size: 12px;
}

.basis-banner__copy {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.basis-banner__copy strong {
  color: #dfb564;
}

.basis-strip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.basis-pill {
  padding: 2px 8px;
  border: 1px solid var(--erya-signal-sage);
  background: var(--erya-signal-sage-tint);
  color: #7ec4a7;
  font-size: 11px;
  font-weight: 700;
}

.spawn-trace {
  padding: 8px 10px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  font-size: 11.5px;
  color: var(--erya-text-secondary);
}

.spawn-trace__row {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
}

.spawn-trace__key {
  margin-top: 4px;
}

.replay-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
}

.replay-header__left {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.state-pill {
  padding: 2px 8px;
  border: 1px solid var(--erya-signal-ice);
  background: var(--erya-signal-ice-tint);
  color: var(--erya-text-primary);
  font-size: 12px;
  font-weight: 700;
}

.ver-pill,
.readonly-pill {
  padding: 2px 7px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-inset);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  color: #8db4d6;
}

.readonly-pill {
  color: var(--erya-text-muted);
}

.temporal-controls {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 8px 10px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
}

.preset-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.ctrl-lbl {
  font-size: 11px;
  font-weight: 600;
  color: var(--erya-text-muted);
}

.t-step {
  height: 24px;
  padding: 0 8px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-surface);
  color: var(--erya-text-secondary);
  font-size: 11px;
  font-weight: 600;
}

.t-step.is-active {
  border-color: #8db4d6;
  background: var(--erya-signal-ice-tint);
  color: #8db4d6;
}

.cut-inputs {
  display: flex;
  align-items: flex-end;
  flex-wrap: wrap;
  gap: 8px;
}

.cut-field {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.t-input,
.t-select {
  height: 26px;
  padding: 0 8px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-surface);
  color: var(--erya-text-primary);
  font-size: 11.5px;
}

.mono {
  font-family: var(--erya-font-mono);
}

.coverage-warn {
  padding: 7px 10px;
  border: 1px solid var(--erya-signal-amber);
  background: var(--erya-signal-amber-tint);
  color: #dfb564;
  font-size: 12px;
}

.projections-list {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.sec-kicker {
  font-family: var(--erya-font-mono);
  font-size: 10.5px;
  font-weight: 700;
  color: var(--erya-text-muted);
}

.proj-item {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 6px 8px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-elevated);
  font-size: 11.5px;
}

.proj-item__main {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.dim-badge {
  padding: 1px 6px;
  border: 1px solid var(--erya-signal-ice);
  background: var(--erya-signal-ice-tint);
  color: #8db4d6;
  font-size: 10.5px;
  font-weight: 700;
}

.proj-rule {
  color: var(--erya-text-secondary);
}

.proj-claims {
  font-size: 11px;
  color: var(--erya-text-muted);
}

.proj-event {
  color: var(--erya-text-secondary);
}

.truth-badge {
  margin-left: auto;
  padding: 1px 6px;
  border: 1px solid var(--erya-border-strong);
  font-size: 11px;
  font-weight: 700;
}

.truth-badge.is-true {
  border-color: var(--erya-signal-sage);
  background: var(--erya-signal-sage-tint);
  color: #7ec4a7;
}

.truth-badge.is-false {
  border-color: var(--erya-neutral-slate);
  color: var(--erya-text-muted);
}

.truth-badge.is-unknown,
.truth-badge.is-contested {
  border-color: var(--erya-signal-amber);
  background: var(--erya-signal-amber-tint);
  color: #dfb564;
}

.held-strip {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
  font-size: 11.5px;
  color: #dfb564;
}

.diff-panel {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px;
  border: 1px solid var(--erya-signal-ice);
  background: var(--erya-bg-elevated);
}

.diff-panel__hd {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 12px;
}

.diff-sides {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 8px;
}

.diff-side {
  padding: 8px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-inset);
}

.diff-side--target {
  border-color: var(--erya-signal-ice);
}

.diff-side__lbl {
  font-family: var(--erya-font-mono);
  font-size: 11px;
  color: var(--erya-text-muted);
}

.diff-side__state {
  margin-top: 4px;
  font-size: 13px;
  font-weight: 700;
  color: var(--erya-text-primary);
}

.diff-changes {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  font-size: 11.5px;
  color: var(--erya-text-secondary);
}

.err-box {
  margin: 0;
  padding: 7px 10px;
  border-left: 3px solid var(--erya-signal-crimson);
  background: var(--erya-signal-crimson-tint);
  color: #df7b7e;
  font-size: 12px;
}

.btn-sm,
.btn-amber,
.btn-primary {
  height: 26px;
  padding: 0 10px;
  font-size: 11.5px;
  font-weight: 600;
}

.btn-sm {
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
}

.btn-amber {
  border: 1px solid var(--erya-signal-amber);
  background: var(--erya-signal-amber-tint);
  color: #dfb564;
}

.btn-primary {
  border: 1px solid #7ec4a7;
  background: var(--erya-signal-sage);
  color: #ecfdf5;
}

.btn-link {
  border: none;
  background: transparent;
  color: #8db4d6;
  font-size: 11.5px;
  font-weight: 600;
  padding: 0;
}
</style>
