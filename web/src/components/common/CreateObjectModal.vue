<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  buildInitialObjectMarkdown,
  generateCanonicalObjectId,
  HttpStage7Api,
  previewObjectURIs,
  type CreatedObjectResult,
  type CreateObjectApi,
  type CreateObjectPayload,
  type ObjectKind,
  type ObjectVisibilityChoice,
  type ProcessInstanceRoleSlot,
} from '../../api/stage7'
import { HttpWikiApi, type CatalogResp, type CatalogSpaceNode } from '../../api/wiki'
import { validateWorkspaceId } from '../../utils/eryaUri'

export interface SpaceChoice {
  path: string
  defaultVisibility?: string
  policyLabel?: string
}

export interface TypeChoice {
  id: string
  label: string
}

export interface ProcessDefChoice {
  id: string
  label: string
  version: number
}

export interface CatalogProvider {
  getCatalog(options?: { signal?: AbortSignal }): Promise<CatalogResp>
}

const DEFAULT_SPACES: SpaceChoice[] = [
  { path: '/china/shanghai/sales', defaultVisibility: '向下内部', policyLabel: '需人工审阅' },
  { path: '/china/shanghai/corp', defaultVisibility: '公开', policyLabel: 'Owner 直发' },
  { path: '/finance/pe-funds', defaultVisibility: '公开', policyLabel: '需人工审阅' },
  { path: '/legal/contracts', defaultVisibility: '封闭私有', policyLabel: '私有隔离' },
]

const DEFAULT_TYPES: TypeChoice[] = [
  { id: 'type:customer', label: '⊞ «type» 客户' },
  { id: 'type:property', label: '⊞ «type» 不动产' },
  { id: 'type:company', label: '⊞ «type» 企业' },
  { id: 'type:contract', label: '⊞ «type» 合同' },
]

const DEFAULT_PROCESS_DEFS: ProcessDefChoice[] = [
  { id: 'proc:lease_signing', label: '▣ 商铺租赁签约流程 @v1（稳定版）', version: 1 },
  { id: 'proc:lease_signing', label: '▣ 商铺租赁签约流程 @v2（含金额守卫）', version: 2 },
]

const props = withDefaults(
  defineProps<{
    open: boolean
    workspaceId?: string
    defaultSpacePath?: string
    spaces?: SpaceChoice[]
    availableTypes?: TypeChoice[]
    availableProcessDefs?: ProcessDefChoice[]
    api?: CreateObjectApi
    catalogApi?: CatalogProvider
    previewEntityId?: string
  }>(),
  {
    workspaceId: '',
    defaultSpacePath: '',
    spaces: undefined,
    availableTypes: undefined,
    availableProcessDefs: undefined,
    catalogApi: undefined,
    previewEntityId: '',
  },
)

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'created', result: CreatedObjectResult): void
  (e: 'open-cross-space-link'): void
}>()

const fallbackApi = new HttpStage7Api()
const apiClient = computed<CreateObjectApi>(() => props.api ?? fallbackApi)
const fallbackCatalogApi = new HttpWikiApi()
const catalogClient = computed<CatalogProvider>(() => props.catalogApi ?? fallbackCatalogApi)

interface KindCardMeta {
  kind: ObjectKind
  icon: string
  title: string
  desc: string
  configLabel: string
  placeholderName: string
}

const KIND_CARDS: readonly KindCardMeta[] = [
  {
    kind: 'entity',
    icon: '⬡',
    title: '实体',
    desc: '持久对象：人、公司、商铺、物品',
    configLabel: '第 3 步 · ⬡ 实体专属配置',
    placeholderName: '浦东星河实业',
  },
  {
    kind: 'event',
    icon: '⚡',
    title: '事件',
    desc: '某时刻发生的活动，如带看、签约、交割',
    configLabel: '第 3 步 · ⚡ 事件专属配置',
    placeholderName: '12-24 商铺带看',
  },
  {
    kind: 'type',
    icon: '⊞',
    title: '类型定义',
    desc: 'UML «type» 本体分类蓝图与属性模板',
    configLabel: '第 3 步 · ⊞ 类型定义专属配置',
    placeholderName: '商铺租客',
  },
  {
    kind: 'process_definition',
    icon: '▣',
    title: '过程定义',
    desc: '«process» 状态机流程与自动建单模板',
    configLabel: '第 3 步 · ▣ 过程定义专属配置',
    placeholderName: '商铺租赁签约流程',
  },
  {
    kind: 'process_instance',
    icon: '▤',
    title: '过程实例',
    desc: '绑定特定流程版本的运行实例',
    configLabel: '第 3 步 · ▤ 过程实例专属配置',
    placeholderName: '王先生 · 302商铺租赁跟进',
  },
] as const

const catalogSpaces = ref<SpaceChoice[]>([])
const catalogTypes = ref<TypeChoice[]>([])
const catalogProcessDefs = ref<ProcessDefChoice[]>([])
const catalogWorkspaceId = ref('')
const authorityInput = ref(props.workspaceId || 'ws_01')

const effectiveSpaces = computed<SpaceChoice[]>(() => {
  if (props.spaces && props.spaces.length > 0) {
    return props.spaces
  }
  if (catalogSpaces.value.length > 0) {
    return catalogSpaces.value
  }
  return DEFAULT_SPACES
})

