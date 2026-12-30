<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import type { OverlayApi } from '../../api/overlay'
import { HttpOverlayApi } from '../../api/overlay'

const props = withDefaults(defineProps<{
  open: boolean
  spacePath?: string
  spaces?: string[]
  api?: OverlayApi
}>(), { spacePath: '/', spaces: () => [] })
const emit = defineEmits<{ (event: 'close'): void; (event: 'created', overlay: unknown): void }>()
const router = useRouter()
const title = ref('')
const description = ref('')
const selectedSpace = ref(props.spacePath)
const error = ref('')
const submitting = ref(false)
const api = computed(() => props.api ?? new HttpOverlayApi())
const availableSpaces = computed(() => props.spaces.length ? props.spaces : [props.spacePath])
watch(() => props.spacePath, (value) => { selectedSpace.value = value })
watch(() => props.open, (open) => { if (open) { error.value = ''; selectedSpace.value = props.spacePath } })

async function submit(): Promise<void> {
  error.value = ''
  if (!title.value.trim()) { error.value = '请输入描图纸标题'; return }
  submitting.value = true
  try {
    const overlay = await api.value.createOverlay({ space_path: selectedSpace.value, title: title.value.trim(), description_markdown: description.value })
    emit('created', overlay)
    emit('close')
    const id = String((overlay as { overlay_id?: string }).overlay_id ?? '')
    await router.push({ path: '/graph', query: { space: selectedSpace.value, ...(id ? { overlay: id } : {}) } })
  } catch (caught) {
    if (caught instanceof Error && 'code' in caught) {
      const code = String((caught as Error & { code?: unknown }).code)
      error.value = code === 'AGENT_MODE_READ_ONLY'
        ? '当前智能体为只读模式，无法创建描图纸'
        : code === 'OVERLAY_STORE_UNAVAILABLE'
          ? '描图纸服务暂不可用，请稍后重试'
          : caught.message
    } else {
      error.value = caught instanceof Error ? caught.message : '创建描图纸失败'
    }
  } finally { submitting.value = false }
}
</script>
<template>
  <div v-if="open" class="overlay-modal-backdrop" data-testid="create-overlay-modal" @click.self="emit('close')">
    <form class="overlay-modal" role="dialog" aria-labelledby="create-overlay-title" @submit.prevent="submit">
      <header><strong id="create-overlay-title">◫ 新建描图纸</strong><button type="button" aria-label="关闭" @click="emit('close')">✕</button></header>
      <label>目标目录<select v-model="selectedSpace" data-testid="overlay-space"><option v-for="space in availableSpaces" :key="space" :value="space">{{ space }}</option></select></label>
      <small>单目录主权：创建后不可迁移目录</small>
      <label>描图标题<input v-model="title" data-testid="overlay-title" required /></label>
      <label>描图说明（Markdown）<textarea v-model="description" data-testid="overlay-description" rows="4" /></label>
      <p v-if="error" role="alert" data-testid="overlay-error">{{ error }}</p>
      <footer><button type="button" @click="emit('close')">取消</button><button type="submit" :disabled="submitting">创建并进入图谱叠影 →</button></footer>
    </form>
  </div>
</template>
<style scoped>
.overlay-modal-backdrop { position: fixed; inset: 0; display: grid; place-items: center; background: rgba(0,0,0,.48); z-index: 70; }
.overlay-modal { width: min(520px, calc(100vw - 32px)); background: #1b2638; color: #dce5f0; border: 1px solid #8db4d6; display: grid; gap: 12px; padding: 14px; }
.overlay-modal header, .overlay-modal footer { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
.overlay-modal label { display: grid; gap: 5px; font-size: 12px; } .overlay-modal input, .overlay-modal select, .overlay-modal textarea { background: #111a29; color: inherit; border: 1px solid #4d7396; padding: 7px; }
.overlay-modal button { padding: 6px 10px; } .overlay-modal [role='alert'] { color: #f3a6a6; }
</style>
