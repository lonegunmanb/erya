<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import type { MediaTimestamp, WikiApi, WikiObservation } from '../../api/wiki'
import { HttpWikiApi, blobStreamPath, mediaCategoryLabel } from '../../api/wiki'
import { validateExternalUrl } from './markdown'

const props = defineProps<{
  observation: WikiObservation
  observationId?: string
  api?: WikiApi
}>()

const mediaEl = ref<HTMLMediaElement | null>(null)
const resolvedCategory = ref('')
const declaredCategory = computed(() => (props.observation.media_category ?? '').trim().toUpperCase())
const category = computed(() => declaredCategory.value || resolvedCategory.value)
let metaToken = 0
let metaAbort: AbortController | null = null

watch(
  () => [props.observation, props.observationId] as const,
  async () => {
    metaAbort?.abort()
    metaAbort = null
    resolvedCategory.value = ''
    const token = ++metaToken
    const id = (props.observation.blob_id ?? '').trim()
    if (!id || declaredCategory.value) {
      return
    }
    const controller = new AbortController()
    metaAbort = controller
    try {
      const client = props.api ?? new HttpWikiApi()
      const meta = await client.getBlobMeta(id, { signal: controller.signal })
      if (token !== metaToken) {
        return
      }
      resolvedCategory.value = (meta.media_category ?? '').trim().toUpperCase()
    } catch (error) {
      if (token !== metaToken) {
        return
      }
      if ((error as { name?: string } | null)?.name === 'AbortError') {
        return
      }
      resolvedCategory.value = ''
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  metaToken++
  metaAbort?.abort()
})
const safeExternalUrl = computed(() => validateExternalUrl(props.observation.external_url))
const blobId = computed(() => (props.observation.blob_id ?? '').trim())
const mediaSrc = computed(() => (blobId.value ? blobStreamPath(blobId.value) : ''))
const isAudio = computed(() => category.value === 'AUDIO')
const isVideo = computed(() => category.value === 'VIDEO')
const timestamps = computed<MediaTimestamp[]>(() =>
  Array.isArray(props.observation.timestamps) ? props.observation.timestamps : [],
)
const hasBlob = computed(() => blobId.value !== '')
const externalLabel = computed(() =>
  category.value === 'LINK' ? '↗ 打开原网页' : '↗ 跳转到原文件',
)
const blobLinkLabel = computed(() =>
  category.value === 'IMAGE' ? '↗ 查看原图' : '↗ 查看原文件',
)
const hasInvalidExternalUrl = computed(
  () => (props.observation.external_url ?? '').trim() !== '' && safeExternalUrl.value === null,
)

function formatTime(offsetSec: number): string {
  const safe = Number.isFinite(offsetSec) && offsetSec > 0 ? Math.floor(offsetSec) : 0
  const minutes = Math.floor(safe / 60)
  const seconds = safe % 60
  return `${String(minutes).padStart(2, '0')}:${String(seconds).padStart(2, '0')}`
}

function jumpTo(timestamp: MediaTimestamp): void {
  const el = mediaEl.value
  if (!el) {
    return
  }
  try {
    el.currentTime = Math.max(0, timestamp.offset_sec)
    const playResult = el.play()
    if (playResult && typeof playResult.catch === 'function') {
      playResult.catch(() => undefined)
    }
  } catch {
    // Media playback may be unavailable in headless environments.
  }
}
</script>

<template>
  <section class="media-evidence" :data-observation-id="observationId ?? ''">
    <header class="media-evidence__header">
      <div class="media-evidence__title">
        <span class="media-evidence__glyph" aria-hidden="true">◉</span>
        <span>{{ observation.title || '原始依据' }}</span>
      </div>
      <span class="media-evidence__badge">{{ mediaCategoryLabel(category) }}</span>
    </header>

    <template v-if="hasBlob">
      <audio
        v-if="isAudio"
        ref="mediaEl"
        class="media-evidence__media"
        controls
        preload="metadata"
        :src="mediaSrc"
      ></audio>
      <video
        v-else-if="isVideo"
        ref="mediaEl"
        class="media-evidence__media"
        controls
        preload="metadata"
        :src="mediaSrc"
      ></video>
    </template>

    <ul v-if="timestamps.length > 0" class="media-evidence__timestamps">
      <li v-for="(stamp, index) in timestamps" :key="`${stamp.offset_sec}-${index}`">
        <button type="button" class="media-evidence__stamp" @click="jumpTo(stamp)">
          <span class="media-evidence__time">{{ formatTime(stamp.offset_sec) }}</span>
          <span>{{ stamp.label }}</span>
        </button>
      </li>
    </ul>

    <div class="media-evidence__links">
      <a
        v-if="safeExternalUrl"
        class="media-evidence__link"
        :href="safeExternalUrl"
        target="_blank"
        rel="noopener noreferrer"
      >
        {{ externalLabel }}
      </a>
      <span v-else-if="hasInvalidExternalUrl" class="media-evidence__blocked">
        外部链接不可用
      </span>
      <a
        v-if="hasBlob && !safeExternalUrl"
        class="media-evidence__link"
        :href="mediaSrc"
        target="_blank"
        rel="noopener noreferrer"
      >
        {{ blobLinkLabel }}
      </a>
      <p v-if="!safeExternalUrl && !hasBlob" class="media-evidence__empty">
        暂无可展示的依据内容
      </p>
    </div>
  </section>
</template>

<style scoped>
.media-evidence {
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  padding: 12px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.media-evidence__header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
}

.media-evidence__title {
  display: flex;
  align-items: center;
  gap: 6px;
  color: var(--erya-text-primary);
  font-family: var(--erya-font-display);
  font-size: 13px;
}

.media-evidence__glyph {
  color: var(--erya-signal-ice);
}

.media-evidence__badge {
  border: 1px solid var(--erya-border-strong);
  color: var(--erya-text-secondary);
  font-size: 11px;
  padding: 1px 6px;
  white-space: nowrap;
}

.media-evidence__media {
  width: 100%;
  max-height: 220px;
  background: #0b111a;
}

.media-evidence__timestamps {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.media-evidence__stamp {
  width: 100%;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 5px 8px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-surface);
  color: var(--erya-text-primary);
  font-family: var(--erya-font-body);
  font-size: 12px;
  text-align: left;
  cursor: pointer;
}

.media-evidence__stamp:hover {
  border-color: var(--erya-border-strong);
  background: var(--erya-bg-elevated);
}

.media-evidence__time {
  font-family: var(--erya-font-mono);
  color: var(--erya-signal-ice);
}

.media-evidence__links {
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 12px;
}

.media-evidence__link {
  color: var(--erya-signal-ice);
  text-decoration: none;
}

.media-evidence__link:hover {
  text-decoration: underline;
}

.media-evidence__blocked,
.media-evidence__empty {
  color: var(--erya-text-muted);
  margin: 0;
}
</style>