const effectiveTypes = computed<TypeChoice[]>(() => {
  if (props.availableTypes && props.availableTypes.length > 0) {
    return props.availableTypes
  }
  if (catalogTypes.value.length > 0) {
    return catalogTypes.value
  }
  return DEFAULT_TYPES
})

const effectiveProcessDefs = computed<ProcessDefChoice[]>(() => {
  if (props.availableProcessDefs && props.availableProcessDefs.length > 0) {
    return props.availableProcessDefs
  }
  if (catalogProcessDefs.value.length > 0) {
    return catalogProcessDefs.value
  }
  return DEFAULT_PROCESS_DEFS
})

const effectiveWorkspaceId = computed(() => {
  const manual = authorityInput.value.trim()
  if (manual) {
    return manual
  }
  if (props.workspaceId.trim()) {
    return props.workspaceId.trim()
  }
  if (catalogWorkspaceId.value.trim()) {
    return catalogWorkspaceId.value.trim()
  }
  return 'ws_01'
})

const selectedKind = ref<ObjectKind>('event')
const objectName = ref('')
const spacePath = ref(props.defaultSpacePath || effectiveSpaces.value[0]?.path || '/')
const visibility = ref<ObjectVisibilityChoice>('INHERIT')
const generatedEntityId = ref(props.previewEntityId || generateCanonicalObjectId())

// Entity config
const selectedTypeIds = ref<string[]>(['type:customer'])
const autoAcceptLinks = ref(false)

// Event config
const eventTypeId = ref('type:viewing')
const eventTimeMode = ref<'exact' | 'range'>('exact')
const eventEffectiveAt = ref('2026-12-24T14:35')
const eventEffectiveFrom = ref('2026-12-24T14:00')
const eventEffectiveTo = ref('2026-12-24T15:00')
const eventEvidenceSource = ref<'self_report' | 'attachment'>('self_report')
const eventEvidenceAttachment = ref('')
const strictNoAutoSpawn = ref(false)

// Type config
const parentTypeId = ref('type:person')
const typeProps = ref<string[]>(['name', 'phone'])
const newPropInput = ref('')

// Process definition config
const generateSkeleton = ref(true)

// Process instance config
const selectedProcessDefIndex = ref(0)
const customProcessDefId = ref('')
const customProcessDefVersion = ref<number>(1)
const roleBindings = ref<ProcessInstanceRoleSlot[]>([
  { role: '客户', target: '' },
  { role: '房源', target: '' },
])

const submitting = ref(false)
const errorMessage = ref('')
const copiedUri = ref(false)
const createdResult = ref<CreatedObjectResult | null>(null)
let submitController: AbortController | null = null
let catalogController: AbortController | null = null
let catalogLoadSeq = 0

function mapVisibilityLabel(raw?: string): string {
  switch ((raw ?? '').toUpperCase()) {
    case 'PUBLIC':
      return '公开'
    case 'PRIVATE':
      return '封闭私有'
    case 'INTERNAL':
      return '向下内部'
    default:
      return '向下内部'
  }
}

function mapPolicyLabel(node: CatalogSpaceNode): string {
  if (node.vault_fence) {
    return '私有隔离'
  }
  switch ((node.explicit_agent_mode ?? '').toUpperCase()) {
    case 'AUTOPILOT':
      return 'Owner 直发'
    case 'READ_ONLY':
      return '只读保护'
    default:
      return '需人工审阅'
  }
}

function extractCatalogChoices(resp: CatalogResp | null | undefined): void {
  const cat = resp?.catalog as
    | (NonNullable<CatalogResp['catalog']> & {
        workspace_id?: string
        semantic_manifests?: Record<string, { process_def_id?: string; process_def_version?: number }>
      })
    | null
    | undefined
  const wsFromResp =
    (typeof (resp as { workspace_id?: string } | null)?.workspace_id === 'string'
      ? (resp as { workspace_id?: string }).workspace_id
      : undefined) ??
    (typeof cat?.workspace_id === 'string' ? cat.workspace_id : undefined) ??
    ''
  if (wsFromResp.trim()) {
    catalogWorkspaceId.value = wsFromResp.trim()
    if (!props.workspaceId.trim()) {
      authorityInput.value = wsFromResp.trim()
    }
  }

  if (cat?.spaces && typeof cat.spaces === 'object') {
    const spaces: SpaceChoice[] = Object.entries(cat.spaces)
      .filter(([, node]) => node && !node.archived)
      .map(([key, node]) => ({
        path: node.path || key,
        defaultVisibility: mapVisibilityLabel(node.default_object_visibility ?? node.package_visibility),
        policyLabel: mapPolicyLabel(node),
      }))
      .sort((a, b) => a.path.localeCompare(b.path))
    if (spaces.length > 0) {
      catalogSpaces.value = spaces
      if (!spaces.some((s) => s.path === spacePath.value)) {
        spacePath.value = props.defaultSpacePath && spaces.some((s) => s.path === props.defaultSpacePath)
          ? props.defaultSpacePath
          : spaces[0].path
      }
    }
  }

  if (cat?.entity_registry && typeof cat.entity_registry === 'object') {
    const types: TypeChoice[] = []
    const procDefMap = new Map<string, ProcessDefChoice>()

    for (const [id, meta] of Object.entries(cat.entity_registry)) {
      if (!meta || meta.archived) {
        continue
      }
      const eid = meta.entity_id || id
      if (meta.object_kind === 'type') {
        types.push({ id: eid, label: `⊞ «type» ${eid}` })
      } else if (meta.object_kind === 'process_definition') {
        const metaVer =
          typeof (meta as { version?: number }).version === 'number' && (meta as { version?: number }).version! > 0
            ? Math.trunc((meta as { version?: number }).version!)
            : 1
        procDefMap.set(`${eid}@${metaVer}`, {
          id: eid,
          version: metaVer,
          label: `▣ ${eid} @v${metaVer}`,
        })
      }
    }

    if (cat.semantic_manifests && typeof cat.semantic_manifests === 'object') {
      for (const manifest of Object.values(cat.semantic_manifests)) {
        const defId = manifest?.process_def_id?.trim()
        const ver =
          typeof manifest?.process_def_version === 'number' && manifest.process_def_version > 0
            ? Math.trunc(manifest.process_def_version)
            : 0
        if (defId && ver > 0) {
          procDefMap.set(`${defId}@${ver}`, {
            id: defId,
            version: ver,
            label: `▣ ${defId} @v${ver}`,
          })
        }
      }
    }

    if (types.length > 0) {
      catalogTypes.value = types
    }
    if (procDefMap.size > 0) {
      catalogProcessDefs.value = Array.from(procDefMap.values()).sort(
        (a, b) => a.id.localeCompare(b.id) || a.version - b.version,
      )
      selectedProcessDefIndex.value = 0
    }
  }
}

