<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import type { WikiApi, WikiObservation } from '../../api/wiki'
import { epistemicStatusLabel, visibilityLabel } from '../../api/wiki'
import MediaEvidencePlayer from '../wiki/MediaEvidencePlayer.vue'
import type { GraphApi, PeerReviewSide } from './graphApi'
import { graphMediaApi } from './graphApi'
import type { LayoutNode } from './layoutEngine'

export interface GraphPendingOverlayInfo {
  pendingId: string
  action: 'create' | 'archive'
  summary?: string
  author?: string
  spacePath?: string
}

const props = withDefaults(
  defineProps<{
    node: LayoutNode | null
    relatedNodes?: LayoutNode[]
    incidentRelations?: LayoutNode[]
    entityMeta?: { name?: string; ownerSpacePath?: string } | null
    entityNamesById?: Record<string, string>
    pendingOverlay?: GraphPendingOverlayInfo | null
    rootEntityId?: string
    api?: GraphApi
    mediaApi?: WikiApi
    canGovern?: boolean
    busy?: boolean
    stale?: boolean
    message?: string
    error?: string
  }>(),
  {
    relatedNodes: () => [],
    incidentRelations: () => [],
    entityMeta: null,
    entityNamesById: () => ({}),
    pendingOverlay: null,
    rootEntityId: '',
    api: undefined,
    mediaApi: undefined,
    canGovern: true,
    busy: false,
    stale: false,
    message: '',
    error: '',
  },
)

const emit = defineEmits<{
  'review-link': [
    payload: {
      linkId: string
      side: PeerReviewSide
      expectedVersion: number
      approve: boolean
      comment: string
    },
  ]
  'revoke-link': [payload: { linkId: string; reason: string }]
  close: []
}>()

const comment = ref('')
const reason = ref('')

watch(
  () => props.node?.id,
  () => {
    comment.value = ''
    reason.value = ''
  },
)

const resolvedMediaApi = computed<WikiApi | undefined>(() => {
  if (props.mediaApi) return props.mediaApi
  if (props.api) return graphMediaApi(props.api)
  return undefined
})

const isOpaque = computed(() => props.node?.kind === 'opaque' || props.node?.opaque === true)

const opaqueRef = computed(() => {
  const node = props.node
  if (!node) return ''
  if (node.entityId) return node.entityId
  if (node.id.startsWith('opaque:')) return node.id
  return `opaque:${node.linkId ?? node.id}`
})

const entityId = computed(() => props.node?.entityId ?? props.node?.id ?? '')
const wikiPath = computed(() => `/wiki/${encodeURIComponent(entityId.value)}`)
const spacesTarget = computed(() => {
  const space = ownerSpacePath.value || props.node?.visibleSpaces?.[0] || ''
  const id = entityId.value
  const query: Record<string, string> = {}
  if (space) query.space = space
  if (id) query.entity = id
  return Object.keys(query).length > 0 ? { path: '/spaces', query } : '/spaces'
})
const pendingWikiRoute = computed(() => {
  if (!props.pendingOverlay?.pendingId) return ''
  const base = `/wiki/pending/${encodeURIComponent(props.pendingOverlay.pendingId)}`
  const params = new URLSearchParams({ from: 'graph' })
  if (props.rootEntityId) {
    params.set('entity', props.rootEntityId)
  }
  return `${base}?${params.toString()}`
})
const entityDisplayName = computed(() => {
  const node = props.node
  if (!node) return ''
  const metaName = props.entityMeta?.name?.trim()
  if (metaName) return metaName
  const mappedName = props.entityNamesById?.[entityId.value]?.trim()
  if (mappedName && mappedName !== entityId.value) return mappedName
  if (node.displayName?.trim()) return node.displayName.trim()
  if (node.label && node.label !== entityId.value) return node.label
  return entityId.value
})
const entityHumanName = computed(() => {
  const name = entityDisplayName.value.trim()
  if (!name || name === entityId.value) return '—'
  return name
})
const ownerSpacePath = computed(() => props.entityMeta?.ownerSpacePath?.trim() ?? '')

const subject = computed(() => {
  const node = props.node
  if (!node) return '—'
  return node.fromEntity || node.entityId || '—'
})

const objectText = computed(() => {
  const node = props.node
  if (!node) return '—'
  if (node.toEntity) return node.toEntity
  if (node.args && node.args.length > 0) return node.args.join(', ')
  return node.standalone ? '（单实体事实）' : '—'
})

