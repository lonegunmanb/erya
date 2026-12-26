<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  spawnDriftReasonLabel,
  spawnEffectKindLabel,
  type SemanticManifestSummary,
  type SpawnProposalDriftDetails,
  type SpawnProposalEffect,
  type SpawnProposalPreviewResp,
  type SpawnProposalSummary,
} from '../../api/stage7'

const props = withDefaults(
  defineProps<{
    proposalId?: string
    preview?: SpawnProposalPreviewResp | null
    drift?: SpawnProposalDriftDetails | null
    manifestSummary?: SemanticManifestSummary | null
    busy?: boolean
    canApprove?: boolean
    error?: string
    repreviewedDigest?: string | null
  }>(),
  {
    proposalId: '',
    preview: null,
    drift: null,
    manifestSummary: null,
    busy: false,
    canApprove: true,
    error: '',
    repreviewedDigest: undefined,
  },
)

const emit = defineEmits<{
  'approve-direct': [payload: { proposalId: string; previewDigest?: string }]
  repreview: [proposalId: string]
  'confirm-drifted': [
    payload: {
      proposalId: string
      previewDigest: string
      confirmedSummary: SpawnProposalSummary
    },
  ]
  dismiss: []
}>()

const reconfirmedDigest = ref('')

const resolvedProposalId = computed(
  () => props.drift?.proposal_id || props.preview?.proposal_id || props.proposalId || '',
)

const hasDrift = computed(() => props.drift !== null && props.drift !== undefined)

const isReconfirmed = computed(() => {
  if (!hasDrift.value || !props.drift) return false
  const digest = props.drift.fresh_preview_digest.trim()
  if (digest === '') return false
  if (props.repreviewedDigest !== undefined) {
    return (props.repreviewedDigest ?? '').trim() === digest
  }
  return reconfirmedDigest.value === digest
})

const directApproveDisabled = computed(() => props.busy || !props.canApprove || hasDrift.value)

const confirmDriftedDisabled = computed(
  () => props.busy || !props.canApprove || !isReconfirmed.value || !props.drift,
)

watch(
  () => `${props.drift?.fresh_preview_digest ?? ''}|${resolvedProposalId.value}`,
  () => {
    reconfirmedDigest.value = ''
  },
)

function policyBadgeText(summary: SpawnProposalSummary): string {
  if (summary.strict_no_auto_spawn) {
    return '严格模式（仅录入，不自动建单）'
  }
  if (!summary.policy_allowed) {
    return summary.policy_reason === 'SPACE_AUTO_SPAWN_DISABLED'
      ? '本目录已禁用自动建单'
      : summary.policy_reason === 'PROCESS_DEF_AUTO_SPAWN_DISABLED'
        ? '目标过程定义已禁用自动建单'
        : '策略禁止自动建单'
  }
  return '允许按规则自动建单'
}

function effectHeadline(effect: SpawnProposalEffect): string {
  const kind = spawnEffectKindLabel(effect.effect_kind)
  if (effect.target_instance_id) {
    return `${kind} · ${effect.target_instance_id}`
  }
  if (effect.init_state_id) {
    return `${kind}（初态：${effect.init_state_id}）`
  }
  if (effect.candidate_instance_ids && effect.candidate_instance_ids.length > 0) {
    return `${kind}（候选：${effect.candidate_instance_ids.join(', ')}）`
  }
  return kind
}

function onDirectApprove(): void {
  if (directApproveDisabled.value) return
  emit('approve-direct', {
    proposalId: resolvedProposalId.value,
    previewDigest: props.preview?.preview_digest,
  })
}

function onRepreviewConfirm(): void {
  if (!props.drift || props.busy) return
  if (props.repreviewedDigest === undefined) {
    const digest = props.drift.fresh_preview_digest.trim()
    if (digest !== '') {
      reconfirmedDigest.value = digest
    }
  } else {
    reconfirmedDigest.value = ''
  }
  emit('repreview', resolvedProposalId.value)
}

function onConfirmDriftedApprove(): void {
  if (confirmDriftedDisabled.value || !props.drift) return
  emit('confirm-drifted', {
    proposalId: resolvedProposalId.value,
    previewDigest: props.drift.fresh_preview_digest,
    confirmedSummary: props.drift.after,
  })
}
</script>

