<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { CatalogSpaceNode } from '../../api/wiki'
import type { ArchivedCatalogItem, RestoreArchivedReq } from '../../api/spaceApi'
import { archiveKindLabel } from '../../api/spaceApi'

const props = withDefaults(
  defineProps<{
    target: ArchivedCatalogItem
    activeSpaces: CatalogSpaceNode[]
    allSpaces: Record<string, CatalogSpaceNode>
    governedSpacePaths: string[]
    canRestoreWithParents: boolean
    withParentsMessage?: string
    restoredLinksCount?: number
    busy?: boolean
    restoreError?: { code?: string; message?: string } | null
    pathConflict?: boolean
    unaddressable?: boolean
  }>(),
  {
    withParentsMessage: '',
    restoredLinksCount: 0,
    busy: false,
    restoreError: null,
    pathConflict: false,
    unaddressable: false,
  },
)

const emit = defineEmits<{
  (e: 'confirm', req: RestoreArchivedReq): void
  (e: 'cancel'): void
  (
    e: 'plan-change',
    plan: {
      mode: RestoreMode
      targetSpacePath: string
      restoreLocalClaims: boolean
      canConfirm: boolean
      request: RestoreArchivedReq | null
    },
  ): void
}>()

type RestoreMode = 'original' | 'redirect' | 'with-parents'

function parentOf(path: string): string {
  if (!path || path === '/') return '/'
  const parts = path.split('/').filter(Boolean)
  parts.pop()
  return parts.length === 0 ? '/' : `/${parts.join('/')}`
}

const isClaim = computed(() => props.target.kind === 'CLAIM')
const isSpace = computed(() => props.target.kind === 'SPACE')
const originalSpacePath = computed(() => (isSpace.value ? props.target.id : props.target.space_path))

const originalParentActive = computed(() => {
  if (isClaim.value) return false
  if (isSpace.value) {
    const parent = parentOf(props.target.id)
    const node = props.allSpaces[parent]
    return Boolean(node && !node.archived)
  }
  const node = props.allSpaces[props.target.space_path]
  return Boolean(node && !node.archived)
})

const governedActiveSpaces = computed(() =>
  props.activeSpaces
    .filter((space) => props.governedSpacePaths.includes(space.path ?? ''))
    .slice()
    .sort((a, b) => (a.path ?? '').localeCompare(b.path ?? '')),
)

function firstGovernedTarget(): string {
  const preferred = governedActiveSpaces.value.find((space) => (space.path ?? '') !== props.target.space_path)
  if (preferred) return preferred.path ?? ''
  return governedActiveSpaces.value[0]?.path ?? ''
}

const mode = ref<RestoreMode>('original')
const targetSpacePath = ref('')
const restoreLocalClaims = ref(true)

function resetMode(): void {
  if (isClaim.value) return
  if (props.pathConflict && !isSpace.value) {
    mode.value = 'redirect'
    targetSpacePath.value = firstGovernedTarget()
    return
  }
  if (originalParentActive.value) {
    mode.value = 'original'
    targetSpacePath.value = props.target.space_path
  } else if (isSpace.value) {
    mode.value = 'with-parents'
    targetSpacePath.value = ''
  } else {
    targetSpacePath.value = firstGovernedTarget()
    mode.value = targetSpacePath.value !== '' ? 'redirect' : 'with-parents'
  }
}

resetMode()

watch(
  () => [props.target.kind, props.target.id, props.target.space_path, props.pathConflict, props.canRestoreWithParents],
  () => {
    resetMode()
  },
)

// The server rejects any nonempty destination path when restoring a SPACE
// record, so a directory conflict must never be funneled into redirect mode.
const effectiveMode = computed<RestoreMode>(() =>
  props.pathConflict && !isSpace.value ? 'redirect' : mode.value,
)

function governs(path: string): boolean {
  return path !== '' && props.governedSpacePaths.includes(path)
}

const targetSpaceNode = computed(() => {
  const path = effectiveMode.value === 'original' ? originalSpacePath.value : targetSpacePath.value
  return props.allSpaces[path] ?? null
})

const privateTargetWarning = computed(() => {
  if (isClaim.value) return false
  if (effectiveMode.value === 'original') return false
  if (effectiveMode.value === 'with-parents') return false
  const node = effectiveMode.value === 'redirect' ? targetSpaceNode.value : null
  return (node?.package_visibility || '').toUpperCase() === 'PRIVATE'
})