async function loadWorkspaceCatalog(): Promise<void> {
  if (props.spaces && props.availableProcessDefs && props.workspaceId) {
    return
  }
  catalogController?.abort()
  const controller = new AbortController()
  catalogController = controller
  const seq = ++catalogLoadSeq
  try {
    const resp = await catalogClient.value.getCatalog({ signal: controller.signal })
    if (seq !== catalogLoadSeq || controller.signal.aborted || !props.open) {
      return
    }
    extractCatalogChoices(resp)
  } catch {
    // Catalog listing may be unavailable in isolated mounts; validated explicit inputs remain usable.
  } finally {
    if (catalogController === controller) {
      catalogController = null
    }
  }
}

const currentKindMeta = computed(
  () => KIND_CARDS.find((c) => c.kind === selectedKind.value) ?? KIND_CARDS[1],
)

const selectedSpaceMeta = computed(
  () =>
    effectiveSpaces.value.find((s) => s.path === spacePath.value) ?? {
      path: spacePath.value,
      defaultVisibility: '向下内部',
      policyLabel: '需人工审阅',
    },
)

const liveUris = computed(() => {
  try {
    return previewObjectURIs(
      effectiveWorkspaceId.value,
      generatedEntityId.value,
      objectName.value.trim(),
    )
  } catch {
    return {
      canonicalUri: `erya://${effectiveWorkspaceId.value || 'ws_01'}/objects/${generatedEntityId.value}`,
      displayUri: `erya://${effectiveWorkspaceId.value || 'ws_01'}/objects/${generatedEntityId.value}`,
    }
  }
})

const showStrictFooterPill = computed(
  () => selectedKind.value === 'event' && strictNoAutoSpawn.value,
)

function resetForOpen(): void {
  errorMessage.value = ''
  createdResult.value = null
  copiedUri.value = false
  if (props.workspaceId.trim()) {
    authorityInput.value = props.workspaceId.trim()
  }
  spacePath.value = props.defaultSpacePath || effectiveSpaces.value[0]?.path || '/'
  generatedEntityId.value = props.previewEntityId || generateCanonicalObjectId()
  void loadWorkspaceCatalog()
}

watch(
  () => props.open,
  (isOpen) => {
    if (isOpen) {
      resetForOpen()
    } else {
      submitController?.abort()
      submitController = null
      catalogController?.abort()
      catalogController = null
    }
  },
  { immediate: true },
)

watch(
  () => props.previewEntityId,
  (nextId) => {
    if (nextId) {
      generatedEntityId.value = nextId
    }
  },
)

watch(
  () => props.workspaceId,
  (nextWs) => {
    if (nextWs && nextWs.trim()) {
      authorityInput.value = nextWs.trim()
    }
  },
)

function selectKind(kind: ObjectKind): void {
  selectedKind.value = kind
  errorMessage.value = ''
  createdResult.value = null
}

function toggleEntityType(typeId: string): void {
  if (selectedTypeIds.value.includes(typeId)) {
    selectedTypeIds.value = selectedTypeIds.value.filter((id) => id !== typeId)
  } else {
    selectedTypeIds.value = [...selectedTypeIds.value, typeId]
  }
}

function addTypeProp(): void {
  const clean = newPropInput.value.trim()
  if (!clean) {
    return
  }
  if (!typeProps.value.includes(clean)) {
    typeProps.value = [...typeProps.value, clean]
  }
  newPropInput.value = ''
}

function removeTypeProp(prop: string): void {
  typeProps.value = typeProps.value.filter((item) => item !== prop)
}

async function copyLiveUri(): Promise<void> {
  const target = liveUris.value.displayUri
  if (!target || typeof navigator === 'undefined' || !navigator.clipboard?.writeText) {
    return
  }
  try {
    await navigator.clipboard.writeText(target)
    copiedUri.value = true
  } catch {
    copiedUri.value = false
  }
}

function resolvedProcessDefBinding(): { id: string; version: number } {
  if (customProcessDefId.value.trim()) {
    return {
      id: customProcessDefId.value.trim(),
      version: Math.trunc(customProcessDefVersion.value),
    }
  }
  const procDef = effectiveProcessDefs.value[selectedProcessDefIndex.value]
  return {
    id: procDef?.id ?? '',
    version: procDef?.version ?? 1,
  }
}

