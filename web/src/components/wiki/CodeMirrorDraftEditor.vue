<script setup lang="ts">
import {
  computed,
  onBeforeUnmount,
  onMounted,
  ref,
  watch,
} from 'vue'
import {
  ChangeSet,
  Compartment,
  EditorState,
  type Extension,
  Transaction,
} from '@codemirror/state'
import { EditorView, keymap } from '@codemirror/view'
import {
  defaultKeymap,
  history,
  historyKeymap,
  isolateHistory,
  redo,
  redoDepth,
  undo,
  undoDepth,
} from '@codemirror/commands'
import {
  collab,
  receiveUpdates,
  sendableUpdates,
  type Update,
} from '@codemirror/collab'
import {
  applySpanChangesToText,
  extractHistoryPrunedDetails,
  extractStaleDraftRevisionDetails,
  isHistoryPrunedError,
  isStaleDraftRevisionError,
  normalizeLineEndings,
  publishDraftWithDualCAS,
  recoverFromHistoryPruned,
  threeWayMergeMarkdown,
  type DraftCollabApi,
  type DraftCollabFrame,
  type DraftDelta,
  type DraftSocketHandle,
  type DualCASPublishResult,
  type HistoryPrunedRecoveryOutcome,
  type SpanChange,
  type StalePublishConflict,
} from '../../api/draftCollab'
import type { RetractLinkSpec, WikiPutResp } from '../../api/wiki'
import type { WebSocketCtor } from '../../api/ws'
import { diffLines } from './editor'
import {
  createMarkdownLivePreview,
  createMarkdownViewModeController,
  markdownLivePreviewTheme,
  type EditorViewMode,
} from './markdownLivePreview'
import {
  createPrimitiveCapsulesExtension,
  primitiveCapsulesTheme,
  type CapsuleFocusPayload,
  type PrimitiveCapsuleRegistry,
} from './primitiveCapsuleWidgets'

type SyncState = 'idle' | 'synced' | 'dirty' | 'syncing' | 'recovery' | 'error'

interface PendingCollabBatch {
  operationId: string
  expectedRev: number
  changes: SpanChange[]
  summary: string
  updates: readonly Update[]
  composedChanges: ChangeSet
  settled: boolean
  inFlight: boolean
}

const WS_RECONNECT_BASE_DELAY_MS = 1000
const WS_RECONNECT_MAX_DELAY_MS = 30000

const props = withDefaults(
  defineProps<{
    modelValue: string
    disabled?: boolean
    hasSyntaxErrors?: boolean
    entityId: string
    documentVersion?: number
    summary?: string
    draftId?: string
    draftRev?: number
    collabApi?: DraftCollabApi | null
    wsFactory?: WebSocketCtor
    enableWs?: boolean
    autoCreateDraft?: boolean
    autosaveDebounceMs?: number
    extraExtensions?: Extension[]
    showStatusBar?: boolean
    canPublish?: boolean
    initialViewMode?: EditorViewMode
    capsuleRegistry?: PrimitiveCapsuleRegistry
  }>(),
  {
    disabled: false,
    hasSyntaxErrors: false,
    documentVersion: 1,
    summary: '词条修订',
    draftId: '',
    draftRev: 0,
    collabApi: null,
    wsFactory: undefined,
    enableWs: true,
    autoCreateDraft: false,
    autosaveDebounceMs: 600,
    extraExtensions: () => [],
    showStatusBar: true,
    canPublish: false,
    initialViewMode: 'rendered',
    capsuleRegistry: undefined,
  },
)

const emit = defineEmits<{
  (e: 'update:modelValue', value: string): void
  (e: 'textarea-el', el: HTMLTextAreaElement | null): void
  (e: 'input', event: Event): void
  (e: 'keydown', event: KeyboardEvent): void
  (e: 'scroll', event: Event): void
  (e: 'click', event: MouseEvent): void
  (e: 'keyup', event: KeyboardEvent): void
  (e: 'history-change', state: { canUndo: boolean; canRedo: boolean }): void
  (e: 'draft-created', payload: { draftId: string; draftRev: number; content: string }): void
  (e: 'synced', payload: { draftId: string; draftRev: number; content: string }): void
  (e: 'remote-delta', delta: DraftDelta): void
  (e: 'recovery-required', outcome: Extract<HistoryPrunedRecoveryOutcome, { kind: 'three_way_merge_required' }>): void
  (e: 'recovery-resolved', payload: { mode: 'merge' | 'local' | 'server' | 'receipt'; content: string; draftRev: number }): void
  (e: 'publish-conflict', conflict: StalePublishConflict): void
  (e: 'published', response: WikiPutResp): void
  (e: 'capsule-focus', payload: CapsuleFocusPayload): void
  (e: 'view-mode-change', mode: EditorViewMode): void
}>()

const cmHostRef = ref<HTMLElement | null>(null)
const compatTextareaRef = ref<HTMLTextAreaElement | null>(null)

const activeDraftId = ref(props.draftId)
const syncedRev = ref(props.draftRev)
const syncState = ref<SyncState>(props.draftId ? 'synced' : 'idle')
const statusNote = ref('')
const copiedDraftId = ref(false)
const publishing = ref(false)
const canUndo = ref(false)
const canRedo = ref(false)
const viewMode = ref<EditorViewMode>(props.initialViewMode)
const liveDocText = ref(normalizeLineEndings(props.modelValue))
const recoveryOutcome = ref<
  Extract<HistoryPrunedRecoveryOutcome, { kind: 'three_way_merge_required' }> | null
>(null)
const recoverySnapshotAvailable = ref(true)
const recoveryFetchError = ref('')
const retryingRecoveryFetch = ref(false)
const stalePublishConflict = ref<StalePublishConflict | null>(null)
const retryingConflictFetch = ref(false)

let editorView: EditorView | null = null
let wsHandle: DraftSocketHandle | null = null
let pushTimer: ReturnType<typeof setTimeout> | null = null
let copyTimer: ReturnType<typeof setTimeout> | null = null
let wsReconnectTimer: ReturnType<typeof setTimeout> | null = null
let wsReconnectAttempt = 0
let inFlightPushPromise: Promise<void> | null = null
let pulling = false
let disposed = false
let suppressTextareaEmit = false
let suppressModelWatch = false
let fromCompatTextarea = false
let isComposing = false
let retryFlushAfterImeDrain = false
let opSeq = 0
let sessionEpoch = 0
let docGeneration = 0

const localClientId = `web_${Math.random().toString(36).slice(2, 10)}`
const editableCompartment = new Compartment()
const readOnlyCompartment = new Compartment()
const extraExtensionsCompartment = new Compartment()
const viewModeController = createMarkdownViewModeController()

function buildRenderedExtensions(): Extension[] {
  return [
    createMarkdownLivePreview(),
    createPrimitiveCapsulesExtension({
      onCapsuleFocus: (payload) => emit('capsule-focus', payload),
      registry: props.capsuleRegistry,
    }),
  ]
}

function setViewMode(nextMode: EditorViewMode): void {
  if (viewMode.value === nextMode) {
    return
  }
  viewMode.value = nextMode
  if (editorView) {
    viewModeController.reconfigure(editorView, nextMode, buildRenderedExtensions())
  }
  emit('view-mode-change', nextMode)
}

function toggleViewMode(): void {
  setViewMode(viewMode.value === 'rendered' ? 'source' : 'rendered')
}

let syncedDocLength = normalizeLineEndings(props.modelValue).length
let lastSyncedMarkdown = normalizeLineEndings(props.modelValue)
let pendingBatch: PendingCollabBatch | null = null
const appliedOperationIds = new Set<string>()
const queuedRemoteDeltas: DraftDelta[] = []

const syncStatusLabel = computed(() => {
  switch (syncState.value) {
    case 'synced':
      return '已自动同步'
    case 'syncing':
      return '同步中…'
    case 'dirty':
      return '有未同步修改'
    case 'recovery':
      return '历史已裁剪 · 等待恢复'
    case 'error':
      return '同步异常'
    default:
      return '本地编辑'
  }
})

const liveRecoveryMerge = computed(() => {
  if (!recoveryOutcome.value || !recoverySnapshotAvailable.value) {
    return null
  }
  return threeWayMergeMarkdown(
    recoveryOutcome.value.baseMarkdown,
    liveDocText.value,
    recoveryOutcome.value.authoritativeMarkdown,
  )
})

const stalePublishDiffRows = computed(() => {
  if (
    !stalePublishConflict.value ||
    !stalePublishConflict.value.snapshotAvailable ||
    stalePublishConflict.value.latestContentMarkdown === null
  ) {
    return []
  }
  return diffLines(
    stalePublishConflict.value.localContentMarkdown,
    stalePublishConflict.value.latestContentMarkdown,
  ).filter((row) => row.kind !== 'same')
})

const publishButtonDisabled = computed(
  () =>
    props.disabled ||
    publishing.value ||
    recoveryOutcome.value !== null ||
    stalePublishConflict.value !== null,
)

