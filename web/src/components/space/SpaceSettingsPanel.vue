<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import type {
  CatalogResp,
  CatalogSpaceNode,
  PackageImport,
  PredicateConflict,
  WikiApi,
} from '../../api/wiki'
import { HttpWikiApi, isApiError } from '../../api/wiki'
import { sessionState } from '../../api/session'
import PredicateConflictDialog from './PredicateConflictDialog.vue'

type ImportMode = 'ONTOLOGY_AND_RULES' | 'ONTOLOGY_RULES_AND_FACTS'

interface ImportRow {
  space_path: string
  mode: ImportMode
  predicate_aliases: Record<string, string>
}

const props = withDefaults(
  defineProps<{
    api?: WikiApi
    spacePath?: string
    catalog?: CatalogResp | null
    canGovern?: boolean
    currentPrincipalKind?: string
  }>(),
  { canGovern: true },
)

const emit = defineEmits<{
  (e: 'saved', kind: string): void
}>()

const fallbackApi = new HttpWikiApi()
const apiClient = computed<WikiApi>(() => props.api ?? fallbackApi)
const loadedCatalog = ref<CatalogResp | null>(null)
const catalogLoading = ref(false)
const catalogError = ref('')

const packageVisibility = ref('INTERNAL')
const defaultObjectVisibility = ref('INTERNAL')
const agentMode = ref('')
const vaultFence = ref(false)
const allowAutoSpawn = ref(true)
const savedAllowAutoSpawn = ref<boolean | null>(null)
const spawnPolicyScope = ref('')
const spawnPolicyStatus = ref<'idle' | 'loading' | 'loaded' | 'error'>('idle')
const spawnPolicyError = ref('')
const spawnPolicyLoading = ref(false)
const importRows = ref<ImportRow[]>([])
const savedPackageVisibility = ref('INTERNAL')

const busy = ref(false)
const alertMessage = ref('')
const alertKind = ref<'error' | 'info'>('info')

const conflictDialogOpen = ref(false)
const conflicts = ref<PredicateConflict[]>([])
const pendingImports = ref<ImportRow[] | null>(null)
const pendingImportScope = ref('')
const conflictBusy = ref(false)
const conflictError = ref('')
let importRequestToken = 0
let spawnPolicyToken = 0

const catalog = computed<CatalogResp | null>(() => props.catalog ?? loadedCatalog.value)
const spaceNode = computed<CatalogSpaceNode | null>(() => {
  const path = (props.spacePath ?? '').trim()
  if (!path) return null
  return catalog.value?.catalog?.spaces?.[path] ?? null
})

const effectivePrincipalKind = computed(() =>
  (props.currentPrincipalKind ?? sessionState.principalKind).trim().toUpperCase(),
)
const isAgentPrincipal = computed(() => {
  const kind = effectivePrincipalKind.value
  return kind !== '' && kind !== 'USER' && kind !== 'HUMAN'
})
const guardMessage = computed(() => {
  if (!props.canGovern) return '仅人类目录管理员可修改目录设置。'
  if (isAgentPrincipal.value) return '仅人类目录管理员可修改目录设置，AI 助手不能操作。'
  return ''
})
const canEdit = computed(() => guardMessage.value === '' && !busy.value)
const canEditAutoSpawn = computed(
  () =>
    canEdit.value &&
    !spawnPolicyLoading.value &&
    spawnPolicyStatus.value === 'loaded' &&
    spawnPolicyScope.value === (props.spacePath ?? '').trim(),
)

const privateSwitchPending = computed(
  () => packageVisibility.value === 'PRIVATE' && savedPackageVisibility.value !== 'PRIVATE',
)

const hasSpace = computed(() => (props.spacePath ?? '').trim() !== '')

