<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { HttpOverlayApi } from '../../api/overlay'
import type { CatalogEntityMeta, CatalogSpaceNode } from '../../api/wiki'
import { visibilityLabel } from '../../api/wiki'
import { overlayState } from '../../stores/overlay'

export interface DirectoryNavObjectItem {
  entityId: string
  label: string
  objectKind: string
  ownerSpacePath: string
  visibility: string
  overlayStatus?: string
}

interface OverlayDiffNode {
  entity_id?: string
  status?: string
  name?: string
  object_kind?: string
  owner_space_path?: string
  visibility?: string
  [key: string]: unknown
}

interface OverlayEntityDetail {
  object_kind?: string
  entity_kind?: string
  owner_space_path?: string
  visibility?: string
  content_markdown?: string
  base_markdown?: string
  name?: string
  [key: string]: unknown
}

interface HydratedOverlayEntity {
  label?: string
  objectKind?: string
  ownerSpacePath?: string
  visibility?: string
}

interface OverlayGraphDiffResp {
  nodes?: OverlayDiffNode[]
  truncated?: boolean
  total_changed_entities?: number
}

const props = withDefaults(
  defineProps<{
    title?: string
    subtitle?: string
    spaces?: Record<string, CatalogSpaceNode> | null
    entityRegistry?: Record<string, CatalogEntityMeta> | null
    activeEntityId?: string
    activeSpacePath?: string
    selectedSpaceFilter?: string
    loading?: boolean
    mode?: 'wiki' | 'graph' | 'shell'
    allowCreateSpace?: boolean
    creatingSpace?: boolean
    createSpaceError?: string
  }>(),
  {
    title: '目录空间',
    subtitle: 'SPACES',
    spaces: null,
    entityRegistry: null,
    activeEntityId: '',
    activeSpacePath: '',
    selectedSpaceFilter: '',
    loading: false,
    mode: 'wiki',
    allowCreateSpace: false,
    creatingSpace: false,
    createSpaceError: '',
  },
)

const emit = defineEmits<{
  (e: 'select-entity', entityId: string): void
  (e: 'select-space', spacePath: string): void
  (e: 'refresh-catalog'): void
  (e: 'open-create-object'): void
  (
    e: 'create-space',
    payload: { space_path: string; explicit_mode?: string; vault_fence?: boolean },
  ): void
}>()

const overlayApi = new HttpOverlayApi()
const activeOverlay = computed(() => overlayState.activeOverlay)
const overlayDiffNodes = ref<Record<string, OverlayDiffNode>>({})
const overlayDiffOverlayId = ref<string | null>(null)
const overlayDiffTruncated = ref(false)
const overlayDiffTotal = ref(0)
const overlayEntityDetails = ref<Record<string, HydratedOverlayEntity>>({})
let overlayDiffController: AbortController | null = null
let overlayHydrationController: AbortController | null = null
let overlayDiffSeq = 0

const OVERLAY_HYDRATION_CONCURRENCY = 6

function normalizeOverlayStatus(status?: string): string {
  return typeof status === 'string' ? status.trim().toUpperCase() : ''
}

function overlayMark(status?: string): string {
  switch (normalizeOverlayStatus(status)) {
    case 'ADDED':
      return '+'
    case 'MODIFIED':
      return '~'
    case 'REMOVED':
      return '-'
    default:
      return ''
  }
}

function overlayMarkClass(status?: string): string {
  switch (normalizeOverlayStatus(status)) {
    case 'ADDED':
      return 'ov-add'
    case 'MODIFIED':
      return 'ov-mod'
    case 'REMOVED':
      return 'ov-del'
    default:
      return ''
  }
}

