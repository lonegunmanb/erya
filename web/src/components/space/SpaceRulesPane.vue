<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import type { RuleDefDto, SpaceExplorerApi } from '../../api/spaceApi'
import { normalizeErrorMessage } from '../../api/spaceApi'
import { visibilityLabel } from '../../api/wiki'
import { onEryaBroadcast } from '../../stores/telemetry'

const props = defineProps<{
  spacePath: string
  api: SpaceExplorerApi
  canGovern: boolean
}>()

const loading = ref(false)
const loadError = ref('')
const rules = ref<RuleDefDto[]>([])

const editorOpen = ref(false)
const editingExisting = ref(false)
const saving = ref(false)
const saveError = ref('')
const saveNotice = ref('')

const replaying = ref(false)
const replayError = ref('')
const replayResult = ref<string>('')

const form = reactive({
  id: '',
  mangle_clause: '',
  head_predicate: '',
  head_arity: 1,
  visibility: 'INTERNAL',
  lifecycle: 'ACTIVE',
  summary: '',
})

const sortedRules = computed(() =>
  [...rules.value].sort((a, b) => a.id.localeCompare(b.id)),
)

function parseHeadFromClause(clause: string): { pred: string; arity: number } | null {
  const head = clause.split(':-')[0]?.trim() ?? ''
  const match = head.match(/^([a-zA-Z_][a-zA-Z0-9_:]*)\s*\((.*)\)\.?$/)
  if (!match) return null
  const pred = match[1].trim()
  const argsRaw = match[2].trim()
  if (!argsRaw) return { pred, arity: 0 }
  let depth = 0
  let count = 1
  for (const ch of argsRaw) {
    if (ch === '(' || ch === '[' || ch === '{') depth += 1
    else if (ch === ')' || ch === ']' || ch === '}') depth = Math.max(0, depth - 1)
    else if (ch === ',' && depth === 0) count += 1
  }
  return { pred, arity: count }
}

function onClauseInput(): void {
  const parsed = parseHeadFromClause(form.mangle_clause)
  if (parsed) {
    form.head_predicate = parsed.pred
    form.head_arity = parsed.arity
  }
}

function extractRulesFromQueryResp(resp: Record<string, unknown> | undefined): RuleDefDto[] {
  if (!resp || typeof resp !== 'object') return []
  const stateObj = resp.state as Record<string, unknown> | undefined
  const ontology = (resp.ontology ?? stateObj?.ontology ?? resp) as
    | Record<string, unknown>
    | undefined
  const rawRules = (ontology?.rules ?? resp.rules) as
    | Record<string, RuleDefDto>
    | RuleDefDto[]
    | undefined
  if (Array.isArray(rawRules)) return rawRules
  if (rawRules && typeof rawRules === 'object') return Object.values(rawRules)
  return []
}

async function loadRules(): Promise<void> {
  if (!props.spacePath) {
    rules.value = []
    return
  }
  loading.value = true
  loadError.value = ''
  try {
    let resp: Record<string, unknown>
    try {
      resp = (await props.api.querySpace({
        space_path: props.spacePath,
        kind: 'ONTOLOGY',
      })) as Record<string, unknown>
    } catch {
      resp = (await props.api.querySpace({
        space_path: props.spacePath,
        kind: 'RAW_STATE',
      })) as Record<string, unknown>
    }
    rules.value = extractRulesFromQueryResp(resp)
  } catch (err) {
    loadError.value = normalizeErrorMessage(err)
    rules.value = []
  } finally {
    loading.value = false
  }
}

function openCreateRule(): void {
  editingExisting.value = false
  form.id = ''
  form.mangle_clause = ''
  form.head_predicate = ''
  form.head_arity = 1
  form.visibility = 'INTERNAL'
  form.lifecycle = 'ACTIVE'
  form.summary = ''
  saveError.value = ''
  saveNotice.value = ''
  replayError.value = ''
  replayResult.value = ''
  editorOpen.value = true
}

