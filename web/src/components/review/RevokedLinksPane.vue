<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import type { CatalogResp, PeerLinkView, WikiApi } from '../../api/wiki'
import { HttpWikiApi, isApiError } from '../../api/wiki'

const props = defineProps<{
  api?: WikiApi
  spacePath?: string
  entityId?: string
  catalog?: CatalogResp | null
}>()

const emit = defineEmits<{ (e: 'count', count: number): void }>()

const fallbackApi = new HttpWikiApi()
const apiClient = computed<WikiApi>(() => props.api ?? fallbackApi)
const loadedCatalog = ref<CatalogResp | null>(null)
const status = ref<'loading' | 'ready' | 'error'>('loading')
const errorMessage = ref('')
let loadToken = 0

const catalog = computed(() => loadedCatalog.value ?? props.catalog ?? null)

const revokedLinks = computed<PeerLinkView[]>(() => {
  const links = catalog.value?.catalog?.peer_links
  if (!links) return []
  return Object.values(links)
    .filter((link) => link?.status === 'REVOKED')
    .filter((link) => {
      if (props.spacePath) {
        const matchesSpace =
          link.source_space_path === props.spacePath || link.target_space_path === props.spacePath
        if (!matchesSpace) return false
      }
      if (props.entityId) {
        const matchesEntity =
          link.source_entity_id === props.entityId || link.target_entity_id === props.entityId
        if (!matchesEntity) return false
      }
      return true
    })
    .sort((a, b) => (a.link_id ?? '').localeCompare(b.link_id ?? ''))
})

function entityLabel(entityId?: string, spacePath?: string): string {
  const id = (entityId ?? '').trim()
  if (id !== '') return id
  return (spacePath ?? '').trim() || '未知实体'
}

function usableEndpoint(entityId?: string, spacePath?: string): boolean {
  const id = (entityId ?? '').trim()
  const space = (spacePath ?? '').trim()
  return id !== '' && !id.startsWith('opaque:') && space !== ''
}

function canRelaunch(link: PeerLinkView): boolean {
  return (
    usableEndpoint(link.source_entity_id, link.source_space_path) &&
    usableEndpoint(link.target_entity_id, link.target_space_path)
  )
}

function relaunchTarget(link: PeerLinkView): { path: string; query: Record<string, string> } {
  const sourceId = (link.source_entity_id ?? '').trim()
  return {
    path: `/wiki/${encodeURIComponent(sourceId)}`,
    query: {
      action: 'link',
      revoked_link_id: (link.link_id ?? '').trim(),
      target: (link.target_entity_id ?? '').trim(),
      source_space: (link.source_space_path ?? '').trim(),
      target_space: (link.target_space_path ?? '').trim(),
      predicate: (link.predicate ?? '').trim(),
    },
  }
}

async function load(force = false): Promise<void> {
  if (!force && props.catalog) {
    loadedCatalog.value = null
    status.value = 'ready'
    return
  }
  const token = ++loadToken
  status.value = 'loading'
  errorMessage.value = ''
  try {
    const getter = apiClient.value.getCatalog
    if (!getter) throw new Error('unavailable')
    const response = await getter.call(apiClient.value)
    if (token !== loadToken) return
    loadedCatalog.value = response
    status.value = 'ready'
  } catch (error) {
    if (token !== loadToken) return
    if (loadedCatalog.value ?? props.catalog) {
      status.value = 'ready'
      return
    }
    status.value = 'error'
    errorMessage.value = isApiError(error, 403)
      ? '当前无权查看关联记录。'
      : '撤回记录加载失败，请稍后重试。'
  }
}

watch(revokedLinks, (links) => emit('count', links.length), { immediate: true })
watch(
  () => [props.spacePath, props.entityId] as const,
  () => {
    loadedCatalog.value = null
    void load()
  },
)
watch(
  () => props.catalog,
  () => {
    loadedCatalog.value = null
    if (props.catalog) status.value = 'ready'
  },
)
onMounted(() => void load())
</script>