function extractMarkdownTitle(markdown?: string): string {
  if (typeof markdown !== 'string' || markdown.trim() === '') return ''
  for (const line of markdown.split(/\r?\n/)) {
    const match = line.match(/^[ \t]*#{1,6}[ \t]+(.*)$/)
    if (!match) continue
    const raw = (match[1] ?? '').replace(/[ \t]+$/, '')
    const title = (/^#+$/.test(raw) ? '' : raw.replace(/[ \t]+#+$/, '')).trim()
    if (title) return title
  }
  return ''
}

function normalizeOverlayKind(kind?: string): string {
  const value = typeof kind === 'string' ? kind.trim().toLowerCase() : ''
  return value === 'process_def' ? 'process_definition' : value
}

function clearOverlaySnapshot(overlayId: string | null = null): void {
  overlayDiffOverlayId.value = overlayId
  overlayDiffNodes.value = {}
  overlayDiffTruncated.value = false
  overlayDiffTotal.value = 0
  overlayEntityDetails.value = {}
}

async function hydrateOverlayEntities(
  overlayId: string,
  nodes: OverlayDiffNode[],
  seq: number,
): Promise<void> {
  overlayHydrationController?.abort()
  const controller = new AbortController()
  overlayHydrationController = controller
  const ids = nodes
    .map((node) => node.entity_id)
    .filter((id): id is string => typeof id === 'string' && id.trim() !== '')
  let cursor = 0

  const worker = async (): Promise<void> => {
    while (cursor < ids.length) {
      const entityId = ids[cursor++]
      if (!entityId) continue
      if (
        seq !== overlayDiffSeq ||
        controller.signal.aborted ||
        overlayState.activeOverlayId !== overlayId ||
        overlayDiffOverlayId.value !== overlayId
      ) {
        return
      }
      try {
        const detail = (await overlayApi.getOverlayEntity(
          overlayId,
          entityId,
          { include_working: true },
          { signal: controller.signal },
        )) as OverlayEntityDetail | null
        if (
          seq !== overlayDiffSeq ||
          controller.signal.aborted ||
          overlayState.activeOverlayId !== overlayId ||
          overlayDiffOverlayId.value !== overlayId
        ) {
          return
        }
        if (!detail || typeof detail !== 'object') continue
        const label =
          extractMarkdownTitle(detail.content_markdown) ||
          extractMarkdownTitle(detail.base_markdown) ||
          (typeof detail.name === 'string' ? detail.name.trim() : '')
        const objectKind = normalizeOverlayKind(detail.object_kind || detail.entity_kind)
        const ownerSpacePath =
          typeof detail.owner_space_path === 'string' ? detail.owner_space_path.trim() : ''
        const visibility =
          typeof detail.visibility === 'string' ? detail.visibility.trim().toUpperCase() : ''
        if (!label && !objectKind && !ownerSpacePath && !visibility) continue
        overlayEntityDetails.value = {
          ...overlayEntityDetails.value,
          [entityId]: { label, objectKind, ownerSpacePath, visibility },
        }
      } catch {
        // Individual detail reads fall back to diff metadata or the entity ID.
      }
    }
  }

  try {
    const workerCount = Math.min(OVERLAY_HYDRATION_CONCURRENCY, ids.length)
    await Promise.all(Array.from({ length: workerCount }, () => worker()))
  } finally {
    if (overlayHydrationController === controller) {
      overlayHydrationController = null
    }
  }
}

async function loadOverlayDiff(): Promise<void> {
  const overlay = overlayState.activeOverlay
  if (!overlay?.overlay_id) {
    overlayDiffController?.abort()
    overlayDiffController = null
    overlayHydrationController?.abort()
    overlayHydrationController = null
    overlayDiffSeq += 1
    clearOverlaySnapshot()
    return
  }
  const overlayId = overlay.overlay_id
  if (overlayDiffOverlayId.value !== overlayId) {
    clearOverlaySnapshot(overlayId)
  }
  const seq = ++overlayDiffSeq
  overlayDiffController?.abort()
  overlayHydrationController?.abort()
  overlayHydrationController = null
  const controller = new AbortController()
  overlayDiffController = controller
  try {
    const resp = (await overlayApi.getOverlayGraphDiff(
      overlayId,
      { diff_only: true, include_working: true, max_nodes: 500 },
      { signal: controller.signal },
    )) as OverlayGraphDiffResp | null
    if (
      seq !== overlayDiffSeq ||
      controller.signal.aborted ||
      overlayState.activeOverlayId !== overlayId
    ) {
      return
    }
    const next: Record<string, OverlayDiffNode> = {}
    const nodes = Array.isArray(resp?.nodes) ? resp!.nodes : []
    for (const node of nodes) {
      if (node && typeof node.entity_id === 'string' && node.entity_id.trim() !== '') {
        next[node.entity_id] = node
      }
    }
    overlayDiffOverlayId.value = overlayId
    overlayDiffNodes.value = next
    overlayDiffTruncated.value = resp?.truncated === true
    const total = Number(resp?.total_changed_entities ?? 0)
    overlayDiffTotal.value = Number.isFinite(total) ? total : 0
    void hydrateOverlayEntities(overlayId, Object.values(next), seq)
  } catch {
    if (
      seq !== overlayDiffSeq ||
      controller.signal.aborted ||
      overlayState.activeOverlayId !== overlayId
    ) {
      return
    }
    clearOverlaySnapshot(overlayId)
  } finally {
    if (overlayDiffController === controller) {
      overlayDiffController = null
    }
  }
}

watch(
  () => [
    overlayState.activeOverlayId,
    overlayState.activeOverlay?.current_rev ?? 0,
    overlayState.workingCount,
  ] as const,
  () => {
    void loadOverlayDiff()
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  overlayDiffController?.abort()
  overlayDiffController = null
  overlayHydrationController?.abort()
  overlayHydrationController = null
})

const filterText = ref('')
const expandedSpaces = ref<Record<string, boolean>>({})
const visibleEntityLimitBySpace = ref<Record<string, number>>({})
const DEFAULT_ENTITY_PAGE_SIZE = 80

function entityLimitFor(path: string): number {
  if (filterText.value.trim() !== '') return 200
  return visibleEntityLimitBySpace.value[path] ?? DEFAULT_ENTITY_PAGE_SIZE
}

function showMoreEntities(path: string): void {
  const current = visibleEntityLimitBySpace.value[path] ?? DEFAULT_ENTITY_PAGE_SIZE
  visibleEntityLimitBySpace.value = {
    ...visibleEntityLimitBySpace.value,
    [path]: current + DEFAULT_ENTITY_PAGE_SIZE,
  }
}
const createOpen = ref(false)
const newSpacePath = ref('')
const newSpaceMode = ref('')
const newSpaceVaultFence = ref(false)
const localCreateError = ref('')

function toggleCreateSpace(): void {
  createOpen.value = !createOpen.value
  localCreateError.value = ''
  if (createOpen.value) {
    const base =
      props.activeSpacePath && props.activeSpacePath !== '/'
        ? `${props.activeSpacePath}/`
        : '/'
    newSpacePath.value = base
    newSpaceMode.value = ''
    newSpaceVaultFence.value = false
  }
}

function submitCreateSpace(): void {
  const raw = newSpacePath.value.trim()
  if (!raw || raw === '/' || !raw.startsWith('/')) {
    localCreateError.value = '请输入以 / 开头的合法路径，例如 /poi/s01e04'
    return
  }
  const normalized = raw.replace(/\/+/g, '/').replace(/\/+$/, '')
  localCreateError.value = ''
  emit('create-space', {
    space_path: normalized,
    ...(newSpaceMode.value ? { explicit_mode: newSpaceMode.value } : {}),
    ...(newSpaceVaultFence.value ? { vault_fence: true } : {}),
  })
}

watch(
  () => props.creatingSpace,
  (busy, prevBusy) => {
    if (prevBusy && !busy && !props.createSpaceError) {
      createOpen.value = false
      newSpacePath.value = ''
    }
  },
)

interface SpaceRow {
  path: string
  depth: number
  label: string
  visibility: string
  vaultFence: boolean
  entities: DirectoryNavObjectItem[]
}

function objectKindGlyph(kind: string): string {
  switch (normalizeOverlayKind(kind)) {
    case 'type':
      return '⊞'
    case 'process_definition':
      return '◫'
    case 'process_instance':
      return '▸'
    case 'event':
      return '⚡'
    default:
      return '⬡'
  }
}

function objectKindClass(kind: string): string {
  switch (normalizeOverlayKind(kind)) {
    case 'type':
      return 'is-type'
    case 'process_definition':
      return 'is-process-def'
    case 'process_instance':
      return 'is-process-inst'
    case 'event':
      return 'is-event'
    default:
      return 'is-entity'
  }
}

const spaceRows = computed<SpaceRow[]>(() => {
  const spacesMap = props.spaces ?? {}
  const registry = props.entityRegistry ?? {}
  const details = overlayEntityDetails.value
  const bySpace = new Map<string, DirectoryNavObjectItem[]>()

  for (const [id, meta] of Object.entries(registry)) {
    const detail = details[id]
    const owner = (meta?.owner_space_path ?? detail?.ownerSpacePath ?? '/').trim() || '/'
    const rawMeta = meta as Record<string, unknown> | undefined
    const name =
      typeof rawMeta?.name === 'string' && rawMeta.name.trim() !== ''
        ? rawMeta.name.trim()
        : detail?.label || id
    const objectKind =
      typeof meta?.object_kind === 'string' && meta.object_kind.trim() !== ''
        ? meta.object_kind.trim()
        : detail?.objectKind || 'entity'
    const visibility =
      typeof meta?.visibility === 'string' && meta.visibility.trim() !== ''
        ? meta.visibility.trim().toUpperCase()
        : detail?.visibility || 'PUBLIC'
    const item: DirectoryNavObjectItem = {
      entityId: id,
      label: name,
      objectKind,
      ownerSpacePath: owner,
      visibility,
    }
    const list = bySpace.get(owner) ?? []
    list.push(item)
    bySpace.set(owner, list)
  }

  const overlay = overlayState.activeOverlay
  const diffOwnerMatches = Boolean(overlay?.overlay_id) && overlayDiffOverlayId.value === overlay?.overlay_id
  const diffNodes = diffOwnerMatches ? overlayDiffNodes.value : {}
  if (overlay?.space_path) {
    const targetSpace = overlay.space_path
    const seen = new Set<string>()
    for (const id of Object.keys(registry)) {
      seen.add(id)
      const diffNode = diffNodes[id]
      if (!diffNode) continue
      const meta = registry[id]
      const detail = details[id]
      const owner = (meta?.owner_space_path ?? detail?.ownerSpacePath ?? '/').trim() || '/'
      const list = bySpace.get(owner) ?? []
      const existing = list.find((item) => item.entityId === id)
      if (existing) {
        existing.overlayStatus = normalizeOverlayStatus(diffNode.status)
        if (existing.label === id && detail?.label) {
          existing.label = detail.label
        }
        if (existing.objectKind === 'entity' && detail?.objectKind) {
          existing.objectKind = detail.objectKind
        }
      }
    }
    for (const [id, node] of Object.entries(diffNodes)) {
      if (seen.has(id)) continue
      const detail = details[id]
      const owner =
        typeof node.owner_space_path === 'string' && node.owner_space_path.trim()
          ? node.owner_space_path.trim()
          : detail?.ownerSpacePath || targetSpace
      const rawName = node.name
      const label =
        typeof rawName === 'string' && rawName.trim()
          ? rawName.trim()
          : detail?.label || id
      const objectKind =
        typeof node.object_kind === 'string' && node.object_kind.trim()
          ? node.object_kind.trim()
          : detail?.objectKind || 'entity'
      const visibility =
        typeof node.visibility === 'string' && node.visibility.trim()
          ? node.visibility.trim().toUpperCase()
          : detail?.visibility || 'PUBLIC'
      const item: DirectoryNavObjectItem = {
        entityId: id,
        label,
        objectKind,
        ownerSpacePath: owner,
        visibility,
        overlayStatus: normalizeOverlayStatus(node.status),
      }
      const list = bySpace.get(owner) ?? []
      list.push(item)
      bySpace.set(owner, list)
    }
  }

  const allPaths = new Set<string>([...Object.keys(spacesMap), ...bySpace.keys()])
  const overlayTargetSpace = overlayState.activeOverlay?.space_path?.trim() || ''
  if (overlayTargetSpace) {
    allPaths.add(overlayTargetSpace)
  }
  const sortedPaths = [...allPaths].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))
  const needle = filterText.value.trim().toLowerCase()

  const rows: SpaceRow[] = []
  for (const path of sortedPaths) {
    const meta = spacesMap[path]
    const entities = (bySpace.get(path) ?? []).sort((a, b) =>
      a.label.localeCompare(b.label, 'zh-CN'),
    )
    const filteredEntities =
      needle === ''
        ? entities
        : entities.filter(
            (item) =>
              item.label.toLowerCase().includes(needle) ||
              item.entityId.toLowerCase().includes(needle),
          )
    if (needle !== '' && !path.toLowerCase().includes(needle) && filteredEntities.length === 0) {
      continue
    }
    const segments = path === '/' ? [] : path.replace(/^\/+/, '').split('/')
    const depth = segments.length
    const label = path === '/' ? '/' : segments[segments.length - 1] || path
    rows.push({
      path,
      depth,
      label,
      visibility: (meta?.package_visibility ?? 'PUBLIC').toUpperCase(),
      vaultFence: meta?.vault_fence === true,
      entities: filteredEntities,
    })
  }
  return rows
})

