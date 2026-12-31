<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ApiError } from '../../api/client'
import { HttpOverlayApi, type OverlayApi, type OverlayComment, type OverlayMeta, type OverlayRevision } from '../../api/overlay'
import { OverlayUndoStack, getOverlayControlSession, reactiveStack, type OverlayControlTab } from './overlayUndoStack'

const props = withDefaults(defineProps<{
  overlay?: OverlayMeta | null
  selectedNodeId?: string | null
  pendingGraphAction?: string | null
  api?: OverlayApi
  stack?: OverlayUndoStack
}>(), { overlay: null, selectedNodeId: null, pendingGraphAction: null })

const emit = defineEmits<{
  'focus-entity': [entityId: string]
  'reload-graph-diff': []
}>()

const session = computed(() => {
  const id = props.overlay?.overlay_id
  if (!id) return null
  return getOverlayControlSession(id, { api: props.api, stack: props.stack })
})
const api = computed<OverlayApi>(() => props.api ?? session.value?.api ?? new HttpOverlayApi())
const stack = computed<OverlayUndoStack | null>(() => {
  if (props.stack) return reactiveStack(props.stack)
  return session.value?.stack ?? null
})

watch(
  () => [
    props.overlay?.overlay_id,
    props.overlay?.space_path,
    props.overlay?.working_item_count,
    props.overlay?.working_count,
    props.overlay?.has_working_changes,
    stack.value,
  ] as const,
  () => {
    if (props.overlay && stack.value) stack.value.hydrateFromMeta(props.overlay)
  },
  { immediate: true },
)
const overlayId = computed(() => props.overlay?.overlay_id ?? '')
const overlayTitle = computed(() => props.overlay?.title ?? '')
const overlaySpacePath = computed(() => props.overlay?.space_path ?? '')

const localTab = ref<OverlayControlTab>('description')
const activeTab = computed<OverlayControlTab>({
  get: () => session.value?.activeTab ?? localTab.value,
  set: (tab: OverlayControlTab) => {
    if (session.value) session.value.activeTab = tab
    localTab.value = tab
  },
})

const drawerStatus = ref('')
const descriptionError = ref('')
const commentError = ref('')
const rollbackError = ref('')

function principalLabel(value: unknown): { text: string; isBot: boolean } {
  if (typeof value === 'string' && value.trim() !== '') {
    const isBot = /agent|bot|▲/i.test(value)
    return { text: value, isBot }
  }
  if (value && typeof value === 'object') {
    const record = value as Record<string, unknown>
    const kind = String(record.kind ?? record.principal_kind ?? record.type ?? '').toUpperCase()
    const name = String(record.display_name ?? record.name ?? record.identity_id ?? record.principal_id ?? record.id ?? '').trim()
    const isBot = kind === 'AGENT' || kind === 'BOT' || /agent|bot/i.test(name)
    if (name) return { text: `${isBot ? '▲' : '■'} ${name}${isBot ? ' [BOT]' : ''}`, isBot }
    if (kind) return { text: `${isBot ? '▲' : '■'} ${kind}${isBot ? ' [BOT]' : ''}`, isBot }
  }
  return { text: '■ 当前用户', isBot: false }
}

function formatTime(value: unknown): string {
  if (typeof value !== 'string') return ''
  const trimmed = value.trim()
  if (trimmed === '') return ''
  if (/^\d{4}-\d{2}-\d{2}T/.test(trimmed)) {
    return trimmed.replace('T', ' ').replace(/:\d{2}(\.\d+)?(Z|[+-]\d{2}:?\d{2})?$/, '')
  }
  return trimmed
}

function errorMessage(caught: unknown): string {
  if (caught instanceof ApiError) {
    switch (caught.code) {
      case 'STALE_OVERLAY_REVISION':
        return '描图纸版本已更新，请刷新后重试'
      case 'OVERLAY_TERMINAL':
        return '描图纸已结束，无法继续操作'
      case 'OVERLAY_REVIEW_REQUIRED':
        return '当前空间需要 Owner 审批'
      default:
        return caught.message
    }
  }
  return caught instanceof Error ? caught.message : '操作失败'
}

const creator = computed(() => principalLabel(
  props.overlay?.author_principal ?? props.overlay?.created_by ?? props.overlay?.owner_principal,
))
const createdTime = computed(() => formatTime(props.overlay?.created_at))

const localDescription = ref<string | null>(null)
const localDescriptionVersion = ref<number | null>(null)
const editingDescription = ref(false)
const descriptionDraft = ref('')
const descriptionSaving = ref(false)

const descriptionText = computed(() => localDescription.value ?? String(props.overlay?.description_markdown ?? ''))
const descriptionVersion = computed(() => (
  localDescriptionVersion.value ?? Number(props.overlay?.description_version ?? 0)
))
const descriptionLines = computed(() => (
  descriptionText.value.split('\n').map((line) => line.trim()).filter((line) => line !== '')
))

function startEditDescription(): void {
  descriptionDraft.value = descriptionText.value
  descriptionError.value = ''
  editingDescription.value = true
}