function normalizeAliases(raw: PackageImport['predicate_aliases']): Record<string, string> {
  if (!raw) return {}
  if (Array.isArray(raw)) {
    const out: Record<string, string> = {}
    for (const item of raw) {
      if (item && typeof item.from === 'string' && typeof item.to === 'string' && item.from.trim() !== '') {
        out[item.from.trim()] = item.to.trim()
      }
    }
    return out
  }
  const out: Record<string, string> = {}
  for (const [key, value] of Object.entries(raw)) {
    if (typeof value === 'string' && key.trim() !== '') {
      out[key.trim()] = value.trim()
    }
  }
  return out
}

function normalizeMode(raw?: string): ImportMode {
  return raw === 'ONTOLOGY_RULES_AND_FACTS' ? 'ONTOLOGY_RULES_AND_FACTS' : 'ONTOLOGY_AND_RULES'
}

function applySpaceNode(node: CatalogSpaceNode | null): void {
  if (!node) {
    packageVisibility.value = 'INTERNAL'
    defaultObjectVisibility.value = 'INTERNAL'
    agentMode.value = ''
    vaultFence.value = false
    if (!apiClient.value.getSpaceSpawnPolicy) {
      allowAutoSpawn.value = true
      savedAllowAutoSpawn.value = true
    }
    importRows.value = []
    savedPackageVisibility.value = 'INTERNAL'
    return
  }
  packageVisibility.value = node.package_visibility || 'INTERNAL'
  defaultObjectVisibility.value = node.default_object_visibility || 'INTERNAL'
  agentMode.value = typeof node.explicit_agent_mode === 'string' ? node.explicit_agent_mode : ''
  vaultFence.value = node.vault_fence === true
  if (!apiClient.value.getSpaceSpawnPolicy && typeof node.allow_auto_spawn === 'boolean') {
    allowAutoSpawn.value = node.allow_auto_spawn
    savedAllowAutoSpawn.value = node.allow_auto_spawn
  }
  savedPackageVisibility.value = packageVisibility.value
  importRows.value = (Array.isArray(node.imports) ? node.imports : []).map((imp) => ({
    space_path: (imp.space_path ?? '').trim(),
    mode: normalizeMode(imp.mode),
    predicate_aliases: normalizeAliases(imp.predicate_aliases),
  }))
}

watch(
  () => [spaceNode.value, props.spacePath] as const,
  () => applySpaceNode(spaceNode.value),
  { immediate: true },
)

watch(
  () => (props.spacePath ?? '').trim(),
  () => {
    importRequestToken += 1
    spawnPolicyToken += 1
    pendingImports.value = null
    pendingImportScope.value = ''
    conflictDialogOpen.value = false
    conflicts.value = []
    conflictError.value = ''
    conflictBusy.value = false
    busy.value = false
    alertMessage.value = ''
    savedAllowAutoSpawn.value = null
    spawnPolicyScope.value = ''
    spawnPolicyStatus.value = 'idle'
    spawnPolicyError.value = ''
    allowAutoSpawn.value = false
    void loadSpawnPolicy()
  },
  { flush: 'sync' },
)

