<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import type {
  EpistemicStatus,
  EvalSnapshot,
  GroundedFact,
  QuerySpaceResp,
  Revision,
  RevisionDiff,
  WikiApi,
} from '../../api/wiki'
import { epistemicStatusLabel } from '../../api/wiki'

const props = defineProps<{
  api: WikiApi
  spacePath: string
}>()

const emit = defineEmits<{
  (e: 'jump-to-version', revision: Revision): void
  (e: 'count', total: number): void
}>()

const PAGE_SIZE = 10

interface ComparisonRow {
  fact_key: string
  beforeLabel: string
  afterLabel: string
  beforeStatus?: EpistemicStatus
  afterStatus?: EpistemicStatus
  before_roots: string[]
  after_roots: string[]
  changed: boolean
  contextOnly: boolean
}

const revisions = ref<Revision[]>([])
const total = ref(0)
const countStatus = ref<'loading' | 'known' | 'unavailable'>('loading')
const currentPage = ref(0)
const revisionById = ref<Record<number, Revision>>({})
const loading = ref(false)
const loadError = ref('')
const selectedIds = ref<number[]>([])
const comparing = ref(false)
const diffError = ref('')
const diff = ref<RevisionDiff | null>(null)
const diffFromId = ref<number | null>(null)
const diffToId = ref<number | null>(null)
const onlyChanged = ref(false)
const fromSnapshot = ref<EvalSnapshot | null>(null)
const toSnapshot = ref<EvalSnapshot | null>(null)
const snapshotNotice = ref('')
let compareToken = 0

const hasMore = computed(() => total.value > (currentPage.value + 1) * PAGE_SIZE)
const pageStart = computed(() =>
  revisions.value.length === 0 ? 0 : currentPage.value * PAGE_SIZE + 1,
)
const pageEnd = computed(() => currentPage.value * PAGE_SIZE + revisions.value.length)
const canCompare = computed(() => selectedIds.value.length === 2 && !comparing.value)

function uniqueSorted(values: Array<string | undefined> | undefined): string[] {
  return Array.from(new Set((values ?? []).filter((value): value is string => typeof value === 'string'))).sort()
}

function factRoots(fact: GroundedFact): string[] {
  return uniqueSorted([
    ...(fact.supporting_root_obs_ids ?? []),
    ...(fact.refuting_root_obs_ids ?? []),
  ])
}

function snapshotFacts(snapshot: EvalSnapshot | null): Record<string, GroundedFact> {
  if (!snapshot) {
    return {}
  }
  if (snapshot.facts && Object.keys(snapshot.facts).length > 0) {
    return snapshot.facts
  }
  const map: Record<string, GroundedFact> = {}
  for (const fact of snapshot.ordered_facts ?? []) {
    map[fact.fact_key] = fact
  }
  return map
}