async function saveDescription(): Promise<void> {
  const id = overlayId.value
  if (!id || descriptionSaving.value) return
  descriptionSaving.value = true
  descriptionError.value = ''
  try {
    const updated = await api.value.updateOverlayDescription(id, {
      expected_description_version: descriptionVersion.value,
      description_markdown: descriptionDraft.value,
    })
    const updatedRecord = (updated && typeof updated === 'object' ? updated : {}) as Record<string, unknown>
    localDescription.value = descriptionDraft.value
    localDescriptionVersion.value = Number(updatedRecord.description_version) || descriptionVersion.value + 1
    editingDescription.value = false
    drawerStatus.value = '✓ 已更新描图纸 Markdown 说明'
    emit('reload-graph-diff')
  } catch (caught) {
    descriptionError.value = errorMessage(caught)
  } finally {
    descriptionSaving.value = false
  }
}

function commentId(comment: OverlayComment): string {
  const record = comment as Record<string, unknown>
  return String(record.comment_id ?? record.id ?? '')
}

function commentAnchor(comment: OverlayComment): string {
  return String((comment as Record<string, unknown>).anchor_ref ?? '')
}

function commentText(comment: OverlayComment): string {
  const record = comment as Record<string, unknown>
  return String(record.body ?? record.text ?? '')
}

function commentAuthor(comment: OverlayComment): { text: string; isBot: boolean } {
  const record = comment as Record<string, unknown>
  return principalLabel(record.author_principal ?? record.author)
}

function commentTime(comment: OverlayComment): string {
  const record = comment as Record<string, unknown>
  return formatTime(record.created_at ?? record.time)
}

function isCommentResolved(comment: OverlayComment): boolean {
  const record = comment as Record<string, unknown>
  if (typeof record.resolved === 'boolean') return record.resolved
  const status = String(record.status ?? '').toUpperCase()
  return status === 'RESOLVED' || status === 'CLOSED' || record.resolved_at != null
}

interface CommentThread {
  root: OverlayComment
  replies: OverlayComment[]
}

const allComments = computed<OverlayComment[]>(() => session.value?.comments ?? [])
function collectReplyTree(
  parent: OverlayComment,
  children: Map<string, OverlayComment[]>,
  seen: Set<string>,
): OverlayComment[] {
  const inlineReplies = (parent as Record<string, unknown>).replies
  const inline = Array.isArray(inlineReplies)
    ? inlineReplies.filter((item): item is OverlayComment => Boolean(item) && typeof item === 'object')
    : []
  const direct = [...inline, ...(children.get(commentId(parent)) ?? [])]
  const collected: OverlayComment[] = []
  for (const reply of direct) {
    const id = commentId(reply)
    if (id !== '' && seen.has(id)) continue
    if (id !== '') seen.add(id)
    collected.push(reply)
    collected.push(...collectReplyTree(reply, children, seen))
  }
  return collected
}

function flattenCommentTree(list: OverlayComment[]): OverlayComment[] {
  const flattened: OverlayComment[] = []
  const seen = new Set<string>()
  const visit = (comment: OverlayComment): void => {
    const id = commentId(comment)
    if (id !== '' && seen.has(id)) return
    if (id !== '') seen.add(id)
    flattened.push(comment)
    const inlineReplies = (comment as Record<string, unknown>).replies
    if (Array.isArray(inlineReplies)) {
      for (const reply of inlineReplies) {
        if (reply && typeof reply === 'object') visit(reply as OverlayComment)
      }
    }
  }
  for (const comment of list) visit(comment)
  return flattened
}

const threads = computed<CommentThread[]>(() => {
  const all = allComments.value
  const ids = new Set(all.map((comment) => commentId(comment)))
  const children = new Map<string, OverlayComment[]>()
  const roots: OverlayComment[] = []
  for (const comment of all) {
    const parent = String((comment as Record<string, unknown>).parent_comment_id ?? '')
    if (parent !== '' && ids.has(parent)) {
      const bucket = children.get(parent) ?? []
      bucket.push(comment)
      children.set(parent, bucket)
    } else {
      roots.push(comment)
    }
  }
  return roots.map((root) => ({
    root,
    replies: collectReplyTree(root, children, new Set([commentId(root)])),
  }))
})
const unresolvedCount = computed(() => (
  flattenCommentTree(allComments.value).filter((comment) => !isCommentResolved(comment)).length
))

const commentBody = ref('')
const commentSubmitting = ref(false)
const replyingToId = ref<string | null>(null)
const replyBody = ref('')

async function loadComments(): Promise<void> {
  const id = overlayId.value
  if (!id || !session.value || session.value.commentsLoaded) return
  try {
    const response = await api.value.listOverlayComments(id)
    const list = Array.isArray(response)
      ? response as OverlayComment[]
      : response && typeof response === 'object' && Array.isArray((response as { comments?: unknown }).comments)
        ? (response as { comments: OverlayComment[] }).comments
        : []
    session.value.comments = list
  } catch {
    // Comments are best-effort on mount; user actions surface real errors.
  } finally {
    if (session.value) session.value.commentsLoaded = true
  }
}