async function loadSpawnPolicy(): Promise<void> {
  const path = (props.spacePath ?? '').trim()
  if (!path) {
    allowAutoSpawn.value = true
    savedAllowAutoSpawn.value = null
    spawnPolicyScope.value = ''
    spawnPolicyStatus.value = 'idle'
    spawnPolicyError.value = ''
    return
  }
  const getter = apiClient.value.getSpaceSpawnPolicy
  if (!getter) {
    const fallback =
      typeof spaceNode.value?.allow_auto_spawn === 'boolean'
        ? spaceNode.value.allow_auto_spawn
        : true
    allowAutoSpawn.value = fallback
    savedAllowAutoSpawn.value = fallback
    spawnPolicyScope.value = path
    spawnPolicyStatus.value = 'loaded'
    spawnPolicyError.value = ''
    return
  }
  const token = ++spawnPolicyToken
  spawnPolicyLoading.value = true
  spawnPolicyStatus.value = 'loading'
  spawnPolicyError.value = ''
  try {
    const resp = await getter.call(apiClient.value, path)
    if (token !== spawnPolicyToken || (props.spacePath ?? '').trim() !== path) return
    if (resp && typeof resp.allow_auto_spawn === 'boolean') {
      allowAutoSpawn.value = resp.allow_auto_spawn
      savedAllowAutoSpawn.value = resp.allow_auto_spawn
      spawnPolicyScope.value = path
      spawnPolicyStatus.value = 'loaded'
      spawnPolicyError.value = ''
    } else {
      savedAllowAutoSpawn.value = null
      spawnPolicyScope.value = ''
      spawnPolicyStatus.value = 'error'
      spawnPolicyError.value = '自动建单策略响应无效，请稍后重试。'
    }
  } catch (error) {
    if (token !== spawnPolicyToken || (props.spacePath ?? '').trim() !== path) return
    savedAllowAutoSpawn.value = null
    spawnPolicyScope.value = ''
    spawnPolicyStatus.value = 'error'
    spawnPolicyError.value = humanize(error, '加载自动建单策略失败，请稍后重试。')
  } finally {
    if (token === spawnPolicyToken) {
      spawnPolicyLoading.value = false
    }
  }
}

async function loadCatalog(): Promise<void> {
  if (props.catalog) return
  if (!hasSpace.value) return
  const getter = apiClient.value.getCatalog
  if (!getter) {
    catalogError.value = '当前环境暂不支持读取目录信息。'
    return
  }
  catalogLoading.value = true
  catalogError.value = ''
  try {
    const response = await getter.call(apiClient.value)
    loadedCatalog.value = response ?? null
  } catch (error) {
    catalogError.value = isApiError(error, 403)
      ? '当前无权查看该目录设置。'
      : '目录设置加载失败，请稍后重试。'
  } finally {
    catalogLoading.value = false
  }
}

function setAlert(kind: 'error' | 'info', message: string): void {
  alertKind.value = kind
  alertMessage.value = message
}

async function saveVisibility(): Promise<void> {
  if (!canEdit.value) {
    setAlert('error', guardMessage.value || '当前无法保存目录可见性。')
    return
  }
  if (privateSwitchPending.value) {
    setAlert('info', '切换为封闭私有前请先确认内部全部实体将对外部隐藏。')
    return
  }
  const setter = apiClient.value.setSpaceVisibility
  if (!setter) {
    setAlert('error', '当前环境暂不支持修改目录可见性。')
    return
  }
  busy.value = true
  alertMessage.value = ''
  try {
    await setter.call(apiClient.value, {
      space_path: (props.spacePath ?? '').trim(),
      package_visibility: packageVisibility.value,
      default_object_visibility: defaultObjectVisibility.value,
    })
    savedPackageVisibility.value = packageVisibility.value
    setAlert('info', '目录可见性已保存。')
    emit('saved', 'visibility')
  } catch (error) {
    setAlert('error', humanize(error, '保存目录可见性失败，请稍后重试。'))
  } finally {
    busy.value = false
  }
}

function confirmPrivateSwitch(): void {
  if (!canEdit.value) return
  savedPackageVisibility.value = 'PRIVATE'
  void saveVisibility()
}

async function saveAgentMode(): Promise<void> {
  if (!canEdit.value) {
    setAlert('error', guardMessage.value || '当前无法保存 AI 写入档位。')
    return
  }
  const setter = apiClient.value.setAgentMode
  if (!setter) {
    setAlert('error', '当前环境暂不支持修改 AI 写入档位。')
    return
  }
  busy.value = true
  alertMessage.value = ''
  try {
    await setter.call(apiClient.value, {
      space_path: (props.spacePath ?? '').trim(),
      explicit_mode: agentMode.value === '' ? null : agentMode.value,
    })
    setAlert('info', 'AI 写入档位已保存。')
    emit('saved', 'mode')
  } catch (error) {
    setAlert('error', humanize(error, '保存 AI 写入档位失败，请稍后重试。'))
  } finally {
    busy.value = false
  }
}

