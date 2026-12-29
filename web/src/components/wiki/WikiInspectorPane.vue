<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { GroundedFact, WikiApi, WikiReadResp } from '../../api/wiki'
import { epistemicStatusLabel, visibilityLabel } from '../../api/wiki'
import type { ClaimArg, WikiSelection } from './markdown'
import MediaEvidencePlayer from './MediaEvidencePlayer.vue'

const props = defineProps<{
  selection: WikiSelection | null
  hydration: Pick<WikiReadResp, 'entities' | 'claims' | 'links' | 'observations'>
  currentEntityId: string
  canGovern?: boolean
  historical?: boolean
  linkRevokePermission?: 'allow' | 'deny' | 'inherit'
  facts?: GroundedFact[]
  api?: WikiApi
}>()

const emit = defineEmits<{
  (e: 'open-entity', entityId: string): void
  (e: 'expand-graph', entityId: string): void
  (e: 'revoke-link', payload: { linkId: string; reason: string }): void
}>()

type InspectorTab = 'relations' | 'entity' | 'evidence'

const activeTab = ref<InspectorTab>('relations')
const revokeOpen = ref(false)
const revokeReason = ref('')

watch(
  () => props.selection,
  (selection) => {
    revokeOpen.value = false
    revokeReason.value = ''
    if (!selection) {
      return
    }
    if (selection.kind === 'entity' || selection.kind === 'opaque') {
      activeTab.value = 'entity'
    } else if (selection.kind === 'obs' || selection.kind === 'redacted_obs') {
      activeTab.value = 'evidence'
    } else {
      activeTab.value = 'relations'
    }
  },
  { immediate: true },
)

const currentEntityName = computed(
  () => props.hydration.entities[props.currentEntityId]?.name ?? '本词条',
)

const targetRedacted = computed(() => {
  const selection = props.selection
  if (!selection) {
    return false
  }
  return (
    selection.redacted === true ||
    selection.kind === 'opaque' ||
    selection.kind === 'redacted_obs' ||
    selection.kind === 'redacted_claim' ||
    (selection.targetEntityId ?? '').startsWith('opaque:')
  )
})

const relationTargetName = computed(() => {
  const selection = props.selection
  if (!selection) {
    return ''
  }
  if (targetRedacted.value) {
    return '[无权查看]'
  }
  if (selection.kind === 'claim') {
    return selection.phrase || selection.predicate || '声明'
  }
  const id = selection.targetEntityId ?? selection.entityId ?? ''
  return (
    props.hydration.entities[id]?.name ?? selection.targetName ?? (id !== '' ? id : '未知对象')
  )
})

const relationPredicate = computed(() => {
  const selection = props.selection
  if (!selection) {
    return ''
  }
  return selection.predicate ?? selection.phrase ?? ''
})

function entityLabel(id: string): string {
  if (id === '') {
    return '未知实体'
  }
  if (id.startsWith('opaque:')) {
    return '[无权查看]'
  }
  return props.hydration.entities[id]?.name ?? id
}

function claimArgLabel(arg: ClaimArg): string {
  if (arg.kind === 'SELF') {
    return currentEntityName.value
  }
  if (arg.kind === 'ENTITY') {
    return entityLabel(arg.value)
  }
  return arg.value
}

function selectionTuple(selection: WikiSelection): string[] | null {
  if (selection.kind === 'rel') {
    const target = selection.targetEntityId ?? selection.entityId ?? ''
    if (!target) {
      return null
    }
    if (selection.direction === '<-') {
      return [target, props.currentEntityId]
    }
    return [props.currentEntityId, target]
  }
  if (selection.kind === 'claim') {
    if (!selection.args) {
      return null
    }
    return selection.args.map((arg) => (arg.kind === 'SELF' ? props.currentEntityId : arg.value))
  }
  return null
}

const matchedFact = computed<GroundedFact | undefined>(() => {
  const selection = props.selection
  const facts = props.facts ?? []
  if (!selection || facts.length === 0 || !selection.predicate) {
    return undefined
  }
  const tuple = selectionTuple(selection)
  if (!tuple) {
    return undefined
  }
  return facts.find(
    (fact) =>
      fact.predicate === selection.predicate &&
      Array.isArray(fact.args) &&
      fact.args.length === tuple.length &&
      fact.args.every((arg, index) => arg === tuple[index]),
  )
})

const provenanceAvailable = computed(() => matchedFact.value !== undefined)