<template>
  <section class="revoked-pane" data-testid="revoked-links-pane">
    <header class="revoked-pane__header">
      <h3>单方撤回记录</h3>
      <button type="button" class="revoked-pane__refresh" data-testid="revoked-refresh" @click="load(true)">刷新</button>
    </header>
    <p class="revoked-pane__notice" data-testid="revoked-notice">
      断开操作不可直接撤销；若双方需重新建立合作关联，请重新发起一次新的关联申请。
    </p>
    <p v-if="status === 'loading'" class="revoked-pane__state">正在加载撤回记录…</p>
    <p v-else-if="status === 'error'" class="revoked-pane__state revoked-pane__state--error" data-testid="revoked-error">
      {{ errorMessage }}
    </p>
    <p v-else-if="revokedLinks.length === 0" class="revoked-pane__state" data-testid="revoked-empty">
      当前范围暂无单方撤回记录。
    </p>
    <ul v-else class="revoked-pane__list">
      <li v-for="(link, index) in revokedLinks" :key="link.link_id ?? index" class="revoked-row" :data-testid="`revoked-item-${index}`">
        <div class="revoked-row__title">
          「{{ entityLabel(link.source_entity_id, link.source_space_path) }}」与「{{ entityLabel(link.target_entity_id, link.target_space_path) }}」的关联已断开
        </div>
        <div class="revoked-row__meta">
          <span>关系：{{ link.predicate || '关联关系' }}</span>
          <span>操作人：{{ link.revoked_by_actor || '未知操作人' }}</span>
          <span>断开目录：{{ link.revoked_by_space || '未知目录' }}</span>
        </div>
        <p class="revoked-row__reason">断开理由：{{ link.revoke_reason || '未记录理由' }}</p>
        <p class="revoked-row__audit-note" :data-testid="`revoked-audit-note-${index}`">
          历史撤回时间与下游影响暂未提供独立记录，此处仅展示当前已保存的撤回信息。
        </p>
        <RouterLink
          v-if="canRelaunch(link)"
          class="revoked-row__relaunch"
          :data-testid="`revoke-relaunch-${index}`"
          :to="relaunchTarget(link)"
        >
          重新发起申请 →
        </RouterLink>
        <p
          v-else
          class="revoked-row__relaunch-unavailable"
          :data-testid="`revoke-relaunch-unavailable-${index}`"
        >
          部分关联端点已隐藏，无法直接重新发起申请。
        </p>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.revoked-pane { padding: 14px; color: var(--erya-text-primary); overflow-y: auto; flex: 1; }
.revoked-pane__header { display: flex; align-items: center; justify-content: space-between; margin-bottom: 8px; }
.revoked-pane__header h3 { margin: 0; font-family: var(--erya-font-display); font-size: 14px; font-weight: 600; }
.revoked-pane__refresh { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-secondary); font-size: 11px; padding: 3px 10px; cursor: pointer; }
.revoked-pane__notice { font-size: 12px; color: #e2cb9b; border: 1px solid var(--erya-signal-amber); background: rgba(154, 120, 56, 0.14); padding: 6px 8px; margin: 0 0 10px; }
.revoked-pane__state { font-size: 12px; color: var(--erya-text-secondary); }
.revoked-pane__state--error { color: #e4b6b8; }
.revoked-pane__list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 8px; }
.revoked-row { border: 1px solid var(--erya-border-subtle); background: var(--erya-bg-surface); padding: 10px; display: flex; flex-direction: column; gap: 5px; }
.revoked-row__title { font-size: 13px; color: var(--erya-text-primary); }
.revoked-row__meta { display: flex; flex-wrap: wrap; gap: 10px; font-size: 11px; color: var(--erya-text-muted); }
.revoked-row__reason { margin: 0; font-size: 12px; color: var(--erya-text-secondary); }
.revoked-row__audit-note { margin: 0; font-size: 11px; color: var(--erya-text-muted); }
.revoked-row__relaunch { color: var(--erya-signal-ice); font-size: 12px; text-decoration: none; }
.revoked-row__relaunch-unavailable { margin: 0; font-size: 12px; color: var(--erya-text-muted); }
.revoked-row__relaunch:hover { text-decoration: underline; }
</style>