async function saveVaultFence(): Promise<void> {
  if (!canEdit.value) {
    setAlert('error', guardMessage.value || '当前无法保存私有隔离墙设置。')
    return
  }
  const setter = apiClient.value.setVaultFence
  if (!setter) {
    setAlert('error', '当前环境暂不支持修改私有隔离墙。')
    return
  }
  busy.value = true
  alertMessage.value = ''
  try {
    await setter.call(apiClient.value, {
      space_path: (props.spacePath ?? '').trim(),
      vault_fence: vaultFence.value,
    })
    setAlert('info', '私有隔离墙设置已保存。')
    emit('saved', 'vault-fence')
  } catch (error) {
    setAlert('error', humanize(error, '保存私有隔离墙设置失败，请稍后重试。'))
  } finally {
    busy.value = false
  }
}

async function saveAutoSpawnPolicy(): Promise<void> {
  if (!canEditAutoSpawn.value) {
    setAlert('error', guardMessage.value || spawnPolicyError.value || '当前无法保存自动建单策略。')
    return
  }
  const setter = apiClient.value.setSpaceSpawnPolicy
  if (!setter) {
    setAlert('error', '当前环境暂不支持修改自动建单策略。')
    return
  }
  const originSpace = (props.spacePath ?? '').trim()
  const previousPersisted = savedAllowAutoSpawn.value
  const desired = allowAutoSpawn.value
  const token = ++spawnPolicyToken
  busy.value = true
  alertMessage.value = ''
  try {
    const resp = await setter.call(apiClient.value, {
      space_path: originSpace,
      allow_auto_spawn: desired,
    })
    if (token !== spawnPolicyToken || (props.spacePath ?? '').trim() !== originSpace) return
    const persisted =
      resp && typeof resp.allow_auto_spawn === 'boolean' ? resp.allow_auto_spawn : desired
    allowAutoSpawn.value = persisted
    savedAllowAutoSpawn.value = persisted
    spawnPolicyScope.value = originSpace
    spawnPolicyStatus.value = 'loaded'
    spawnPolicyError.value = ''
    setAlert(
      'info',
      allowAutoSpawn.value ? '已允许本目录事件按规则自动建单。' : '已关闭本目录事件自动建单。',
    )
    emit('saved', 'spawn-policy')
  } catch (error) {
    if (token !== spawnPolicyToken || (props.spacePath ?? '').trim() !== originSpace) return
    if (typeof previousPersisted === 'boolean') {
      allowAutoSpawn.value = previousPersisted
    }
    setAlert('error', humanize(error, '保存自动建单策略失败，请稍后重试。'))
  } finally {
    if (token === spawnPolicyToken) {
      busy.value = false
    }
  }
}

function addImportRow(): void {
  importRows.value = [
    ...importRows.value,
    { space_path: '', mode: 'ONTOLOGY_AND_RULES', predicate_aliases: {} },
  ]
}

function removeImportRow(index: number): void {
  importRows.value = importRows.value.filter((_, idx) => idx !== index)
}

function buildImportsPayload(rows: ImportRow[]): PackageImport[] {
  return rows
    .filter((row) => row.space_path.trim() !== '')
    .map((row) => {
      const aliases = normalizeAliases(row.predicate_aliases)
      const payload: PackageImport = {
        space_path: row.space_path.trim(),
        mode: row.mode,
      }
      if (Object.keys(aliases).length > 0) {
        payload.predicate_aliases = aliases
      }
      return payload
    })
}