async function submitComment(): Promise<void> {
  const id = overlayId.value
  const text = commentBody.value.trim()
  if (!id || commentSubmitting.value) return
  if (!text) {
    commentError.value = '请输入留言内容'
    return
  }
  commentSubmitting.value = true
  commentError.value = ''
  const selected = (props.selectedNodeId ?? '').trim()
  const anchorRef = selected ? `entity:${selected}` : undefined
  try {
    const created = await api.value.addOverlayComment(id, {
      body: text,
      ...(anchorRef ? { anchor_ref: anchorRef } : {}),
    })
    const createdRecord = (created && typeof created === 'object' ? created : {}) as Record<string, unknown>
    const local: OverlayComment = {
      ...createdRecord,
      comment_id: String(createdRecord.comment_id ?? createdRecord.id ?? `local-${Date.now()}`),
      body: String(createdRecord.body ?? text),
      ...(anchorRef ? { anchor_ref: String(createdRecord.anchor_ref ?? anchorRef) } : {}),
      resolved: false,
      author_principal: createdRecord.author_principal ?? { display_name: '当前用户', kind: 'HUMAN' },
      created_at: String(createdRecord.created_at ?? new Date().toISOString()),
    }
    if (session.value) {
      session.value.comments = [local, ...session.value.comments]
      session.value.commentsLoaded = true
    }
    commentBody.value = ''
    drawerStatus.value = `✓ 留言已发布${selected ? `并锚定至 ${selected}` : ''}`
  } catch (caught) {
    commentError.value = errorMessage(caught)
  } finally {
    commentSubmitting.value = false
  }
}

function updateCommentTree(
  comment: OverlayComment,
  targetId: string,
  updated: OverlayComment,
  resolved: boolean,
): OverlayComment {
  const record = comment as Record<string, unknown>
  const next: Record<string, unknown> = { ...record }
  if (commentId(comment) === targetId) {
    Object.assign(next, updated, { resolved })
  }
  const inlineReplies = record.replies
  if (Array.isArray(inlineReplies)) {
    next.replies = inlineReplies.map((item) => (
      item && typeof item === 'object'
        ? updateCommentTree(item as OverlayComment, targetId, updated, resolved)
        : item
    ))
  }
  return next as OverlayComment
}

async function setCommentResolved(comment: OverlayComment, resolved: boolean): Promise<void> {
  const id = overlayId.value
  const targetId = commentId(comment)
  if (!id || targetId === '') return
  commentError.value = ''
  try {
    const updated = await api.value.resolveOverlayComment(id, targetId, { resolved })
    const updatedRecord = (updated && typeof updated === 'object' ? updated : {}) as OverlayComment
    if (session.value) {
      session.value.comments = session.value.comments.map((item) => (
        updateCommentTree(item, targetId, updatedRecord, resolved)
      ))
    }
    drawerStatus.value = resolved ? '✓ 留言已标记为已解决' : '✓ 留言已重新打开'
  } catch (caught) {
    commentError.value = errorMessage(caught)
  }
}

function startReply(comment: OverlayComment): void {
  const id = commentId(comment)
  replyingToId.value = replyingToId.value === id ? null : id
  replyBody.value = ''
}

async function submitReply(root: OverlayComment): Promise<void> {
  const id = overlayId.value
  const parentId = commentId(root)
  const text = replyBody.value.trim()
  if (!id || parentId === '' || text === '') return
  try {
    const anchor = commentAnchor(root)
    const created = await api.value.addOverlayComment(id, {
      body: text,
      parent_comment_id: parentId,
      ...(anchor ? { anchor_ref: anchor } : {}),
    })
    const createdRecord = (created && typeof created === 'object' ? created : {}) as Record<string, unknown>
    const local: OverlayComment = {
      ...createdRecord,
      comment_id: String(createdRecord.comment_id ?? createdRecord.id ?? `reply-${Date.now()}`),
      body: String(createdRecord.body ?? text),
      parent_comment_id: parentId,
      resolved: false,
      author_principal: createdRecord.author_principal ?? { display_name: '当前用户', kind: 'HUMAN' },
      created_at: String(createdRecord.created_at ?? new Date().toISOString()),
    }
    if (session.value) session.value.comments = [...session.value.comments, local]
    replyBody.value = ''
    replyingToId.value = null
    drawerStatus.value = '✓ 已添加楼中楼回复'
  } catch (caught) {
    commentError.value = errorMessage(caught)
  }
}

function focusAnchor(anchor: string): void {
  const raw = anchor.trim()
  if (raw === '') return
  const entityId = raw.startsWith('entity:') ? raw.slice('entity:'.length) : raw
  emit('focus-entity', entityId)
}

function revisionNumber(revision: OverlayRevision): number {
  const rev = Number((revision as Record<string, unknown>).rev ?? 0)
  return Number.isFinite(rev) ? rev : 0
}

function restoredFrom(revision: OverlayRevision): number {
  const rev = Number((revision as Record<string, unknown>).restored_from_rev ?? 0)
  return Number.isFinite(rev) ? rev : 0
}

function revisionAuthor(revision: OverlayRevision): { text: string; isBot: boolean } {
  return principalLabel((revision as Record<string, unknown>).author_principal)
}

function revisionSummary(revision: OverlayRevision): string {
  return String((revision as Record<string, unknown>).summary ?? '')
}

