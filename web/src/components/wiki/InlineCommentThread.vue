<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import type { ReviewComment, WikiApi } from '../../api/wiki'
import { commentAuthorLabel } from './editor'

const props = withDefaults(
  defineProps<{
    comments: ReviewComment[]
    anchorRef?: string
    anchorLabel?: string
    spacePath?: string
    proposalId?: string
    api?: WikiApi
    showComposer?: boolean
    canComment?: boolean
  }>(),
  {
    anchorRef: 'para:1',
    anchorLabel: '段落 1',
    spacePath: '',
    proposalId: '',
    showComposer: false,
    canComment: true,
  },
)

const emit = defineEmits<{
  (e: 'update:comments', comments: ReviewComment[]): void
  (e: 'created', comment: ReviewComment): void
}>()

const localComments = ref<ReviewComment[]>([...props.comments])
const composerOpen = ref(props.showComposer)
const draftBody = ref('')
const replyTarget = ref<string | null>(null)
const expandedResolved = ref<Record<string, boolean>>({})
const replyDrafts = ref<Record<string, string>>({})
const errorMessage = ref('')
const busy = ref(false)
const composerInput = ref<HTMLTextAreaElement | null>(null)
let threadGeneration = 0

watch(
  () => props.proposalId,
  () => {
    threadGeneration += 1
    localComments.value = [...props.comments]
    composerOpen.value = props.showComposer
    draftBody.value = ''
    replyTarget.value = null
    replyDrafts.value = {}
    expandedResolved.value = {}
    errorMessage.value = ''
    busy.value = false
  },
)

watch(
  () => props.comments,
  (next) => {
    localComments.value = [...next]
  },
  { deep: true },
)

watch(
  () => props.showComposer,
  (next) => {
    if (next) {
      composerOpen.value = true
    }
  },
)

const isGeneralAnchor = computed(() => props.anchorRef === 'general' || props.anchorRef === '')

function matchesAnchor(comment: ReviewComment): boolean {
  const anchor = (comment.anchor_ref ?? '').trim()
  if (isGeneralAnchor.value) {
    return anchor === ''
  }
  return anchor === props.anchorRef
}

const roots = computed(() =>
  localComments.value
    .filter((c) => !c.parent_comment_id && matchesAnchor(c))
    .slice()
    .sort((a, b) => (a.created_at ?? '').localeCompare(b.created_at ?? '')),
)

const repliesByRoot = computed(() => {
  const map: Record<string, ReviewComment[]> = {}
  for (const comment of localComments.value) {
    if (!comment.parent_comment_id) {
      continue
    }
    const list = map[comment.parent_comment_id] ?? []
    list.push(comment)
    map[comment.parent_comment_id] = list
  }
  for (const key of Object.keys(map)) {
    map[key].sort((a, b) => (a.created_at ?? '').localeCompare(b.created_at ?? ''))
  }
  return map
})

const unresolvedHere = computed(() => roots.value.filter((c) => !c.resolved).length)

function commit(next: ReviewComment[]): void {
  localComments.value = next
  emit('update:comments', next.map((c) => ({ ...c })))
}