const spoSubject = computed(() => {
  const selection = props.selection
  if (!selection) {
    return ''
  }
  if (selection.kind === 'claim') {
    const first = selection.args?.[0]
    return first ? claimArgLabel(first) : currentEntityName.value
  }
  if (selection.kind === 'rel' && selection.direction === '<-') {
    return targetRedacted.value
      ? '[无权查看]'
      : entityLabel(selection.targetEntityId ?? selection.entityId ?? '')
  }
  return currentEntityName.value
})

const spoObject = computed(() => {
  const selection = props.selection
  if (!selection) {
    return ''
  }
  if (selection.kind === 'claim') {
    const rest = (selection.args ?? []).slice(1)
    return rest.length > 0 ? rest.map(claimArgLabel).join('、') : '—'
  }
  if (selection.kind === 'rel') {
    if (selection.direction === '<-') {
      return currentEntityName.value
    }
    if (targetRedacted.value) {
      return '[无权查看]'
    }
    const target = selection.targetEntityId ?? selection.entityId ?? ''
    return target ? entityLabel(target) : '未知对象'
  }
  return relationTargetName.value
})

const evaluatedConclusion = computed(() => {
  const selection = props.selection
  if (!selection || (selection.kind !== 'claim' && selection.kind !== 'rel')) {
    return ''
  }
  const matched = matchedFact.value
  return matched ? epistemicStatusLabel(matched.status) : ''
})

const authoredClaimStatusLabel = computed(() => {
  if (props.historical) {
    return ''
  }
  const selection = props.selection
  if (
    !selection ||
    (selection.kind !== 'claim' && selection.kind !== 'rel') ||
    !selection.claimId
  ) {
    return ''
  }
  const claim = props.hydration.claims[selection.claimId]
  return claim?.status ? epistemicStatusLabel(claim.status) : ''
})

const supportRootCount = computed(() => {
  const roots = matchedFact.value?.supporting_root_obs_ids ?? []
  return new Set(roots).size
})

const refuteRootCount = computed(() => {
  const roots = matchedFact.value?.refuting_root_obs_ids ?? []
  return new Set(roots).size
})

const linkStatusLabel = computed(() => {
  const linkId = props.selection?.linkId
  const status = linkId ? props.hydration.links[linkId]?.status : undefined
  switch (status) {
    case 'ACTIVE':
      return '已生效'
    case 'PENDING':
    case 'PENDING_REVIEW':
      return '待审核'
    case 'REVOKED':
    case 'DISCONNECTED':
      return '已断开'
    default:
      return '未建立'
  }
})

const selectedLink = computed(() => {
  const linkId = props.selection?.linkId
  return linkId ? props.hydration.links[linkId] : undefined
})

const canRevoke = computed(() => {
  if (props.historical === true) {
    return false
  }
  const permission = props.linkRevokePermission ?? 'inherit'
  const authorized =
    permission === 'allow' || (permission === 'inherit' && props.canGovern === true)
  return (
    authorized &&
    !!props.selection?.linkId &&
    !targetRedacted.value &&
    props.selection?.kind !== 'claim' &&
    selectedLink.value?.status === 'ACTIVE'
  )
})

const evidenceObservationId = computed(() => {
  const id = props.selection?.observationId
  if (!id || id === 'redacted') {
    return ''
  }
  return id
})

const evidenceObservation = computed(() => {
  const id = evidenceObservationId.value
  if (!id) {
    return null
  }
  return props.hydration.observations[id] ?? null
})

const evidenceIsRedacted = computed(() => {
  const selection = props.selection
  if (!selection) {
    return false
  }
  return (
    selection.kind === 'redacted_obs' ||
    selection.observationId === 'redacted' ||
    (selection.redacted === true && !evidenceObservationId.value)
  )
})

const entityFocusId = computed(() => {
  const selection = props.selection
  if (!selection) {
    return ''
  }
  if (selection.kind === 'entity' || selection.kind === 'opaque') {
    return selection.entityId ?? ''
  }
  return selection.targetEntityId ?? ''
})

const entityFocusRedacted = computed(
  () => targetRedacted.value || (entityFocusId.value ?? '').startsWith('opaque:'),
)

const focusedEntity = computed(() => {
  const id = entityFocusId.value
  if (!id || entityFocusRedacted.value) {
    return undefined
  }
  return props.hydration.entities[id]
})