watch(
  () => [props.activeSpacePath, props.activeEntityId, spaceRows.value.length] as const,
  ([spacePath]) => {
    if (spacePath && expandedSpaces.value[spacePath] === undefined) {
      expandedSpaces.value = { ...expandedSpaces.value, [spacePath]: true }
    }
    if (Object.keys(expandedSpaces.value).length === 0 && spaceRows.value.length > 0) {
      const first = spaceRows.value[0]
      if (first) {
        expandedSpaces.value = { [first.path]: true }
      }
    }
  },
  { immediate: true },
)

function isExpanded(path: string): boolean {
  if (filterText.value.trim() !== '') return true
  return expandedSpaces.value[path] === true
}

function handleSpaceClick(path: string): void {
  expandedSpaces.value = {
    ...expandedSpaces.value,
    [path]: !expandedSpaces.value[path],
  }
  emit('select-space', path)
}
</script>

<template>
  <aside
    class="dir-nav"
    :class="{ 'is-overlay': Boolean(activeOverlay) }"
    :data-testid="`directory-nav-${mode}`"
    :aria-label="title"
  >
    <div class="dir-nav__header">
      <div class="dir-nav__title-group">
        <span class="dir-nav__title">{{ title }}</span>
        <span class="dir-nav__subtitle">{{ subtitle }}</span>
      </div>
      <div class="dir-nav__header-actions">
        <button
          v-if="allowCreateSpace"
          type="button"
          class="dir-nav__create-btn"
          data-testid="shell-create-space-btn"
          :aria-expanded="createOpen"
          @click="toggleCreateSpace"
        >
          + 目录
        </button>
        <button
          type="button"
          class="dir-nav__refresh"
          :disabled="loading"
          title="刷新目录树"
          data-testid="directory-nav-refresh"
          @click="emit('refresh-catalog')"
        >
          {{ loading ? '…' : '↻' }}
        </button>
      </div>
    </div>

    <div v-if="activeOverlay" class="dir-nav__overlay" data-testid="directory-nav-overlay">
      <div class="dir-nav__overlay-head">
        <span class="dir-nav__overlay-path">📁 {{ activeOverlay.space_path }}</span>
        <span class="badge b-ice">融合视图</span>
      </div>
      <button
        type="button"
        class="btn btn-sm btn-sage-solid dir-nav__overlay-create"
        @click="emit('open-create-object')"
      >
        + 在描图中新建词条
      </button>
    </div>

    <form
      v-if="allowCreateSpace && createOpen"
      class="dir-nav__create-form"
      data-testid="shell-create-space-form"
      @submit.prevent="submitCreateSpace"
    >
      <input
        v-model="newSpacePath"
        type="text"
        class="dir-nav__input"
        placeholder="例如 /poi/s01e04"
        aria-label="新目录路径"
        :disabled="creatingSpace"
      />
      <select
        v-model="newSpaceMode"
        class="dir-nav__input"
        aria-label="Agent 档位"
        :disabled="creatingSpace"
      >
        <option value="">继承上级档位</option>
        <option value="READ_ONLY">只读 (READ_ONLY)</option>
        <option value="HUMAN_REVIEW">人类审阅 (HUMAN_REVIEW)</option>
        <option value="AUTOPILOT">自动巡航 (AUTOPILOT)</option>
      </select>
      <label class="dir-nav__check">
        <input v-model="newSpaceVaultFence" type="checkbox" :disabled="creatingSpace" />
        <span>🔒 私有隔离围栏</span>
      </label>
      <p v-if="localCreateError || createSpaceError" class="dir-nav__error" role="alert">
        {{ localCreateError || createSpaceError }}
      </p>
      <div class="dir-nav__create-actions">
        <button type="submit" class="dir-nav__create-submit" :disabled="creatingSpace">
          {{ creatingSpace ? '创建中…' : '确认创建' }}
        </button>
        <button
          type="button"
          class="dir-nav__create-cancel"
          :disabled="creatingSpace"
          @click="createOpen = false"
        >
          取消
        </button>
      </div>
    </form>

    <div class="dir-nav__search">
      <input
        v-model="filterText"
        type="text"
        class="dir-nav__input"
        placeholder="筛选目录或词条…"
        aria-label="筛选目录或词条"
        data-testid="directory-nav-filter"
      />
    </div>

    <div
      v-if="mode === 'graph' && selectedSpaceFilter"
      class="dir-nav__active-filter"
      data-testid="directory-nav-active-filter"
    >
      <span class="dir-nav__filter-path">筛选：{{ selectedSpaceFilter }}</span>
      <button
        type="button"
        class="dir-nav__clear-filter"
        @click="emit('select-space', '')"
      >
        清除
      </button>
    </div>

    <div v-if="spaceRows.length === 0" class="dir-nav__empty" data-testid="directory-nav-empty">
      <p>暂未加载目录树</p>
      <button
        type="button"
        class="dir-nav__load-btn"
        :disabled="loading"
        data-testid="directory-nav-load-btn"
        @click="emit('refresh-catalog')"
      >
        {{ loading ? '加载中…' : '加载目录树' }}
      </button>
    </div>

    <ul v-else class="dir-nav__tree" role="tree">
      <li
        v-for="row in spaceRows"
        :key="row.path"
        class="dir-nav__space-item"
        role="treeitem"
        :aria-expanded="isExpanded(row.path)"
      >
        <button
          type="button"
          class="dir-nav__space-btn"
          :class="{
            'is-active':
              (mode === 'graph' && selectedSpaceFilter === row.path) ||
              ((mode === 'wiki' || mode === 'shell') && activeSpacePath === row.path),
          }"
          :style="{ paddingLeft: `${8 + Math.min(row.depth, 4) * 12}px` }"
          :title="row.path"
          :data-space-path="row.path"
          @click="handleSpaceClick(row.path)"
        >
          <span class="dir-nav__caret" aria-hidden="true">
            {{ isExpanded(row.path) ? '▾' : '▸' }}
          </span>
          <span class="dir-nav__space-label">{{ row.label }}</span>
          <span v-if="row.vaultFence" class="dir-nav__vault" title="私有隔离围栏">🔒</span>
          <span class="dir-nav__vis">{{ visibilityLabel(row.visibility) }}</span>
          <span class="dir-nav__count tabular">{{ row.entities.length }}</span>
        </button>

        <ul v-if="isExpanded(row.path) && row.entities.length > 0" class="dir-nav__entities" role="group">
          <li
            v-for="item in row.entities.slice(0, entityLimitFor(row.path))"
            :key="item.entityId"
            class="dir-nav__entity-item"
          >
            <button
              type="button"
              class="dir-nav__entity-btn"
              :class="{ 'is-current': item.entityId === activeEntityId }"
              :style="{ paddingLeft: `${22 + Math.min(row.depth, 4) * 12}px` }"
              :title="`${item.label} (${item.entityId})`"
              :data-entity-id="item.entityId"
              @click="emit('select-entity', item.entityId)"
            >
              <span
                class="dir-nav__glyph"
                :class="objectKindClass(item.objectKind)"
                aria-hidden="true"
              >
                {{ objectKindGlyph(item.objectKind) }}
              </span>
              <span class="dir-nav__entity-label">{{ item.label }}</span>
              <span
                v-if="item.overlayStatus && overlayMark(item.overlayStatus)"
                class="ov-mark"
                :class="overlayMarkClass(item.overlayStatus)"
              >{{ overlayMark(item.overlayStatus) }}</span>
            </button>
          </li>
          <li v-if="row.entities.length > entityLimitFor(row.path)" class="dir-nav__entity-item">
            <button
              type="button"
              class="dir-nav__more-btn"
              :style="{ paddingLeft: `${22 + Math.min(row.depth, 4) * 12}px` }"
              @click="showMoreEntities(row.path)"
            >
              显示更多（剩余 {{ row.entities.length - entityLimitFor(row.path) }} 项）…
            </button>
          </li>
        </ul>
      </li>
    </ul>

    <div
      v-if="activeOverlay && overlayDiffOverlayId === activeOverlay.overlay_id && overlayDiffTruncated"
      class="dir-nav__truncate"
      data-testid="directory-nav-truncate"
    >
      已展示前 500 / {{ overlayDiffTotal }} 项变更
    </div>
  </aside>