function revisionTime(revision: OverlayRevision): string {
  return formatTime((revision as Record<string, unknown>).created_at)
}

function revisionItemCount(revision: OverlayRevision): number {
  const count = Number((revision as Record<string, unknown>).item_count ?? 0)
  return Number.isFinite(count) ? count : 0
}

const sortedRevisions = computed<OverlayRevision[]>(() => {
  const list = session.value?.revisions ?? []
  return [...list].sort((left, right) => revisionNumber(right) - revisionNumber(left))
})
const maxRevisionRev = computed(() => sortedRevisions.value.reduce((max, revision) => Math.max(max, revisionNumber(revision)), 0))
const currentRev = computed(() => Math.max(Number(props.overlay?.current_rev ?? 0), maxRevisionRev.value))
const nextRollbackRev = computed(() => currentRev.value + 1)

const displayRevisions = computed<OverlayRevision[]>(() => {
  if (sortedRevisions.value.length > 0) return sortedRevisions.value
  const rev = Number(props.overlay?.current_rev ?? 0)
  if (rev <= 0) return []
  return [{
    rev,
    parent_rev: Math.max(0, rev - 1),
    summary: overlayTitle.value || '当前版本',
    author_principal: props.overlay?.author_principal ?? { display_name: '当前用户', kind: 'HUMAN' },
    created_at: String(props.overlay?.created_at ?? ''),
    item_count: 0,
  }]
})

async function loadRevisions(): Promise<void> {
  const id = overlayId.value
  if (!id || !session.value || session.value.revisionsLoaded) return
  try {
    const list = await api.value.listOverlayRevisions(id)
    if (Array.isArray(list)) {
      session.value.revisions = [...list as OverlayRevision[]].sort(
        (left, right) => revisionNumber(right) - revisionNumber(left),
      )
    }
  } catch {
    // Revision history is best-effort on mount; mutations surface real errors.
  } finally {
    if (session.value) session.value.revisionsLoaded = true
  }
}

const revisionDiffs = ref<Record<number, string>>({})
const diffLoadingRev = ref<number | null>(null)

function summarizeRevisionDiff(diff: unknown): string {
  if (!diff || typeof diff !== 'object') return '无差异数据'
  const record = diff as Record<string, unknown>
  const count = (keys: string[]): number | undefined => {
    for (const key of keys) {
      if (Array.isArray(record[key])) return (record[key] as unknown[]).length
    }
    for (const key of keys) {
      if (typeof record[key] === 'number') return record[key] as number
    }
    return undefined
  }
  const added = count(['added', 'added_items', 'upserted', 'created'])
  const removed = count(['removed', 'removed_items', 'deleted'])
  const modified = count(['modified', 'changed', 'updated', 'modified_items', 'updated_items'])
  const parts: string[] = []
  if (added !== undefined) parts.push(`+${added} 新增`)
  if (modified !== undefined) parts.push(`~${modified} 修改`)
  if (removed !== undefined) parts.push(`-${removed} 撤回`)
  if (parts.length > 0) return parts.join(' · ')
  const keys = Object.keys(record)
  return keys.length > 0 ? `已加载差异（${keys.slice(0, 4).join('、')}）` : '无差异'
}

async function compareRevisions(rev: number): Promise<void> {
  const id = overlayId.value
  if (!id) return
  diffLoadingRev.value = rev
  try {
    const diff = await api.value.diffOverlayRevisions(id, rev, currentRev.value)
    revisionDiffs.value = { ...revisionDiffs.value, [rev]: summarizeRevisionDiff(diff) }
  } catch (caught) {
    revisionDiffs.value = { ...revisionDiffs.value, [rev]: errorMessage(caught) }
  } finally {
    diffLoadingRev.value = null
  }
}

const rollbackTarget = ref<number | null>(null)
const rollbackBusy = ref(false)

function requestRollback(rev: number): void {
  rollbackError.value = ''
  rollbackTarget.value = rev
}

async function confirmRollback(): Promise<void> {
  const id = overlayId.value
  const target = rollbackTarget.value
  if (!id || target === null || rollbackBusy.value) return
  rollbackBusy.value = true
  rollbackError.value = ''
  const expectedRev = currentRev.value
  const summary = `非破坏回档自 v${target}`
  try {
    const response = await api.value.rollbackOverlay(id, {
      expected_overlay_rev: expectedRev,
      target_rev: target,
      summary,
    })
    const responseRecord = (response && typeof response === 'object' ? response : {}) as Record<string, unknown>
    const newRev = Number(responseRecord.rev) || expectedRev + 1
    const revision: OverlayRevision = {
      ...responseRecord,
      rev: newRev,
      parent_rev: expectedRev,
      restored_from_rev: Number(responseRecord.restored_from_rev) || target,
      summary: String(responseRecord.summary ?? summary),
      author_principal: responseRecord.author_principal ?? { display_name: '当前用户', kind: 'HUMAN' },
      created_at: String(responseRecord.created_at ?? new Date().toISOString()),
    }
    if (session.value) {
      const others = session.value.revisions.filter((item) => revisionNumber(item) !== newRev)
      session.value.revisions = [revision, ...others].sort(
        (left, right) => revisionNumber(right) - revisionNumber(left),
      )
    }
    stack.value?.reset()
    rollbackTarget.value = null
    drawerStatus.value = `✓ 已非破坏回档至 v${target}，生成新版本 v${newRev}`
    emit('reload-graph-diff')
  } catch (caught) {
    rollbackError.value = errorMessage(caught)
  } finally {
    rollbackBusy.value = false
  }
}