const focusedEntityName = computed(() => {
  const selection = props.selection
  if (selection?.kind === 'entity' && selection.targetName) {
    return selection.targetName
  }
  return focusedEntity.value?.name ?? props.hydration.entities[entityFocusId.value]?.name ?? '未知实体'
})

const entityRelationCount = computed(() => {
  const id = entityFocusId.value
  if (!id) {
    return 0
  }
  return (props.facts ?? []).filter((fact) => (fact.args ?? []).includes(id)).length
})

interface DefaultRelationRow {
  key: string
  predicate: string
  targetId: string
  targetLabel: string
  direction: string
  statusLabel: string
  evidenceCount: number
}

const defaultRelations = computed<DefaultRelationRow[]>(() => {
  const rows: DefaultRelationRow[] = []
  const seen = new Set<string>()
  const curId = props.currentEntityId

  for (const fact of props.facts ?? []) {
    const args = fact.args ?? []
    if (!fact.predicate || !args.includes(curId)) continue
    const other = args.find((a) => a !== curId) ?? ''
    const direction = args[0] === curId ? '→' : '←'
    const key = `fact:${fact.predicate}:${args.join('|')}`
    if (seen.has(key)) continue
    seen.add(key)
    const obsCount =
      (fact.supporting_root_obs_ids?.length ?? 0) + (fact.refuting_root_obs_ids?.length ?? 0)
    rows.push({
      key,
      predicate: fact.predicate,
      targetId: other,
      targetLabel: other ? entityLabel(other) : '（单实体声明）',
      direction: other ? direction : '•',
      statusLabel: epistemicStatusLabel(fact.status),
      evidenceCount: obsCount,
    })
  }

  for (const [claimId, claim] of Object.entries(props.hydration.claims ?? {})) {
    const pred = claim.predicate || claimId
    const key = `claim:${claimId}`
    if (seen.has(key)) continue
    seen.add(key)
    rows.push({
      key,
      predicate: pred,
      targetId: '',
      targetLabel: claim.polarity === 'NEGATIVE' ? '反驳声明' : '词条声明',
      direction: '•',
      statusLabel: claim.status ? epistemicStatusLabel(claim.status) : '已记录',
      evidenceCount: 0,
    })
  }

  for (const [linkId, link] of Object.entries(props.hydration.links ?? {})) {
    const rawLink = link as unknown as Record<string, unknown>
    const pred = typeof rawLink.predicate === 'string' && rawLink.predicate ? rawLink.predicate : '跨目录关联'
    const src = typeof rawLink.source_entity_id === 'string' ? rawLink.source_entity_id : ''
    const tgt = typeof rawLink.target_entity_id === 'string' ? rawLink.target_entity_id : ''
    const other = src === curId ? tgt : src
    const direction = src === curId ? '→' : '←'
    const key = `link:${linkId}`
    if (seen.has(key)) continue
    seen.add(key)
    rows.push({
      key,
      predicate: pred,
      targetId: other,
      targetLabel: other ? entityLabel(other) : linkId,
      direction: other ? direction : '⇄',
      statusLabel: String(link.status ?? 'ACTIVE'),
      evidenceCount: 0,
    })
  }

  return rows
})

function submitRevoke(): void {
  const linkId = props.selection?.linkId
  const reason = revokeReason.value.trim()
  if (!linkId || reason === '') {
    return
  }
  emit('revoke-link', { linkId, reason })
  revokeOpen.value = false
  revokeReason.value = ''
}

function openEntity(): void {
  if (!entityFocusId.value || entityFocusRedacted.value) {
    return
  }
  emit('open-entity', entityFocusId.value)
}

function expandGraph(): void {
  if (!entityFocusId.value || entityFocusRedacted.value) {
    return
  }
  emit('expand-graph', entityFocusId.value)
}
</script>

