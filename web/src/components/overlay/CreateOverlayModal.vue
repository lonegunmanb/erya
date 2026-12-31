<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import type { OverlayApi, OverlayMeta } from '../../api/overlay'
import { HttpOverlayApi } from '../../api/overlay'
import { setActiveOverlay } from '../../stores/overlay'

const props = withDefaults(defineProps<{
  open: boolean
  spacePath?: string
  spaces?: string[]
  api?: OverlayApi
}>(), { spacePath: '/', spaces: () => [] })
const emit = defineEmits<{ (event: 'close'): void; (event: 'created', overlay: OverlayMeta): void }>()
const router = useRouter()
const title = ref('')
const description = ref('')
const selectedSpace = ref(props.spacePath)
const error = ref('')
const submitting = ref(false)
const api = computed(() => props.api ?? new HttpOverlayApi())
const availableSpaces = computed(() => {
  const options = props.spaces.filter((space) => space.trim() !== '')
  if (props.spacePath && !options.includes(props.spacePath)) {
    return [props.spacePath, ...options]
  }
  return options.length > 0 ? options : [props.spacePath]
})

watch(() => props.spacePath, (value) => {
  selectedSpace.value = value
})
watch(() => props.open, (open) => {
  if (open) {
    error.value = ''
    selectedSpace.value = props.spacePath
  }
})

function errorMessage(caught: unknown): string {
  const code = caught instanceof Error && 'code' in caught
    ? String((caught as Error & { code?: unknown }).code)
    : ''
  switch (code) {
    case 'AGENT_MODE_READ_ONLY':
      return '当前智能体为只读模式，无法创建描图纸'
    case 'OVERLAY_STORE_UNAVAILABLE':
      return '描图纸服务暂不可用，请稍后重试'
    case 'SPACE_NOT_FOUND':
      return '目标目录空间不存在，请重新选择'
    case 'SPACE_ARCHIVED':
      return '目标目录空间已归档，无法新建描图纸'
    default:
      return caught instanceof Error ? caught.message : '创建描图纸失败'
  }
}

async function submit(): Promise<void> {
  error.value = ''
  const trimmedTitle = title.value.trim()
  if (!trimmedTitle) {
    error.value = '请输入描图纸标题'
    return
  }
  if (submitting.value) return
  submitting.value = true
  try {
    const overlay = await api.value.createOverlay({
      space_path: selectedSpace.value,
      title: trimmedTitle,
      description_markdown: description.value,
    })
    setActiveOverlay(overlay)
    emit('created', overlay)
    emit('close')
    const id = String(overlay.overlay_id ?? '')
    await router.push({
      path: '/graph',
      query: { space: selectedSpace.value, ...(id ? { overlay: id } : {}) },
    })
    title.value = ''
    description.value = ''
  } catch (caught) {
    error.value = errorMessage(caught)
  } finally {
    submitting.value = false
  }
}
</script>
<template>
  <div
    v-if="open"
    class="overlay-modal-backdrop"
    data-testid="create-overlay-modal"
    @click.self="emit('close')"
  >
    <form
      class="overlay-modal"
      role="dialog"
      aria-modal="true"
      aria-labelledby="create-overlay-title"
      @submit.prevent="submit"
    >
      <header class="overlay-modal__head">
        <strong id="create-overlay-title" class="overlay-modal__title">◫ 新建描图纸 (Tracing Overlay)</strong>
        <button type="button" class="overlay-btn overlay-btn--sm" @click="emit('close')">✕ 关闭</button>
      </header>
      <div class="overlay-modal__body">
        <div class="overlay-field">
          <label class="overlay-field__label" for="overlay-target-space">目标目录空间 (Target Space)</label>
          <select id="overlay-target-space" v-model="selectedSpace" class="overlay-field__input" data-testid="overlay-space">
            <option v-for="space in availableSpaces" :key="space" :value="space">{{ space }}</option>
          </select>
          <small class="overlay-field__hint">单目录主权：创建后不可迁移目录</small>
        </div>
        <div class="overlay-field">
          <label class="overlay-field__label" for="overlay-title-input">描图纸标题</label>
          <input
            id="overlay-title-input"
            v-model="title"
            class="overlay-field__input"
            type="text"
            data-testid="overlay-title"
            placeholder="例如：2025Q2 生物医药并购披露抽取"
            autocomplete="off"
          />
        </div>
        <div class="overlay-field">
          <label class="overlay-field__label" for="overlay-desc-input">描图说明 (支持 Markdown)</label>
          <textarea
            id="overlay-desc-input"
            v-model="description"
            class="overlay-field__input overlay-field__textarea"
            data-testid="overlay-description"
            rows="4"
            placeholder="- 目标：核验并购事件与关联实体供应链边"
          />
        </div>
        <p class="overlay-modal__note">
          创建后将基于 <code>{{ selectedSpace }}</code> 挂载独立 Working Buffer，支持随时在图谱叠影与词条编辑间切换。
        </p>
        <p v-if="error" class="overlay-modal__error" role="alert" data-testid="overlay-error">{{ error }}</p>
      </div>
      <footer class="overlay-modal__foot">
        <button type="button" class="overlay-btn" @click="emit('close')">取消</button>
        <button type="submit" class="overlay-btn overlay-btn--sage" :disabled="submitting">
          {{ submitting ? '创建中…' : '创建并进入图谱叠影 →' }}
        </button>
      </footer>
    </form>
  </div>
