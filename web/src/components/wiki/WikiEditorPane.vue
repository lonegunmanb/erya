<script setup lang="ts">
import {
  computed,
  defineComponent,
  nextTick,
  onBeforeUnmount,
  onMounted,
  ref,
  watch,
} from 'vue'
import type {
  PackageImport,
  RetractLinkSpec,
  ReviewComment,
  WikiApi,
  WikiEntity,
  WikiObservation,
  WikiPutResp,
  WikiReadResp,
  WikiValidationError,
} from '../../api/wiki'
import { renderWikiMarkdown, type WikiSelection } from './markdown'
import InsertObjectPopover from './InsertObjectPopover.vue'
import InlineCommentThread from './InlineCommentThread.vue'
import MediaEvidencePlayer from './MediaEvidencePlayer.vue'
import CodeMirrorDraftEditor from './CodeMirrorDraftEditor.vue'
import ProcessStateMachineSvg, {
  deriveStateMachineFromMarkdown,
  type AgentPulseState,
  type AwarenessFocusTarget,
  type AwarenessUpdatePayload,
  type PokaYokeDiagnostic,
  type ProcessFocusSelection,
  type StateMachineEdge,
  type StateMachineIR,
  type StateMachineNode,
} from './ProcessStateMachineSvg.vue'
import PokaYokeDiagnosticsBar, {
  type DiagnosticJumpPayload,
} from './PokaYokeDiagnosticsBar.vue'
import ProcessInspectorPanel from './ProcessInspectorPanel.vue'
import { sendableUpdates } from '@codemirror/collab'
import { type Extension, type Range, StateEffect, StateField } from '@codemirror/state'
import { Decoration, type DecorationSet, EditorView, gutter, GutterMarker } from '@codemirror/view'
import { EryaApiClient } from '../../api/client'
import {
  scanPrimitivesInMarkdown,
  setAgentPulseRangesEffect,
  type CapsuleFocusPayload,
} from './primitiveCapsuleWidgets'
import {
  buildDraftWebSocketUrl,
  createDraftCollabApi,
  normalizeLineEndings,
  type DraftCollabApi,
  type DraftCollabResp,
  type DraftDelta,
} from '../../api/draftCollab'
import type { WebSocketCtor, WebSocketLike } from '../../api/ws'
import {
  captureDraftSessionFence,
  chooseHydratedDraft,
  clearLocalDraft,
  clearLocalRescue,
  codePointLengthAt,
  currentDraftPrincipal,
  detectAtTrigger,
  detectRemovedAnchors,
  diffChunkCount,
  diffLines,
  foldDiffRows,
  formatRelation,
  groupCommentsByAnchor,
  headingLines,
  hydrationForWiki,
  isDraftSessionFenceCurrent,
  offsetForLineCol,
  paragraphAnchors,
  parseSyntaxErrors,
  readLocalDraft,
  readLocalDraftProvenance,
  readLocalRescue,
  replaceRange,
  runSharedDraftOp,
  saveLocalDraft,
  saveLocalDraftProvenance,
  serverDraftPresent,
  sharedDraftOpState,
  splitMarkdownBlocks,
  threeWayMergeLines,
  unresolvedCommentCounts,
  type AtTrigger,
  type DraftCandidate,
  type DraftSessionFence,
  type FoldedDiffRow,
} from './editor'
import { activeCredentials, sessionState } from '../../api/session'

type SourceId = 'editor' | 'proposal' | 'base'

interface NavTarget {
  source: SourceId
  line: number
  text: string
}

interface EditSnapshot {
  content: string
  summary: string
  textRevision: number
  summaryRevision: number
}

const props = withDefaults(
  defineProps<{
    wiki: WikiReadResp
    api: WikiApi
    canGovern?: boolean
    permission?: 'govern' | 'non-govern' | 'unknown'
    historical?: boolean
    imports?: PackageImport[]
    proposalId?: string
    proposalMarkdown?: string
    proposalBaseMarkdown?: string
    proposalBaseVersion?: number
    comments?: ReviewComment[]
    collabApi?: DraftCollabApi | null
    draftId?: string
    draftRev?: number
    objectKind?: string
    processDiagnostics?: PokaYokeDiagnostic[]
    processStateMachine?: StateMachineIR | null
    processPublishable?: boolean | null
    awarenessWsFactory?: WebSocketCtor
    enableAwareness?: boolean
    awarenessDebounceMs?: number
  }>(),
  {
    canGovern: false,
    historical: false,
    imports: () => [],
    proposalId: '',
    proposalMarkdown: '',
    proposalBaseMarkdown: '',
    proposalBaseVersion: -1,
    comments: () => [],
    collabApi: null,
    draftId: '',
    draftRev: 0,
    objectKind: '',
    processDiagnostics: undefined,
    processStateMachine: null,
    processPublishable: undefined,
    awarenessWsFactory: undefined,
    enableAwareness: true,
    awarenessDebounceMs: 120,
  },
)

const emit = defineEmits<{
  (e: 'published', response: WikiPutResp, meta?: { draftSaved?: boolean }): void
  (e: 'saved-draft', draft?: { content_markdown: string; summary: string }): void
  (e: 'reload'): void
  (e: 'update:comments', comments: ReviewComment[]): void
  (e: 'open-entity', entityId: string): void
  (e: 'back-to-latest'): void
  (e: 'awareness-update', payload: AwarenessUpdatePayload): void
}>()

const paneRef = ref<HTMLElement | null>(null)
const editorRef = ref<HTMLTextAreaElement | null>(null)
const cmEditorRef = ref<InstanceType<typeof CodeMirrorDraftEditor> | null>(null)
const cmCanUndo = ref(false)
const cmCanRedo = ref(false)
const hydratedDraftId = ref('')
const hydratedDraftRev = ref(0)
const defaultCollabApi = createDraftCollabApi()
const effectiveCollabApi = computed<DraftCollabApi | null>(
  () => props.collabApi ?? defaultCollabApi,
)
const effectiveDraftId = computed(() => props.draftId || hydratedDraftId.value)
const effectiveDraftRev = computed(() =>
  props.draftId ? props.draftRev : hydratedDraftRev.value,
)
const canCollabPublish = computed(
  () =>
    !partialLocked.value &&
    !props.historical &&
    permissionState.value !== 'unknown' &&
    !conflictBlocking.value,
)
const resolvedObjectKind = ref('')
let objectKindRequestSeq = 0

async function resolveObjectKind(): Promise<void> {
  const explicit =
    props.objectKind || (props.wiki as { object_kind?: string }).object_kind || ''
  if (explicit) {
    resolvedObjectKind.value = explicit
    return
  }
  const entity = entityId.value
  if (!entity) {
    resolvedObjectKind.value = ''
    return
  }
  const fence = captureDraftSessionFence()
  const reqId = ++objectKindRequestSeq
  try {
    const client = new EryaApiClient({ getCredentials: () => activeCredentials() })
    const doc = await client.request<Record<string, unknown>>(
      'GET',
      `/api/v1/entities/${encodeURIComponent(entity)}/export.jsonld`,
    )
    if (
      reqId !== objectKindRequestSeq ||
      !isDraftSessionFenceCurrent(fence) ||
      entityId.value !== entity
    ) {
      return
    }
    const rawKind = doc?.['erya:objectKind'] ?? doc?.object_kind
    if (typeof rawKind === 'string' && rawKind.trim() !== '') {
      resolvedObjectKind.value = rawKind.trim()
      return
    }
  } catch {
    // Endpoint unavailable (e.g. offline/unmocked test); fall back cleanly below.
  }
}

const effectiveObjectKind = computed(() => {
  const explicit =
    props.objectKind || (props.wiki as { object_kind?: string }).object_kind || ''
  if (explicit) {
    return explicit
  }
  if (resolvedObjectKind.value) {
    return resolvedObjectKind.value
  }
  const derived = deriveStateMachineFromMarkdown(content.value)
  if (derived.process_def_id && derived.process_def_id === entityId.value) {
    return 'process_definition'
  }
  return ''
})
const isProcessDefinition = computed(
  () => effectiveObjectKind.value === 'process_definition',
)

const serverDiagnostics = ref<PokaYokeDiagnostic[]>([])
const serverPublishable = ref<boolean | null>(null)
const serverStateMachine = ref<StateMachineIR | null>(null)
const serverAnalysisDraftId = ref('')
const serverAnalysisRev = ref(-1)
let diagnosticsFetchSeq = 0

function isStateMachineIR(val: unknown): val is StateMachineIR {
  if (!val || typeof val !== 'object') {
    return false
  }
  const obj = val as Partial<StateMachineIR>
  return Array.isArray(obj.nodes) && Array.isArray(obj.edges)
}

function captureDraftAnalysis(
  resp: Partial<DraftCollabResp> | null | undefined,
  expectedEntity = entityId.value,
  expectedEpoch = draftScopeEpoch,
): void {
  if (!resp || typeof resp !== 'object') {
    return
  }
  if (expectedEntity !== entityId.value || expectedEpoch !== draftScopeEpoch) {
    return
  }
  const respDraftId = typeof resp.draft_id === 'string' ? resp.draft_id.trim() : ''
  const currentDraftId = effectiveDraftId.value.trim()
  if (respDraftId && currentDraftId && respDraftId !== currentDraftId) {
    return
  }
  const respRev = typeof resp.draft_rev === 'number' && Number.isFinite(resp.draft_rev) ? resp.draft_rev : -1
  if (
    respDraftId &&
    respDraftId === serverAnalysisDraftId.value &&
    respRev >= 0 &&
    respRev < serverAnalysisRev.value
  ) {
    return
  }
  const hasAnalysis =
    Array.isArray(resp.diagnostics) ||
    typeof resp.publishable === 'boolean' ||
    isStateMachineIR(resp.state_machine)
  if (!hasAnalysis) {
    return
  }
  if (respDraftId) {
    serverAnalysisDraftId.value = respDraftId
  }
  if (respRev >= 0) {
    serverAnalysisRev.value = respRev
  }
  if (Array.isArray(resp.diagnostics)) {
    serverDiagnostics.value = resp.diagnostics as PokaYokeDiagnostic[]
  }
  if (typeof resp.publishable === 'boolean') {
    serverPublishable.value = resp.publishable
  }
  if (isStateMachineIR(resp.state_machine)) {
    serverStateMachine.value = resp.state_machine
  }
}

async function refreshServerDiagnostics(draftId: string, minRev: number): Promise<void> {
  const api = effectiveCollabApi.value
  if (!api || !draftId || !isProcessDefinition.value) {
    return
  }
  const entity = entityId.value
  const epoch = draftScopeEpoch
  const fence = captureDraftSessionFence()
  const seq = ++diagnosticsFetchSeq
  try {
    const resp = await api.getDraftById(draftId)
    if (
      seq !== diagnosticsFetchSeq ||
      epoch !== draftScopeEpoch ||
      entity !== entityId.value ||
      !isDraftSessionFenceCurrent(fence)
    ) {
      return
    }
    if (typeof resp.draft_rev === 'number' && resp.draft_rev < minRev) {
      return
    }
    captureDraftAnalysis(resp, entity, epoch)
  } catch {
    // Keep existing/unknown state without fabricating a pass verdict.
  }
}

const trackedCollabApi = computed<DraftCollabApi | null>(() => {
  const base = effectiveCollabApi.value
  if (!base) {
    return null
  }
  return {
    ...base,
    async getDraftByEntity(id, options) {
      const entity = entityId.value
      const epoch = draftScopeEpoch
      const resp = await base.getDraftByEntity(id, options)
      captureDraftAnalysis(resp, entity, epoch)
      return resp
    },
    async getDraftById(id, options) {
      const entity = entityId.value
      const epoch = draftScopeEpoch
      const resp = await base.getDraftById(id, options)
      captureDraftAnalysis(resp, entity, epoch)
      return resp
    },
    async putDraftCAS(target, req, options) {
      const entity = entityId.value
      const epoch = draftScopeEpoch
      const resp = await base.putDraftCAS(target, req, options)
      captureDraftAnalysis(resp, entity, epoch)
      return resp
    },
    async submitDelta(id, req, options) {
      const entity = entityId.value
      const epoch = draftScopeEpoch
      const resp = await base.submitDelta(id, req, options)
      captureDraftAnalysis(resp, entity, epoch)
      return resp
    },
  }
})

const hasUnsyncedLocalEdits = ref(false)
const lastSelectionHead = ref(0)
let focusedCapsuleSpan: { from: number; to: number } | null = null
let focusedFromSvg = false
let draftScopeEpoch = 0

const effectiveStateMachine = computed<StateMachineIR>(() => {
  if (props.processStateMachine) {
    return props.processStateMachine
  }
  if (!hasUnsyncedLocalEdits.value && serverStateMachine.value) {
    return serverStateMachine.value
  }
  return deriveStateMachineFromMarkdown(content.value)
})
const effectiveDiagnostics = computed<PokaYokeDiagnostic[]>(() => {
  if (props.processDiagnostics !== undefined) {
    return props.processDiagnostics
  }
  return serverDiagnostics.value
})
const effectivePublishable = computed<boolean | null>(() => {
  if (props.processPublishable !== undefined) {
    if (props.processPublishable === false) {
      return false
    }
    if (props.processPublishable === true) {
      return !effectiveDiagnostics.value.some((d) => d.severity === 'error')
    }
    return null
  }
  if (effectiveDiagnostics.value.some((d) => d.severity === 'error')) {
    return false
  }
  return serverPublishable.value
})
const selectedProcessTarget = ref<ProcessFocusSelection | null>(null)
const activeDiagnosticIndex = ref<number | null>(null)
const agentPulse = ref<AgentPulseState | null>(null)
const focusedAwarenessTarget = ref<AwarenessFocusTarget | undefined>(undefined)
const editorSessionId = `ed_${Math.random().toString(36).slice(2, 10)}`
type AwarenessWebSocket = WebSocketLike & { send?: (data: string) => void }
let awarenessSocket: AwarenessWebSocket | null = null
let awarenessSocketDraftId = ''
let pendingAwarenessFrame: string | null = null
let awarenessTimer: ReturnType<typeof setTimeout> | null = null
let agentPulseTimer: ReturnType<typeof setTimeout> | null = null

interface AgentLineFeedback {
  lines: number[]
  principal: string
  rev: number
}

const setAgentLineFeedbackEffect = StateEffect.define<AgentLineFeedback | null>()
const setDiagnosticHighlightLineEffect = StateEffect.define<number | null>()

class AgentLineBadgeMarker extends GutterMarker {
  constructor(
    private readonly principal: string,
    private readonly rev: number,
    private readonly lineNumber: number,
  ) {
    super()
  }

  eq(other: AgentLineBadgeMarker): boolean {
    return (
      this.principal === other.principal &&
      this.rev === other.rev &&
      this.lineNumber === other.lineNumber
    )
  }

  toDOM(): HTMLElement {
    const el = document.createElement('span')
    el.className = 'cm-erya-agent-gutter-badge'
    el.setAttribute('data-testid', 'agent-edit-line-badge')
    el.setAttribute('data-line', String(this.lineNumber))
    el.textContent = `${this.principal} · rev ${this.rev}`
    return el
  }
}

const editorFeedbackField = StateField.define<{
  agentFeedback: AgentLineFeedback | null
  diagLine: number | null
  decorations: DecorationSet
}>({
  create() {
    return {
      agentFeedback: null,
      diagLine: null,
      decorations: Decoration.none,
    }
  },
  update(value, tr) {
    let agentFeedback = value.agentFeedback
    let diagLine = value.diagLine
    let changed = tr.docChanged
    for (const effect of tr.effects) {
      if (effect.is(setAgentLineFeedbackEffect)) {
        agentFeedback = effect.value
        changed = true
      } else if (effect.is(setDiagnosticHighlightLineEffect)) {
        diagLine = effect.value
        changed = true
      }
    }
    if (!changed) {
      return value
    }
    const decos: Range<Decoration>[] = []
    if (agentFeedback) {
      for (const lineNo of agentFeedback.lines) {
        if (lineNo >= 1 && lineNo <= tr.newDoc.lines) {
          const line = tr.newDoc.line(lineNo)
          decos.push(
            Decoration.line({
              class: 'cm-erya-agent-pulse-line',
              attributes: {
                'data-agent-pulse-line': 'true',
                'data-line': String(lineNo),
              },
            }).range(line.from),
          )
        }
      }
    }
    if (diagLine !== null && diagLine >= 1 && diagLine <= tr.newDoc.lines) {
      const line = tr.newDoc.line(diagLine)
      decos.push(
        Decoration.line({
          class: 'cm-erya-diag-jump-line',
          attributes: {
            'data-diag-highlight-line': 'true',
            'data-line': String(diagLine),
          },
        }).range(line.from),
      )
    }
    decos.sort((a, b) => a.from - b.from)
    return {
      agentFeedback,
      diagLine,
      decorations: Decoration.set(decos, true),
    }
  },
  provide: (field) => EditorView.decorations.from(field, (s) => s.decorations),
})

const agentLineBadgeGutter = gutter({
  class: 'cm-erya-agent-gutter',
  lineMarker(view, line) {
    const state = view.state.field(editorFeedbackField, false)
    if (!state?.agentFeedback) {
      return null
    }
    const lineNo = view.state.doc.lineAt(line.from).number
    if (!state.agentFeedback.lines.includes(lineNo)) {
      return null
    }
    return new AgentLineBadgeMarker(
      state.agentFeedback.principal,
      state.agentFeedback.rev,
      lineNo,
    )
  },
  lineMarkerChange(update) {
    return update.transactions.some((tr) =>
      tr.effects.some((e) => e.is(setAgentLineFeedbackEffect)),
    )
  },
})

const cmAwarenessUpdateListener = EditorView.updateListener.of((update) => {
  const prevUnsynced = hasUnsyncedLocalEdits.value
  const nextUnsynced = sendableUpdates(update.state).length > 0
  hasUnsyncedLocalEdits.value = nextUnsynced

  if (update.docChanged && focusedCapsuleSpan) {
    const mappedFrom = update.changes.mapPos(focusedCapsuleSpan.from, 1)
    const mappedTo = update.changes.mapPos(focusedCapsuleSpan.to, -1)
    focusedCapsuleSpan = mappedTo > mappedFrom ? { from: mappedFrom, to: mappedTo } : null
  }

  if (update.selectionSet || update.docChanged) {
    const sel = update.state.selection.main
    lastSelectionHead.value = sel.head
    lastSelection.value = { start: sel.from, end: sel.to }

    if (update.selectionSet) {
      const stillOnFocusedCapsule =
        focusedCapsuleSpan !== null &&
        sel.from === focusedCapsuleSpan.from &&
        sel.to === focusedCapsuleSpan.to
      if (!stillOnFocusedCapsule && (focusedCapsuleSpan !== null || focusedFromSvg)) {
        focusedAwarenessTarget.value = undefined
        focusedCapsuleSpan = null
        focusedFromSvg = false
      }
    }
    scheduleAwarenessUpdate()
  } else if (prevUnsynced !== nextUnsynced) {
    scheduleAwarenessUpdate()
  }
})

const cmExtraExtensions: Extension[] = [
  editorFeedbackField,
  agentLineBadgeGutter,
  cmAwarenessUpdateListener,
]

function teardownAwarenessSocket(sendOffline: boolean): void {
  if (awarenessTimer !== null) {
    globalThis.clearTimeout(awarenessTimer)
    awarenessTimer = null
  }
  pendingAwarenessFrame = null
  const sock = awarenessSocket
  const prevDraftId = awarenessSocketDraftId
  awarenessSocket = null
  awarenessSocketDraftId = ''
  if (!sock) {
    return
  }
  if (sendOffline && prevDraftId && sock.readyState === 1 && typeof sock.send === 'function') {
    try {
      sock.send(
        JSON.stringify({
          kind: 'awareness_update',
          type: 'awareness_update',
          editor_session_id: editorSessionId,
          draft_id: prevDraftId,
          draft_rev: cmEditorRef.value?.getSyncedRev() ?? effectiveDraftRev.value,
          cursor_utf16: 0,
          has_unsynced_local_edits: false,
          online: false,
        } satisfies AwarenessUpdatePayload),
      )
    } catch {
      // Ignore teardown send errors.
    }
  }
  sock.onopen = null
  sock.onmessage = null
  sock.onerror = null
  sock.onclose = null
  try {
    if (sock.readyState === 0 || sock.readyState === 1) {
      sock.close()
    }
  } catch {
    // Ignore already closed socket.
  }
}

function clearAgentFeedback(): void {
  if (agentPulseTimer !== null) {
    globalThis.clearTimeout(agentPulseTimer)
    agentPulseTimer = null
  }
  agentPulse.value = null
  const cmView = cmEditorRef.value?.getView()
  if (cmView) {
    cmView.dispatch({
      effects: [
        setAgentPulseRangesEffect.of(null),
        setAgentLineFeedbackEffect.of(null),
      ],
    })
  }
}

function resetDraftScopedState(sendOffline: boolean, preserveAnalysisForDraftId = ''): void {
  draftScopeEpoch += 1
  diagnosticsFetchSeq += 1
  teardownAwarenessSocket(sendOffline)
  clearAgentFeedback()
  focusedAwarenessTarget.value = undefined
  focusedCapsuleSpan = null
  focusedFromSvg = false
  selectedProcessTarget.value = null
  activeDiagnosticIndex.value = null
  hasUnsyncedLocalEdits.value = false
  if (!preserveAnalysisForDraftId || serverAnalysisDraftId.value !== preserveAnalysisForDraftId) {
    serverDiagnostics.value = []
    serverPublishable.value = null
    serverStateMachine.value = null
    serverAnalysisDraftId.value = ''
    serverAnalysisRev.value = -1
  }
}

function ensureAwarenessSocket(): void {
  const draftId = effectiveDraftId.value.trim()
  if (!props.enableAwareness || !draftId) {
    teardownAwarenessSocket(true)
    return
  }
  if (awarenessSocket && awarenessSocketDraftId === draftId) {
    return
  }
  teardownAwarenessSocket(true)
  const ctor =
    props.awarenessWsFactory ??
    (globalThis.WebSocket as unknown as WebSocketCtor | undefined)
  if (!ctor) {
    return
  }
  try {
    const sock = new ctor(buildDraftWebSocketUrl(draftId)) as AwarenessWebSocket
    const epochAtConnect = draftScopeEpoch
    awarenessSocket = sock
    awarenessSocketDraftId = draftId
    sock.onopen = () => {
      if (
        epochAtConnect !== draftScopeEpoch ||
        awarenessSocket !== sock ||
        !pendingAwarenessFrame ||
        typeof sock.send !== 'function'
      ) {
        return
      }
      try {
        sock.send(pendingAwarenessFrame)
        pendingAwarenessFrame = null
      } catch {
        // Ignore send error on reconnect.
      }
    }
    sock.onclose = () => {
      if (awarenessSocket === sock) {
        awarenessSocket = null
        awarenessSocketDraftId = ''
      }
    }
  } catch {
    awarenessSocket = null
    awarenessSocketDraftId = ''
  }
}

