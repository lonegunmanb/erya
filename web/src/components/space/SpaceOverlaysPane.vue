<script setup lang="ts">
import { computed, inject, onBeforeUnmount, ref, watch } from 'vue'
import { routerKey } from 'vue-router'
import type { OverlayApi, OverlayMeta } from '../../api/overlay'
import { HttpOverlayApi } from '../../api/overlay'
import type { IngestApi } from '../../api/ingest'
import type { BlobMeta, BlobUploadOptions } from '../../api/wiki'
import * as overlayStore from '../../stores/overlay'
import { setSelectedSpacePath } from '../../stores/workspace'
import OverlayIngestModal from './OverlayIngestModal.vue'

const props = withDefaults(
  defineProps<{
    spacePath: string
    defaultEntityId?: string
  }>(),
  { defaultEntityId: '' },
)

const router = inject(routerKey, null)
const injectedOverlayApi = inject<OverlayApi | null>('overlayApi', null)
const injectedWikiApi = inject<{ uploadBlob?: (file: File | Blob, options: BlobUploadOptions) => Promise<BlobMeta> } | null>('wikiApi', null)
const injectedIngestApi = inject<IngestApi | null>('ingestApi', null)
let fallbackOverlayApi: OverlayApi | null = null

function overlayApi(): OverlayApi {
  if (injectedOverlayApi) return injectedOverlayApi
  if (!fallbackOverlayApi) fallbackOverlayApi = new HttpOverlayApi()
  return fallbackOverlayApi
}

type OverlayFilter = 'all' | 'draft' | 'pending' | 'applied' | 'discarded'
type OverlayCardVariant = 'draft' | 'pending' | 'applied' | 'discarded'

const filterOptions: ReadonlyArray<{ key: OverlayFilter; label: string }> = [
  { key: 'all', label: '全部' },
  { key: 'draft', label: '草稿' },
  { key: 'pending', label: '待审批' },
  { key: 'applied', label: '已合入' },
  { key: 'discarded', label: '已撤销' },
]

const STATE_COLORS: Record<OverlayCardVariant, string> = {
  draft: '#8DB4D6',
  pending: '#DFB564',
  applied: '#7EC4A7',
  discarded: '#64748B',
}

const overlays = ref<OverlayMeta[]>([])
const activeFilter = ref<OverlayFilter>('all')
const loading = ref(false)
const error = ref('')
const unavailable = ref(false)
const ingestModalOpen = ref(false)
let requestSeq = 0
let disposed = false
let ingestListShared = false

function normalizeStatus(status: unknown): string {
  return typeof status === 'string' ? status.toUpperCase() : ''
}

function cardVariant(status: unknown): OverlayCardVariant {
  const normalized = normalizeStatus(status)
  if (normalized === 'PENDING_REVIEW') return 'pending'
  if (normalized === 'APPLIED' || normalized === 'MERGED') return 'applied'
  if (normalized === 'DISCARDED') return 'discarded'
  return 'draft'
}

function stateColor(status: unknown): string {
  return STATE_COLORS[cardVariant(status)]
}

function matchesFilter(item: OverlayMeta, filter: OverlayFilter): boolean {
  if (filter === 'all') return true
  const status = normalizeStatus(item.status)
  if (filter === 'draft') return status === 'DRAFT'
  if (filter === 'pending') return status === 'PENDING_REVIEW'
  if (filter === 'applied') return status === 'APPLIED' || status === 'MERGED'
  return status === 'DISCARDED'
}

const counts = computed<Record<OverlayFilter, number>>(() => {
  const result: Record<OverlayFilter, number> = {
    all: 0,
    draft: 0,
    pending: 0,
    applied: 0,
    discarded: 0,
  }
  for (const item of overlays.value) {
    result.all += 1
    const status = normalizeStatus(item.status)
    if (status === 'DRAFT') result.draft += 1
    else if (status === 'PENDING_REVIEW') result.pending += 1
    else if (status === 'APPLIED' || status === 'MERGED') result.applied += 1
    else if (status === 'DISCARDED') result.discarded += 1
  }
  return result
})

const visibleOverlays = computed(() =>
  overlays.value.filter((item) => matchesFilter(item, activeFilter.value)),
)