const cm6Theme = EditorView.theme({
  '&': {
    backgroundColor: 'var(--erya-bg-inset, #121A26)',
    color: 'var(--erya-text-primary, #C2CCD9)',
    border: '1px solid var(--erya-border-strong, #2F3F57)',
    borderRadius: '0px',
    fontFamily: "'JetBrains Mono', 'IBM Plex Mono', 'Noto Sans SC', monospace",
    fontSize: '13px',
    lineHeight: '1.6',
    minHeight: '360px',
  },
  '&.cm-focused': {
    outline: '1px solid var(--erya-sig-tactical-ice, #4D7396)',
  },
  '.cm-scroller': {
    overflow: 'auto',
    fontFamily: 'inherit',
  },
  '.cm-content': {
    padding: '12px',
    caretColor: 'var(--erya-sig-tactical-ice, #4D7396)',
  },
  '.cm-selectionBackground, ::selection': {
    backgroundColor: 'rgba(77, 115, 150, 0.28)',
  },
  '.cm-activeLine': {
    backgroundColor: 'rgba(27, 38, 56, 0.45)',
  },
})

function nextOperationId(): string {
  opSeq += 1
  return `op_${localClientId}_${sessionEpoch}_${opSeq}`
}

function updateHistoryFlags(state: EditorState): void {
  const nextUndo = undoDepth(state) > 0
  const nextRedo = redoDepth(state) > 0
  if (canUndo.value !== nextUndo || canRedo.value !== nextRedo) {
    canUndo.value = nextUndo
    canRedo.value = nextRedo
    emit('history-change', { canUndo: nextUndo, canRedo: nextRedo })
  }
}

function changeSetToSpanChanges(changeSet: ChangeSet): SpanChange[] {
  const changes: SpanChange[] = []
  changeSet.iterChanges((fromA, toA, _fromB, _toB, inserted) => {
    changes.push({
      from: fromA,
      to: toA,
      insert: normalizeLineEndings(inserted.toString()),
    })
  })
  return changes
}

function spanChangesToChangeSet(docLength: number, changes: readonly SpanChange[]): ChangeSet {
  const specs = changes.map((ch) => ({
    from: ch.from,
    to: ch.to,
    insert: normalizeLineEndings(ch.insert),
  }))
  return ChangeSet.of(specs, docLength, '\n')
}

function syncCompatTextarea(docText: string, anchor?: number, head?: number): void {
  const textarea = compatTextareaRef.value
  if (!textarea) {
    return
  }
  if (textarea.value !== docText) {
    suppressTextareaEmit = true
    textarea.value = docText
    suppressTextareaEmit = false
  }
  if (
    typeof anchor === 'number' &&
    typeof head === 'number' &&
    typeof textarea.setSelectionRange === 'function'
  ) {
    const start = Math.max(0, Math.min(anchor, head, docText.length))
    const end = Math.max(start, Math.min(Math.max(anchor, head), docText.length))
    try {
      textarea.setSelectionRange(start, end)
    } catch {
      // jsdom may throw if textarea is detached.
    }
  }
}

function schedulePostCompositionDrain(): void {
  const epochAtEnd = sessionEpoch
  // Defer remote drain until after CodeMirror reconciles the final browser
  // composition DOM mutation (MutationObserver + CM6's own compositionend).
  void Promise.resolve().then(() =>
    Promise.resolve().then(() => {
      if (disposed || epochAtEnd !== sessionEpoch) {
        return
      }
      isComposing = false
      const revBefore = syncedRev.value
      flushQueuedRemoteDeltas()
      if (retryFlushAfterImeDrain) {
        retryFlushAfterImeDrain = false
        if (syncedRev.value > revBefore || (editorView && sendableUpdates(editorView.state).length > 0)) {
          void flushLocalDeltas()
        }
      }
    }),
  )
}

function buildExtensions(startVersion: number): Extension[] {
  return [
    EditorState.lineSeparator.of('\n'),
    history(),
    collab({ startVersion, clientID: localClientId }),
    keymap.of([...historyKeymap, ...defaultKeymap]),
    editableCompartment.of(EditorView.editable.of(!props.disabled)),
    readOnlyCompartment.of(EditorState.readOnly.of(props.disabled)),
    extraExtensionsCompartment.of(props.extraExtensions),
    markdownLivePreviewTheme,
    primitiveCapsulesTheme,
    viewModeController.initialExtension(viewMode.value, buildRenderedExtensions()),
    cm6Theme,
    EditorView.domEventHandlers({
      compositionstart: () => {
        isComposing = true
        return false
      },
      compositionend: () => {
        schedulePostCompositionDrain()
        return false
      },
      keydown: (event) => {
        if (editorView) {
          const sel = editorView.state.selection.main
          syncCompatTextarea(editorView.state.doc.toString(), sel.anchor, sel.head)
        }
        emit('keydown', event)
        return false
      },
      scroll: (event) => {
        emit('scroll', event)
        return false
      },
      click: (event) => {
        if (editorView) {
          const sel = editorView.state.selection.main
          syncCompatTextarea(editorView.state.doc.toString(), sel.anchor, sel.head)
        }
        emit('click', event)
        return false
      },
      keyup: (event) => {
        if (editorView) {
          const sel = editorView.state.selection.main
          syncCompatTextarea(editorView.state.doc.toString(), sel.anchor, sel.head)
        }
        emit('keyup', event)
        return false
      },
    }),
    EditorView.updateListener.of((update) => {
      const nextText = update.state.doc.toString()
      const sel = update.state.selection.main
      updateHistoryFlags(update.state)
      if (update.docChanged || update.selectionSet) {
        syncCompatTextarea(nextText, sel.anchor, sel.head)
      }
      if (update.docChanged) {
        docGeneration += 1
        liveDocText.value = nextText
        if (!fromCompatTextarea) {
          suppressModelWatch = true
          emit('update:modelValue', nextText)
          suppressModelWatch = false
        }

        const isRemote = update.transactions.some((tr) => tr.annotation(Transaction.remote))
        if (!isRemote && props.collabApi && (activeDraftId.value || props.autoCreateDraft)) {
          syncState.value = 'dirty'
          scheduleDeltaPush()
        }
      }
    }),
  ]
}

function resetEditorDocument(docText: string, rev: number): void {
  const normalized = normalizeLineEndings(docText)
  syncedRev.value = rev
  syncedDocLength = normalized.length
  lastSyncedMarkdown = normalized
  liveDocText.value = normalized
  pendingBatch = null
  retryFlushAfterImeDrain = false
  queuedRemoteDeltas.length = 0

  if (editorView) {
    const prevSel = editorView.state.selection.main
    const clampedHead = Math.min(prevSel.head, normalized.length)
    const nextState = EditorState.create({
      doc: normalized,
      selection: { anchor: clampedHead, head: clampedHead },
      extensions: buildExtensions(rev),
    })
    editorView.setState(nextState)
    updateHistoryFlags(nextState)
  }
  syncCompatTextarea(normalized)
  suppressModelWatch = true
  emit('update:modelValue', normalized)
  suppressModelWatch = false
}

function scheduleDeltaPush(): void {
  if (
    disposed ||
    !props.collabApi ||
    (!activeDraftId.value && !props.autoCreateDraft) ||
    recoveryOutcome.value !== null
  ) {
    return
  }
  if (pushTimer !== null) {
    globalThis.clearTimeout(pushTimer)
  }
  const delay = Math.max(0, props.autosaveDebounceMs)
  pushTimer = globalThis.setTimeout(() => {
    pushTimer = null
    void flushLocalDeltas()
  }, delay)
}

function isEditorComposing(): boolean {
  return isComposing || editorView?.composing === true
}

function acknowledgePendingBatch(
  batch: PendingCollabBatch,
  newRev: number,
  authoritativeMarkdown?: string,
): void {
  if (batch.settled || !editorView) {
    return
  }
  batch.settled = true
  appliedOperationIds.add(batch.operationId)
  if (pendingBatch === batch) {
    pendingBatch = null
  }

  const ackUpdates: Update[] = batch.updates.map((u) => ({
    changes: u.changes,
    clientID: u.clientID,
  }))
  editorView.dispatch(receiveUpdates(editorView.state, ackUpdates))

  if (newRev > syncedRev.value) {
    syncedRev.value = newRev
    syncedDocLength = batch.composedChanges.newLength
    lastSyncedMarkdown =
      typeof authoritativeMarkdown === 'string'
        ? normalizeLineEndings(authoritativeMarkdown)
        : applySpanChangesToText(lastSyncedMarkdown, batch.changes)
  }
  syncState.value = sendableUpdates(editorView.state).length > 0 ? 'dirty' : 'synced'
  statusNote.value = ''
}