function buildPayload(): CreateObjectPayload {
  const name = objectName.value.trim()
  const procDef = resolvedProcessDefBinding()
  const payload: CreateObjectPayload = {
    object_kind: selectedKind.value,
    name,
    space_path: spacePath.value,
    visibility: visibility.value,
    workspace_id: effectiveWorkspaceId.value,
    entity_id: generatedEntityId.value,
    canonical_uri: liveUris.value.canonicalUri,
    display_uri: liveUris.value.displayUri,
    content_markdown: '',
    summary: `创建${currentKindMeta.value.title}：${name}`,
  }

  switch (selectedKind.value) {
    case 'entity':
      payload.type_ids = [...selectedTypeIds.value]
      payload.auto_accept_links = autoAcceptLinks.value
      break
    case 'event':
      payload.event_type_id = eventTypeId.value
      if (eventTimeMode.value === 'exact') {
        payload.effective_at = eventEffectiveAt.value
      } else {
        payload.effective_from = eventEffectiveFrom.value
        payload.effective_to = eventEffectiveTo.value
      }
      payload.evidence_source = eventEvidenceSource.value
      if (eventEvidenceSource.value === 'attachment' && eventEvidenceAttachment.value.trim()) {
        payload.evidence_attachment = eventEvidenceAttachment.value.trim()
      }
      payload.strict_no_auto_spawn = strictNoAutoSpawn.value
      break
    case 'type':
      payload.parent_type_id = parentTypeId.value
      payload.initial_props = [...typeProps.value]
      break
    case 'process_definition':
      break
    case 'process_instance':
      payload.process_def_id = procDef.id
      payload.process_def_version = procDef.version
      payload.role_bindings = roleBindings.value.map((slot) => ({
        role: slot.role.trim(),
        target: slot.target.trim(),
      }))
      break
  }

  payload.content_markdown = buildInitialObjectMarkdown({
    ...payload,
    entity_id: generatedEntityId.value,
    generate_skeleton: generateSkeleton.value,
  })
  return payload
}

async function submitCreate(): Promise<void> {
  if (submitting.value) {
    return
  }
  errorMessage.value = ''
  const name = objectName.value.trim()
  if (!name) {
    errorMessage.value = '请输入词条名称'
    return
  }
  if (!spacePath.value.trim()) {
    errorMessage.value = '请选择归属目录包'
    return
  }
  try {
    validateWorkspaceId(effectiveWorkspaceId.value)
  } catch {
    errorMessage.value = '工作区标识格式无效（仅支持小写字母、数字、下划线或连字符）'
    return
  }
  if (selectedKind.value === 'event' && eventTimeMode.value === 'range') {
    if (eventEffectiveFrom.value && eventEffectiveTo.value && eventEffectiveFrom.value > eventEffectiveTo.value) {
      errorMessage.value = '最早可能时刻不能晚于最晚可能时刻'
      return
    }
  }
  if (selectedKind.value === 'process_instance') {
    const procDef = resolvedProcessDefBinding()
    if (!procDef.id) {
      errorMessage.value = '请选择或输入要绑定的过程定义标识'
      return
    }
    if (!Number.isInteger(procDef.version) || procDef.version <= 0) {
      errorMessage.value = '过程定义版本号必须为正整数'
      return
    }
  }

  submitController?.abort()
  const controller = new AbortController()
  submitController = controller
  submitting.value = true
  try {
    const payload = buildPayload()
    const result = await apiClient.value.createObject(payload, { signal: controller.signal })
    if (controller.signal.aborted) {
      return
    }
    createdResult.value = result
    emit('created', result)
  } catch (error) {
    if ((error as { name?: string } | null)?.name === 'AbortError') {
      return
    }
    errorMessage.value = error instanceof Error && error.message ? error.message : '创建词条失败，请稍后重试'
  } finally {
    if (submitController === controller) {
      submitController = null
    }
    submitting.value = false
  }
}

function handleKeydown(event: KeyboardEvent): void {
  if (props.open && event.key === 'Escape') {
    event.preventDefault()
    emit('close')
  }
}

onMounted(() => {
  window.addEventListener('keydown', handleKeydown)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', handleKeydown)
  submitController?.abort()
  submitController = null
  catalogController?.abort()
  catalogController = null
})
</script>

