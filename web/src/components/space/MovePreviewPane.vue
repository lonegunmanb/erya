<script setup lang="ts">
import { computed } from 'vue'
import type { CatalogSpaceNode } from '../../api/wiki'
import type { ExplorerEntity } from '../../api/spaceApi'

export interface MoveOutcome {
  succeeded: string[]
  failed: Array<{ entityId: string; reason: string }>
}

const props = withDefaults(
  defineProps<{
    entityIds: string[]
    entities: ExplorerEntity[]
    fromSpacePath: string
    toSpacePath: string
    targetSpace?: CatalogSpaceNode | null
    canGovernFrom: boolean
    canGovernTo: boolean
    crossLinkCount?: number
    crossLinkIncomplete?: boolean
    busy?: boolean
    progress?: { done: number; total: number; currentId?: string } | null
    outcome?: MoveOutcome | null
    retryMode?: boolean
  }>(),
  {
    targetSpace: null,
    crossLinkCount: 0,
    crossLinkIncomplete: false,
    busy: false,
    progress: null,
    outcome: null,
    retryMode: false,
  },
)

const emit = defineEmits<{
  (e: 'confirm'): void
  (e: 'cancel'): void
}>()

const guardMessage = computed(() => {
  if (!props.canGovernTo) {
    return `你不是 ${props.toSpacePath} 的目录管理员（移动需要同时拥有原目录和目标目录的管理权限）`
  }
  if (!props.canGovernFrom) {
    return `你不是 ${props.fromSpacePath} 的目录管理员（移动需要同时拥有原目录和目标目录的管理权限）`
  }
  return ''
})

const isPrivateTarget = computed(
  () => (props.targetSpace?.package_visibility || '').toUpperCase() === 'PRIVATE',
)

const names = computed(() => {
  const byId = new Map(props.entities.map((entity) => [entity.entity_id, entity.name?.trim() || entity.entity_id]))
  return props.entityIds.map((id) => byId.get(id) ?? id)
})

const canConfirm = computed(() => guardMessage.value === '' && !props.busy && props.entityIds.length > 0)
const hasOutcome = computed(() => Boolean(props.outcome && (props.outcome.succeeded.length > 0 || props.outcome.failed.length > 0)))
</script>

<template>
  <section class="move-preview" data-testid="move-preview">
    <header class="move-preview__header">
      <h3>批量移动影响预演</h3>
      <p class="move-preview__route">
        从 <code>{{ fromSpacePath }}</code> 移至 <code>{{ toSpacePath }}</code>
      </p>
    </header>

    <p class="move-preview__summary">本次将移动 {{ entityIds.length }} 个实体：{{ names.join('、') }}</p>

    <p v-if="guardMessage" class="move-preview__guard" data-testid="move-guard" role="alert">
      {{ guardMessage }}
    </p>

    <div
      v-if="isPrivateTarget"
      class="move-preview__redaction"
      data-testid="move-private-alert"
      role="alert"
    >
      移入后其他部门无权查看这 {{ entityIds.length }} 个实体，外部人员看到的
      {{ crossLinkCount }} 条跨目录关联将自动隐藏脱敏为 [无权查看]
      <span v-if="crossLinkIncomplete" data-testid="move-redaction-incomplete">
        （部分关联因目录内容不可见而无法精确统计，实际受影响数量可能更多）
      </span>
    </div>

    <p class="move-preview__note">
      移动前需要同时拥有原目录与目标目录的管理权限。确认后将按顺序逐个移动，完成情况会实时汇报。
    </p>

    <p v-if="progress" class="move-preview__progress" data-testid="move-progress">
      正在处理 {{ progress.done }} / {{ progress.total }}<span v-if="progress.currentId">：{{ progress.currentId }}</span>
    </p>

    <div v-if="hasOutcome && outcome" class="move-preview__outcome" data-testid="move-partial-result" role="status">
      <p class="move-preview__outcome-title" data-testid="move-partial-summary">
        部分移动失败：成功 {{ outcome.succeeded.length }} 项 / 失败 {{ outcome.failed.length }} 项
      </p>
      <ul v-if="outcome.succeeded.length > 0" class="move-preview__succeeded" data-testid="move-succeeded-list">
        <li v-for="id in outcome.succeeded" :key="`ok-${id}`">成功：{{ id }}</li>
      </ul>
      <ul v-if="outcome.failed.length > 0" class="move-preview__failed" data-testid="move-failed-list">
        <li v-for="item in outcome.failed" :key="`fail-${item.entityId}`">
          <span>{{ item.entityId }}</span>
          <span class="move-preview__reason" data-testid="move-failure-reason">{{ item.reason }}</span>
        </li>
      </ul>
    </div>

    <footer class="move-preview__actions">
      <button type="button" class="pane-btn" data-testid="move-cancel" :disabled="busy" @click="emit('cancel')">
        取消
      </button>
      <button
        type="button"
        class="pane-btn pane-btn--primary"
        data-testid="move-confirm"
        :disabled="!canConfirm"
        @click="emit('confirm')"
      >
        {{ retryMode ? `重试失败项 ${entityIds.length} 个实体` : `确认移动 ${entityIds.length} 个实体` }}
      </button>
    </footer>
  </section>
</template>

<style scoped>
.move-preview { padding: 14px; display: flex; flex-direction: column; gap: 10px; color: var(--erya-text-primary); }
.move-preview__header h3 { margin: 0 0 4px; font-family: var(--erya-font-display); font-size: 14px; font-weight: 600; }
.move-preview__route { margin: 0; font-size: 12px; color: var(--erya-text-secondary); }
.move-preview__route code { font-family: var(--erya-font-mono); }
.move-preview__summary { margin: 0; font-size: 12px; }
.move-preview__guard { margin: 0; padding: 8px; font-size: 12px; border: 1px solid var(--erya-signal-amber); background: var(--erya-signal-amber-tint); color: #e2cb9b; }
.move-preview__redaction { padding: 8px; font-size: 12px; border: 1px solid var(--erya-signal-crimson); background: rgba(158, 62, 66, 0.18); color: #f0c4c6; font-weight: 500; }
.move-preview__note { margin: 0; font-size: 12px; color: var(--erya-text-muted); }
.move-preview__progress { margin: 0; font-size: 12px; color: var(--erya-signal-ice); }
.move-preview__outcome { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-inset); padding: 8px; }
.move-preview__outcome-title { margin: 0 0 6px; font-size: 12px; font-weight: 600; color: #e2cb9b; }
.move-preview__succeeded, .move-preview__failed { margin: 4px 0 0; padding-left: 16px; font-size: 12px; }
.move-preview__failed li { display: flex; flex-direction: column; gap: 2px; color: #e4b6b8; }
.move-preview__reason { color: #e4b6b8; }
.move-preview__actions { display: flex; justify-content: flex-end; gap: 8px; }
.pane-btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 12px; cursor: pointer; }
.pane-btn:disabled { opacity: 0.45; cursor: not-allowed; }
.pane-btn--primary:not(:disabled) { border-color: var(--erya-signal-ice); color: #bfe3f2; }
</style>