function stringField(record: unknown, key: string): string {
  if (!record || typeof record !== 'object') return ''
  const value = (record as Record<string, unknown>)[key]
  if (typeof value === 'string') return value.trim()
  return value == null ? '' : String(value).trim()
}

function numberField(item: OverlayMeta, key: string): number {
  const parsed = Number(item[key])
  return Number.isFinite(parsed) ? Math.max(0, Math.trunc(parsed)) : 0
}

function currentRev(item: OverlayMeta): number {
  const rev = numberField(item, 'current_rev')
  return rev > 0 ? rev : 1
}

function updatedAt(item: OverlayMeta): string {
  return stringField(item, 'updated_at') || stringField(item, 'created_at')
}

function descriptionSummary(item: OverlayMeta): string {
  const raw = typeof item.description_markdown === 'string' ? item.description_markdown : ''
  const firstLine = raw
    .split(/\r?\n/)
    .map((line) => line.trim())
    .find((line) => line !== '')
  return firstLine || '暂无描图说明'
}

function creatorLabel(item: OverlayMeta): string {
  const explicit = stringField(item, 'creator_marker')
  if (explicit) return explicit
  const principal = item.author_principal
  const kind = stringField(principal, 'kind').toUpperCase()
  const identity = stringField(principal, 'identity_id') || stringField(item, 'updated_by')
  if (!identity) return '■ 未知用户'
  if (kind === 'AGENT' || identity.startsWith('agent:')) {
    return `▲ [BOT] ${identity.replace(/^agent:/, '')}`
  }
  return `■ ${identity.replace(/^user:/, '')}`
}

function errorDetails(caught: unknown): { message: string; unavailable: boolean } {
  const candidate = caught as { code?: unknown; status?: unknown; message?: unknown } | null
  const code = typeof candidate?.code === 'string' ? candidate.code : ''
  const status = typeof candidate?.status === 'number' ? candidate.status : 0
  if (code === 'OVERLAY_STORE_UNAVAILABLE' || status === 503) {
    return { message: '描图纸服务暂不可用，请稍后重试', unavailable: true }
  }
  if (typeof candidate?.message === 'string' && candidate.message.trim()) {
    return { message: candidate.message.trim(), unavailable: false }
  }
  return { message: '加载描图纸失败', unavailable: false }
}

async function loadOverlays(): Promise<void> {
  const seq = ++requestSeq
  const spacePath = props.spacePath
  loading.value = true
  error.value = ''
  unavailable.value = false
  overlays.value = []
  try {
    const rows = await overlayApi().listOverlays({ space_path: spacePath })
    if (disposed || seq !== requestSeq) return
    overlays.value = Array.isArray(rows) ? rows : []
  } catch (caught) {
    if (disposed || seq !== requestSeq) return
    const details = errorDetails(caught)
    error.value = details.message
    unavailable.value = details.unavailable
    overlays.value = []
  } finally {
    if (!disposed && seq === requestSeq) {
      loading.value = false
    }
  }
}

function handleCreate(): void {
  overlayStore.openCreateOverlayModal(props.spacePath)
}

function openIngestModal(): void {
  ingestModalOpen.value = true
}

function handleIngestCompleted(): void {
  if (ingestListShared) {
    ingestListShared = false
    return
  }
  void loadOverlays()
}

function handleIngestOverlaysRefreshed(payload: { spacePath: string; overlays: unknown[] }): void {
  if (payload.spacePath !== props.spacePath) return
  overlays.value = Array.isArray(payload.overlays) ? (payload.overlays as OverlayMeta[]) : []
  loading.value = false
  error.value = ''
  unavailable.value = false
  ingestListShared = true
}

function handleIngestOpenGraph(): void {
  ingestModalOpen.value = false
}

function enterGraph(item: OverlayMeta): void {
  if (!router) return
  const spacePath = stringField(item, 'space_path') || props.spacePath
  void router.push(
    `/graph?space=${encodeURIComponent(spacePath)}&overlay=${encodeURIComponent(item.overlay_id)}`,
  )
}