function applySingleRemoteDelta(delta: DraftDelta): boolean {
  if (!editorView) {
    return false
  }
  if (delta.rev <= syncedRev.value) {
    return false
  }
  if (delta.operation_id && appliedOperationIds.has(delta.operation_id)) {
    return false
  }
  if (isEditorComposing()) {
    queuedRemoteDeltas.push(delta)
    return false
  }
  if (delta.rev !== syncedRev.value + 1) {
    // Non-contiguous delta: trigger full catch-up pull rather than applying out of order.
    void pullRemoteDeltas()
    return false
  }

  // Correlate authoritative delta with our own outstanding in-flight/unconfirmed batch
  // so WS/pull delivery before HTTP ACK acknowledges it exactly once without duplicating text.
  if (
    pendingBatch &&
    !pendingBatch.settled &&
    delta.operation_id &&
    delta.operation_id === pendingBatch.operationId
  ) {
    acknowledgePendingBatch(pendingBatch, delta.rev)
    emit('synced', {
      draftId: activeDraftId.value,
      draftRev: syncedRev.value,
      content: lastSyncedMarkdown,
    })
    if (sendableUpdates(editorView.state).length > 0) {
      scheduleDeltaPush()
    }
    return true
  }

  const remoteChangeSet = spanChangesToChangeSet(syncedDocLength, delta.changes)
  const remoteClientId = `remote:${delta.editor_principal || delta.delegation_id || 'peer'}`
  const remoteUpdate: Update = {
    changes: remoteChangeSet,
    clientID: remoteClientId,
  }
  const tr = receiveUpdates(editorView.state, [remoteUpdate])
  editorView.dispatch(tr)

  syncedRev.value = delta.rev
  syncedDocLength = remoteChangeSet.newLength
  lastSyncedMarkdown = applySpanChangesToText(lastSyncedMarkdown, delta.changes)
  if (delta.operation_id) {
    appliedOperationIds.add(delta.operation_id)
  }
  if (sendableUpdates(editorView.state).length === 0 && !pendingBatch) {
    syncState.value = 'synced'
  }
  emit('remote-delta', delta)
  return true
}

function flushQueuedRemoteDeltas(): void {
  if (queuedRemoteDeltas.length === 0 || isEditorComposing()) {
    return
  }
  const batch = queuedRemoteDeltas
    .splice(0)
    .sort((a, b) => a.rev - b.rev)
  for (const delta of batch) {
    applySingleRemoteDelta(delta)
  }
}

async function enterHistoryPrunedRecovery(error: unknown): Promise<void> {
  if (!props.collabApi || !activeDraftId.value || !editorView) {
    return
  }
  const epochAtStart = sessionEpoch
  const currentDraftId = activeDraftId.value
  const prunedDetails = extractHistoryPrunedDetails(error)
  const batchAtStart = pendingBatch
  const coveredCount = batchAtStart && !batchAtStart.settled ? batchAtStart.updates.length : 0
  const confirmedBaseMarkdown =
    batchAtStart && !batchAtStart.settled
      ? applySpanChangesToText(lastSyncedMarkdown, batchAtStart.changes)
      : lastSyncedMarkdown
  const pendingOps =
    batchAtStart && !batchAtStart.settled ? [batchAtStart.operationId] : []
  const initialLocalMarkdown = editorView.state.doc.toString()
  const initialHasUncovered = sendableUpdates(editorView.state).length > coveredCount

  const outcome = await recoverFromHistoryPruned({
    api: props.collabApi,
    draftId: currentDraftId,
    baseMarkdown: lastSyncedMarkdown,
    localMarkdown: initialLocalMarkdown,
    pendingOperationIds: pendingOps,
    hasUnsentLocalEdits: initialHasUncovered,
    prunedDetails,
  })
  if (disposed || epochAtStart !== sessionEpoch || activeDraftId.value !== currentDraftId || !editorView) {
    return
  }

  // Re-check live editor state after async receipt lookup so edits typed while
  // receipts were being checked are NEVER silently dropped.
  const currentSendableCount = sendableUpdates(editorView.state).length
  const liveLocal = editorView.state.doc.toString()
  const hasUncoveredEditsNow = currentSendableCount > coveredCount
  const confirmedOp =
    batchAtStart !== null &&
    outcome.confirmedOperationIds.includes(batchAtStart.operationId)

  if (confirmedOp && pendingBatch === batchAtStart) {
    batchAtStart.settled = true
    appliedOperationIds.add(batchAtStart.operationId)
    pendingBatch = null
  }

  if (
    (outcome.kind === 'receipt_confirmed' || outcome.kind === 'already_converged') &&
    !hasUncoveredEditsNow &&
    (outcome.kind === 'receipt_confirmed' ? liveLocal === initialLocalMarkdown : liveLocal === outcome.authoritativeMarkdown)
  ) {
    recoveryOutcome.value = null
    resetEditorDocument(outcome.authoritativeMarkdown, outcome.authoritativeRev)
    syncState.value = 'synced'
    statusNote.value =
      outcome.kind === 'receipt_confirmed'
        ? '已核实服务端回执并同步最新修订，零重复插入。'
        : '草稿已与服务端最新修订一致。'
    emit('recovery-resolved', {
      mode: 'receipt',
      content: outcome.authoritativeMarkdown,
      draftRev: outcome.authoritativeRev,
    })
    emit('synced', {
      draftId: currentDraftId,
      draftRev: outcome.authoritativeRev,
      content: outcome.authoritativeMarkdown,
    })
    return
  }

  // Preserve uncovered suffix edits (using confirmedBaseMarkdown when the earlier
  // batch was confirmed by receipt so that earlier batch is never duplicated).
  const mergeBase = confirmedOp ? confirmedBaseMarkdown : lastSyncedMarkdown
  const merge = threeWayMergeMarkdown(mergeBase, liveLocal, outcome.authoritativeMarkdown)
  const threeWayOutcome: Extract<HistoryPrunedRecoveryOutcome, { kind: 'three_way_merge_required' }> = {
    kind: 'three_way_merge_required',
    draftId: currentDraftId,
    baseMarkdown: mergeBase,
    localMarkdown: liveLocal,
    authoritativeMarkdown: outcome.authoritativeMarkdown,
    authoritativeRev: outcome.authoritativeRev,
    mergedMarkdown: merge.merged,
    hasConflict: merge.hasConflict,
    confirmedOperationIds: outcome.confirmedOperationIds,
    unconfirmedOperationIds:
      outcome.kind === 'three_way_merge_required' ? outcome.unconfirmedOperationIds : [],
  }

  recoveryOutcome.value = threeWayOutcome
  recoverySnapshotAvailable.value = true
  recoveryFetchError.value = ''
  syncState.value = 'recovery'
  statusNote.value = '服务端增量日志已裁剪，请核对三方快照并选择恢复方案（绝不丢弃你的输入）。'
  emit('recovery-required', threeWayOutcome)
}

async function pullRemoteDeltas(): Promise<void> {
  if (disposed || pulling || !props.collabApi || !activeDraftId.value || !editorView) {
    return
  }
  pulling = true
  const epochAtStart = sessionEpoch
  const currentDraftId = activeDraftId.value
  try {
    const resp = await props.collabApi.listDeltas(currentDraftId, syncedRev.value)
    if (disposed || epochAtStart !== sessionEpoch || activeDraftId.value !== currentDraftId) {
      return
    }
    const sorted = [...(resp.deltas ?? [])].sort((a, b) => a.rev - b.rev)
    for (const delta of sorted) {
      applySingleRemoteDelta(delta)
    }
  } catch (error) {
    if (disposed || epochAtStart !== sessionEpoch) {
      return
    }
    if (isHistoryPrunedError(error)) {
      await enterHistoryPrunedRecovery(error)
    } else {
      syncState.value = 'error'
      statusNote.value = error instanceof Error ? error.message : '拉取远端增量失败'
    }
  } finally {
    pulling = false
  }
}