function flushAwarenessUpdate(expectedEpoch = draftScopeEpoch, expectedDraftId = effectiveDraftId.value): void {
  if (expectedEpoch !== draftScopeEpoch || expectedDraftId !== effectiveDraftId.value) {
    return
  }
  const cmView = cmEditorRef.value?.getView()
  const selFrom = cmView
    ? cmView.state.selection.main.from
    : (lastSelection.value?.start ?? 0)
  const selTo = cmView
    ? cmView.state.selection.main.to
    : (lastSelection.value?.end ?? selFrom)
  const cursorHead = cmView
    ? cmView.state.selection.main.head
    : lastSelectionHead.value
  const unsynced = cmView
    ? sendableUpdates(cmView.state).length > 0
    : hasUnsyncedLocalEdits.value
  hasUnsyncedLocalEdits.value = unsynced

  const payload: AwarenessUpdatePayload = {
    kind: 'awareness_update',
    type: 'awareness_update',
    editor_session_id: editorSessionId,
    draft_id: effectiveDraftId.value,
    draft_rev: cmEditorRef.value?.getSyncedRev() ?? effectiveDraftRev.value,
    cursor_utf16: cursorHead,
    selection_utf16: { from: selFrom, to: selTo },
    focused_target: focusedAwarenessTarget.value,
    has_unsynced_local_edits: unsynced,
  }
  emit('awareness-update', payload)
  if (!props.enableAwareness || !effectiveDraftId.value) {
    return
  }
  ensureAwarenessSocket()
  const serialized = JSON.stringify(payload)
  if (awarenessSocket && awarenessSocket.readyState === 1 && typeof awarenessSocket.send === 'function') {
    try {
      awarenessSocket.send(serialized)
    } catch {
      pendingAwarenessFrame = serialized
    }
  } else if (awarenessSocket && awarenessSocket.readyState === 0) {
    pendingAwarenessFrame = serialized
  }
}

function scheduleAwarenessUpdate(): void {
  if (awarenessTimer !== null) {
    globalThis.clearTimeout(awarenessTimer)
    awarenessTimer = null
  }
  const epochAtSchedule = draftScopeEpoch
  const draftIdAtSchedule = effectiveDraftId.value
  const delay = Math.max(0, props.awarenessDebounceMs)
  if (delay === 0) {
    flushAwarenessUpdate(epochAtSchedule, draftIdAtSchedule)
    return
  }
  awarenessTimer = globalThis.setTimeout(() => {
    awarenessTimer = null
    flushAwarenessUpdate(epochAtSchedule, draftIdAtSchedule)
  }, delay)
}

function handleSelectFsmNode(node: StateMachineNode): void {
  selectedProcessTarget.value = { kind: 'state', id: node.id }
  focusedAwarenessTarget.value = { kind: 'state', id: node.id }
  focusedCapsuleSpan = null
  focusedFromSvg = true
  scheduleAwarenessUpdate()
}

function handleSelectFsmEdge(edge: StateMachineEdge): void {
  selectedProcessTarget.value = { kind: 'transition', id: edge.id }
  focusedAwarenessTarget.value = { kind: 'transition', id: edge.id }
  focusedCapsuleSpan = null
  focusedFromSvg = true
  scheduleAwarenessUpdate()
}

function handleInspectorSelectTarget(target: ProcessFocusSelection): void {
  selectedProcessTarget.value = { ...target }
  focusedAwarenessTarget.value = { kind: target.kind, id: target.id }
  focusedCapsuleSpan = null
  focusedFromSvg = true
  scheduleAwarenessUpdate()
}

function handleCapsuleFocus(payload: CapsuleFocusPayload): void {
  focusedAwarenessTarget.value = { kind: payload.kind, id: payload.id }
  focusedCapsuleSpan = { from: payload.span_utf16[0], to: payload.span_utf16[1] }
  focusedFromSvg = false
  lastSelection.value = { start: payload.span_utf16[0], end: payload.span_utf16[1] }
  lastSelectionHead.value = payload.span_utf16[1]
  if (payload.kind === 'state' || payload.kind === 'transition') {
    const targetKind: 'state' | 'transition' =
      payload.kind === 'state' ? 'state' : 'transition'
    selectedProcessTarget.value = { kind: targetKind, id: payload.id }
  }
  scheduleAwarenessUpdate()
}

async function handleDiagnosticJump(payload: DiagnosticJumpPayload): Promise<void> {
  const idx = effectiveDiagnostics.value.indexOf(payload.diagnostic)
  activeDiagnosticIndex.value = idx >= 0 ? idx : null
  await jumpToTarget({ source: 'editor', line: payload.line, text: '' })
  const lines = content.value.split('\n')
  const lineIdx = Math.max(0, payload.line - 1)
  const lineText = lines[lineIdx] ?? ''
  const lineStart = offsetForLineCol(content.value, payload.line, 1)
  const lineEnd = Math.min(content.value.length, lineStart + lineText.length)
  const colOffset =
    typeof payload.utf16_offset === 'number' &&
    payload.utf16_offset >= lineStart &&
    payload.utf16_offset <= lineEnd
      ? payload.utf16_offset
      : Math.min(lineEnd, offsetForLineCol(content.value, payload.line, payload.col))
  const selStart = colOffset < lineEnd ? colOffset : lineStart
  const selEnd = lineEnd > selStart ? lineEnd : Math.min(content.value.length, selStart + 1)
  cmEditorRef.value?.setSelection(selStart, selEnd)
  const cmView = cmEditorRef.value?.getView()
  if (cmView) {
    cmView.dispatch({
      effects: setDiagnosticHighlightLineEffect.of(payload.line),
    })
  }
  cmEditorRef.value?.focus()
  if (editorRef.value) {
    editorRef.value.setSelectionRange(selStart, selEnd)
  }
}

function lineNumberAtOffset(doc: string, offset: number): number {
  const clamped = Math.max(0, Math.min(offset, doc.length))
  let line = 1
  for (let i = 0; i < clamped; i += 1) {
    if (doc[i] === '\n') {
      line += 1
    }
  }
  return line
}

function handleDraftSynced(payload: { draftId: string; draftRev: number; content: string }): void {
  if (payload.draftId && (!props.draftId || props.draftId === payload.draftId)) {
    hydratedDraftId.value = payload.draftId
    hydratedDraftRev.value = payload.draftRev
  }
  const cmView = cmEditorRef.value?.getView()
  hasUnsyncedLocalEdits.value = cmView ? sendableUpdates(cmView.state).length > 0 : false
  scheduleAwarenessUpdate()
}

function handleRemoteAgentDelta(delta: DraftDelta): void {
  if (delta.draft_id && delta.rev > 0) {
    void refreshServerDiagnostics(delta.draft_id, delta.rev)
  }
  const principal = (delta.editor_principal ?? '').trim()
  const isAgent = /^agent:|^bot:/i.test(principal) || Boolean(delta.delegation_id)
  if (!isAgent) {
    return
  }
  const cmView = cmEditorRef.value?.getView()
  const doc = cmView?.state.doc.toString() ?? cmEditorRef.value?.getContent() ?? content.value
  const sortedChanges = [...(delta.changes ?? [])].sort(
    (a, b) => a.from - b.from || a.to - b.to,
  )
  let shift = 0
  let mappedSpans: Array<{ from: number; to: number }> = []
  for (const ch of sortedChanges) {
    const insertLen = normalizeLineEndings(ch.insert).length
    const postFrom = ch.from + shift
    const postTo = postFrom + Math.max(1, insertLen)
    mappedSpans.push({ from: postFrom, to: postTo })
    shift += insertLen - (ch.to - ch.from)
  }

  // Map post-remote spans through any unconfirmed local CM6 updates rebased on top.
  if (cmView) {
    const pendingLocal = sendableUpdates(cmView.state)
    for (const upd of pendingLocal) {
      mappedSpans = mappedSpans.map((span) => {
        const nextFrom = upd.changes.mapPos(span.from, 1)
        const nextTo = Math.max(nextFrom + 1, upd.changes.mapPos(span.to, -1))
        return { from: nextFrom, to: nextTo }
      })
    }
  }

  const clampedSpans = mappedSpans.map((span) => {
    const start = Math.max(0, Math.min(span.from, doc.length))
    const end = Math.max(start, Math.min(span.to, doc.length))
    return { from: start, to: Math.max(end, Math.min(doc.length, start + 1)) }
  })

  const lines = new Set<number>()
  const states = new Set<string>()
  const transitions = new Set<string>()
  const scanned = scanPrimitivesInMarkdown(doc)

  for (const span of clampedSpans) {
    lines.add(lineNumberAtOffset(doc, span.from))
    for (const prim of scanned.primitives) {
      if (prim.from < span.to && prim.to > span.from) {
        const stableId = prim.stableId || prim.id
        if (prim.kind === 'state') {
          states.add(stableId)
        } else if (prim.kind === 'transition') {
          transitions.add(stableId)
        }
      }
    }
  }

  const sortedLines = Array.from(lines).sort((a, b) => a - b)
  const resolvedPrincipal = principal || 'agent'
  agentPulse.value = {
    principal: resolvedPrincipal,
    rev: delta.rev,
    states: Array.from(states),
    transitions: Array.from(transitions),
    lines: sortedLines,
  }
  if (cmView) {
    cmView.dispatch({
      effects: [
        setAgentPulseRangesEffect.of(clampedSpans),
        setAgentLineFeedbackEffect.of({
          lines: sortedLines,
          principal: resolvedPrincipal,
          rev: delta.rev,
        }),
      ],
    })
  }
  if (agentPulseTimer !== null) {
    globalThis.clearTimeout(agentPulseTimer)
  }
  const epochAtPulse = draftScopeEpoch
  agentPulseTimer = globalThis.setTimeout(() => {
    if (epochAtPulse !== draftScopeEpoch) {
      return
    }
    clearAgentFeedback()
  }, 2800)
}
let lastFocusTarget: 'cm' | 'textarea' = 'cm'
const editorMirrorRef = ref<HTMLElement | null>(null)
const editorScrollTop = ref(0)
const editorLineMetrics = ref<{ top: number; height: number }[]>([])
const baseMarkdown = ref(props.wiki.content_markdown ?? '')
const content = ref(baseMarkdown.value)
const summary = ref('词条修订')
const view = ref<'context' | 'changes' | 'preview'>('context')
const sourceMode = ref(true)
const bufferBaseVersion = ref(props.wiki.version)
const bufferBaseMarkdown = ref(baseMarkdown.value)
const draftOverlayOverride = ref(false)

function draftToken(principal: string, entity: string): number {
  return sharedDraftOpState(principal, entity).token
}

function bumpDraftToken(principal: string, entity: string): number {
  const state = sharedDraftOpState(principal, entity)
  state.token += 1
  return state.token
}

const editorMirrorLines = computed(() => content.value.split('\n'))

function displayColumnWidth(line: string): number {
  let width = 0
  for (const char of line) {
    if (char === '\t') {
      width += 4
    } else if (/[\u1100-\u115f\u2e80-\ua4cf\uac00-\ud7a3\uf900-\ufaff\ufe30-\ufe4f\uff00-\uff60\uffe0-\uffe6]/u.test(char)) {
      width += 2
    } else {
      width += 1
    }
  }
  return width
}

function measureEditorLines(): void {
  const lines = content.value.split('\n')
  const mirror = editorMirrorRef.value
  const textarea = editorRef.value
  if (mirror && textarea && textarea.clientWidth > 0) {
    // Match the textarea's actual content width (excluding its scrollbar) so
    // wrapped-line measurements line up with the visible source lines.
    mirror.style.width = `${textarea.clientWidth + 2}px`
    mirror.style.right = 'auto'
  }
  const metrics: { top: number; height: number }[] = []
  let measured = false
  if (mirror) {
    const children = Array.from(mirror.children) as HTMLElement[]
    if (children.length === lines.length) {
      const tops = children.map((child) => child.offsetTop)
      const heights = children.map((child) => child.offsetHeight)
      if (heights.some((height) => height > 0) || tops.some((top) => top > 0)) {
        measured = true
        for (let index = 0; index < lines.length; index += 1) {
          metrics.push({
            top: tops[index] ?? 0,
            height: heights[index] || 21,
          })
        }
      }
    }
  }
  if (!measured) {
    const mirrorWidth = mirror?.clientWidth || textarea?.clientWidth || 640
    const usable = Math.max(80, mirrorWidth - 46)
    const charsPerRow = Math.max(8, Math.floor(usable / 7.8))
    const lineHeight = 21
    let top = 12
    for (const line of lines) {
      const rows = Math.max(1, Math.ceil(displayColumnWidth(line) / charsPerRow))
      const height = rows * lineHeight
      metrics.push({ top, height })
      top += height
    }
  }
  editorLineMetrics.value = metrics
}

function markerTop(marker: { editorLine: number; slot?: number }): number {
  const metrics = editorLineMetrics.value
  const slot = marker.slot ?? 0
  if (metrics.length === 0) {
    return 12 + slot * 10
  }
  const index = Math.max(0, Math.min(marker.editorLine - 1, metrics.length))
  if (index >= metrics.length) {
    const last = metrics[metrics.length - 1]
    return last.top + last.height + slot * 10
  }
  return metrics[index].top + slot * 10 + 1
}

const undoStack = ref<string[]>([])
const redoStack = ref<string[]>([])
let lastContent = content.value
let userTouched = false
let draftHydrated = false
const textRevision = ref(0)
const summaryRevision = ref(0)
let lastServerDraft: { content: string; summary: string } | null = null

const statusKind = ref<'info' | 'success' | 'warning' | 'error'>('info')
const statusMessage = ref('')
const rescueMessage = ref('')
const rescueSavedTo = ref<'server' | 'local' | 'none'>('none')
const staleConflict = ref(false)
const serverPartialLocked = ref(false)
const needsReevalNotice = ref(false)
const evalRefreshing = ref(false)
const evalRefreshed = ref(false)
const savingDraft = ref(false)
const submitting = ref(false)

const conflictActive = ref(false)
const conflictResolved = ref(false)
const conflictLatestLoaded = ref(false)
const conflictLatestContent = ref('')
const conflictLatestVersion = ref(0)
const conflictBaseVersion = ref(0)
const conflictBaseMarkdown = ref('')
const conflictStaleContent = ref('')
const publishedVersion = ref<number | null>(null)
const divergentDraft = ref<DraftCandidate | null>(null)
const draftCleanupWarning = ref('')

const syntaxErrors = ref<WikiValidationError[]>([])
const syntaxFocusLine = ref<{
  line: number
  col: number
  text: string
  offset: number
  length: number
} | null>(null)
const retractDialogOpen = ref(false)
const retractChecked = ref(false)
const retractReason = ref('')
const retractError = ref('')

const atTrigger = ref<AtTrigger | null>(null)
const popoverOpen = ref(false)
const popoverKeyword = ref('')
const popoverInitialMode = ref<'mention' | 'relation'>('mention')
const popoverAnchor = ref<{ top: number; left: number } | null>(null)
const triggerRange = ref<{ start: number; end: number } | null>(null)
const relationEditRange = ref<{ start: number; end: number } | null>(null)
const relationEditTargetId = ref('')
const relationEditTargetName = ref('')
const relationEditPredicate = ref('')
const relationEditDirection = ref<'->' | '<-' | undefined>(undefined)
const relationEditPhrase = ref('')
const relationEditNegative = ref(false)
const relationEditObservationId = ref('')
const relationEditClaimId = ref('')
const relationEditLinkId = ref('')
const relationEditOriginalSignature = ref('')
const lastSelection = ref<{ start: number; end: number } | null>(null)
const hintAnchor = ref<{ top: number; left: number } | null>(null)
const navFocus = ref<NavTarget | null>(null)
let popoverReturnFocus: HTMLElement | null = null
let popoverOriginalSelection: { start: number; end: number } | null = null
let commentsRequestSeq = 0
let commentsMutationSeq = 0
let draftRequestSeq = 0

const commentsState = ref<ReviewComment[]>([...props.comments])
const activeAnchor = ref('para:1')
const extraEntities = ref<Record<string, WikiEntity>>({})
const inspectingEvidence = ref<{ id: string; observation: WikiObservation } | null>(null)

const partialLocked = computed(
  () => props.wiki.has_redacted_content === true || serverPartialLocked.value,
)

const entityId = computed(() => props.wiki.entity_id)
const ownerSpacePath = computed(() => props.wiki.owner_space_path)
const hydration = computed(() => hydrationForWiki(props.wiki))
const renderHydration = computed(() => ({
  ...hydration.value,
  entities: { ...hydration.value.entities, ...extraEntities.value },
}))

const permissionState = computed<'govern' | 'non-govern' | 'unknown'>(() => {
  if (props.historical) {
    return 'unknown'
  }
  if (props.permission) {
    return props.permission
  }
  return props.canGovern ? 'govern' : 'non-govern'
})

const pendingCommittedVersion = computed(
  () =>
    publishedVersion.value !== null &&
    bufferBaseVersion.value === publishedVersion.value &&
    props.wiki.version < publishedVersion.value,
)
const conflictBlocking = computed(
  () =>
    (conflictActive.value && !conflictResolved.value) ||
    bufferBaseVersion.value === 0 ||
    (bufferBaseVersion.value !== props.wiki.version && !pendingCommittedVersion.value),
)

const proposalActive = computed(
  () => props.proposalId.trim() !== '' || (props.proposalMarkdown ?? '').trim() !== '',
)
const proposalContent = computed(() => props.proposalMarkdown ?? '')
const proposalBaseContent = computed(() =>
  props.proposalBaseVersion === 0 ? '' : (props.proposalBaseMarkdown ?? ''),
)
const activeAfterSource = computed<SourceId>(() => (proposalActive.value ? 'proposal' : 'editor'))
const activeBeforeSource = computed<SourceId>(() => 'base')
const activeAfterMarkdown = computed(() =>
  proposalActive.value ? proposalContent.value : content.value,
)
const activeBeforeMarkdown = computed(() =>
  proposalActive.value ? proposalBaseContent.value : baseMarkdown.value,
)

const anchorSourceMarkdown = computed(() =>
  proposalActive.value ? proposalContent.value : content.value,
)

const activeDiffRows = computed(() =>
  diffLines(activeBeforeMarkdown.value, activeAfterMarkdown.value),
)
// The editable gutter always describes the personal draft against the revision
// it was edited from, never the selected PR's diff.
const draftDiffRows = computed(() =>
  diffLines(bufferBaseMarkdown.value, content.value),
)
const hasChanges = computed(() => activeDiffRows.value.some((row) => row.kind !== 'same'))
const changeCount = computed(() => diffChunkCount(activeDiffRows.value))
const foldedDiffRows = computed(() => foldDiffRows(activeDiffRows.value, 2))

const outline = computed(() => {
  const before = headingLines(activeBeforeMarkdown.value)
  const after = headingLines(activeAfterMarkdown.value)
  const usedBefore = new Set<number>()
  const rows: {
    key: string
    text: string
    status: 'same' | 'removed' | 'added'
    line: number
    target: NavTarget
  }[] = []
  for (const h of after) {
    const matchIndex = before.findIndex((b, index) => !usedBefore.has(index) && b.text === h.text)
    if (matchIndex >= 0) {
      usedBefore.add(matchIndex)
    }
    rows.push({
      key: `after-${h.id}`,
      text: h.text,
      status: matchIndex >= 0 ? 'same' : 'added',
      line: h.line,
      target: { source: activeAfterSource.value, line: h.line, text: h.text },
    })
  }
  before.forEach((h, index) => {
    if (!usedBefore.has(index)) {
      rows.push({
        key: `before-${h.id}`,
        text: h.text,
        status: 'removed',
        line: h.line,
        target: { source: activeBeforeSource.value, line: h.line, text: h.text },
      })
    }
  })
  return rows
})

const changeNavItems = computed(() =>
  activeDiffRows.value
    .filter((row) => row.kind !== 'same')
    .map((row, index) => {
      const added = row.kind === 'added'
      const target: NavTarget = {
        source: added ? activeAfterSource.value : activeBeforeSource.value,
        line: (added ? row.afterLine : row.beforeLine) ?? 1,
        text: row.text,
      }
      return {
        key: `${row.kind}-${target.line}-${index}`,
        kind: row.kind,
        text: row.text,
        line: target.line,
        target,
      }
    }),
)

const contextLineMarkers = computed(() => {
  const rows = draftDiffRows.value
  const markers: {
    key: string
    kind: 'added' | 'removed'
    source: SourceId
    line: number
    text: string
    target: NavTarget
    editorLine: number
    slot: number
  }[] = []
  const lineSlots = new Map<number, number>()
  let editorCursor = 1
  for (let index = 0; index < rows.length; index += 1) {
    const row = rows[index]
    if (row.kind === 'same') {
      if (row.afterLine !== undefined) {
        editorCursor = row.afterLine + 1
      }
      continue
    }
    const added = row.kind === 'added'
    let editorLine: number
    if (added) {
      editorLine = row.afterLine ?? editorCursor
      editorCursor = editorLine + 1
    } else {
      let boundary = editorCursor
      for (let nextIndex = index + 1; nextIndex < rows.length; nextIndex += 1) {
        const nextRow = rows[nextIndex]
        if (nextRow.afterLine !== undefined) {
          boundary = nextRow.afterLine
          break
        }
        if (nextRow.kind === 'same' || nextRow.kind === 'added') {
          break
        }
      }
      editorLine = boundary
    }
    const target: NavTarget = {
      source: 'editor',
      line: editorLine,
      text: row.text,
    }
    const slot = lineSlots.get(editorLine) ?? 0
    lineSlots.set(editorLine, slot + 1)
    markers.push({
      key: `context-${row.kind}-${editorLine}-${index}`,
      kind: row.kind,
      source: added ? 'editor' : 'base',
      line: (added ? row.afterLine : row.beforeLine) ?? 1,
      text: row.text,
      target,
      editorLine,
      slot,
    })
  }
  return markers
})

// Review-source markers belong to the selected PR/base diff, independent of
// the editable draft gutter.
const reviewLineMarkerMap = computed(() => {
  const map = new Map<string, { kind: 'added' | 'removed'; text: string }>()
  for (const row of activeDiffRows.value) {
    if (row.kind === 'same') {
      continue
    }
    const source = row.kind === 'added' ? activeAfterSource.value : activeBeforeSource.value
    const line = row.kind === 'added' ? row.afterLine : row.beforeLine
    if (line === undefined) {
      continue
    }
    const key = `${source}:${line}`
    if (!map.has(key)) {
      map.set(key, { kind: row.kind, text: row.text })
    }
  }
  return map
})

const reviewSourceView = computed<{ source: 'proposal' | 'base'; markdown: string } | null>(() => {
  if (navFocus.value?.source === 'proposal') {
    return {
      source: 'proposal',
      markdown: proposalActive.value ? proposalContent.value : content.value,
    }
  }
  if (navFocus.value?.source === 'base') {
    return {
      source: 'base',
      markdown: proposalActive.value ? proposalBaseContent.value : baseMarkdown.value,
    }
  }
  if (proposalActive.value) {
    return { source: 'proposal', markdown: proposalContent.value }
  }
  return null
})

const showReviewSource = computed(
  () =>
    reviewSourceView.value !== null &&
    !partialLocked.value &&
    !draftOverlayOverride.value,
)
const reviewSourceId = computed<'proposal' | 'base'>(() => reviewSourceView.value?.source ?? 'proposal')