function openEditRule(rule: RuleDefDto): void {
  editingExisting.value = true
  form.id = rule.id
  form.mangle_clause = rule.mangle_clause
  form.head_predicate = rule.head_predicate
  form.head_arity = rule.head_arity || 1
  form.visibility = (rule.visibility || 'INTERNAL').toUpperCase()
  form.lifecycle = (rule.lifecycle || 'ACTIVE').toUpperCase()
  form.summary = `更新规则 ${rule.id}`
  saveError.value = ''
  saveNotice.value = ''
  replayError.value = ''
  replayResult.value = ''
  editorOpen.value = true
}

function buildRulePayload(): RuleDefDto | null {
  const id = form.id.trim()
  const clause = form.mangle_clause.trim()
  if (!id) {
    saveError.value = '请输入规则 ID，例如 rule:vigilante-alert'
    return null
  }
  if (!clause) {
    saveError.value = '请输入 Mangle 规则子句'
    return null
  }
  const parsed = parseHeadFromClause(clause)
  const headPred = form.head_predicate.trim() || parsed?.pred || ''
  const headArity =
    Number.isFinite(form.head_arity) && form.head_arity >= 0
      ? Math.trunc(form.head_arity)
      : (parsed?.arity ?? 1)
  if (!headPred) {
    saveError.value = '无法识别头谓词，请填写头谓词名称（例如 risk_alert）'
    return null
  }
  return {
    id,
    mangle_clause: clause,
    head_predicate: headPred,
    head_arity: headArity,
    lifecycle: form.lifecycle || 'ACTIVE',
    origin_space: props.spacePath,
    visibility: form.visibility || 'INTERNAL',
  }
}

async function runReplayRule(): Promise<void> {
  saveError.value = ''
  replayError.value = ''
  replayResult.value = ''
  const candidate = buildRulePayload()
  if (!candidate) return
  replaying.value = true
  try {
    const resp = await props.api.querySpace({
      space_path: props.spacePath,
      kind: 'REPLAY_RULE',
      candidate_rule: candidate,
    } as unknown as Parameters<SpaceExplorerApi['querySpace']>[0])
    replayResult.value = JSON.stringify(resp, null, 2)
  } catch (err) {
    replayError.value = normalizeErrorMessage(err)
  } finally {
    replaying.value = false
  }
}

async function submitRule(): Promise<void> {
  saveError.value = ''
  saveNotice.value = ''
  const payload = buildRulePayload()
  if (!payload) return
  if (typeof props.api.applySpaceMutation !== 'function') {
    saveError.value = '当前客户端不支持写入规则'
    return
  }
  saving.value = true
  try {
    const resp = await props.api.applySpaceMutation({
      space_path: props.spacePath,
      summary: form.summary.trim() || `${editingExisting.value ? '更新' : '新增'}规则 ${payload.id}`,
      mutation: { rules: [payload] },
    })
    if (resp?.pending_id) {
      saveNotice.value = `规则变更已提交至审阅队列（待审编号：${resp.pending_id}）`
    } else {
      saveNotice.value = `规则 ${payload.id} 已保存生效`
    }
    editorOpen.value = false
    await loadRules()
  } catch (err) {
    saveError.value = normalizeErrorMessage(err)
  } finally {
    saving.value = false
  }
}

async function deprecateRule(rule: RuleDefDto): Promise<void> {
  if (typeof props.api.applySpaceMutation !== 'function') return
  saveError.value = ''
  saveNotice.value = ''
  saving.value = true
  try {
    const resp = await props.api.applySpaceMutation({
      space_path: props.spacePath,
      summary: `废弃规则 ${rule.id}`,
      mutation: {
        rules: [
          {
            ...rule,
            origin_space: rule.origin_space || props.spacePath,
            lifecycle: 'DEPRECATED',
          },
        ],
      },
    })
    saveNotice.value = resp?.pending_id
      ? `废弃请求已提交至审阅队列（${resp.pending_id}）`
      : `已废弃规则 ${rule.id}`
    await loadRules()
  } catch (err) {
    saveError.value = normalizeErrorMessage(err)
  } finally {
    saving.value = false
  }
}