async function runFlushLocalDeltas(): Promise<void> {
  if (
    disposed ||
    !props.collabApi ||
    !editorView ||
    props.disabled ||
    recoveryOutcome.value !== null
  ) {
    return
  }

  const epochAtStart = sessionEpoch

  // Lazy draft creation when normal workspace starts editing an entity with no existing draft.
  if (!activeDraftId.value) {
    if (!props.autoCreateDraft) {
      return
    }
    const updates = sendableUpdates(editorView.state)
    if (updates.length === 0) {
      return
    }
    syncState.value = 'syncing'
    const currentDoc = editorView.state.doc.toString()
    const opId = nextOperationId()
    try {
      const resp = await props.collabApi.putDraftCAS(
        { entityId: props.entityId },
        {
          expected_rev: 0,
          content_markdown: currentDoc,
          summary: props.summary,
          operation_id: opId,
        },
      )
      if (disposed || epochAtStart !== sessionEpoch || !editorView) {
        return
      }
      if (resp && typeof resp.draft_id === 'string' && resp.draft_id.trim() !== '') {
        activeDraftId.value = resp.draft_id
        appliedOperationIds.add(opId)
        const ackUpdates: Update[] = updates.map((u) => ({
          changes: u.changes,
          clientID: u.clientID,
        }))
        editorView.dispatch(receiveUpdates(editorView.state, ackUpdates))
        syncedRev.value = resp.draft_rev
        syncedDocLength = normalizeLineEndings(resp.content_markdown).length
        lastSyncedMarkdown = normalizeLineEndings(resp.content_markdown)
        syncState.value = sendableUpdates(editorView.state).length > 0 ? 'dirty' : 'synced'
        statusNote.value = ''
        connectSocketIfNeeded()
        emit('draft-created', {
          draftId: resp.draft_id,
          draftRev: resp.draft_rev,
          content: lastSyncedMarkdown,
        })
        emit('synced', {
          draftId: resp.draft_id,
          draftRev: resp.draft_rev,
          content: lastSyncedMarkdown,
        })
        if (sendableUpdates(editorView.state).length > 0) {
          scheduleDeltaPush()
        }
      }
    } catch {
      // Keep local edits intact so legacy fallback remains usable when collab API is unreachable.
      if (!disposed && epochAtStart === sessionEpoch) {
        syncState.value = 'dirty'
      }
    }
    return
  }

  const currentDraftId = activeDraftId.value
  let batch = pendingBatch

  if (batch && batch.settled) {
    pendingBatch = null
    batch = null
  }

  if (!batch) {
    const updates = sendableUpdates(editorView.state)
    if (updates.length === 0) {
      return
    }
    let composed = updates[0].changes
    for (let i = 1; i < updates.length; i += 1) {
      composed = composed.compose(updates[i].changes)
    }
    const spanChanges = changeSetToSpanChanges(composed)
    if (spanChanges.length === 0) {
      return
    }
    batch = {
      operationId: nextOperationId(),
      expectedRev: syncedRev.value,
      changes: spanChanges,
      summary: props.summary,
      updates: [...updates],
      composedChanges: composed,
      settled: false,
      inFlight: false,
    }
    pendingBatch = batch
  }

  batch.inFlight = true
  syncState.value = 'syncing'

  try {
    const resp = await props.collabApi.submitDelta(currentDraftId, {
      expected_rev: batch.expectedRev,
      changes: batch.changes,
      operation_id: batch.operationId,
      summary: batch.summary,
    })
    batch.inFlight = false
    if (
      disposed ||
      epochAtStart !== sessionEpoch ||
      activeDraftId.value !== currentDraftId ||
      !editorView
    ) {
      return
    }

    // If WS/pull already settled this operation before the delayed HTTP ACK arrived,
    // do NOT re-apply or roll back syncedRev / lastSyncedMarkdown!
    if (!batch.settled && !appliedOperationIds.has(batch.operationId)) {
      acknowledgePendingBatch(batch, resp.draft_rev, resp.content_markdown)
      emit('synced', {
        draftId: currentDraftId,
        draftRev: syncedRev.value,
        content: lastSyncedMarkdown,
      })
    } else if (pendingBatch === batch) {
      pendingBatch = null
    }

    if (sendableUpdates(editorView.state).length > 0) {
      scheduleDeltaPush()
    }
  } catch (error) {
    batch.inFlight = false
    if (disposed || epochAtStart !== sessionEpoch) {
      return
    }
    if (isStaleDraftRevisionError(error)) {
      // Server rejected expected_rev (did not commit this op); clear pendingBatch so
      // after rebasing onto the newer rev we build a fresh payload under a fresh opId.
      if (pendingBatch === batch && !batch.settled) {
        pendingBatch = null
      }
      const revBefore = syncedRev.value
      const details = extractStaleDraftRevisionDetails(error)
      if (details?.missing_deltas && details.missing_deltas.length > 0) {
        const sorted = [...details.missing_deltas].sort((a, b) => a.rev - b.rev)
        for (const delta of sorted) {
          applySingleRemoteDelta(delta)
        }
        if (syncedRev.value > revBefore) {
          await runFlushLocalDeltas()
        } else if (isEditorComposing()) {
          // Missing deltas were buffered by active IME composition: defer retry until drain.
          retryFlushAfterImeDrain = true
        }
        return
      }
      await pullRemoteDeltas()
      if (recoveryOutcome.value === null && syncedRev.value > revBefore) {
        await runFlushLocalDeltas()
      }
      return
    }
    if (isHistoryPrunedError(error)) {
      await enterHistoryPrunedRecovery(error)
      return
    }
    // Keep immutable pendingBatch intact on network/unknown error so retries carry the
    // exact same payload+operation_id and 410 recovery can verify via /receipts/{opId}.
    syncState.value = 'error'
    statusNote.value = error instanceof Error ? error.message : '保存草稿增量失败'
  }
}

async function flushLocalDeltas(): Promise<void> {
  if (inFlightPushPromise) {
    await inFlightPushPromise
    return
  }
  const promise = runFlushLocalDeltas().finally(() => {
    if (inFlightPushPromise === promise) {
      inFlightPushPromise = null
    }
  })
  inFlightPushPromise = promise
  await promise
}

async function handleWsFrame(frame: DraftCollabFrame): Promise<void> {
  if (disposed || !activeDraftId.value || frame.draft_id !== activeDraftId.value) {
    return
  }
  if (frame.kind === 'draft_deleted') {
    statusNote.value = '草稿已在服务端被删除或发布。'
    return
  }
  if (frame.kind !== 'draft_updated') {
    return
  }
  if (frame.operation_id && appliedOperationIds.has(frame.operation_id)) {
    return
  }
  if (frame.draft_rev <= syncedRev.value) {
    return
  }

  const isOwnPending =
    pendingBatch !== null &&
    !pendingBatch.settled &&
    typeof frame.operation_id === 'string' &&
    frame.operation_id === pendingBatch.operationId

  const hasDirtyLocal = editorView ? sendableUpdates(editorView.state).length > 0 : false
  if (
    (isOwnPending || !hasDirtyLocal) &&
    frame.draft_rev === syncedRev.value + 1 &&
    Array.isArray(frame.changes) &&
    frame.changes.length > 0
  ) {
    applySingleRemoteDelta({
      draft_id: frame.draft_id,
      rev: frame.draft_rev,
      base_rev: syncedRev.value,
      changes: frame.changes,
      editor_principal: frame.editor_principal || frame.last_editor_principal,
      delegation_id: frame.delegation_id,
      operation_id: frame.operation_id,
      created_at: frame.updated_at,
    })
    return
  }

  // When local has dirty edits or frame skipped revisions, pull contiguous deltas
  // to safely rebase via @codemirror/collab (or trigger 410 recovery).
  await pullRemoteDeltas()
}