function editWiki(item: OverlayMeta): void {
  const entityId =
    props.defaultEntityId?.trim() ||
    stringField(item, 'default_entity_id') ||
    stringField(item, 'target_entity_id') ||
    stringField(item, 'entity_id')
  if (entityId) {
    if (!router) return
    void router.push(
      `/wiki/${encodeURIComponent(entityId)}?overlay=${encodeURIComponent(item.overlay_id)}`,
    )
    return
  }
  setSelectedSpacePath(stringField(item, 'space_path') || props.spacePath)
  if (!router) return
  void router.push(`/wiki?overlay=${encodeURIComponent(item.overlay_id)}`)
}

watch(
  () => props.spacePath,
  () => {
    activeFilter.value = 'all'
    ingestModalOpen.value = false
    void loadOverlays()
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  disposed = true
  requestSeq += 1
})
</script>

<template>
  <section class="space-overlays-pane" aria-label="描图纸" data-testid="space-overlays-pane">
    <header class="overlay-pane__toolbar">
      <div class="overlay-pane__filters" role="group" aria-label="描图纸状态筛选">
        <button
          v-for="filter in filterOptions"
          :key="filter.key"
          type="button"
          class="overlay-filter-pill"
          :class="{ 'overlay-filter-pill--active': activeFilter === filter.key }"
          :data-testid="`overlay-filter-${filter.key}`"
          :aria-pressed="activeFilter === filter.key"
          @click="activeFilter = filter.key"
        >{{ filter.label }} ({{ counts[filter.key] }})</button>
      </div>
      <div class="overlay-pane__actions">
        <button
          type="button"
          class="overlay-btn overlay-btn--ice"
          data-testid="ingest-overlay-button"
          @click="openIngestModal"
        >
          ⬆ 从文档/外链编译描图
        </button>
        <button
          type="button"
          class="overlay-btn overlay-btn--primary"
          data-testid="create-overlay-button"
          @click="handleCreate"
        >
          + 在此目录新建描图纸
        </button>
      </div>
    </header>

    <div v-if="loading" class="overlay-pane__state" data-testid="overlay-loading">
      加载描图纸…
    </div>

    <div
      v-else-if="error"
      class="overlay-pane__state overlay-pane__state--error"
      role="alert"
      data-testid="overlay-error-state"
    >
      <strong>{{ unavailable ? '描图纸服务暂不可用' : '加载描图纸失败' }}</strong>
      <p>{{ error }}</p>
      <button type="button" class="overlay-btn" data-testid="overlay-retry" @click="loadOverlays">
        重试
      </button>
    </div>

    <div
      v-else-if="overlays.length === 0"
      class="overlay-pane__state overlay-empty"
      data-testid="overlay-empty-directory"
    >
      <strong>本目录尚无描图纸</strong>
      <p>基于当前底图新建描图纸草稿，在独立 Working Buffer 中暂存改动，再提交审批或合入。</p>
      <button
        type="button"
        class="overlay-btn overlay-btn--primary"
        data-testid="empty-create-overlay"
        @click="handleCreate"
      >
        + 在此目录新建描图纸
      </button>
    </div>

    <div
      v-else-if="visibleOverlays.length === 0"
      class="overlay-pane__state overlay-empty"
      data-testid="overlay-empty-filter"
    >
      <strong>当前状态筛选下无匹配项</strong>
      <p>当前状态下没有描图纸，可重置筛选查看本目录的全部描图纸。</p>
      <button
        type="button"
        class="overlay-btn"
        data-testid="overlay-reset-filter"
        @click="activeFilter = 'all'"
      >
        重置为全部
      </button>
    </div>

    <div v-else class="overlay-list ov-list">
      <article
        v-for="item in visibleOverlays"
        :key="item.overlay_id"
        class="overlay-card ov-card"
        :class="[
          `overlay-card--${cardVariant(item.status)}`,
          { 'overlay-card--discarded-inset': cardVariant(item.status) === 'discarded' },
        ]"
        :data-testid="`overlay-card-${item.overlay_id}`"
      >
        <div
          class="overlay-card__inner"
          data-testid="overlay-card"
          :data-overlay-id="item.overlay_id"
        >
          <span
            class="overlay-card__bar"
            data-testid="overlay-card-left-bar"
            :data-state-color="stateColor(item.status)"
            :style="{ backgroundColor: stateColor(item.status) }"
          />
          <div class="overlay-card__main ov-card-main">
            <div class="overlay-card__heading">
              <strong class="overlay-card__title">◫ {{ item.title }}</strong>
              <span class="badge overlay-badge overlay-tabular" :class="overlayStore.overlayStatusBadgeClass(item.status)">
                {{ overlayStore.overlayStatusLabel(item.status) }} v{{ currentRev(item) }}
              </span>
              <span class="overlay-card__meta">{{ item.overlay_id }} · {{ updatedAt(item) }}</span>
            </div>
            <p class="overlay-card__desc">{{ descriptionSummary(item) }}</p>
            <div class="overlay-card__stats">
              <span class="badge b-sage overlay-tabular" data-testid="overlay-stat-entities">+实体 {{ numberField(item, 'added_entity_count') }}</span>
              <span class="badge b-sage overlay-tabular" data-testid="overlay-stat-statements">+声明 {{ numberField(item, 'added_statement_count') }}</span>
              <span class="badge b-ice overlay-tabular" data-testid="overlay-stat-relations">+关系 {{ numberField(item, 'added_relation_count') }}</span>
              <span class="badge b-crimson overlay-tabular" data-testid="overlay-stat-withdrawn">-撤回 {{ numberField(item, 'withdrawn_count') }}</span>
              <span class="overlay-card__author">创建/维护：{{ creatorLabel(item) }}</span>
            </div>
          </div>
          <div class="overlay-card__actions ov-card-actions">
            <template v-if="overlayStore.isActiveOverlayStatus(item.status)">
              <button
                type="button"
                class="overlay-btn overlay-btn--ice"
                :data-testid="`overlay-enter-graph-${item.overlay_id}`"
                @click="enterGraph(item)"
              >
                进入图谱叠影 →
              </button>
              <button
                type="button"
                class="overlay-btn"
                :data-testid="`overlay-edit-wiki-${item.overlay_id}`"
                @click="editWiki(item)"
              >
                词条编辑
              </button>
            </template>
            <template v-else>
              <button
                type="button"
                class="overlay-btn"
                :data-testid="`overlay-archive-${item.overlay_id}`"
                @click="enterGraph(item)"
              >
                查看归档快照
              </button>
            </template>
          </div>
        </div>
      </article>
    </div>

    <OverlayIngestModal
      v-if="ingestModalOpen"
      :open="ingestModalOpen"
      :space-path="spacePath"
      :overlay-api="overlayApi()"
      :wiki-api="injectedWikiApi"
      :ingest-api="injectedIngestApi"
      @close="ingestModalOpen = false"
      @completed="handleIngestCompleted"
      @overlays-refreshed="handleIngestOverlaysRefreshed"
      @open-graph="handleIngestOpenGraph"
    />
  </section>