async function createComment(body: string, parentId: string | null): Promise<ReviewComment | null> {
  const trimmed = body.trim()
  if (trimmed === '') {
    errorMessage.value = '批注内容不能为空'
    return null
  }
  const targetProposalId = props.proposalId?.trim() ?? ''
  if (!props.api?.addComment || targetProposalId === '') {
    errorMessage.value =
      '当前没有可用的待审提案，批注尚未发送；内容已保留在输入框中。'
    return null
  }
  errorMessage.value = ''
  const generation = threadGeneration
  busy.value = true
  try {
    const req: {
      space_path: string
      target_kind: 'WIKI_PROPOSAL'
      parent_comment_id?: string
      anchor_ref?: string
      body: string
    } = {
      space_path: props.spacePath,
      target_kind: 'WIKI_PROPOSAL',
      body: trimmed,
    }
    if (!isGeneralAnchor.value) {
      req.anchor_ref = props.anchorRef
    }
    if (parentId) {
      req.parent_comment_id = parentId
    }
    const created = await props.api.addComment(targetProposalId, req)
    if (props.proposalId !== targetProposalId || generation !== threadGeneration) {
      return null
    }
    if (!created) {
      errorMessage.value = '批注发送失败，尚未发布；内容已保留在输入框中。'
      return null
    }
    commit([...localComments.value, created])
    emit('created', created)
    return created
  } catch (error) {
    if (props.proposalId !== targetProposalId || generation !== threadGeneration) {
      return null
    }
    const detail = error instanceof Error && error.message ? `：${error.message}` : ''
    errorMessage.value = `批注发送失败，尚未发布${detail}；内容已保留在输入框中。`
    return null
  } finally {
    if (generation === threadGeneration) {
      busy.value = false
    }
  }
}

async function submitRoot(): Promise<void> {
  const created = await createComment(draftBody.value, null)
  if (created) {
    draftBody.value = ''
    composerOpen.value = false
  }
}

async function submitReply(rootId: string): Promise<void> {
  const body = replyDrafts.value[rootId] ?? ''
  const created = await createComment(body, rootId)
  if (created) {
    replyDrafts.value = { ...replyDrafts.value, [rootId]: '' }
    replyTarget.value = null
  }
}

function openReply(rootId: string): void {
  replyTarget.value = rootId
  if (!replyDrafts.value[rootId]) {
    replyDrafts.value = { ...replyDrafts.value, [rootId]: '' }
  }
}

function isCollapsed(comment: ReviewComment): boolean {
  return comment.resolved && !expandedResolved.value[comment.comment_id]
}

function expandResolved(commentId: string): void {
  expandedResolved.value = { ...expandedResolved.value, [commentId]: true }
}

function collapseResolved(commentId: string): void {
  expandedResolved.value = { ...expandedResolved.value, [commentId]: false }
}

async function toggleResolved(comment: ReviewComment): Promise<void> {
  const resolved = !comment.resolved
  errorMessage.value = ''
  const targetProposalId = props.proposalId?.trim() ?? ''
  if (!props.api?.resolveComment || targetProposalId === '' || comment.comment_id.startsWith('local-')) {
    errorMessage.value = '当前没有可用的待审提案，状态尚未同步。'
    return
  }
  busy.value = true
  const generation = threadGeneration
  try {
    await props.api.resolveComment(targetProposalId, comment.comment_id, {
      space_path: props.spacePath,
      target_kind: 'WIKI_PROPOSAL',
      resolved,
    })
  } catch (error) {
    if (props.proposalId !== targetProposalId || generation !== threadGeneration) {
      return
    }
    errorMessage.value =
      error instanceof Error && error.message
        ? `状态暂未同步：${error.message}`
        : '状态暂未同步'
    return
  } finally {
    if (generation === threadGeneration) {
      busy.value = false
    }
  }
  if (props.proposalId !== targetProposalId || generation !== threadGeneration) {
    return
  }
  commit(
    localComments.value.map((c) =>
      c.comment_id === comment.comment_id
        ? {
            ...c,
            resolved,
            resolved_by: resolved ? c.author_principal : null,
          }
        : c,
    ),
  )
  expandedResolved.value = {
    ...expandedResolved.value,
    [comment.comment_id]: false,
  }
}

function authorLabel(comment: ReviewComment): string {
  return commentAuthorLabel(comment)
}

defineExpose({
  focusComposer: async () => {
    composerOpen.value = true
    await nextTick()
    composerInput.value?.focus()
  },
})
</script>