<template>
  <section
    v-if="preview || drift || manifestSummary"
    class="spawn-review-card"
    data-testid="spawn-drift-review-card"
    aria-label="自动建单与清单影响核验"
  >
    <header class="spawn-review-card__header">
      <div class="spawn-review-card__title-group">
        <span class="spawn-review-card__tag">⚡ 过程建单与语义清单核验</span>
        <span v-if="resolvedProposalId" class="spawn-review-card__id">
          {{ resolvedProposalId }}
        </span>
      </div>
      <button
        type="button"
        class="spawn-review-card__dismiss"
        data-testid="spawn-card-dismiss"
        aria-label="收起核验卡片"
        @click="$emit('dismiss')"
      >
        ✕
      </button>
    </header>

    <!-- 1. 409 SPAWN_PROPOSAL_DRIFTED Dual-Column Re-Verification -->
    <div v-if="drift" class="spawn-drift" data-testid="spawn-drift-comparison" role="alert">
      <p class="spawn-drift__banner" data-testid="spawn-drift-banner">
        ⚠ 审批目标已变化（409 漂移拦截），原直接批准按钮已禁用，请核对双栏差异并重新预览确认。
      </p>

      <div class="spawn-drift__columns">
        <div class="spawn-drift__col spawn-drift__col--before" data-testid="spawn-drift-before">
          <h4>原预览效果</h4>
          <p class="spawn-drift__policy">{{ policyBadgeText(drift.before) }}</p>
          <p v-if="drift.before.effects.length === 0" class="spawn-drift__empty">
            无自动建单动作
          </p>
          <ul v-else class="spawn-effect-list">
            <li
              v-for="(eff, idx) in drift.before.effects"
              :key="`before-${eff.rule_id}-${idx}`"
              class="spawn-effect-item"
            >
              <span class="spawn-effect-item__headline">{{ effectHeadline(eff) }}</span>
              <span class="spawn-effect-item__meta">
                {{ eff.process_def_id }}@v{{ eff.process_def_version }}
                <template v-if="eff.normalized_business_key">
                  · #key: {{ eff.normalized_business_key }}
                </template>
              </span>
            </li>
          </ul>
        </div>

        <div class="spawn-drift__col spawn-drift__col--after" data-testid="spawn-drift-after">
          <h4>当前实时效果</h4>
          <p class="spawn-drift__policy">{{ policyBadgeText(drift.after) }}</p>
          <p v-if="drift.after.effects.length === 0" class="spawn-drift__empty">
            无自动建单动作
          </p>
          <ul v-else class="spawn-effect-list">
            <li
              v-for="(eff, idx) in drift.after.effects"
              :key="`after-${eff.rule_id}-${idx}`"
              class="spawn-effect-item"
            >
              <span class="spawn-effect-item__headline">{{ effectHeadline(eff) }}</span>
              <span class="spawn-effect-item__meta">
                {{ eff.process_def_id }}@v{{ eff.process_def_version }}
                <template v-if="eff.normalized_business_key">
                  · #key: {{ eff.normalized_business_key }}
                </template>
              </span>
            </li>
          </ul>
        </div>
      </div>

      <ul v-if="drift.drifts.length > 0" class="spawn-drift__reasons" data-testid="spawn-drift-reasons">
        <li v-for="(item, idx) in drift.drifts" :key="`${item.rule_id}-${idx}`">
          {{ spawnDriftReasonLabel(item.reason) }}
          <template v-if="item.process_def_id">
            （{{ item.process_def_id }} / {{ item.rule_id }}）
          </template>
        </li>
      </ul>

      <div class="spawn-review-card__actions">
        <button
          type="button"
          class="spawn-btn spawn-btn--ghost"
          data-testid="spawn-direct-approve-btn"
          :disabled="directApproveDisabled"
          @click="onDirectApprove"
        >
          原直接批准（已禁用）
        </button>
        <button
          type="button"
          class="spawn-btn spawn-btn--amber"
          data-testid="spawn-repreview-confirm-btn"
          :disabled="busy"
          @click="onRepreviewConfirm"
        >
          {{ isReconfirmed ? '✓ 已重新预览并确认最新效果' : '重新预览并确认最新效果' }}
        </button>
        <button
          type="button"
          class="spawn-btn spawn-btn--primary"
          data-testid="spawn-confirm-drifted-approve-btn"
          :disabled="confirmDriftedDisabled"
          @click="onConfirmDriftedApprove"
        >
          确认按最新效果批准
        </button>
      </div>
    </div>

    <!-- 2. Spawn Effect Preview (non-drifted) -->
    <div v-else-if="preview" class="spawn-preview" data-testid="spawn-effect-preview">
      <div class="spawn-preview__meta">
        <span>拟建单效果摘要</span>
        <span class="spawn-preview__policy" data-testid="spawn-preview-policy">
          {{ policyBadgeText(preview.spawn_summary) }}
        </span>
      </div>
      <p v-if="preview.spawn_summary.effects.length === 0" class="spawn-drift__empty">
        本次提交不触发自动建单。
      </p>
      <ul v-else class="spawn-effect-list">
        <li
          v-for="(eff, idx) in preview.spawn_summary.effects"
          :key="`prev-${eff.rule_id}-${idx}`"
          class="spawn-effect-item"
          :data-testid="`spawn-preview-effect-${idx}`"
        >
          <span class="spawn-effect-item__headline">{{ effectHeadline(eff) }}</span>
          <span class="spawn-effect-item__meta">
            {{ eff.process_def_id }}@v{{ eff.process_def_version }}
            <template v-if="eff.normalized_business_key">
              · #key: {{ eff.normalized_business_key }}
            </template>
          </span>
        </li>
      </ul>
      <div class="spawn-review-card__actions">
        <button
          type="button"
          class="spawn-btn spawn-btn--primary"
          data-testid="spawn-direct-approve-btn"
          :disabled="directApproveDisabled"
          @click="onDirectApprove"
        >
          按当前预览批准
        </button>
      </div>
    </div>

    <!-- 3. SemanticManifest Upgrade Impact Summary (process_definition PR / CE-22) -->
    <div
      v-if="manifestSummary"
      class="manifest-summary"
      data-testid="semantic-manifest-summary"
    >
      <div class="manifest-summary__header">
        <h4>▣ 语义清单（SemanticManifest）升级影响摘要</h4>
        <span class="manifest-summary__ver" data-testid="manifest-version-badge">
          {{ manifestSummary.process_def_id }}
          <template v-if="manifestSummary.from_version !== undefined">
            v{{ manifestSummary.from_version }} → v{{ manifestSummary.to_version }}
          </template>
          <template v-else>v{{ manifestSummary.to_version }}</template>
        </span>
      </div>
      <p v-if="manifestSummary.summary" class="manifest-summary__desc">
        {{ manifestSummary.summary }}
      </p>
      <p class="manifest-summary__note">
        旧实例在显式升级前仍按原锁定语义清单回放（零历史漂移）；受影响活跃实例：
        <strong data-testid="manifest-affected-count">
          {{ manifestSummary.affected_instance_count ?? 0 }}
        </strong>
        个。
      </p>
      <ul
        v-if="(manifestSummary.changed_guards?.length ?? 0) > 0"
        class="manifest-summary__list"
        data-testid="manifest-changed-guards"
      >
        <li v-for="guard in manifestSummary.changed_guards" :key="guard.id">
          守卫规则变更：{{ guard.id }}（v{{ guard.old_version }} → v{{ guard.new_version }}）
        </li>
      </ul>
      <ul
        v-if="(manifestSummary.changed_roles?.length ?? 0) > 0"
        class="manifest-summary__list"
        data-testid="manifest-changed-roles"
      >
        <li v-for="role in manifestSummary.changed_roles" :key="role.name">
          角色绑定变更：{{ role.name }}（{{ role.old_type_id || '无' }} → {{ role.new_type_id || '无' }}）
        </li>
      </ul>
      <ul
        v-if="(manifestSummary.changed_transitions?.length ?? 0) > 0"
        class="manifest-summary__list"
        data-testid="manifest-changed-transitions"
      >
        <li
          v-for="(tr, idx) in manifestSummary.changed_transitions"
          :key="`${tr.id ?? tr.old_id ?? idx}`"
        >
          状态迁移变更：{{ tr.id || tr.old_id || `#${idx + 1}` }}（{{ tr.change }}）
        </li>
      </ul>
    </div>

    <p v-if="error" class="spawn-review-card__error" data-testid="spawn-review-error" role="alert">
      {{ error }}
    </p>
  </section>