watch(() => props.overlay?.overlay_id, (id) => {
  editingDescription.value = false
  localDescription.value = null
  localDescriptionVersion.value = null
  descriptionError.value = ''
  commentBody.value = ''
  commentError.value = ''
  replyingToId.value = null
  replyBody.value = ''
  rollbackTarget.value = null
  rollbackError.value = ''
  revisionDiffs.value = {}
  drawerStatus.value = ''
  localTab.value = 'description'
  if (session.value) session.value.activeTab = 'description'
  if (id) {
    void loadComments()
    void loadRevisions()
  }
}, { immediate: true })
</script>
<template>
  <aside class="overlay-control-drawer" data-testid="overlay-control-drawer" style="width: 390px">
    <template v-if="props.overlay">
      <div class="drawer-tabs" role="tablist" aria-label="描图纸控制抽屉">
        <button
          type="button"
          class="dtab"
          :class="{ active: activeTab === 'description' }"
          data-testid="overlay-tab-description"
          @click="activeTab = 'description'"
        >
          描图说明
        </button>
        <button
          type="button"
          class="dtab"
          :class="{ active: activeTab === 'comments' }"
          data-testid="overlay-tab-comments"
          @click="activeTab = 'comments'"
        >
          留言讨论 (<span data-testid="overlay-comment-count">{{ unresolvedCount }}</span>)
        </button>
        <button
          type="button"
          class="dtab"
          :class="{ active: activeTab === 'versions' }"
          data-testid="overlay-tab-versions"
          @click="activeTab = 'versions'"
        >
          版本与回档
        </button>
      </div>

      <div v-if="drawerStatus" class="drawer-status" data-testid="overlay-drawer-status">{{ drawerStatus }}</div>

      <div v-if="activeTab === 'description'" class="drawer-body" data-testid="overlay-tab-description-panel">
        <div class="box">
          <div class="box-head">
            <span>描图纸元数据</span>
            <span class="badge" :class="creator.isBot ? 'b-agent' : 'b-ice'">{{ creator.text }}</span>
          </div>
          <div class="box-body">
            <div><strong>当前版本：</strong><span class="badge b-ice">v{{ currentRev }}</span></div>
            <div><strong>绑定目录：</strong><code>{{ overlaySpacePath }}</code>（单目录主权）</div>
            <div v-if="createdTime"><strong>创建时间：</strong><span class="tabular">{{ createdTime }}</span></div>
          </div>
        </div>

        <div class="box">
          <div class="box-head">
            <span>Markdown 描图说明</span>
            <button
              v-if="!editingDescription"
              type="button"
              class="btn btn-sm"
              data-testid="overlay-description-edit"
              @click="startEditDescription"
            >
              ✎ 编辑说明
            </button>
          </div>
          <div v-if="!editingDescription" class="box-body description-read" data-testid="overlay-description-view">
            <p v-for="(line, index) in descriptionLines" :key="index">{{ line }}</p>
            <p v-if="descriptionLines.length === 0" class="muted">暂无描图说明</p>
          </div>
          <div v-else class="box-body description-edit">
            <textarea
              v-model="descriptionDraft"
              rows="7"
              data-testid="overlay-description-input"
              aria-label="描图说明 Markdown"
            ></textarea>
            <p v-if="descriptionError" class="error-text" data-testid="overlay-description-error">{{ descriptionError }}</p>
            <div class="row-actions">
              <button type="button" class="btn btn-sm" @click="editingDescription = false">取消</button>
              <button
                type="button"
                class="btn btn-sm btn-sage-solid"
                data-testid="overlay-description-save"
                :disabled="descriptionSaving"
                @click="saveDescription"
              >
                ✓ 保存说明
              </button>
            </div>
          </div>
        </div>
      </div>

      <div v-if="activeTab === 'comments'" class="drawer-body" data-testid="overlay-tab-comments-panel">
        <div class="comments-list">
          <div
            v-for="thread in threads"
            :key="commentId(thread.root)"
            class="comment-card"
            :class="{ resolved: isCommentResolved(thread.root) }"
            :data-testid="`overlay-comment-${commentId(thread.root)}`"
          >
            <div class="comment-head">
              <span class="badge" :class="commentAuthor(thread.root).isBot ? 'b-agent' : 'b-ice'">
                {{ commentAuthor(thread.root).text }}
              </span>
              <span class="comment-time">{{ commentTime(thread.root) }}</span>
            </div>
            <div v-if="commentAnchor(thread.root)" class="comment-anchor">
              <button
                type="button"
                class="btn btn-sm btn-ice"
                :data-testid="`overlay-comment-anchor-${commentId(thread.root)}`"
                @click="focusAnchor(commentAnchor(thread.root))"
              >
                锚点：{{ commentAnchor(thread.root) }}
              </button>
            </div>
            <p class="comment-text">{{ commentText(thread.root) }}</p>
            <div
              v-for="reply in thread.replies"
              :key="commentId(reply)"
              class="reply-box"
              :class="{ resolved: isCommentResolved(reply) }"
              :data-testid="`overlay-comment-reply-${commentId(reply)}`"
            >
              <strong>{{ commentAuthor(reply).text }}</strong>
              <span>{{ commentText(reply) }}</span>
              <div v-if="replyingToId === commentId(reply)" class="reply-composer">
                <textarea
                  v-model="replyBody"
                  rows="2"
                  :data-testid="`overlay-reply-body-${commentId(reply)}`"
                  placeholder="输入楼中楼回复…"
                ></textarea>
                <div class="row-actions">
                  <button type="button" class="btn btn-sm" @click="replyingToId = null">取消</button>
                  <button
                    type="button"
                    class="btn btn-sm btn-ice"
                    :data-testid="`overlay-reply-submit-${commentId(reply)}`"
                    @click="submitReply(reply)"
                  >
                    发送回复
                  </button>
                </div>
              </div>
              <div class="comment-actions">
                <button
                  type="button"
                  class="btn btn-sm"
                  :data-testid="`overlay-comment-reply-to-${commentId(reply)}`"
                  @click="startReply(reply)"
                >
                  回复
                </button>
                <button
                  v-if="!isCommentResolved(reply)"
                  type="button"
                  class="btn btn-sm btn-sage-solid"
                  :data-testid="`overlay-comment-reply-resolve-${commentId(reply)}`"
                  @click="setCommentResolved(reply, true)"
                >
                  ✓ 标记已解决
                </button>
                <button
                  v-else
                  type="button"
                  class="btn btn-sm"
                  :data-testid="`overlay-comment-reply-reopen-${commentId(reply)}`"
                  @click="setCommentResolved(reply, false)"
                >
                  重新打开
                </button>
              </div>
            </div>
            <div v-if="replyingToId === commentId(thread.root)" class="reply-composer">
              <textarea v-model="replyBody" rows="2" data-testid="overlay-reply-body" placeholder="输入楼中楼回复…"></textarea>
              <div class="row-actions">
                <button type="button" class="btn btn-sm" @click="replyingToId = null">取消</button>
                <button type="button" class="btn btn-sm btn-ice" data-testid="overlay-reply-submit" @click="submitReply(thread.root)">
                  发送回复
                </button>
              </div>
            </div>
            <div class="comment-actions">
              <button
                type="button"
                class="btn btn-sm"
                :data-testid="`overlay-comment-reply-${commentId(thread.root)}`"
                @click="startReply(thread.root)"
              >
                回复
              </button>
              <button
                v-if="!isCommentResolved(thread.root)"
                type="button"
                class="btn btn-sm btn-sage-solid"
                :data-testid="`overlay-comment-resolve-${commentId(thread.root)}`"
                @click="setCommentResolved(thread.root, true)"
              >
                ✓ 标记已解决
              </button>
              <button
                v-else
                type="button"
                class="btn btn-sm"
                :data-testid="`overlay-comment-reopen-${commentId(thread.root)}`"
                @click="setCommentResolved(thread.root, false)"
              >
                重新打开
              </button>
            </div>
          </div>
          <p v-if="threads.length === 0" class="muted">暂无留言</p>
        </div>

        <div class="box comment-composer">
          <div class="box-head">
            <span>追加描图留言</span>
            <span class="badge b-ice" data-testid="overlay-comment-anchor-badge">
              {{ props.selectedNodeId ? `锚定：⬡ ${props.selectedNodeId}` : '未锚定' }}
            </span>
          </div>
          <div class="box-body">
            <textarea
              v-model="commentBody"
              rows="2"
              data-testid="overlay-comment-body"
              placeholder="输入审阅意见或指派 Agent 核查（支持锚定当前选中节点）..."
            ></textarea>
            <p v-if="commentError" class="error-text" data-testid="overlay-comment-error">{{ commentError }}</p>
            <div class="composer-footer">
              <span class="muted">发言身份：■ 当前用户</span>
              <button
                type="button"
                class="btn btn-sm btn-ice"
                data-testid="overlay-comment-submit"
                :disabled="commentSubmitting"
                @click="submitComment"
              >
                发送留言
              </button>
            </div>
          </div>
        </div>
      </div>

      <div v-if="activeTab === 'versions'" class="drawer-body" data-testid="overlay-tab-versions-panel">
        <div class="muted versions-hint">
          支持非破坏式回档：回档至任意历史版本将生成新版本（如 v{{ nextRollbackRev }}），绝不抹除审计记录。
        </div>

        <div v-if="rollbackTarget !== null" class="box rollback-confirm" data-testid="overlay-rollback-dialog">
          <div class="box-head">
            <span>确认回档至 v{{ rollbackTarget }}</span>
            <button type="button" class="btn btn-sm" @click="rollbackTarget = null">✕</button>
          </div>
          <div class="box-body">
            <p v-if="(stack?.workingCount ?? 0) > 0" class="warning-text" data-testid="overlay-rollback-warning">
              ⚠ 回档将清空当前未存档暂存改动（{{ stack?.workingCount ?? 0 }} 项）。
            </p>
            <p>回档将生成新版本 v{{ nextRollbackRev }}，历史版本不会丢失。</p>
            <p v-if="rollbackError" class="error-text">{{ rollbackError }}</p>
            <div class="row-actions">
              <button type="button" class="btn btn-sm" @click="rollbackTarget = null">取消</button>
              <button
                type="button"
                class="btn btn-sm btn-amber"
                data-testid="overlay-rollback-confirm"
                :disabled="rollbackBusy"
                @click="confirmRollback"
              >
                确认回档
              </button>
            </div>
          </div>
        </div>

        <div class="versions-list">
          <div
            v-for="revision in displayRevisions"
            :key="revisionNumber(revision)"
            class="ver-card"
            :class="{ current: revisionNumber(revision) === currentRev }"
            :data-testid="`overlay-revision-v${revisionNumber(revision)}`"
          >
            <div class="ver-head">
              <div class="ver-title">
                <strong>v{{ revisionNumber(revision) }}</strong>
                <span v-if="revisionNumber(revision) === currentRev" class="badge b-ice">当前版本</span>
                <span
                  v-if="restoredFrom(revision) > 0"
                  class="badge b-amber"
                  :data-testid="`overlay-restored-v${revisionNumber(revision)}`"
                >
                  ↺ 回档自 v{{ restoredFrom(revision) }}
                </span>
              </div>
              <span class="ver-time">{{ revisionTime(revision) }}</span>
            </div>
            <div class="ver-meta">{{ revisionAuthor(revision).text }} · {{ revisionSummary(revision) }}</div>
            <div v-if="revisionItemCount(revision) > 0" class="ver-diff">
              共 {{ revisionItemCount(revision) }} 项变更
            </div>
            <div
              v-if="revisionDiffs[revisionNumber(revision)]"
              class="ver-diff-panel"
              :data-testid="`overlay-revision-diff-v${revisionNumber(revision)}`"
            >
              {{ revisionDiffs[revisionNumber(revision)] }}
            </div>
            <div class="ver-actions">
              <button
                type="button"
                class="btn btn-sm"
                :data-testid="`overlay-diff-v${revisionNumber(revision)}`"
                :disabled="diffLoadingRev === revisionNumber(revision)"
                @click="compareRevisions(revisionNumber(revision))"
              >
                {{ diffLoadingRev === revisionNumber(revision) ? '对比中…' : '对比差异' }}
              </button>
              <button
                v-if="revisionNumber(revision) !== currentRev"
                type="button"
                class="btn btn-sm btn-amber"
                :data-testid="`overlay-rollback-v${revisionNumber(revision)}`"
                @click="requestRollback(revisionNumber(revision))"
              >
                ↺ 回档至此版
              </button>
            </div>
          </div>
          <p v-if="displayRevisions.length === 0" class="muted">暂无版本记录</p>
        </div>
      </div>
    </template>
    <div v-else class="drawer-empty">请选择描图纸以查看控制面板</div>
  </aside>
