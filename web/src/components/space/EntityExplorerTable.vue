<script setup lang="ts">
import { computed } from 'vue'
import type { ExplorerEntity } from '../../api/spaceApi'

const props = withDefaults(
  defineProps<{
    entities: ExplorerEntity[]
    selectedIds: string[]
    clipboardIds: string[]
    clipboardFromSpace?: string
    currentSpacePath: string
    busy?: boolean
  }>(),
  { clipboardFromSpace: '', busy: false },
)

const emit = defineEmits<{
  (e: 'row-click', entityId: string, modifiers: { ctrlKey: boolean; metaKey: boolean; shiftKey: boolean }): void
  (e: 'open-entity', entityId: string): void
  (e: 'cut'): void
  (e: 'paste'): void
  (e: 'archive-selected'): void
  (e: 'drag-start', entityIds: string[], fromSpacePath: string): void
  (e: 'drag-end'): void
  (e: 'toggle-select', entityId: string): void
}>()

const selectedSet = computed(() => new Set(props.selectedIds))
const clipboardSet = computed(() => new Set(props.clipboardIds))
const canPaste = computed(
  () => props.clipboardIds.length > 0 && props.clipboardFromSpace !== props.currentSpacePath,
)

function onRowClick(event: MouseEvent | KeyboardEvent, entityId: string): void {
  emit('row-click', entityId, {
    ctrlKey: event.ctrlKey,
    metaKey: event.metaKey,
    shiftKey: event.shiftKey,
  })
}

function onCheckboxClick(event: MouseEvent, entityId: string): void {
  event.stopPropagation()
  emit('toggle-select', entityId)
}

function onDragStart(event: DragEvent, entityId: string): void {
  const ids = selectedSet.value.has(entityId) ? [...props.selectedIds] : [entityId]
  if (event.dataTransfer) {
    event.dataTransfer.effectAllowed = 'move'
    try {
      event.dataTransfer.setData('text/plain', ids.join(','))
    } catch {
      // jsdom drag events may not implement a writable DataTransfer.
    }
  }
  emit('drag-start', ids, props.currentSpacePath)
}

function onDragEnd(): void {
  emit('drag-end')
}

function displayName(entity: ExplorerEntity): string {
  return entity.name?.trim() || entity.entity_id
}

function visibilityLabel(value: string | undefined): string {
  switch ((value || 'INTERNAL').toUpperCase()) {
    case 'PUBLIC':
      return '公开'
    case 'PRIVATE':
      return '私有'
    default:
      return '内部'
  }
}
</script>

<template>
  <section class="entity-table" data-testid="entity-explorer-table">
    <header class="entity-table__toolbar">
      <span class="entity-table__count" data-testid="entity-selection-summary">
        已选 {{ selectedIds.length }} / {{ entities.length }} 个实体
      </span>
      <div class="entity-table__actions">
        <button
          v-if="selectedIds.length === 1"
          type="button"
          class="tool-btn tool-btn--open"
          data-testid="entity-open-selected-button"
          @click="emit('open-entity', selectedIds[0])"
        >
          ↗ 打开词条百科
        </button>
        <button
          type="button"
          class="tool-btn"
          data-testid="entity-cut-button"
          :disabled="selectedIds.length === 0 || busy"
          @click="emit('cut')"
        >
          ✂ 剪切
        </button>
        <button
          v-if="clipboardIds.length > 0"
          type="button"
          class="tool-btn"
          data-testid="entity-paste-button"
          :disabled="!canPaste || busy"
          :title="canPaste ? '粘贴到当前目录' : '目标目录与原目录相同'"
          @click="emit('paste')"
        >
          📋 粘贴到此目录
        </button>
        <button
          type="button"
          class="tool-btn tool-btn--danger"
          data-testid="entity-archive-button"
          :disabled="selectedIds.length === 0 || busy"
          @click="emit('archive-selected')"
        >
          🗑 归档停用
        </button>
      </div>
    </header>

    <p class="entity-table__hint">
      单击选择 · 双击打开词条百科 · Ctrl/⌘ 多选 · Shift 连选 · Ctrl+A 全选 · Ctrl+X 剪切 · Ctrl+V 粘贴 · 可拖拽至左侧目录或回收站
    </p>

    <p v-if="entities.length === 0" class="entity-table__empty" data-testid="entity-table-empty">
      当前目录下暂无活跃实体。可在词条百科中创建或从其他目录移入。
    </p>

    <table v-else class="entity-table__grid" data-testid="entity-grid">
      <thead>
        <tr>
          <th aria-label="选择"></th>
          <th>实体</th>
          <th>可见性</th>
          <th>自动同意外部关联</th>
          <th>操作</th>
        </tr>
      </thead>
      <tbody>
        <tr
          v-for="entity in entities"
          :key="entity.entity_id"
          :data-testid="`entity-row-${entity.entity_id}`"
          class="entity-row"
          :class="{
            'entity-row--selected': selectedSet.has(entity.entity_id),
            'entity-row--cut': clipboardSet.has(entity.entity_id),
          }"
          draggable="true"
          @click="onRowClick($event, entity.entity_id)"
          @dblclick="emit('open-entity', entity.entity_id)"
          @dragstart="onDragStart($event, entity.entity_id)"
          @dragend="onDragEnd"
        >
          <td>
            <input
              type="checkbox"
              :data-testid="`entity-checkbox-${entity.entity_id}`"
              :checked="selectedSet.has(entity.entity_id)"
              :aria-label="`选择 ${displayName(entity)}`"
              @click="onCheckboxClick($event, entity.entity_id)"
            />
          </td>
          <td>
            <span class="entity-row__name">{{ displayName(entity) }}</span>
            <span v-if="displayName(entity) !== entity.entity_id" class="entity-row__id">
              {{ entity.entity_id }}
            </span>
          </td>
          <td>
            <span
              class="vis-badge"
              :class="`vis-badge--${(entity.visibility || 'INTERNAL').toLowerCase()}`"
            >
              {{ visibilityLabel(entity.visibility) }}
            </span>
          </td>
          <td>{{ entity.auto_accept_links ? '已开启' : '需手工确认' }}</td>
          <td>
            <button
              type="button"
              class="entity-row__open-link"
              :data-testid="`entity-open-${entity.entity_id}`"
              @click.stop="emit('open-entity', entity.entity_id)"
            >
              打开词条 →
            </button>
          </td>
        </tr>
      </tbody>
    </table>
  </section>