const reviewSourceLines = computed(() => (reviewSourceView.value?.markdown ?? '').split('\n'))

const evidenceItems = computed(() =>
  Object.entries(props.wiki.observations ?? {}).map(([id, obs]) => ({
    id,
    title: obs.title || id,
    category: obs.media_category || '依据',
    externalUrl: obs.external_url || '',
    observation: obs,
  })),
)

const removedAnchors = computed(() =>
  detectRemovedAnchors(baseMarkdown.value, content.value),
)

const hasRemovedAnchors = computed(
  () => removedAnchors.value.claims.length > 0 || removedAnchors.value.links.length > 0,
)

const submitLabel = computed(() => {
  if (props.historical) {
    return '历史版本不可提交'
  }
  if (permissionState.value === 'unknown') {
    return '权限确认中…'
  }
  return permissionState.value === 'govern' ? '✓ 直接发布生效' : '提交更改请求待审'
})

const commentCounts = computed(() => unresolvedCommentCounts(commentsState.value))
const generalComments = computed(() => groupCommentsByAnchor(commentsState.value, ''))

const proposalBlocks = computed(() =>
  splitMarkdownBlocks(anchorSourceMarkdown.value).map((block, index) => {
    const ref = `para:${index + 1}`
    const compact = block.text.replace(/\s+/g, ' ').trim()
    return {
      ref,
      side: 'proposal' as const,
      index: index + 1,
      excerpt: compact.length > 60 ? `${compact.slice(0, 60)}…` : compact,
      fullText: block.text,
      startLine: block.startLine,
      endLine: block.endLine,
      comments: groupCommentsByAnchor(commentsState.value, ref),
    }
  }),
)

const baseProposalBlocks = computed(() => {
  if (!proposalActive.value) {
    return []
  }
  return splitMarkdownBlocks(proposalBaseContent.value).map((block, index) => {
    const ref = `base:para:${index + 1}`
    const compact = block.text.replace(/\s+/g, ' ').trim()
    return {
      ref,
      side: 'base' as const,
      index: index + 1,
      excerpt: compact.length > 60 ? `${compact.slice(0, 60)}…` : compact,
      fullText: block.text,
      startLine: block.startLine,
      endLine: block.endLine,
      comments: groupCommentsByAnchor(commentsState.value, ref),
    }
  })
})

const inlineBlocks = computed(() => [
  ...proposalBlocks.value.filter((block) => block.comments.length > 0),
  ...baseProposalBlocks.value.filter((block) => block.comments.length > 0),
])
const proposalSourceBlocks = computed(() => splitMarkdownBlocks(anchorSourceMarkdown.value))
const proposalBaseBlocks = computed(() => splitMarkdownBlocks(activeBeforeMarkdown.value))

function reviewThreadBlocksAt(line: number) {
  if (!reviewSourceView.value) {
    return []
  }
  const source = reviewSourceView.value.source
  const blocks = source === 'base' ? baseProposalBlocks.value : proposalBlocks.value
  const paragraphBlocks = blocks
    .filter((block) => block.comments.length > 0 && block.startLine === line)
    .map((block) => ({ ...block, kind: 'para' as const, lineNumber: line }))
  const lineThreads = anchorThreads.value
    .filter((thread) => {
      if (thread.comments.length === 0) {
        return false
      }
      if (source === 'base') {
        return (
          thread.side === 'base' &&
          /^base:line:/.test(thread.ref) &&
          thread.baseStart === line
        )
      }
      return (
        thread.side === 'proposal' &&
        /^(?:proposal:)?line:/.test(thread.ref) &&
        thread.sourceStart === line
      )
    })
    .map((thread) => ({
      ref: thread.ref,
      side: thread.side,
      index: 0,
      excerpt: '',
      fullText: '',
      startLine: line,
      endLine: line,
      comments: thread.comments,
      kind: 'line' as const,
      lineNumber: line,
    }))
  return [...paragraphBlocks, ...lineThreads]
}

const anchorOptions = computed(() => {
  const options = paragraphAnchors(anchorSourceMarkdown.value)
  const known = new Set(options.map((o) => o.ref))
  if (generalComments.value.length > 0 || activeAnchor.value === '') {
    if (!known.has('')) {
      known.add('')
      options.push({ ref: '', label: '总体讨论（未锚定）', line: 1 })
    }
  }
  for (const comment of commentsState.value) {
    const ref = (comment.anchor_ref ?? '').trim()
    if (ref === '' || known.has(ref)) {
      continue
    }
    known.add(ref)
    const baseMatch = /^base:para:(\d+)$/.exec(ref)
    if (baseMatch) {
      const block = proposalBaseBlocks.value[Number(baseMatch[1]) - 1]
      options.push({
        ref,
        label: `原文段落 · ${baseMatch[1]}`,
        line: block?.startLine ?? 1,
      })
      continue
    }
    const baseLine = /^base:line:(\d+)$/.exec(ref)
    if (baseLine) {
      options.push({ ref, label: `原文第 ${baseLine[1]} 行`, line: Number(baseLine[1]) })
      continue
    }
    const proposalLine = /^(?:proposal:)?line:(\d+)$/.exec(ref)
    if (proposalLine) {
      options.push({ ref, label: `修订第 ${proposalLine[1]} 行`, line: Number(proposalLine[1]) })
      continue
    }
    options.push({ ref, label: `批注锚点 · ${ref}`, line: 1 })
  }
  return options
})

const activeAnchorLabel = computed(() => {
  if (activeAnchor.value === '') {
    return '总体讨论（未锚定）'
  }
  const found = anchorOptions.value.find((o) => o.ref === activeAnchor.value)
  return found?.label ?? `段落 · ${activeAnchor.value}`
})

const activeAnchorComments = computed(() =>
  groupCommentsByAnchor(commentsState.value, activeAnchor.value),
)

const anchorSummary = computed(() =>
  anchorOptions.value
    .map((option) => ({
      ...option,
      count: groupCommentsByAnchor(commentsState.value, option.ref).length,
    }))
    .filter((option) => option.count > 0),
)

const activeAnchorInlineMounted = computed(() => {
  if (view.value === 'context') {
    if (activeAnchor.value === '') {
      return generalComments.value.length > 0
    }
    return inlineBlocks.value.some((block) => block.ref === activeAnchor.value)
  }
  if (view.value === 'changes') {
    if (activeAnchor.value === '') {
      return generalComments.value.length > 0
    }
    return foldedDiffRows.value.some(
      (row) =>
        row.kind !== 'fold' &&
        threadsForRow(row).some((thread) => thread.ref === activeAnchor.value),
    )
  }
  return false
})

const anchorThreads = computed(() => {
  const list: {
    ref: string
    comments: ReviewComment[]
    sourceStart?: number
    sourceEnd?: number
    baseStart?: number
    baseEnd?: number
    side: 'proposal' | 'base'
  }[] = []
  for (const option of anchorOptions.value) {
    if (option.ref === '') {
      continue
    }
    const comments = groupCommentsByAnchor(commentsState.value, option.ref)
    if (comments.length === 0) {
      continue
    }
    let sourceStart: number | undefined
    let sourceEnd: number | undefined
    let baseStart: number | undefined
    let baseEnd: number | undefined
    let side: 'proposal' | 'base' = 'proposal'
    const basePara = /^base:para:(\d+)$/.exec(option.ref)
    const baseLine = /^base:line:(\d+)$/.exec(option.ref)
    if (basePara) {
      side = 'base'
      const block = proposalBaseBlocks.value[Number(basePara[1]) - 1]
      baseStart = block?.startLine
      baseEnd = block?.endLine
    } else if (baseLine) {
      side = 'base'
      baseStart = Number(baseLine[1])
      baseEnd = baseStart
    } else {
      const para = /^para:(\d+)$/.exec(option.ref)
      const line = /^(?:proposal:)?line:(\d+)$/.exec(option.ref)
      if (para) {
        const block = proposalSourceBlocks.value[Number(para[1]) - 1]
        sourceStart = block?.startLine
        sourceEnd = block?.endLine
      } else if (line) {
        sourceStart = Number(line[1])
        sourceEnd = sourceStart
      }
    }
    list.push({
      ref: option.ref,
      comments,
      sourceStart,
      sourceEnd,
      baseStart,
      baseEnd,
      side,
    })
  }
  return list
})

const hintText = computed(() =>
  atTrigger.value && !popoverOpen.value ? '输入关键词后按 Tab 开始搜索对象' : '',
)
const hintStyle = computed(() => {
  const anchor = hintAnchor.value ?? { top: 8, left: 8 }
  return {
    position: 'fixed' as const,
    top: `${anchor.top}px`,
    left: `${anchor.left}px`,
    pointerEvents: 'none' as const,
  }
})

const ProseRenderer = defineComponent({
  name: 'WikiEditorProseRenderer',
  props: {
    markdown: { type: String, required: true },
  },
  setup(renderProps) {
    return () =>
      renderWikiMarkdown(renderProps.markdown, {
        hydration: renderHydration.value,
        currentEntityId: entityId.value,
        headings: props.wiki.headings,
        onSelect: handleProseSelect,
        onEdit: handleProseEdit,
      })
  },
})

watch(
  () => [props.wiki.entity_id, props.wiki.version, props.wiki.content_markdown] as const,
  ([nextEntity, nextVersion, nextContent], previous) => {
    const prev = previous as readonly [string, number, string] | undefined
    const entityChanged = !prev || prev[0] !== nextEntity
    if (entityChanged) {
      resetForEntity(nextContent ?? '')
      return
    }
    if (prev[1] === nextVersion) {
      if (prev[2] !== nextContent && content.value === baseMarkdown.value && !conflictActive.value) {
        baseMarkdown.value = nextContent ?? ''
        content.value = baseMarkdown.value
        bufferBaseMarkdown.value = baseMarkdown.value
        lastContent = content.value
      }
      return
    }
    if (conflictActive.value && !conflictResolved.value) {
      conflictLatestContent.value = nextContent ?? ''
      conflictLatestVersion.value = nextVersion
      conflictLatestLoaded.value = true
      return
    }
    if (publishedVersion.value === nextVersion) {
      baseMarkdown.value = nextContent ?? ''
      bufferBaseVersion.value = nextVersion
      bufferBaseMarkdown.value = baseMarkdown.value
      if (content.value === baseMarkdown.value) {
        content.value = baseMarkdown.value
        lastContent = content.value
      } else {
        lastContent = content.value
      }
      return
    }
    const newerEdits = content.value !== baseMarkdown.value
    if (newerEdits) {
      const fence = captureDraftSessionFence()
      const oldBase = baseMarkdown.value
      const previousBaseVersion = bufferBaseVersion.value || prev[1]
      // Keep the dirty buffer anchored to the revision it was edited from and
      // surface the newer revision as an explicit conflict instead of pairing
      // stale prose with the new base version.
      bufferBaseVersion.value = previousBaseVersion
      bufferBaseMarkdown.value = oldBase
      conflictActive.value = true
      conflictResolved.value = false
      conflictLatestLoaded.value = true
      conflictBaseVersion.value = previousBaseVersion
      conflictBaseMarkdown.value = oldBase
      conflictLatestVersion.value = nextVersion
      conflictLatestContent.value = nextContent ?? ''
      conflictStaleContent.value = content.value
      staleConflict.value = true
      lastContent = content.value
      userTouched = true
      const displayedSummary = summary.value.trim() || '词条修订'
      const serverSummary = (lastServerDraft?.summary ?? '').trim() || '词条修订'
      const displayedServerDraft =
        lastServerDraft !== null &&
        lastServerDraft.content === content.value &&
        serverSummary === displayedSummary
      if (!displayedServerDraft) {
        saveLocalDraft(entityId.value, content.value, summary.value.trim() || '词条修订', {
          principal: fence.principal,
          unsynced: true,
          baseVersion: previousBaseVersion,
          baseMarkdown: oldBase,
          updateRescue: false,
        })
      }
      setStatus(
        'warning',
        '词条已更新为最新版本；你的未提交修改基于旧版本，已保留为本地草稿，请先合并或覆盖后再提交。',
      )
      return
    }
    resetForEntity(nextContent ?? '')
  },
)

function resetForEntity(nextContent: string): void {
  baseMarkdown.value = nextContent
  bufferBaseVersion.value = props.wiki.version
  bufferBaseMarkdown.value = nextContent
  draftOverlayOverride.value = false
  content.value = nextContent
  lastContent = content.value
  textRevision.value += 1
  undoStack.value = []
  redoStack.value = []
  userTouched = false
  draftHydrated = false
  divergentDraft.value = null
  navFocus.value = null
  syntaxErrors.value = []
  syntaxFocusLine.value = null
  staleConflict.value = false
  serverPartialLocked.value = false
  needsReevalNotice.value = false
  conflictActive.value = false
  conflictResolved.value = false
  conflictLatestLoaded.value = false
  conflictBaseMarkdown.value = ''
  publishedVersion.value = null
  extraEntities.value = {}
  void hydrateDraft()
}

function mergeComments(
  existing: ReviewComment[],
  incoming: ReviewComment[],
): ReviewComment[] {
  const byId = new Map<string, ReviewComment>()
  for (const comment of existing) {
    if (comment && comment.comment_id) {
      byId.set(comment.comment_id, comment)
    }
  }
  for (const comment of incoming) {
    if (comment && comment.comment_id) {
      byId.set(comment.comment_id, comment)
    }
  }
  return [...byId.values()].sort((left, right) => {
    const leftTime = String((left as unknown as Record<string, unknown>).created_at ?? '')
    const rightTime = String((right as unknown as Record<string, unknown>).created_at ?? '')
    return leftTime.localeCompare(rightTime) || left.comment_id.localeCompare(right.comment_id)
  })
}

watch(
  () => props.comments,
  (next) => {
    commentsState.value = mergeComments([], next)
  },
  { deep: true },
)

watch(
  () => props.proposalId,
  (next) => {
    commentsRequestSeq += 1
    activeAnchor.value = 'para:1'
    commentsState.value = []
    draftOverlayOverride.value = false
    if (next) {
      void loadComments()
    }
  },
)

watch(
  () => [
    sessionState.generation,
    sessionState.epoch,
    sessionState.authenticated,
    sessionState.identityId,
    sessionState.principalKind,
  ] as const,
  () => {
    draftRequestSeq += 1
    commentsRequestSeq += 1
    closePopover(false)
    resetForEntity(baseMarkdown.value)
    commentsState.value = []
    if (props.proposalId) {
      void loadComments()
    }
  },
)

watch(anchorOptions, (options) => {
  if (options.length > 0 && !options.some((o) => o.ref === activeAnchor.value)) {
    activeAnchor.value = options[0].ref
  }
})

watch(
  () => partialLocked.value,
  (locked) => {
    if (locked) {
      closePopover(false)
    }
  },
)

onMounted(() => {
  window.addEventListener('keydown', onWindowKeydown)
  window.addEventListener('resize', measureEditorLines)
  void nextTick(() => measureEditorLines())
  void resolveObjectKind()
  void hydrateDraft()
  void loadComments()
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onWindowKeydown)
  window.removeEventListener('resize', measureEditorLines)
  draftRequestSeq += 1
  commentsRequestSeq += 1
  objectKindRequestSeq += 1
  resetDraftScopedState(true)
})

watch(effectiveDraftId, (nextDraftId, prevDraftId) => {
  if (nextDraftId !== prevDraftId) {
    const keepInitialHydratedAnalysis = prevDraftId === '' ? nextDraftId.trim() : ''
    resetDraftScopedState(true, keepInitialHydratedAnalysis)
  }
})

watch(entityId, () => {
  resolvedObjectKind.value = ''
  resetDraftScopedState(true)
  void resolveObjectKind()
})

watch([content, sourceMode, () => view.value, () => draftOverlayOverride.value], async () => {
  await nextTick()
  measureEditorLines()
})

function onWindowKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && popoverOpen.value) {
    event.preventDefault()
    closePopover(true)
  }
}

async function hydrateDraft(): Promise<void> {
  if (draftHydrated || userTouched) {
    return
  }
  draftHydrated = true
  if (partialLocked.value) {
    return
  }
  const fence = captureDraftSessionFence()
  const principal = fence.principal
  const entity = entityId.value
  if (!entity) {
    return
  }
  const requestId = ++draftRequestSeq
  let server: DraftCandidate | null = null
  if (typeof props.api.getDraft === 'function') {
    try {
      const draft = await props.api.getDraft(entity)
      if (
        requestId !== draftRequestSeq ||
        !isDraftSessionFenceCurrent(fence) ||
        entityId.value !== entity ||
        userTouched
      ) {
        return
      }
      if (serverDraftPresent(draft)) {
        const collabDraft = draft as Partial<DraftCollabResp>
        if (typeof collabDraft.draft_id === 'string' && collabDraft.draft_id.trim() !== '') {
          hydratedDraftId.value = collabDraft.draft_id.trim()
          hydratedDraftRev.value =
            typeof collabDraft.draft_rev === 'number' && Number.isFinite(collabDraft.draft_rev)
              ? collabDraft.draft_rev
              : 1
        }
        captureDraftAnalysis(collabDraft, entity, draftScopeEpoch)
        server = {
          source: 'server',
          content_markdown: draft.content_markdown ?? '',
          summary: draft.summary ?? '',
          updated_at: draft.updated_at ?? '',
        }
        lastServerDraft = {
          content: draft.content_markdown ?? '',
          summary: draft.summary ?? '',
        }
      }
    } catch {
      // No server draft available; local recovery is still considered below.
    }
  }
  if (
    requestId !== draftRequestSeq ||
    !isDraftSessionFenceCurrent(fence) ||
    entityId.value !== entity ||
    userTouched
  ) {
    return
  }
  const localRecord = readLocalDraft(entity, principal)
  const rescueRecord = readLocalRescue(entity, principal)
  const consumedRecord = localRecord?.consumed === true
  if (
    consumedRecord &&
    server &&
    localRecord &&
    server.content_markdown === localRecord.content_markdown &&
    server.summary === localRecord.summary
  ) {
    draftCleanupWarning.value = '上次已提交的草稿未能在服务端清理，已忽略该旧草稿。'
    setStatus('warning', draftCleanupWarning.value)
    return
  }
  const local: DraftCandidate | null =
    localRecord && !localRecord.consumed
      ? {
          source: 'local',
          content_markdown: localRecord.content_markdown,
          summary: localRecord.summary,
          updated_at: localRecord.saved_at,
          unsynced: localRecord.unsynced,
          base_version: localRecord.base_version,
          base_markdown: localRecord.base_markdown,
          superseded_server: localRecord.superseded_server,
        }
      : null
  const chosenResult = chooseHydratedDraft(server, local)
  const chosen = chosenResult.chosen
  let divergent = chosenResult.divergent
  if (
    localRecord?.divergent &&
    (!divergent ||
      divergent.content_markdown !== localRecord.divergent.content_markdown ||
      divergent.summary !== localRecord.divergent.summary)
  ) {
    divergent = {
      source: localRecord.divergent.source,
      content_markdown: localRecord.divergent.content_markdown,
      summary: localRecord.divergent.summary,
      updated_at: localRecord.divergent.saved_at,
      base_version: localRecord.divergent.base_version,
      base_markdown: localRecord.divergent.base_markdown,
    }
  }
  // The durable rescue slot is independent from the latest server snapshot:
  // keep an unsynced local rescue selectable even after newer server drafts arrive.
  if (
    rescueRecord &&
    rescueRecord.consumed !== true &&
    (!chosen ||
      rescueRecord.content_markdown !== chosen.content_markdown ||
      rescueRecord.summary !== chosen.summary)
  ) {
    const rescueCandidate: DraftCandidate = {
      source: 'local',
      content_markdown: rescueRecord.content_markdown,
      summary: rescueRecord.summary,
      updated_at: rescueRecord.saved_at,
      unsynced: true,
      base_version: rescueRecord.base_version,
      base_markdown: rescueRecord.base_markdown,
    }
    if (
      !divergent ||
      divergent.content_markdown !== rescueCandidate.content_markdown ||
      divergent.summary !== rescueCandidate.summary
    ) {
      divergent = rescueCandidate
    }
  }
  if (!chosen) {
    if (divergent) {
      divergentDraft.value = divergent
      rescueSavedTo.value = 'local'
      rescueMessage.value = '检测到未提交的本地草稿副本，可恢复后继续修订。'
    }
    return
  }
  if (
    requestId !== draftRequestSeq ||
    !isDraftSessionFenceCurrent(fence) ||
    entityId.value !== entity ||
    userTouched
  ) {
    return
  }
  const serverProvenance =
    chosen.source === 'server' ? readLocalDraftProvenance(entity, principal) : null
  const serverProvenanceMatches =
    serverProvenance !== null &&
    serverProvenance.content_markdown === chosen.content_markdown &&
    serverProvenance.summary === chosen.summary
  const provenanceVersion =
    chosen.source === 'local'
      ? chosen.base_version
      : local && local.content_markdown === chosen.content_markdown
        ? local.base_version
        : serverProvenanceMatches
          ? serverProvenance.base_version
          : undefined
  const provenanceBase =
    chosen.source === 'local'
      ? chosen.base_markdown
      : local && local.content_markdown === chosen.content_markdown
        ? local.base_markdown
        : serverProvenanceMatches
          ? serverProvenance.base_markdown
          : undefined
  if (chosen.content_markdown !== baseMarkdown.value || chosen.summary !== '') {
    content.value = chosen.content_markdown
    lastContent = content.value
    textRevision.value += 1
    if (chosen.summary) {
      summary.value = chosen.summary
      summaryRevision.value += 1
    }
    statusKind.value = chosen.source === 'server' ? 'info' : 'warning'
    statusMessage.value =
      chosen.source === 'server'
        ? '已恢复你的个人草稿，可继续修订。'
        : '已从本地恢复未提交的草稿，可继续修订。'
  }
  if (divergent) {
    divergentDraft.value = divergent
    const saved = saveLocalDraft(entity, chosen.content_markdown, chosen.summary, {
      principal,
      unsynced: chosen.source === 'local' ? chosen.unsynced === true : false,
      baseVersion: provenanceVersion,
      baseMarkdown: provenanceBase,
      savedAt:
        chosen.source === 'server' && chosen.updated_at ? chosen.updated_at : undefined,
      divergent: {
        content_markdown: divergent.content_markdown,
        summary: divergent.summary,
        saved_at: divergent.updated_at,
        source: divergent.source,
        base_version: divergent.base_version,
        base_markdown: divergent.base_markdown,
      },
    })
    rescueSavedTo.value = saved ? 'local' : 'none'
    rescueMessage.value = saved
      ? '检测到两份不同的草稿副本，已保留两份，请选择要恢复的副本。'
      : '检测到两份不同的草稿副本，请选择要恢复的副本。'
  }
  const effectiveBufferVersion =
    typeof provenanceVersion === 'number'
      ? provenanceVersion
      : chosen.content_markdown === baseMarkdown.value ||
          (chosen.source === 'server' && hydratedDraftId.value !== '')
        ? props.wiki.version
        : 0
  const effectiveBufferBase =
    provenanceBase ??
    (effectiveBufferVersion === props.wiki.version ? baseMarkdown.value : '')
  bufferBaseVersion.value = effectiveBufferVersion
  bufferBaseMarkdown.value = effectiveBufferBase
  const staleByVersion =
    effectiveBufferVersion !== 0 && effectiveBufferVersion !== props.wiki.version
  const unknownBase =
    effectiveBufferVersion === 0 && chosen.content_markdown !== baseMarkdown.value
  if (staleByVersion || unknownBase) {
    conflictActive.value = true
    conflictResolved.value = false
    conflictLatestLoaded.value = true
    conflictBaseVersion.value = effectiveBufferVersion
    conflictBaseMarkdown.value = effectiveBufferBase
    conflictStaleContent.value = chosen.content_markdown
    conflictLatestContent.value = baseMarkdown.value
    conflictLatestVersion.value = props.wiki.version
    staleConflict.value = true
  }
}