async function saveImports(
  rows: ImportRow[] = importRows.value,
  explicitSpacePath?: string,
): Promise<void> {
  if (!canEdit.value) {
    setAlert('error', guardMessage.value || '当前无法保存引入设置。')
    return
  }
  const setter = apiClient.value.setSpaceImports
  if (!setter) {
    setAlert('error', '当前环境暂不支持修改引入设置。')
    return
  }
  const originSpace = (explicitSpacePath ?? props.spacePath ?? '').trim()
  const snapshotRows: ImportRow[] = rows.map((row) => ({
    ...row,
    predicate_aliases: { ...normalizeAliases(row.predicate_aliases) },
  }))
  const payload = buildImportsPayload(snapshotRows)
  const token = ++importRequestToken
  busy.value = true
  alertMessage.value = ''
  try {
    await setter.call(apiClient.value, {
      space_path: originSpace,
      imports: payload,
    })
    if (token !== importRequestToken || (props.spacePath ?? '').trim() !== originSpace) {
      return
    }
    importRows.value = snapshotRows
    pendingImports.value = null
    pendingImportScope.value = ''
    conflictDialogOpen.value = false
    conflicts.value = []
    setAlert('info', payload.length === 0 ? '已清空全部外部词表引入。' : '引入设置已保存。')
    emit('saved', 'imports')
  } catch (error) {
    if (token !== importRequestToken || (props.spacePath ?? '').trim() !== originSpace) {
      return
    }
    if (isApiError(error, 409, 'PREDICATE_CONFLICT')) {
      const parsed = parseConflicts(error.details)
      if (parsed.length > 0) {
        conflicts.value = parsed
        pendingImports.value = snapshotRows
        pendingImportScope.value = originSpace
        conflictError.value = ''
        conflictDialogOpen.value = true
        return
      }
    }
    setAlert('error', humanize(error, '保存引入设置失败，请稍后重试。'))
  } finally {
    if (token === importRequestToken) {
      busy.value = false
    }
  }
}

function clearImports(): void {
  if (!canEdit.value) {
    setAlert('error', guardMessage.value || '当前无法清空引入设置。')
    return
  }
  importRows.value = []
  void saveImports([], (props.spacePath ?? '').trim())
}

function parseConflicts(details: unknown): PredicateConflict[] {
  if (!details || typeof details !== 'object') return []
  const raw = (details as { conflicts?: unknown }).conflicts
  if (!Array.isArray(raw)) return []
  const out: PredicateConflict[] = []
  for (const item of raw) {
    if (!item || typeof item !== 'object') continue
    const predicate = typeof (item as { predicate?: unknown }).predicate === 'string'
      ? ((item as { predicate: string }).predicate).trim()
      : ''
    if (predicate === '') continue
    const spacesRaw = (item as { spaces?: unknown }).spaces
    const spaces = Array.isArray(spacesRaw)
      ? spacesRaw.filter((s): s is string => typeof s === 'string' && s.trim() !== '')
      : []
    out.push({ predicate, spaces })
  }
  return out
}

const conflictImportAliases = computed<Record<string, Record<string, string>>>(() => {
  const rows = pendingImports.value ?? importRows.value
  const out: Record<string, Record<string, string>> = {}
  for (const row of rows) {
    const space = row.space_path.trim()
    if (space === '') continue
    out[space] = { ...normalizeAliases(row.predicate_aliases) }
  }
  return out
})

const conflictImportSpaces = computed<string[]>(() =>
  (pendingImports.value ?? importRows.value).map((row) => row.space_path),
)

function applyAliasesToImports(
  rows: ImportRow[],
  resolved: Record<string, Record<string, string>>,
): ImportRow[] {
  return rows.map((row) => {
    const importedSpace = row.space_path.trim()
    const aliases = { ...normalizeAliases(row.predicate_aliases) }
    const sourceAliases = resolved[importedSpace] ?? {}
    for (const [original, newName] of Object.entries(sourceAliases)) {
      const orig = original.trim()
      const alias = (newName ?? '').trim()
      if (orig !== '' && alias !== '') {
        aliases[orig] = alias
      }
    }
    return { ...row, predicate_aliases: aliases }
  })
}