</template>
<style scoped>
.overlay-modal-backdrop {
  position: fixed;
  inset: 0;
  z-index: 60;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(9, 14, 21, 0.76);
}

.overlay-modal {
  display: flex;
  flex-direction: column;
  width: 560px;
  max-width: calc(100vw - 32px);
  background: #1B2638;
  border: 1px solid #4D7396;
  border-radius: 0;
  box-shadow: 0 16px 40px rgba(0, 0, 0, 0.6);
  color: #DCE5F0;
}

.overlay-modal__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 10px 14px;
  background: #151E2C;
  border-bottom: 1px solid #2F3F57;
}

.overlay-modal__title {
  font-family: var(--erya-font-display, 'Chakra Petch', 'Noto Sans SC', sans-serif);
  font-size: 14.5px;
  font-weight: 700;
  color: #DCE5F0;
}

.overlay-modal__body {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 14px;
}

.overlay-field {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.overlay-field__label {
  display: block;
  font-family: var(--erya-font-mono, 'JetBrains Mono', monospace);
  font-size: 10.5px;
  font-weight: 700;
  color: #8C9BAE;
}

.overlay-field__input {
  width: 100%;
  box-sizing: border-box;
  padding: 7px 10px;
  background: #121A26;
  border: 1px solid #2F3F57;
  border-radius: 0;
  color: #DCE5F0;
  font-family: inherit;
  font-size: 12.5px;
  outline: none;
}

.overlay-field__input:focus {
  border-color: #4D7396;
}

.overlay-field__textarea {
  font-family: var(--erya-font-mono, 'JetBrains Mono', monospace);
  font-size: 12px;
  line-height: 1.55;
  resize: vertical;
}

.overlay-field__hint {
  font-size: 10.5px;
  color: #8394A9;
}

.overlay-modal__note {
  margin: 0;
  padding: 8px 10px;
  background: #121A26;
  border: 1px solid #222F42;
  font-size: 11.5px;
  color: #8C9BAE;
}

.overlay-modal__note code {
  color: #8DB4D6;
}

.overlay-modal__error {
  margin: 0;
  padding: 8px 10px;
  border-left: 2px solid #9E3E42;
  background: rgba(158, 62, 66, 0.16);
  color: #DF7B7E;
  font-size: 12px;
}

.overlay-modal__foot {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  padding: 10px 14px;
  background: #151E2C;
  border-top: 1px solid #2F3F57;
}

.overlay-btn {
  height: 28px;
  padding: 0 10px;
  display: inline-flex;
  align-items: center;
  gap: 5px;
  background: #1B2638;
  border: 1px solid #2F3F57;
  border-radius: 0;
  color: #C2CCD9;
  font-size: 11.5px;
  font-weight: 600;
  white-space: nowrap;
  cursor: pointer;
}

.overlay-btn:hover:not(:disabled) {
  border-color: #8DB4D6;
}

.overlay-btn:disabled {
  opacity: 0.55;
  cursor: default;
}

.overlay-btn--sm {
  height: 24px;
  padding: 0 8px;
  font-size: 11px;
}

.overlay-btn--sage {
  background: #366453;
  border-color: #7EC4A7;
  color: #ECF6F2;
  font-weight: 700;
}

.overlay-btn--sage:hover:not(:disabled) {
  background: #427562;
}
</style>