function lifecycleLabel(lifecycle: string): string {
  switch ((lifecycle || '').toUpperCase()) {
    case 'ACTIVE':
      return '已生效'
    case 'DRAFT_LOCAL':
      return '本地草稿'
    case 'DEPRECATED':
      return '已废弃'
    default:
      return lifecycle || '未知'
  }
}

let unsubscribeBroadcast: (() => void) | null = null
let rulesRefreshTimer: ReturnType<typeof setTimeout> | null = null

onMounted(() => {
  unsubscribeBroadcast = onEryaBroadcast((message) => {
    const event = message.record?.event as unknown as Record<string, unknown> | undefined
    if (!event) return
    const evSpace = typeof event.space_path === 'string' ? event.space_path.trim() : ''
    const matches =
      evSpace === props.spacePath ||
      (evSpace === '' &&
        typeof event.type === 'string' &&
        (event.type.toLowerCase().includes('rule') ||
          event.type.toLowerCase().includes('revision') ||
          event.type.toLowerCase().includes('ontology')))
    if (!matches || rulesRefreshTimer !== null) return
    rulesRefreshTimer = setTimeout(() => {
      rulesRefreshTimer = null
      void loadRules()
    }, 150)
  })
})

onBeforeUnmount(() => {
  unsubscribeBroadcast?.()
  if (rulesRefreshTimer !== null) {
    clearTimeout(rulesRefreshTimer)
    rulesRefreshTimer = null
  }
})

watch(
  () => props.spacePath,
  () => {
    editorOpen.value = false
    saveError.value = ''
    saveNotice.value = ''
    void loadRules()
  },
  { immediate: true },
)
</script>