function restoreDivergentDraft(): void {
  const divergent = divergentDraft.value
  if (!divergent) {
    return
  }
  const fence = captureDraftSessionFence()
  clearLocalRescue(entityId.value, fence.principal)
  content.value = divergent.content_markdown
  lastContent = content.value
  textRevision.value += 1
  userTouched = true
  if (divergent.summary) {
    summary.value = divergent.summary
    summaryRevision.value += 1
  }
  divergentDraft.value = null
  const version = typeof divergent.base_version === 'number' ? divergent.base_version : 0
  const base = divergent.base_markdown ?? ''
  bufferBaseVersion.value = version
  bufferBaseMarkdown.value = base
  if (version === 0 || version !== props.wiki.version) {
    conflictActive.value = true
    conflictResolved.value = false
    conflictLatestLoaded.value = true
    conflictBaseVersion.value = version
    conflictBaseMarkdown.value = base
    conflictStaleContent.value = content.value
    conflictLatestContent.value = baseMarkdown.value
    conflictLatestVersion.value = props.wiki.version
    staleConflict.value = true
  }
  saveLocalDraft(entityId.value, content.value, summary.value.trim() || '词条修订', {
    principal: fence.principal,
    unsynced: true,
    baseVersion: version,
    baseMarkdown: base,
    divergent: null,
  })
  setStatus('info', '已恢复另一份草稿副本，可继续修订。')
}

function keepDivergentDraft(): void {
  divergentDraft.value = null
  const fence = captureDraftSessionFence()
  clearLocalRescue(entityId.value, fence.principal)
  saveLocalDraft(entityId.value, content.value, summary.value.trim() || '词条修订', {
    principal: fence.principal,
    unsynced: true,
    baseVersion: bufferBaseVersion.value,
    baseMarkdown: bufferBaseMarkdown.value,
    divergent: null,
  })
}

async function loadComments(): Promise<void> {
  const targetId = props.proposalId
  if (!targetId || typeof props.api.listComments !== 'function') {
    return
  }
  const seq = ++commentsRequestSeq
  const mutationAtRequest = commentsMutationSeq
  const fence = captureDraftSessionFence()
  const entity = entityId.value
  try {
    const resp = await props.api.listComments(targetId, {
      spacePath: ownerSpacePath.value,
      targetKind: 'WIKI_PROPOSAL',
    })
    if (
      seq !== commentsRequestSeq ||
      props.proposalId !== targetId ||
      entityId.value !== entity ||
      !isDraftSessionFenceCurrent(fence)
    ) {
      return
    }
    if (Array.isArray(resp?.comments)) {
      const mutatedDuringRequest = commentsMutationSeq !== mutationAtRequest
      // If a local create/reply/resolve happened while this list GET was in
      // flight, keep the newer local results over the stale snapshot.
      const merged = mutatedDuringRequest
        ? mergeComments(resp.comments, commentsState.value)
        : mergeComments([], resp.comments)
      commentsState.value = merged
      emit('update:comments', merged.map((c) => ({ ...c })))
      if (!mutatedDuringRequest) {
        const firstUnresolved = merged.find((c) => !c.parent_comment_id && !c.resolved)
        if (firstUnresolved) {
          activeAnchor.value = (firstUnresolved.anchor_ref ?? '').trim()
        }
      }
    }
  } catch {
    // Keep local comments/fallback when proposal comments are unavailable.
  }
}

function setStatus(kind: 'info' | 'success' | 'warning' | 'error', message: string): void {
  statusKind.value = kind
  statusMessage.value = message
}

function applyContent(next: string, record = true): void {
  const prev = content.value
  if (prev === next) {
    return
  }
  if (record) {
    undoStack.value.push(prev)
    if (undoStack.value.length > 100) {
      undoStack.value.shift()
    }
    redoStack.value = []
  }
  content.value = next
  lastContent = next
  userTouched = true
  textRevision.value += 1
  if (conflictActive.value && !conflictResolved.value) {
    conflictStaleContent.value = next
  }
  if (syntaxErrors.value.length > 0) {
    syntaxErrors.value = []
  }
}

function undo(): void {
  if (partialLocked.value) {
    return
  }
  if (cmEditorRef.value && cmCanUndo.value) {
    if (cmEditorRef.value.undoLocal()) {
      atTrigger.value = null
      closePopover(false)
      return
    }
  }
  if (undoStack.value.length === 0) {
    return
  }
  const prev = undoStack.value.pop() as string
  redoStack.value.push(content.value)
  content.value = prev
  lastContent = prev
  userTouched = true
  textRevision.value += 1
  atTrigger.value = null
  closePopover(false)
}

function redo(): void {
  if (partialLocked.value) {
    return
  }
  if (cmEditorRef.value && cmCanRedo.value) {
    if (cmEditorRef.value.redoLocal()) {
      atTrigger.value = null
      closePopover(false)
      return
    }
  }
  if (redoStack.value.length === 0) {
    return
  }
  const next = redoStack.value.pop() as string
  undoStack.value.push(content.value)
  content.value = next
  lastContent = next
  userTouched = true
  textRevision.value += 1
  atTrigger.value = null
  closePopover(false)
}

function cursorOf(element: HTMLTextAreaElement): number {
  const start = element.selectionStart
  if (typeof start === 'number') {
    return start
  }
  return element.value.length
}

function captureSelection(element: HTMLTextAreaElement): void {
  const start = element.selectionStart
  const end = element.selectionEnd
  if (typeof start === 'number' && typeof end === 'number') {
    lastSelection.value = { start, end }
  }
}

function clampAnchor(
  point: { top: number; left: number },
  width = 360,
  height = 320,
): { top: number; left: number } {
  const margin = 8
  const viewportWidth =
    typeof window !== 'undefined' && window.innerWidth ? window.innerWidth : 1024
  const viewportHeight =
    typeof window !== 'undefined' && window.innerHeight ? window.innerHeight : 768
  const maxLeft = Math.max(
    margin,
    viewportWidth - margin - Math.min(width, Math.max(0, viewportWidth - margin * 2)),
  )
  const maxTop = Math.max(
    margin,
    viewportHeight - margin - Math.min(height, Math.max(0, viewportHeight - margin * 2)),
  )
  return {
    top: Math.max(margin, Math.min(point.top, maxTop)),
    left: Math.max(margin, Math.min(point.left, maxLeft)),
  }
}

function caretAnchor(
  element: HTMLTextAreaElement | null,
  pos: number,
  width = 360,
  height = 320,
): { top: number; left: number } {
  if (!element) {
    return clampAnchor({ top: 8, left: 8 }, width, height)
  }
  const value = element.value ?? ''
  const clamped = Math.max(0, Math.min(pos, value.length))
  const before = value.slice(0, clamped)
  const lines = before.split('\n')
  const lineIndex = lines.length - 1
  const col = lines[lines.length - 1].length
  const rect =
    typeof element.getBoundingClientRect === 'function'
      ? element.getBoundingClientRect()
      : { top: 0, left: 0, width: 0, height: 0 }
  let style: CSSStyleDeclaration | null = null
  if (typeof window !== 'undefined' && typeof window.getComputedStyle === 'function') {
    style = window.getComputedStyle(element)
  }
  const fontSize = parseFloat(style?.fontSize || '13') || 13
  const lineHeight = parseFloat(style?.lineHeight || '') || fontSize * 1.65
  const paddingTop = parseFloat(style?.paddingTop || '12') || 12
  const paddingLeft = parseFloat(style?.paddingLeft || '12') || 12
  const paddingRight = parseFloat(style?.paddingRight || '12') || 12
  const paddingBottom = parseFloat(style?.paddingBottom || '12') || 12
  const borderLeft = parseFloat(style?.borderLeftWidth || '1') || 1
  const borderTop = parseFloat(style?.borderTopWidth || '1') || 1
  const widthPx = element.clientWidth || rect.width || 320
  let markerTop = paddingTop + lineIndex * lineHeight
  let markerLeft = paddingLeft + col * fontSize * 0.6
  if (typeof document !== 'undefined') {
    const mirror = document.createElement('div')
    mirror.setAttribute('aria-hidden', 'true')
    mirror.style.position = 'absolute'
    mirror.style.visibility = 'hidden'
    mirror.style.pointerEvents = 'none'
    mirror.style.top = '0'
    mirror.style.left = '-99999px'
    mirror.style.whiteSpace = 'pre-wrap'
    mirror.style.wordWrap = 'break-word'
    mirror.style.overflow = 'hidden'
    mirror.style.boxSizing = 'border-box'
    mirror.style.width = `${Math.max(0, widthPx)}px`
    mirror.style.font = style?.font || `${fontSize}px sans-serif`
    mirror.style.fontSize = style?.fontSize || `${fontSize}px`
    mirror.style.fontFamily = style?.fontFamily || 'sans-serif'
    mirror.style.fontWeight = style?.fontWeight || '400'
    mirror.style.lineHeight = style?.lineHeight || `${lineHeight}px`
    mirror.style.letterSpacing = style?.letterSpacing || 'normal'
    mirror.style.padding =
      style?.padding || `${paddingTop}px ${paddingRight}px ${paddingBottom}px ${paddingLeft}px`
    mirror.style.border = style?.border || `${borderTop}px solid transparent`
    mirror.style.tabSize = style?.tabSize || '4'
    mirror.textContent = before
    const marker = document.createElement('span')
    marker.textContent = '\u200b'
    mirror.appendChild(marker)
    document.body.appendChild(mirror)
    const mirrorRect = mirror.getBoundingClientRect?.()
    const measuredTop = marker.offsetTop
    const measuredLeft = marker.offsetLeft
    if ((measuredTop && measuredTop > 0) || (measuredLeft && measuredLeft > 0)) {
      markerTop = measuredTop || markerTop
      markerLeft = measuredLeft || markerLeft
    } else if (mirrorRect && mirrorRect.width > 0 && marker.getBoundingClientRect) {
      const markerRect = marker.getBoundingClientRect()
      markerTop = markerRect.top - mirrorRect.top + (mirror.scrollTop || 0)
      markerLeft = markerRect.left - mirrorRect.left + (mirror.scrollLeft || 0)
    }
    document.body.removeChild(mirror)
  }
  const scrollTop = element.scrollTop || 0
  const scrollLeft = element.scrollLeft || 0
  const zeroRect = !rect.top && !rect.left && !rect.width && !rect.height
  if (zeroRect) {
    return clampAnchor(
      {
        top: paddingTop + lineIndex * lineHeight - scrollTop + lineHeight + 4,
        left: paddingLeft + col * fontSize * 0.6 - scrollLeft,
      },
      width,
      height,
    )
  }
  return clampAnchor(
    {
      top: rect.top + borderTop + markerTop - scrollTop + lineHeight + 4,
      left: rect.left + borderLeft + markerLeft - scrollLeft,
    },
    width,
    height,
  )
}

function captureEditSnapshot(): EditSnapshot {
  return {
    content: content.value,
    summary: summary.value,
    textRevision: textRevision.value,
    summaryRevision: summaryRevision.value,
  }
}

function hasNewerEdits(snapshot: EditSnapshot): boolean {
  return (
    textRevision.value !== snapshot.textRevision ||
    summaryRevision.value !== snapshot.summaryRevision ||
    content.value !== snapshot.content ||
    summary.value !== snapshot.summary
  )
}

function onSummaryInput(event: Event): void {
  const target = event.target as HTMLInputElement | null
  const next = target?.value ?? ''
  if (summary.value !== next) {
    summary.value = next
    summaryRevision.value += 1
  }
}

function relationSignature(input: {
  predicate: string
  direction: '->' | '<-' | string
  targetId: string
  negative?: boolean
  observationId?: string
}): string {
  return [
    input.predicate.trim(),
    input.direction,
    input.targetId.trim(),
    input.negative ? '1' : '0',
    (input.observationId ?? '').trim(),
  ].join('|')
}

function focusPopoverSearch(): void {
  void nextTick(() => {
    if (typeof document === 'undefined') {
      return
    }
    const input = paneRef.value?.querySelector(
      '[data-testid="object-search-input"]',
    ) as HTMLInputElement | null
    if (input && typeof input.focus === 'function') {
      input.focus()
      input.select?.()
    }
  })
}

function captureReturnFocus(): void {
  if (typeof document === 'undefined') {
    popoverReturnFocus = null
    return
  }
  const active = document.activeElement as HTMLElement | null
  popoverReturnFocus =
    active && active !== document.body ? active : editorRef.value
}

function updateHintAnchor(): void {
  if (!atTrigger.value || popoverOpen.value) {
    hintAnchor.value = null
    return
  }
  const element = editorRef.value
  if (!element) {
    hintAnchor.value = null
    return
  }
  hintAnchor.value = caretAnchor(element, atTrigger.value.end, 240, 32)
}

function handleEditorScroll(event?: Event): void {
  const element = (event?.target as HTMLTextAreaElement | null) ?? editorRef.value
  if (element) {
    editorScrollTop.value = element.scrollTop || 0
  }
  if (atTrigger.value && !popoverOpen.value) {
    updateHintAnchor()
  }
  if (popoverOpen.value && editorRef.value && triggerRange.value) {
    popoverAnchor.value = caretAnchor(editorRef.value, triggerRange.value.end)
  }
}

function handleCursorActivity(event: Event): void {
  const isTextarea =
    typeof HTMLTextAreaElement !== 'undefined' && event.target instanceof HTMLTextAreaElement
  lastFocusTarget = isTextarea ? 'textarea' : 'cm'
  if (isTextarea) {
    const element = event.target as HTMLTextAreaElement
    captureSelection(element)
    if (partialLocked.value) {
      atTrigger.value = null
      hintAnchor.value = null
      return
    }
    atTrigger.value = detectAtTrigger(content.value, cursorOf(element))
    updateHintAnchor()
    scheduleAwarenessUpdate()
    return
  }
  const sel = cmEditorRef.value?.getSelection()
  if (sel) {
    lastSelection.value = sel
  }
  if (partialLocked.value) {
    atTrigger.value = null
    hintAnchor.value = null
    return
  }
  const text = cmEditorRef.value?.getContent() ?? content.value
  atTrigger.value = detectAtTrigger(text, sel?.end ?? text.length)
  updateHintAnchor()
  scheduleAwarenessUpdate()
}

function handleInput(event: Event): void {
  const element = event.target as HTMLTextAreaElement
  const next = element.value
  const prev = lastContent
  content.value = next
  if (prev !== next) {
    undoStack.value.push(prev)
    if (undoStack.value.length > 100) {
      undoStack.value.shift()
    }
    redoStack.value = []
    lastContent = next
    userTouched = true
    textRevision.value += 1
  }
  if (conflictActive.value && !conflictResolved.value) {
    conflictStaleContent.value = next
  }
  if (syntaxErrors.value.length > 0) {
    syntaxErrors.value = []
    syntaxFocusLine.value = null
  }
  if (popoverOpen.value && !atTrigger.value) {
    closePopover(false)
  }
  captureSelection(element)
  atTrigger.value = partialLocked.value
    ? null
    : detectAtTrigger(next, cursorOf(element))
  updateHintAnchor()
}

function openObjectPopover(): void {
  if (partialLocked.value) {
    return
  }
  captureReturnFocus()
  popoverInitialMode.value = 'mention'
  relationEditRange.value = null
  relationEditTargetId.value = ''
  relationEditTargetName.value = ''
  relationEditPredicate.value = ''
  relationEditDirection.value = undefined
  relationEditPhrase.value = ''
  relationEditNegative.value = false
  relationEditObservationId.value = ''
  relationEditClaimId.value = ''
  relationEditLinkId.value = ''
  relationEditOriginalSignature.value = ''
  triggerRange.value = null
  atTrigger.value = null
  hintAnchor.value = null
  popoverKeyword.value = ''
  popoverOriginalSelection = null
  const element = editorRef.value
  if (element) {
    const start = cursorOf(element)
    const end =
      typeof element.selectionEnd === 'number' ? element.selectionEnd : start
    captureSelection(element)
    popoverOriginalSelection = { start, end }
    popoverAnchor.value = caretAnchor(element, start)
  } else if (typeof document !== 'undefined') {
    const active = document.activeElement as HTMLElement | null
    const rect = active?.getBoundingClientRect?.()
    popoverAnchor.value = rect
      ? clampAnchor({ top: rect.bottom + 4, left: rect.left }, 360, 320)
      : clampAnchor({ top: 8, left: 8 }, 360, 320)
  } else {
    popoverAnchor.value = clampAnchor({ top: 8, left: 8 }, 360, 320)
  }
  popoverOpen.value = true
  focusPopoverSearch()
}

function handleEditorKeydown(event: KeyboardEvent): void {
  const mod = event.ctrlKey || event.metaKey
  if (mod && event.key.toLowerCase() === 'z' && !event.shiftKey) {
    event.preventDefault()
    undo()
    return
  }
  if (mod && (event.key.toLowerCase() === 'y' || (event.shiftKey && event.key.toLowerCase() === 'z'))) {
    event.preventDefault()
    redo()
    return
  }
  if (event.key === 'Tab' && !event.shiftKey && !mod && !event.altKey) {
    const isTextarea =
      typeof HTMLTextAreaElement !== 'undefined' && event.target instanceof HTMLTextAreaElement
    lastFocusTarget = isTextarea ? 'textarea' : 'cm'
    const text = isTextarea
      ? (event.target as HTMLTextAreaElement).value
      : (cmEditorRef.value?.getContent() ?? content.value)
    const cursor = isTextarea
      ? cursorOf(event.target as HTMLTextAreaElement)
      : (cmEditorRef.value?.getSelection().end ?? text.length)
    const trigger = partialLocked.value ? null : detectAtTrigger(text, cursor)
    if (trigger) {
      event.preventDefault()
      captureReturnFocus()
      popoverOriginalSelection = { start: trigger.end, end: trigger.end }
      atTrigger.value = trigger
      triggerRange.value = { start: trigger.start, end: trigger.end }
      popoverKeyword.value = trigger.keyword
      popoverInitialMode.value = 'mention'
      relationEditRange.value = null
      relationEditTargetId.value = ''
      relationEditTargetName.value = ''
      relationEditPredicate.value = ''
      relationEditDirection.value = undefined
      relationEditPhrase.value = ''
      relationEditNegative.value = false
      relationEditObservationId.value = ''
      relationEditClaimId.value = ''
      relationEditLinkId.value = ''
      relationEditOriginalSignature.value = ''
      lastSelection.value = { start: trigger.end, end: trigger.end }
      const cmAnchor = !isTextarea ? cmEditorRef.value?.getCaretCoords(trigger.end) : null
      popoverAnchor.value = cmAnchor
        ? clampAnchor(cmAnchor)
        : caretAnchor(isTextarea ? (event.target as HTMLTextAreaElement) : editorRef.value, trigger.end)
      hintAnchor.value = null
      popoverOpen.value = true
      focusPopoverSearch()
    }
    return
  }
  if (event.key === 'Escape' && popoverOpen.value) {
    event.preventDefault()
    closePopover(true)
  }
}

function closePopover(restoreFocus = true): void {
  const wasOpen = popoverOpen.value
  popoverOpen.value = false
  popoverKeyword.value = ''
  triggerRange.value = null
  relationEditRange.value = null
  relationEditTargetId.value = ''
  relationEditTargetName.value = ''
  relationEditPredicate.value = ''
  relationEditDirection.value = undefined
  relationEditPhrase.value = ''
  relationEditNegative.value = false
  relationEditObservationId.value = ''
  relationEditClaimId.value = ''
  relationEditLinkId.value = ''
  relationEditOriginalSignature.value = ''
  atTrigger.value = null
  hintAnchor.value = null
  popoverAnchor.value = null
  popoverInitialMode.value = 'mention'
  const target = popoverReturnFocus
  const original = popoverOriginalSelection
  popoverReturnFocus = null
  popoverOriginalSelection = null
  if (!restoreFocus || !wasOpen) {
    return
  }
  void nextTick(() => {
    const editor = editorRef.value
    if (editor && original) {
      const max = editor.value.length
      editor.setSelectionRange(
        Math.max(0, Math.min(original.start, max)),
        Math.max(0, Math.min(original.end, max)),
      )
    }
    if (
      target &&
      target.isConnected &&
      typeof document !== 'undefined' &&
      target !== document.body
    ) {
      target.focus()
      return
    }
    editor?.focus()
  })
}

function handleInsert(
  markdown: string,
  meta?: {
    entityId?: string
    title?: string
    relation?: {
      predicate: string
      direction: '->' | '<-'
      targetId: string
      observationId?: string
      phrase?: string
      negative?: boolean
    }
  },
): void {
  if (partialLocked.value) {
    closePopover(false)
    return
  }
  if (meta?.entityId) {
    extraEntities.value = {
      ...extraEntities.value,
      [meta.entityId]: {
        name: meta.title || meta.entityId,
        visibility: 'INTERNAL',
        space_path: '',
      },
    }
  }
  let insertedMarkdown = markdown
  if (relationEditRange.value && meta?.relation) {
    const signature = relationSignature(meta.relation)
    if (signature === relationEditOriginalSignature.value) {
      const preserved = formatRelation({
        predicate: meta.relation.predicate,
        targetId: meta.relation.targetId,
        direction: meta.relation.direction,
        observationId:
          meta.relation.observationId ?? (relationEditObservationId.value || undefined),
        phrase: meta.relation.phrase,
        negative: meta.relation.negative,
        claimId: relationEditClaimId.value || undefined,
        linkId: relationEditLinkId.value || undefined,
      })
      const closeIdx = markdown.indexOf(']]')
      const suffix = closeIdx >= 0 ? markdown.slice(closeIdx + 2) : ''
      insertedMarkdown = preserved + suffix
    } else {
      insertedMarkdown = markdown
    }
  }
  const range = triggerRange.value ?? relationEditRange.value
  let next: string
  let cursor: number
  if (range) {
    next = replaceRange(content.value, range.start, range.end, insertedMarkdown)
    cursor = range.start + insertedMarkdown.length
  } else if (editorRef.value) {
    const element = editorRef.value
    const start = typeof element.selectionStart === 'number' ? element.selectionStart : content.value.length
    const end = typeof element.selectionEnd === 'number' ? element.selectionEnd : start
    next = replaceRange(content.value, start, end, insertedMarkdown)
    cursor = start + insertedMarkdown.length
  } else if (lastSelection.value) {
    next = replaceRange(content.value, lastSelection.value.start, lastSelection.value.end, insertedMarkdown)
    cursor = lastSelection.value.start + insertedMarkdown.length
  } else {
    next = replaceRange(content.value, content.value.length, content.value.length, insertedMarkdown)
    cursor = content.value.length + insertedMarkdown.length
  }
  closePopover(false)
  navFocus.value = null
  applyContent(next)
  if (view.value !== 'context') {
    view.value = 'context'
    sourceMode.value = true
  }
  void nextTick(() => {
    cmEditorRef.value?.setSelection(cursor, cursor)
    const element = editorRef.value
    if (element) {
      element.setSelectionRange(cursor, cursor)
    }
    if (lastFocusTarget === 'cm' && cmEditorRef.value) {
      cmEditorRef.value.focus()
    } else {
      element?.focus()
    }
  })
}