<template>
  <aside class="wiki-inspector" aria-label="溯源检查器">
    <div class="wiki-inspector__tabs" role="tablist">
      <button
        type="button"
        role="tab"
        class="wiki-inspector__tab"
        :class="{ 'is-active': activeTab === 'relations' }"
        :aria-selected="activeTab === 'relations'"
        data-testid="inspector-tab-relations"
        @click="activeTab = 'relations'"
      >
        ◇ 关系溯源
      </button>
      <button
        type="button"
        role="tab"
        class="wiki-inspector__tab"
        :class="{ 'is-active': activeTab === 'entity' }"
        :aria-selected="activeTab === 'entity'"
        data-testid="inspector-tab-entity"
        @click="activeTab = 'entity'"
      >
        ⬡ 实体预览
      </button>
      <button
        type="button"
        role="tab"
        class="wiki-inspector__tab"
        :class="{ 'is-active': activeTab === 'evidence' }"
        :aria-selected="activeTab === 'evidence'"
        data-testid="inspector-tab-evidence"
        @click="activeTab = 'evidence'"
      >
        ◉ 原始依据
      </button>
    </div>

    <div class="wiki-inspector__body">
      <div v-if="activeTab === 'relations'" class="wiki-inspector__panel" data-testid="inspector-relations">
        <template v-if="selection && (selection.kind === 'rel' || selection.kind === 'claim')">
          <p class="wiki-inspector__eyebrow">
            {{ selection.kind === 'claim' ? '声明' : '关系' }}
            <span v-if="selection.negative" class="wiki-inspector__negative">反驳</span>
          </p>
          <table class="wiki-inspector__spo">
            <tbody>
              <tr>
                <th scope="row">主体</th>
                <td>{{ spoSubject }}</td>
              </tr>
              <tr>
                <th scope="row">关系动作</th>
                <td>{{ relationPredicate }}</td>
              </tr>
              <tr>
                <th scope="row">客体</th>
                <td>{{ spoObject }}</td>
              </tr>
            </tbody>
          </table>
          <p v-if="selection.phrase" class="wiki-inspector__phrase">正文表述：{{ selection.phrase }}</p>
          <p
            v-if="evaluatedConclusion"
            class="wiki-inspector__meta"
            data-testid="inspector-conclusion"
          >
            当前结论：{{ evaluatedConclusion }}
          </p>
          <p
            v-if="authoredClaimStatusLabel && authoredClaimStatusLabel !== evaluatedConclusion"
            class="wiki-inspector__meta"
            data-testid="inspector-authored-claim"
          >
            最新声明记录：{{ authoredClaimStatusLabel }}（最新正文声明元数据，非当前推演结论）
          </p>
          <div class="wiki-inspector__roots">
            <span v-if="provenanceAvailable">正面根证据 ×{{ supportRootCount }}</span>
            <span v-else>正面根证据 不可用</span>
            <span v-if="provenanceAvailable">反证根证据 ×{{ refuteRootCount }}</span>
            <span v-else>反证根证据 不可用</span>
          </div>
          <div class="wiki-inspector__meta-row">
            <span>关联状态：{{ linkStatusLabel }}</span>
            <button
              v-if="selection.observationId"
              type="button"
              class="wiki-inspector__inline-button"
              @click="activeTab = 'evidence'"
            >
              查看原始依据
            </button>
          </div>
          <div v-if="canRevoke" class="wiki-inspector__revoke">
            <button
              v-if="!revokeOpen"
              type="button"
              class="wiki-inspector__danger-button"
              data-testid="revoke-link-open"
              @click="revokeOpen = true"
            >
              单方断开该关联
            </button>
            <form v-else class="wiki-inspector__revoke-form" @submit.prevent="submitRevoke">
              <textarea
                v-model="revokeReason"
                class="wiki-inspector__textarea"
                data-testid="revoke-reason"
                rows="2"
                placeholder="请填写断开原因"
                aria-label="断开原因"
              ></textarea>
              <p class="wiki-inspector__revoke-impact" data-testid="revoke-impact">
                影响范围：仅断开此条跨目录关联，依赖该关联的推演结论将失效；其他目录中的引用是否受影响暂无法预览。
              </p>
              <div class="wiki-inspector__revoke-actions">
                <button
                  type="submit"
                  class="wiki-inspector__danger-button"
                  data-testid="revoke-link-confirm"
                  :disabled="revokeReason.trim() === ''"
                >
                  确认断开
                </button>
                <button
                  type="button"
                  class="wiki-inspector__inline-button"
                  @click="revokeOpen = false"
                >
                  取消
                </button>
              </div>
            </form>
          </div>
        </template>
        <template v-else>
          <div
            v-if="defaultRelations.length > 0"
            class="wiki-inspector__default-relations"
            data-testid="inspector-default-relations"
          >
            <p class="wiki-inspector__eyebrow">本词条关联与声明（{{ defaultRelations.length }}）</p>
            <ul class="wiki-inspector__rel-list">
              <li v-for="row in defaultRelations" :key="row.key" class="wiki-inspector__rel-item">
                <div class="wiki-inspector__rel-head">
                  <span class="wiki-inspector__rel-pred">◇ {{ row.predicate }}</span>
                  <span class="wiki-inspector__rel-status">{{ row.statusLabel }}</span>
                </div>
                <div class="wiki-inspector__rel-target">
                  <span>{{ row.direction }}</span>
                  <button
                    v-if="row.targetId && !row.targetId.startsWith('opaque:')"
                    type="button"
                    class="wiki-inspector__rel-link"
                    @click="emit('open-entity', row.targetId)"
                  >
                    {{ row.targetLabel }}
                  </button>
                  <span v-else>{{ row.targetLabel }}</span>
                  <span v-if="row.evidenceCount > 0" class="wiki-inspector__rel-obs">
                    · {{ row.evidenceCount }} 条依据
                  </span>
                </div>
              </li>
            </ul>
          </div>
          <p class="wiki-inspector__empty">
            点击正文中的关系、实体或依据标记开始溯源
          </p>
        </template>
      </div>

      <div v-if="activeTab === 'entity'" class="wiki-inspector__panel" data-testid="inspector-entity">
        <template v-if="selection">
          <p class="wiki-inspector__eyebrow">实体预览</p>
          <template v-if="entityFocusRedacted">
            <p class="wiki-inspector__redacted">⬡⊘ [无权查看]</p>
            <p class="wiki-inspector__empty">该实体当前无权查看</p>
          </template>
          <template v-else>
            <h3 class="wiki-inspector__entity-name">
              <span aria-hidden="true">⬡</span> {{ focusedEntityName }}
            </h3>
            <dl class="wiki-inspector__facts">
              <div>
                <dt>所属目录</dt>
                <dd>{{ focusedEntity?.space_path || '未知目录' }}</dd>
              </div>
              <div>
                <dt>可见性</dt>
                <dd>{{ visibilityLabel(focusedEntity?.visibility ?? 'INTERNAL') }}</dd>
              </div>
              <div>
                <dt>关联概览</dt>
                <dd>当前推演范围内 {{ entityRelationCount }} 条事实</dd>
              </div>
            </dl>
            <div class="wiki-inspector__actions">
              <button type="button" class="wiki-inspector__action" @click="openEntity">
                打开完整词条 →
              </button>
              <button type="button" class="wiki-inspector__action" @click="expandGraph">
                在关联图谱中展开
              </button>
            </div>
          </template>
        </template>
        <p v-else class="wiki-inspector__empty">选择一个实体查看预览</p>
      </div>

      <div v-if="activeTab === 'evidence'" class="wiki-inspector__panel" data-testid="inspector-evidence">
        <template v-if="evidenceIsRedacted">
          <p class="wiki-inspector__redacted">[⊘ 受限依据]</p>
          <p class="wiki-inspector__empty">该依据当前无权查看</p>
        </template>
        <MediaEvidencePlayer
          v-else-if="evidenceObservation && evidenceObservationId"
          :observation="evidenceObservation"
          :observation-id="evidenceObservationId"
          :api="api"
        />
        <p v-else class="wiki-inspector__empty">点击正文中的依据标记查看原始依据</p>
      </div>
    </div>
  </aside>