<template>
  <section class="rules-pane" data-testid="space-rules-pane">
    <header class="rules-pane__header">
      <div>
        <h3>λ 推理规则（Mangle Rules）</h3>
        <span class="rules-pane__hint">
          当前目录 <code>{{ spacePath }}</code> 下的推理规则；支持三级可见性与包导入复用。
        </span>
      </div>
      <div class="rules-pane__actions">
        <button type="button" class="rules-btn" :disabled="loading" @click="loadRules">
          {{ loading ? '加载中…' : '↻ 刷新' }}
        </button>
        <button
          type="button"
          class="rules-btn rules-btn--primary"
          data-testid="create-rule-btn"
          @click="openCreateRule"
        >
          + 新建规则
        </button>
      </div>
    </header>

    <p v-if="saveNotice" class="rules-pane__notice" role="status">{{ saveNotice }}</p>
    <p v-if="loadError || saveError" class="rules-pane__error" role="alert">
      {{ loadError || saveError }}
    </p>

    <form
      v-if="editorOpen"
      class="rules-editor"
      data-testid="rule-editor-form"
      @submit.prevent="submitRule"
    >
      <div class="rules-editor__grid">
        <label class="rules-field">
          <span>规则 ID</span>
          <input
            v-model="form.id"
            type="text"
            class="rules-input"
            placeholder="例如 rule:high-risk-target"
            :disabled="editingExisting || saving"
            data-testid="rule-id-input"
          />
        </label>
        <label class="rules-field">
          <span>头谓词 (Head Predicate)</span>
          <input
            v-model="form.head_predicate"
            type="text"
            class="rules-input"
            placeholder="自动从子句识别"
            :disabled="saving"
          />
        </label>
        <label class="rules-field">
          <span>元数 (Arity)</span>
          <input
            v-model.number="form.head_arity"
            type="number"
            min="0"
            class="rules-input"
            :disabled="saving"
          />
        </label>
        <label class="rules-field">
          <span>可见性</span>
          <select v-model="form.visibility" class="rules-input" :disabled="saving">
            <option value="PUBLIC">公开 (PUBLIC)</option>
            <option value="INTERNAL">内部 (INTERNAL)</option>
            <option value="PRIVATE">私有 (PRIVATE)</option>
          </select>
        </label>
        <label class="rules-field">
          <span>生命周期</span>
          <select v-model="form.lifecycle" class="rules-input" :disabled="saving">
            <option value="ACTIVE">已生效 (ACTIVE)</option>
            <option value="DRAFT_LOCAL">本地草稿 (DRAFT_LOCAL)</option>
            <option value="DEPRECATED">已废弃 (DEPRECATED)</option>
          </select>
        </label>
        <label class="rules-field">
          <span>变更摘要</span>
          <input
            v-model="form.summary"
            type="text"
            class="rules-input"
            placeholder="说明规则用途或修改原因"
            :disabled="saving"
          />
        </label>
      </div>

      <label class="rules-field">
        <span>Mangle 子句</span>
        <textarea
          v-model="form.mangle_clause"
          class="rules-textarea"
          rows="4"
          placeholder="例如：high_risk(X) :- plans_revenge_on(X, Y), possesses_substance(X, _)."
          :disabled="saving"
          data-testid="rule-clause-input"
          @input="onClauseInput"
        />
      </label>

      <div class="rules-editor__footer">
        <button
          type="button"
          class="rules-btn"
          :disabled="replaying || saving"
          data-testid="replay-rule-btn"
          @click="runReplayRule"
        >
          {{ replaying ? '回放中…' : '▶ 试运行回放' }}
        </button>
        <button
          type="submit"
          class="rules-btn rules-btn--primary"
          :disabled="saving"
          data-testid="save-rule-btn"
        >
          {{ saving ? '提交中…' : '保存规则' }}
        </button>
        <button type="button" class="rules-btn" :disabled="saving" @click="editorOpen = false">
          取消
        </button>
      </div>

      <p v-if="replayError" class="rules-pane__error" role="alert">{{ replayError }}</p>
      <pre v-if="replayResult" class="rules-replay-output" data-testid="rule-replay-output">{{ replayResult }}</pre>
    </form>

    <div v-if="loading && sortedRules.length === 0" class="rules-pane__empty">
      正在加载当前目录规则…
    </div>
    <div v-else-if="sortedRules.length === 0" class="rules-pane__empty" data-testid="rules-empty">
      当前目录 <code>{{ spacePath }}</code> 暂无 Mangle 规则；点击右上角「+ 新建规则」添加。
    </div>
    <ul v-else class="rules-list" data-testid="rules-list">
      <li v-for="rule in sortedRules" :key="rule.id" class="rule-card">
        <div class="rule-card__head">
          <div class="rule-card__title">
            <span class="rule-card__id">{{ rule.id }}</span>
            <span class="rule-card__pred">{{ rule.head_predicate }}/{{ rule.head_arity }}</span>
            <span class="rule-card__badge">{{ visibilityLabel(rule.visibility || 'INTERNAL') }}</span>
            <span
              class="rule-card__badge"
              :class="`is-${(rule.lifecycle || 'active').toLowerCase()}`"
            >
              {{ lifecycleLabel(rule.lifecycle) }}
            </span>
          </div>
          <div class="rule-card__actions">
            <button type="button" class="rules-btn" @click="openEditRule(rule)">编辑</button>
            <button
              v-if="(rule.lifecycle || '').toUpperCase() !== 'DEPRECATED'"
              type="button"
              class="rules-btn rules-btn--danger"
              :disabled="saving"
              @click="deprecateRule(rule)"
            >
              废弃
            </button>
          </div>
        </div>
        <pre class="rule-card__clause">{{ rule.mangle_clause }}</pre>
        <div class="rule-card__meta tabular">
          <span>版本 v{{ rule.version ?? 1 }}</span>
          <span>执行 {{ rule.telemetry?.eval_runs ?? 0 }} 次</span>
          <span>推导事实 {{ rule.telemetry?.derived_fact_count ?? 0 }}</span>
          <span v-if="rule.origin_space">归属 {{ rule.origin_space }}</span>
        </div>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.rules-pane {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px 14px;
  min-width: 0;
  overflow: auto;
}

.rules-pane__header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.rules-pane__header h3 {
  margin: 0 0 4px;
  font-family: var(--erya-font-display);
  font-size: 14px;
  color: var(--erya-text-primary);
}