</template>

<style scoped>
.entity-table { display: flex; flex-direction: column; flex: 1; min-width: 0; overflow: auto; padding: 12px; }
.entity-table__toolbar { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; gap: 8px; margin-bottom: 8px; }
.entity-table__count { font-size: 12px; color: var(--erya-text-secondary); }
.entity-table__actions { display: flex; gap: 8px; flex-wrap: wrap; }
.entity-table__hint { margin: 0 0 10px; font-size: 12px; color: var(--erya-text-muted); }
.entity-table__empty { margin: 16px 0; font-size: 13px; color: var(--erya-text-secondary); }
.entity-table__grid { width: 100%; border-collapse: collapse; font-size: 13px; }
.entity-table__grid th { text-align: left; font-weight: 600; font-size: 12px; color: var(--erya-text-secondary); border-bottom: 1px solid var(--erya-border-strong); padding: 8px; }
.entity-table__grid td { padding: 8px; border-bottom: 1px solid var(--erya-border-subtle); vertical-align: middle; }
.entity-row { cursor: pointer; }
.entity-row:hover { background: var(--erya-bg-elevated); }
.entity-row--selected { background: var(--erya-signal-ice-tint); box-shadow: inset 0 0 0 1px var(--erya-signal-ice); }
.entity-row--cut { opacity: 0.72; outline: 1px dashed var(--erya-signal-amber); outline-offset: -1px; }
.entity-row__name { display: block; font-weight: 500; }
.entity-row__id { display: block; font-family: var(--erya-font-mono); font-size: 11px; color: var(--erya-text-muted); }
.tool-btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 12px; cursor: pointer; }
.tool-btn--open { border-color: var(--erya-signal-ice); background: var(--erya-signal-ice-tint); color: var(--erya-sig-ice-hi, #8db4d6); font-weight: 600; }
.tool-btn:disabled { opacity: 0.45; cursor: not-allowed; }
.entity-row__open-link { border: 1px solid var(--erya-border-strong); background: transparent; color: var(--erya-sig-ice-hi, #8db4d6); font-size: 11.5px; padding: 2px 8px; cursor: pointer; white-space: nowrap; }
.entity-row__open-link:hover { border-color: var(--erya-signal-ice); background: var(--erya-signal-ice-tint); }
.tool-btn--danger:not(:disabled) { border-color: var(--erya-signal-crimson); color: #e4b6b8; }
.vis-badge { display: inline-block; border: 1px solid var(--erya-border-strong); padding: 1px 6px; font-size: 11px; }
.vis-badge--public { border-color: var(--erya-signal-sage); color: #9fc7b7; }
.vis-badge--internal { border-color: var(--erya-signal-ice); color: #bfe3f2; }
.vis-badge--private { border-color: var(--erya-signal-crimson); color: #e4b6b8; }
</style>