const conflictMessage =
  '原路径已存在同名活跃目录，请改选其他活跃目录恢复或重新命名'

const spaceConflictMessage =
  '原路径已存在同名活跃目录，当前不支持将目录改选到其他路径恢复。请先归档或重命名占用该路径的目录以释放原路径，或改为从回收站逐个恢复其中的实体。'

const guardMessage = computed(() => {
  if (isClaim.value) {
    return '已撤回声明不支持直接恢复，请在对应词条的历史溯源中查看。'
  }
  if (props.unaddressable) {
    return '该历史归档版本无法按批次单独恢复，请恢复最新归档版本，或先恢复其中的实体。'
  }
  if (props.pathConflict && isSpace.value) {
    return spaceConflictMessage
  }
  if (props.pathConflict && effectiveMode.value === 'redirect' && targetSpacePath.value === props.target.space_path) {
    return conflictMessage
  }
  if (effectiveMode.value === 'original') {
    if (!governs(originalSpacePath.value)) {
      return `你不是 ${originalSpacePath.value} 的管理员，无法恢复到该目录`
    }
    return ''
  }
  if (effectiveMode.value === 'with-parents') {
    if (!props.canRestoreWithParents) {
      return props.withParentsMessage || '你缺少上级目录的管理权限，请选择恢复到你有管理权的其他活跃目录'
    }
    return ''
  }
  // redirect mode
  if (!governs(originalSpacePath.value)) {
    return `你缺少原目录 ${originalSpacePath.value} 的管理权限，无法恢复到其他目录`
  }
  if (!targetSpacePath.value) {
    return '请选择一个你有管理权的活跃目录'
  }
  if (props.pathConflict && targetSpacePath.value === props.target.space_path) {
    return conflictMessage
  }
  if (!governs(targetSpacePath.value)) {
    return `你不是 ${targetSpacePath.value} 的管理员，无法恢复到该目录`
  }
  return ''
})

const canConfirm = computed(
  () =>
    !props.busy &&
    !props.unaddressable &&
    !isClaim.value &&
    guardMessage.value === '' &&
    (effectiveMode.value !== 'redirect' || targetSpacePath.value !== '') &&
    !(isSpace.value && effectiveMode.value === 'redirect'),
)

function buildRequest(): RestoreArchivedReq {
  const base: RestoreArchivedReq = {
    kind: props.target.kind,
    id: props.target.id,
    restore_local_claims: restoreLocalClaims.value,
  }
  if (effectiveMode.value === 'with-parents') {
    return { ...base, with_parents: true }
  }
  if (effectiveMode.value === 'redirect') {
    return { ...base, to_space_path: targetSpacePath.value }
  }
  return base
}

function confirm(): void {
  if (!canConfirm.value) return
  emit('confirm', buildRequest())
}

function onModeChange(next: RestoreMode): void {
  if (next === 'redirect' && isSpace.value) return
  if (next === 'with-parents' && !props.canRestoreWithParents) return
  mode.value = next
  if (next === 'redirect' && targetSpacePath.value === '') {
    targetSpacePath.value = firstGovernedTarget()
  }
}

watch(
  () => [
    effectiveMode.value,
    targetSpacePath.value,
    restoreLocalClaims.value,
    canConfirm.value,
    props.target.kind,
    props.target.id,
    props.target.space_path,
    props.unaddressable,
  ],
  () => {
    emit('plan-change', {
      mode: effectiveMode.value,
      targetSpacePath: targetSpacePath.value,
      restoreLocalClaims: restoreLocalClaims.value,
      canConfirm: canConfirm.value,
      request: canConfirm.value ? buildRequest() : null,
    })
  },
  { immediate: true },
)

const statusLabel = computed(() => archiveKindLabel(props.target.kind))
</script>

