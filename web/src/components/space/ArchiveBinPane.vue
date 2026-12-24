<script setup lang="ts">
import type { ArchivedCatalogItem, ArchiveKind } from '../../api/spaceApi'
import { archiveKindLabel, archiveModeLabel, archiveRowKey } from '../../api/spaceApi'

const props = withDefaults(
  defineProps<{
    items: ArchivedCatalogItem[]
    activeTab: ArchiveKind
    query: string
    selectedKeys: string[]
    unaddressableKeys?: string[]
    loading?: boolean
  }>(),
  { loading: false, unaddressableKeys: () => [] },
)

const emit = defineEmits<{
  (e: 'update:activeTab', value: ArchiveKind): void
  (e: 'update:query', value: string): void
  (e: 'select', item: ArchivedCatalogItem, modifiers: { ctrlKey: boolean; metaKey: boolean; shiftKey: boolean }): void
  (e: 'toggle-select', key: string, shiftKey: boolean): void
  (e: 'restore-selected'): void
  (e: 'refresh'): void
}>()

function isSelected(item: ArchivedCatalogItem): boolean {
  return props.selectedKeys.includes(archiveRowKey(item))
}

function isUnaddressable(item: ArchivedCatalogItem): boolean {
  return props.unaddressableKeys.includes(archiveRowKey(item))
}

function onRowClick(event: MouseEvent, item: ArchivedCatalogItem): void {
  emit('select', item, { ctrlKey: event.ctrlKey, metaKey: event.metaKey, shiftKey: event.shiftKey })
}

function onCheckbox(event: MouseEvent, item: ArchivedCatalogItem): void {
  event.stopPropagation()
  emit('toggle-select', archiveRowKey(item), event.shiftKey)
}

function onQueryInput(event: Event): void {
  emit('update:query', (event.target as HTMLInputElement).value)
}

function modeText(item: ArchivedCatalogItem): string {
  return item.kind === 'CLAIM' ? '随声明撤回保留' : archiveModeLabel(item.archive_mode)
}

function timeText(item: ArchivedCatalogItem): string {
  const seq = item.archived_at_seq ? `#${item.archived_at_seq}` : '—'
  const by = item.archived_by?.trim() || '系统记录'
  return `${seq} · ${by}`
}

function labelText(item: ArchivedCatalogItem): string {
  return item.label?.trim() || item.id
}

function canRestoreSelection(): boolean {
  if (props.selectedKeys.length === 0) return false
  const selected = props.items.filter((item) => props.selectedKeys.includes(archiveRowKey(item)))
  if (selected.some((item) => isUnaddressable(item))) return false
  return selected.some((item) => item.kind === 'SPACE' || item.kind === 'ENTITY')
}

const truncated = (): boolean => props.items.length >= 200
</script>

