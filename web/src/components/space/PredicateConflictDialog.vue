<script setup lang="ts">
import { computed, reactive, watch } from 'vue'
import type { PredicateConflict } from '../../api/wiki'

const props = withDefaults(
  defineProps<{
    conflicts: PredicateConflict[]
    importSpaces?: string[]
    importAliases?: Record<string, Record<string, string>>
    busy?: boolean
    error?: string
  }>(),
  { importSpaces: () => [], importAliases: () => ({}), busy: false, error: '' },
)

const emit = defineEmits<{
  (e: 'resolve', aliases: Record<string, Record<string, string>>): void
  (e: 'cancel'): void
}>()

const aliases = reactive<Record<string, string>>({})
const selectedOriginals = reactive<Record<string, string>>({})

interface ConflictRow {
  predicate: string
  sourceSpace: string
  key: string
  index: number
  originals: string[]
}

function originalsFor(sourceSpace: string, predicate: string): string[] {
  const sourceAliases = props.importAliases[sourceSpace] ?? {}
  const matches: string[] = []
  for (const [original, effective] of Object.entries(sourceAliases)) {
    if ((effective ?? '').trim() === predicate && original.trim() !== '') {
      matches.push(original.trim())
    }
  }
  matches.sort()
  if (matches.length > 0) return matches
  return [predicate]
}

const groups = computed(() => {
  const imported = props.importSpaces.map((space) => space.trim()).filter((space) => space !== '')
  return props.conflicts
    .map((conflict) => {
      const predicate = (conflict.predicate ?? '').trim()
      const declared = Array.isArray(conflict.spaces)
        ? conflict.spaces.map((space) => space.trim()).filter((space) => space !== '')
        : []
      const matched = imported.length
        ? declared.filter((space) => imported.includes(space))
        : declared
      const spaces = matched.length ? matched : declared
      const sources = spaces.length ? spaces : ['']
      return { predicate, sources }
    })
    .filter((group) => group.predicate !== '')
})

const rows = computed<ConflictRow[]>(() => {
  const out: Omit<ConflictRow, 'index'>[] = []
  for (const group of groups.value) {
    for (const sourceSpace of group.sources) {
      out.push({
        predicate: group.predicate,
        sourceSpace,
        key: `${sourceSpace}::${group.predicate}`,
        originals: originalsFor(sourceSpace, group.predicate),
      })
    }
  }
  return out.map((row, index) => ({ ...row, index }))
})

function originalFor(row: ConflictRow): string {
  const selected = selectedOriginals[row.key]
  if (selected && row.originals.includes(selected)) return selected
  return row.originals[0] ?? row.predicate
}

function groupMessage(group: { predicate: string; sources: string[] }): string {
  const entries = group.sources.map((sourceSpace) => ({
    sourceSpace,
    alias: (aliases[`${sourceSpace}::${group.predicate}`] ?? '').trim(),
  }))
  if (entries.every((entry) => entry.alias === '')) {
    return `请为冲突关系「${group.predicate}」的至少一个引入来源填写新的别名。`
  }
  for (const entry of entries) {
    if (entry.alias === '') continue
    if (entry.alias === group.predicate) {
      return `别名不能与冲突关系「${group.predicate}」同名，请换一个名称。`
    }
  }
  const effectiveNames = new Set<string>()
  for (const entry of entries) {
    const name = entry.alias || group.predicate
    if (effectiveNames.has(name)) {
      return `冲突关系「${group.predicate}」的各个引入来源不能使用相同的有效名称。`
    }
    effectiveNames.add(name)
  }
  return ''
}

const validationMessage = computed(() => {
  if (groups.value.length === 0) return '没有需要化解的同名关系冲突。'
  for (const group of groups.value) {
    const message = groupMessage(group)
    if (message !== '') return message
  }
  return ''
})

const canResolve = computed(
  () => !props.busy && rows.value.length > 0 && validationMessage.value === '',
)

watch(
  () => rows.value.map((row) => `${row.key}|${row.originals.join(',')}`),
  () => {
    const active = new Set(rows.value.map((row) => row.key))
    for (const key of Object.keys(aliases)) {
      if (!active.has(key)) delete aliases[key]
    }
    for (const key of Object.keys(selectedOriginals)) {
      if (!active.has(key)) delete selectedOriginals[key]
    }
    for (const row of rows.value) {
      if (aliases[row.key] === undefined) aliases[row.key] = ''
      if (
        !selectedOriginals[row.key] ||
        !row.originals.includes(selectedOriginals[row.key])
      ) {
        selectedOriginals[row.key] = row.originals[0] ?? row.predicate
      }
    }
  },
  { immediate: true },
)

function submit(): void {
  if (!canResolve.value) return
  const out: Record<string, Record<string, string>> = {}
  for (const row of rows.value) {
    const alias = (aliases[row.key] ?? '').trim()
    if (alias !== '') {
      const original = originalFor(row)
      const bucket = out[row.sourceSpace] ?? (out[row.sourceSpace] = {})
      bucket[original] = alias
    }
  }
  emit('resolve', out)
}
</script>