</template>

<style scoped>
.space-overlays-pane {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding: 16px 20px;
  min-width: 0;
  color: #C2CCD9;
  font-family: var(--erya-font-body, 'IBM Plex Sans', 'Noto Sans SC', sans-serif);
  font-size: 13px;
  line-height: 1.5;
}

.overlay-tabular {
  font-variant-numeric: tabular-nums;
}

.overlay-pane__toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  flex-wrap: wrap;
  padding: 8px 12px;
  background: #151E2C;
  border: 1px solid #222F42;
}

.overlay-pane__filters {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.overlay-pane__actions {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.overlay-filter-pill {
  display: inline-flex;
  align-items: center;
  height: 24px;
  padding: 0 9px;
  background: #121A26;
  border: 1px solid #2F3F57;
  border-radius: 0;
  color: #8C9BAE;
  font-family: inherit;
  font-size: 11px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  cursor: pointer;
  white-space: nowrap;
}

.overlay-filter-pill:hover {
  border-color: #8DB4D6;
  color: #DCE5F0;
}

.overlay-filter-pill--active {
  background: rgba(77, 115, 150, 0.16);
  border-color: #8DB4D6;
  color: #DCE5F0;
}

.overlay-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
  background: #1B2638;
  border: 1px solid #2F3F57;
  border-radius: 0;
  color: #C2CCD9;
  font-family: inherit;
  font-size: 11.5px;
  font-weight: 600;
  white-space: nowrap;
  cursor: pointer;
}

.overlay-btn:hover {
  border-color: #8DB4D6;
  color: #DCE5F0;
}

.overlay-btn--primary {
  background: #4D7396;
  border-color: #8DB4D6;
  color: #F1F6FB;
  font-weight: 700;
}

.overlay-btn--primary:hover {
  background: #5A84A9;
  color: #FFFFFF;
}

.overlay-btn--ice {
  background: rgba(77, 115, 150, 0.16);
  border-color: #4D7396;
  color: #8DB4D6;
  font-weight: 700;
}

.overlay-btn--ice:hover {
  border-color: #8DB4D6;
  background: rgba(77, 115, 150, 0.24);
}

.overlay-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.overlay-card {
  position: relative;
  background: #151E2C;
  border: 1px solid #2F3F57;
  border-left: 3px solid #8DB4D6;
  padding: 13px 16px;
  color: #C2CCD9;
}

.overlay-card--draft {
  border-left-color: #8DB4D6;
}

.overlay-card--pending {
  border-left-color: #DFB564;
}

.overlay-card--applied {
  border-left-color: #7EC4A7;
}

.overlay-card--discarded {
  border-left-color: #64748B;
}

.overlay-card--discarded-inset {
  background: #121A26;
}

.overlay-card__inner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  min-width: 0;
}