</template>

<style scoped>
.dir-nav {
  display: flex;
  flex-direction: column;
  width: 236px;
  min-width: 220px;
  max-width: 256px;
  flex: 0 0 236px;
  min-height: 0;
  border-right: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  color: var(--erya-text-primary);
  overflow: hidden;
}

.dir-nav__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 10px 10px 8px;
  border-bottom: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-surface);
}

.dir-nav__title-group {
  display: flex;
  align-items: baseline;
  gap: 6px;
  min-width: 0;
}

.dir-nav__title {
  font-family: var(--erya-font-display);
  font-size: 12px;
  font-weight: 700;
  letter-spacing: 0.04em;
  color: var(--erya-text-primary);
}

.dir-nav__subtitle {
  font-family: var(--erya-font-mono);
  font-size: 10px;
  color: var(--erya-text-muted);
  letter-spacing: 0.06em;
}

.dir-nav__header-actions {
  display: flex;
  align-items: center;
  gap: 4px;
}

.dir-nav__create-btn {
  height: 22px;
  padding: 0 6px;
  border: 1px solid var(--erya-signal-ice);
  background: var(--erya-signal-ice-tint);
  color: var(--erya-sig-ice-hi);
  font-size: 11px;
  font-weight: 600;
  cursor: pointer;
}

