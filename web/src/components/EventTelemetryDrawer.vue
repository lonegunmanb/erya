<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { activeCredentials, refreshBrowserSessionCookie } from '../api/session'
import { EryaEventSocket, type TelemetryStatus, type WebSocketCtor } from '../api/ws'
import {
  applyStreamFrame,
  resetTelemetryState,
  setTelemetryError,
  setTelemetryStatus,
  telemetryState,
} from '../stores/telemetry'

const props = withDefaults(
  defineProps<{
    autoConnect?: boolean
    sessionGeneration?: number
    webSocketCtor?: WebSocketCtor
    baseDelayMs?: number
    maxDelayMs?: number
  }>(),
  {
    autoConnect: true,
    sessionGeneration: 0,
  },
)

const STATUS_LABELS: Record<TelemetryStatus, string> = {
  idle: '未连接',
  connecting: '连接中',
  connected: '已连接',
  reconnecting: '重连中',
  disconnected: '已断开',
}

const expanded = ref(false)
const statusLabel = computed(() => STATUS_LABELS[telemetryState.status] ?? '未连接')

let socketClient: EryaEventSocket | null = null

function ensureSocket(): EryaEventSocket {
  if (!socketClient) {
    socketClient = new EryaEventSocket({
      webSocketCtor: props.webSocketCtor,
      baseDelayMs: props.baseDelayMs,
      maxDelayMs: props.maxDelayMs,
      onFrame: (frame) => applyStreamFrame(frame),
      onStatus: (status) => setTelemetryStatus(status),
      onError: (error) => {
        setTelemetryError(error.message)
        if (activeCredentials()) {
          void refreshBrowserSessionCookie().then((refreshed) => {
            if (refreshed && socketClient) {
              socketClient.reconnectNow()
            }
          })
        }
      },
    })
  }
  return socketClient
}

function connectNow(): void {
  if (!props.autoConnect) {
    return
  }
  ensureSocket().connect()
}

function disconnectNow(): void {
  socketClient?.disconnect()
}

function disposeClient(): void {
  if (socketClient) {
    socketClient.disconnect()
    socketClient = null
  }
}

function manualReconnect(): void {
  if (!props.autoConnect) {
    return
  }
  ensureSocket().connect()
}

function toggle(): void {
  expanded.value = !expanded.value
}

let lastSessionGeneration = props.sessionGeneration
watch(
  () => [props.sessionGeneration, props.autoConnect] as const,
  ([generation, active], previous) => {
    const generationChanged = generation !== lastSessionGeneration
    const wasActive = previous ? previous[1] : active
    lastSessionGeneration = generation
    if (generationChanged) {
      disposeClient()
      resetTelemetryState()
      if (active) {
        connectNow()
      }
      return
    }
    if (active && !wasActive) {
      connectNow()
    } else if (!active && wasActive) {
      disconnectNow()
    }
  },
)

onMounted(() => {
  if (props.autoConnect) {
    connectNow()
  }
})

onBeforeUnmount(() => {
  disposeClient()
})

defineExpose({ toggle })
</script>

<template>
  <aside
    class="telemetry-drawer"
    :class="{ 'is-expanded': expanded, 'is-collapsed': !expanded }"
    :style="{ height: expanded ? '176px' : '34px' }"
    :data-expanded="expanded ? 'true' : 'false'"
    aria-label="实时遥测抽屉"
  >
    <div class="telemetry-drawer__bar">
      <button
        type="button"
        class="telemetry-drawer__toggle"
        :aria-expanded="expanded"
        aria-controls="erya-telemetry-body"
        @click="expanded = !expanded"
      >
        <span class="telemetry-drawer__caret" aria-hidden="true">{{ expanded ? '▾' : '▸' }}</span>
        <span class="telemetry-drawer__title">实时遥测</span>
      </button>

      <span class="telemetry-drawer__status" :class="`is-${telemetryState.status}`">
        <span class="telemetry-drawer__dot" aria-hidden="true"></span>
        {{ statusLabel }}
      </span>

      <span class="telemetry-drawer__meta tabular">
        游标 {{ telemetryState.cursor ?? '—' }} / 纪元 {{ telemetryState.epoch ?? '—' }}
      </span>

      <span v-if="telemetryState.gapDetected" class="telemetry-drawer__gap" role="status">
        事件间隙告警{{ telemetryState.gapReason ? `：${telemetryState.gapReason}` : '' }}
      </span>

      <span v-if="telemetryState.lastError" class="telemetry-drawer__error" role="status">
        {{ telemetryState.lastError }}
      </span>

      <button
        type="button"
        class="telemetry-drawer__reconnect"
        :disabled="!autoConnect"
        :title="autoConnect ? '重新连接实时遥测' : '建立只读会话后可重连'"
        @click="manualReconnect"
      >
        一键重连
      </button>
    </div>

    <div v-if="expanded" id="erya-telemetry-body" class="telemetry-drawer__body">
      <p v-if="telemetryState.events.length === 0" class="telemetry-drawer__empty">
        等待实时事件…
      </p>
      <ul v-else class="telemetry-drawer__events">
        <li
          v-for="(entry, index) in telemetryState.events"
          :key="`${entry.epoch}:${entry.cursor}:${entry.type}:${index}`"
          class="telemetry-event"
        >
          <span class="telemetry-event__cursor tabular">#{{ entry.cursor }}</span>
          <span class="telemetry-event__type">{{ entry.type }}</span>
          <span class="telemetry-event__space tabular">{{ entry.spacePath }}</span>
          <span class="telemetry-event__summary">{{ entry.summary }}</span>
        </li>
      </ul>
    </div>
  </aside>