<template>
  <div class="comment-thread" data-testid="inline-comment-thread" :data-anchor="anchorRef">
    <div class="comment-anchor-head">
      <span class="comment-anchor-label">{{ anchorLabel }}</span>
      <span class="comment-count" data-testid="comment-thread-count">
        💬 {{ unresolvedHere }}/{{ roots.length }}
      </span>
    </div>

    <p v-if="roots.length === 0" class="comment-empty" data-testid="comment-empty">
      {{ isGeneralAnchor ? '总体讨论暂无批注。' : '此段暂无批注。' }}
    </p>

    <ul class="comment-list">
      <li
        v-for="root in roots"
        :key="root.comment_id"
        class="comment-card"
        :class="{ resolved: root.resolved }"
        :data-testid="`comment-item-${root.comment_id}`"
      >
        <div
          v-if="isCollapsed(root)"
          class="resolved-bar"
          :data-testid="`comment-collapsed-${root.comment_id}`"
        >
          <span class="resolved-bar-text">✓ 已解决 · {{ authorLabel(root) }} · {{ root.body }}</span>
          <span class="resolved-bar-actions">
            <button
              type="button"
              class="link-button"
              :data-testid="`comment-expand-${root.comment_id}`"
              @click="expandResolved(root.comment_id)"
            >
              展开
            </button>
            <button
              type="button"
              class="link-button"
              :disabled="!canComment || busy"
              :data-testid="`comment-reopen-${root.comment_id}`"
              @click="toggleResolved(root)"
            >
              重新打开
            </button>
          </span>
        </div>
        <template v-else>
          <div class="comment-meta">
            <span class="comment-author">{{ authorLabel(root) }}</span>
            <span class="comment-time">{{ root.created_at }}</span>
          </div>
          <p class="comment-body">{{ root.body }}</p>

          <div class="comment-actions">
            <button
              v-if="!root.resolved"
              type="button"
              class="link-button"
              :disabled="!canComment || busy"
              :data-testid="`comment-resolve-${root.comment_id}`"
              @click="toggleResolved(root)"
            >
              标记已解决
            </button>
            <button
              v-else
              type="button"
              class="link-button"
              :disabled="!canComment || busy"
              :data-testid="`comment-reopen-${root.comment_id}`"
              @click="toggleResolved(root)"
            >
              重新打开
            </button>
            <button
              v-if="!root.resolved"
              type="button"
              class="link-button"
              :disabled="!canComment"
              :data-testid="`comment-reply-${root.comment_id}`"
              @click="openReply(root.comment_id)"
            >
              回复
            </button>
            <button
              v-if="root.resolved"
              type="button"
              class="link-button"
              @click="collapseResolved(root.comment_id)"
            >
              收起
            </button>
            <span v-if="root.resolved" class="resolved-tag">已解决</span>
          </div>

          <ul v-if="(repliesByRoot[root.comment_id] ?? []).length > 0" class="reply-list">
            <li
              v-for="reply in repliesByRoot[root.comment_id] ?? []"
              :key="reply.comment_id"
              class="reply-item"
              :data-testid="`reply-item-${reply.comment_id}`"
            >
              <div class="comment-meta">
                <span class="comment-author">{{ authorLabel(reply) }}</span>
                <span class="comment-time">{{ reply.created_at }}</span>
              </div>
              <p class="comment-body">{{ reply.body }}</p>
            </li>
          </ul>

          <div v-if="replyTarget === root.comment_id" class="reply-composer">
            <textarea
              v-model="replyDrafts[root.comment_id]"
              class="comment-input"
              rows="2"
              placeholder="回复此批注…"
              :data-testid="`comment-reply-input-${root.comment_id}`"
            />
            <div class="composer-actions">
              <button
                type="button"
                class="primary-button"
                :disabled="busy || !canComment"
                :data-testid="`comment-reply-submit-${root.comment_id}`"
                @click="submitReply(root.comment_id)"
              >
                发送回复
              </button>
              <button type="button" class="link-button" @click="replyTarget = null">取消</button>
            </div>
          </div>
        </template>
      </li>
    </ul>

    <div class="comment-composer">
      <button
        v-if="!composerOpen"
        type="button"
        class="link-button"
        :disabled="!canComment"
        data-testid="comment-open-composer"
        @click="composerOpen = true"
      >
        + 添加批注
      </button>
      <div v-else class="composer-box">
        <textarea
          ref="composerInput"
          v-model="draftBody"
          class="comment-input"
          rows="2"
          placeholder="在此段落留下批注…"
          :disabled="!canComment"
          data-testid="comment-composer-input"
        />
        <div class="composer-actions">
          <button
            type="button"
            class="primary-button"
            :disabled="busy || !canComment"
            data-testid="comment-submit"
            @click="submitRoot"
          >
            发表批注
          </button>
          <button type="button" class="link-button" @click="composerOpen = false">取消</button>
        </div>
      </div>
    </div>

    <p v-if="errorMessage" class="comment-error" role="alert" data-testid="comment-error">
      {{ errorMessage }}
    </p>
  </div>