async function resolveConflict(
  aliases: Record<string, Record<string, string>>,
): Promise<void> {
  const rows = pendingImports.value
  const originSpace = pendingImportScope.value
  const currentSpace = (props.spacePath ?? '').trim()
  if (!rows || originSpace === '' || originSpace !== currentSpace) {
    pendingImports.value = null
    pendingImportScope.value = ''
    conflictDialogOpen.value = false
    return
  }
  conflictBusy.value = true
  conflictError.value = ''
  const nextRows = applyAliasesToImports(rows, aliases)
  conflictBusy.value = false
  conflictDialogOpen.value = false
  await saveImports(nextRows, originSpace)
}

function cancelConflict(): void {
  if (conflictBusy.value) return
  conflictDialogOpen.value = false
  pendingImports.value = null
  pendingImportScope.value = ''
  conflicts.value = []
  conflictError.value = ''
  setAlert('info', '已取消本次引入保存。')
}

function humanize(error: unknown, fallback: string): string {
  if (isApiError(error)) {
    if (error.status === 403) return '仅人类目录管理员可修改目录设置。'
    if (error.status === 400) return '设置内容无效，请检查后重试。'
    if (error.message && !/^HTTP \d+$/.test(error.message)) return error.message
  }
  return fallback
}

onMounted(() => {
  void loadCatalog()
  void loadSpawnPolicy()
})

defineExpose({ reload: loadCatalog })
</script>