</template>

<style scoped>
.telemetry-drawer {
  flex: 0 0 auto;
  overflow: hidden;
  border-top: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-surface);
  transition: height 160ms ease;
}

.telemetry-drawer__bar {
  display: flex;
  align-items: center;
  gap: 12px;
  height: var(--erya-drawer-collapsed);
  padding: 0 16px;
  color: var(--erya-text-secondary);
  font-size: 12px;
  font-weight: 500;
  white-space: nowrap;
}

.telemetry-drawer__toggle {
  display: flex;
  align-items: center;
  gap: 6px;
  height: 24px;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--erya-text-primary);
  font-size: 12px;
  font-weight: 600;
}

.telemetry-drawer__caret {
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono);
  font-size: 11px;
}

.telemetry-drawer__status {
  display: flex;
  align-items: center;
  gap: 6px;
  font-weight: 600;
}

.telemetry-drawer__dot {
  width: 6px;
  height: 6px;
  background: var(--erya-neutral-slate);
}

.telemetry-drawer__status.is-connected .telemetry-drawer__dot {
  background: var(--erya-signal-sage);
  box-shadow: 0 0 6px rgba(66, 117, 98, 0.65);
}

.telemetry-drawer__status.is-connecting .telemetry-drawer__dot,
.telemetry-drawer__status.is-reconnecting .telemetry-drawer__dot {
  background: var(--erya-signal-amber);
  animation: erya-telemetry-tick 1.3s ease-in-out infinite;
}

.telemetry-drawer__status.is-disconnected .telemetry-drawer__dot {
  background: var(--erya-signal-crimson);
}

.telemetry-drawer__meta {
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 500;
}

.telemetry-drawer__gap {
  padding: 1px 6px;
  border-left: 2px solid var(--erya-signal-amber);
  background: var(--erya-signal-amber-tint);
  color: var(--erya-text-primary);
  font-size: 11px;
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
}

.telemetry-drawer__error {
  padding: 1px 6px;
  border-left: 2px solid var(--erya-signal-crimson);
  background: var(--erya-signal-crimson-tint);
  color: var(--erya-text-primary);
  font-size: 11px;
  overflow: hidden;
  text-overflow: ellipsis;
}

.telemetry-drawer__reconnect {
  height: 22px;
  margin-left: auto;
  padding: 0 8px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  color: var(--erya-text-secondary);
  font-size: 11px;
  font-weight: 700;
  letter-spacing: 0.05em;
}

.telemetry-drawer__reconnect:hover:not(:disabled) {
  border-color: var(--erya-border-strong);
  color: var(--erya-text-primary);
}

.telemetry-drawer__reconnect:disabled {
  opacity: 0.45;
  cursor: default;
}

.telemetry-drawer__body {
  height: calc(100% - var(--erya-drawer-collapsed));
  overflow-y: auto;
  padding: 6px 16px 10px;
  border-top: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  font-family: var(--erya-font-mono);
  font-size: 12px;
}

.telemetry-drawer__empty {
  margin: 0;
  padding: 12px 0;
  color: var(--erya-text-muted);
}

.telemetry-drawer__events {
  display: flex;
  flex-direction: column;
  gap: 2px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.telemetry-event {
  display: grid;
  grid-template-columns: 58px 220px 150px minmax(0, 1fr);
  gap: 10px;
  align-items: baseline;
  padding: 2px 0;
  color: var(--erya-text-secondary);
}

.telemetry-event__cursor {
  color: var(--erya-text-muted);
}

.telemetry-event__type {
  color: var(--erya-signal-ice);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.telemetry-event__space {
  color: var(--erya-text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.telemetry-event__summary {
  color: var(--erya-text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

@media (max-width: 860px) {
  .telemetry-event {
    grid-template-columns: 48px 140px minmax(0, 1fr);
  }

  .telemetry-event__space {
    display: none;
  }
}
</style>