async function resolveRecovery(mode: 'merge' | 'local' | 'server'): Promise<void> {
  const outcome = recoveryOutcome.value
  if (!outcome || !editorView || !recoverySnapshotAvailable.value) {
    return
  }
  const epochAtStart = sessionEpoch
  const currentDraftId = activeDraftId.value
  const currentLocal = editorView.state.doc.toString()
  const chosenContent =
    mode === 'merge'
      ? threeWayMergeMarkdown(
          outcome.baseMarkdown,
          currentLocal,
          outcome.authoritativeMarkdown,
        ).merged
      : mode === 'local'
        ? currentLocal
        : outcome.authoritativeMarkdown

  if (mode === 'server') {
    recoveryOutcome.value = null
    recoverySnapshotAvailable.value = true
    recoveryFetchError.value = ''
    resetEditorDocument(outcome.authoritativeMarkdown, outcome.authoritativeRev)
    syncState.value = 'synced'
    statusNote.value = '已采用服务端最新修订。'
    emit('recovery-resolved', {
      mode: 'server',
      content: outcome.authoritativeMarkdown,
      draftRev: outcome.authoritativeRev,
    })
    return
  }

  if (props.collabApi && currentDraftId) {
    try {
      const resp = await props.collabApi.putDraftCAS(
        { draftId: currentDraftId, entityId: props.entityId },
        {
          expected_rev: outcome.authoritativeRev,
          content_markdown: chosenContent,
          summary: props.summary,
          operation_id: nextOperationId(),
        },
      )
      if (disposed || epochAtStart !== sessionEpoch || activeDraftId.value !== currentDraftId) {
        return
      }
      recoveryOutcome.value = null
      recoverySnapshotAvailable.value = true
      recoveryFetchError.value = ''
      resetEditorDocument(resp.content_markdown, resp.draft_rev)
      syncState.value = 'synced'
      statusNote.value =
        mode === 'merge' ? '已应用三方合并并同步到服务端。' : '已用本地草稿覆盖并同步到服务端。'
      emit('recovery-resolved', {
        mode,
        content: normalizeLineEndings(resp.content_markdown),
        draftRev: resp.draft_rev,
      })
      return
    } catch (error) {
      if (disposed || epochAtStart !== sessionEpoch || activeDraftId.value !== currentDraftId) {
        return
      }
      if (isStaleDraftRevisionError(error)) {
        // Refresh the recovery snapshot against the latest server rev while preserving user edits.
        const details = extractStaleDraftRevisionDetails(error)
        const targetRev = details?.current_rev ?? outcome.authoritativeRev + 1
        const liveLocalAfter = editorView?.state.doc.toString() ?? currentLocal
        try {
          const latest = await props.collabApi.getDraftById(currentDraftId)
          if (disposed || epochAtStart !== sessionEpoch || activeDraftId.value !== currentDraftId) {
            return
          }
          if (latest && typeof latest.content_markdown === 'string') {
            const latestRev =
              typeof latest.draft_rev === 'number' ? latest.draft_rev : targetRev
            const latestServerText = normalizeLineEndings(latest.content_markdown)
            const refreshedMerge = threeWayMergeMarkdown(
              outcome.baseMarkdown,
              liveLocalAfter,
              latestServerText,
            )
            recoverySnapshotAvailable.value = true
            recoveryFetchError.value = ''
            recoveryOutcome.value = {
              ...outcome,
              localMarkdown: liveLocalAfter,
              authoritativeMarkdown: latestServerText,
              authoritativeRev: latestRev,
              mergedMarkdown: refreshedMerge.merged,
              hasConflict: refreshedMerge.hasConflict,
            }
            statusNote.value = `服务端草稿已推进至 rev ${latestRev}，已刷新对比预览，请重新确认。`
            return
          }
          throw new Error('服务端未返回最新修订正文')
        } catch (fetchErr) {
          if (disposed || epochAtStart !== sessionEpoch || activeDraftId.value !== currentDraftId) {
            return
          }
          // Never label rev 300 Markdown as rev 301: mark snapshot unavailable and gate actions.
          recoverySnapshotAvailable.value = false
          recoveryFetchError.value =
            fetchErr instanceof Error
              ? fetchErr.message
              : '拉取服务端最新修订失败，请重试拉取。'
          recoveryOutcome.value = {
            ...outcome,
            localMarkdown: liveLocalAfter,
            authoritativeMarkdown: '',
            authoritativeRev: targetRev,
            mergedMarkdown: '',
            hasConflict: true,
          }
          statusNote.value = `服务端草稿已推进至 rev ${targetRev}，但拉取最新正文失败；请重试拉取后再恢复。`
          return
        }
      }
      statusNote.value = error instanceof Error ? error.message : '提交恢复结果失败，你的本地修改已保留。'
      return
    }
  }

  recoveryOutcome.value = null
  recoverySnapshotAvailable.value = true
  recoveryFetchError.value = ''
  resetEditorDocument(chosenContent, outcome.authoritativeRev)
  syncState.value = 'synced'
  emit('recovery-resolved', {
    mode,
    content: chosenContent,
    draftRev: outcome.authoritativeRev,
  })
}

async function retryRecoverySnapshotFetch(): Promise<void> {
  const outcome = recoveryOutcome.value
  if (!outcome || !props.collabApi || !activeDraftId.value || retryingRecoveryFetch.value) {
    return
  }
  const epochAtStart = sessionEpoch
  const currentDraftId = activeDraftId.value
  retryingRecoveryFetch.value = true
  try {
    const latest = await props.collabApi.getDraftById(currentDraftId)
    if (disposed || epochAtStart !== sessionEpoch || activeDraftId.value !== currentDraftId) {
      return
    }
    if (latest && typeof latest.content_markdown === 'string') {
      const latestRev =
        typeof latest.draft_rev === 'number' ? latest.draft_rev : outcome.authoritativeRev
      const latestServerText = normalizeLineEndings(latest.content_markdown)
      const liveLocalAfter = editorView?.state.doc.toString() ?? outcome.localMarkdown
      const refreshedMerge = threeWayMergeMarkdown(
        outcome.baseMarkdown,
        liveLocalAfter,
        latestServerText,
      )
      recoverySnapshotAvailable.value = true
      recoveryFetchError.value = ''
      recoveryOutcome.value = {
        ...outcome,
        localMarkdown: liveLocalAfter,
        authoritativeMarkdown: latestServerText,
        authoritativeRev: latestRev,
        mergedMarkdown: refreshedMerge.merged,
        hasConflict: refreshedMerge.hasConflict,
      }
      statusNote.value = `已拉取最新修订 rev ${latestRev}，请核对后选择恢复方式。`
    }
  } catch (fetchErr) {
    if (!disposed && epochAtStart === sessionEpoch && activeDraftId.value === currentDraftId) {
      recoverySnapshotAvailable.value = false
      recoveryFetchError.value =
        fetchErr instanceof Error ? fetchErr.message : '拉取服务端最新修订失败，请重试。'
    }
  } finally {
    retryingRecoveryFetch.value = false
  }
}

async function retryConflictSnapshotFetch(): Promise<void> {
  const conflict = stalePublishConflict.value
  if (!conflict || !props.collabApi || retryingConflictFetch.value) {
    return
  }
  const epochAtStart = sessionEpoch
  const currentDraftId = conflict.draftId
  retryingConflictFetch.value = true
  try {
    const latest = await props.collabApi.getDraftById(currentDraftId)
    if (disposed || epochAtStart !== sessionEpoch || activeDraftId.value !== currentDraftId) {
      return
    }
    if (latest && typeof latest.content_markdown === 'string') {
      stalePublishConflict.value = {
        ...conflict,
        currentDraftRev: latest.draft_rev,
        latestContentMarkdown: normalizeLineEndings(latest.content_markdown),
        snapshotAvailable: true,
        fetchError: undefined,
        latestEditorPrincipal: latest.last_editor_principal,
        latestSummary: latest.summary,
      }
      statusNote.value = `已拉取最新修订 rev ${latest.draft_rev}，请核对差异后确认。`
    }
  } catch (error) {
    if (!disposed && epochAtStart === sessionEpoch && stalePublishConflict.value) {
      stalePublishConflict.value = {
        ...stalePublishConflict.value,
        snapshotAvailable: false,
        latestContentMarkdown: null,
        fetchError: error instanceof Error ? error.message : '拉取服务端最新修订失败，请重试。',
      }
    }
  } finally {
    retryingConflictFetch.value = false
  }
}

async function publishDraftDualCAS(
  options: { summary?: string; retractLinks?: RetractLinkSpec[] } = {},
): Promise<DualCASPublishResult> {
  if (!props.collabApi) {
    throw new Error('草稿协同接口未初始化，无法执行双版本 CAS 发布')
  }
  if (stalePublishConflict.value !== null) {
    return { ok: false, conflict: stalePublishConflict.value }
  }
  const epochAtStart = sessionEpoch
  const docVersionAtClick = props.documentVersion
  publishing.value = true
  try {
    // Cancel pending debounce and flush/await acknowledgement of the exact displayed
    // snapshot before publishing — never publish a stale prior revision!
    if (pushTimer !== null) {
      globalThis.clearTimeout(pushTimer)
      pushTimer = null
    }
    for (let attempt = 0; attempt < 4; attempt += 1) {
      if (inFlightPushPromise) {
        await inFlightPushPromise
      }
      if (disposed || epochAtStart !== sessionEpoch || !editorView) {
        throw new Error('草稿上下文已切换，发布已取消')
      }
      const hasPending =
        sendableUpdates(editorView.state).length > 0 ||
        (pendingBatch !== null && !pendingBatch.settled)
      if (!hasPending) {
        break
      }
      await flushLocalDeltas()
      if (disposed || epochAtStart !== sessionEpoch || !editorView) {
        throw new Error('草稿上下文已切换，发布已取消')
      }
      if (recoveryOutcome.value !== null || syncState.value === 'error') {
        throw new Error('最新修改尚未同步到服务端，已阻止发布旧版本')
      }
    }

    if (disposed || epochAtStart !== sessionEpoch || !editorView) {
      throw new Error('草稿上下文已切换，发布已取消')
    }
    if (!activeDraftId.value) {
      throw new Error('草稿尚未创建，无法执行双版本 CAS 发布')
    }
    const stillUnsynced =
      sendableUpdates(editorView.state).length > 0 ||
      (pendingBatch !== null && !pendingBatch.settled) ||
      editorView.state.doc.toString() !== lastSyncedMarkdown
    if (stillUnsynced) {
      throw new Error('存在未同步的本地修改，已阻止发布旧版本')
    }

    const currentDraftId = activeDraftId.value
    const result = await publishDraftWithDualCAS(props.collabApi, {
      entityId: props.entityId,
      draftId: currentDraftId,
      expectedDraftRev: syncedRev.value,
      expectedDocumentVersion: docVersionAtClick,
      localContentMarkdown: lastSyncedMarkdown,
      summary: options.summary ?? props.summary,
      retractLinks: options.retractLinks,
    })
    if (disposed || epochAtStart !== sessionEpoch || activeDraftId.value !== currentDraftId) {
      return result
    }
    if (result.ok) {
      stalePublishConflict.value = null
      statusNote.value = '已通过双版本 CAS 安全发布。'
      emit('published', result.response)
    } else {
      stalePublishConflict.value = result.conflict
      statusNote.value = result.conflict.snapshotAvailable
        ? `草稿已更新至 rev ${result.conflict.currentDraftRev}，请核对差异后重新确认发布。`
        : `草稿已更新至 rev ${result.conflict.currentDraftRev}，但未能拉取最新正文；请先重新拉取并核对后再发布。`
      emit('publish-conflict', result.conflict)
    }
    return result
  } finally {
    publishing.value = false
  }
}