async function jumpToTarget(target: NavTarget): Promise<void> {
  navFocus.value = { ...target }
  if (target.source === 'editor') {
    draftOverlayOverride.value = true
    view.value = 'context'
    sourceMode.value = true
    await nextTick()
    measureEditorLines()
    const element = editorRef.value
    if (!element) {
      return
    }
    const lines = content.value.split('\n')
    const lineIndex = Math.max(0, target.line - 1)
    const lineText = lines[lineIndex] ?? target.text
    const offset = offsetForLineCol(content.value, target.line, 1)
    const end = Math.min(content.value.length, offset + lineText.length)
    cmEditorRef.value?.setSelection(offset, end)
    element.setSelectionRange(offset, end)
    if (lastFocusTarget === 'cm' && cmEditorRef.value) {
      cmEditorRef.value.focus()
    } else {
      element.focus()
    }
    element.scrollTop = Math.max(0, lineIndex * 21 - 40)
    editorScrollTop.value = element.scrollTop
    return
  }
  draftOverlayOverride.value = false
  view.value = 'context'
  await nextTick()
  measureEditorLines()
  if (typeof document === 'undefined') {
    return
  }
  const lineEl = document.querySelector(
    `[data-testid="${target.source}-source-line-${target.line}"]`,
  ) as HTMLElement | null
  if (lineEl && typeof lineEl.scrollIntoView === 'function') {
    lineEl.scrollIntoView({ block: 'center' })
  }
}

function toggleSourceMode(): void {
  sourceMode.value = !sourceMode.value
  if (sourceMode.value) {
    draftOverlayOverride.value = true
  }
}

function returnToEditableDraft(): void {
  draftOverlayOverride.value = true
  view.value = 'context'
  sourceMode.value = true
  navFocus.value = null
  void nextTick(() => {
    measureEditorLines()
    editorRef.value?.focus()
  })
}

async function highlightSyntaxError(error: WikiValidationError): Promise<void> {
  view.value = 'context'
  sourceMode.value = true
  await nextTick()
  const element = editorRef.value
  const offset = offsetForLineCol(content.value, error.line, error.col)
  const length = codePointLengthAt(content.value, offset)
  const lineText = content.value.split('\n')[Math.max(0, error.line - 1)] ?? ''
  syntaxFocusLine.value = {
    line: error.line,
    col: error.col,
    text: lineText,
    offset,
    length,
  }
  if (!element) {
    return
  }
  element.focus()
  element.setSelectionRange(offset, offset + length)
  element.scrollTop = Math.max(0, (error.line - 1) * 21 - 40)
}

async function deleteDraftIfAvailable(
  entity: string,
  principal: string,
  fence: DraftSessionFence,
  consumed: EditSnapshot,
  provenanceVersion: number,
  provenanceBase: string,
  expectedToken: number,
): Promise<'deleted' | 'skipped' | 'failed'> {
  if (typeof props.api.deleteDraft !== 'function') {
    return 'deleted'
  }
  if (
    !isDraftSessionFenceCurrent(fence) ||
    currentDraftPrincipal() !== principal ||
    entityId.value !== entity
  ) {
    return 'skipped'
  }
  return runSharedDraftOp(principal, entity, async (): Promise<'deleted' | 'skipped' | 'failed'> => {
    if (
      !isDraftSessionFenceCurrent(fence) ||
      currentDraftPrincipal() !== principal ||
      entityId.value !== entity
    ) {
      return 'skipped'
    }
    // A newer checkpoint save started or completed while cleanup was queued:
    // never delete a draft whose PUT has started or a newer checkpoint.
    if (draftToken(principal, entity) !== expectedToken) {
      draftCleanupWarning.value =
        '修订已提交，但提交期间保存了更新的草稿，已保留该草稿，未执行服务端草稿清理。'
      return 'skipped'
    }
    try {
      await props.api.deleteDraft(entity)
      // Recheck after the awaited DELETE: a new checkpoint Save (possibly from a
      // remounted pane) may have started while the cleanup request was in flight.
      if (draftToken(principal, entity) !== expectedToken) {
        draftCleanupWarning.value =
          '修订已提交，但清理期间保存了更新的草稿，已保留该草稿。'
        return 'skipped'
      }
      if (isDraftSessionFenceCurrent(fence) && entityId.value === entity) {
        lastServerDraft = null
        return 'deleted'
      }
      return 'skipped'
    } catch {
      const consumedContent = lastServerDraft?.content ?? consumed.content
      const consumedSummary = (lastServerDraft?.summary ?? consumed.summary).trim() || '词条修订'
      const recorded = saveLocalDraft(entity, consumedContent, consumedSummary, {
        principal,
        unsynced: false,
        baseVersion: provenanceVersion,
        baseMarkdown: provenanceBase,
        consumed: true,
      })
      draftCleanupWarning.value = recorded
        ? '修订已提交，但服务端草稿清理失败；已记录消费标记，旧草稿不会被再次恢复。'
        : '修订已提交，但服务端草稿清理失败且本地存储不可用；重新打开时请留意忽略旧草稿。'
      return 'failed'
    }
  })
}

async function saveDraft(): Promise<void> {
  if (partialLocked.value || savingDraft.value) {
    return
  }
  savingDraft.value = true
  rescueMessage.value = ''
  rescueSavedTo.value = 'none'
  const fence = captureDraftSessionFence()
  const principal = fence.principal
  const entity = entityId.value
  const snapshot = captureEditSnapshot()
  const draftSummary = snapshot.summary.trim() || '词条修订'
  const provenanceVersion = bufferBaseVersion.value
  const provenanceBase = bufferBaseMarkdown.value
  if (!isDraftSessionFenceCurrent(fence) || entityId.value !== entity) {
    savingDraft.value = false
    return
  }
  if (effectiveDraftId.value !== '' && cmEditorRef.value) {
    try {
      await cmEditorRef.value.flushLocalDeltas()
      if (!isDraftSessionFenceCurrent(fence) || entityId.value !== entity) {
        return
      }
      setStatus('success', '草稿已同步到服务端。')
      emit('saved-draft', { content_markdown: content.value, summary: draftSummary })
    } finally {
      savingDraft.value = false
    }
    return
  }
  bumpDraftToken(principal, entity)
  try {
    if (typeof props.api.putDraft !== 'function') {
      throw new Error('draft endpoint unavailable')
    }
    await runSharedDraftOp(principal, entity, async () => {
      if (!isDraftSessionFenceCurrent(fence) || entityId.value !== entity) {
        return
      }
      await props.api.putDraft(entity, snapshot.content, draftSummary)
      if (isDraftSessionFenceCurrent(fence) && entityId.value === entity) {
        bumpDraftToken(principal, entity)
      }
    })
    if (!isDraftSessionFenceCurrent(fence) || entityId.value !== entity) {
      return
    }
    lastServerDraft = { content: snapshot.content, summary: draftSummary }
    if (hasNewerEdits(snapshot)) {
      const latest = captureEditSnapshot()
      const latestSummary = latest.summary.trim() || draftSummary
      const savedLocal = saveLocalDraft(entity, latest.content, latestSummary, {
        principal,
        unsynced: true,
        baseVersion: provenanceVersion,
        baseMarkdown: provenanceBase,
      })
      if (savedLocal) {
        rescueMessage.value = '保存期间有更新的修改，最新内容已保留在本地草稿中（尚未同步到服务器）。'
        rescueSavedTo.value = 'local'
        setStatus('warning', rescueMessage.value)
      } else {
        rescueMessage.value = '保存期间有更新的修改，但本地存储不可用；最新内容仍保留在编辑框中。'
        rescueSavedTo.value = 'none'
        setStatus('warning', rescueMessage.value)
      }
      emit('saved-draft', { content_markdown: latest.content, summary: latestSummary })
      return
    }
    // The synced server draft itself is not cached locally; keep only a
    // provenance sidecar so reopening against a newer wiki version can still
    // three-way merge instead of guessing the draft's base.
    clearLocalDraft(entity, principal)
    saveLocalDraftProvenance(
      entity,
      {
        content_markdown: snapshot.content,
        summary: draftSummary,
        base_version: provenanceVersion > 0 ? provenanceVersion : undefined,
        base_markdown: provenanceBase || undefined,
        saved_at: new Date().toISOString(),
      },
      principal,
    )
    setStatus('success', '草稿已保存到服务端。')
    emit('saved-draft', { content_markdown: snapshot.content, summary: draftSummary })
  } catch (error) {
    if (!isDraftSessionFenceCurrent(fence) || entityId.value !== entity) {
      return
    }
    const latest = captureEditSnapshot()
    const latestSummary = latest.summary.trim() || draftSummary
    const savedLocal = saveLocalDraft(entity, latest.content, latestSummary, {
      principal,
      unsynced: true,
      baseVersion: provenanceVersion,
      baseMarkdown: provenanceBase,
    })
    if (savedLocal) {
      rescueMessage.value = '保存草稿失败，草稿仅保存在此浏览器本地（尚未同步到服务器）。'
      rescueSavedTo.value = 'local'
      setStatus('warning', rescueMessage.value)
    } else {
      rescueMessage.value =
        '保存草稿失败（服务端与本地存储均不可用），修改仍保留在编辑框中，请先复制备份。'
      rescueSavedTo.value = 'none'
      setStatus(
        'error',
        error instanceof Error && error.message
          ? `${rescueMessage.value} ${error.message}`
          : rescueMessage.value,
      )
    }
  } finally {
    savingDraft.value = false
  }
}

async function rescueDraft(
  prefix: string,
  kind: 'warning' | 'error' | 'info',
  baseVersion?: number,
  baseMarkdownOverride?: string,
): Promise<void> {
  const fence = captureDraftSessionFence()
  const principal = fence.principal
  const entity = entityId.value
  const snapshot = captureEditSnapshot()
  const draftSummary = snapshot.summary.trim() || '词条修订'
  const provenanceVersion = baseVersion ?? bufferBaseVersion.value
  const provenanceBase = baseMarkdownOverride ?? bufferBaseMarkdown.value
  let serverSaved = false
  if (isDraftSessionFenceCurrent(fence) && entityId.value === entity) {
    bumpDraftToken(principal, entity)
  }
  if (typeof props.api.putDraft === 'function') {
    try {
      await runSharedDraftOp(principal, entity, async () => {
        if (!isDraftSessionFenceCurrent(fence) || entityId.value !== entity) {
          return
        }
        await props.api.putDraft(entity, snapshot.content, draftSummary)
        if (isDraftSessionFenceCurrent(fence) && entityId.value === entity) {
          bumpDraftToken(principal, entity)
        }
      })
      if (isDraftSessionFenceCurrent(fence) && entityId.value === entity) {
        serverSaved = true
        lastServerDraft = { content: snapshot.content, summary: draftSummary }
      }
    } catch {
      serverSaved = false
    }
  }
  if (!isDraftSessionFenceCurrent(fence) || entityId.value !== entity) {
    return
  }
  const latest = captureEditSnapshot()
  const newer = hasNewerEdits(snapshot)
  const latestSummary = latest.summary.trim() || draftSummary
  const saveLocal = (nextContent: string, nextSummary: string, unsynced: boolean): boolean =>
    saveLocalDraft(entity, nextContent, nextSummary, {
      principal,
      unsynced,
      baseVersion: provenanceVersion,
      baseMarkdown: provenanceBase,
    })
  if (serverSaved && !newer) {
    const savedLocal = saveLocal(snapshot.content, draftSummary, false)
    rescueSavedTo.value = 'server'
    rescueMessage.value = savedLocal
      ? `${prefix} 未提交的修订已安全保存到个人草稿。`
      : `${prefix} 未提交的修订已保存到个人草稿，但本地基线标记未能保存，重新打开时可能要求确认基线。`
    emit('saved-draft', { content_markdown: snapshot.content, summary: draftSummary })
  } else if (serverSaved && newer) {
    const savedLocal = saveLocalDraft(entity, latest.content, latestSummary, {
      principal,
      unsynced: true,
      baseVersion: provenanceVersion,
      baseMarkdown: provenanceBase,
      supersededServer: {
        content_markdown: snapshot.content,
        summary: draftSummary,
      },
    })
    if (savedLocal) {
      rescueSavedTo.value = 'local'
      rescueMessage.value = `${prefix} 早期快照已保存到个人草稿，保存期间的新修改已保留在本地草稿中（尚未同步到服务器）。`
    } else {
      rescueSavedTo.value = 'none'
      rescueMessage.value = `${prefix} 早期快照已保存到个人草稿，但本地存储不可用，保存期间的新修改仍保留在编辑框中，请先复制备份。`
    }
    emit('saved-draft', { content_markdown: latest.content, summary: latestSummary })
  } else {
    const savedLocal = saveLocal(latest.content, latestSummary, true)
    if (savedLocal) {
      rescueSavedTo.value = 'local'
      rescueMessage.value = `${prefix} 未提交的修订已保存在此浏览器本地，可稍后复制或恢复。`
    } else {
      rescueSavedTo.value = 'none'
      rescueMessage.value = `${prefix} 未能保存草稿（服务端与本地存储均不可用），修订仍保留在当前编辑框中，请先复制备份。`
    }
  }
  setStatus(kind, rescueMessage.value)
}

function handleSubmitClick(): void {
  if (
    partialLocked.value ||
    submitting.value ||
    props.historical ||
    permissionState.value === 'unknown' ||
    conflictBlocking.value
  ) {
    return
  }
  if (hasRemovedAnchors.value) {
    retractChecked.value = false
    retractReason.value = ''
    retractError.value = ''
    retractDialogOpen.value = true
    return
  }
  void submitWiki([])
}

function cancelRetractDialog(): void {
  retractDialogOpen.value = false
  retractError.value = ''
}

function confirmRetractDialog(): void {
  if (retractChecked.value && retractReason.value.trim() === '') {
    retractError.value = '勾选撤回时必须填写撤回原因。'
    return
  }
  const specs: RetractLinkSpec[] = []
  if (retractChecked.value) {
    const reason = retractReason.value.trim()
    for (const id of removedAnchors.value.claims) {
      specs.push({ kind: 'claim', claim_id: id, reason })
    }
    for (const id of removedAnchors.value.links) {
      specs.push({ kind: 'peer_link', link_id: id, reason })
    }
  }
  retractDialogOpen.value = false
  retractError.value = ''
  void submitWiki(specs)
}

function normalizeRetractSpecs(specs: RetractLinkSpec[]): RetractLinkSpec[] {
  return specs.filter((spec) => spec.kind === 'claim' || spec.kind === 'peer_link')
}

async function useLatestConflict(): Promise<void> {
  if (!conflictLatestLoaded.value) {
    return
  }
  const staleContent = content.value
  const staleSummary = summary.value
  const fence = captureDraftSessionFence()
  const principal = fence.principal
  const entity = entityId.value
  baseMarkdown.value = conflictLatestContent.value
  bufferBaseVersion.value = conflictLatestVersion.value
  bufferBaseMarkdown.value = conflictLatestContent.value
  content.value = conflictLatestContent.value
  lastContent = content.value
  textRevision.value += 1
  undoStack.value = []
  redoStack.value = []
  userTouched = false
  draftHydrated = true
  conflictActive.value = false
  conflictResolved.value = true
  staleConflict.value = false
  conflictLatestLoaded.value = false
  const consumed: EditSnapshot = {
    content: staleContent,
    summary: staleSummary,
    textRevision: 0,
    summaryRevision: 0,
  }
  const deleted = await deleteDraftIfAvailable(
    entity,
    principal,
    fence,
    consumed,
    conflictLatestVersion.value,
    conflictLatestContent.value,
    draftToken(principal, entity),
  )
  if (deleted === 'deleted') {
    clearLocalDraft(entity, principal)
    draftCleanupWarning.value = ''
    setStatus('info', '已采用最新版本，未提交的旧草稿已清理。')
  } else if (deleted === 'skipped') {
    setStatus('warning', draftCleanupWarning.value || '已采用最新版本，但存在更新的草稿，已保留。')
  } else {
    setStatus('warning', draftCleanupWarning.value || '已采用最新版本，旧草稿清理未完成。')
  }
}

function mergeConflictContinue(): void {
  if (!conflictLatestLoaded.value) {
    return
  }
  const latest = conflictLatestContent.value
  const stale = content.value
  const base = conflictBaseMarkdown.value
  const merged = base !== '' ? threeWayMergeLines(base, latest, stale) : latest
  baseMarkdown.value = latest
  bufferBaseVersion.value = conflictLatestVersion.value
  bufferBaseMarkdown.value = latest
  content.value = merged
  lastContent = content.value
  textRevision.value += 1
  undoStack.value = []
  redoStack.value = []
  userTouched = true
  draftHydrated = true
  conflictActive.value = false
  conflictResolved.value = true
  staleConflict.value = false
  conflictLatestLoaded.value = false
  const fence = captureDraftSessionFence()
  saveLocalDraft(entityId.value, content.value, summary.value.trim() || '词条修订', {
    principal: fence.principal,
    unsynced: true,
    baseVersion: conflictLatestVersion.value,
    baseMarkdown: latest,
  })
  setStatus('info', '已合并最新版本与你的修改，请检查后提交。')
}

function replaceWithStaleConflict(): void {
  if (!conflictLatestLoaded.value) {
    return
  }
  const latest = conflictLatestContent.value
  baseMarkdown.value = latest
  bufferBaseVersion.value = conflictLatestVersion.value
  bufferBaseMarkdown.value = latest
  lastContent = content.value
  textRevision.value += 1
  userTouched = true
  draftHydrated = true
  conflictActive.value = false
  conflictResolved.value = true
  staleConflict.value = false
  conflictLatestLoaded.value = false
  const fence = captureDraftSessionFence()
  saveLocalDraft(entityId.value, content.value, summary.value.trim() || '词条修订', {
    principal: fence.principal,
    unsynced: true,
    baseVersion: conflictLatestVersion.value,
    baseMarkdown: latest,
  })
  setStatus('warning', '已选择用你的草稿覆盖最新版本；提交时将基于最新版本显式覆盖。')
}