</template>

<style scoped>
.wiki-inspector {
  width: 356px;
  flex: 0 0 356px;
  border-left: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-surface);
  display: flex;
  flex-direction: column;
  min-height: 0;
}

.wiki-inspector__tabs {
  display: flex;
  border-bottom: 1px solid var(--erya-border-subtle);
}

.wiki-inspector__tab {
  flex: 1;
  border: 0;
  border-bottom: 2px solid transparent;
  background: transparent;
  color: var(--erya-text-secondary);
  font-family: var(--erya-font-body);
  font-size: 12px;
  padding: 9px 4px;
  cursor: pointer;
  white-space: nowrap;
}

.wiki-inspector__tab.is-active {
  border-bottom-color: var(--erya-signal-ice);
  color: var(--erya-text-primary);
  background: var(--erya-bg-elevated);
}

.wiki-inspector__body {
  padding: 14px;
  overflow-y: auto;
  flex: 1;
}

.wiki-inspector__panel {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.wiki-inspector__eyebrow {
  margin: 0;
  font-family: var(--erya-font-display);
  font-size: 11px;
  letter-spacing: 0.08em;
  color: var(--erya-text-muted);
  text-transform: uppercase;
}

.wiki-inspector__negative {
  color: var(--erya-signal-crimson);
  margin-left: 6px;
}

.wiki-inspector__spo {
  width: 100%;
  border-collapse: collapse;
  font-size: 12px;
}

.wiki-inspector__spo th {
  width: 48px;
  text-align: left;
  font-weight: 500;
  color: var(--erya-text-muted);
  padding: 5px 0;
  vertical-align: top;
}

.wiki-inspector__spo td {
  color: var(--erya-text-primary);
  padding: 5px 0;
  word-break: break-word;
}

.wiki-inspector__phrase,
.wiki-inspector__meta,
.wiki-inspector__meta-row {
  margin: 0;
  font-size: 12px;
  color: var(--erya-text-secondary);
  line-height: 1.5;
}

.wiki-inspector__meta-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.wiki-inspector__roots {
  display: flex;
  gap: 12px;
  font-size: 12px;
  color: var(--erya-text-primary);
  font-family: var(--erya-font-mono);
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  padding: 7px 9px;
}

.wiki-inspector__inline-button {
  border: 0;
  background: transparent;
  color: var(--erya-signal-ice);
  font-size: 12px;
  cursor: pointer;
  padding: 0;
}

.wiki-inspector__danger-button {
  border: 1px solid var(--erya-signal-crimson);
  color: #e4b6b8;
  background: rgba(158, 62, 66, 0.16);
  font-size: 12px;
  padding: 5px 8px;
  cursor: pointer;
}

.wiki-inspector__danger-button:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}