function linkStatusLabel(status?: string): string {
  switch ((status ?? '').toUpperCase()) {
    case 'ACTIVE':
      return '已生效'
    case 'PENDING_SOURCE':
      return '待源目录确认'
    case 'PENDING_TARGET':
      return '待目标目录确认'
    case 'REJECTED':
      return '已拒绝'
    case 'REVOKED':
      return '已撤回'
    default:
      return ''
  }
}

const linkStatusText = computed(() => linkStatusLabel(props.node?.linkStatus))

const epistemicStatusText = computed(() => {
  const node = props.node
  if (!node) return ''
  const raw = node.epistemicStatus ?? (node.standalone ? node.status : undefined)
  if (!raw) return ''
  const label = epistemicStatusLabel(raw)
  return label && label !== '未知' ? label : ''
})

const statusText = computed(() => {
  const node = props.node
  if (!node) return ''
  const linkText = linkStatusText.value
  const epistemic = epistemicStatusText.value
  if (linkText && epistemic) return `${linkText} · ${epistemic}`
  return linkText || epistemic || '—'
})

function relationStatusText(relation: LayoutNode): string {
  const link = linkStatusLabel(relation.linkStatus)
  const raw = relation.epistemicStatus ?? (relation.standalone ? relation.status : undefined)
  const epistemic = raw ? epistemicStatusLabel(raw) : ''
  const parts = [link, epistemic && epistemic !== '未知' ? epistemic : ''].filter(Boolean)
  return parts.join(' · ')
}

const reviewSide = computed<PeerReviewSide>(() => {
  const node = props.node
  if (!node) return 'TARGET'
  const pending = (node.pendingSide ?? '').toUpperCase()
  if (pending === 'SOURCE' || pending === 'TARGET') return pending
  if ((node.linkStatus ?? '').toUpperCase() === 'PENDING_SOURCE') return 'SOURCE'
  return 'TARGET'
})

const reviewSideText = computed(() => (reviewSide.value === 'SOURCE' ? '源目录侧' : '目标目录侧'))

const isPendingReview = computed(() => {
  const node = props.node
  if (!node || !node.linkId) return false
  const status = (node.linkStatus ?? '').toUpperCase()
  if (status === 'PENDING_SOURCE' || status === 'PENDING_TARGET') return true
  if (status === '' && node.pendingSide) return true
  return false
})

const canRevoke = computed(() => {
  const node = props.node
  if (!node || !node.linkId) return false
  return (node.linkStatus ?? '').toUpperCase() === 'ACTIVE'
})

const expectedVersion = computed(() => props.node?.linkVersion ?? 0)
const canSubmitComment = computed(
  () => comment.value.trim() !== '' && !props.busy && !props.stale && props.canGovern,
)
const canSubmitReason = computed(
  () => reason.value.trim() !== '' && !props.busy && !props.stale && props.canGovern,
)

function relationDirectionText(relation: LayoutNode): string {
  const selected = entityId.value
  const from = relation.fromEntity ?? ''
  const to = relation.toEntity ?? ''
  if (from === selected && to && to !== selected) return `→ ${to}`
  if (to === selected && from && from !== selected) return `← ${from}`
  if (from && to) return `${from} → ${to}`
  if (relation.args && relation.args.length > 0) return relation.args.join(', ')
  return '—'
}

function relationPeerName(relation: LayoutNode): string {
  const selected = entityId.value
  const from = relation.fromEntity ?? ''
  const to = relation.toEntity ?? ''
  const peerId =
    from === selected && to && to !== selected
      ? to
      : to === selected && from && from !== selected
        ? from
        : ''
  if (!peerId) return ''
  const mapped = props.entityNamesById?.[peerId]?.trim()
  return mapped && mapped !== peerId ? mapped : ''
}

const evidenceIds = computed(() => {
  const node = props.node
  if (!node) return { supporting: [], refuting: [], roots: [] }
  const supporting = node.supportingRootObsIds ?? []
  const refuting = node.refutingRootObsIds ?? []
  const roots = node.rootObsIds ?? []
  return { supporting, refuting, roots }
})

const relatedObservations = computed(() => {
  const node = props.node
  if (!node) return []
  return props.relatedNodes.filter(
    (candidate) => candidate.kind === 'observation' && candidate.parentId === node.id,
  )
})