function acceptLatestForRepublish(): void {
  const conflict = stalePublishConflict.value
  if (!conflict || !conflict.snapshotAvailable || conflict.latestContentMarkdown === null) {
    return
  }
  stalePublishConflict.value = null
  resetEditorDocument(conflict.latestContentMarkdown, conflict.currentDraftRev)
  syncState.value = 'synced'
  statusNote.value = `已同步至最新修订 rev ${conflict.currentDraftRev}，请确认无误后再次点击发布。`
}

function dismissStalePublishConflict(): void {
  stalePublishConflict.value = null
}

async function copyDraftId(): Promise<void> {
  if (!activeDraftId.value) {
    return
  }
  try {
    if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(activeDraftId.value)
    }
    copiedDraftId.value = true
    if (copyTimer !== null) {
      globalThis.clearTimeout(copyTimer)
    }
    copyTimer = globalThis.setTimeout(() => {
      copiedDraftId.value = false
      copyTimer = null
    }, 1500)
  } catch {
    copiedDraftId.value = false
  }
}

function undoLocal(): boolean {
  if (!editorView || props.disabled) {
    return false
  }
  return undo(editorView)
}

function redoLocal(): boolean {
  if (!editorView || props.disabled) {
    return false
  }
  return redo(editorView)
}

function getSelection(): { start: number; end: number } {
  if (editorView) {
    const sel = editorView.state.selection.main
    return { start: sel.from, end: sel.to }
  }
  const el = compatTextareaRef.value
  const start = typeof el?.selectionStart === 'number' ? el.selectionStart : 0
  const end = typeof el?.selectionEnd === 'number' ? el.selectionEnd : start
  return { start, end }
}

function setSelection(start: number, end = start): void {
  if (!editorView) {
    return
  }
  const len = editorView.state.doc.length
  const anchor = Math.max(0, Math.min(start, len))
  const head = Math.max(0, Math.min(end, len))
  editorView.dispatch({
    selection: { anchor, head },
  })
  syncCompatTextarea(editorView.state.doc.toString(), anchor, head)
}

function getCaretCoords(pos?: number): { top: number; left: number } | null {
  if (!editorView) {
    return null
  }
  if (typeof Range === 'undefined' || typeof Range.prototype.getClientRects !== 'function') {
    return null
  }
  const targetPos =
    typeof pos === 'number'
      ? Math.max(0, Math.min(pos, editorView.state.doc.length))
      : editorView.state.selection.main.head
  try {
    const coords = editorView.coordsAtPos(targetPos)
    if (coords && (coords.top !== 0 || coords.left !== 0 || coords.bottom !== 0)) {
      return { top: coords.bottom + 4, left: coords.left }
    }
  } catch {
    // Fall back to DOM rect when layout measurement is unavailable in jsdom.
  }
  return null
}

function replaceRangeLocal(from: number, to: number, insert: string, cursorPos?: number): boolean {
  if (!editorView || props.disabled) {
    return false
  }
  const len = editorView.state.doc.length
  const clampedFrom = Math.max(0, Math.min(from, len))
  const clampedTo = Math.max(clampedFrom, Math.min(to, len))
  const normalized = normalizeLineEndings(insert)
  const nextHead =
    typeof cursorPos === 'number'
      ? Math.max(0, Math.min(cursorPos, len - (clampedTo - clampedFrom) + normalized.length))
      : clampedFrom + normalized.length
  editorView.dispatch({
    changes: { from: clampedFrom, to: clampedTo, insert: normalized },
    selection: { anchor: nextHead, head: nextHead },
    userEvent: 'input',
  })
  return true
}

function handleCompatTextareaInput(event: Event): void {
  if (suppressTextareaEmit || props.disabled) {
    return
  }
  const el = event.target as HTMLTextAreaElement | null
  const nextVal = normalizeLineEndings(el?.value ?? '')
  if (editorView) {
    const current = editorView.state.doc.toString()
    if (current !== nextVal) {
      const selStart = typeof el?.selectionStart === 'number' ? el.selectionStart : nextVal.length
      const selEnd = typeof el?.selectionEnd === 'number' ? el.selectionEnd : selStart
      const clampedStart = Math.max(0, Math.min(selStart, nextVal.length))
      const clampedEnd = Math.max(clampedStart, Math.min(selEnd, nextVal.length))
      fromCompatTextarea = true
      try {
        editorView.dispatch({
          changes: { from: 0, to: current.length, insert: nextVal },
          selection: { anchor: clampedStart, head: clampedEnd },
          annotations: [isolateHistory.of('full')],
        })
      } finally {
        fromCompatTextarea = false
      }
    }
  }
  emit('input', event)
}

function clearReconnectTimer(): void {
  if (wsReconnectTimer !== null) {
    globalThis.clearTimeout(wsReconnectTimer)
    wsReconnectTimer = null
  }
}

function scheduleSocketReconnect(expectedEpoch: number, expectedDraftId: string): void {
  if (
    disposed ||
    expectedEpoch !== sessionEpoch ||
    activeDraftId.value !== expectedDraftId ||
    !props.enableWs ||
    !props.collabApi?.connectDraftSocket
  ) {
    return
  }
  clearReconnectTimer()
  const delay = Math.min(
    WS_RECONNECT_MAX_DELAY_MS,
    WS_RECONNECT_BASE_DELAY_MS * 2 ** Math.min(wsReconnectAttempt, 10),
  )
  wsReconnectAttempt += 1
  wsReconnectTimer = globalThis.setTimeout(() => {
    wsReconnectTimer = null
    if (disposed || expectedEpoch !== sessionEpoch || activeDraftId.value !== expectedDraftId) {
      return
    }
    connectSocketIfNeeded()
  }, delay)
}

function connectSocketIfNeeded(): void {
  teardownSocket()
  if (
    disposed ||
    !props.enableWs ||
    !props.collabApi?.connectDraftSocket ||
    !activeDraftId.value
  ) {
    return
  }
  const epochAtConnect = sessionEpoch
  const draftIdAtConnect = activeDraftId.value
  wsHandle = props.collabApi.connectDraftSocket(draftIdAtConnect, {
    webSocketCtor: props.wsFactory,
    onOpen: () => {
      if (disposed || epochAtConnect !== sessionEpoch || activeDraftId.value !== draftIdAtConnect) {
        return
      }
      wsReconnectAttempt = 0
      void (async () => {
        await pullRemoteDeltas()
        if (
          disposed ||
          epochAtConnect !== sessionEpoch ||
          activeDraftId.value !== draftIdAtConnect ||
          recoveryOutcome.value !== null ||
          !editorView
        ) {
          return
        }
        if (sendableUpdates(editorView.state).length > 0 || pendingBatch !== null) {
          await flushLocalDeltas()
        }
      })()
    },
    onFrame: (frame) => {
      if (disposed || epochAtConnect !== sessionEpoch) {
        return
      }
      void handleWsFrame(frame)
    },
    onClose: () => {
      if (disposed || epochAtConnect !== sessionEpoch || activeDraftId.value !== draftIdAtConnect) {
        return
      }
      wsHandle = null
      scheduleSocketReconnect(epochAtConnect, draftIdAtConnect)
    },
  })
}

function teardownSocket(): void {
  clearReconnectTimer()
  if (wsHandle) {
    wsHandle.close()
    wsHandle = null
  }
}

function clearTimers(): void {
  clearReconnectTimer()
  if (pushTimer !== null) {
    globalThis.clearTimeout(pushTimer)
    pushTimer = null
  }
  if (copyTimer !== null) {
    globalThis.clearTimeout(copyTimer)
    copyTimer = null
  }
}