.wiki-inspector__revoke {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.wiki-inspector__revoke-form {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.wiki-inspector__textarea {
  background: var(--erya-bg-inset);
  border: 1px solid var(--erya-border-subtle);
  color: var(--erya-text-primary);
  font-family: var(--erya-font-body);
  font-size: 12px;
  padding: 6px;
  resize: vertical;
}

.wiki-inspector__revoke-actions {
  display: flex;
  gap: 8px;
  align-items: center;
}

.wiki-inspector__entity-name {
  margin: 0;
  font-family: var(--erya-font-display);
  font-size: 16px;
  color: var(--erya-text-primary);
  font-weight: 600;
}

.wiki-inspector__facts {
  margin: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 12px;
}

.wiki-inspector__facts div {
  display: flex;
  gap: 8px;
}

.wiki-inspector__facts dt {
  color: var(--erya-text-muted);
  min-width: 56px;
}

.wiki-inspector__facts dd {
  margin: 0;
  color: var(--erya-text-primary);
  word-break: break-word;
}

.wiki-inspector__actions {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.wiki-inspector__action {
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  font-size: 12px;
  padding: 6px 8px;
  text-align: left;
  cursor: pointer;
}

.wiki-inspector__action:hover {
  border-color: var(--erya-signal-ice);
}

.wiki-inspector__redacted {
  margin: 0;
  font-family: var(--erya-font-mono);
  font-size: 13px;
  color: var(--erya-text-primary);
  border: 1px dashed var(--erya-border-strong);
  padding: 8px;
}

.wiki-inspector__empty {
  margin: 0;
  font-size: 12px;
  color: var(--erya-text-muted);
  line-height: 1.6;
}

.wiki-inspector__default-relations {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-bottom: 12px;
}

.wiki-inspector__rel-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.wiki-inspector__rel-item {
  border: 1px solid var(--erya-border-subtle);
  border-left: 3px solid var(--erya-sig-sage-hi, #7ec4a7);
  background: var(--erya-bg-inset);
  padding: 6px 8px;
  display: flex;
  flex-direction: column;
  gap: 3px;
  font-size: 12px;
}

.wiki-inspector__rel-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.wiki-inspector__rel-pred {
  font-family: var(--erya-font-mono);
  color: var(--erya-sig-sage-hi, #7ec4a7);
  font-weight: 600;
}

.wiki-inspector__rel-status {
  font-size: 10.5px;
  color: var(--erya-text-muted);
}

.wiki-inspector__rel-target {
  display: flex;
  align-items: center;
  gap: 5px;
  flex-wrap: wrap;
  color: var(--erya-text-secondary);
}

.wiki-inspector__rel-link {
  border: none;
  background: transparent;
  padding: 0;
  color: var(--erya-sig-ice-hi, #8db4d6);
  font-size: 12px;
  text-align: left;
  cursor: pointer;
}

.wiki-inspector__rel-link:hover {
  text-decoration: underline;
}

.wiki-inspector__rel-obs {
  font-family: var(--erya-font-mono);
  font-size: 10.5px;
  color: var(--erya-text-muted);
}
</style>
