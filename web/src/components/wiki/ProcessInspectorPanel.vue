<script setup lang="ts">
import { computed } from 'vue'
import type {
  AgentPulseState,
  PokaYokeDiagnostic,
  ProcessFocusSelection,
  StateMachineEdge,
  StateMachineIR,
  StateMachineNode,
} from './ProcessStateMachineSvg.vue'

const REDACTED = '[REDACTED]'

const props = withDefaults(
  defineProps<{
    stateMachine: StateMachineIR
    selectedTarget?: ProcessFocusSelection | null
    diagnostics?: PokaYokeDiagnostic[]
    agentPulse?: AgentPulseState | null
  }>(),
  {
    selectedTarget: null,
    diagnostics: () => [],
    agentPulse: null,
  },
)

const emit = defineEmits<{
  (e: 'select-target', target: ProcessFocusSelection): void
}>()

const selectedNode = computed<StateMachineNode | null>(() => {
  if (props.selectedTarget?.kind !== 'state') {
    return null
  }
  return props.stateMachine.nodes.find((n) => n.id === props.selectedTarget!.id) ?? null
})

const selectedEdge = computed<StateMachineEdge | null>(() => {
  if (props.selectedTarget?.kind !== 'transition') {
    return null
  }
  return props.stateMachine.edges.find((e) => e.id === props.selectedTarget!.id) ?? null
})

const incomingEdges = computed(() => {
  if (!selectedNode.value) {
    return []
  }
  return props.stateMachine.edges.filter((e) => e.to === selectedNode.value!.id)
})

const outgoingEdges = computed(() => {
  if (!selectedNode.value) {
    return []
  }
  return props.stateMachine.edges.filter((e) => e.from === selectedNode.value!.id)
})

