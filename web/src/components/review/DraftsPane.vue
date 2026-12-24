<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import type { CatalogResp, UserDraft, WikiApi } from '../../api/wiki'
import { HttpWikiApi, isApiError } from '../../api/wiki'

const props = defineProps<{
  api?: WikiApi
  spacePath?: string
  entityId?: string
  catalog?: CatalogResp | null
}>()

const emit = defineEmits<{
  (e: 'count', count: number): void
  (e: 'refresh'): void
}>()

const fallbackApi = new HttpWikiApi()
const apiClient = computed<WikiApi>(() => props.api ?? fallbackApi)
const drafts = ref<UserDraft[]>([])
const status = ref<'loading' | 'ready' | 'error'>('loading')
const errorMessage = ref('')
const deletingId = ref('')
const confirmId = ref('')
let loadToken = 0

const visibleDrafts = computed(() => {
  return drafts.value.filter((draft) => {
    if (props.entityId && draft.entity_id !== props.entityId) return false
    if (props.spacePath) {
      const owner = props.catalog?.catalog?.entity_registry?.[draft.entity_id]?.owner_space_path
      if (owner && owner !== props.spacePath) return false
    }
    return true
  })
})

function ownerSpace(draft: UserDraft): string {
  return props.catalog?.catalog?.entity_registry?.[draft.entity_id]?.owner_space_path ?? '未知目录'
}

function formatTime(raw?: string): string {
  if (!raw) return '未知时间'
  const parsed = new Date(raw)
  return Number.isNaN(parsed.getTime()) ? raw : parsed.toLocaleString('zh-CN', { hour12: false })
}

async function load(): Promise<void> {
  const token = ++loadToken
  status.value = 'loading'
  errorMessage.value = ''
  try {
    const lister = apiClient.value.listDrafts
    if (!lister) throw new Error('unavailable')
    const response = await lister.call(apiClient.value)
    if (token !== loadToken) return
    drafts.value = Array.isArray(response?.drafts) ? response.drafts : []
    status.value = 'ready'
  } catch (error) {
    if (token !== loadToken) return
    drafts.value = []
    status.value = 'error'
    errorMessage.value = isApiError(error, 403)
      ? '仅登录用户可查看自己的草稿。'
      : '草稿加载失败，请稍后重试。'
  }
}

async function removeDraft(draft: UserDraft): Promise<void> {
  if (deletingId.value) return
  if (confirmId.value !== draft.entity_id) {
    confirmId.value = draft.entity_id
    return
  }
  deletingId.value = draft.entity_id
  errorMessage.value = ''
  try {
    await apiClient.value.deleteDraft(draft.entity_id)
    drafts.value = drafts.value.filter((row) => row.entity_id !== draft.entity_id)
    confirmId.value = ''
  } catch (error) {
    errorMessage.value = isApiError(error, 403)
      ? '仅草稿所有者可废弃该草稿。'
      : '废弃草稿失败，请稍后重试。'
  } finally {
    deletingId.value = ''
  }
}

watch(visibleDrafts, (rows) => emit('count', rows.length), { immediate: true })
watch(() => [props.spacePath, props.entityId] as const, () => void load())
onMounted(() => void load())
</script>

<template>
  <section class="drafts-pane" data-testid="drafts-pane">
    <header class="drafts-pane__header">
      <h3>我的草稿</h3>
      <button type="button" class="drafts-pane__refresh" data-testid="drafts-refresh" @click="load">刷新</button>
    </header>
    <p v-if="status === 'loading'" class="drafts-pane__state">正在加载草稿…</p>
    <p v-else-if="status === 'error'" class="drafts-pane__state drafts-pane__state--error" data-testid="drafts-error">
      {{ errorMessage }}
    </p>
    <p v-else-if="visibleDrafts.length === 0" class="drafts-pane__state" data-testid="drafts-empty">
      当前范围暂无未提交的编辑草稿。
    </p>
    <ul v-else class="drafts-pane__list">
      <li v-for="(draft, index) in visibleDrafts" :key="draft.entity_id" class="draft-row" :data-testid="`draft-item-${index}`">
        <div class="draft-row__meta">
          <span class="draft-row__entity">{{ draft.entity_id }}</span>
          <span class="draft-row__space">{{ ownerSpace(draft) }}</span>
          <span class="draft-row__time">最后保存：{{ formatTime(draft.updated_at) }}</span>
        </div>
        <p class="draft-row__summary">{{ draft.summary || '未填写变更摘要' }}</p>
        <div class="draft-row__actions">
          <RouterLink
            class="draft-row__continue"
            :data-testid="`draft-continue-${index}`"
            :to="{ path: `/wiki/${encodeURIComponent(draft.entity_id)}`, query: { tab: 'edit' } }"
          >
            继续编辑 →
          </RouterLink>
          <button
            type="button"
            class="draft-row__delete"
            :data-testid="`draft-delete-${index}`"
            :disabled="deletingId === draft.entity_id"
            @click="removeDraft(draft)"
          >
            {{ confirmId === draft.entity_id ? '确认废弃' : '废弃草稿' }}
          </button>
        </div>
      </li>
    </ul>
    <p v-if="errorMessage && status === 'ready'" class="drafts-pane__state drafts-pane__state--error">{{ errorMessage }}</p>
  </section>
</template>

<style scoped>
.drafts-pane { padding: 14px; color: var(--erya-text-primary); overflow-y: auto; flex: 1; }
.drafts-pane__header { display: flex; align-items: center; justify-content: space-between; margin-bottom: 10px; }
.drafts-pane__header h3 { margin: 0; font-family: var(--erya-font-display); font-size: 14px; font-weight: 600; }
.drafts-pane__refresh { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-secondary); font-size: 11px; padding: 3px 10px; cursor: pointer; }
.drafts-pane__state { font-size: 12px; color: var(--erya-text-secondary); }
.drafts-pane__state--error { color: #e4b6b8; }
.drafts-pane__list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 8px; }
.draft-row { border: 1px solid var(--erya-border-subtle); background: var(--erya-bg-surface); padding: 10px; display: flex; flex-direction: column; gap: 6px; }
.draft-row__meta { display: flex; flex-wrap: wrap; gap: 8px; font-size: 11px; color: var(--erya-text-muted); }
.draft-row__entity { color: var(--erya-text-primary); font-size: 13px; }
.draft-row__summary { margin: 0; font-size: 12px; color: var(--erya-text-secondary); }
.draft-row__actions { display: flex; gap: 10px; align-items: center; }
.draft-row__continue { color: var(--erya-signal-ice); font-size: 12px; text-decoration: none; }
.draft-row__continue:hover { text-decoration: underline; }
.draft-row__delete { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-secondary); font-size: 11px; padding: 3px 8px; cursor: pointer; }
</style>