.rules-pane__hint {
  font-size: 12px;
  color: var(--erya-text-secondary);
}

.rules-pane__hint code {
  font-family: var(--erya-font-mono);
  color: var(--erya-sig-ice-hi);
}

.rules-pane__actions {
  display: flex;
  gap: 8px;
}

.rules-pane__notice {
  margin: 0;
  padding: 7px 10px;
  border-left: 3px solid var(--erya-sig-sage-hi);
  background: var(--erya-signal-sage-tint);
  color: var(--erya-sig-sage-hi);
  font-size: 12px;
}

.rules-pane__error {
  margin: 0;
  padding: 7px 10px;
  border-left: 3px solid var(--erya-sig-crimson-hi);
  background: var(--erya-signal-crimson-tint);
  color: var(--erya-sig-crimson-hi);
  font-size: 12px;
}

.rules-pane__empty {
  padding: 20px 12px;
  border: 1px dashed var(--erya-border-strong);
  color: var(--erya-text-muted);
  font-size: 12px;
  text-align: center;
}

.rules-editor {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px;
  border: 1px solid var(--erya-signal-ice);
  background: var(--erya-bg-surface);
}

.rules-editor__grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(170px, 1fr));
  gap: 8px 10px;
}

.rules-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 11px;
  color: var(--erya-text-secondary);
}

.rules-input,
.rules-textarea {
  width: 100%;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-void);
  color: var(--erya-text-primary);
  font-family: var(--erya-font-mono);
  font-size: 12px;
  padding: 6px 8px;
  outline: none;
}

.rules-input:focus,
.rules-textarea:focus {
  border-color: var(--erya-signal-ice);
}

.rules-editor__footer {
  display: flex;
  gap: 8px;
  align-items: center;
}

.rules-replay-output {
  margin: 0;
  padding: 8px 10px;
  max-height: 180px;
  overflow: auto;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  color: var(--erya-sig-ice-hi);
}

.rules-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.rule-card {
  border: 1px solid var(--erya-border-strong);
  border-left: 3px solid var(--erya-sig-ice-hi);
  background: var(--erya-bg-surface);
  padding: 10px 12px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.rule-card__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
}

.rule-card__title {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.rule-card__id {
  font-family: var(--erya-font-mono);
  font-size: 12.5px;
  font-weight: 700;
  color: var(--erya-text-primary);
}

.rule-card__pred {
  font-family: var(--erya-font-mono);
  font-size: 11.5px;
  color: var(--erya-sig-ice-hi);
}

.rule-card__badge {
  border: 1px solid var(--erya-border-strong);
  padding: 1px 6px;
  font-size: 10.5px;
  color: var(--erya-text-secondary);
}

.rule-card__badge.is-active {
  border-color: var(--erya-signal-sage);
  color: var(--erya-sig-sage-hi);
}

.rule-card__badge.is-deprecated {
  border-color: var(--erya-signal-crimson);
  color: var(--erya-sig-crimson-hi);
}

.rule-card__actions {
  display: flex;
  gap: 6px;
}

.rule-card__clause {
  margin: 0;
  padding: 8px 10px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  font-family: var(--erya-font-mono);
  font-size: 12px;
  color: var(--erya-text-primary);
  white-space: pre-wrap;
  word-break: break-word;
}

.rule-card__meta {
  display: flex;
  gap: 14px;
  flex-wrap: wrap;
  font-family: var(--erya-font-mono);
  font-size: 11px;
  color: var(--erya-text-muted);
}

.rules-btn {
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  font-size: 11.5px;
  padding: 4px 10px;
  cursor: pointer;
}

.rules-btn:hover:not(:disabled) {
  border-color: var(--erya-signal-ice);
  color: var(--erya-sig-ice-hi);
}

.rules-btn--primary {
  border-color: var(--erya-signal-ice);
  background: var(--erya-signal-ice-tint);
  color: var(--erya-sig-ice-hi);
  font-weight: 600;
}

.rules-btn--danger {
  border-color: var(--erya-signal-crimson);
  color: var(--erya-sig-crimson-hi);
}

.rules-btn:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}
</style>