</template>

<style scoped>
.spawn-review-card {
  border: 1px solid var(--erya-border-strong, #2f3f57);
  background: var(--erya-bg-surface, #151e2c);
  padding: 12px 14px;
  margin: 8px 16px;
  color: var(--erya-text-primary, #c2ccd9);
  font-size: 12px;
}

.spawn-review-card__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 8px;
}

.spawn-review-card__title-group {
  display: flex;
  align-items: center;
  gap: 8px;
}

.spawn-review-card__tag {
  font-weight: 600;
  color: var(--erya-text-primary, #c2ccd9);
}

.spawn-review-card__id {
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
  color: var(--erya-text-muted, #8394a9);
}

.spawn-review-card__dismiss {
  border: 0;
  background: transparent;
  color: var(--erya-text-muted, #8394a9);
  cursor: pointer;
  padding: 2px 6px;
}

.spawn-drift__banner {
  margin: 0 0 10px;
  padding: 8px 10px;
  border: 1px solid var(--erya-signal-amber, #9a7838);
  background: rgba(154, 120, 56, 0.14);
  color: #e2cb9b;
  font-weight: 600;
}

.spawn-drift__columns {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
  margin-bottom: 10px;
}

.spawn-drift__col {
  border: 1px solid var(--erya-border-subtle, #222f42);
  background: var(--erya-bg-inset, #121a26);
  padding: 8px 10px;
}

.spawn-drift__col--after {
  border-color: var(--erya-signal-amber, #9a7838);
}

.spawn-drift__col h4 {
  margin: 0 0 6px;
  font-size: 12px;
  font-weight: 600;
}

.spawn-drift__policy {
  margin: 0 0 6px;
  font-size: 11px;
  color: var(--erya-text-secondary, #8c9bae);
}

.spawn-drift__empty {
  margin: 4px 0;
  font-size: 11px;
  color: var(--erya-text-muted, #8394a9);
}

.spawn-effect-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.spawn-effect-item {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 6px 8px;
  border-left: 2px solid var(--erya-signal-ice, #4d7396);
  background: rgba(77, 115, 150, 0.08);
}

.spawn-effect-item__headline {
  font-weight: 600;
  color: var(--erya-text-primary, #c2ccd9);
}

.spawn-effect-item__meta {
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
  color: var(--erya-text-secondary, #8c9bae);
}

.spawn-drift__reasons {
  margin: 0 0 10px;
  padding-left: 18px;
  color: #e2cb9b;
  font-size: 11px;
}

.spawn-preview__meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 8px;
  font-weight: 600;
}

.spawn-preview__policy {
  font-size: 11px;
  padding: 2px 6px;
  border: 1px solid var(--erya-border-strong, #2f3f57);
  color: var(--erya-text-secondary, #8c9bae);
}

.spawn-review-card__actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 10px;
}

.spawn-btn {
  border: 1px solid var(--erya-border-strong, #2f3f57);
  background: var(--erya-bg-elevated, #1b2638);
  color: var(--erya-text-primary, #c2ccd9);
  font-family: var(--erya-font-body, sans-serif);
  font-size: 12px;
  padding: 5px 12px;
  cursor: pointer;
}

.spawn-btn:disabled {
  opacity: 0.42;
  cursor: not-allowed;
}

.spawn-btn--amber:not(:disabled) {
  border-color: var(--erya-signal-amber, #9a7838);
  color: #e2cb9b;
}

.spawn-btn--primary:not(:disabled) {
  border-color: var(--erya-signal-sage, #427562);
  color: #a9d3c3;
}

.spawn-btn--ghost {
  background: transparent;
  color: var(--erya-text-secondary, #8c9bae);
}

.manifest-summary {
  margin-top: 10px;
  padding-top: 10px;
  border-top: 1px solid var(--erya-border-subtle, #222f42);
}

.manifest-summary__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 6px;
}

.manifest-summary__header h4 {
  margin: 0;
  font-size: 12px;
  font-weight: 600;
}

.manifest-summary__ver {
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
  color: var(--erya-signal-ice, #7aa7c7);
}

.manifest-summary__desc,
.manifest-summary__note {
  margin: 0 0 6px;
  font-size: 11.5px;
  color: var(--erya-text-secondary, #8c9bae);
}

.manifest-summary__list {
  margin: 4px 0 0;
  padding-left: 18px;
  font-size: 11px;
  color: var(--erya-text-primary, #c2ccd9);
}

.spawn-review-card__error {
  margin: 8px 0 0;
  padding: 6px 8px;
  border: 1px solid var(--erya-signal-crimson, #9e3e42);
  background: rgba(158, 62, 66, 0.12);
  color: #e4b6b8;
  font-size: 11.5px;
}

@media (max-width: 760px) {
  .spawn-drift__columns {
    grid-template-columns: 1fr;
  }
}
</style>