async function submitWiki(retractLinks: RetractLinkSpec[]): Promise<void> {
  if (
    partialLocked.value ||
    submitting.value ||
    props.historical ||
    permissionState.value === 'unknown' ||
    conflictBlocking.value
  ) {
    return
  }
  if (effectiveDraftId.value !== '' && cmEditorRef.value) {
    submitting.value = true
    try {
      const result = await cmEditorRef.value.publishDraftDualCAS({
        summary: summary.value.trim() || '词条修订',
        retractLinks: normalizeRetractSpecs(retractLinks),
      })
      if (result.ok) {
        hydratedDraftId.value = ''
        hydratedDraftRev.value = 0
        clearLocalDraft(entityId.value, captureDraftSessionFence().principal)
        setStatus('success', '已通过双版本 CAS 发布草稿。')
      }
    } catch (error) {
      setStatus('error', error instanceof Error ? error.message : '发布草稿失败')
    } finally {
      submitting.value = false
    }
    return
  }
  if (typeof props.api.putWiki !== 'function') {
    setStatus('error', '当前环境暂不支持提交修订。')
    return
  }
  submitting.value = true
  rescueMessage.value = ''
  rescueSavedTo.value = 'none'
  syntaxErrors.value = []
  syntaxFocusLine.value = null
  staleConflict.value = false
  needsReevalNotice.value = false
  const fence = captureDraftSessionFence()
  const principal = fence.principal
  const entity = entityId.value
  const wasGovern = permissionState.value === 'govern'
  const snapshot = captureEditSnapshot()
  const draftSummary = snapshot.summary.trim() || '词条修订'
  const baseVersion = bufferBaseVersion.value
  const provenanceBase = bufferBaseMarkdown.value
  const tokenAtSubmit = draftToken(principal, entity)
  const request: {
    base_version: number
    content_markdown: string
    summary: string
    retract_links?: RetractLinkSpec[]
  } = {
    base_version: baseVersion,
    content_markdown: snapshot.content,
    summary: draftSummary,
  }
  const normalizedRetractions = normalizeRetractSpecs(retractLinks)
  if (normalizedRetractions.length > 0) {
    request.retract_links = normalizedRetractions
  }
  try {
    const response = await props.api.putWiki(entity, request)
    if (!isDraftSessionFenceCurrent(fence) || entityId.value !== entity) {
      return
    }
    const document = response?.document
    const proposal = response?.proposal
    const newerEdits = hasNewerEdits(snapshot)
    const newerServerSave = draftToken(principal, entity) !== tokenAtSubmit

    const consumeDraft = async (
      consumed: EditSnapshot,
      consumedVersion: number,
      consumedBase: string,
    ): Promise<'deleted' | 'skipped' | 'failed'> => {
      if (newerServerSave) {
        return 'skipped'
      }
      const result = await deleteDraftIfAvailable(
        entity,
        principal,
        fence,
        consumed,
        consumedVersion,
        consumedBase,
        tokenAtSubmit,
      )
      if (result === 'deleted') {
        clearLocalDraft(entity, principal)
      }
      return result
    }

    const responseRecord = response as unknown as {
      needs_reeval?: boolean
      mutations?: { needs_reeval?: boolean }
    }
    const documentRecord = document as unknown as { needs_reeval?: boolean }
    const needsReeval =
      responseRecord.needs_reeval === true ||
      documentRecord?.needs_reeval === true ||
      responseRecord.mutations?.needs_reeval === true

    if (document) {
      publishedVersion.value = document.version ?? props.wiki.version + 1
      conflictActive.value = false
      conflictResolved.value = false
      conflictLatestLoaded.value = false
      staleConflict.value = false
      const publishedBase = document.content_markdown ?? snapshot.content
      baseMarkdown.value = publishedBase
      bufferBaseVersion.value = publishedVersion.value
      bufferBaseMarkdown.value = publishedBase
      let preservedNewerEdits = newerEdits
      if (newerEdits) {
        lastContent = content.value
        userTouched = true
        draftHydrated = true
        const latest = captureEditSnapshot()
        const latestSummary = latest.summary.trim() || draftSummary
        const savedLocal = saveLocalDraft(entity, latest.content, latestSummary, {
          principal,
          unsynced: true,
          baseVersion: publishedVersion.value,
          baseMarkdown: publishedBase,
        })
        rescueSavedTo.value = savedLocal ? 'local' : 'none'
        rescueMessage.value = savedLocal
          ? '修订已发布生效，但提交期间的新修改已保留为本地未保存草稿（尚未同步到服务器）。'
          : '修订已发布生效，但提交期间的新修改仍保留在编辑框中，本地存储不可用。'
        setStatus('warning', rescueMessage.value)
        emit('saved-draft', { content_markdown: latest.content, summary: latestSummary })
      } else {
        const deleted = await consumeDraft(snapshot, publishedVersion.value, publishedBase)
        // Edits made while draft cleanup was pending must never be lost.
        if (hasNewerEdits(snapshot)) {
          preservedNewerEdits = true
          lastContent = content.value
          userTouched = true
          draftHydrated = true
          const latest = captureEditSnapshot()
          const latestSummary = latest.summary.trim() || draftSummary
          const savedLocal = saveLocalDraft(entity, latest.content, latestSummary, {
            principal,
            unsynced: true,
            baseVersion: publishedVersion.value,
            baseMarkdown: publishedBase,
          })
          rescueSavedTo.value = savedLocal ? 'local' : 'none'
          rescueMessage.value = savedLocal
            ? '修订已发布生效，但清理草稿期间的新修改已保留为本地未保存草稿（尚未同步到服务器）。'
            : '修订已发布生效，但清理草稿期间的新修改仍保留在编辑框中，本地存储不可用。'
          setStatus('warning', rescueMessage.value)
          emit('saved-draft', { content_markdown: latest.content, summary: latestSummary })
        } else {
          content.value = publishedBase
          lastContent = content.value
          undoStack.value = []
          redoStack.value = []
          userTouched = false
          draftHydrated = true
          if (deleted === 'failed') {
            setStatus('warning', draftCleanupWarning.value || '修订已发布生效，但服务端草稿清理未完成。')
          } else if (deleted === 'skipped' || newerServerSave) {
            setStatus('warning', '修订已发布生效，但提交期间保存了更新的草稿，已保留该草稿。')
          }
        }
      }
      if (needsReeval) {
        needsReevalNotice.value = true
        evalRefreshed.value = false
        void runBoundedEval()
      }
      if (!preservedNewerEdits) {
        if (newerServerSave) {
          setStatus('warning', '修订已发布生效，但提交期间保存了更新的草稿，已保留该草稿。')
        } else if (!draftCleanupWarning.value) {
          setStatus(
            needsReeval ? 'info' : 'success',
            needsReeval
              ? '修订已保存生效。关联事实将按需刷新，已为你启动一次受限推演更新。'
              : '修订已发布生效。',
          )
        }
      }
      emit('published', response, {
        draftSaved: preservedNewerEdits || newerServerSave || draftCleanupWarning.value !== '',
      })
      return
    }

    if (proposal) {
      conflictActive.value = false
      conflictResolved.value = false
      conflictLatestLoaded.value = false
      staleConflict.value = false
      if (wasGovern) {
        await rescueDraft(
          '权限已发生变化，修订未直接发布；',
          'warning',
          baseVersion,
          provenanceBase,
        )
        emit('published', response, { draftSaved: true })
        return
      }
      if (newerEdits) {
        const latest = captureEditSnapshot()
        const latestSummary = latest.summary.trim() || draftSummary
        const savedLocal = saveLocalDraft(entity, latest.content, latestSummary, {
          principal,
          unsynced: true,
          baseVersion,
          baseMarkdown: provenanceBase,
        })
        setStatus(
          'warning',
          savedLocal
            ? '更改请求已提交，但提交期间的新修改已保留为本地未保存草稿（尚未同步到服务器）。'
            : '更改请求已提交，但提交期间的新修改仍保留在编辑框中，本地存储不可用。',
        )
        emit('saved-draft', { content_markdown: latest.content, summary: latestSummary })
        emit('published', response, { draftSaved: true })
        return
      }
      const deleted = await consumeDraft(snapshot, baseVersion, provenanceBase)
      if (hasNewerEdits(snapshot)) {
        const latest = captureEditSnapshot()
        const latestSummary = latest.summary.trim() || draftSummary
        const savedLocal = saveLocalDraft(entity, latest.content, latestSummary, {
          principal,
          unsynced: true,
          baseVersion,
          baseMarkdown: provenanceBase,
        })
        rescueSavedTo.value = savedLocal ? 'local' : 'none'
        rescueMessage.value = savedLocal
          ? '更改请求已提交，但清理草稿期间的新修改已保留为本地未保存草稿（尚未同步到服务器）。'
          : '更改请求已提交，但清理草稿期间的新修改仍保留在编辑框中，本地存储不可用。'
        setStatus('warning', rescueMessage.value)
        emit('saved-draft', { content_markdown: latest.content, summary: latestSummary })
        emit('published', response, { draftSaved: true })
        return
      }
      userTouched = false
      draftHydrated = true
      if (deleted === 'failed') {
        setStatus('warning', draftCleanupWarning.value || '更改请求已提交，但服务端草稿清理未完成。')
      } else if (deleted === 'skipped' || newerServerSave) {
        setStatus('warning', '更改请求已提交，但提交期间保存了更新的草稿，已保留该草稿。')
      } else {
        setStatus('success', '更改请求已提交，等待审核。')
      }
      emit('published', response, {
        draftSaved: newerServerSave || deleted !== 'deleted',
      })
      return
    }

    if (wasGovern) {
      await rescueDraft('提交未直接生效；', 'warning', baseVersion, provenanceBase)
      emit('published', response, { draftSaved: true })
      return
    }
    if (newerEdits) {
      const latest = captureEditSnapshot()
      const latestSummary = latest.summary.trim() || draftSummary
      const savedLocal = saveLocalDraft(entity, latest.content, latestSummary, {
        principal,
        unsynced: true,
        baseVersion,
        baseMarkdown: provenanceBase,
      })
      setStatus(
        'warning',
        savedLocal
          ? '更改请求已提交，但提交期间的新修改已保留为本地未保存草稿（尚未同步到服务器）。'
          : '更改请求已提交，但提交期间的新修改仍保留在编辑框中，本地存储不可用。',
      )
      emit('saved-draft', { content_markdown: latest.content, summary: latestSummary })
      emit('published', response, { draftSaved: true })
      return
    }
    const deleted = await consumeDraft(snapshot, baseVersion, provenanceBase)
    if (hasNewerEdits(snapshot)) {
      const latest = captureEditSnapshot()
      const latestSummary = latest.summary.trim() || draftSummary
      const savedLocal = saveLocalDraft(entity, latest.content, latestSummary, {
        principal,
        unsynced: true,
        baseVersion,
        baseMarkdown: provenanceBase,
      })
      rescueSavedTo.value = savedLocal ? 'local' : 'none'
      rescueMessage.value = savedLocal
        ? '更改请求已提交，但清理草稿期间的新修改已保留为本地未保存草稿（尚未同步到服务器）。'
        : '更改请求已提交，但清理草稿期间的新修改仍保留在编辑框中，本地存储不可用。'
      setStatus('warning', rescueMessage.value)
      emit('saved-draft', { content_markdown: latest.content, summary: latestSummary })
      emit('published', response, { draftSaved: true })
      return
    }
    userTouched = false
    draftHydrated = true
    if (deleted === 'failed') {
      setStatus('warning', draftCleanupWarning.value || '更改请求已提交，但服务端草稿清理未完成。')
    } else if (deleted === 'skipped' || newerServerSave) {
      setStatus('warning', '更改请求已提交，但提交期间保存了更新的草稿，已保留该草稿。')
    } else {
      setStatus('success', '更改请求已提交，等待审核。')
    }
    emit('published', response, {
      draftSaved: newerServerSave || deleted !== 'deleted',
    })
  } catch (error) {
    if (!isDraftSessionFenceCurrent(fence) || entityId.value !== entity) {
      return
    }
    await handleSubmitError(error)
  } finally {
    submitting.value = false
  }
}

async function handleSubmitError(error: unknown): Promise<void> {
  const status = (error as { status?: number } | null)?.status ?? 0
  const code = String((error as { code?: string } | null)?.code ?? '')
  const details = (error as { details?: unknown } | null)?.details

  if (status === 400 && (code === 'INVALID_WIKI_SYNTAX' || details !== undefined)) {
    const errors = parseSyntaxErrors(details)
    if (errors.length > 0) {
      syntaxErrors.value = errors
      setStatus(
        'error',
        `词条语法有误：第 ${errors[0].line} 行第 ${errors[0].col} 列 — ${errors[0].message}`,
      )
      await highlightSyntaxError(errors[0])
      return
    }
  }

  if (status === 409 || code === 'STALE_WIKI_VERSION') {
    staleConflict.value = true
    conflictActive.value = true
    conflictResolved.value = false
    conflictLatestLoaded.value = false
    conflictBaseVersion.value = bufferBaseVersion.value
    conflictLatestVersion.value = props.wiki.version
    conflictLatestContent.value = baseMarkdown.value
    conflictStaleContent.value = content.value
    conflictBaseMarkdown.value = bufferBaseMarkdown.value
    await rescueDraft(
      '词条已被他人更新（版本冲突）；',
      'warning',
      bufferBaseVersion.value,
      bufferBaseMarkdown.value,
    )
    return
  }

  if (status === 202) {
    await rescueDraft(
      '词条权限已发生变化，修订未直接生效；',
      'warning',
      bufferBaseVersion.value,
      bufferBaseMarkdown.value,
    )
    return
  }

  if (status === 403) {
    if (code === 'PARTIAL_VISIBILITY_EDIT_FORBIDDEN') {
      serverPartialLocked.value = true
      await rescueDraft(
        '当前词条包含部分可见内容，无法保存全文修订；',
        'error',
        bufferBaseVersion.value,
        bufferBaseMarkdown.value,
      )
      return
    }
    await rescueDraft(
      '你没有继续修改该词条的权限；',
      'warning',
      bufferBaseVersion.value,
      bufferBaseMarkdown.value,
    )
    return
  }

  if (status === 404) {
    await rescueDraft(
      '词条已不可见或已被移动；',
      'warning',
      bufferBaseVersion.value,
      bufferBaseMarkdown.value,
    )
    return
  }

  const message = error instanceof Error && error.message ? error.message : '提交修订失败，请稍后重试'
  setStatus('error', message)
}

async function runBoundedEval(): Promise<void> {
  if (evalRefreshing.value || typeof props.api.evalScope !== 'function') {
    return
  }
  evalRefreshing.value = true
  try {
    await props.api.evalScope({
      mode: 'ROOTS',
      viewer_space_path: ownerSpacePath.value,
      root_entity_ids: [entityId.value],
      budget: { max_hops: 3 },
    })
    evalRefreshed.value = true
  } catch {
    needsReevalNotice.value = true
    evalRefreshed.value = false
    setStatus(
      'info',
      '修订已保存，但推演刷新暂未完成；你可以在阅读页稍后重试刷新结论。',
    )
  } finally {
    evalRefreshing.value = false
  }
}

function anchorNavTarget(ref: string): NavTarget | null {
  if (ref === '') {
    return null
  }
  const basePara = /^base:para:(\d+)$/.exec(ref)
  if (basePara) {
    const block = baseProposalBlocks.value[Number(basePara[1]) - 1]
    return {
      source: 'base',
      line: block?.startLine ?? 1,
      text: block?.fullText ?? '',
    }
  }
  const baseLine = /^base:line:(\d+)$/.exec(ref)
  if (baseLine) {
    return { source: 'base', line: Number(baseLine[1]), text: '' }
  }
  if (proposalActive.value) {
    const para = /^para:(\d+)$/.exec(ref)
    if (para) {
      const block = proposalBlocks.value[Number(para[1]) - 1]
      return {
        source: 'proposal',
        line: block?.startLine ?? 1,
        text: block?.fullText ?? '',
      }
    }
    const line = /^(?:proposal:)?line:(\d+)$/.exec(ref)
    if (line) {
      return { source: 'proposal', line: Number(line[1]), text: '' }
    }
    return { source: 'proposal', line: 1, text: '' }
  }
  const para = /^para:(\d+)$/.exec(ref)
  if (para) {
    const block = proposalSourceBlocks.value[Number(para[1]) - 1]
    return {
      source: 'editor',
      line: block?.startLine ?? 1,
      text: block?.text ?? '',
    }
  }
  const line = /^(?:proposal:)?line:(\d+)$/.exec(ref)
  if (line) {
    return { source: 'editor', line: Number(line[1]), text: '' }
  }
  return null
}

function selectAnchor(ref: string): void {
  activeAnchor.value = ref
  const target = anchorNavTarget(ref)
  if (target) {
    navFocus.value = target
    if (target.source === 'proposal' || target.source === 'base') {
      draftOverlayOverride.value = false
      view.value = 'context'
      sourceMode.value = true
    } else {
      draftOverlayOverride.value = true
      view.value = 'context'
      sourceMode.value = true
    }
  }
  void scrollToAnchor(ref)
}

async function scrollToAnchor(ref: string): Promise<void> {
  view.value = 'context'
  await nextTick()
  if (typeof document === 'undefined') {
    return
  }
  const selector =
    ref === ''
      ? '[data-testid="general-comments-group"]'
      : `[data-testid="proposal-anchor-${ref}"], [data-testid="diff-anchor-${ref}"]`
  const el = document.querySelector(selector) as HTMLElement | null
  if (el && typeof el.scrollIntoView === 'function') {
    el.scrollIntoView({ block: 'center' })
  }
}

function cycleUnresolvedComment(direction: 1 | -1): void {
  const anchorsWithUnresolved: string[] = []
  for (const option of anchorOptions.value) {
    const has = commentsState.value.some(
      (c) =>
        !c.parent_comment_id &&
        !c.resolved &&
        (c.anchor_ref ?? '') === option.ref,
    )
    if (has) {
      anchorsWithUnresolved.push(option.ref)
    }
  }
  if (anchorsWithUnresolved.length === 0) {
    return
  }
  const index = anchorsWithUnresolved.indexOf(activeAnchor.value)
  const nextIndex =
    index < 0
      ? direction > 0
        ? 0
        : anchorsWithUnresolved.length - 1
      : (index + direction + anchorsWithUnresolved.length) % anchorsWithUnresolved.length
  selectAnchor(anchorsWithUnresolved[nextIndex])
}

function handleCommentsUpdate(next: ReviewComment[]): void {
  commentsMutationSeq += 1
  commentsState.value = mergeComments(commentsState.value, next)
  emit('update:comments', commentsState.value.map((c) => ({ ...c })))
}

function handleProseSelect(selection: WikiSelection): void {
  const id =
    selection.kind === 'entity'
      ? selection.entityId
      : selection.entityId ?? selection.targetEntityId
  if (id) {
    emit('open-entity', id)
  }
}

function handleProseEdit(selection: WikiSelection): void {
  if (partialLocked.value || proposalActive.value) {
    return
  }
  captureReturnFocus()
  const raw = selection.raw ?? ''
  let range: { start: number; end: number } | null = null
  const source = activeAfterMarkdown.value
  if (
    typeof selection.sourceStart === 'number' &&
    typeof selection.sourceEnd === 'number' &&
    selection.sourceStart >= 0 &&
    selection.sourceEnd >= selection.sourceStart &&
    source.slice(selection.sourceStart, selection.sourceEnd) === raw
  ) {
    range = { start: selection.sourceStart, end: selection.sourceEnd }
  } else if (raw !== '') {
    // Never guess a duplicate span (for example a literal code example that
    // repeats the relation text): only edit when the match is unambiguous.
    const first = content.value.indexOf(raw)
    if (first >= 0 && content.value.indexOf(raw, first + raw.length) < 0) {
      range = { start: first, end: first + raw.length }
    }
  }
  relationEditRange.value = range
  relationEditTargetId.value = selection.targetEntityId ?? ''
  relationEditTargetName.value = selection.targetName ?? ''
  relationEditPredicate.value = selection.predicate ?? ''
  relationEditDirection.value = selection.direction
  relationEditPhrase.value = selection.phrase ?? ''
  relationEditNegative.value = selection.negative === true
  relationEditObservationId.value = selection.observationId ?? ''
  relationEditClaimId.value = selection.claimId ?? ''
  relationEditLinkId.value = selection.linkId ?? ''
  relationEditOriginalSignature.value =
    selection.predicate && selection.targetEntityId
      ? relationSignature({
          predicate: selection.predicate,
          direction: selection.direction ?? '->',
          targetId: selection.targetEntityId,
          negative: selection.negative === true,
          observationId: selection.observationId,
        })
      : ''
  triggerRange.value = null
  atTrigger.value = null
  hintAnchor.value = null
  popoverInitialMode.value = 'relation'
  popoverKeyword.value = selection.targetName || selection.targetEntityId || selection.predicate || ''
  popoverOriginalSelection = null
  popoverAnchor.value = clampAnchor({ top: 8, left: 8 }, 360, 420)
  popoverOpen.value = true
  focusPopoverSearch()
}

function reviewLineMarker(source: NavTarget['source'], line: number) {
  return reviewLineMarkerMap.value.get(`${source}:${line}`) ?? null
}

function targetForDiffRow(row: FoldedDiffRow): NavTarget | null {
  if (row.kind === 'same' || row.kind === 'fold') {
    return null
  }
  const added = row.kind === 'added'
  return {
    source: added ? activeAfterSource.value : activeBeforeSource.value,
    line: (added ? row.afterLine : row.beforeLine) ?? 1,
    text: row.text,
  }
}

function threadHasChangedRow(thread: {
  side: 'proposal' | 'base'
  sourceStart?: number
  sourceEnd?: number
  baseStart?: number
  baseEnd?: number
}): boolean {
  return activeDiffRows.value.some((row) => {
    if (row.kind === 'same') {
      return false
    }
    if (thread.side === 'base') {
      if (
        row.kind !== 'removed' ||
        row.beforeLine === undefined ||
        thread.baseStart === undefined
      ) {
        return false
      }
      const end = thread.baseEnd ?? thread.baseStart
      return row.beforeLine >= thread.baseStart && row.beforeLine <= end
    }
    if (row.kind !== 'added' || row.afterLine === undefined || thread.sourceStart === undefined) {
      return false
    }
    const end = thread.sourceEnd ?? thread.sourceStart
    return row.afterLine >= thread.sourceStart && row.afterLine <= end
  })
}

function threadsForRow(row: FoldedDiffRow) {
  if (row.kind === 'fold') {
    return []
  }
  return anchorThreads.value.filter((thread) => {
    if (row.kind === 'removed') {
      if (
        thread.side !== 'base' ||
        thread.baseStart === undefined ||
        row.beforeLine === undefined
      ) {
        return false
      }
      const end = thread.baseEnd ?? thread.baseStart
      return row.beforeLine >= thread.baseStart && row.beforeLine <= end
    }
    if (row.kind === 'added') {
      if (
        thread.side !== 'proposal' ||
        thread.sourceStart === undefined ||
        row.afterLine === undefined
      ) {
        return false
      }
      const end = thread.sourceEnd ?? thread.sourceStart
      return row.afterLine >= thread.sourceStart && row.afterLine <= end
    }
    if (thread.side !== 'proposal' || thread.sourceStart === undefined) {
      return false
    }
    if (row.afterLine === undefined) {
      return false
    }
    if (/^(?:proposal:)?line:/.test(thread.ref)) {
      return thread.sourceStart === row.afterLine
    }
    return thread.sourceStart === row.afterLine && !threadHasChangedRow(thread)
  })
}

function diffRowAnchorRef(row: FoldedDiffRow): string {
  if (row.kind === 'removed' && row.beforeLine !== undefined) {
    return `base:line:${row.beforeLine}`
  }
  if (row.kind === 'added' && row.afterLine !== undefined) {
    return `proposal:line:${row.afterLine}`
  }
  return ''
}

function inspectEvidence(item: { id: string; observation: WikiObservation }): void {
  inspectingEvidence.value = { id: item.id, observation: item.observation }
}

function statusGlyph(kind: string): string {
  switch (kind) {
    case 'success':
      return '✓'
    case 'warning':
      return '⚠'
    case 'error':
      return '✕'
    default:
      return 'ℹ'
  }
}
</script>