<template>
  <div
    v-if="open"
    class="create-backdrop"
    data-testid="create-object-backdrop"
    @click.self="emit('close')"
  >
    <div
      class="create-modal erya-reticle"
      role="dialog"
      aria-modal="true"
      aria-labelledby="create-object-title"
      data-testid="create-object-modal"
    >
      <header class="create-modal__hd">
        <div id="create-object-title" class="create-modal__title">
          <span>+ 新建词条</span>
          <span class="create-modal__kicker">OBJECT_KIND_DISPATCH</span>
        </div>
        <button
          type="button"
          class="create-btn-close"
          aria-label="关闭新建词条弹窗"
          @click="emit('close')"
        >
          ×
        </button>
      </header>

      <form class="create-modal__body" @submit.prevent="submitCreate">
        <!-- Section 1: 5-Way Immutable ObjectKind -->
        <section>
          <div class="sec-hd">
            <span class="sec-label">第 1 步 · 选择词条种类（5 选 1）</span>
            <span class="sec-warn">⚠ 创建后技术种类不可变更</span>
          </div>
          <div class="kind-grid" role="radiogroup" aria-label="词条种类">
            <button
              v-for="card in KIND_CARDS"
              :key="card.kind"
              type="button"
              class="kind-card"
              :class="{ 'is-active': selectedKind === card.kind }"
              :aria-pressed="selectedKind === card.kind"
              :data-testid="`kind-card-${card.kind}`"
              @click="selectKind(card.kind)"
            >
              <span class="kind-card__title">{{ card.icon }} {{ card.title }}</span>
              <span class="kind-card__desc">{{ card.desc }}</span>
            </button>
          </div>
          <div class="rel-guide">
            <span>
              想给已有对象之间建立<strong>关联关系 / 声明</strong>？它们依附于对象之间，无需单独建词条——可在词条正文按
              <code>@ + Tab</code> 原地插入或通过图谱建立。
            </span>
            <button
              type="button"
              class="link-btn"
              data-testid="open-cross-space-link"
              @click="emit('open-cross-space-link')"
            >
              ↗ 发起跨目录关联
            </button>
          </div>
        </section>

        <!-- Section 2: Common Metadata & Live Canonical/Display URI -->
        <section>
          <div class="sec-hd">
            <span class="sec-label">第 2 步 · 通用归属与规范链接预览</span>
          </div>
          <div class="common-box">
            <div class="form-row">
              <label class="field-grp">
                <span class="field-lbl">词条名称</span>
                <input
                  v-model="objectName"
                  class="t-input"
                  type="text"
                  :placeholder="currentKindMeta.placeholderName"
                  data-testid="create-object-name"
                />
              </label>
              <label class="field-grp">
                <span class="field-lbl">
                  归属目录包
                  <span class="policy-note" data-testid="space-policy-note">
                    （默认：{{ selectedSpaceMeta.defaultVisibility || '向下内部' }} ·
                    {{ selectedSpaceMeta.policyLabel || '需人工审阅' }}）
                  </span>
                </span>
                <select
                  v-model="spacePath"
                  class="t-select"
                  data-testid="create-object-space"
                >
                  <option v-for="sp in effectiveSpaces" :key="sp.path" :value="sp.path">
                    {{ sp.path }}
                  </option>
                </select>
              </label>
            </div>

            <div class="uri-preview">
              <div class="uri-preview__lines">
                <span class="uri-preview__display" data-testid="create-object-display-uri">
                  {{ liveUris.displayUri }}
                </span>
                <span class="uri-preview__canonical" data-testid="create-object-canonical-uri">
                  规范 URI：{{ liveUris.canonicalUri }}
                </span>
              </div>
              <button
                type="button"
                class="btn-sm"
                data-testid="copy-live-uri"
                @click="copyLiveUri"
              >
                {{ copiedUri ? '✓ 已复制' : '🔗 复制规范链接' }}
              </button>
            </div>

            <div class="field-grp">
              <span class="field-lbl">对象可见性</span>
              <div class="seg-group" role="group" aria-label="对象可见性">
                <button
                  type="button"
                  class="seg-opt"
                  :class="{ 'is-active': visibility === 'INHERIT' }"
                  data-testid="vis-opt-INHERIT"
                  @click="visibility = 'INHERIT'"
                >
                  继承目录默认 ({{ selectedSpaceMeta.defaultVisibility || '向下内部' }})
                </button>
                <button
                  type="button"
                  class="seg-opt"
                  :class="{ 'is-active': visibility === 'PUBLIC' }"
                  data-testid="vis-opt-PUBLIC"
                  @click="visibility = 'PUBLIC'"
                >
                  公开
                </button>
                <button
                  type="button"
                  class="seg-opt"
                  :class="{ 'is-active': visibility === 'INTERNAL' }"
                  data-testid="vis-opt-INTERNAL"
                  @click="visibility = 'INTERNAL'"
                >
                  向下内部
                </button>
                <button
                  type="button"
                  class="seg-opt"
                  :class="{ 'is-active': visibility === 'PRIVATE' }"
                  data-testid="vis-opt-PRIVATE"
                  @click="visibility = 'PRIVATE'"
                >
                  封闭私有
                </button>
              </div>
            </div>
          </div>
        </section>

        <!-- Section 3: Dynamic Kind-Specific Configuration -->
        <section>
          <div class="sec-hd">
            <span class="sec-label" data-testid="dyn-config-label">
              {{ currentKindMeta.configLabel }}
            </span>
          </div>

          <!-- 3A: ENTITY -->
          <div
            v-if="selectedKind === 'entity'"
            class="dyn-box"
            data-testid="kind-panel-entity"
          >
            <div class="field-grp">
              <span class="field-lbl">所属业务类型（可多选）</span>
              <div class="pill-row">
                <button
                  v-for="t in effectiveTypes"
                  :key="t.id"
                  type="button"
                  class="tag-pill"
                  :class="{ 'is-active': selectedTypeIds.includes(t.id) }"
                  @click="toggleEntityType(t.id)"
                >
                  {{ t.label }}
                </button>
              </div>
            </div>
            <div class="strict-row strict-row--neutral">
              <div>
                <div class="strict-row__title">⇄ 自动同意外部关联</div>
                <div class="strict-row__hint">开启后仅免除目标目录审批，仍保留源目录权限校验</div>
              </div>
              <button
                type="button"
                class="btn-sm"
                :class="{ 'is-on': autoAcceptLinks }"
                data-testid="auto-accept-links-toggle"
                @click="autoAcceptLinks = !autoAcceptLinks"
              >
                {{ autoAcceptLinks ? '✓ 已开启' : '✕ 未开启' }}
              </button>
            </div>
          </div>

          <!-- 3B: EVENT -->
          <div
            v-else-if="selectedKind === 'event'"
            class="dyn-box"
            data-testid="kind-panel-event"
          >
            <div class="form-row">
              <label class="field-grp">
                <span class="field-lbl">事件类型</span>
                <select v-model="eventTypeId" class="t-select" data-testid="event-type-select">
                  <option value="type:viewing">⊞ «type» 商铺带看 (viewing)</option>
                  <option value="type:contract_signing">⊞ «type» 签约仪式 (contract_signing)</option>
                  <option value="type:handover">⊞ «type» 物业交割 (handover)</option>
                </select>
              </label>
              <div class="field-grp">
                <span class="field-lbl">发生时间模式</span>
                <div class="seg-group">
                  <button
                    type="button"
                    class="seg-opt"
                    :class="{ 'is-active': eventTimeMode === 'exact' }"
                    data-testid="event-time-exact-btn"
                    @click="eventTimeMode = 'exact'"
                  >
                    精确时刻
                  </button>
                  <button
                    type="button"
                    class="seg-opt"
                    :class="{ 'is-active': eventTimeMode === 'range' }"
                    data-testid="event-time-range-btn"
                    @click="eventTimeMode = 'range'"
                  >
                    不确定时间区间 [最早, 最晚]
                  </button>
                </div>
              </div>
            </div>

            <div v-if="eventTimeMode === 'exact'" class="field-grp" data-testid="event-time-exact-box">
              <label class="field-lbl">
                精确发生时刻
                <input
                  v-model="eventEffectiveAt"
                  class="t-input tabular mono"
                  type="datetime-local"
                  data-testid="event-effective-at-input"
                />
              </label>
            </div>
            <div v-else class="form-row" data-testid="event-time-range-box">
              <label class="field-grp">
                <span class="field-lbl">最早可能时刻</span>
                <input
                  v-model="eventEffectiveFrom"
                  class="t-input tabular mono"
                  type="datetime-local"
                  data-testid="event-effective-from-input"
                />
              </label>
              <label class="field-grp">
                <span class="field-lbl">最晚可能时刻</span>
                <input
                  v-model="eventEffectiveTo"
                  class="t-input tabular mono"
                  type="datetime-local"
                  data-testid="event-effective-to-input"
                />
              </label>
            </div>

            <div class="field-grp">
              <span class="field-lbl">原始依据来源</span>
              <div class="radio-row">
                <label class="radio-lbl">
                  <input
                    v-model="eventEvidenceSource"
                    type="radio"
                    value="self_report"
                    name="evSource"
                  />
                  报告人自述（人类默认有效支持）
                </label>
                <label class="radio-lbl">
                  <input
                    v-model="eventEvidenceSource"
                    type="radio"
                    value="attachment"
                    name="evSource"
                  />
                  上传附件或粘贴外部链接
                </label>
              </div>
              <input
                v-if="eventEvidenceSource === 'attachment'"
                v-model="eventEvidenceAttachment"
                class="t-input"
                type="text"
                placeholder="粘贴外部链接或录音/PDF 说明"
                data-testid="event-attachment-input"
              />
            </div>

            <div class="strict-row">
              <div>
                <div class="strict-row__title strict-row__title--amber">
                  严格模式：仅录入事件，不触发任何自动建单
                </div>
                <div class="strict-row__hint">
                  随事件永久保存，后续规则重算或升级也不自动建单
                </div>
              </div>
              <button
                type="button"
                class="btn-sm"
                :class="{ 'is-strict-on': strictNoAutoSpawn }"
                :aria-pressed="strictNoAutoSpawn"
                data-testid="strict-no-auto-spawn-toggle"
                @click="strictNoAutoSpawn = !strictNoAutoSpawn"
              >
                {{ strictNoAutoSpawn ? '✓ 已开启' : '✕ 未开启' }}
              </button>
            </div>
          </div>

          <!-- 3C: TYPE -->
          <div
            v-else-if="selectedKind === 'type'"
            class="dyn-box"
            data-testid="kind-panel-type"
          >
            <label class="field-grp">
              <span class="field-lbl">父类型 (subtype_of)</span>
              <select v-model="parentTypeId" class="t-select" data-testid="type-parent-select">
                <option value="type:person">⊞ «type» 人物 (person)</option>
                <option value="type:organization">⊞ «type» 组织 (organization)</option>
                <option value="">无父类型（根本体类型）</option>
              </select>
            </label>
            <div class="field-grp">
              <span class="field-lbl">初始属性名</span>
              <div class="pill-row">
                <button
                  v-for="prop in typeProps"
                  :key="prop"
                  type="button"
                  class="tag-pill is-active"
                  @click="removeTypeProp(prop)"
                >
                  {{ prop }} ×
                </button>
              </div>
              <div class="prop-add-row">
                <input
                  v-model="newPropInput"
                  class="t-input"
                  type="text"
                  placeholder="输入新属性名（如：wechat_id）"
                  data-testid="type-new-prop-input"
                  @keydown.enter.prevent="addTypeProp"
                />
                <button
                  type="button"
                  class="btn-sm"
                  data-testid="type-add-prop-btn"
                  @click="addTypeProp"
                >
                  + 添加属性
                </button>
              </div>
            </div>
          </div>

          <!-- 3D: PROCESS DEFINITION -->
          <div
            v-else-if="selectedKind === 'process_definition'"
            class="dyn-box"
            data-testid="kind-panel-process_definition"
          >
            <label class="check-row">
              <input
                v-model="generateSkeleton"
                type="checkbox"
                data-testid="process-def-skeleton-checkbox"
              />
              <span>
                <strong>自动生成基础状态机与自动建单 Markdown 骨架</strong>
                （含初始态 <code>▸ 待处理</code>、终态 <code>◎ 已完成</code> 与示例迁移规则）
              </span>
            </label>
            <div class="hint-box">
              提示：发布后将生成不可变语义清单，旧运行实例继续锁定原版本零漂移。
            </div>
          </div>

          <!-- 3E: PROCESS INSTANCE -->
          <div
            v-else-if="selectedKind === 'process_instance'"
            class="dyn-box"
            data-testid="kind-panel-process_instance"
          >
            <label class="field-grp">
              <span class="field-lbl">必选绑定过程定义与锁定版本</span>
              <select
                v-model.number="selectedProcessDefIndex"
                class="t-select"
                data-testid="process-instance-def-select"
              >
                <option
                  v-for="(def, idx) in effectiveProcessDefs"
                  :key="`${def.id}@v${def.version}`"
                  :value="idx"
                >
                  {{ def.label }}
                </option>
              </select>
            </label>
            <div class="form-row">
              <label class="field-grp">
                <span class="field-lbl">自定义过程定义 ID（可选，覆盖上方选择）</span>
                <input
                  v-model="customProcessDefId"
                  class="t-input mono"
                  type="text"
                  placeholder="例如 process:review"
                  data-testid="process-instance-custom-def-id"
                />
              </label>
              <label class="field-grp">
                <span class="field-lbl">自定义锁定版本（正整数）</span>
                <input
                  v-model.number="customProcessDefVersion"
                  class="t-input mono tabular"
                  type="number"
                  min="1"
                  data-testid="process-instance-custom-def-version"
                />
              </label>
            </div>
            <div class="form-row">
              <label
                v-for="(slot, idx) in roleBindings"
                :key="slot.role"
                class="field-grp"
              >
                <span class="field-lbl">必填角色槽位 {{ idx + 1 }}：{{ slot.role }} (⬡)</span>
                <input
                  v-model="slot.target"
                  class="t-input"
                  type="text"
                  :placeholder="`输入${slot.role}对象名称或标识`"
                  :data-testid="`process-instance-role-${idx}`"
                />
              </label>
            </div>
          </div>
        </section>

        <p v-if="errorMessage" class="create-error" role="alert" data-testid="create-object-error">
          {{ errorMessage }}
        </p>

        <div v-if="createdResult" class="success-banner" data-testid="create-object-success">
          <strong>✓ 已创建词条并分配私有草稿</strong>
          <span class="mono">
            {{ createdResult.entity_id }} · draft_id: {{ createdResult.draft_id }}
          </span>
        </div>

        <footer class="create-modal__ft">
          <div class="create-modal__ft-note">
            <span>创建后将立即分配私有草稿并进入编辑态。</span>
            <span
              v-if="showStrictFooterPill"
              class="strict-pill"
              data-testid="strict-footer-pill"
            >
              严格模式已开启 · 零自动建单
            </span>
          </div>
          <div class="create-modal__ft-actions">
            <button type="button" class="btn-sm" @click="emit('close')">取消</button>
            <button
              type="submit"
              class="btn-primary"
              :disabled="submitting"
              data-testid="create-object-submit"
            >
              {{ submitting ? '创建中…' : '创建并进入编辑 →' }}
            </button>
          </div>
        </footer>
      </form>
    </div>
  </div>