// Keep context/draft switch watcher BEFORE modelValue watcher so switching drafts or
// hydrating an initial server draft resets collab state cleanly without emitting a local delta.
watch(
  () => [props.entityId, props.draftId, props.draftRev] as const,
  ([nextEntity, nextDraftId, nextRev], [prevEntity, prevDraftId]) => {
    // When this component lazily creates a draft and emits `draft-created`, the parent
    // echoes that already-adopted draftId back via prop. Treat it as the SAME session so
    // pending CodeMirror updates entered while the create PUT was in-flight are preserved!
    if (
      nextEntity === prevEntity &&
      nextDraftId !== '' &&
      nextDraftId === activeDraftId.value
    ) {
      if (
        nextRev > syncedRev.value &&
        sendableUpdates(editorView?.state ?? EditorState.create()).length === 0 &&
        !pendingBatch
      ) {
        syncedRev.value = nextRev
      }
      return
    }
    if (nextEntity !== prevEntity || nextDraftId !== prevDraftId) {
      sessionEpoch += 1
      wsReconnectAttempt = 0
      clearTimers()
      activeDraftId.value = nextDraftId
      recoveryOutcome.value = null
      recoverySnapshotAvailable.value = true
      recoveryFetchError.value = ''
      stalePublishConflict.value = null
      appliedOperationIds.clear()
      resetEditorDocument(props.modelValue, nextRev)
      syncState.value = nextDraftId ? 'synced' : 'idle'
      statusNote.value = ''
      connectSocketIfNeeded()
    } else if (
      nextRev > syncedRev.value &&
      sendableUpdates(editorView?.state ?? EditorState.create()).length === 0 &&
      !pendingBatch
    ) {
      syncedRev.value = nextRev
    }
  },
)

watch(
  () => props.modelValue,
  (next) => {
    if (suppressModelWatch || !editorView || props.disabled) {
      return
    }
    const normalized = normalizeLineEndings(next)
    const current = editorView.state.doc.toString()
    if (current !== normalized) {
      // Compute minimal prefix/suffix diff so parent-driven insertions (e.g. InsertObjectPopover)
      // dispatch as local transactions, record in local Undo, and autosave via /deltas!
      let prefix = 0
      const minLen = Math.min(current.length, normalized.length)
      while (prefix < minLen && current.charCodeAt(prefix) === normalized.charCodeAt(prefix)) {
        prefix += 1
      }
      let currentEnd = current.length
      let nextEnd = normalized.length
      while (
        currentEnd > prefix &&
        nextEnd > prefix &&
        current.charCodeAt(currentEnd - 1) === normalized.charCodeAt(nextEnd - 1)
      ) {
        currentEnd -= 1
        nextEnd -= 1
      }
      const inserted = normalized.slice(prefix, nextEnd)
      const nextCaret = prefix + inserted.length
      editorView.dispatch({
        changes: { from: prefix, to: currentEnd, insert: inserted },
        selection: { anchor: nextCaret, head: nextCaret },
        userEvent: 'input',
      })
      syncCompatTextarea(normalized, nextCaret, nextCaret)
    }
  },
)

watch(
  () => props.disabled,
  (nextDisabled) => {
    if (!editorView) {
      return
    }
    editorView.dispatch({
      effects: [
        editableCompartment.reconfigure(EditorView.editable.of(!nextDisabled)),
        readOnlyCompartment.reconfigure(EditorState.readOnly.of(nextDisabled)),
      ],
    })
  },
)

watch(
  () => props.extraExtensions,
  (nextExtensions) => {
    if (!editorView) {
      return
    }
    editorView.dispatch({
      effects: extraExtensionsCompartment.reconfigure(nextExtensions),
    })
  },
)

watch(
  () => props.capsuleRegistry,
  () => {
    if (!editorView || viewMode.value !== 'rendered') {
      return
    }
    viewModeController.reconfigure(editorView, 'rendered', buildRenderedExtensions())
  },
)

onMounted(() => {
  disposed = false
  const initialDoc = normalizeLineEndings(props.modelValue)
  syncedDocLength = initialDoc.length
  lastSyncedMarkdown = initialDoc
  liveDocText.value = initialDoc
  if (cmHostRef.value) {
    editorView = new EditorView({
      state: EditorState.create({
        doc: initialDoc,
        extensions: buildExtensions(syncedRev.value),
      }),
      parent: cmHostRef.value,
    })
    updateHistoryFlags(editorView.state)
  }
  syncCompatTextarea(initialDoc)
  emit('textarea-el', compatTextareaRef.value)
  connectSocketIfNeeded()
})

onBeforeUnmount(() => {
  disposed = true
  sessionEpoch += 1
  clearTimers()
  teardownSocket()
  emit('textarea-el', null)
  if (editorView) {
    editorView.destroy()
    editorView = null
  }
})

defineExpose({
  getView: () => editorView,
  getTextareaElement: () => compatTextareaRef.value,
  getSyncedRev: () => syncedRev.value,
  getDraftId: () => activeDraftId.value,
  getContent: () => editorView?.state.doc.toString() ?? props.modelValue,
  getSelection,
  setSelection,
  getCaretCoords,
  replaceRangeLocal,
  canUndo,
  canRedo,
  viewMode,
  setViewMode,
  toggleViewMode,
  undoLocal,
  redoLocal,
  applyRemoteDelta: applySingleRemoteDelta,
  pullRemoteDeltas,
  flushLocalDeltas,
  publishDraftDualCAS,
  handleWsFrame,
  focus: () => {
    editorView?.focus()
  },
})
</script>