.dir-nav__create-btn:hover {
  border-color: var(--erya-sig-ice-hi);
}

.dir-nav__create-form {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  border-bottom: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-surface);
}

.dir-nav__check {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 11px;
  color: var(--erya-text-secondary);
  cursor: pointer;
}

.dir-nav__error {
  margin: 0;
  font-size: 11px;
  color: var(--erya-sig-crimson-hi);
}

.dir-nav__create-actions {
  display: flex;
  gap: 6px;
}

.dir-nav__create-submit {
  flex: 1;
  height: 24px;
  border: 1px solid var(--erya-signal-ice);
  background: var(--erya-signal-ice-tint);
  color: var(--erya-sig-ice-hi);
  font-size: 11px;
  font-weight: 600;
  cursor: pointer;
}

.dir-nav__create-cancel {
  height: 24px;
  padding: 0 8px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-elevated);
  color: var(--erya-text-secondary);
  font-size: 11px;
  cursor: pointer;
}

.dir-nav__refresh {
  width: 22px;
  height: 22px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  color: var(--erya-text-secondary);
  font-size: 12px;
  cursor: pointer;
}

.dir-nav__refresh:hover:not(:disabled) {
  border-color: var(--erya-signal-ice);
  color: var(--erya-sig-ice-hi);
}