const comparisonRows = computed<ComparisonRow[]>(() => {
  const changes = diff.value?.changes ?? []
  if (onlyChanged.value) {
    return changes
      .filter(
        (change) =>
          change.before_status !== change.after_status ||
          (change.added_roots?.length ?? 0) > 0 ||
          (change.removed_roots?.length ?? 0) > 0,
      )
      .map((change) => ({
        fact_key: change.fact_key,
        beforeLabel: epistemicStatusLabel(change.before_status),
        afterLabel: epistemicStatusLabel(change.after_status),
        beforeStatus: change.before_status,
        afterStatus: change.after_status,
        before_roots: uniqueSorted(change.removed_roots),
        after_roots: uniqueSorted(change.added_roots),
        changed: true,
        contextOnly: false,
      }))
  }
  const rows: ComparisonRow[] = []
  const diffKeys = new Set<string>()
  for (const change of changes) {
    diffKeys.add(change.fact_key)
    const beforeRoots = uniqueSorted(change.removed_roots)
    const afterRoots = uniqueSorted(change.added_roots)
    const changed =
      change.before_status !== change.after_status ||
      beforeRoots.length > 0 ||
      afterRoots.length > 0
    rows.push({
      fact_key: change.fact_key,
      beforeLabel: epistemicStatusLabel(change.before_status),
      afterLabel: epistemicStatusLabel(change.after_status),
      beforeStatus: change.before_status,
      afterStatus: change.after_status,
      before_roots: beforeRoots,
      after_roots: afterRoots,
      changed,
      contextOnly: false,
    })
  }
  const fromFacts = snapshotFacts(fromSnapshot.value)
  const toFacts = snapshotFacts(toSnapshot.value)
  const contextKeys = new Set<string>([...Object.keys(fromFacts), ...Object.keys(toFacts)])
  for (const key of contextKeys) {
    if (diffKeys.has(key)) {
      continue
    }
    const fromFact = fromFacts[key]
    const toFact = toFacts[key]
    rows.push({
      fact_key: key,
      beforeLabel: fromFact ? epistemicStatusLabel(fromFact.status) : '不存在',
      afterLabel: toFact ? epistemicStatusLabel(toFact.status) : '不存在',
      beforeStatus: fromFact?.status,
      afterStatus: toFact?.status,
      before_roots: fromFact ? factRoots(fromFact) : [],
      after_roots: toFact ? factRoots(toFact) : [],
      changed: false,
      contextOnly: true,
    })
  }
  return rows.sort((a, b) => a.fact_key.localeCompare(b.fact_key))
})

const hasCurrentOntologyContext = computed(() =>
  comparisonRows.value.some((row) => row.contextOnly),
)

function approvalLabel(decision: string): string {
  switch (decision) {
    case 'APPROVED':
      return '已批准'
    case 'REJECTED':
      return '已驳回'
    case 'PENDING':
      return '待审批'
    default:
      return '审批记录'
  }
}

function actionLabels(revision: Revision): string[] {
  const labels: string[] = []
  if ((revision.added_obs_ids?.length ?? 0) > 0) {
    labels.push('新增依据')
  }
  if ((revision.added_claim_ids?.length ?? 0) > 0) {
    labels.push('新增声明')
  }
  if ((revision.added_link_ids?.length ?? 0) > 0) {
    labels.push('关联变更')
  }
  if ((revision.added_tombstone_ids?.length ?? 0) > 0) {
    labels.push('移除记录')
  }
  if (revision.approved_by) {
    labels.push('审批记录')
  }
  return labels
}

function authorName(revision: Revision): string {
  const id = revision.author?.identity_id
  return typeof id === 'string' && id.trim() !== '' ? id : '未知作者'
}

function initialOfAuthor(revision: Revision): string {
  return revision.is_bot ? '▲' : '■'
}

async function loadPage(pageIndex: number): Promise<void> {
  if (props.spacePath.trim() === '') {
    revisions.value = []
    total.value = 0
    countStatus.value = 'unavailable'
    return
  }
  loading.value = true
  loadError.value = ''
  try {
    let knownTotal = total.value
    if (countStatus.value !== 'known') {
      const probe: QuerySpaceResp = await props.api.querySpace({
        space_path: props.spacePath,
        kind: 'REVISIONS',
        offset: 0,
        limit: 1,
      })
      const probeList = Array.isArray(probe.revisions) ? probe.revisions : []
      knownTotal = typeof probe.total === 'number' ? probe.total : probeList.length
      total.value = knownTotal
      countStatus.value = 'known'
      emit('count', knownTotal)
    }
    if (knownTotal === 0) {
      revisions.value = []
      currentPage.value = 0
      return
    }
    const start = Math.max(0, knownTotal - (pageIndex + 1) * PAGE_SIZE)
    const end = Math.max(0, knownTotal - pageIndex * PAGE_SIZE)
    const limit = end - start
    if (limit <= 0) {
      revisions.value = []
      currentPage.value = pageIndex
      return
    }
    const response: QuerySpaceResp = await props.api.querySpace({
      space_path: props.spacePath,
      kind: 'REVISIONS',
      offset: start,
      limit,
    })
    const list = Array.isArray(response.revisions) ? response.revisions : []
    const ordered = list.slice(0, limit).reverse()
    revisions.value = ordered
    currentPage.value = pageIndex
    const nextMeta = { ...revisionById.value }
    for (const revision of ordered) {
      nextMeta[revision.rev_id] = revision
    }
    revisionById.value = nextMeta
  } catch {
    loadError.value = '加载修订历史失败，请稍后重试'
    if (countStatus.value !== 'known') {
      countStatus.value = 'unavailable'
    }
  } finally {
    loading.value = false
  }
}