const mediaObservation = computed<WikiObservation>(() => {
  const node = props.node
  const obs = node?.observation
  return {
    title: obs?.title ?? node?.title ?? node?.label ?? node?.obsId ?? '',
    media_category: obs?.media_category,
    blob_id: obs?.blob_id,
    external_url: obs?.external_url,
    timestamps: Array.isArray(obs?.timestamps) ? obs!.timestamps! : [],
  }
})

const observationId = computed(() => props.node?.obsId ?? props.node?.observation?.obs_id)

function submitReview(approve: boolean): void {
  const node = props.node
  if (!node || !node.linkId || !canSubmitComment.value) return
  emit('review-link', {
    linkId: node.linkId,
    side: reviewSide.value,
    expectedVersion: expectedVersion.value,
    approve,
    comment: comment.value.trim(),
  })
}

function submitRevoke(): void {
  const node = props.node
  if (!node || !node.linkId || !canSubmitReason.value) return
  emit('revoke-link', { linkId: node.linkId, reason: reason.value.trim() })
}
</script>

<template>
  <aside class="graph-inspector" data-testid="graph-inspector">
    <template v-if="!node">
      <div class="graph-inspector__empty">
        <p class="graph-inspector__empty-title">未选中图元</p>
        <p>点击画布中的实体、事实、观测或关系，查看详情与可执行动作。</p>
      </div>
    </template>

    <template v-else-if="isOpaque">
      <header class="graph-inspector__header">
        <div class="graph-inspector__kind" data-testid="inspector-kind">
          <span class="graph-inspector__glyph">⬡⊘</span> 不透明桩
        </div>
        <button type="button" class="graph-inspector__close" aria-label="关闭详情" @click="$emit('close')">
          ✕
        </button>
      </header>
      <section class="graph-inspector__section" data-testid="inspector-opaque">
        <p class="graph-inspector__opaque-title">[无权查看]</p>
        <p class="graph-inspector__mono" data-testid="inspector-opaque-ref">{{ opaqueRef }}</p>
        <p class="graph-inspector__notice">
          你无权查看该对象或其所在目录，图谱探索已在此截断，不展示名称、目录与度数信息。
        </p>
      </section>
    </template>

    <template v-else-if="node.kind === 'entity'">
      <header class="graph-inspector__header">
        <div class="graph-inspector__kind" data-testid="inspector-kind">
          <span class="graph-inspector__glyph">⬡</span> 词条实体
        </div>
        <button type="button" class="graph-inspector__close" aria-label="关闭详情" @click="$emit('close')">
          ✕
        </button>
      </header>

      <section class="graph-inspector__section">
        <h2 class="graph-inspector__name" data-testid="inspector-entity-name">{{ entityDisplayName }}</h2>
        <dl class="graph-inspector__meta">
          <div>
            <dt>实体 ID</dt>
            <dd class="graph-inspector__mono" data-testid="inspector-entity-id">{{ entityId }}</dd>
          </div>
          <div>
            <dt>名称</dt>
            <dd data-testid="inspector-entity-title">{{ entityHumanName }}</dd>
          </div>
          <div v-if="ownerSpacePath">
            <dt>所属目录</dt>
            <dd class="graph-inspector__mono" data-testid="inspector-entity-owner">{{ ownerSpacePath }}</dd>
          </div>
          <div>
            <dt>可见目录（足迹）</dt>
            <dd data-testid="inspector-entity-spaces">
              {{ node.visibleSpaces && node.visibleSpaces.length > 0 ? node.visibleSpaces.join('、') : '—' }}
            </dd>
          </div>
          <div>
            <dt>可见性</dt>
            <dd data-testid="inspector-entity-visibility">{{ visibilityLabel(node.visibility ?? 'PUBLIC') }}</dd>
          </div>
          <div>
            <dt>关联度数</dt>
            <dd data-testid="inspector-entity-degree">{{ node.degree ?? 0 }}</dd>
          </div>
          <div v-if="node.foldedSuperNode">
            <dt>超节点</dt>
            <dd>已折叠高扇出邻居，可继续按需展开</dd>
          </div>
        </dl>
      </section>

      <section class="graph-inspector__section" data-testid="inspector-entity-relations">
        <h3 class="graph-inspector__section-title">关联关系</h3>
        <p v-if="incidentRelations.length === 0" class="graph-inspector__muted">当前可见范围内暂无关联关系</p>
        <ul v-else class="graph-inspector__evidence-list">
          <li v-for="relation in incidentRelations" :key="relation.id" data-testid="inspector-entity-relation">
            <div>
              ◇ {{ relation.predicate || '关系' }}
              <span class="graph-inspector__mono">
                {{ relationDirectionText(relation) }}
              </span>
              <span v-if="relationStatusText(relation)" class="graph-inspector__muted">
                （{{ relationStatusText(relation) }}）
              </span>
            </div>
            <div v-if="relationPeerName(relation)" class="graph-inspector__rel-name">
              {{ relationPeerName(relation) }}
            </div>
          </li>
        </ul>
      </section>

      <section
        v-if="pendingOverlay"
        class="graph-inspector__section graph-inspector__pending-card"
        data-testid="inspector-pending-overlay"
      >
        <div class="graph-inspector__pending-head">
          <span class="graph-inspector__pending-badge">
            {{ pendingOverlay.action === 'archive' ? '待审归档' : '待审新增' }}
          </span>
          <span class="graph-inspector__mono">#{{ pendingOverlay.pendingId }}</span>
        </div>
        <p v-if="pendingOverlay.summary" class="graph-inspector__pending-summary">
          {{ pendingOverlay.summary }}
        </p>
        <p v-if="pendingOverlay.author" class="graph-inspector__muted">
          提交者：{{ pendingOverlay.author }}
        </p>
        <RouterLink
          class="graph-inspector__link-btn graph-inspector__link-btn--pending"
          data-testid="open-pending-wiki-link"
          :to="pendingWikiRoute"
        >
          ↗ 打开待审词条全文
        </RouterLink>
      </section>

      <section class="graph-inspector__section graph-inspector__actions">
        <RouterLink class="graph-inspector__link-btn" data-testid="open-wiki-link" :to="wikiPath">
          打开词条百科 →
        </RouterLink>
        <RouterLink
          class="graph-inspector__link-btn"
          data-testid="open-spaces-link"
          :to="spacesTarget"
        >
          在目录管理中查看
        </RouterLink>
      </section>
    </template>

    <template v-else-if="node.kind === 'claim'">
      <header class="graph-inspector__header">
        <div class="graph-inspector__kind" data-testid="inspector-kind">
          <span class="graph-inspector__glyph">◇</span>
          {{ node.standalone ? '单实体事实' : '事实 / 关系' }}
        </div>
        <button type="button" class="graph-inspector__close" aria-label="关闭详情" @click="$emit('close')">
          ✕
        </button>
      </header>

      <section class="graph-inspector__section">
        <div class="graph-inspector__spo" data-testid="inspector-spo">
          <div class="graph-inspector__spo-cell">
            <span class="graph-inspector__spo-label">主体</span>
            <span class="graph-inspector__mono">{{ subject }}</span>
          </div>
          <div class="graph-inspector__spo-cell">
            <span class="graph-inspector__spo-label">关系 / 动作</span>
            <span class="graph-inspector__predicate">{{ node.predicate || '—' }}</span>
          </div>
          <div class="graph-inspector__spo-cell">
            <span class="graph-inspector__spo-label">客体</span>
            <span class="graph-inspector__mono">{{ objectText }}</span>
          </div>
        </div>

        <dl class="graph-inspector__meta">
          <div>
            <dt>当前状态</dt>
            <dd data-testid="inspector-claim-status">{{ statusText }}</dd>
          </div>
          <div v-if="linkStatusText">
            <dt>治理状态</dt>
            <dd data-testid="inspector-link-status">{{ linkStatusText }}</dd>
          </div>
          <div v-if="epistemicStatusText">
            <dt>认知状态</dt>
            <dd data-testid="inspector-epistemic-status">{{ epistemicStatusText }}</dd>
          </div>
          <div v-if="node.polarity">
            <dt>极性</dt>
            <dd>{{ node.polarity }}</dd>
          </div>
          <div v-if="node.spacePath">
            <dt>所属目录</dt>
            <dd class="graph-inspector__mono">{{ node.spacePath }}</dd>
          </div>
          <div v-if="node.linkId">
            <dt>关系 ID / 版本</dt>
            <dd class="graph-inspector__mono">{{ node.linkId }} · v{{ expectedVersion }}</dd>
          </div>
        </dl>
      </section>

      <section class="graph-inspector__section" data-testid="inspector-evidence">
        <h3 class="graph-inspector__section-title">证据</h3>
        <p v-if="evidenceIds.supporting.length > 0" class="graph-inspector__evidence-line">
          支持观测：{{ evidenceIds.supporting.join('、') }}
        </p>
        <p v-if="evidenceIds.refuting.length > 0" class="graph-inspector__evidence-line">
          反驳观测：{{ evidenceIds.refuting.join('、') }}
        </p>
        <p
          v-if="
            evidenceIds.supporting.length === 0 &&
            evidenceIds.refuting.length === 0 &&
            evidenceIds.roots.length === 0 &&
            relatedObservations.length === 0
          "
          class="graph-inspector__muted"
        >
          暂无关联观测证据
        </p>
        <p v-if="evidenceIds.roots.length > 0" class="graph-inspector__evidence-line">
          根观测：{{ evidenceIds.roots.join('、') }}
        </p>
        <ul v-if="relatedObservations.length > 0" class="graph-inspector__evidence-list">
          <li v-for="obs in relatedObservations" :key="obs.id">
            ◉ {{ obs.title || obs.label || obs.obsId }}
          </li>
        </ul>
      </section>

      <section
        v-if="canGovern && (isPendingReview || canRevoke)"
        class="graph-inspector__section graph-inspector__governance"
        data-testid="inspector-governance"
      >
        <p v-if="stale" class="graph-inspector__error" data-testid="inspector-stale">
          关系状态需要重新加载后才能继续治理操作
        </p>
        <template v-if="isPendingReview">
          <h3 class="graph-inspector__section-title">同伴关系审查</h3>
          <p class="graph-inspector__hint">
            审查侧：{{ reviewSideText }} · expected_version={{ expectedVersion }}
          </p>
          <label class="graph-inspector__field">
            <span>审查意见（必填）</span>
            <textarea
              v-model="comment"
              class="graph-inspector__textarea"
              data-testid="review-comment"
              rows="3"
              placeholder="填写批准或拒绝的理由"
            />
          </label>
          <div class="graph-inspector__button-row">
            <button
              type="button"
              class="graph-inspector__btn graph-inspector__btn--approve"
              data-testid="approve-link"
              :disabled="!canSubmitComment"
              @click="submitReview(true)"
            >
              批准
            </button>
            <button
              type="button"
              class="graph-inspector__btn graph-inspector__btn--reject"
              data-testid="reject-link"
              :disabled="!canSubmitComment"
              @click="submitReview(false)"
            >
              拒绝
            </button>
          </div>
        </template>

        <template v-else-if="canRevoke">
          <h3 class="graph-inspector__section-title">撤回已生效关系</h3>
          <label class="graph-inspector__field">
            <span>撤回原因（必填）</span>
            <textarea
              v-model="reason"
              class="graph-inspector__textarea"
              data-testid="revoke-reason"
              rows="3"
              placeholder="填写撤回原因"
            />
          </label>
          <button
            type="button"
            class="graph-inspector__btn graph-inspector__btn--reject"
            data-testid="revoke-link"
            :disabled="!canSubmitReason"
            @click="submitRevoke"
          >
            撤回关系
          </button>
        </template>
      </section>

      <p v-if="message" class="graph-inspector__success" data-testid="inspector-message">{{ message }}</p>
      <p v-if="error" class="graph-inspector__error" data-testid="inspector-error">{{ error }}</p>
    </template>

    <template v-else-if="node.kind === 'observation'">
      <header class="graph-inspector__header">
        <div class="graph-inspector__kind" data-testid="inspector-kind">
          <span class="graph-inspector__glyph">◉</span> 观测证据
        </div>
        <button type="button" class="graph-inspector__close" aria-label="关闭详情" @click="$emit('close')">
          ✕
        </button>
      </header>

      <section class="graph-inspector__section">
        <h2 class="graph-inspector__name">{{ node.title || node.label || node.obsId }}</h2>
        <dl class="graph-inspector__meta">
          <div>
            <dt>观测 ID</dt>
            <dd class="graph-inspector__mono">{{ observationId || '—' }}</dd>
          </div>
          <div v-if="node.observation?.source_id">
            <dt>来源</dt>
            <dd class="graph-inspector__mono">{{ node.observation.source_id }}</dd>
          </div>
          <div v-if="node.observation?.source_kind">
            <dt>来源类型</dt>
            <dd>{{ node.observation.source_kind }}</dd>
          </div>
          <div v-if="node.spacePath">
            <dt>所属目录</dt>
            <dd class="graph-inspector__mono">{{ node.spacePath }}</dd>
          </div>
        </dl>
        <p v-if="node.observation?.excerpt" class="graph-inspector__excerpt">
          {{ node.observation.excerpt }}
        </p>
      </section>

      <section class="graph-inspector__section" data-testid="inspector-media">
        <MediaEvidencePlayer
          :observation="mediaObservation"
          :observation-id="observationId"
          :api="resolvedMediaApi"
        />
      </section>
    </template>
  </aside>