.dir-nav__search {
  padding: 8px 10px;
  border-bottom: 1px solid var(--erya-border-subtle);
}

.dir-nav__input {
  width: 100%;
  height: 26px;
  padding: 0 8px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-void);
  color: var(--erya-text-primary);
  font-size: 11.5px;
  outline: none;
}

.dir-nav__input:focus {
  border-color: var(--erya-signal-ice);
}

.dir-nav__active-filter {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--erya-border-subtle);
  background: var(--erya-signal-ice-tint);
  font-size: 11px;
  color: var(--erya-sig-ice-hi);
}

.dir-nav__filter-path {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-family: var(--erya-font-mono);
}

.dir-nav__clear-filter {
  border: 1px solid var(--erya-signal-ice);
  background: transparent;
  color: var(--erya-sig-ice-hi);
  font-size: 10.5px;
  padding: 1px 6px;
  cursor: pointer;
}

.dir-nav__empty {
  display: grid;
  gap: 8px;
  padding: 16px 12px;
  color: var(--erya-text-muted);
  font-size: 12px;
}

.dir-nav__empty p {
  margin: 0;
}

.dir-nav__load-btn {
  height: 26px;
  padding: 0 10px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  font-size: 11.5px;
  cursor: pointer;
}

.dir-nav__load-btn:hover:not(:disabled) {
  border-color: var(--erya-signal-ice);
  color: var(--erya-sig-ice-hi);
}