function goPrevious(): void {
  if (currentPage.value <= 0 || loading.value) {
    return
  }
  void loadPage(currentPage.value - 1)
}

function goNext(): void {
  if (!hasMore.value || loading.value) {
    return
  }
  void loadPage(currentPage.value + 1)
}

function toggleSelect(revId: number): void {
  const index = selectedIds.value.indexOf(revId)
  if (index >= 0) {
    selectedIds.value = selectedIds.value.filter((id) => id !== revId)
    return
  }
  if (selectedIds.value.length >= 2) {
    return
  }
  selectedIds.value = [...selectedIds.value, revId]
}

function isSelected(revId: number): boolean {
  return selectedIds.value.includes(revId)
}

async function fetchRevisionSnapshot(seq: number): Promise<EvalSnapshot | null> {
  try {
    const response = await props.api.querySpace({
      space_path: props.spacePath,
      kind: 'EVAL_SNAPSHOT',
      eval_opts: { AsOfSeq: seq },
    })
    const snapshot = response.snapshot
    if (!snapshot || snapshot.as_of_seq !== seq) {
      return null
    }
    return snapshot
  } catch {
    return null
  }
}

async function compareSelected(): Promise<void> {
  if (!canCompare.value) {
    return
  }
  const sorted = [...selectedIds.value].sort((a, b) => a - b)
  const fromId = sorted[0]
  const toId = sorted[1]
  const token = ++compareToken
  comparing.value = true
  diffError.value = ''
  snapshotNotice.value = ''
  fromSnapshot.value = null
  toSnapshot.value = null
  try {
    const response = await props.api.querySpace({
      space_path: props.spacePath,
      kind: 'REVISION_DIFF',
      from_rev_id: fromId,
      to_rev_id: toId,
    })
    if (token !== compareToken) {
      return
    }
    diff.value = response.diff ?? {
      from_rev_id: fromId,
      to_rev_id: toId,
      changes: [],
    }
    diffFromId.value = response.diff?.from_rev_id ?? fromId
    diffToId.value = response.diff?.to_rev_id ?? toId

    const fromSeq = revisionById.value[fromId]?.committed_at_seq
    const toSeq = revisionById.value[toId]?.committed_at_seq
    if (typeof fromSeq !== 'number' || typeof toSeq !== 'number') {
      snapshotNotice.value = '缺少版本提交序号，无法加载完整事实快照。'
      return
    }
    const [fromSnap, toSnap] = await Promise.all([
      fetchRevisionSnapshot(fromSeq),
      fetchRevisionSnapshot(toSeq),
    ])
    if (token !== compareToken) {
      return
    }
    fromSnapshot.value = fromSnap
    toSnapshot.value = toSnap
    if (!fromSnap || !toSnap) {
      snapshotNotice.value = '未能加载授权版本快照，完整对比仅显示修订差异中的事实变更。'
    }
  } catch {
    if (token === compareToken) {
      diffError.value = '加载版本对比失败，请稍后重试'
    }
  } finally {
    if (token === compareToken) {
      comparing.value = false
    }
  }
}

function jumpToRevision(revision: Revision): void {
  emit('jump-to-version', revision)
}

onMounted(() => {
  void loadPage(0)
})

watch(
  () => props.spacePath,
  (next, prev) => {
    if (next !== prev) {
      compareToken++
      comparing.value = false
      selectedIds.value = []
      revisionById.value = {}
      diff.value = null
      fromSnapshot.value = null
      toSnapshot.value = null
      snapshotNotice.value = ''
      total.value = 0
      countStatus.value = 'loading'
      currentPage.value = 0
      revisions.value = []
      void loadPage(0)
    }
  },
)
</script>