.overlay-card__bar {
  position: absolute;
  left: -3px;
  top: -1px;
  bottom: -1px;
  display: block;
  width: 3px;
}

.overlay-card--draft .overlay-card__bar {
  background: #8DB4D6;
}

.overlay-card--pending .overlay-card__bar {
  background: #DFB564;
}

.overlay-card--applied .overlay-card__bar {
  background: #7EC4A7;
}

.overlay-card--discarded .overlay-card__bar {
  background: #64748B;
}

.overlay-card__main {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
  flex: 1;
}

.overlay-card__heading {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.overlay-card__title {
  color: #DCE5F0;
  font-size: 14.5px;
  font-weight: 700;
}

.overlay-card__meta {
  color: #8394A9;
  font-family: var(--erya-font-mono, 'JetBrains Mono', 'Noto Sans SC', monospace);
  font-size: 10.5px;
}

.overlay-card__desc {
  margin: 0;
  color: #8C9BAE;
  font-size: 12px;
  line-height: 1.5;
  overflow-wrap: anywhere;
}

.overlay-card__stats {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.overlay-card__author {
  margin-left: 4px;
  color: #8394A9;
  font-size: 11px;
}

.overlay-card__actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  flex-wrap: wrap;
  flex-shrink: 0;
}

.badge {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 6px;
  border: 1px solid transparent;
  border-radius: 0;
  font-family: var(--erya-font-mono, 'JetBrains Mono', 'Noto Sans SC', monospace);
  font-size: 10px;
  font-weight: 700;
  line-height: 1.25;
  white-space: nowrap;
}

.overlay-badge {
  font-size: 10px;
}

.b-ice {
  background: rgba(77, 115, 150, 0.16);
  border-color: #4D7396;
  color: #8DB4D6;
}

.b-sage {
  background: rgba(66, 117, 98, 0.18);
  border-color: #427562;
  color: #7EC4A7;
}

.b-amber {
  background: rgba(154, 120, 56, 0.16);
  border-color: #9A7838;
  color: #DFB564;
}

.b-crimson {
  background: rgba(158, 62, 66, 0.16);
  border-color: #9E3E42;
  color: #DF7B7E;
}

.b-slate {
  background: rgba(100, 116, 139, 0.16);
  border-color: #64748B;
  color: #8C9BAE;
}

.overlay-pane__state {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
  padding: 24px 18px;
  background: #121A26;
  border: 1px dashed #2F3F57;
  color: #8C9BAE;
  text-align: center;
}

.overlay-pane__state strong {
  color: #DCE5F0;
  font-size: 13.5px;
}

.overlay-pane__state p {
  margin: 0;
  font-size: 12px;
  line-height: 1.55;
}

.overlay-pane__state--error {
  background: rgba(158, 62, 66, 0.08);
  border-color: rgba(158, 62, 66, 0.72);
  color: #DF7B7E;
}

.overlay-pane__state--error strong {
  color: #DF7B7E;
}
</style>