.dir-nav__tree {
  list-style: none;
  margin: 0;
  padding: 6px 0;
  overflow-y: auto;
  flex: 1 1 auto;
}

.dir-nav__space-btn {
  display: flex;
  align-items: center;
  gap: 5px;
  width: 100%;
  padding: 5px 8px;
  border: none;
  border-left: 2px solid transparent;
  background: transparent;
  color: var(--erya-text-secondary);
  font-size: 12px;
  text-align: left;
  cursor: pointer;
}

.dir-nav__space-btn:hover {
  background: rgba(77, 115, 150, 0.08);
  color: var(--erya-text-primary);
}

.dir-nav__space-btn.is-active {
  border-left-color: var(--erya-signal-ice);
  background: var(--erya-signal-ice-tint);
  color: var(--erya-sig-ice-hi);
}

.dir-nav__caret {
  width: 10px;
  font-size: 10px;
  color: var(--erya-text-muted);
}

.dir-nav__space-label {
  flex: 1 1 auto;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-family: var(--erya-font-mono);
  font-size: 11.5px;
}

.dir-nav__vault {
  font-size: 10.5px;
}

.dir-nav__vis {
  font-size: 10px;
  color: var(--erya-text-muted);
  border: 1px solid var(--erya-border-subtle);
  padding: 0 4px;
  line-height: 15px;
}

.dir-nav__count {
  font-family: var(--erya-font-mono);
  font-size: 10.5px;
  color: var(--erya-text-muted);
}