<template>
  <section class="wiki-history" data-testid="wiki-history-pane">
    <header class="wiki-history__header">
      <div>
        <h2 class="wiki-history__title">修订历史</h2>
        <p class="wiki-history__subtitle">
          <template v-if="countStatus === 'known'">
            共 {{ total }} 条修订<span v-if="revisions.length > 0"> · 当前显示第 {{ pageStart }}–{{ pageEnd }} 条</span>
          </template>
          <template v-else-if="countStatus === 'loading'">正在统计修订总数…</template>
          <template v-else>修订总数暂不可用</template>
        </p>
      </div>
      <button
        type="button"
        class="wiki-history__compare"
        data-testid="compare-revisions"
        :disabled="!canCompare"
        @click="compareSelected"
      >
        {{ comparing ? '对比中…' : '对比所选版本' }}
      </button>
    </header>

    <p v-if="loadError" class="wiki-history__error" role="alert">{{ loadError }}</p>
    <p v-if="loading" class="wiki-history__loading">正在加载修订历史…</p>

    <ul v-if="revisions.length > 0" class="wiki-history__list">
      <li
        v-for="revision in revisions"
        :key="revision.rev_id"
        class="wiki-history__item"
        :class="{ 'is-selected': isSelected(revision.rev_id) }"
      >
        <div class="wiki-history__item-head">
          <span class="wiki-history__glyph" :class="{ 'is-bot': revision.is_bot }">
            {{ initialOfAuthor(revision) }}
          </span>
          <span class="wiki-history__rev-id">版本 #{{ revision.rev_id }}</span>
          <span v-if="revision.is_bot" class="wiki-history__bot-tag">[BOT]</span>
          <span class="wiki-history__author">{{ authorName(revision) }}</span>
          <span
            v-for="label in actionLabels(revision)"
            :key="label"
            class="wiki-history__action"
          >{{ label }}</span>
          <span class="wiki-history__seq">提交序号 #{{ revision.committed_at_seq }}</span>
        </div>
        <p class="wiki-history__summary">{{ revision.summary || '无摘要' }}</p>
        <p v-if="revision.approved_by" class="wiki-history__approval">
          审批：{{ approvalLabel(revision.approved_by.decision) }} ·
          {{ revision.approved_by.reviewer?.identity_id || '未知审批人' }}
          <template v-if="revision.approved_by.comment"> · {{ revision.approved_by.comment }}</template>
        </p>
        <div class="wiki-history__item-actions">
          <label class="wiki-history__select">
            <input
              type="checkbox"
              :checked="isSelected(revision.rev_id)"
              :disabled="!isSelected(revision.rev_id) && selectedIds.length >= 2"
              :data-rev-id="revision.rev_id"
              @change="toggleSelect(revision.rev_id)"
            />
            选择对比
          </label>
          <button
            type="button"
            class="wiki-history__jump"
            @click="jumpToRevision(revision)"
          >
            查看该历史版本
          </button>
        </div>
      </li>
    </ul>
    <p v-else-if="!loading && !loadError" class="wiki-history__empty">暂无修订记录</p>

    <nav class="wiki-history__pagination" aria-label="修订历史分页">
      <button
        type="button"
        class="wiki-history__page-button"
        data-testid="revisions-prev"
        :disabled="currentPage <= 0 || loading"
        @click="goPrevious"
      >
        上一页
      </button>
      <span class="wiki-history__page-indicator">
        第 {{ currentPage + 1 }} 页 · 每页 {{ PAGE_SIZE }} 条 · 已加载 {{ revisions.length }} 条
      </span>
      <button
        type="button"
        class="wiki-history__page-button"
        data-testid="revisions-next"
        :disabled="!hasMore || loading"
        @click="goNext"
      >
        下一页
      </button>
    </nav>

    <p v-if="diffError" class="wiki-history__error" role="alert">{{ diffError }}</p>

    <section v-if="diff" class="wiki-diff" data-testid="revision-diff">
      <header class="wiki-diff__header">
        <div>
          <h3 class="wiki-diff__title">
            版本 #{{ diffFromId ?? diff.from_rev_id }} → 版本 #{{ diffToId ?? diff.to_rev_id }}
          </h3>
          <p class="wiki-diff__scope">事实对比（变更以修订差异为准；当前生效规则快照仅作上下文参考）</p>
        </div>
        <div class="wiki-diff__toggle" role="group" aria-label="对比模式">
          <button
            type="button"
            class="wiki-diff__toggle-button"
            :class="{ 'is-active': !onlyChanged }"
            data-testid="diff-full"
            @click="onlyChanged = false"
          >
            全文对比
          </button>
          <button
            type="button"
            class="wiki-diff__toggle-button"
            :class="{ 'is-active': onlyChanged }"
            data-testid="diff-changes-only"
            @click="onlyChanged = true"
          >
            仅看变更
          </button>
        </div>
      </header>

      <p v-if="snapshotNotice" class="wiki-history__notice" data-testid="diff-snapshot-notice">
        {{ snapshotNotice }}
      </p>
      <p
        v-if="!onlyChanged && hasCurrentOntologyContext"
        class="wiki-history__notice"
        data-testid="diff-current-ontology-note"
      >
        “当前本体上下文”来自当前生效规则在历史序号上的快照，不代表两个修订当时的推演结论。
      </p>
      <p v-if="comparisonRows.length === 0" class="wiki-history__empty">
        {{ onlyChanged ? '两个版本之间没有事实差异' : '两个版本均无可用事实记录' }}
      </p>
      <div v-else class="wiki-diff__grid">
        <div
          v-for="row in comparisonRows"
          :key="row.fact_key"
          class="wiki-diff__row"
          :class="{ 'is-unchanged': !row.changed && !row.contextOnly, 'is-context': row.contextOnly }"
        >
          <div class="wiki-diff__fact">
            {{ row.fact_key }}
            <span
              v-if="row.contextOnly"
              class="wiki-diff__context"
              data-testid="diff-current-context"
            >当前本体上下文</span>
            <span v-else-if="!row.changed" class="wiki-diff__unchanged">未变更</span>
          </div>
          <div class="wiki-diff__before">
            <span class="wiki-diff__label">{{ row.contextOnly ? '当前快照（前）' : '变更前' }}</span>
            <span class="wiki-diff__status" :data-status="row.beforeStatus">
              {{ row.beforeLabel }}
            </span>
            <span v-if="row.before_roots.length > 0" class="wiki-diff__roots">
              {{ row.contextOnly ? '当前本体根证据' : '移除根证据' }}：{{ row.before_roots.join('、') }}
            </span>
            <span v-else-if="!onlyChanged && !row.contextOnly" class="wiki-diff__roots">移除根证据：无</span>
          </div>
          <div class="wiki-diff__after">
            <span class="wiki-diff__label">{{ row.contextOnly ? '当前快照（后）' : '变更后' }}</span>
            <span class="wiki-diff__status" :data-status="row.afterStatus">
              {{ row.afterLabel }}
            </span>
            <span v-if="row.after_roots.length > 0" class="wiki-diff__roots">
              {{ row.contextOnly ? '当前本体根证据' : '新增根证据' }}：{{ row.after_roots.join('、') }}
            </span>
            <span v-else-if="!onlyChanged && !row.contextOnly" class="wiki-diff__roots">新增根证据：无</span>
          </div>
        </div>
      </div>
    </section>
  </section>