</template>
<style scoped>
.overlay-control-drawer {
  box-sizing: border-box;
  height: 100%;
  min-height: 0;
  display: flex;
  flex-direction: column;
  background: var(--erya-bg-surface, #151e2c);
  border-left: 1px solid var(--erya-border-strong, #2f3f57);
  color: var(--erya-text-primary, #c2ccd9);
  font-family: var(--erya-font-body, 'IBM Plex Sans', 'Noto Sans SC', sans-serif);
  font-size: 12px;
}

.drawer-tabs {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  background: var(--erya-bg-inset, #121a26);
  border-bottom: 1px solid var(--erya-border-strong, #2f3f57);
  flex-shrink: 0;
}

.dtab {
  height: 36px;
  border: none;
  border-bottom: 2px solid transparent;
  border-radius: 0;
  background: transparent;
  color: #8c9bae;
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
}

.dtab.active {
  color: #dce5f0;
  border-bottom-color: #8db4d6;
  background: rgba(77, 115, 150, 0.12);
}

.drawer-status {
  padding: 6px 12px;
  background: rgba(66, 117, 98, 0.15);
  border-bottom: 1px solid #427562;
  color: #7ec4a7;
  font-size: 11.5px;
  flex-shrink: 0;
}

.drawer-body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 12px 14px;
  display: flex;
  flex-direction: column;
  gap: 11px;
}

.box {
  background: var(--erya-bg-inset, #121a26);
  border: 1px solid var(--erya-border-strong, #2f3f57);
  display: flex;
  flex-direction: column;
}

.box-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 7px 10px;
  background: var(--erya-bg-surface, #151e2c);
  border-bottom: 1px solid var(--erya-border-subtle, #222f42);
  font-size: 11.5px;
  font-weight: 700;
  color: #dce5f0;
}

.box-body {
  padding: 9px 11px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 12px;
  line-height: 1.55;
}

.description-read p {
  margin: 0 0 6px;
  color: #dce5f0;
}

.description-edit textarea,
.reply-composer textarea,
.comment-composer textarea {
  width: 100%;
  box-sizing: border-box;
  padding: 7px;
  background: var(--erya-bg-surface, #151e2c);
  border: 1px solid var(--erya-border-strong, #2f3f57);
  border-radius: 0;
  color: #dce5f0;
  font-family: inherit;
  font-size: 12px;
  line-height: 1.5;
  resize: vertical;
}

.row-actions,
.comment-actions,
.ver-actions,
.composer-footer {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 6px;
}

.composer-footer {
  justify-content: space-between;
}

.comments-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.comment-card {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 9px;
  background: var(--erya-bg-surface, #151e2c);
  border: 1px solid var(--erya-border-strong, #2f3f57);
}

.comment-card.resolved {
  opacity: 0.72;
  border-style: dashed;
}

.comment-head,
.ver-head,
.ver-title {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.ver-title {
  justify-content: flex-start;
}

.comment-time,
.ver-time {
  font-family: var(--erya-font-mono, 'JetBrains Mono', monospace);
  font-size: 10px;
  color: #8394a9;
}

.comment-text {
  margin: 0;
  color: #dce5f0;
  line-height: 1.55;
}

.reply-box {
  padding: 6px 8px;
  background: var(--erya-bg-inset, #121a26);
  border-left: 2px solid #3b8ea5;
  display: flex;
  flex-direction: column;
  gap: 3px;
  font-size: 11.5px;
  color: #c2ccd9;
}

.reply-box strong {
  color: #6ec4dc;
}

.reply-composer {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.comment-composer {
  margin-top: auto;
}

.versions-hint {
  font-size: 11.5px;
  line-height: 1.5;
}

.versions-list {
  display: flex;
  flex-direction: column;
  gap: 9px;
}

.ver-card {
  display: flex;
  flex-direction: column;
  gap: 5px;
  padding: 9px 10px;
  background: var(--erya-bg-surface, #151e2c);
  border: 1px solid var(--erya-border-strong, #2f3f57);
}

.ver-card.current {
  border-color: #4d7396;
  background: rgba(77, 115, 150, 0.12);
}

.ver-title strong {
  font-family: var(--erya-font-mono, 'JetBrains Mono', monospace);
  font-size: 13px;
  color: #dce5f0;
}

.ver-meta {
  font-size: 11.5px;
  color: #8c9bae;
}

.ver-diff {
  font-family: var(--erya-font-mono, 'JetBrains Mono', monospace);
  font-size: 10.5px;
  color: #7ec4a7;
}

.ver-diff-panel {
  padding: 6px 8px;
  background: var(--erya-bg-inset, #121a26);
  border: 1px solid var(--erya-border-subtle, #222f42);
  font-size: 11px;
  color: #c2ccd9;
}

.rollback-confirm {
  border-color: #9a7838;
}

.warning-text {
  margin: 0;
  color: #dfb564;
  font-size: 11.5px;
}

.error-text {
  margin: 0;
  color: #df7b7e;
  font-size: 11.5px;
}

.muted {
  color: #8394a9;
  font-size: 11.5px;
}

.badge {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 6px;
  border: 1px solid transparent;
  border-radius: 0;
  font-family: var(--erya-font-mono, 'JetBrains Mono', monospace);
  font-size: 10px;
  font-weight: 700;
  line-height: 1.25;
  white-space: nowrap;
}

.b-sage {
  color: #7ec4a7;
  background: rgba(66, 117, 98, 0.15);
  border-color: #427562;
}

.b-amber {
  color: #dfb564;
  background: rgba(154, 120, 56, 0.14);
  border-color: #9a7838;
}

.b-ice {
  color: #8db4d6;
  background: rgba(77, 115, 150, 0.15);
  border-color: #4d7396;
}

.b-agent {
  color: #6ec4dc;
  background: rgba(59, 142, 165, 0.14);
  border-color: #3b8ea5;
}

.btn {
  height: 28px;
  padding: 0 10px;
  display: inline-flex;
  align-items: center;
  gap: 5px;
  background: var(--erya-bg-elevated, #1b2638);
  border: 1px solid var(--erya-border-strong, #2f3f57);
  border-radius: 0;
  color: #c2ccd9;
  font-size: 11.5px;
  font-weight: 600;
  cursor: pointer;
  white-space: nowrap;
}

.btn:hover:not(:disabled) {
  border-color: #8db4d6;
}

.btn:disabled {
  background: #121a26;
  border-color: #222f42;
  color: #7c8ca1;
  cursor: not-allowed;
}

.btn-sm {
  height: 24px;
  padding: 0 8px;
  font-size: 11px;
}

.btn-ice {
  background: rgba(77, 115, 150, 0.15);
  border-color: #4d7396;
  color: #8db4d6;
}

.btn-sage-solid {
  background: #366453;
  border-color: #7ec4a7;
  color: #ecf6f2;
  font-weight: 700;
}

.btn-amber {
  background: rgba(154, 120, 56, 0.14);
  border-color: #9a7838;
  color: #dfb564;
}

.drawer-empty {
  padding: 16px;
  color: #8394a9;
  font-size: 12px;
}
</style>
