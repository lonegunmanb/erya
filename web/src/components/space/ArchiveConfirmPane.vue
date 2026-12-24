<script setup lang="ts">
import { computed, ref } from 'vue'

export interface ArchiveConfirmTarget {
  type: 'space' | 'entities'
  spacePath: string
  entityIds: string[]
}

export interface ArchiveImpact {
  spaces: number
  entities: number
  claims: number
  links: number
}

const props = withDefaults(
  defineProps<{
    target: ArchiveConfirmTarget
    impact: ArchiveImpact
    impactLoading?: boolean
    impactIncomplete?: boolean
    busy?: boolean
    error?: string
  }>(),
  { impactLoading: false, impactIncomplete: false, busy: false, error: '' },
)

const emit = defineEmits<{
  (
    e: 'confirm',
    payload: { type: 'space' | 'entities'; spacePath: string; confirmPath: string; entityIds: string[]; reason: string },
  ): void
  (e: 'cancel'): void
}>()

const confirmPath = ref('')
const reason = ref(props.target.type === 'space' ? '目录归档停用' : '实体归档停用')

const isRoot = computed(
  () => props.target.type === 'space' && (props.target.spacePath.trim() === '/' || props.target.spacePath.trim() === ''),
)

const pathMatches = computed(
  () => props.target.type === 'entities' || confirmPath.value.trim() === props.target.spacePath.trim(),
)

const canConfirm = computed(
  () =>
    !props.busy &&
    !props.impactLoading &&
    !props.impactIncomplete &&
    !isRoot.value &&
    pathMatches.value &&
    reason.value.trim() !== '' &&
    (props.target.type === 'space' || props.target.entityIds.length > 0),
)

const title = computed(() => (props.target.type === 'space' ? '停用目录确认' : '停用实体确认'))

function submit(): void {
  if (!canConfirm.value) return
  emit('confirm', {
    type: props.target.type,
    spacePath: props.target.spacePath,
    confirmPath: confirmPath.value.trim(),
    entityIds: [...props.target.entityIds],
    reason: reason.value.trim(),
  })
}
</script>

<template>
  <section class="archive-confirm" data-testid="archive-confirm-pane">
    <header class="archive-confirm__header">
      <h3>{{ title }}</h3>
      <p v-if="target.type === 'space'" class="archive-confirm__path">
        即将停用目录 <code>{{ target.spacePath }}</code>
      </p>
      <p v-else class="archive-confirm__path">
        即将停用 {{ target.entityIds.length }} 个实体：{{ target.entityIds.join('、') }}
      </p>
    </header>

    <div
      class="archive-confirm__impact"
      data-testid="archive-impact"
      :data-impact-loading="impactLoading ? 'true' : 'false'"
      :data-impact-incomplete="impactIncomplete ? 'true' : 'false'"
    >
      <p class="archive-confirm__impact-title">停用影响范围</p>
      <p v-if="impactLoading" data-testid="archive-impact-loading">正在统计停用影响，请稍候…</p>
      <p v-else-if="impactIncomplete" data-testid="archive-impact-incomplete">
        影响范围统计不完整或失败，无法确认精确数量：已识别 {{ impact.spaces }} 个下级目录、{{ impact.entities }} 个实体，事实记录与外部关联数量未知。
      </p>
      <p v-else>
        将一并停用 {{ impact.spaces }} 个下级目录、{{ impact.entities }} 个实体、暂停生效
        {{ impact.claims }} 条事实记录，并自动断开 {{ impact.links }} 条外部关联。
      </p>
    </div>

    <p v-if="isRoot" class="archive-confirm__root" data-testid="archive-root-blocked">
      根目录 / 不可删除或归档，请选择具体下级目录。
    </p>

    <label v-if="target.type === 'space'" class="archive-confirm__field">
      <span>请输入完整目录路径以确认：{{ target.spacePath }}</span>
      <input
        v-model="confirmPath"
        data-testid="archive-confirm-input"
        :placeholder="target.spacePath"
        :disabled="busy || isRoot"
      />
    </label>

    <label class="archive-confirm__field">
      <span>归档原因</span>
      <input
        v-model="reason"
        data-testid="archive-reason-input"
        placeholder="请输入归档原因"
        :disabled="busy"
      />
    </label>

    <p v-if="target.type === 'space' && confirmPath.trim() !== '' && !pathMatches" class="archive-confirm__mismatch" data-testid="archive-path-mismatch">
      输入的路径与目标目录不一致，请完整输入 {{ target.spacePath }}。
    </p>
    <p v-if="error" class="archive-confirm__error" data-testid="archive-error" role="alert">{{ error }}</p>

    <footer class="archive-confirm__actions">
      <button type="button" class="pane-btn" data-testid="archive-cancel" :disabled="busy" @click="emit('cancel')">
        取消
      </button>
      <button
        type="button"
        class="pane-btn pane-btn--danger"
        data-testid="archive-confirm-submit"
        :disabled="!canConfirm"
        @click="submit"
      >
        确认移入回收站
      </button>
    </footer>
  </section>
</template>

<style scoped>
.archive-confirm { padding: 14px; display: flex; flex-direction: column; gap: 10px; color: var(--erya-text-primary); }
.archive-confirm__header h3 { margin: 0 0 4px; font-family: var(--erya-font-display); font-size: 14px; font-weight: 600; }
.archive-confirm__path { margin: 0; font-size: 12px; color: var(--erya-text-secondary); }
.archive-confirm__path code { font-family: var(--erya-font-mono); }
.archive-confirm__impact { border: 1px solid var(--erya-signal-crimson); background: rgba(158, 62, 66, 0.12); padding: 8px; font-size: 12px; color: #f0c4c6; }
.archive-confirm__impact p { margin: 0; }
.archive-confirm__impact-title { font-weight: 600; margin-bottom: 4px !important; }
.archive-confirm__root, .archive-confirm__mismatch, .archive-confirm__error { margin: 0; font-size: 12px; color: #e4b6b8; }
.archive-confirm__field { display: flex; flex-direction: column; gap: 4px; font-size: 12px; color: var(--erya-text-secondary); }
.archive-confirm__field input { background: var(--erya-bg-inset); border: 1px solid var(--erya-border-strong); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 8px; }
.archive-confirm__actions { display: flex; justify-content: flex-end; gap: 8px; }
.pane-btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 12px; cursor: pointer; }
.pane-btn:disabled { opacity: 0.45; cursor: not-allowed; }
.pane-btn--danger:not(:disabled) { border-color: var(--erya-signal-crimson); color: #e4b6b8; }
</style>