.dir-nav__entities {
  list-style: none;
  margin: 0;
  padding: 0 0 4px;
}

.dir-nav__entity-btn {
  display: flex;
  align-items: center;
  gap: 6px;
  width: 100%;
  padding: 4px 8px;
  border: none;
  border-left: 2px solid transparent;
  background: transparent;
  color: var(--erya-text-secondary);
  font-size: 12px;
  text-align: left;
  cursor: pointer;
}

.dir-nav__entity-btn:hover {
  background: rgba(77, 115, 150, 0.08);
  color: var(--erya-text-primary);
}

.dir-nav__entity-btn.is-current {
  border-left-color: var(--erya-signal-crimson);
  background: var(--erya-signal-crimson-tint);
  color: var(--erya-text-primary);
  font-weight: 600;
}

.dir-nav__glyph {
  font-size: 11px;
  flex: 0 0 13px;
  text-align: center;
}

.dir-nav__glyph.is-entity {
  color: var(--erya-sig-ice-hi);
}

.dir-nav__glyph.is-type {
  color: var(--erya-neutral-slate);
}

.dir-nav__glyph.is-process-def {
  color: var(--erya-sig-amber-hi);
}

.dir-nav__glyph.is-process-inst {
  color: var(--erya-sig-sage-hi);
}

.dir-nav__glyph.is-event {
  color: var(--erya-sig-amber-hi);
}

.dir-nav__entity-label {
  flex: 1 1 auto;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.dir-nav__more-btn {
  width: 100%;
  padding: 5px 8px;
  border: none;
  background: transparent;
  color: var(--erya-sig-ice-hi);
  font-size: 11px;
  text-align: left;
  cursor: pointer;
}

.dir-nav__more-btn:hover {
  background: rgba(77, 115, 150, 0.1);
}

.dir-nav__overlay {
  display: flex;
  flex-direction: column;
  gap: 7px;
  padding: 8px 10px;
  border-bottom: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-surface);
}

.dir-nav__overlay-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.dir-nav__overlay-path {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-family: var(--erya-font-mono);
  font-size: 11px;
  color: var(--erya-text-primary);
}

.badge {
  display: inline-flex;
  align-items: center;
  padding: 1px 6px;
  border: 1px solid transparent;
  font-family: var(--erya-font-mono);
  font-size: 10px;
  font-weight: 700;
  line-height: 1.4;
  white-space: nowrap;
}

.b-ice {
  color: var(--erya-sig-ice-hi);
  background: var(--erya-signal-ice-tint);
  border-color: var(--erya-signal-ice);
}

.btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  font-size: 11.5px;
  font-weight: 600;
  cursor: pointer;
  white-space: nowrap;
}

.btn-sm {
  height: 24px;
  padding: 0 8px;
  font-size: 11px;
}

.btn-sage-solid {
  background: #366453;
  border-color: #7ec4a7;
  color: #ecf6f2;
  font-weight: 700;
}

.dir-nav__overlay-create {
  width: 100%;
}

.dir-nav.is-overlay .dir-nav__entity-btn.is-current {
  border-left-color: var(--erya-sig-ice-hi);
  background: var(--erya-bg-elevated);
  color: #dce5f0;
}

.dir-nav.is-overlay {
  width: 268px;
  min-width: 268px;
  max-width: 268px;
  flex: 0 0 268px;
}

.dir-nav.is-overlay .dir-nav__header {
  padding: 10px 12px;
  background: var(--erya-bg-inset);
}

.dir-nav.is-overlay .dir-nav__overlay {
  padding: 10px 12px;
  background: var(--erya-bg-inset);
}

.dir-nav.is-overlay .dir-nav__space-btn.is-active {
  border-left-color: var(--erya-sig-ice-hi);
  background: var(--erya-bg-elevated);
  color: #dce5f0;
}

.ov-mark {
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 700;
  padding: 0 5px;
  border: 1px solid transparent;
  flex: 0 0 auto;
}

.ov-add {
  color: #7ec4a7;
  background: rgba(66, 117, 98, 0.15);
  border-color: #427562;
}

.ov-mod {
  color: #dfb564;
  background: rgba(154, 120, 56, 0.14);
  border-color: #9a7838;
}

.ov-del {
  color: #df7b7e;
  background: rgba(158, 62, 66, 0.14);
  border-color: #9e3e42;
}

.dir-nav__truncate {
  padding: 6px 10px;
  border-top: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-surface);
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono);
  font-size: 10.5px;
  text-align: center;
}
</style>