<template>
  <section class="space-settings" data-testid="space-settings-panel">
    <header class="space-settings__header">
      <h3>目录设置</h3>
      <p class="space-settings__hint">
        调整当前目录的可见性、AI 写入档位、私有隔离墙与外部词表引入。
      </p>
    </header>

    <p v-if="!hasSpace" class="space-settings__state" data-testid="settings-no-space">
      请先在范围筛选栏选择一个目录，再调整该目录的设置。
    </p>
    <p v-else-if="catalogLoading" class="space-settings__state">正在加载目录设置…</p>
    <p v-else-if="catalogError" class="space-settings__state space-settings__state--error" data-testid="settings-catalog-error">
      {{ catalogError }}
    </p>
    <template v-else>
      <p v-if="guardMessage" class="space-settings__guard" data-testid="settings-guard">
        {{ guardMessage }}
      </p>

      <section class="settings-block" data-testid="settings-visibility-block">
        <h4>目录可见性</h4>
        <div class="settings-grid">
          <label>
            <span>目录可见性</span>
            <select v-model="packageVisibility" data-testid="settings-visibility-select" :disabled="!canEdit">
              <option value="PUBLIC">公开</option>
              <option value="INTERNAL">向下内部</option>
              <option value="PRIVATE">封闭私有</option>
            </select>
          </label>
          <label>
            <span>新建实体默认可见性</span>
            <select v-model="defaultObjectVisibility" data-testid="settings-object-visibility-select" :disabled="!canEdit">
              <option value="PUBLIC">公开</option>
              <option value="INTERNAL">向下内部</option>
              <option value="PRIVATE">封闭私有</option>
            </select>
          </label>
        </div>
        <div v-if="privateSwitchPending" class="settings-warning" data-testid="settings-private-warning">
          <p>切换为封闭私有后，该目录内全部实体将对外部目录隐藏，请确认是否继续。</p>
          <button
            type="button"
            class="settings-btn settings-btn--danger"
            data-testid="settings-confirm-private"
            :disabled="!canEdit"
            @click="confirmPrivateSwitch"
          >
            确认切换为封闭私有
          </button>
        </div>
        <button
          v-else
          type="button"
          class="settings-btn"
          data-testid="settings-save-visibility"
          :disabled="!canEdit"
          @click="saveVisibility"
        >
          保存可见性设置
        </button>
      </section>

      <section class="settings-block" data-testid="settings-mode-block">
        <h4>AI 写入档位</h4>
        <div class="settings-grid">
          <label>
            <span>AI 写入策略</span>
            <select v-model="agentMode" data-testid="settings-agent-mode" :disabled="!canEdit">
              <option value="">沿用上级目录设置</option>
              <option value="READ_ONLY">只读</option>
              <option value="REVIEW_REQUIRED">需人工审阅</option>
              <option value="AUTOPILOT">自动写入</option>
            </select>
          </label>
        </div>
        <button
          type="button"
          class="settings-btn"
          data-testid="settings-save-mode"
          :disabled="!canEdit"
          @click="saveAgentMode"
        >
          保存 AI 写入档位
        </button>
      </section>

      <section class="settings-block" data-testid="settings-vault-block">
        <h4>私有隔离墙</h4>
        <label class="settings-check">
          <input v-model="vaultFence" data-testid="settings-vault-fence" type="checkbox" :disabled="!canEdit" />
          <span>启用私有隔离墙（切断对上级目录权限的继承）</span>
        </label>
        <button
          type="button"
          class="settings-btn"
          data-testid="settings-save-vault-fence"
          :disabled="!canEdit"
          @click="saveVaultFence"
        >
          保存私有隔离墙设置
        </button>
      </section>

      <section class="settings-block" data-testid="settings-auto-spawn-block">
        <h4>⚡ 事件自动建单策略</h4>
        <p class="settings-block__hint" data-testid="settings-auto-spawn-hint">
          需同时满足「本目录允许自动建单」「目标过程定义允许自动建单」且「事件录入未开启严格模式」三项条件才会自动新建过程实例。
        </p>
        <p
          v-if="spawnPolicyError"
          class="space-settings__state space-settings__state--error"
          data-testid="settings-auto-spawn-error"
          role="alert"
        >
          {{ spawnPolicyError }}
        </p>
        <label class="settings-check">
          <input
            v-model="allowAutoSpawn"
            data-testid="settings-allow-auto-spawn"
            type="checkbox"
            :disabled="!canEditAutoSpawn"
          />
          <span>允许本目录事件按规则自动建单</span>
        </label>
        <button
          type="button"
          class="settings-btn"
          data-testid="settings-save-auto-spawn"
          :disabled="!canEditAutoSpawn"
          @click="saveAutoSpawnPolicy"
        >
          保存自动建单策略
        </button>
      </section>

      <section class="settings-block" data-testid="settings-imports-block">
        <h4>引入外部词表与规则</h4>
        <p class="settings-block__hint">
          每个引入目录可选择仅引入词表与规则，或同时引入可见事实。
        </p>
        <p v-if="importRows.length === 0" class="settings-block__empty" data-testid="settings-imports-empty">
          当前目录尚未引入任何外部词表。
        </p>
        <ul v-else class="settings-imports">
          <li
            v-for="(row, index) in importRows"
            :key="index"
            class="settings-import-row"
            :data-testid="`settings-import-row-${index}`"
          >
            <label>
              <span>引入目录路径</span>
              <input
                v-model="row.space_path"
                :data-testid="`settings-import-space-${index}`"
                placeholder="例如 /org/shared"
                :disabled="!canEdit"
              />
            </label>
            <label>
              <span>引入模式</span>
              <select v-model="row.mode" :data-testid="`settings-import-mode-${index}`" :disabled="!canEdit">
                <option value="ONTOLOGY_AND_RULES">仅引入词表与规则</option>
                <option value="ONTOLOGY_RULES_AND_FACTS">同时引入可见事实</option>
              </select>
            </label>
            <button
              type="button"
              class="settings-btn settings-btn--ghost"
              :data-testid="`settings-import-remove-${index}`"
              :disabled="!canEdit"
              @click="removeImportRow(index)"
            >
              移除
            </button>
          </li>
        </ul>
        <div class="settings-imports__actions">
          <button
            type="button"
            class="settings-btn settings-btn--ghost"
            data-testid="settings-import-add"
            :disabled="!canEdit"
            @click="addImportRow"
          >
            添加引入目录
          </button>
          <button
            type="button"
            class="settings-btn"
            data-testid="settings-imports-save"
            :disabled="!canEdit"
            @click="saveImports()"
          >
            保存引入设置
          </button>
          <button
            type="button"
            class="settings-btn settings-btn--danger"
            data-testid="settings-imports-clear"
            :disabled="!canEdit"
            @click="clearImports"
          >
            清空全部引入
          </button>
        </div>
      </section>

      <p
        v-if="alertMessage"
        class="space-settings__alert"
        :class="`space-settings__alert--${alertKind}`"
        data-testid="settings-alert"
        role="status"
      >
        {{ alertMessage }}
      </p>
    </template>

    <PredicateConflictDialog
      v-if="conflictDialogOpen"
      :conflicts="conflicts"
      :import-spaces="conflictImportSpaces"
      :import-aliases="conflictImportAliases"
      :busy="conflictBusy"
      :error="conflictError"
      @resolve="resolveConflict"
      @cancel="cancelConflict"
    />
  </section>