</template>

<style scoped>
.create-backdrop {
  position: fixed;
  inset: 0;
  z-index: 60;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
  background: rgba(10, 15, 24, 0.72);
}

.create-modal {
  width: min(760px, 100%);
  max-height: calc(100vh - 48px);
  display: flex;
  flex-direction: column;
  background: var(--erya-bg-surface);
  border: 1px solid var(--erya-signal-ice);
  box-shadow: 0 22px 56px rgba(0, 0, 0, 0.7);
}

.create-modal__hd {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 11px 16px;
  background: var(--erya-bg-elevated);
  border-bottom: 1px solid var(--erya-border-strong);
}

.create-modal__title {
  display: flex;
  align-items: center;
  gap: 8px;
  font-family: var(--erya-font-display);
  font-size: 15px;
  font-weight: 700;
  color: var(--erya-text-primary);
}

.create-modal__kicker {
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 500;
  color: var(--erya-text-muted);
}

.create-btn-close {
  width: 26px;
  height: 26px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-inset);
  color: var(--erya-text-secondary);
  font-size: 15px;
  font-weight: 700;
}

.create-modal__body {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding: 14px 16px;
  overflow-y: auto;
}

.sec-hd {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 7px;
}

.sec-label {
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 700;
  color: var(--erya-text-secondary);
}