<template>
  <div
    class="cm6-draft-editor"
    :class="{ 'is-disabled': disabled, 'has-syntax-errors': hasSyntaxErrors }"
    data-testid="cm6-draft-editor"
  >
    <div
      v-if="showStatusBar"
      class="cm6-status-bar"
      data-testid="draft-collab-status-bar"
    >
      <div class="cm6-status-bar__identity">
        <template v-if="activeDraftId">
          <span class="cm6-draft-id" data-testid="draft-id-label">{{ activeDraftId }}</span>
          <button
            type="button"
            class="cm6-copy-btn"
            data-testid="copy-draft-id-button"
            :aria-label="`复制草稿编号 ${activeDraftId}`"
            @click="copyDraftId"
          >
            {{ copiedDraftId ? '已复制' : '复制 ID' }}
          </button>
          <span class="cm6-rev-badge" data-testid="draft-rev-badge">rev {{ syncedRev }}</span>
        </template>
      </div>
      <div class="cm6-status-bar__state">
        <button
          type="button"
          class="cm6-mode-toggle-btn"
          :class="{ 'is-source': viewMode === 'source' }"
          :aria-pressed="viewMode === 'source'"
          data-testid="cm6-view-mode-toggle"
          @mousedown.prevent
          @click="toggleViewMode"
        >
          {{ viewMode === 'rendered' ? '渲染视图 · 切至源码' : '源码视图 · 切至渲染' }}
        </button>
        <template v-if="activeDraftId">
          <span
            class="cm6-sync-pill"
            :data-state="syncState"
            data-testid="draft-sync-status"
          >
            {{ syncStatusLabel }}
          </span>
          <button
            v-if="canPublish && collabApi"
            type="button"
            class="cm6-publish-btn"
            data-testid="dual-cas-publish-button"
            :disabled="publishButtonDisabled"
            @click="publishDraftDualCAS()"
          >
            {{ publishing ? '发布中…' : '发布草稿' }}
          </button>
        </template>
      </div>
    </div>

    <div
      v-if="recoveryOutcome"
      class="cm6-recovery-banner"
      role="alert"
      data-testid="history-pruned-recovery-banner"
    >
      <div class="cm6-recovery-banner__head">
        <strong>增量历史已裁剪（410）· 三方合并恢复</strong>
        <span>服务端最新修订 rev {{ recoveryOutcome.authoritativeRev }}</span>
      </div>
      <p
        v-if="!recoverySnapshotAvailable"
        class="cm6-recovery-banner__desc"
        data-testid="recovery-snapshot-unavailable"
      >
        {{
          recoveryFetchError ||
          `未能拉取服务端最新修订 rev ${recoveryOutcome.authoritativeRev} 的正文；你的本地修改已保留，请先重新拉取后再恢复。`
        }}
      </p>
      <p v-else class="cm6-recovery-banner__desc">
        {{
          liveRecoveryMerge?.hasConflict
            ? '检测到本地未同步修改与服务端最新修订存在冲突，请核对三方内容后选择恢复方式（绝不静默丢弃你的输入）：'
            : '已完成无冲突三方合并预览，请确认后同步至服务端：'
        }}
      </p>
      <div
        v-if="recoverySnapshotAvailable"
        class="cm6-recovery-snapshots"
        data-testid="recovery-three-way-snapshots"
      >
        <div class="cm6-recovery-snapshot" data-testid="recovery-snapshot-base">
          <span class="cm6-recovery-snapshot__label">基准版本（Base）</span>
          <pre>{{ recoveryOutcome.baseMarkdown }}</pre>
        </div>
        <div class="cm6-recovery-snapshot" data-testid="recovery-snapshot-local">
          <span class="cm6-recovery-snapshot__label">本地草稿（Local）</span>
          <pre>{{ liveDocText }}</pre>
        </div>
        <div class="cm6-recovery-snapshot" data-testid="recovery-snapshot-server">
          <span class="cm6-recovery-snapshot__label">服务端最新（rev {{ recoveryOutcome.authoritativeRev }}）</span>
          <pre>{{ recoveryOutcome.authoritativeMarkdown }}</pre>
        </div>
        <div
          v-if="liveRecoveryMerge"
          class="cm6-recovery-snapshot cm6-recovery-snapshot--merged"
          data-testid="recovery-snapshot-merged"
        >
          <span class="cm6-recovery-snapshot__label">合并预览</span>
          <pre>{{ liveRecoveryMerge.merged }}</pre>
        </div>
      </div>
      <div class="cm6-recovery-banner__actions">
        <template v-if="recoverySnapshotAvailable">
          <button
            type="button"
            class="cm6-banner-btn cm6-banner-btn--primary"
            data-testid="recovery-apply-merge"
            @click="resolveRecovery('merge')"
          >
            应用三方合并
          </button>
          <button
            type="button"
            class="cm6-banner-btn"
            data-testid="recovery-keep-local"
            @click="resolveRecovery('local')"
          >
            保留本地内容
          </button>
          <button
            type="button"
            class="cm6-banner-btn"
            data-testid="recovery-use-server"
            @click="resolveRecovery('server')"
          >
            采用服务端最新
          </button>
        </template>
        <button
          v-else
          type="button"
          class="cm6-banner-btn cm6-banner-btn--primary"
          data-testid="recovery-retry-fetch"
          :disabled="retryingRecoveryFetch"
          @click="retryRecoverySnapshotFetch"
        >
          {{ retryingRecoveryFetch ? '拉取中…' : '重新拉取最新修订' }}
        </button>
      </div>
    </div>

    <div
      v-if="stalePublishConflict"
      class="cm6-conflict-banner"
      role="alert"
      data-testid="stale-publish-conflict-banner"
    >
      <div class="cm6-conflict-banner__head">
        <strong>发布版本已过期（409 STALE_DRAFT_REVISION）</strong>
        <span>
          你确认的修订：rev {{ stalePublishConflict.expectedDraftRev }} → 服务端最新：rev
          {{ stalePublishConflict.currentDraftRev }}
          <template v-if="stalePublishConflict.latestEditorPrincipal">
            （编辑者：{{ stalePublishConflict.latestEditorPrincipal }}）
          </template>
        </span>
      </div>
      <p
        v-if="!stalePublishConflict.snapshotAvailable"
        class="cm6-recovery-banner__desc"
        data-testid="stale-publish-snapshot-unavailable"
      >
        {{ stalePublishConflict.fetchError || '未能拉取服务端最新草稿内容，必须先成功拉取并核对后才能重新确认发布。' }}
      </p>
      <ul
        v-else-if="stalePublishDiffRows.length > 0"
        class="cm6-conflict-diff"
        data-testid="stale-publish-diff-list"
      >
        <li
          v-for="(row, idx) in stalePublishDiffRows"
          :key="`diff-${idx}`"
          :class="`cm6-conflict-diff--${row.kind}`"
        >
          <span>{{ row.kind === 'added' ? '+' : '−' }}</span>
          <code>{{ row.text }}</code>
        </li>
      </ul>
      <div class="cm6-recovery-banner__actions">
        <button
          v-if="stalePublishConflict.snapshotAvailable"
          type="button"
          class="cm6-banner-btn cm6-banner-btn--primary"
          data-testid="stale-publish-sync-reconfirm"
          @click="acceptLatestForRepublish"
        >
          同步最新修订并重新确认
        </button>
        <button
          v-else
          type="button"
          class="cm6-banner-btn cm6-banner-btn--primary"
          data-testid="stale-publish-retry-fetch"
          :disabled="retryingConflictFetch"
          @click="retryConflictSnapshotFetch"
        >
          {{ retryingConflictFetch ? '拉取中…' : '重新拉取最新修订' }}
        </button>
        <button
          type="button"
          class="cm6-banner-btn"
          data-testid="stale-publish-dismiss"
          @click="dismissStalePublishConflict"
        >
          取消发布
        </button>
      </div>
    </div>

    <p v-if="statusNote" class="cm6-status-note" data-testid="draft-collab-note">
      {{ statusNote }}
    </p>

    <div ref="cmHostRef" class="cm6-editor-host" data-testid="cm6-editor-host" />

    <textarea
      ref="compatTextareaRef"
      class="cm6-compat-textarea wiki-editor-textarea"
      :class="{ 'has-syntax-errors': hasSyntaxErrors }"
      :value="modelValue"
      :disabled="disabled"
      spellcheck="false"
      tabindex="-1"
      aria-label="词条 Markdown 正文"
      data-testid="wiki-editor-textarea"
      @input="handleCompatTextareaInput"
      @keydown="emit('keydown', $event)"
      @scroll="emit('scroll', $event)"
      @click="emit('click', $event)"
      @keyup="emit('keyup', $event)"
    />
  </div>
</template>

<style scoped>
.cm6-draft-editor {
  position: relative;
  display: flex;
  flex-direction: column;
  width: 100%;
  gap: 8px;
}

.cm6-status-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 10px;
  background: var(--erya-bg-surface, #151e2c);
  border: 1px solid var(--erya-border-subtle, #222f42);
  border-radius: 0;
  font-family: 'JetBrains Mono', 'IBM Plex Mono', monospace;
  font-size: 12px;
  color: var(--erya-text-secondary, #8c9bae);
  font-variant-numeric: tabular-nums;
}

.cm6-status-bar__identity,
.cm6-status-bar__state {
  display: flex;
  align-items: center;
  gap: 8px;
}

.cm6-draft-id {
  color: var(--erya-text-primary, #c2ccd9);
  font-weight: 600;
}

.cm6-copy-btn,
.cm6-mode-toggle-btn,
.cm6-publish-btn,
.cm6-banner-btn {
  padding: 3px 8px;
  border: 1px solid var(--erya-border-strong, #2f3f57);
  border-radius: 0;
  background: var(--erya-bg-elevated, #1b2638);
  color: var(--erya-text-primary, #c2ccd9);
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
}

.cm6-mode-toggle-btn.is-source {
  border-color: var(--erya-sig-tactical-ice, #4d7396);
  background: rgba(77, 115, 150, 0.16);
}

.cm6-publish-btn:disabled,
.cm6-banner-btn:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}

.cm6-publish-btn,
.cm6-banner-btn--primary {
  border-color: var(--erya-sig-tactical-ice, #4d7396);
  background: rgba(77, 115, 150, 0.16);
}

.cm6-rev-badge {
  padding: 2px 6px;
  border: 1px solid var(--erya-border-strong, #2f3f57);
  color: var(--erya-text-primary, #c2ccd9);
}

.cm6-sync-pill[data-state='synced'] {
  color: #6ec29e;
}

.cm6-sync-pill[data-state='dirty'],
.cm6-sync-pill[data-state='syncing'] {
  color: #d9b266;
}

.cm6-sync-pill[data-state='recovery'],
.cm6-sync-pill[data-state='error'] {
  color: #d9787a;
}

.cm6-recovery-banner,
.cm6-conflict-banner {
  padding: 10px 12px;
  border: 1px solid var(--erya-sig-amber, #9a7838);
  background: rgba(154, 120, 56, 0.1);
  color: var(--erya-text-primary, #c2ccd9);
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.cm6-conflict-banner {
  border-color: var(--erya-sig-crimson, #9e3e42);
  background: rgba(158, 62, 66, 0.1);
}

.cm6-recovery-banner__head,
.cm6-conflict-banner__head {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  gap: 8px;
  font-size: 13px;
}

.cm6-recovery-banner__desc {
  margin: 0;
  font-size: 12px;
  color: var(--erya-text-secondary, #8c9bae);
}

.cm6-recovery-snapshots {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
  gap: 8px;
}

.cm6-recovery-snapshot {
  background: var(--erya-bg-inset, #121a26);
  border: 1px solid var(--erya-border-subtle, #222f42);
  padding: 6px 8px;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.cm6-recovery-snapshot__label {
  font-size: 11px;
  font-weight: 600;
  color: var(--erya-text-secondary, #8c9bae);
}

.cm6-recovery-snapshot pre {
  margin: 0;
  white-space: pre-wrap;
  word-break: break-word;
  font-family: 'JetBrains Mono', monospace;
  font-size: 12px;
  max-height: 120px;
  overflow: auto;
}

.cm6-recovery-banner__actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.cm6-conflict-diff {
  margin: 0;
  padding: 8px;
  list-style: none;
  background: var(--erya-bg-inset, #121a26);
  border: 1px solid var(--erya-border-subtle, #222f42);
  font-family: 'JetBrains Mono', monospace;
  font-size: 12px;
  max-height: 160px;
  overflow: auto;
}

.cm6-conflict-diff--added {
  color: #6ec29e;
}

.cm6-conflict-diff--removed {
  color: #d9787a;
}

.cm6-status-note {
  margin: 0;
  font-size: 12px;
  color: var(--erya-text-secondary, #8c9bae);
}

.cm6-editor-host {
  width: 100%;
}

.cm6-compat-textarea {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
  white-space: pre-wrap;
  border: 0;
  opacity: 0;
  pointer-events: none;
}
</style>