<template>
  <section class="bin-pane" data-testid="archive-bin-pane">
    <header class="bin-pane__toolbar">
      <div class="bin-pane__search">
        <input
          :value="query"
          data-testid="bin-search-input"
          placeholder="搜索对象名称、标识或原目录"
          @input="onQueryInput"
          @keyup.enter="emit('refresh')"
        />
        <button type="button" class="pane-btn" data-testid="bin-search-submit" @click="emit('refresh')">
          搜索
        </button>
      </div>
      <button
        type="button"
        class="pane-btn pane-btn--primary"
        data-testid="bin-restore-selected"
        :disabled="!canRestoreSelection() || loading"
        @click="emit('restore-selected')"
      >
        ↺ 恢复选中项
      </button>
    </header>


    <p v-if="loading" class="bin-pane__hint" data-testid="bin-loading">正在加载归档记录…</p>
    <p v-else-if="items.length === 0" class="bin-pane__empty" data-testid="bin-empty">
      当前筛选条件下暂无归档记录。
    </p>

    <p v-if="truncated()" class="bin-pane__limit" data-testid="bin-truncated-note">
      归档记录较多，当前最多显示最近 200 条；请使用搜索缩小范围，数量可能并非全部归档总数。
    </p>

    <table v-if="items.length > 0" class="bin-pane__grid" data-testid="archive-bin-grid">
      <thead>
        <tr>
          <th aria-label="选择" class="bin-pane__col-check"></th>
          <th>已停用对象</th>
          <th>原归属目录</th>
          <th>停用方式</th>
          <th>时间 / 操作人</th>
        </tr>
      </thead>
      <tbody>
        <tr
          v-for="item in items"
          :key="archiveRowKey(item)"
          :data-testid="`bin-row-${item.id}`"
          :data-bin-key="archiveRowKey(item)"
          :data-unaddressable="isUnaddressable(item) ? 'true' : 'false'"
          class="bin-row"
          :class="{ 'bin-row--selected': isSelected(item), 'bin-row--historical': isUnaddressable(item) }"
          @click="onRowClick($event, item)"
        >
          <td class="bin-pane__col-check">
            <input
              type="checkbox"
              :data-testid="`bin-checkbox-${item.id}`"
              :data-bin-key="archiveRowKey(item)"
              :checked="isSelected(item)"
              :aria-label="`选择 ${labelText(item)}`"
              @click="onCheckbox($event, item)"
            />
          </td>
          <td>
            <span class="bin-row__kind">{{ archiveKindLabel(item.kind) }}</span>
            <span class="bin-row__label">{{ labelText(item) }}</span>
            <span v-if="item.kind === 'CLAIM'" class="bin-row__sub">已撤回声明</span>
            <span v-if="isUnaddressable(item)" class="bin-row__sub" data-testid="bin-historical-note">
              历史版本，当前接口无法按批次恢复该目录，请恢复最新版本或先恢复其中的实体。
            </span>
          </td>
          <td><code>{{ item.space_path || '/' }}</code></td>
          <td>{{ modeText(item) }}</td>
          <td>{{ timeText(item) }}</td>
        </tr>
      </tbody>
    </table>

    <footer class="bin-pane__footer" data-testid="bin-no-purge-note">
      为保证历史回看与审计完整，所有停用内容都会保留历史记录，不提供彻底清除。
    </footer>
  </section>
</template>

<style scoped>
.bin-pane { display: flex; flex-direction: column; flex: 1; min-width: 0; min-height: 0; padding: 12px; gap: 10px; overflow: auto; }
.bin-pane__toolbar { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
.bin-pane__search { display: flex; gap: 6px; align-items: center; }
.bin-pane__search input { background: var(--erya-bg-inset); border: 1px solid var(--erya-border-strong); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 8px; width: 240px; }
.bin-pane__tabs { display: flex; gap: 4px; border-bottom: 1px solid var(--erya-border-strong); flex-wrap: wrap; }
.bin-pane__tab { background: transparent; border: 1px solid transparent; border-bottom: none; color: var(--erya-text-secondary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 10px; cursor: pointer; }
.bin-pane__tab--active { color: var(--erya-text-primary); border-color: var(--erya-border-strong); background: var(--erya-bg-elevated); }
.bin-pane__hint, .bin-pane__empty { margin: 8px 0; font-size: 12px; color: var(--erya-text-secondary); }
.bin-pane__grid { width: 100%; border-collapse: collapse; font-size: 12px; }
.bin-pane__grid th { text-align: left; padding: 8px; border-bottom: 1px solid var(--erya-border-strong); color: var(--erya-text-secondary); }
.bin-pane__grid td { padding: 8px; border-bottom: 1px solid var(--erya-border-subtle); vertical-align: middle; }
.bin-pane__col-check { width: 28px; }
.bin-row { cursor: pointer; }
.bin-row:hover { background: var(--erya-bg-elevated); }
.bin-row--selected { background: var(--erya-signal-ice-tint); }
.bin-row--historical { opacity: 0.72; }
.bin-pane__limit { margin: 0; padding: 6px 8px; font-size: 12px; border: 1px dashed var(--erya-signal-amber); color: #e2cb9b; }
.bin-row__kind { display: inline-block; font-size: 11px; border: 1px solid var(--erya-border-strong); padding: 1px 5px; margin-right: 6px; color: var(--erya-text-secondary); }
.bin-row__label { font-weight: 500; }
.bin-row__sub { display: block; font-size: 11px; color: var(--erya-text-muted); }
.bin-pane__footer { margin-top: auto; padding-top: 8px; font-size: 12px; color: var(--erya-text-muted); border-top: 1px solid var(--erya-border-subtle); }
.pane-btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 12px; cursor: pointer; }
.pane-btn:disabled { opacity: 0.45; cursor: not-allowed; }
.pane-btn--primary:not(:disabled) { border-color: var(--erya-signal-ice); color: #bfe3f2; }
</style>