<template>
  <section class="restore-preview" data-testid="restore-preview">
    <header class="restore-preview__header">
      <h3>恢复预览</h3>
      <p class="restore-preview__target">
        <span class="restore-preview__kind">{{ statusLabel }}</span>
        <strong>{{ target.label || target.id }}</strong>
      </p>
      <p v-if="!isSpace" class="restore-preview__route">
        原归属目录：<code>{{ target.space_path || '/' }}</code>
      </p>
    </header>

    <p v-if="isClaim" class="restore-preview__claim" data-testid="restore-claim-note">
      已撤回声明不支持直接恢复，请在对应词条的历史溯源中查看。
    </p>

    <template v-else>
      <div v-if="!originalParentActive" class="restore-preview__orphan" data-testid="restore-orphan-alert" role="alert">
        原归属目录 <code>{{ isSpace ? target.id : target.space_path }}</code> 当前已停用。请选择以下一种恢复方式，避免恢复后出现无归属孤立对象：
      </div>

      <fieldset v-if="originalParentActive" class="restore-preview__options">
        <legend>恢复方式</legend>
        <label class="restore-preview__option">
          <input
            type="radio"
            name="restore-mode"
            value="original"
            data-testid="restore-original-radio"
            :checked="effectiveMode === 'original'"
            @change="onModeChange('original')"
          />
          <span>直接恢复到原路径 <code>{{ originalSpacePath }}</code></span>
        </label>
        <label v-if="!isSpace" class="restore-preview__option">
          <input
            type="radio"
            name="restore-mode"
            value="redirect"
            data-testid="restore-redirect-radio"
            :checked="effectiveMode === 'redirect'"
            @change="onModeChange('redirect')"
          />
          <span>改选另一个受治理的活跃目录</span>
        </label>
      </fieldset>

      <fieldset v-else class="restore-preview__options">
        <legend>{{ isSpace ? '恢复目录方案' : '避免孤立对象的两种恢复方案' }}</legend>
        <label v-if="!isSpace" class="restore-preview__option">
          <input
            type="radio"
            name="restore-mode"
            value="redirect"
            data-testid="restore-redirect-radio"
            :checked="effectiveMode === 'redirect'"
            @change="onModeChange('redirect')"
          />
          <span>选项一（默认）：仅恢复选中对象，放入一个活跃目录</span>
        </label>
        <label class="restore-preview__option" :class="{ 'restore-preview__option--disabled': !canRestoreWithParents }">
          <input
            type="radio"
            name="restore-mode"
            value="with-parents"
            data-testid="restore-with-parents-radio"
            :checked="effectiveMode === 'with-parents'"
            :disabled="!canRestoreWithParents"
            @change="onModeChange('with-parents')"
          />
          <span>{{ isSpace ? '选项二：连同上级目录一并恢复活跃' : '选项二：连同原归属目录一并恢复活跃' }}</span>
        </label>
        <p v-if="!canRestoreWithParents" class="restore-preview__with-parents-guard" data-testid="restore-with-parents-guard">
          你缺少上级目录的管理权限，请选择恢复到你有管理权的其他活跃目录
        </p>
      </fieldset>

      <label v-if="effectiveMode === 'redirect' && !isSpace" class="restore-preview__field">
        <span>选择目标活跃目录（仅列出你有管理权的目录）</span>
        <select v-model="targetSpacePath" data-testid="restore-target-select" :disabled="busy">
          <option v-if="governedActiveSpaces.length === 0" value="">暂无可选活跃目录</option>
          <option v-for="space in governedActiveSpaces" :key="space.path" :value="space.path">
            {{ space.path }}
          </option>
        </select>
      </label>

      <p v-if="effectiveMode === 'redirect' && !isSpace" class="restore-preview__note" data-testid="restore-dual-guard-note">
        重定向恢复需要同时拥有原目录与目标活跃目录的管理权限。
      </p>

      <div v-if="privateTargetWarning" class="restore-preview__redaction" data-testid="restore-private-alert" role="alert">
        移入后其他部门无权查看该对象，外部人员看到的跨目录关联将自动隐藏脱敏为 [无权查看]
      </div>

      <p v-if="pathConflict" class="restore-preview__conflict" data-testid="restore-conflict-alert" role="alert">
        {{ isSpace ? spaceConflictMessage : conflictMessage }}
      </p>
      <p
        v-if="pathConflict && isSpace"
        class="restore-preview__conflict"
        data-testid="restore-space-conflict-guidance"
        role="alert"
      >
        可操作方式：先归档或重命名占用原路径的活跃目录以释放路径后重试，或改为从回收站逐个恢复该目录中的实体。
      </p>

      <p
        v-if="guardMessage && !(pathConflict && (guardMessage === conflictMessage || guardMessage === spaceConflictMessage))"
        class="restore-preview__guard"
        data-testid="restore-guard"
        role="alert"
      >
        {{ guardMessage }}
      </p>

      <p v-if="restoreError && restoreError.code !== 'PATH_CONFLICT'" class="restore-preview__error" data-testid="restore-error" role="alert">
        {{ restoreError.message }}
      </p>

      <p class="restore-preview__links-warning" data-testid="restore-links-warning">
        此前与其他目录断开的 {{ restoredLinksCount }} 条外部关联不会自动重新连上（需要对方目录管理员重新确认）。恢复后，如需重建连接，重新提交一次关联申请即可。
      </p>

      <label class="restore-preview__checkbox">
        <input v-model="restoreLocalClaims" type="checkbox" data-testid="restore-local-claims" :disabled="busy" />
        <span>同时恢复本目录内相关的事实记录与内部关系</span>
      </label>
    </template>

    <footer class="restore-preview__actions">
      <button type="button" class="pane-btn" data-testid="restore-cancel" :disabled="busy" @click="emit('cancel')">
        取消
      </button>
      <button
        type="button"
        class="pane-btn pane-btn--primary"
        data-testid="restore-confirm"
        :disabled="!canConfirm"
        @click="confirm"
      >
        ↺ 确认恢复
      </button>
    </footer>
  </section>