</template>

<style scoped>
.comment-thread {
  border: 1px solid var(--erya-border-subtle);
  border-radius: 10px;
  background: var(--erya-bg-surface);
  padding: 10px;
}
.comment-anchor-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12px;
  color: var(--erya-text-secondary);
  margin-bottom: 8px;
}
.comment-anchor-label {
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.comment-count {
  white-space: nowrap;
}
.comment-empty {
  color: #94a3b8;
  font-size: 12px;
  margin: 4px 0 8px;
}
.comment-list,
.reply-list {
  list-style: none;
  margin: 0;
  padding: 0;
}
.comment-card {
  border-top: 1px solid var(--erya-bg-inset);
  border-left: 3px solid #f59e0b;
  padding: 8px 0 8px 8px;
  margin: 6px 0;
  background: #fffbeb;
}
.comment-card.resolved {
  opacity: 0.65;
}
.comment-meta {
  display: flex;
  justify-content: space-between;
  gap: 8px;
  font-size: 11px;
  color: var(--erya-text-muted);
}
.comment-author {
  font-weight: 600;
}
.comment-body {
  margin: 4px 0;
  font-size: 13px;
  white-space: pre-wrap;
  word-break: break-word;
}
.comment-actions {
  display: flex;
  gap: 8px;
  align-items: center;
  font-size: 12px;
}
.reply-list {
  margin-left: 10px;
  border-left: 2px solid var(--erya-border-subtle);
  padding-left: 8px;
  margin-top: 6px;
}
.reply-item {
  padding: 4px 0;
}
.resolved-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  background: var(--erya-bg-inset);
  border-radius: 5px;
  padding: 4px 6px;
  font-size: 11px;
  color: var(--erya-text-secondary);
}
.resolved-bar-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.resolved-bar-actions {
  display: flex;
  gap: 6px;
  flex-shrink: 0;
}
.resolved-tag {
  color: var(--erya-sig-steel-sage);
  font-size: 11px;
}
.link-button {
  border: none;
  background: none;
  color: var(--erya-sig-tactical-ice);
  cursor: pointer;
  padding: 2px 0;
  font-size: 12px;
}
.primary-button {
  border: none;
  border-radius: 6px;
  background: var(--erya-sig-tactical-ice);
  color: var(--erya-bg-surface);
  padding: 5px 10px;
  font-size: 12px;
  cursor: pointer;
}
.primary-button:disabled,
.link-button:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}
.comment-input {
  width: 100%;
  box-sizing: border-box;
  border: 1px solid var(--erya-border-strong);
  border-radius: 6px;
  padding: 6px;
  font-size: 12px;
  margin-top: 4px;
}
.composer-actions {
  display: flex;
  gap: 8px;
  align-items: center;
  margin-top: 6px;
}
.comment-error {
  color: var(--erya-sig-crimson);
  font-size: 12px;
  margin: 6px 0 0;
}
</style>
