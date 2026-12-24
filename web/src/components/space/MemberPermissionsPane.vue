<script setup lang="ts">
import { ref } from 'vue'
import type { MemberPermissionRow, AgentPermissionRow } from './spaceTypes'
import { permissionLabel } from '../../api/spaceApi'

const props = withDefaults(
  defineProps<{
    kind: 'human' | 'agent'
    rows?: MemberPermissionRow[]
    agents?: AgentPermissionRow[]
    busy?: boolean
  }>(),
  { rows: () => [], agents: () => [], busy: false },
)

const emit = defineEmits<{
  (
    e: 'save-agent',
    agentId: string,
    maxPerm: number,
    options?: { mount?: boolean; scopePaths?: string[] },
  ): void
}>()

const newAgentId = ref('')
const newAgentMask = ref(3)
const draftMasks = ref<Record<string, number>>({})

function agentMask(agent: AgentPermissionRow): number {
  const draft = draftMasks.value[agent.agentId]
  return draft === undefined ? agent.ceilingMask : draft
}

function agentScopeText(agent: AgentPermissionRow): string {
  const scopes = agent.scopePaths ?? []
  if (scopes.length === 0) return '—'
  return scopes.join('、')
}

function agentEffectiveText(agent: AgentPermissionRow): string {
  if (agent.conditional) return `视委托用户而定（上限 ${permissionLabel(agent.ceilingMask)}）`
  return permissionLabel(agent.effectiveMask)
}

function setAgentMask(agentId: string, event: Event): void {
  const value = Number((event.target as HTMLSelectElement).value)
  draftMasks.value = { ...draftMasks.value, [agentId]: Number.isFinite(value) ? value : 0 }
}

function saveAgent(agent: AgentPermissionRow): void {
  emit('save-agent', agent.agentId, agentMask(agent), {
    mount: false,
    scopePaths: agent.scopePaths,
  })
}

function mountAgent(): void {
  const id = newAgentId.value.trim()
  if (id === '') return
  emit('save-agent', id, newAgentMask.value, { mount: true })
  newAgentId.value = ''
}
</script>

<template>
  <section class="member-pane" :data-testid="`member-pane-${kind}`">
    <template v-if="kind === 'human'">
      <h3 class="member-pane__title">人类用户权限</h3>
      <p class="member-pane__hint">清晰标明本目录直授、自上级目录继承以及被私有隔离拦截的权限。</p>
      <p v-if="rows.length === 0" class="member-pane__empty" data-testid="member-human-empty">
        当前目录尚未配置任何人类用户权限。
      </p>
      <table v-else class="member-pane__grid" data-testid="member-human-table">
        <thead>
          <tr>
            <th>人类用户</th>
            <th>权限级别</th>
            <th>权限来源</th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="row in rows"
            :key="row.subjectId"
            :data-testid="`human-row-${row.subjectId}`"
            :class="{ 'member-row--blocked': row.blocked }"
          >
            <td>{{ row.subjectId }}</td>
            <td>{{ row.blocked ? '—' : permissionLabel(row.permMask) }}</td>
            <td>{{ row.sourceLabel }}</td>
          </tr>
        </tbody>
      </table>
    </template>

    <template v-else>
      <h3 class="member-pane__title">AI 助手权限</h3>
      <p class="member-pane__hint">分别展示生效范围、自身权限上限与受当前目录策略及授权约束后的实际生效权限。</p>
      <p v-if="agents.length === 0" class="member-pane__empty" data-testid="member-agent-empty">
        当前目录尚未挂载任何 AI 助手。
      </p>
      <table v-else class="member-pane__grid" data-testid="member-agent-table">
        <thead>
          <tr>
            <th>AI 助手</th>
            <th>生效范围</th>
            <th>自身权限上限</th>
            <th>当前目录生效权限</th>
            <th>操作</th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="agent in agents"
            :key="agent.agentId"
            :data-testid="`agent-row-${agent.agentId}`"
            :data-mounted-here="agent.mountedHere === false ? 'false' : 'true'"
          >
            <td>
              {{ agent.agentId }}
              <span v-if="agent.mountedHere === false" class="member-pane__tag" data-testid="agent-not-mounted">未在本目录挂载</span>
            </td>
            <td data-testid="agent-scope">{{ agentScopeText(agent) }}</td>
            <td>
              <select
                :value="agentMask(agent)"
                :data-testid="`agent-ceiling-select-${agent.agentId}`"
                :disabled="busy"
                @change="setAgentMask(agent.agentId, $event)"
              >
                <option :value="3">可写入</option>
                <option :value="1">只读</option>
                <option :value="0">无权限</option>
              </select>
            </td>
            <td data-testid="agent-effective-permission">{{ agentEffectiveText(agent) }}</td>
            <td>
              <button
                type="button"
                class="pane-btn"
                :data-testid="`agent-save-${agent.agentId}`"
                :disabled="busy"
                @click="saveAgent(agent)"
              >
                保存上限
              </button>
            </td>
          </tr>
        </tbody>
      </table>
      <div class="member-pane__mount">
        <input
          v-model="newAgentId"
          class="member-pane__input"
          data-testid="agent-mount-id"
          placeholder="要新增挂载的 AI 助手标识"
          :disabled="busy"
        />
        <select v-model.number="newAgentMask" class="member-pane__input" data-testid="agent-mount-mask" :disabled="busy">
          <option :value="3">可写入</option>
          <option :value="1">只读</option>
          <option :value="0">无权限</option>
        </select>
        <button
          type="button"
          class="pane-btn"
          data-testid="agent-mount-submit"
          :disabled="busy || newAgentId.trim() === ''"
          @click="mountAgent"
        >
          新增挂载
        </button>
      </div>
    </template>
  </section>
</template>

<style scoped>
.member-pane { padding: 14px; color: var(--erya-text-primary); overflow: auto; flex: 1; }
.member-pane__title { margin: 0 0 4px; font-family: var(--erya-font-display); font-size: 14px; font-weight: 600; }
.member-pane__hint { margin: 0 0 12px; font-size: 12px; color: var(--erya-text-secondary); }
.member-pane__empty { font-size: 12px; color: var(--erya-text-muted); }
.member-pane__grid { width: 100%; border-collapse: collapse; font-size: 12px; margin-bottom: 12px; }
.member-pane__grid th { text-align: left; padding: 8px; border-bottom: 1px solid var(--erya-border-strong); color: var(--erya-text-secondary); }
.member-pane__grid td { padding: 8px; border-bottom: 1px solid var(--erya-border-subtle); }
.member-pane__tag { display: inline-block; margin-left: 6px; font-size: 10px; border: 1px dashed var(--erya-border-strong); padding: 0 4px; color: var(--erya-text-muted); }
.member-row--blocked { color: var(--erya-text-muted); border: 1px dashed var(--erya-signal-crimson); }
.member-pane__mount { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
.member-pane__input { background: var(--erya-bg-inset); border: 1px solid var(--erya-border-strong); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 8px; }
.pane-btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 10px; cursor: pointer; }
.pane-btn:disabled { opacity: 0.45; cursor: not-allowed; }
</style>