</template>

<style scoped>
.restore-preview { padding: 14px; display: flex; flex-direction: column; gap: 10px; color: var(--erya-text-primary); }
.restore-preview__header h3 { margin: 0 0 4px; font-family: var(--erya-font-display); font-size: 14px; font-weight: 600; }
.restore-preview__target { margin: 0; font-size: 12px; display: flex; gap: 6px; align-items: center; }
.restore-preview__kind { font-size: 11px; border: 1px solid var(--erya-border-strong); padding: 1px 5px; color: var(--erya-text-secondary); }
.restore-preview__route { margin: 4px 0 0; font-size: 12px; color: var(--erya-text-secondary); }
.restore-preview__orphan { padding: 8px; font-size: 12px; border: 1px solid var(--erya-signal-amber); background: var(--erya-signal-amber-tint); color: #e2cb9b; }
.restore-preview__options { margin: 0; padding: 8px; border: 1px solid var(--erya-border-strong); display: flex; flex-direction: column; gap: 8px; }
.restore-preview__options legend { font-size: 12px; color: var(--erya-text-secondary); padding: 0 4px; }
.restore-preview__option { display: flex; align-items: flex-start; gap: 6px; font-size: 12px; }
.restore-preview__option--disabled { opacity: 0.55; }
.restore-preview__with-parents-guard { margin: 0; font-size: 12px; color: #e4b6b8; }
.restore-preview__field { display: flex; flex-direction: column; gap: 4px; font-size: 12px; color: var(--erya-text-secondary); }
.restore-preview__field select { background: var(--erya-bg-inset); border: 1px solid var(--erya-border-strong); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 8px; }
.restore-preview__note { margin: 0; font-size: 12px; color: var(--erya-text-muted); }
.restore-preview__redaction { padding: 8px; font-size: 12px; border: 1px solid var(--erya-signal-crimson); background: rgba(158, 62, 66, 0.18); color: #f0c4c6; font-weight: 500; }
.restore-preview__conflict, .restore-preview__guard, .restore-preview__error { margin: 0; padding: 8px; font-size: 12px; border: 1px solid var(--erya-signal-crimson); background: rgba(158, 62, 66, 0.12); color: #e4b6b8; }
.restore-preview__links-warning { margin: 0; padding: 8px; font-size: 12px; border: 1px dashed var(--erya-signal-amber); color: #e2cb9b; }
.restore-preview__checkbox { display: flex; gap: 6px; align-items: flex-start; font-size: 12px; }
.restore-preview__claim { margin: 0; font-size: 12px; color: var(--erya-text-secondary); }
.restore-preview__actions { display: flex; justify-content: flex-end; gap: 8px; }
.pane-btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 12px; cursor: pointer; }
.pane-btn:disabled { opacity: 0.45; cursor: not-allowed; }
.pane-btn--primary:not(:disabled) { border-color: var(--erya-signal-ice); color: #bfe3f2; }
</style>