<template>
  <div class="conflict-backdrop" data-testid="predicate-conflict-dialog">
    <section class="conflict-dialog" role="dialog" aria-modal="true" aria-labelledby="conflict-title">
      <header class="conflict-dialog__header">
        <h3 id="conflict-title">发现同名关系冲突</h3>
        <p class="conflict-dialog__hint">
          引入的外部词表与当前目录存在同名关系。请为需要改名的引入来源填写新别名（可保留其中一个来源不变），保存后将自动重试。
        </p>
      </header>

      <ul class="conflict-dialog__list">
        <li
          v-for="row in rows"
          :key="row.key"
          class="conflict-row"
          :data-testid="`conflict-row-${row.index}`"
        >
          <div class="conflict-row__meta">
            <span class="conflict-row__name">{{ row.predicate }}</span>
            <span v-if="row.sourceSpace" class="conflict-row__spaces">
              引入来源：{{ row.sourceSpace }}
            </span>
            <span v-else class="conflict-row__spaces">引入来源：未指定目录</span>
          </div>
          <label v-if="row.originals.length > 1" class="conflict-row__field">
            <span>要改名的原始关系（当前目录中有多个原始关系映射到该名称）</span>
            <select
              v-model="selectedOriginals[row.key]"
              :data-testid="`conflict-original-${row.index}`"
              :disabled="busy"
            >
              <option v-for="original in row.originals" :key="original" :value="original">
                {{ original }}
              </option>
            </select>
          </label>
          <p
            v-else-if="originalFor(row) !== row.predicate"
            class="conflict-row__original"
            :data-testid="`conflict-original-label-${row.index}`"
          >
            原名：{{ originalFor(row) }}
          </p>
          <label class="conflict-row__field">
            <span>新别名（留空表示保留原名称）</span>
            <input
              v-model="aliases[row.key]"
              :data-testid="`conflict-alias-${row.index}`"
              :placeholder="`为「${originalFor(row)}」填写新名称`"
              :disabled="busy"
            />
          </label>
        </li>
      </ul>

      <p
        v-if="validationMessage"
        class="conflict-dialog__validation"
        data-testid="conflict-validation"
      >
        {{ validationMessage }}
      </p>
      <p v-if="error" class="conflict-dialog__error" data-testid="conflict-error" role="alert">
        {{ error }}
      </p>

      <footer class="conflict-dialog__actions">
        <button
          type="button"
          class="conflict-dialog__btn"
          data-testid="conflict-cancel"
          :disabled="busy"
          @click="emit('cancel')"
        >
          取消引入
        </button>
        <button
          type="button"
          class="conflict-dialog__btn conflict-dialog__btn--primary"
          data-testid="conflict-resolve"
          :disabled="!canResolve"
          @click="submit"
        >
          应用别名并重试保存
        </button>
      </footer>
    </section>
  </div>
</template>

<style scoped>
.conflict-backdrop { position: fixed; inset: 0; background: rgba(4, 9, 16, 0.72); display: flex; align-items: center; justify-content: center; z-index: 40; padding: 20px; }
.conflict-dialog { width: min(560px, 100%); max-height: 90vh; overflow-y: auto; background: var(--erya-bg-surface); border: 1px solid var(--erya-border-strong); padding: 16px; color: var(--erya-text-primary); }
.conflict-dialog__header h3 { margin: 0 0 6px; font-family: var(--erya-font-display); font-size: 15px; }
.conflict-dialog__hint { margin: 0 0 12px; font-size: 12px; color: var(--erya-text-secondary); }
.conflict-dialog__list { list-style: none; margin: 0 0 12px; padding: 0; display: flex; flex-direction: column; gap: 10px; }
.conflict-row { border: 1px solid var(--erya-border-subtle); padding: 10px; display: flex; flex-direction: column; gap: 8px; }
.conflict-row__meta { display: flex; flex-wrap: wrap; gap: 8px; align-items: baseline; }
.conflict-row__name { font-size: 13px; font-weight: 600; }
.conflict-row__spaces { font-size: 11px; color: var(--erya-text-muted); }
.conflict-row__original { margin: 0; font-size: 11px; color: var(--erya-text-muted); }
.conflict-row__field { display: flex; flex-direction: column; gap: 4px; font-size: 12px; color: var(--erya-text-secondary); }
.conflict-row__field input,
.conflict-row__field select { background: var(--erya-bg-inset); border: 1px solid var(--erya-border-strong); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 8px; }
.conflict-dialog__validation { margin: 0 0 8px; font-size: 12px; color: #e2cb9b; }
.conflict-dialog__error { margin: 0 0 8px; font-size: 12px; color: #e4b6b8; }
.conflict-dialog__actions { display: flex; justify-content: flex-end; gap: 10px; }
.conflict-dialog__btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 14px; cursor: pointer; }
.conflict-dialog__btn:disabled { opacity: 0.45; cursor: not-allowed; }
.conflict-dialog__btn--primary:not(:disabled) { border-color: var(--erya-signal-ice); color: #bfe3f2; }
</style>