<template>
  <div ref="paneRef" class="wiki-editor-pane" data-testid="wiki-editor-pane">
    <header class="editor-toolbar">
      <div class="view-switch" role="tablist" aria-label="编辑视图">
        <button
          type="button"
          role="tab"
          class="view-tab"
          :class="{ active: view === 'context' }"
          :aria-selected="view === 'context'"
          data-testid="editor-view-context"
          @click="view = 'context'"
        >
          全文语境修订
        </button>
        <button
          type="button"
          role="tab"
          class="view-tab"
          :class="{ active: view === 'changes' }"
          :aria-selected="view === 'changes'"
          data-testid="editor-view-changes"
          @click="view = 'changes'"
        >
          集中审查变更 ({{ changeCount }})
        </button>
        <button
          type="button"
          role="tab"
          class="view-tab"
          :class="{ active: view === 'preview' }"
          :aria-selected="view === 'preview'"
          data-testid="editor-view-preview"
          @click="view = 'preview'"
        >
          最终成稿预览
        </button>
      </div>

      <div class="editor-actions">
        <button
          type="button"
          class="tool-button"
          :disabled="(!cmCanUndo && undoStack.length === 0) || partialLocked"
          title="撤销 (Ctrl+Z)"
          data-testid="editor-undo"
          @click="undo"
        >
          ↶ 撤销
        </button>
        <button
          type="button"
          class="tool-button"
          :disabled="(!cmCanRedo && redoStack.length === 0) || partialLocked"
          title="重做 (Ctrl+Y)"
          data-testid="editor-redo"
          @click="redo"
        >
          ↷ 重做
        </button>
        <button
          type="button"
          class="tool-button"
          data-testid="editor-source-toggle"
          @click="toggleSourceMode"
        >
          {{ sourceMode ? '渲染预览' : 'Markdown 源码' }}
        </button>
        <button
          type="button"
          class="tool-button"
          :disabled="partialLocked"
          data-testid="insert-object-button"
          @click="openObjectPopover"
        >
          + ⬡ 插入对象
        </button>
        <span class="top-comment-counter" data-testid="top-comment-counter">
          💬 {{ commentCounts.unresolved }}/{{ commentCounts.total }} ↑↓
        </span>
      </div>

      <div class="submit-actions">
        <label class="summary-label">
          <span>修订摘要</span>
          <input
            :value="summary"
            type="text"
            class="summary-input"
            placeholder="简要说明本次修改"
            :disabled="partialLocked"
            data-testid="summary-input"
            @input="onSummaryInput"
          />
        </label>
        <button
          type="button"
          class="secondary-button"
          :disabled="partialLocked || savingDraft"
          data-testid="save-draft-button"
          @click="saveDraft"
        >
          {{ savingDraft ? '保存中…' : '✎ 保存为草稿' }}
        </button>
        <button
          type="button"
          class="primary-button"
          :disabled="partialLocked || submitting || permissionState === 'unknown' || conflictBlocking"
          data-testid="submit-wiki-button"
          @click="handleSubmitClick"
        >
          {{ submitting ? '正在提交…' : submitLabel }}
        </button>
      </div>
    </header>

    <div
      v-if="partialLocked"
      class="lock-banner"
      role="alert"
      data-testid="partial-visibility-lock"
    >
      <strong>当前词条包含部分可见内容，全文修订已锁定。</strong>
      <span>
        本页包含你无权查看的受限内容，为防止覆盖丢失，暂不支持全文修改，请在右侧发表批注建议或联系全权限管理员。
      </span>
    </div>

    <div
      v-if="historical"
      class="lock-banner historical-banner"
      role="alert"
      data-testid="historical-edit-lock"
    >
      <strong>当前处于历史版本阅读状态，不能直接提交修订。</strong>
      <button
        type="button"
        class="link-button"
        data-testid="back-to-latest-button"
        @click="emit('back-to-latest')"
      >
        返回当前版本继续编辑
      </button>
    </div>

    <div
      v-if="!historical && permissionState === 'unknown'"
      class="status-banner status-warning"
      role="status"
      data-testid="permission-unknown-notice"
    >
      <span>⚠</span>
      <span>正在确认目录治理权限，确认前已禁用提交。</span>
    </div>

    <div
      v-if="statusMessage"
      class="status-banner"
      :class="`status-${statusKind}`"
      role="status"
      data-testid="editor-status-notice"
    >
      <span>{{ statusGlyph(statusKind) }}</span>
      <span>{{ statusMessage }}</span>
      <button
        v-if="conflictActive || staleConflict"
        type="button"
        class="link-button"
        data-testid="reload-latest-button"
        @click="emit('reload')"
      >
        加载最新版本
      </button>
    </div>

    <div
      v-if="conflictActive && !conflictResolved"
      class="conflict-panel"
      role="alert"
      data-testid="conflict-merge-panel"
    >
      <strong>
        检测到版本冲突：最新版本 v{{ conflictLatestVersion }} 与你的草稿（基于 v{{ conflictBaseVersion }}）不一致。
        当前提交已锁定，请先显式合并或替换。
      </strong>
      <p v-if="!conflictLatestLoaded" class="muted-text">
        请点击“加载最新版本”获取最新正文，再选择合并或替换方式。
      </p>
      <div class="conflict-columns">
        <div class="conflict-column" data-testid="conflict-latest-text">
          <h4>最新版本（v{{ conflictLatestVersion }}）</h4>
          <pre>{{ conflictLatestContent }}</pre>
        </div>
        <div class="conflict-column" data-testid="conflict-stale-text">
          <h4>你的草稿（基于 v{{ conflictBaseVersion }}）</h4>
          <pre>{{ conflictStaleContent }}</pre>
        </div>
      </div>
      <div class="conflict-actions">
        <button
          type="button"
          class="secondary-button"
          :disabled="!conflictLatestLoaded"
          data-testid="conflict-use-latest"
          @click="useLatestConflict"
        >
          采用最新版本（放弃我的草稿）
        </button>
        <button
          type="button"
          class="secondary-button"
          :disabled="!conflictLatestLoaded"
          data-testid="conflict-merge-mine"
          @click="mergeConflictContinue"
        >
          以最新版本为基线继续合并我的修改
        </button>
        <button
          type="button"
          class="primary-button"
          :disabled="!conflictLatestLoaded"
          data-testid="conflict-replace-mine"
          @click="replaceWithStaleConflict"
        >
          保留我的草稿并覆盖最新版本
        </button>
      </div>
    </div>

    <div
      v-if="rescueMessage"
      class="rescue-banner"
      role="alert"
      data-testid="draft-rescue-notice"
    >
      <span>
        {{
          rescueSavedTo === 'server'
            ? '个人草稿已保存'
            : rescueSavedTo === 'local'
              ? '本地草稿已保存'
              : '尚未保存到草稿'
        }}
      </span>
      <span>{{ rescueMessage }}</span>
    </div>

    <div
      v-if="divergentDraft"
      class="rescue-banner"
      role="alert"
      data-testid="divergent-draft-choice"
    >
      <span>检测到两份不同的草稿副本，请选择要保留的内容：</span>
      <div class="divergent-draft-preview">
        <span>当前正文：{{ content.slice(0, 80) || '（空白）' }}</span>
        <span>另一副本：{{ divergentDraft.content_markdown.slice(0, 80) || '（空白）' }}</span>
      </div>
      <button
        type="button"
        class="secondary-button"
        data-testid="restore-divergent-draft"
        @click="restoreDivergentDraft"
      >
        恢复另一份副本
      </button>
      <button
        type="button"
        class="secondary-button"
        data-testid="keep-divergent-draft"
        @click="keepDivergentDraft"
      >
        保留当前副本
      </button>
    </div>

    <div
      v-if="draftCleanupWarning"
      class="rescue-banner"
      role="status"
      data-testid="draft-cleanup-warning"
    >
      <span>{{ draftCleanupWarning }}</span>
    </div>

    <div
      v-if="needsReevalNotice"
      class="reeval-banner"
      role="status"
      data-testid="needs-reeval-notice"
    >
      <span v-if="evalRefreshing">内容已保存，正在按需刷新关联推演结论…</span>
      <span v-else-if="evalRefreshed">内容已保存，关联推演结论已按需刷新完成。</span>
      <span v-else>内容已保存，关联推演结论将在后台按需刷新。</span>
      <button
        type="button"
        class="link-button"
        :disabled="evalRefreshing"
        data-testid="reeval-retry-button"
        @click="runBoundedEval"
      >
        {{ evalRefreshing ? '刷新中…' : '立即刷新一次' }}
      </button>
    </div>

    <div v-if="syntaxErrors.length > 0" class="syntax-banner" role="alert" data-testid="syntax-errors">
      <strong>请先修正以下语法问题：</strong>
      <ul>
        <li
          v-for="(error, index) in syntaxErrors"
          :key="`${error.line}-${error.col}-${index}`"
          :data-testid="`syntax-error-${index}`"
          :data-line="error.line"
          :data-col="error.col"
        >
          <button type="button" class="link-button" @click="highlightSyntaxError(error)">
            第 {{ error.line }} 行，第 {{ error.col }} 列（{{ error.code }}）：{{ error.message }}
          </button>
        </li>
      </ul>
      <p
        v-if="syntaxFocusLine"
        class="syntax-focus-line"
        data-testid="syntax-focus-line"
        :data-line="syntaxFocusLine.line"
        :data-col="syntaxFocusLine.col"
        :data-offset="syntaxFocusLine.offset"
        :data-length="syntaxFocusLine.length"
      >
        <span>定位：第 {{ syntaxFocusLine.line }} 行第 {{ syntaxFocusLine.col }} 列</span>
        <code>{{ syntaxFocusLine.text }}</code>
      </p>
    </div>

    <div class="editor-grid">
      <aside class="editor-outline" data-testid="editor-diff-outline" aria-label="目录大纲">
        <h3 class="column-title">目录大纲与增删差异</h3>
        <p v-if="outline.length === 0" class="muted-text">正文暂无小节标题。</p>
        <ul class="outline-list">
          <li
            v-for="item in outline"
            :key="item.key"
            class="outline-item"
            :class="`outline-${item.status}`"
            :data-testid="`outline-item-${item.key}`"
          >
            <button
              type="button"
              class="outline-button"
              :data-source="item.target.source"
              :data-line="item.target.line"
              @click="jumpToTarget(item.target)"
            >
              <span class="outline-mark" aria-hidden="true">
                {{ item.status === 'removed' ? '−' : item.status === 'added' ? '+' : '·' }}
              </span>
              <span>{{ item.text }}</span>
            </button>
          </li>
        </ul>
      </aside>

      <main class="editor-main">
        <div v-if="view === 'context'" class="context-pane" data-testid="editor-context-view">
          <div
            v-if="navFocus"
            class="nav-destination"
            data-testid="navigation-destination"
            :data-source="navFocus.source"
            :data-line="navFocus.line"
            :data-destination-text="navFocus.text"
          >
            定位：{{
              navFocus.source === 'editor'
                ? '编辑稿'
                : navFocus.source === 'proposal'
                  ? '待审提案'
                  : '基线版本'
            }} · 第 {{ navFocus.line }} 行
          </div>
          <div v-if="showReviewSource" class="context-source-wrap review-source-wrap">
            <div class="review-source-toolbar">
              <span class="muted-text">
                正在查看{{ reviewSourceId === 'base' ? '基线版本' : '待审提案' }}（只读）
              </span>
              <button
                type="button"
                class="secondary-button"
                data-testid="return-to-draft-button"
                @click="returnToEditableDraft"
              >
                返回可编辑草稿
              </button>
            </div>
            <div
              class="review-source-view"
              data-testid="review-source-view"
              :data-source="reviewSourceId"
            >
              <ol class="review-source-lines">
                <template
                  v-for="(line, index) in reviewSourceLines"
                  :key="`${reviewSourceId}-${index}`"
                >
                  <li
                    class="review-source-line"
                    :class="{
                      selected:
                        navFocus?.source === reviewSourceId &&
                        navFocus?.line === index + 1,
                    }"
                    :data-testid="`${reviewSourceId}-source-line-${index + 1}`"
                    :data-source="reviewSourceId"
                    :data-line="index + 1"
                    :data-line-text="line"
                  >
                    <span class="diff-line-no">{{ index + 1 }}</span>
                    <span
                      v-if="reviewLineMarker(reviewSourceId, index + 1)"
                      class="review-source-marker"
                      :class="`context-marker-${reviewLineMarker(reviewSourceId, index + 1)!.kind}`"
                      :data-testid="`context-marker-${reviewLineMarker(reviewSourceId, index + 1)!.kind}-${index + 1}`"
                      :data-source="reviewSourceId"
                      :data-line="index + 1"
                      :data-line-text="line"
                    >{{ reviewLineMarker(reviewSourceId, index + 1)!.kind === 'added' ? '+' : '−' }}</span>
                    <span class="review-source-text">
                      <mark
                        v-if="
                          navFocus?.source === reviewSourceId &&
                          navFocus?.line === index + 1
                        "
                        data-testid="navigation-selection"
                      >{{ line }}</mark>
                      <template v-else>{{ line }}</template>
                    </span>
                  </li>
                  <li
                    v-for="block in reviewThreadBlocksAt(index + 1)"
                    :key="`${proposalId}:${block.ref}`"
                    class="proposal-block review-thread-row"
                    :data-side="block.side"
                    :data-testid="`proposal-anchor-${block.ref}`"
                  >
                    <div class="proposal-block__excerpt">
                      <span class="proposal-block__ref">
                        {{
                          block.kind === 'line'
                            ? block.side === 'base'
                              ? `原文第 ${block.lineNumber} 行`
                              : `修订第 ${block.lineNumber} 行`
                            : block.side === 'base'
                              ? `原文段落 ${block.index}`
                              : `修订段落 ${block.index}`
                        }}
                      </span>
                      <span class="proposal-block__full-text">{{ block.fullText }}</span>
                    </div>
                    <InlineCommentThread
                      :comments="block.comments"
                      :anchor-ref="block.ref"
                      :anchor-label="
                        block.kind === 'line'
                          ? block.side === 'base'
                            ? `原文第 ${block.lineNumber} 行`
                            : `修订第 ${block.lineNumber} 行`
                          : `${block.side === 'base' ? '原文' : '修订'}段落 ${block.index} · ${block.excerpt}`
                      "
                      :space-path="ownerSpacePath"
                      :proposal-id="proposalId"
                      :api="api"
                      :can-comment="true"
                      @update:comments="handleCommentsUpdate"
                    />
                  </li>
                </template>
              </ol>
            </div>
          </div>
          <template v-else-if="sourceMode">
            <div v-if="isProcessDefinition" class="process-visual-stack" data-testid="process-visual-stack">
              <ProcessStateMachineSvg
                :state-machine="effectiveStateMachine"
                :diagnostics="effectiveDiagnostics"
                :selected-target="selectedProcessTarget"
                :agent-pulse="agentPulse"
                :markdown="content"
                @select-node="handleSelectFsmNode"
                @select-edge="handleSelectFsmEdge"
              />
              <PokaYokeDiagnosticsBar
                :diagnostics="effectiveDiagnostics"
                :publishable="effectivePublishable"
                :active-index="activeDiagnosticIndex"
                @jump="handleDiagnosticJump"
              />
            </div>
            <div class="context-source-wrap">
              <div class="textarea-shell">
                <CodeMirrorDraftEditor
                  ref="cmEditorRef"
                  :model-value="content"
                  :disabled="partialLocked"
                  :has-syntax-errors="syntaxErrors.length > 0"
                  :entity-id="entityId"
                  :document-version="bufferBaseVersion"
                  :summary="summary"
                  :collab-api="trackedCollabApi"
                  :draft-id="effectiveDraftId"
                  :draft-rev="effectiveDraftRev"
                  :ws-factory="awarenessWsFactory"
                  :extra-extensions="cmExtraExtensions"
                  :auto-create-draft="true"
                  :can-publish="canCollabPublish"
                  @textarea-el="(el) => (editorRef = el)"
                  @update:model-value="(val) => applyContent(val, false)"
                  @history-change="({ canUndo: u, canRedo: r }) => { cmCanUndo = u; cmCanRedo = r }"
                  @draft-created="handleDraftSynced"
                  @synced="handleDraftSynced"
                  @capsule-focus="handleCapsuleFocus"
                  @remote-delta="handleRemoteAgentDelta"
                  @input="handleInput"
                  @keydown="handleEditorKeydown"
                  @scroll="handleEditorScroll"
                  @click="handleCursorActivity"
                  @keyup="handleCursorActivity"
                  @published="(resp) => emit('published', resp)"
                />
                <div
                  ref="editorMirrorRef"
                  class="editor-line-mirror"
                  aria-hidden="true"
                >
                  <div
                    v-for="(line, index) in editorMirrorLines"
                    :key="`mirror-${index}`"
                    class="editor-mirror-line"
                  >{{ line || ' ' }}</div>
                </div>
              </div>
              <aside
                v-if="contextLineMarkers.length > 0"
                class="context-marker-gutter"
                data-testid="context-revision-markers"
              >
                  <div
                    class="context-marker-track"
                    :style="{ transform: `translateY(${-editorScrollTop}px)` }"
                  >
                    <button
                      v-for="marker in contextLineMarkers"
                      :key="marker.key"
                      type="button"
                      class="context-marker"
                      :class="`context-marker-${marker.kind}`"
                      :style="{ top: `${markerTop(marker)}px` }"
                      :title="`第 ${marker.line} 行 · ${marker.text || '（空行）'}`"
                      :aria-label="`第 ${marker.line} 行 · ${marker.text || '（空行）'}`"
                      :data-testid="`context-marker-${marker.kind}-${marker.line}`"
                      :data-source="marker.source"
                      :data-line="marker.line"
                      :data-line-text="marker.text"
                      :data-editor-line="marker.editorLine"
                      @click="jumpToTarget(marker.target)"
                    >
                      <span class="diff-sign">{{ marker.kind === 'added' ? '+' : '−' }}</span>
                    </button>
                  </div>
              </aside>
            </div>
            <p
              v-if="hintText"
              class="at-hint"
              :style="hintStyle"
              data-testid="at-mention-hint"
            >
              {{ hintText }}
            </p>
          </template>
          <ProseRenderer v-else :markdown="activeAfterMarkdown" />

          <div
            v-if="!showReviewSource && (inlineBlocks.length > 0 || generalComments.length > 0)"
            class="proposal-inline-comments"
            data-testid="proposal-inline-comments"
          >
            <div
              v-for="block in inlineBlocks"
              :key="`${proposalId}:${block.ref}`"
              class="proposal-block"
              :data-side="block.side"
              :data-testid="`proposal-anchor-${block.ref}`"
            >
              <div class="proposal-block__excerpt">
                <span class="proposal-block__ref">
                  {{ block.side === 'base' ? `原文段落 ${block.index}` : `修订段落 ${block.index}` }}
                </span>
                <span class="proposal-block__full-text">{{ block.fullText }}</span>
              </div>
              <InlineCommentThread
                :comments="block.comments"
                :anchor-ref="block.ref"
                :anchor-label="`${block.side === 'base' ? '原文' : '修订'}段落 ${block.index} · ${block.excerpt}`"
                :space-path="ownerSpacePath"
                :proposal-id="proposalId"
                :api="api"
                :can-comment="true"
                @update:comments="handleCommentsUpdate"
              />
            </div>
            <div
              v-if="generalComments.length > 0"
              class="proposal-block"
              data-testid="general-comments-group"
            >
              <div class="proposal-block__excerpt">
                <span class="proposal-block__ref">总体讨论</span>
                <span>未锚定到具体段落的批注</span>
              </div>
              <InlineCommentThread
                :comments="generalComments"
                anchor-ref=""
                anchor-label="总体讨论（未锚定）"
                :space-path="ownerSpacePath"
                :proposal-id="proposalId"
                :api="api"
                :can-comment="true"
                @update:comments="handleCommentsUpdate"
              />
            </div>
          </div>
          <div
            v-if="showReviewSource && generalComments.length > 0"
            class="proposal-inline-comments"
            data-testid="proposal-inline-comments"
          >
            <div class="proposal-block" data-testid="general-comments-group">
              <div class="proposal-block__excerpt">
                <span class="proposal-block__ref">总体讨论</span>
                <span>未锚定到具体段落的批注</span>
              </div>
              <InlineCommentThread
                :comments="generalComments"
                anchor-ref=""
                anchor-label="总体讨论（未锚定）"
                :space-path="ownerSpacePath"
                :proposal-id="proposalId"
                :api="api"
                :can-comment="true"
                @update:comments="handleCommentsUpdate"
              />
            </div>
          </div>
        </div>

        <div v-else-if="view === 'changes'" class="changes-pane" data-testid="editor-changes-view">
          <p v-if="!hasChanges" class="muted-text">正文尚未修改。</p>
          <ol v-else class="diff-list">
            <template v-for="(row, index) in foldedDiffRows" :key="`${index}-${row.kind}`">
              <li
                v-if="row.kind === 'fold'"
                class="diff-row diff-fold"
                data-testid="diff-fold-row"
              >
                <span class="diff-sign">…</span>
                <span class="diff-line-no"></span>
                <span class="diff-text">{{ row.text }}</span>
              </li>
              <template v-else>
                <li
                  class="diff-row"
                  :class="`diff-${row.kind}`"
                  :data-testid="`changes-diff-row-${index}`"
                  :data-kind="row.kind"
                  :data-source="row.kind === 'removed' ? 'base' : activeAfterSource"
                  :data-line="row.kind === 'removed' ? row.beforeLine : row.afterLine"
                  :data-line-text="row.text"
                  :tabindex="row.kind === 'same' ? undefined : 0"
                  @click="targetForDiffRow(row) && jumpToTarget(targetForDiffRow(row)!)"
                  @keydown.enter="targetForDiffRow(row) && jumpToTarget(targetForDiffRow(row)!)"
                >
                  <span class="diff-sign">{{ row.kind === 'added' ? '+' : row.kind === 'removed' ? '−' : ' ' }}</span>
                  <span class="diff-line-no">{{ row.afterLine ?? row.beforeLine ?? '' }}</span>
                  <span class="diff-text">{{ row.text }}</span>
                </li>
                <li
                  v-for="thread in threadsForRow(row)"
                  :key="`${proposalId}:${thread.ref}-${index}`"
                  class="diff-thread-row"
                  :data-side="thread.side"
                  :data-testid="`diff-anchor-${thread.ref}`"
                >
                  <InlineCommentThread
                    :comments="thread.comments"
                    :anchor-ref="thread.ref"
                    :anchor-label="`批注 · ${thread.ref}`"
                    :space-path="ownerSpacePath"
                    :proposal-id="proposalId"
                    :api="api"
                    :can-comment="true"
                    @update:comments="handleCommentsUpdate"
                  />
                </li>
                <li
                  v-if="
                    proposalId &&
                    (row.kind === 'added' || row.kind === 'removed') &&
                    diffRowAnchorRef(row) &&
                    threadsForRow(row).length === 0
                  "
                  class="diff-thread-row diff-composer-row"
                  :data-side="row.kind === 'removed' ? 'base' : 'proposal'"
                  :data-testid="`diff-composer-${diffRowAnchorRef(row)}`"
                >
                  <InlineCommentThread
                    :comments="[]"
                    :anchor-ref="diffRowAnchorRef(row)"
                    :anchor-label="`第 ${row.kind === 'removed' ? row.beforeLine : row.afterLine} 行 · ${row.text}`"
                    :space-path="ownerSpacePath"
                    :proposal-id="proposalId"
                    :api="api"
                    :can-comment="true"
                    :show-composer="true"
                    @update:comments="handleCommentsUpdate"
                  />
                </li>
              </template>
            </template>
          </ol>
          <div
            v-if="generalComments.length > 0"
            class="proposal-block"
            data-testid="general-comments-group"
          >
            <div class="proposal-block__excerpt">
              <span class="proposal-block__ref">总体讨论</span>
            </div>
            <InlineCommentThread
              :comments="generalComments"
              anchor-ref=""
              anchor-label="总体讨论（未锚定）"
              :space-path="ownerSpacePath"
              :proposal-id="proposalId"
              :api="api"
              :can-comment="true"
              @update:comments="handleCommentsUpdate"
            />
          </div>
        </div>

        <div v-else class="preview-pane" data-testid="editor-preview-view">
          <ProseRenderer :markdown="activeAfterMarkdown" />
          <div
            v-if="inlineBlocks.length > 0 || generalComments.length > 0"
            class="proposal-inline-comments"
            data-testid="proposal-inline-comments"
          >
            <div
              v-for="block in inlineBlocks"
              :key="`${proposalId}:${block.ref}`"
              class="proposal-block"
              :data-side="block.side"
              :data-testid="`proposal-anchor-${block.ref}`"
            >
              <div class="proposal-block__excerpt">
                <span class="proposal-block__ref">
                  {{ block.side === 'base' ? `原文段落 ${block.index}` : `修订段落 ${block.index}` }}
                </span>
                <span class="proposal-block__full-text">{{ block.fullText }}</span>
              </div>
              <InlineCommentThread
                :comments="block.comments"
                :anchor-ref="block.ref"
                :anchor-label="`${block.side === 'base' ? '原文' : '修订'}段落 ${block.index} · ${block.excerpt}`"
                :space-path="ownerSpacePath"
                :proposal-id="proposalId"
                :api="api"
                :can-comment="true"
                @update:comments="handleCommentsUpdate"
              />
            </div>
            <div
              v-if="generalComments.length > 0"
              class="proposal-block"
              data-testid="general-comments-group"
            >
              <div class="proposal-block__excerpt">
                <span class="proposal-block__ref">总体讨论</span>
              </div>
              <InlineCommentThread
                :comments="generalComments"
                anchor-ref=""
                anchor-label="总体讨论（未锚定）"
                :space-path="ownerSpacePath"
                :proposal-id="proposalId"
                :api="api"
                :can-comment="true"
                @update:comments="handleCommentsUpdate"
              />
            </div>
          </div>
        </div>

        <div
          v-if="popoverOpen"
          class="popover-anchor"
          data-testid="popover-anchor"
        >
          <InsertObjectPopover
            :api="api"
            :keyword="popoverKeyword"
            :space-path="ownerSpacePath"
            :imports="imports"
            :existing-observations="wiki.observations"
            :current-entity-id="entityId"
            :initial-mode="popoverInitialMode"
            :anchor="popoverAnchor"
            :edit-target-id="relationEditTargetId"
            :edit-target-name="relationEditTargetName"
            :edit-predicate="relationEditPredicate"
            :edit-direction="relationEditDirection"
            :edit-phrase="relationEditPhrase"
            :edit-negative="relationEditNegative"
            :edit-observation-id="relationEditObservationId"
            @insert="handleInsert"
            @close="closePopover(true)"
          />
        </div>
      </main>

      <aside class="editor-side">
        <ProcessInspectorPanel
          v-if="isProcessDefinition"
          :state-machine="effectiveStateMachine"
          :selected-target="selectedProcessTarget"
          :diagnostics="effectiveDiagnostics"
          :agent-pulse="agentPulse"
          @select-target="handleInspectorSelectTarget"
        />
        <section class="side-section" data-testid="editor-change-nav">
          <h3 class="column-title">变更导航与依据核验</h3>
          <p class="muted-text">
            已变更 {{ changeCount }} 处，共 {{ activeDiffRows.filter((r) => r.kind !== 'same').length }} 行。
          </p>
          <ul class="change-nav-list">
            <li v-for="item in changeNavItems" :key="item.key">
              <button
                type="button"
                class="change-nav-button"
                :data-testid="`change-nav-item-${item.key}`"
                :data-source="item.target.source"
                :data-line="item.target.line"
                @click="jumpToTarget(item.target)"
              >
                <span class="diff-sign">{{ item.kind === 'added' ? '+' : '−' }}</span>
                <span>第 {{ item.line }} 行 · {{ item.text || '（空行）' }}</span>
              </button>
            </li>
          </ul>
        </section>

        <section class="side-section" data-testid="editor-evidence-list">
          <h3 class="column-title">已有依据</h3>
          <p v-if="evidenceItems.length === 0" class="muted-text">当前词条暂无已登记依据。</p>
          <ul class="evidence-list">
            <li v-for="item in evidenceItems" :key="item.id" class="evidence-item">
              <span class="evidence-id">{{ item.id }}</span>
              <span class="evidence-title">{{ item.title }} · {{ item.category }}</span>
              <span v-if="item.externalUrl" class="evidence-url">{{ item.externalUrl }}</span>
              <button
                type="button"
                class="link-button"
                :data-testid="`evidence-inspect-${item.id}`"
                @click="inspectEvidence(item)"
              >
                查看依据
              </button>
            </li>
          </ul>
        </section>

        <section class="side-section comments-section" data-testid="editor-inline-comments">
          <h3 class="column-title">内联批注</h3>
          <div class="comment-nav-row">
            <span class="comment-counter" data-testid="unresolved-comments-counter">
              💬 未解决批注 {{ commentCounts.unresolved }}/{{ commentCounts.total }}
            </span>
            <button
              type="button"
              class="tool-button"
              aria-label="上一条未解决批注"
              data-testid="comment-prev"
              @click="cycleUnresolvedComment(-1)"
            >
              ↑
            </button>
            <button
              type="button"
              class="tool-button"
              aria-label="下一条未解决批注"
              data-testid="comment-next"
              @click="cycleUnresolvedComment(1)"
            >
              ↓
            </button>
          </div>
          <select
            v-model="activeAnchor"
            class="anchor-select"
            aria-label="选择批注锚点"
            data-testid="comment-anchor-select"
            @change="selectAnchor(activeAnchor)"
          >
            <option v-for="option in anchorOptions" :key="option.ref" :value="option.ref">
              {{ option.label }}
            </option>
          </select>
          <InlineCommentThread
            v-if="!activeAnchorInlineMounted"
            :comments="activeAnchorComments"
            :anchor-ref="activeAnchor"
            :anchor-label="activeAnchorLabel"
            :space-path="ownerSpacePath"
            :proposal-id="proposalId"
            :api="api"
            :can-comment="true"
            @update:comments="handleCommentsUpdate"
          />
          <ul v-else class="comment-summary-list" data-testid="comment-summary-list">
            <li v-for="option in anchorSummary" :key="option.ref">
              <button
                type="button"
                class="link-button"
                :data-testid="`comment-summary-${option.ref || 'general'}`"
                @click="selectAnchor(option.ref)"
              >
                {{ option.label }} · {{ option.count }} 条
              </button>
            </li>
          </ul>
        </section>
      </aside>
    </div>

    <div
      v-if="inspectingEvidence"
      class="dialog-backdrop"
      role="presentation"
      data-testid="evidence-inspector"
    >
      <div class="dialog-card evidence-dialog" role="dialog" aria-modal="true">
        <header class="evidence-dialog__head">
          <h3 class="dialog-title">依据详情 · {{ inspectingEvidence.id }}</h3>
          <button
            type="button"
            class="tool-button"
            data-testid="evidence-inspector-close"
            @click="inspectingEvidence = null"
          >
            关闭
          </button>
        </header>
        <MediaEvidencePlayer
          :observation="inspectingEvidence.observation"
          :observation-id="inspectingEvidence.id"
          :api="api"
        />
      </div>
    </div>

    <div
      v-if="retractDialogOpen"
      class="dialog-backdrop"
      role="presentation"
    >
      <div
        class="dialog-card"
        role="alertdialog"
        aria-modal="true"
        aria-labelledby="retract-dialog-title"
        data-testid="retract-confirm-dialog"
      >
        <h3 id="retract-dialog-title" class="dialog-title">确认已移除的绑定锚点</h3>
        <p class="dialog-text">
          你在正文中移除了以下此前已生效的绑定锚点。请明确确认如何处理这些账本变更：
        </p>
        <ul class="removed-anchor-list">
          <li
            v-for="id in removedAnchors.claims"
            :key="`claim-${id}`"
            data-testid="removed-claim-item"
          >
            已有断言绑定 <code>#clm:{{ id }}</code>
          </li>
          <li
            v-for="id in removedAnchors.links"
            :key="`link-${id}`"
            data-testid="removed-link-item"
          >
            已有关系绑定 <code>#lnk:{{ id }}</code>
          </li>
        </ul>
        <label class="checkbox-row">
          <input
            v-model="retractChecked"
            type="checkbox"
            data-testid="retract-checkbox"
          />
          <span>我确认同时撤回上述已绑定的断言/关系（勾选后必须填写撤回原因）</span>
        </label>
        <label v-if="retractChecked" class="dialog-field">
          <span class="field-label">撤回原因（必填）</span>
          <textarea
            v-model="retractReason"
            class="dialog-textarea"
            rows="2"
            placeholder="说明为什么需要撤回这些断言或关系"
            data-testid="retract-reason-input"
          />
        </label>
        <p v-if="retractError" class="error-text" role="alert" data-testid="retract-error">
          {{ retractError }}
        </p>
        <p v-if="!retractChecked" class="dialog-hint">
          保持未勾选将仅提交正文修改，不会发送撤回请求。
        </p>
        <div class="dialog-actions">
          <button
            type="button"
            class="secondary-button"
            data-testid="retract-cancel-button"
            @click="cancelRetractDialog"
          >
            返回继续编辑
          </button>
          <button
            type="button"
            class="primary-button"
            data-testid="retract-confirm-button"
            @click="confirmRetractDialog"
          >
            {{ retractChecked ? '确认撤回并提交' : '继续提交正文' }}
          </button>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.wiki-editor-pane {
  display: grid;
  gap: 12px;
  padding: 16px;
  font-size: 13px;
  color: var(--erya-text-primary);
}
.editor-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px;
}
.view-switch {
  display: flex;
  gap: 4px;
  border: 1px solid var(--erya-border-subtle);
  border-radius: 8px;
  padding: 3px;
  background: var(--erya-bg-surface);
}
.view-tab {
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--erya-text-secondary);
  padding: 6px 10px;
  cursor: pointer;
  font-size: 12px;
}
.view-tab.active {
  background: var(--erya-bg-elevated);
  color: var(--erya-sig-tactical-ice);
  font-weight: 600;
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.35);
}
.editor-actions,
.submit-actions {
  display: flex;
  gap: 8px;
  align-items: center;
  flex-wrap: wrap;
}
.submit-actions {
  margin-left: auto;
}
.summary-label {
  display: flex;
  gap: 6px;
  align-items: center;
  font-size: 12px;
  color: var(--erya-text-secondary);
}
.summary-input {
  width: 180px;
  border: 1px solid var(--erya-border-strong);
  border-radius: 6px;
  padding: 6px 8px;
  font-size: 12px;
  background: var(--erya-bg-inset);
  color: var(--erya-text-primary);
}
.tool-button,
.secondary-button,
.primary-button {
  border: 1px solid var(--erya-border-strong);
  border-radius: 7px;
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  padding: 6px 10px;
  cursor: pointer;
  font-size: 12px;
}
.primary-button {
  border-color: var(--erya-sig-tactical-ice);
  background: var(--erya-sig-tactical-ice);
  color: var(--erya-bg-void);
  font-weight: 600;
}
.tool-button:disabled,
.secondary-button:disabled,
.primary-button:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}
.lock-banner,
.rescue-banner,
.reeval-banner,
.status-banner,
.syntax-banner,
.conflict-panel {
  border-radius: 8px;
  padding: 9px 12px;
  display: flex;
  gap: 8px;
  align-items: center;
  flex-wrap: wrap;
  font-size: 12px;
}
.lock-banner {
  background: var(--erya-signal-amber-tint, rgba(245, 158, 11, 0.14));
  border: 1px solid var(--erya-sig-amber);
  color: var(--erya-text-primary);
  display: grid;
}
.historical-banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.conflict-panel {
  display: grid;
  gap: 8px;
  background: var(--erya-signal-amber-tint, rgba(245, 158, 11, 0.14));
  border: 1px solid var(--erya-sig-amber);
  color: var(--erya-text-primary);
}
.conflict-columns {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
}
.conflict-column {
  display: grid;
  gap: 4px;
}
.conflict-column h4 {
  margin: 0;
  font-size: 12px;
  color: var(--erya-text-secondary);
}
.conflict-column pre {
  margin: 0;
  padding: 8px;
  max-height: 180px;
  overflow: auto;
  white-space: pre-wrap;
  word-break: break-word;
  border: 1px solid var(--erya-border-subtle);
  border-radius: 6px;
  background: var(--erya-bg-inset);
  color: var(--erya-text-primary);
  font-family: var(--erya-font-mono, ui-monospace, monospace);
  font-size: 11px;
}
.conflict-actions {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
}
.status-info {
  background: var(--erya-signal-ice-tint, rgba(56, 189, 248, 0.12));
  border: 1px solid var(--erya-sig-tactical-ice);
  color: var(--erya-text-primary);
}
.status-success {
  background: var(--erya-signal-sage-tint, rgba(74, 222, 128, 0.12));
  border: 1px solid var(--erya-sig-steel-sage);
  color: var(--erya-text-primary);
}
.status-warning {
  background: var(--erya-signal-amber-tint, rgba(245, 158, 11, 0.14));
  border: 1px solid var(--erya-sig-amber);
  color: var(--erya-text-primary);
}
.status-error {
  background: var(--erya-signal-crimson-tint, rgba(248, 113, 113, 0.14));
  border: 1px solid var(--erya-sig-crimson);
  color: var(--erya-text-primary);
}
.rescue-banner {
  background: var(--erya-signal-ice-tint, rgba(56, 189, 248, 0.12));
  border: 1px solid var(--erya-sig-tactical-ice);
  color: var(--erya-text-primary);
}
.reeval-banner {
  background: var(--erya-signal-sage-tint, rgba(74, 222, 128, 0.12));
  border: 1px solid var(--erya-sig-steel-sage);
  color: var(--erya-text-primary);
}
.syntax-banner {
  background: var(--erya-signal-crimson-tint, rgba(248, 113, 113, 0.14));
  border: 1px solid var(--erya-sig-crimson);
  color: var(--erya-text-primary);
  display: block;
}
.syntax-banner ul {
  margin: 6px 0 0;
  padding-left: 18px;
}
.syntax-focus-line {
  margin: 8px 0 0;
  display: grid;
  gap: 4px;
  font-size: 12px;
}
.syntax-focus-line code {
  display: block;
  padding: 6px 8px;
  border-radius: 6px;
  background: var(--erya-bg-inset);
  border: 1px solid var(--erya-border-subtle);
  font-family: var(--erya-font-mono, ui-monospace, monospace);
  white-space: pre-wrap;
  word-break: break-word;
}
.editor-grid {
  display: grid;
  grid-template-columns: 150px minmax(0, 1fr) 274px;
  gap: 14px;
  align-items: start;
}
.editor-outline,
.editor-side {
  background: var(--erya-bg-surface);
  border: 1px solid var(--erya-border-subtle);
  border-radius: 10px;
  padding: 10px;
}
.column-title {
  font-size: 12px;
  text-transform: uppercase;
  letter-spacing: 0.03em;
  color: var(--erya-text-secondary);
  margin: 0 0 8px;
}
.muted-text {
  color: var(--erya-text-muted);
  font-size: 12px;
  margin: 4px 0;
}
.outline-list,
.change-nav-list,
.evidence-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
  gap: 4px;
}
.outline-button,
.change-nav-button {
  width: 100%;
  display: flex;
  gap: 6px;
  align-items: baseline;
  border: none;
  background: transparent;
  padding: 4px 2px;
  cursor: pointer;
  text-align: left;
  font-size: 12px;
  color: inherit;
}
.outline-mark {
  width: 12px;
  flex: none;
}
.outline-removed {
  color: var(--erya-sig-crimson);
  text-decoration: line-through;
}
.outline-added {
  color: var(--erya-sig-steel-sage);
}
.context-source-wrap {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 34px;
  gap: 6px;
  align-items: stretch;
  min-width: 0;
}
.review-source-wrap {
  grid-template-columns: minmax(0, 1fr);
  gap: 8px;
}
.review-source-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.review-source-view {
  border: 1px solid var(--erya-border-subtle);
  border-radius: 10px;
  background: var(--erya-bg-surface);
  overflow: hidden;
}
.review-source-lines {
  list-style: none;
  margin: 0;
  padding: 0;
  font-family: var(--erya-font-mono, ui-monospace, SFMono-Regular, Menlo, Consolas, monospace);
  font-size: 12px;
}
.review-source-line {
  display: grid;
  grid-template-columns: 36px 18px minmax(0, 1fr);
  gap: 6px;
  padding: 2px 8px;
  white-space: pre-wrap;
  word-break: break-word;
  color: var(--erya-text-primary);
}
.review-source-line.selected {
  background: var(--erya-signal-ice-tint, rgba(56, 189, 248, 0.12));
}
.review-source-marker {
  font-weight: 700;
  text-align: center;
}
.review-source-text {
  min-width: 0;
}
.review-thread-row {
  margin: 4px 8px;
}
.textarea-shell {
  position: relative;
  min-width: 0;
}
.editor-line-mirror {
  position: absolute;
  inset: 0;
  visibility: hidden;
  pointer-events: none;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font-family: var(--erya-font-mono, ui-monospace, SFMono-Regular, Menlo, Consolas, monospace);
  font-size: 13px;
  line-height: 1.65;
  padding: 12px;
  border: 1px solid transparent;
  box-sizing: border-box;
  overflow: hidden;
}
.editor-mirror-line {
  min-height: 21px;
}
.context-marker-gutter {
  position: relative;
  overflow: hidden;
  border: 1px solid var(--erya-border-subtle);
  border-radius: 10px;
  background: var(--erya-bg-inset);
  min-height: 460px;
}
.context-marker-track {
  position: absolute;
  inset: 0;
}
.context-marker {
  position: absolute;
  left: 4px;
  right: 4px;
  display: flex;
  align-items: center;
  justify-content: center;
  height: 9px;
  padding: 0;
  border: none;
  border-radius: 3px;
  font-size: 9px;
  line-height: 1;
  cursor: pointer;
}
.context-marker-added {
  background: var(--erya-signal-sage-tint, rgba(74, 222, 128, 0.12));
  color: var(--erya-sig-steel-sage);
}
.context-marker-removed {
  background: var(--erya-signal-crimson-tint, rgba(248, 113, 113, 0.14));
  color: var(--erya-sig-crimson);
}
.wiki-editor-textarea {
  width: 100%;
  min-height: 460px;
  box-sizing: border-box;
  border: 1px solid var(--erya-border-strong);
  border-radius: 10px;
  padding: 12px;
  font-family: var(--erya-font-mono, ui-monospace, SFMono-Regular, Menlo, Consolas, monospace);
  font-size: 13px;
  line-height: 1.65;
  resize: vertical;
  background: var(--erya-bg-inset);
  color: var(--erya-text-primary);
}
.wiki-editor-textarea.has-syntax-errors {
  border-color: var(--erya-sig-crimson);
  box-shadow: 0 0 0 2px rgba(248, 113, 113, 0.25);
}
.at-hint {
  margin: 6px 0 0;
  padding: 4px 8px;
  border-radius: 6px;
  background: var(--erya-signal-ice-tint, rgba(56, 189, 248, 0.12));
  color: var(--erya-sig-tactical-ice);
  font-size: 12px;
}
.editor-main {
  position: relative;
  min-width: 0;
}
.popover-anchor {
  position: absolute;
}
.popover-anchor :deep(.insert-popover) {
  z-index: 20;
}
.context-pane,
.changes-pane,
.preview-pane {
  min-width: 0;
  display: grid;
  gap: 10px;
}
.context-diff {
  margin-top: 4px;
}
.diff-list {
  list-style: none;
  margin: 0;
  padding: 0;
  border: 1px solid var(--erya-border-subtle);
  border-radius: 10px;
  overflow: hidden;
  font-family: var(--erya-font-mono, ui-monospace, SFMono-Regular, Menlo, Consolas, monospace);
  font-size: 12px;
  background: var(--erya-bg-surface);
}
.diff-row {
  display: grid;
  grid-template-columns: 18px 36px minmax(0, 1fr);
  gap: 6px;
  padding: 4px 8px;
  white-space: pre-wrap;
  word-break: break-word;
}
.diff-added {
  background: var(--erya-signal-sage-tint, rgba(74, 222, 128, 0.12));
  color: var(--erya-text-primary);
}
.diff-removed {
  background: var(--erya-signal-crimson-tint, rgba(248, 113, 113, 0.14));
  color: var(--erya-text-primary);
}
.diff-same {
  background: var(--erya-bg-surface);
  color: var(--erya-text-secondary);
}
.diff-fold {
  background: var(--erya-bg-inset);
  color: var(--erya-text-muted);
  font-style: italic;
}
.diff-thread-row {
  list-style: none;
  padding: 8px 10px;
  background: var(--erya-bg-elevated);
  border-top: 1px solid var(--erya-border-subtle);
}
.diff-sign {
  font-weight: 700;
}
.diff-line-no {
  color: var(--erya-text-muted);
  text-align: right;
}
.proposal-inline-comments {
  display: grid;
  gap: 10px;
}
.proposal-block {
  display: grid;
  gap: 6px;
  padding: 8px;
  border: 1px solid var(--erya-border-subtle);
  border-radius: 8px;
  background: var(--erya-bg-surface);
}
.proposal-block__excerpt {
  display: flex;
  gap: 8px;
  align-items: baseline;
  font-size: 12px;
  color: var(--erya-text-secondary);
}
.proposal-block__ref {
  flex: none;
  padding: 1px 6px;
  border-radius: 4px;
  background: var(--erya-bg-inset);
  color: var(--erya-sig-tactical-ice);
  font-family: var(--erya-font-mono, ui-monospace, monospace);
  font-size: 11px;
}
.side-section {
  padding-bottom: 12px;
  margin-bottom: 12px;
  border-bottom: 1px solid var(--erya-border-subtle);
}
.side-section:last-child {
  border-bottom: none;
  margin-bottom: 0;
}
.evidence-item {
  display: grid;
  gap: 1px;
  font-size: 11px;
  padding: 4px 0;
}
.evidence-id {
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono, ui-monospace, monospace);
}
.evidence-title {
  color: var(--erya-text-primary);
}
.evidence-url {
  color: var(--erya-sig-tactical-ice);
  word-break: break-all;
}
.comment-nav-row {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-bottom: 6px;
}
.comment-counter {
  flex: 1;
  font-size: 12px;
  color: var(--erya-text-secondary);
}
.top-comment-counter {
  font-size: 12px;
  color: var(--erya-text-secondary);
  white-space: nowrap;
}
.anchor-select {
  width: 100%;
  box-sizing: border-box;
  border: 1px solid var(--erya-border-strong);
  border-radius: 6px;
  padding: 5px 6px;
  font-size: 12px;
  margin-bottom: 8px;
  background: var(--erya-bg-inset);
  color: var(--erya-text-primary);
}
.dialog-backdrop {
  position: fixed;
  inset: 0;
  background: rgba(0, 0, 0, 0.6);
  display: flex;
  align-items: center;
  justify-content: center;
  z-index: 50;
  padding: 16px;
}
.dialog-card {
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  border: 1px solid var(--erya-border-strong);
  border-radius: 12px;
  padding: 18px;
  max-width: 520px;
  width: 100%;
  box-shadow: 0 20px 50px rgba(0, 0, 0, 0.5);
  display: grid;
  gap: 10px;
}
.evidence-dialog {
  max-width: 680px;
  max-height: 80vh;
  overflow: auto;
}
.evidence-dialog__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.dialog-title {
  margin: 0;
  font-size: 16px;
}
.dialog-text,
.dialog-hint {
  margin: 0;
  font-size: 13px;
  color: var(--erya-text-secondary);
}
.removed-anchor-list {
  margin: 0;
  padding-left: 18px;
  font-size: 12px;
  color: var(--erya-sig-crimson);
}
.checkbox-row {
  display: grid;
  grid-template-columns: auto 1fr;
  gap: 6px;
  align-items: center;
  font-size: 12px;
}
.dialog-field,
.field-label {
  display: grid;
  gap: 4px;
}
.field-label {
  font-size: 12px;
  color: var(--erya-text-secondary);
  font-weight: 600;
}
.dialog-textarea {
  width: 100%;
  box-sizing: border-box;
  border: 1px solid var(--erya-border-strong);
  border-radius: 6px;
  padding: 6px;
  font-size: 12px;
  background: var(--erya-bg-inset);
  color: var(--erya-text-primary);
}
.error-text {
  color: var(--erya-sig-crimson);
  font-size: 12px;
  margin: 0;
}
.dialog-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}
.link-button {
  border: none;
  background: none;
  color: var(--erya-sig-tactical-ice);
  cursor: pointer;
  padding: 0 4px;
  font-size: 12px;
}
.process-visual-stack {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-bottom: 8px;
}
:deep(.cm-erya-agent-gutter) {
  background: transparent;
}
:deep(.cm-erya-agent-gutter-badge) {
  display: inline-block;
  padding: 1px 6px;
  margin-right: 4px;
  border-left: 3px solid #38bdf8;
  background: rgba(56, 189, 248, 0.14);
  color: #7dd3fc;
  font-family: var(--erya-font-mono, monospace);
  font-size: 10px;
  font-weight: 600;
  white-space: nowrap;
}
:deep(.cm-erya-agent-pulse-line) {
  background-color: rgba(56, 189, 248, 0.1);
}
:deep(.cm-erya-diag-jump-line) {
  background-color: rgba(158, 62, 66, 0.16);
}
@media (max-width: 1024px) {
  .editor-grid {
    grid-template-columns: 1fr;
  }
  .submit-actions {
    margin-left: 0;
  }
  .conflict-columns {
    grid-template-columns: 1fr;
  }
}
</style>