.sec-warn {
  font-size: 11px;
  font-weight: 600;
  color: #dfb564;
}

.kind-grid {
  display: grid;
  grid-template-columns: repeat(5, 1fr);
  gap: 8px;
}

.kind-card {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 9px 10px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-inset);
  color: var(--erya-text-secondary);
  text-align: left;
}

.kind-card.is-active {
  border-color: #8db4d6;
  background: var(--erya-signal-ice-tint);
  color: var(--erya-text-primary);
}

.kind-card__title {
  font-size: 12.5px;
  font-weight: 700;
  color: var(--erya-text-primary);
}

.kind-card__desc {
  font-size: 11px;
  line-height: 1.35;
  color: var(--erya-text-muted);
}

.rel-guide {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: 7px;
  padding: 6px 10px;
  border-left: 2px solid var(--erya-signal-ice);
  background: var(--erya-bg-inset);
  font-size: 11.5px;
  color: var(--erya-text-secondary);
}

.rel-guide code {
  font-family: var(--erya-font-mono);
  color: #8db4d6;
}

.link-btn {
  padding: 2px 8px;
  border: 1px solid var(--erya-signal-ice);
  background: transparent;
  color: #8db4d6;
  font-size: 11px;
  font-weight: 600;
  white-space: nowrap;
}

