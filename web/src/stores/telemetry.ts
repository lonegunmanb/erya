import { reactive } from 'vue'
import type { JournalRecord, StreamFrame } from '../api/types'
import type { TelemetryStatus } from '../api/ws'

export const MAX_TELEMETRY_EVENTS = 100

export const CATALOG_CHANGE_EVENT_TYPES: ReadonlySet<string> = new Set([
  'erya.space.config_changed',
  'erya.space.entity_hoisted',
  'erya.space.symlink_changed',
  'erya.space.peer_link_changed',
  'erya.space.entity_moved',
  'erya.space.fact_committed_reeval_pending',
  'erya.revision.committed',
  'erya.revision.pending_queued',
  'erya.revision.pending_reviewed',
  'erya.governance.bot_rolled_back',
])

export interface TelemetryEventEntry {
  cursor: number
  epoch: number
  type: string
  spacePath: string
  summary: string
  record: JournalRecord
}

export interface TelemetryState {
  status: TelemetryStatus
  cursor: number | null
  epoch: number | null
  gapDetected: boolean
  gapReason: string
  lastError: string
  events: TelemetryEventEntry[]
  delegationCompletions: number
  catalogChangeSeq: number
  lastCatalogChangeType: string
}

export interface EryaBroadcast {
  kind: string
  eventType?: string
  catalogChanged: boolean
  delegationCompleted: boolean
  record?: JournalRecord
}

type BroadcastListener = (message: EryaBroadcast) => void

const listeners = new Set<BroadcastListener>()

export const telemetryState = reactive<TelemetryState>({
  status: 'idle',
  cursor: null,
  epoch: null,
  gapDetected: false,
  gapReason: '',
  lastError: '',
  events: [],
  delegationCompletions: 0,
  catalogChangeSeq: 0,
  lastCatalogChangeType: '',
})

export function onEryaBroadcast(listener: BroadcastListener): () => void {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

export function setTelemetryStatus(status: TelemetryStatus): void {
  telemetryState.status = status
  if (status === 'connected') {
    telemetryState.lastError = ''
  }
}

export function setTelemetryError(message: string): void {
  telemetryState.lastError = message
}

export function resetTelemetryState(): void {
  telemetryState.status = 'idle'
  telemetryState.cursor = null
  telemetryState.epoch = null
  telemetryState.gapDetected = false
  telemetryState.gapReason = ''
  telemetryState.lastError = ''
  telemetryState.events.splice(0)
  telemetryState.delegationCompletions = 0
  telemetryState.catalogChangeSeq = 0
  telemetryState.lastCatalogChangeType = ''
}

export function applyStreamFrame(frame: StreamFrame): void {
  if (typeof frame.next_cursor === 'number' && Number.isFinite(frame.next_cursor)) {
    telemetryState.cursor = frame.next_cursor
  }
  if (typeof frame.journal_epoch === 'number' && Number.isFinite(frame.journal_epoch)) {
    telemetryState.epoch = frame.journal_epoch
  }
  if (frame.kind === 'gap') {
    telemetryState.gapDetected = true
    telemetryState.gapReason = typeof frame.gap_reason === 'string' ? frame.gap_reason : ''
  }

  let eventType: string | undefined
  let record: JournalRecord | undefined
  if (frame.record && typeof frame.record === 'object' && frame.record.event) {
    record = frame.record
    eventType = typeof record.event.type === 'string' ? record.event.type : ''
    const summary =
      typeof record.event.summary === 'string' && record.event.summary.trim() !== ''
        ? record.event.summary
        : `${eventType || '事件'} · ${record.event.space_path ?? ''}`.trim()
    const entry: TelemetryEventEntry = {
      cursor: typeof record.cursor === 'number' ? record.cursor : (frame.next_cursor ?? 0),
      epoch:
        typeof record.journal_epoch === 'number'
          ? record.journal_epoch
          : (frame.journal_epoch ?? 0),
      type: eventType || 'unknown',
      spacePath: typeof record.event.space_path === 'string' ? record.event.space_path : '',
      summary,
      record,
    }
    telemetryState.events.unshift(entry)
    if (telemetryState.events.length > MAX_TELEMETRY_EVENTS) {
      telemetryState.events.splice(MAX_TELEMETRY_EVENTS)
    }
  }

  const delegationCompleted = eventType === 'erya.eval.delegation_completed'
  if (delegationCompleted) {
    telemetryState.delegationCompletions += 1
  }
  const catalogChanged = eventType !== undefined && CATALOG_CHANGE_EVENT_TYPES.has(eventType)
  if (catalogChanged && eventType) {
    telemetryState.catalogChangeSeq += 1
    telemetryState.lastCatalogChangeType = eventType
  }

  const message: EryaBroadcast = {
    kind: frame.kind,
    eventType,
    catalogChanged,
    delegationCompleted,
    record,
  }
  for (const listener of listeners) {
    try {
      listener(message)
    } catch {
      // Isolate broadcast listener failures from the telemetry stream.
    }
  }
}