</template>

<style scoped>
.space-settings { padding: 14px; color: var(--erya-text-primary); overflow-y: auto; flex: 1; }
.space-settings__header h3 { margin: 0 0 4px; font-family: var(--erya-font-display); font-size: 14px; font-weight: 600; }
.space-settings__hint { margin: 0 0 12px; font-size: 12px; color: var(--erya-text-secondary); }
.space-settings__state { font-size: 12px; color: var(--erya-text-secondary); }
.space-settings__state--error { color: #e4b6b8; }
.space-settings__guard { font-size: 12px; color: #e2cb9b; border: 1px solid var(--erya-signal-amber); background: rgba(154, 120, 56, 0.14); padding: 6px 8px; }
.settings-block { border: 1px solid var(--erya-border-subtle); background: var(--erya-bg-surface); padding: 12px; margin-bottom: 12px; max-width: 820px; }
.settings-block h4 { margin: 0 0 8px; font-size: 13px; font-weight: 600; }
.settings-block__hint { margin: 0 0 8px; font-size: 12px; color: var(--erya-text-secondary); }
.settings-block__empty { margin: 0 0 8px; font-size: 12px; color: var(--erya-text-muted); }
.settings-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; margin-bottom: 10px; }
.settings-grid label, .settings-import-row label { display: flex; flex-direction: column; gap: 4px; font-size: 12px; color: var(--erya-text-secondary); }
.settings-grid select, .settings-import-row input, .settings-import-row select { background: var(--erya-bg-inset); border: 1px solid var(--erya-border-strong); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 8px; }
.settings-warning { border: 1px solid var(--erya-signal-crimson); background: rgba(154, 56, 68, 0.14); padding: 8px; margin-bottom: 8px; }
.settings-warning p { margin: 0 0 8px; font-size: 12px; color: #e4b6b8; }
.settings-check { display: flex; align-items: center; gap: 6px; font-size: 12px; color: var(--erya-text-secondary); margin-bottom: 10px; }
.settings-imports { list-style: none; margin: 0 0 10px; padding: 0; display: flex; flex-direction: column; gap: 8px; }
.settings-import-row { display: grid; grid-template-columns: 1fr 1fr auto; gap: 10px; align-items: end; border: 1px solid var(--erya-border-subtle); padding: 8px; }
.settings-imports__actions { display: flex; flex-wrap: wrap; gap: 8px; }
.settings-btn { border: 1px solid var(--erya-border-strong); background: var(--erya-bg-elevated); color: var(--erya-text-primary); font-family: var(--erya-font-body); font-size: 12px; padding: 6px 14px; cursor: pointer; }
.settings-btn:disabled { opacity: 0.45; cursor: not-allowed; }
.settings-btn--ghost { background: transparent; color: var(--erya-text-secondary); }
.settings-btn--danger:not(:disabled) { border-color: var(--erya-signal-crimson); color: #e4b6b8; }
.space-settings__alert { margin: 10px 0 0; font-size: 12px; padding: 6px 8px; border: 1px solid var(--erya-border-strong); color: var(--erya-text-secondary); }
.space-settings__alert--error { border-color: var(--erya-signal-crimson); color: #e4b6b8; }
@media (max-width: 900px) { .settings-grid, .settings-import-row { grid-template-columns: 1fr; } }
</style>