.common-box,
.dyn-box {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 11px 12px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-inset);
}

.dyn-box {
  background: var(--erya-bg-elevated);
}

.form-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
}

.field-grp {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.field-lbl {
  font-size: 11.5px;
  font-weight: 600;
  color: var(--erya-text-secondary);
}

.policy-note {
  color: #8db4d6;
  font-weight: 500;
}

.t-input,
.t-select {
  width: 100%;
  height: 30px;
  padding: 0 9px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-surface);
  color: var(--erya-text-primary);
  font-size: 12.5px;
}

.mono {
  font-family: var(--erya-font-mono);
}

.uri-preview {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 9px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-void);
}

.uri-preview__lines {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
  font-family: var(--erya-font-mono);
  font-size: 11px;
}

.uri-preview__display {
  color: #8db4d6;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.uri-preview__canonical {
  color: var(--erya-text-muted);
  font-size: 10.5px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.seg-group {
  display: flex;
}

.seg-opt {
  flex: 1;
  height: 28px;
  border: 1px solid var(--erya-border-strong);
  border-right-width: 0;
  background: var(--erya-bg-surface);
  color: var(--erya-text-secondary);
  font-size: 11.5px;
  font-weight: 600;
}

.seg-opt:last-child {
  border-right-width: 1px;
}

.seg-opt.is-active {
  border-color: #8db4d6;
  border-right-width: 1px;
  background: var(--erya-signal-ice-tint);
  color: #8db4d6;
}

.pill-row {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.tag-pill {
  padding: 4px 9px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-inset);
  color: var(--erya-text-secondary);
  font-size: 11.5px;
  font-weight: 600;
}

.tag-pill.is-active {
  border-color: #8db4d6;
  background: var(--erya-signal-ice-tint);
  color: #8db4d6;
}

.prop-add-row {
  display: flex;
  gap: 6px;
}

.strict-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 8px 10px;
  border: 1px solid var(--erya-signal-amber);
  background: var(--erya-bg-inset);
}

.strict-row--neutral {
  border-color: var(--erya-border-strong);
}

.strict-row__title {
  font-size: 12px;
  font-weight: 700;
  color: var(--erya-text-primary);
}

.strict-row__title--amber {
  color: #dfb564;
}

.strict-row__hint {
  font-size: 11px;
  color: var(--erya-text-muted);
}

.radio-row {
  display: flex;
  gap: 14px;
  font-size: 12px;
}

.radio-lbl,
.check-row {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  cursor: pointer;
  font-size: 12px;
}

.hint-box {
  padding: 6px 8px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  color: var(--erya-text-muted);
  font-size: 11.5px;
}

.create-error {
  margin: 0;
  padding: 8px 10px;
  border-left: 3px solid var(--erya-signal-crimson);
  background: var(--erya-signal-crimson-tint);
  color: #df7b7e;
  font-size: 12px;
}

.success-banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 12px;
  border: 1px solid var(--erya-signal-sage);
  background: var(--erya-signal-sage-tint);
  color: #7ec4a7;
  font-size: 12px;
}

.create-modal__ft {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding-top: 10px;
  border-top: 1px solid var(--erya-border-strong);
}

.create-modal__ft-note {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 11.5px;
  color: var(--erya-text-muted);
}

.strict-pill {
  padding: 1px 6px;
  border: 1px solid var(--erya-signal-amber);
  background: var(--erya-signal-amber-tint);
  color: #dfb564;
  font-weight: 700;
  white-space: nowrap;
}

.create-modal__ft-actions {
  display: flex;
  gap: 8px;
  flex-shrink: 0;
}

.btn-sm {
  height: 28px;
  padding: 0 11px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-surface);
  color: var(--erya-text-primary);
  font-size: 12px;
  font-weight: 600;
  white-space: nowrap;
}

.btn-sm.is-on {
  border-color: #7ec4a7;
  color: #7ec4a7;
}

.btn-sm.is-strict-on {
  border-color: #dfb564;
  background: var(--erya-signal-amber-tint);
  color: #dfb564;
}

.btn-primary {
  height: 30px;
  padding: 0 14px;
  border: 1px solid #7ec4a7;
  background: var(--erya-signal-sage);
  color: #ecfdf5;
  font-size: 12px;
  font-weight: 700;
}

.btn-primary:disabled {
  opacity: 0.55;
  cursor: default;
}
</style>