</template>

<style scoped>
.graph-inspector {
  display: flex;
  flex-direction: column;
  height: 100%;
  overflow-y: auto;
  border-left: 1px solid var(--erya-border-subtle, #2a2f36);
  background: var(--erya-bg-surface, #171a1f);
  color: var(--erya-text-primary, #e6e9ed);
  font-size: 13px;
}

.graph-inspector__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 14px 16px 10px;
  border-bottom: 1px solid var(--erya-border-subtle, #2a2f36);
}

.graph-inspector__kind {
  display: flex;
  align-items: center;
  gap: 8px;
  font-family: var(--erya-font-display, sans-serif);
  font-size: 13px;
  letter-spacing: 0.05em;
  color: var(--erya-text-secondary, #aab2bc);
}

.graph-inspector__glyph {
  color: var(--erya-signal-ice, #7aa7c7);
  font-size: 15px;
}

.graph-inspector__close {
  border: none;
  background: transparent;
  color: var(--erya-text-muted, #7d858f);
  cursor: pointer;
  font-size: 14px;
  padding: 2px 6px;
}

.graph-inspector__section {
  padding: 14px 16px;
  border-bottom: 1px solid var(--erya-border-subtle, #2a2f36);
}

.graph-inspector__section:last-child {
  border-bottom: none;
}

.graph-inspector__name {
  margin: 0 0 12px;
  font-family: var(--erya-font-display, sans-serif);
  font-size: 17px;
  line-height: 1.4;
  color: var(--erya-text-primary, #e6e9ed);
  word-break: break-word;
}

.graph-inspector__meta {
  display: grid;
  gap: 9px;
  margin: 0;
}

.graph-inspector__meta > div {
  display: grid;
  grid-template-columns: 88px 1fr;
  gap: 8px;
  align-items: baseline;
}

.graph-inspector__meta dt {
  color: var(--erya-text-muted, #7d858f);
  font-size: 12px;
}

.graph-inspector__meta dd {
  margin: 0;
  color: var(--erya-text-secondary, #aab2bc);
  word-break: break-word;
}

.graph-inspector__mono {
  font-family: var(--erya-font-mono, monospace);
  font-size: 12px;
}

.graph-inspector__opaque-title {
  margin: 0 0 8px;
  font-family: var(--erya-font-display, sans-serif);
  font-size: 18px;
  color: var(--erya-neutral-ash, #7d858f);
}

.graph-inspector__notice {
  margin: 12px 0 0;
  padding: 10px 12px;
  border: 1px dashed var(--erya-border-strong, #3a414a);
  color: var(--erya-text-muted, #7d858f);
  line-height: 1.6;
  font-size: 12px;
}

.graph-inspector__actions {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.graph-inspector__link-btn {
  display: block;
  padding: 9px 12px;
  border: 1px solid var(--erya-border-strong, #3a414a);
  color: var(--erya-text-primary, #e6e9ed);
  text-decoration: none;
  text-align: center;
  font-size: 13px;
  background: var(--erya-bg-elevated, #1d2127);
}

.graph-inspector__link-btn:hover {
  border-color: var(--erya-signal-ice, #7aa7c7);
  color: var(--erya-signal-ice, #7aa7c7);
}

.graph-inspector__spo {
  display: grid;
  grid-template-columns: 1fr;
  gap: 8px;
  margin-bottom: 14px;
  padding: 10px;
  background: var(--erya-bg-inset, #121519);
  border: 1px solid var(--erya-border-subtle, #2a2f36);
}

.graph-inspector__spo-cell {
  display: grid;
  gap: 3px;
}

.graph-inspector__spo-label {
  color: var(--erya-text-muted, #7d858f);
  font-size: 11px;
}

.graph-inspector__predicate {
  font-family: var(--erya-font-display, sans-serif);
  color: var(--erya-signal-amber, #d6a84b);
  word-break: break-word;
}

.graph-inspector__section-title {
  margin: 0 0 10px;
  font-family: var(--erya-font-display, sans-serif);
  font-size: 13px;
  color: var(--erya-text-primary, #e6e9ed);
}

.graph-inspector__evidence-line {
  margin: 4px 0;
  color: var(--erya-text-secondary, #aab2bc);
  font-size: 12px;
  word-break: break-word;
}

.graph-inspector__evidence-list {
  margin: 8px 0 0;
  padding-left: 0;
  list-style: none;
  display: grid;
  gap: 5px;
  font-size: 12px;
  color: var(--erya-text-secondary, #aab2bc);
}

.graph-inspector__muted {
  margin: 0;
  color: var(--erya-text-muted, #7d858f);
  font-size: 12px;
}

.graph-inspector__hint {
  margin: 0 0 8px;
  color: var(--erya-text-muted, #7d858f);
  font-size: 11px;
}

.graph-inspector__field {
  display: grid;
  gap: 5px;
  margin-bottom: 10px;
  font-size: 12px;
  color: var(--erya-text-secondary, #aab2bc);
}

.graph-inspector__textarea {
  width: 100%;
  box-sizing: border-box;
  border: 1px solid var(--erya-border-strong, #3a414a);
  background: var(--erya-bg-inset, #121519);
  color: var(--erya-text-primary, #e6e9ed);
  padding: 8px;
  font-family: var(--erya-font-body, sans-serif);
  font-size: 12px;
  resize: vertical;
}

.graph-inspector__button-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 8px;
}

.graph-inspector__btn {
  padding: 8px 12px;
  border: 1px solid var(--erya-border-strong, #3a414a);
  background: var(--erya-bg-elevated, #1d2127);
  color: var(--erya-text-primary, #e6e9ed);
  cursor: pointer;
  font-size: 12px;
}

.graph-inspector__btn:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}

.graph-inspector__btn--approve {
  border-color: var(--erya-signal-sage, #7fb08a);
  color: var(--erya-signal-sage, #7fb08a);
}

.graph-inspector__btn--reject {
  border-color: var(--erya-signal-crimson, #d05a5a);
  color: var(--erya-signal-crimson, #d05a5a);
}

.graph-inspector__success {
  margin: 0;
  padding: 10px 16px;
  color: var(--erya-signal-sage, #7fb08a);
  font-size: 12px;
}

.graph-inspector__error {
  margin: 0;
  padding: 10px 16px;
  color: var(--erya-signal-crimson, #d05a5a);
  font-size: 12px;
}

.graph-inspector__excerpt {
  margin: 12px 0 0;
  padding: 10px;
  background: var(--erya-bg-inset, #121519);
  border-left: 2px solid var(--erya-border-strong, #3a414a);
  color: var(--erya-text-secondary, #aab2bc);
  line-height: 1.6;
  font-size: 12px;
  white-space: pre-wrap;
}

.graph-inspector__empty {
  padding: 24px 16px;
  color: var(--erya-text-muted, #7d858f);
  font-size: 12px;
  line-height: 1.7;
}

.graph-inspector__empty-title {
  margin: 0 0 6px;
  color: var(--erya-text-secondary, #aab2bc);
  font-family: var(--erya-font-display, sans-serif);
  font-size: 14px;
}

.graph-inspector__pending-card {
  border-left: 3px solid var(--erya-sig-amber-hi, #dfb564);
  background: rgba(154, 120, 56, 0.12);
}

.graph-inspector__pending-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 6px;
}

.graph-inspector__pending-badge {
  border: 1px solid var(--erya-signal-amber, #9a7838);
  color: var(--erya-sig-amber-hi, #dfb564);
  font-size: 10.5px;
  font-weight: 700;
  padding: 1px 6px;
}

.graph-inspector__pending-summary {
  margin: 0 0 6px;
  color: var(--erya-text-primary, #c2ccd9);
  font-size: 12px;
  line-height: 1.5;
}

.graph-inspector__link-btn--pending {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  margin-top: 8px;
  border-color: var(--erya-signal-amber, #9a7838);
  background: rgba(154, 120, 56, 0.18);
  color: var(--erya-sig-amber-hi, #dfb564);
  font-weight: 600;
}

.graph-inspector__rel-name {
  margin-top: 2px;
  padding-left: 16px;
  font-size: 11.5px;
  color: var(--erya-text-secondary, #aab2bc);
  line-height: 1.4;
}
</style>