function quoteMangleString(value: string): string {
  const escaped = value.replace(/\\/g, '\\\\').replace(/"/g, '\\"')
  return `"${escaped}"`
}

function compileTransitionMangle(edge: StateMachineEdge): string {
  const isEventRedacted = !edge.event_type_id || edge.event_type_id === REDACTED
  const isGuardRedacted = edge.guard === REDACTED
  const head = `transition_eligible(P, E, ${quoteMangleString(edge.from)}, ${quoteMangleString(edge.to)}) :-`
  const clauses: string[] = [
    `  process_state(P, ${quoteMangleString(edge.from)})`,
    isEventRedacted
      ? `  instance_of(E, ${quoteMangleString(REDACTED)})`
      : `  instance_of(E, ${quoteMangleString(edge.event_type_id)})`,
    '  confirmed_completed(E)',
  ]

  const matchRoles = edge.match_roles ?? []
  matchRoles.forEach((role, idx) => {
    const safeVar = role.replace(/[^a-zA-Z0-9_]/g, '_') || 'role'
    const varName = `R_${idx}_${safeVar}`
    clauses.push(
      `  role(P, ${quoteMangleString(role)}, ${varName}), role(E, ${quoteMangleString(role)}, ${varName})`,
    )
  })

  if (edge.guard) {
    clauses.push(isGuardRedacted ? `  ${REDACTED}(E)` : `  ${edge.guard}(E)`)
  }

  return `${head}\n${clauses.join(',\n')}.`
}

const compiledMangleProjection = computed(() => {
  if (selectedEdge.value) {
    return compileTransitionMangle(selectedEdge.value)
  }
  if (selectedNode.value) {
    const related = [...incomingEdges.value, ...outgoingEdges.value]
    if (related.length === 0) {
      return `% 状态 ${selectedNode.value.id} 暂无关联迁移规则`
    }
    return related.map((e) => compileTransitionMangle(e)).join('\n\n')
  }
  if (props.stateMachine.edges.length === 0) {
    return '% 暂无可编译的迁移规则'
  }
  return props.stateMachine.edges.map((e) => compileTransitionMangle(e)).join('\n\n')
})

const relevantDiagnostics = computed(() => {
  if (!props.selectedTarget) {
    return props.diagnostics
  }
  const targetId = props.selectedTarget.id
  return props.diagnostics.filter((d) => {
    const msg = d.message || ''
    return msg.includes(targetId)
  })
})
</script>

<template>
  <section
    class="process-inspector side-section"
    aria-label="过程只读检查器"
    data-testid="process-inspector-panel"
  >
    <header class="process-inspector__head">
      <h3 class="column-title">过程检查器（只读）</h3>
      <span
        v-if="agentPulse"
        class="process-inspector__pulse"
        data-testid="inspector-agent-pulse"
      >
        {{ agentPulse.principal }} · rev {{ agentPulse.rev }}
      </span>
    </header>

    <dl class="process-inspector__meta">
      <div class="process-inspector__kv">
        <dt>过程定义</dt>
        <dd data-testid="inspector-process-def-id">
          {{ stateMachine.process_def_id || '未声明' }}
        </dd>
      </div>
      <div class="process-inspector__kv">
        <dt>结构统计</dt>
        <dd>
          {{ stateMachine.nodes.length }} 状态 / {{ stateMachine.edges.length }} 迁移 /
          {{ (stateMachine.roles ?? []).length }} 角色
        </dd>
      </div>
    </dl>

    <!-- Selected Transition Details -->
    <div
      v-if="selectedEdge"
      class="process-inspector__detail"
      data-testid="inspector-transition-detail"
    >
      <div class="process-inspector__subhead">
        <span>迁移属性</span>
        <code>{{ selectedEdge.id }}</code>
      </div>
      <dl class="process-inspector__meta">
        <div class="process-inspector__kv">
          <dt>状态跃迁</dt>
          <dd>{{ selectedEdge.from }} → {{ selectedEdge.to }}</dd>
        </div>
        <div class="process-inspector__kv">
          <dt>@on 事件</dt>
          <dd data-testid="inspector-transition-event">{{ selectedEdge.event_type_id }}</dd>
        </div>
        <div class="process-inspector__kv">
          <dt>#match 角色</dt>
          <dd data-testid="inspector-transition-match">
            {{
              selectedEdge.match_roles && selectedEdge.match_roles.length > 0
                ? selectedEdge.match_roles.join(', ')
                : '无显式角色约束'
            }}
          </dd>
        </div>
        <div class="process-inspector__kv">
          <dt>#guard 守卫</dt>
          <dd data-testid="inspector-transition-guard">
            {{ selectedEdge.guard || '无外置守卫' }}
          </dd>
        </div>
      </dl>
    </div>

    <!-- Selected State Details -->
    <div
      v-else-if="selectedNode"
      class="process-inspector__detail"
      data-testid="inspector-state-detail"
    >
      <div class="process-inspector__subhead">
        <span>状态属性</span>
        <code>{{ selectedNode.id }}</code>
      </div>
      <div class="process-inspector__badges">
        <span v-if="selectedNode.initial" class="inspector-badge is-initial">*initial</span>
        <span v-if="selectedNode.terminal" class="inspector-badge is-terminal">*terminal</span>
        <span v-if="selectedNode.ghost" class="inspector-badge is-ghost">幽灵未定义</span>
        <span
          v-if="!selectedNode.initial && !selectedNode.terminal && !selectedNode.ghost"
          class="inspector-badge"
        >
          中间态
        </span>
      </div>
      <div v-if="outgoingEdges.length > 0" class="process-inspector__links">
        <span class="process-inspector__label">出边迁移</span>
        <button
          v-for="edge in outgoingEdges"
          :key="`out-${edge.id}`"
          type="button"
          class="inspector-nav-btn"
          @click="emit('select-target', { kind: 'transition', id: edge.id })"
        >
          {{ edge.id }}: {{ edge.from }} → {{ edge.to }}
        </button>
      </div>
      <div v-if="incomingEdges.length > 0" class="process-inspector__links">
        <span class="process-inspector__label">入边迁移</span>
        <button
          v-for="edge in incomingEdges"
          :key="`in-${edge.id}`"
          type="button"
          class="inspector-nav-btn"
          @click="emit('select-target', { kind: 'transition', id: edge.id })"
        >
          {{ edge.id }}: {{ edge.from }} → {{ edge.to }}
        </button>
      </div>
    </div>

    <!-- Declared Roles -->
    <div
      v-if="(stateMachine.roles ?? []).length > 0"
      class="process-inspector__roles"
      data-testid="inspector-roles-list"
    >
      <span class="process-inspector__label">已声明角色（role/3）</span>
      <ul class="inspector-role-list">
        <li v-for="role in stateMachine.roles" :key="role.name" class="inspector-role-item">
          <code>{{ role.name }}</code>
          <span>→</span>
          <code>{{ role.type_id }}</code>
        </li>
      </ul>
    </div>

    <!-- Compiled Mangle Rule Projection -->
    <div class="process-inspector__mangle">
      <span class="process-inspector__label">编译后 Mangle 规则投影（只读）</span>
      <pre class="inspector-mangle-code" data-testid="compiled-mangle-rule"><code>{{ compiledMangleProjection }}</code></pre>
    </div>

    <!-- Relevant Diagnostics -->
    <div
      v-if="relevantDiagnostics.length > 0"
      class="process-inspector__diags"
      data-testid="inspector-diagnostics"
    >
      <span class="process-inspector__label">关联诊断（{{ relevantDiagnostics.length }}）</span>
      <ul class="inspector-diag-list">
        <li
          v-for="(diag, idx) in relevantDiagnostics"
          :key="`insp-diag-${idx}`"
          class="inspector-diag-item"
        >
          <code>{{ diag.code }}</code>
          <span>{{ diag.message }}</span>
        </li>
      </ul>
    </div>
  </section>
</template>

<style scoped>
.process-inspector {
  display: flex;
  flex-direction: column;
  gap: 8px;
  font-size: 12px;
  color: var(--erya-text-primary, #c2ccd9);
}

.process-inspector__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.process-inspector__pulse {
  padding: 1px 5px;
  border: 1px solid #38bdf8;
  background: rgba(56, 189, 248, 0.14);
  color: #7dd3fc;
  font-family: var(--erya-font-mono, monospace);
  font-size: 10px;
}

.process-inspector__meta {
  margin: 0;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.process-inspector__kv {
  display: flex;
  justify-content: space-between;
  gap: 8px;
  padding: 3px 0;
  border-bottom: 1px solid var(--erya-border-subtle, #222f42);
}

.process-inspector__kv dt {
  color: var(--erya-text-secondary, #8c9bae);
  flex-shrink: 0;
}

.process-inspector__kv dd {
  margin: 0;
  font-family: var(--erya-font-mono, monospace);
  text-align: right;
  word-break: break-all;
}

.process-inspector__detail,
.process-inspector__roles,
.process-inspector__mangle,
.process-inspector__diags {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.process-inspector__subhead {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-weight: 600;
  color: var(--erya-text-primary, #c2ccd9);
}

.process-inspector__label {
  font-size: 11px;
  font-weight: 600;
  color: var(--erya-text-secondary, #8c9bae);
}

.process-inspector__badges {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}

.inspector-badge {
  padding: 1px 6px;
  border: 1px solid var(--erya-border-strong, #2f3f57);
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
}

.inspector-badge.is-initial {
  border-color: var(--erya-signal-sage, #427562);
  color: #6ec29e;
}

.inspector-badge.is-terminal {
  border-color: var(--erya-signal-ice, #4d7396);
  color: #8cb8e0;
}

.inspector-badge.is-ghost {
  border-color: var(--erya-signal-amber, #9a7838);
  border-style: dashed;
  color: #d9b266;
}

.process-inspector__links {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.inspector-nav-btn {
  padding: 4px 6px;
  border: 1px solid var(--erya-border-subtle, #222f42);
  border-radius: 0;
  background: var(--erya-bg-inset, #121a26);
  color: var(--erya-text-primary, #c2ccd9);
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
  text-align: left;
  cursor: pointer;
}

.inspector-nav-btn:hover {
  border-color: var(--erya-signal-ice, #4d7396);
}

.inspector-role-list,
.inspector-diag-list {
  margin: 0;
  padding: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.inspector-role-item,
.inspector-diag-item {
  display: flex;
  align-items: center;
  gap: 6px;
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
}

.inspector-mangle-code {
  margin: 0;
  padding: 8px;
  background: var(--erya-bg-inset, #121a26);
  border: 1px solid var(--erya-border-subtle, #222f42);
  font-family: var(--erya-font-mono, monospace);
  font-size: 11px;
  line-height: 1.5;
  white-space: pre-wrap;
  word-break: break-word;
  overflow-x: auto;
  color: var(--erya-text-primary, #c2ccd9);
}
</style>