</template>

<style scoped>
.wiki-history {
  padding: 18px 24px 40px;
  display: flex;
  flex-direction: column;
  gap: 14px;
  overflow-y: auto;
  height: 100%;
  background: var(--erya-bg-void);
}

.wiki-history__header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
}

.wiki-history__title {
  margin: 0;
  font-family: var(--erya-font-display);
  font-size: 18px;
  color: var(--erya-text-primary);
}

.wiki-history__subtitle {
  margin: 4px 0 0;
  font-size: 12px;
  color: var(--erya-text-muted);
}

.wiki-history__compare {
  border: 1px solid var(--erya-signal-ice);
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  font-size: 12px;
  padding: 6px 10px;
  cursor: pointer;
}

.wiki-history__compare:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}

.wiki-history__list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.wiki-history__item {
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-surface);
  padding: 10px 12px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.wiki-history__item.is-selected {
  border-color: var(--erya-signal-ice);
}

.wiki-history__item-head {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  font-size: 12px;
}

.wiki-history__glyph {
  color: var(--erya-text-secondary);
  font-family: var(--erya-font-mono);
}

.wiki-history__glyph.is-bot {
  color: var(--erya-signal-ice);
}

.wiki-history__rev-id {
  font-family: var(--erya-font-mono);
  color: var(--erya-text-primary);
}

.wiki-history__bot-tag {
  border: 1px solid var(--erya-border-strong);
  color: var(--erya-signal-ice);
  font-size: 10px;
  padding: 0 4px;
  font-family: var(--erya-font-mono);
}

.wiki-history__author {
  color: var(--erya-text-primary);
}

.wiki-history__seq {
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono);
  margin-left: auto;
}

.wiki-history__summary {
  margin: 0;
  font-size: 13px;
  color: var(--erya-text-primary);
  line-height: 1.5;
}

.wiki-history__approval {
  margin: 0;
  font-size: 11px;
  color: var(--erya-text-secondary);
}

.wiki-history__item-actions {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding-top: 4px;
}

.wiki-history__select {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 12px;
  color: var(--erya-text-secondary);
  cursor: pointer;
}

.wiki-history__jump {
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  font-size: 12px;
  padding: 4px 8px;
  cursor: pointer;
}

.wiki-history__pagination {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  font-size: 12px;
  color: var(--erya-text-muted);
}

.wiki-history__page-button {
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-surface);
  color: var(--erya-text-primary);
  font-size: 12px;
  padding: 5px 10px;
  cursor: pointer;
}

.wiki-history__page-button:disabled {
  opacity: 0.4;
  cursor: not-allowed;
}

.wiki-history__loading,
.wiki-history__empty {
  margin: 0;
  font-size: 12px;
  color: var(--erya-text-muted);
}

.wiki-history__error {
  margin: 0;
  font-size: 12px;
  color: #e4b6b8;
  border: 1px solid var(--erya-signal-crimson);
  background: rgba(158, 62, 66, 0.14);
  padding: 8px 10px;
}

.wiki-diff {
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-surface);
  padding: 12px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.wiki-diff__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.wiki-diff__title {
  margin: 0;
  font-family: var(--erya-font-display);
  font-size: 14px;
  color: var(--erya-text-primary);
}

.wiki-diff__toggle {
  display: flex;
}

.wiki-diff__toggle-button {
  border: 1px solid var(--erya-border-strong);
  background: transparent;
  color: var(--erya-text-secondary);
  font-size: 11px;
  padding: 4px 8px;
  cursor: pointer;
}

.wiki-diff__toggle-button.is-active {
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  border-color: var(--erya-signal-ice);
}

.wiki-diff__grid {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.wiki-diff__row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 8px;
  border-top: 1px solid var(--erya-border-subtle);
  padding-top: 8px;
}

.wiki-diff__fact {
  grid-column: 1 / -1;
  font-family: var(--erya-font-mono);
  font-size: 12px;
  color: var(--erya-text-primary);
  word-break: break-word;
}

.wiki-diff__before,
.wiki-diff__after {
  border: 1px solid var(--erya-border-subtle);
  padding: 7px 8px;
  display: flex;
  flex-direction: column;
  gap: 3px;
  font-size: 12px;
}

.wiki-diff__before {
  background: rgba(158, 62, 66, 0.08);
}

.wiki-diff__after {
  background: rgba(66, 117, 98, 0.09);
}

.wiki-diff__label {
  font-size: 10px;
  color: var(--erya-text-muted);
  text-transform: uppercase;
  letter-spacing: 0.08em;
}

.wiki-diff__status {
  color: var(--erya-text-primary);
}

.wiki-diff__roots {
  font-size: 11px;
  color: var(--erya-text-secondary);
  word-break: break-word;
}
</style>
