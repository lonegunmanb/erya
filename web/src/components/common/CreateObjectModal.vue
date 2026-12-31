<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ApiError } from '../../api/client'
import { HttpOverlayApi, type OverlayItemOp, type OverlayMeta } from '../../api/overlay'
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
import {
  HttpWikiApi,
  type CatalogEntityMeta,
  type CatalogResp,
  type CatalogSpaceNode,
  type WikiReadResp,
} from '../../api/wiki'
import { overlayState, setOverlayWorking } from '../../stores/overlay'
import { validateWorkspaceId } from '../../utils/eryaUri'

export interface SpaceChoice {
  path: string
  defaultVisibility?: string
  defaultVisibilityRaw?: string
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
  getWiki?(
    entityId: string,
    options?: { version?: number; signal?: AbortSignal },
  ): Promise<WikiReadResp>
}

const DEFAULT_SPACES: SpaceChoice[] = [
  { path: '/china/shanghai/sales', defaultVisibility: '向下内部', defaultVisibilityRaw: 'INTERNAL', policyLabel: '需人工审阅' },
  { path: '/china/shanghai/corp', defaultVisibility: '公开', defaultVisibilityRaw: 'PUBLIC', policyLabel: 'Owner 直发' },
  { path: '/finance/pe-funds', defaultVisibility: '公开', defaultVisibilityRaw: 'PUBLIC', policyLabel: '需人工审阅' },
  { path: '/legal/contracts', defaultVisibility: '封闭私有', defaultVisibilityRaw: 'PRIVATE', policyLabel: '私有隔离' },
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
    activeOverlay?: OverlayMeta | null
    overlayRouteId?: string | null
    overlayResolving?: boolean
    overlayLoadError?: string
  }>(),
  {
    workspaceId: '',
    defaultSpacePath: '',
    spaces: undefined,
    availableTypes: undefined,
    availableProcessDefs: undefined,
    catalogApi: undefined,
    previewEntityId: '',
    activeOverlay: null,
    overlayRouteId: '',
    overlayResolving: false,
    overlayLoadError: '',
  },
)

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'created', result: CreatedObjectResult): void
  (e: 'open-cross-space-link'): void
  (e: 'retry-overlay'): void
  (
    e: 'created-in-overlay',
    payload: {
      overlay_id: string
      entity_id: string
      name: string
      object_kind: ObjectKind
      space_path: string
    },
  ): void
}>()

interface OverlayDiffNode {
  entity_id?: string
  status?: string
  name?: string
  object_kind?: string
  [key: string]: unknown
}

interface OverlayGraphDiffResp {
  nodes?: OverlayDiffNode[]
}

interface OverlayEntityDetailResp {
  object_kind?: string
  entity_kind?: string
  owner_space_path?: string
  visibility?: string
  content_markdown?: string
  base_markdown?: string
  name?: string
  [key: string]: unknown
}

interface FormSubmissionSnapshot {
  openLifetime: number
  overlayId: string
  overlaySpacePath: string
  overlayTitle: string
  overlayStatus: string
  overlayRevision: number
  entityId: string
  name: string
  objectKind: ObjectKind
  spacePath: string
  visibility: ObjectVisibilityChoice
  workspaceId: string
  canonicalUri: string
  displayUri: string
  typeIds: string[]
  autoAcceptLinks: boolean
  eventTypeId: string
  eventTimeMode: 'exact' | 'range'
  eventEffectiveAt: string
  eventEffectiveFrom: string
  eventEffectiveTo: string
  evidenceSource: 'self_report' | 'attachment'
  evidenceAttachment: string
  strictNoAutoSpawn: boolean
  parentTypeId: string
  typeProps: string[]
  generateSkeleton: boolean
  processDefId: string
  processDefVersion: number
  roleBindings: ProcessInstanceRoleSlot[]
  kindTitle: string
}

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
const catalogEntityRegistry = ref<Record<string, CatalogEntityMeta>>({})
const authorityInput = ref(props.workspaceId || 'ws_01')
const catalogLoaded = ref(false)
const catalogError = ref('')
const catalogLoading = ref(false)

const effectiveSpaces = computed<SpaceChoice[]>(() => {
  let base: SpaceChoice[]
  if (props.spaces && props.spaces.length > 0) {
    base = props.spaces
  } else if (catalogSpaces.value.length > 0) {
    base = catalogSpaces.value
  } else {
    base = DEFAULT_SPACES
  }
  const overlaySpace = props.activeOverlay?.space_path?.trim()
  if (overlaySpace && !base.some((space) => space.path === overlaySpace)) {
    const catalogMeta = catalogSpaces.value.find((space) => space.path === overlaySpace)
    return [catalogMeta ? { ...catalogMeta } : { path: overlaySpace }, ...base]
  }
  return base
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
const overlayDiffNodes = ref<OverlayDiffNode[]>([])
const overlayDiffLoaded = ref(false)
const overlayDiffError = ref('')
const overlayDiffOverlayId = ref<string | null>(null)
const overlayDiffSnapshotKey = ref('')
const resolvedOverlayTitles = ref<Record<string, string>>({})
const resolvedBaseTitles = ref<Record<string, string>>({})
const overlayApi = new HttpOverlayApi()
let submitController: AbortController | null = null
let catalogController: AbortController | null = null
let catalogLoadSeq = 0
let overlayDiffController: AbortController | null = null
let overlayDiffSeq = 0
let formLifetime = 0
let workingOpsOverlayId: string | null = null

function normalizeVisibilityValue(raw?: string): ObjectVisibilityChoice | '' {
  switch ((raw ?? '').trim().toUpperCase()) {
    case 'PUBLIC':
      return 'PUBLIC'
    case 'INTERNAL':
      return 'INTERNAL'
    case 'PRIVATE':
      return 'PRIVATE'
    default:
      return ''
  }
}

function visibilityChoiceFromLabel(label?: string): ObjectVisibilityChoice | '' {
  const normalized = normalizeVisibilityValue(label)
  if (normalized) return normalized
  switch ((label ?? '').trim()) {
    case '公开':
      return 'PUBLIC'
    case '向下内部':
      return 'INTERNAL'
    case '封闭私有':
      return 'PRIVATE'
    default:
      return ''
  }
}

function resolveSpaceDefaultVisibility(space?: SpaceChoice | null): ObjectVisibilityChoice {
  if (!space) return 'INTERNAL'
  return (
    normalizeVisibilityValue(space.defaultVisibilityRaw) ||
    visibilityChoiceFromLabel(space.defaultVisibility) ||
    'INTERNAL'
  )
}

function errorText(error: unknown, fallback: string): string {
  return error instanceof Error && error.message ? error.message : fallback
}

function isIgnorableReadError(error: unknown): boolean {
  const status = error instanceof ApiError
    ? error.status
    : (error as { status?: number } | null)?.status
  return status === 403 || status === 404
}

function extractMarkdownTitle(markdown?: string): string {
  if (typeof markdown !== 'string' || markdown.trim() === '') return ''
  for (const line of markdown.split(/\r?\n/)) {
    const match = line.match(/^[ \t]*#{1,6}[ \t]+(.*)$/)
    if (!match) continue
    const raw = (match[1] ?? '').replace(/[ \t]+$/, '')
    const title = (/^#+$/.test(raw) ? '' : raw.replace(/[ \t]+#+$/, '')).trim()
    if (title) return title
  }
  return ''
}

function extractWikiTitle(wiki: WikiReadResp | null | undefined, entityId: string): string {
  if (!wiki) return ''
  return (
    extractMarkdownTitle(wiki.content_markdown) ||
    (typeof wiki.headings?.[0]?.text === 'string' ? wiki.headings[0].text.trim() : '') ||
    (typeof wiki.entities?.[entityId]?.name === 'string' ? wiki.entities[entityId].name.trim() : '')
  )
}

function overlaySnapshotKeyFor(overlayId: string, revision: number): string {
  const working = overlayState.activeOverlayId === overlayId ? overlayState.workingCount : 0
  return `${overlayId}|${revision}|${working}`
}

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
      .map(([key, node]) => {
        const rawVisibility = (node.default_object_visibility ?? node.package_visibility ?? '')
          .toString()
          .trim()
          .toUpperCase()
        return {
          path: node.path || key,
          defaultVisibility: mapVisibilityLabel(rawVisibility),
          defaultVisibilityRaw: normalizeVisibilityValue(rawVisibility) || undefined,
          policyLabel: mapPolicyLabel(node),
        }
      })
      .sort((a, b) => a.path.localeCompare(b.path))
    if (spaces.length > 0) {
      catalogSpaces.value = spaces
      const lockedOverlaySpace = props.activeOverlay?.space_path?.trim()
      if (lockedOverlaySpace) {
        spacePath.value = lockedOverlaySpace
      } else if (!spaces.some((s) => s.path === spacePath.value)) {
        spacePath.value = props.defaultSpacePath && spaces.some((s) => s.path === props.defaultSpacePath)
          ? props.defaultSpacePath
          : spaces[0].path
      }
    }
  }

  catalogEntityRegistry.value =
    cat?.entity_registry && typeof cat.entity_registry === 'object'
      ? (cat.entity_registry as Record<string, CatalogEntityMeta>)
      : {}
  resolvedBaseTitles.value = {}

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
  if (!props.activeOverlay && props.spaces && props.availableProcessDefs && props.workspaceId) {
    catalogLoaded.value = true
    catalogError.value = ''
    return
  }
  catalogController?.abort()
  const controller = new AbortController()
  catalogController = controller
  const seq = ++catalogLoadSeq
  catalogLoading.value = true
  catalogError.value = ''
  try {
    const resp = await catalogClient.value.getCatalog({ signal: controller.signal })
    if (seq !== catalogLoadSeq || controller.signal.aborted || !props.open) {
      return
    }
    extractCatalogChoices(resp)
    catalogLoaded.value = true
    catalogError.value = ''
  } catch (error) {
    if (seq !== catalogLoadSeq || controller.signal.aborted) {
      return
    }
    catalogLoaded.value = false
    catalogError.value = errorText(error, '加载目录注册表失败')
  } finally {
    if (catalogController === controller) {
      catalogController = null
      catalogLoading.value = false
    }
  }
}

async function loadOverlayDiffForValidation(
  overlay: Pick<OverlayMeta, 'overlay_id' | 'current_rev' | 'working_item_count'> | null = props.activeOverlay,
): Promise<void> {
  if (!overlay?.overlay_id) {
    overlayDiffController?.abort()
    overlayDiffController = null
    overlayDiffSeq += 1
    overlayDiffNodes.value = []
    overlayDiffLoaded.value = true
    overlayDiffError.value = ''
    overlayDiffOverlayId.value = null
    overlayDiffSnapshotKey.value = ''
    resolvedOverlayTitles.value = {}
    return
  }
  const overlayId = overlay.overlay_id
  const snapshotKey = overlaySnapshotKeyFor(overlayId, overlay.current_rev ?? 0)
  if (overlayDiffOverlayId.value !== overlayId) {
    overlayDiffNodes.value = []
    resolvedOverlayTitles.value = {}
  }
  const seq = ++overlayDiffSeq
  overlayDiffController?.abort()
  const controller = new AbortController()
  overlayDiffController = controller
  overlayDiffLoaded.value = false
  overlayDiffError.value = ''
  try {
    const resp = (await overlayApi.getOverlayGraphDiff(
      overlayId,
      { diff_only: true, include_working: true, max_nodes: 500 },
      { signal: controller.signal },
    )) as OverlayGraphDiffResp | null
    if (
      seq !== overlayDiffSeq ||
      controller.signal.aborted ||
      !props.open ||
      props.activeOverlay?.overlay_id !== overlayId ||
      overlaySnapshotKeyFor(overlayId, overlay.current_rev ?? 0) !== snapshotKey
    ) {
      return
    }
    overlayDiffNodes.value = Array.isArray(resp?.nodes) ? resp!.nodes : []
    overlayDiffOverlayId.value = overlayId
    overlayDiffSnapshotKey.value = snapshotKey
    overlayDiffLoaded.value = true
    overlayDiffError.value = ''
    resolvedOverlayTitles.value = {}
  } catch (error) {
    if (
      seq !== overlayDiffSeq ||
      controller.signal.aborted ||
      props.activeOverlay?.overlay_id !== overlayId
    ) {
      return
    }
    overlayDiffNodes.value = []
    overlayDiffLoaded.value = false
    overlayDiffError.value = errorText(error, '加载描图变更集失败')
  } finally {
    if (overlayDiffController === controller) {
      overlayDiffController = null
    }
  }
}

async function resolveCollisionTitles(
  snapshot: FormSubmissionSnapshot,
  signal: AbortSignal,
): Promise<{ overlayTitles: Map<string, string>; baseTitles: Map<string, string> }> {
  const overlayTitles = new Map<string, string>()
  const baseTitles = new Map<string, string>()
  type TitleTask = { kind: 'overlay' | 'base'; id: string }
  const tasks: TitleTask[] = []

  for (const node of overlayDiffNodes.value) {
    const id = node?.entity_id
    if (!id) continue
    const wireName = typeof node.name === 'string' ? node.name.trim() : ''
    if (wireName) {
      overlayTitles.set(id, wireName)
      continue
    }
    const cached = resolvedOverlayTitles.value[id]
    if (cached) {
      overlayTitles.set(id, cached)
      continue
    }
    tasks.push({ kind: 'overlay', id })
  }

  for (const [id, meta] of Object.entries(catalogEntityRegistry.value ?? {})) {
    const rawName = (meta as Record<string, unknown> | undefined)?.name
    const wireName = typeof rawName === 'string' ? rawName.trim() : ''
    if (wireName) {
      baseTitles.set(id, wireName)
      continue
    }
    const cached = resolvedBaseTitles.value[id]
    if (cached) {
      baseTitles.set(id, cached)
      continue
    }
    tasks.push({ kind: 'base', id })
  }

  const wikiReader = props.catalogApi?.getWiki
    ? props.catalogApi.getWiki.bind(props.catalogApi)
    : fallbackCatalogApi.getWiki.bind(fallbackCatalogApi)
  let cursor = 0
  let firstError: unknown = null
  const worker = async (): Promise<void> => {
    while (cursor < tasks.length && !firstError && !signal.aborted) {
      const task = tasks[cursor++]
      if (!task) continue
      try {
        if (task.kind === 'overlay') {
          const detail = (await overlayApi.getOverlayEntity(
            snapshot.overlayId,
            task.id,
            { include_working: true },
            { signal },
          )) as OverlayEntityDetailResp | null
          if (signal.aborted) return
          const title =
            (typeof detail?.name === 'string' ? detail.name.trim() : '') ||
            extractMarkdownTitle(detail?.content_markdown) ||
            extractMarkdownTitle(detail?.base_markdown)
          if (title) {
            overlayTitles.set(task.id, title)
            resolvedOverlayTitles.value = { ...resolvedOverlayTitles.value, [task.id]: title }
          }
        } else {
          const wiki = await wikiReader(task.id, { signal })
          if (signal.aborted) return
          const title = extractWikiTitle(wiki, task.id)
          if (title) {
            baseTitles.set(task.id, title)
            resolvedBaseTitles.value = { ...resolvedBaseTitles.value, [task.id]: title }
          }
        }
      } catch (error) {
        if (signal.aborted) return
        if (!isIgnorableReadError(error)) {
          firstError = error
        }
      }
    }
  }

  const workerCount = Math.min(6, tasks.length)
  await Promise.all(Array.from({ length: workerCount }, () => worker()))
  if (signal.aborted) return { overlayTitles, baseTitles }
  if (firstError) throw firstError
  return { overlayTitles, baseTitles }
}

const currentKindMeta = computed(
  () => KIND_CARDS.find((c) => c.kind === selectedKind.value) ?? KIND_CARDS[1],
)

const selectedSpaceMeta = computed(() => {
  const targetPath = props.activeOverlay?.space_path || spacePath.value
  return (
    effectiveSpaces.value.find((s) => s.path === targetPath) ?? {
      path: targetPath,
      defaultVisibility: '向下内部',
      defaultVisibilityRaw: 'INTERNAL',
      policyLabel: '需人工审阅',
    }
  )
})

const normalizedOverlayRouteId = computed(() => (props.overlayRouteId ?? '').trim())

const overlayGateActive = computed(() => {
  const routeId = normalizedOverlayRouteId.value
  return Boolean(routeId) && (!props.activeOverlay || props.activeOverlay.overlay_id !== routeId)
})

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
  formLifetime += 1
  submitController?.abort()
  submitController = null
  submitting.value = false
  errorMessage.value = ''
  createdResult.value = null
  copiedUri.value = false
  if (props.workspaceId.trim()) {
    authorityInput.value = props.workspaceId.trim()
  }
  if (props.activeOverlay?.space_path) {
    spacePath.value = props.activeOverlay.space_path
  } else {
    spacePath.value = props.defaultSpacePath || effectiveSpaces.value[0]?.path || '/'
  }
  generatedEntityId.value = props.previewEntityId || generateCanonicalObjectId()
  catalogLoaded.value = false
  catalogError.value = ''
  resolvedBaseTitles.value = {}
  overlayDiffLoaded.value = false
  overlayDiffError.value = ''
  overlayDiffNodes.value = []
  overlayDiffOverlayId.value = null
  overlayDiffSnapshotKey.value = ''
  resolvedOverlayTitles.value = {}
  workingOpsOverlayId = null
  if (props.activeOverlay) {
    void loadOverlayDiffForValidation(props.activeOverlay)
    void loadWorkspaceCatalog()
  } else if (!normalizedOverlayRouteId.value) {
    overlayDiffLoaded.value = true
    void loadWorkspaceCatalog()
  }
}

watch(
  () => props.open,
  (isOpen) => {
    if (isOpen) {
      resetForOpen()
    } else {
      formLifetime += 1
      submitController?.abort()
      submitController = null
      submitting.value = false
      catalogController?.abort()
      catalogController = null
      catalogLoading.value = false
      overlayDiffController?.abort()
      overlayDiffController = null
      overlayDiffSeq += 1
    }
  },
  { immediate: true },
)

watch(
  () => props.previewEntityId,
  (nextId) => {
    if (nextId && nextId !== generatedEntityId.value) {
      generatedEntityId.value = nextId
      formLifetime += 1
    }
  },
)

watch(
  () => props.activeOverlay?.overlay_id,
  (overlayId, previousId) => {
    if (!props.open || overlayId === previousId) {
      return
    }
    formLifetime += 1
    submitController?.abort()
    submitController = null
    submitting.value = false
    workingOpsOverlayId = null
    if (overlayState.workingOps.length > 0) {
      setOverlayWorking([], overlayState.workingCount)
    }
    errorMessage.value = ''
    overlayDiffLoaded.value = false
    overlayDiffError.value = ''
    overlayDiffNodes.value = []
    overlayDiffOverlayId.value = null
    overlayDiffSnapshotKey.value = ''
    resolvedOverlayTitles.value = {}
    if (overlayId && props.activeOverlay?.space_path) {
      spacePath.value = props.activeOverlay.space_path
      void loadOverlayDiffForValidation(props.activeOverlay)
      if (!catalogLoaded.value || catalogError.value) {
        void loadWorkspaceCatalog()
      }
    } else if (!normalizedOverlayRouteId.value && !overlayId) {
      spacePath.value = props.defaultSpacePath || effectiveSpaces.value[0]?.path || '/'
      overlayDiffLoaded.value = true
    }
  },
)

watch(
  normalizedOverlayRouteId,
  (nextId, previousId) => {
    if (!props.open || nextId === previousId) {
      return
    }
    if (!nextId && !props.activeOverlay) {
      overlayDiffLoaded.value = true
      overlayDiffError.value = ''
      overlayDiffNodes.value = []
      overlayDiffOverlayId.value = null
      overlayDiffSnapshotKey.value = ''
      resolvedOverlayTitles.value = {}
      workingOpsOverlayId = null
      spacePath.value = props.defaultSpacePath || effectiveSpaces.value[0]?.path || '/'
      void loadWorkspaceCatalog()
    }
  },
)

watch(
  () => [
    props.activeOverlay?.overlay_id,
    props.activeOverlay?.current_rev ?? 0,
    overlayState.workingCount,
  ] as const,
  ([overlayId, revision, working], previous) => {
    if (!props.open || !overlayId || !previous) {
      return
    }
    if (overlayId !== previous[0]) {
      return
    }
    if (revision === previous[1] && working === previous[2]) {
      return
    }
    overlayDiffLoaded.value = false
    overlayDiffError.value = ''
    void loadOverlayDiffForValidation(props.activeOverlay)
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

function captureFormSnapshot(): FormSubmissionSnapshot {
  const overlay = props.activeOverlay
  const procDef = resolvedProcessDefBinding()
  const kindMeta = KIND_CARDS.find((card) => card.kind === selectedKind.value) ?? KIND_CARDS[1]
  return {
    openLifetime: formLifetime,
    overlayId: overlay?.overlay_id ?? '',
    overlaySpacePath: overlay?.space_path?.trim() ?? '',
    overlayTitle: overlay?.title ?? '',
    overlayStatus: overlay?.status ?? '',
    overlayRevision: overlay?.current_rev ?? 0,
    entityId: generatedEntityId.value,
    name: objectName.value.trim(),
    objectKind: selectedKind.value,
    spacePath: spacePath.value.trim(),
    visibility: visibility.value,
    workspaceId: effectiveWorkspaceId.value,
    canonicalUri: liveUris.value.canonicalUri,
    displayUri: liveUris.value.displayUri,
    typeIds: [...selectedTypeIds.value],
    autoAcceptLinks: autoAcceptLinks.value,
    eventTypeId: eventTypeId.value,
    eventTimeMode: eventTimeMode.value,
    eventEffectiveAt: eventEffectiveAt.value,
    eventEffectiveFrom: eventEffectiveFrom.value,
    eventEffectiveTo: eventEffectiveTo.value,
    evidenceSource: eventEvidenceSource.value,
    evidenceAttachment: eventEvidenceAttachment.value.trim(),
    strictNoAutoSpawn: strictNoAutoSpawn.value,
    parentTypeId: parentTypeId.value,
    typeProps: [...typeProps.value],
    generateSkeleton: generateSkeleton.value,
    processDefId: procDef.id,
    processDefVersion: procDef.version,
    roleBindings: roleBindings.value.map((slot) => ({
      role: slot.role.trim(),
      target: slot.target.trim(),
    })),
    kindTitle: kindMeta.title,
  }
}

function isSubmissionCurrent(snapshot: FormSubmissionSnapshot): boolean {
  if (!props.open || snapshot.openLifetime !== formLifetime) {
    return false
  }
  if (snapshot.overlayId) {
    return (
      props.activeOverlay?.overlay_id === snapshot.overlayId &&
      overlayState.activeOverlayId === snapshot.overlayId
    )
  }
  return !props.activeOverlay && !overlayState.activeOverlayId && !normalizedOverlayRouteId.value
}

function buildInitialMarkdownFromSnapshot(snapshot: FormSubmissionSnapshot): string {
  return buildInitialObjectMarkdown({
    object_kind: snapshot.objectKind,
    name: snapshot.name,
    entity_id: snapshot.entityId,
    strict_no_auto_spawn: snapshot.strictNoAutoSpawn,
    type_ids: snapshot.typeIds,
    event_type_id: snapshot.eventTypeId,
    effective_at: snapshot.eventTimeMode === 'exact' ? snapshot.eventEffectiveAt : undefined,
    effective_from: snapshot.eventTimeMode === 'range' ? snapshot.eventEffectiveFrom : undefined,
    effective_to: snapshot.eventTimeMode === 'range' ? snapshot.eventEffectiveTo : undefined,
    parent_type_id: snapshot.parentTypeId,
    initial_props: snapshot.typeProps,
    generate_skeleton: snapshot.generateSkeleton,
    process_def_id: snapshot.processDefId,
    process_def_version: snapshot.processDefVersion,
    role_bindings: snapshot.roleBindings,
  })
}

function buildPayloadFromSnapshot(snapshot: FormSubmissionSnapshot): CreateObjectPayload {
  const payload: CreateObjectPayload = {
    object_kind: snapshot.objectKind,
    name: snapshot.name,
    space_path: snapshot.spacePath,
    visibility: snapshot.visibility,
    workspace_id: snapshot.workspaceId,
    entity_id: snapshot.entityId,
    canonical_uri: snapshot.canonicalUri,
    display_uri: snapshot.displayUri,
    content_markdown: '',
    summary: `创建${snapshot.kindTitle}：${snapshot.name}`,
  }

  switch (snapshot.objectKind) {
    case 'entity':
      payload.type_ids = snapshot.typeIds
      payload.auto_accept_links = snapshot.autoAcceptLinks
      break
    case 'event':
      payload.event_type_id = snapshot.eventTypeId
      if (snapshot.eventTimeMode === 'exact') {
        payload.effective_at = snapshot.eventEffectiveAt
      } else {
        payload.effective_from = snapshot.eventEffectiveFrom
        payload.effective_to = snapshot.eventEffectiveTo
      }
      payload.evidence_source = snapshot.evidenceSource
      if (snapshot.evidenceSource === 'attachment' && snapshot.evidenceAttachment) {
        payload.evidence_attachment = snapshot.evidenceAttachment
      }
      payload.strict_no_auto_spawn = snapshot.strictNoAutoSpawn
      break
    case 'type':
      payload.parent_type_id = snapshot.parentTypeId
      payload.initial_props = snapshot.typeProps
      break
    case 'process_definition':
      break
    case 'process_instance':
      payload.process_def_id = snapshot.processDefId
      payload.process_def_version = snapshot.processDefVersion
      payload.role_bindings = snapshot.roleBindings
      break
  }

  payload.content_markdown = buildInitialMarkdownFromSnapshot(snapshot)
  return payload
}

function buildOverlayContentMarkdown(snapshot: FormSubmissionSnapshot): string {
  const base = buildInitialMarkdownFromSnapshot(snapshot)
  if (
    snapshot.objectKind === 'event' &&
    snapshot.evidenceSource === 'attachment' &&
    snapshot.evidenceAttachment
  ) {
    return `${base.trimEnd()}\n\n## 原始依据\n${snapshot.evidenceAttachment}\n`
  }
  return base
}

const TERMINAL_OVERLAY_STATUSES = new Set(['APPLIED', 'DISCARDED', 'MERGED'])

function isTerminalOverlayStatus(status: string | null | undefined): boolean {
  return TERMINAL_OVERLAY_STATUSES.has((status ?? '').trim().toUpperCase())
}

function resolveOverlayVisibility(snapshot: FormSubmissionSnapshot): string {
  if (snapshot.visibility !== 'INHERIT') {
    return snapshot.visibility
  }
  const targetPath = snapshot.overlaySpacePath || snapshot.spacePath
  const space = effectiveSpaces.value.find((item) => item.path === targetPath)
  return resolveSpaceDefaultVisibility(space ?? selectedSpaceMeta.value)
}

function findOverlayCollision(
  snapshot: FormSubmissionSnapshot,
  overlayTitles: Map<string, string>,
  baseTitles: Map<string, string>,
): string | null {
  const registry = catalogEntityRegistry.value ?? {}
  if (snapshot.entityId && registry[snapshot.entityId]) {
    return `词条 ID「${snapshot.entityId}」已存在，存在重名或 ID 冲突，请更换标识后再创建`
  }
  if (snapshot.entityId && overlayDiffNodes.value.some((node) => node?.entity_id === snapshot.entityId)) {
    return `词条 ID「${snapshot.entityId}」已在当前描图中存在（重名或 ID 冲突），请更换标识后再创建`
  }
  const targetName = snapshot.name.trim()
  if (targetName) {
    for (const [id, meta] of Object.entries(registry)) {
      const rawName = (meta as Record<string, unknown> | undefined)?.name
      const label = (
        baseTitles.get(id) || (typeof rawName === 'string' ? rawName.trim() : '')
      ).trim()
      if (label && label === targetName) {
        return `词条名称「${targetName}」已存在（重名冲突），请更换名称后再创建`
      }
    }
    for (const node of overlayDiffNodes.value) {
      const id = node?.entity_id
      if (!id) continue
      const rawName = node?.name
      const label = (
        overlayTitles.get(id) || (typeof rawName === 'string' ? rawName.trim() : '')
      ).trim()
      if (label && label === targetName) {
        return `词条名称「${targetName}」已在当前描图中存在（重名冲突），请更换名称后再创建`
      }
    }
  }
  return null
}

function buildOverlayOpsFromSnapshot(
  snapshot: FormSubmissionSnapshot,
  resolvedVisibility: string,
): OverlayItemOp[] {
  const contentMarkdown = buildOverlayContentMarkdown(snapshot)
  const summary = `创建${snapshot.kindTitle}：${snapshot.name}`
  const entityReg: Record<string, unknown> = {
    entity_id: snapshot.entityId,
    owner_space_path: snapshot.overlaySpacePath,
    object_kind: snapshot.objectKind,
    visibility: resolvedVisibility,
    name: snapshot.name,
  }
  if (snapshot.objectKind === 'entity') {
    entityReg.auto_accept_links = snapshot.autoAcceptLinks
  }
  return [
    {
      op: 'UPSERT',
      item_key: `ENTITY_REG:${snapshot.entityId}`,
      item: {
        kind: 'ENTITY_REG',
        entity_reg: entityReg,
      },
    },
    {
      op: 'UPSERT',
      item_key: `WIKI_DOC:${snapshot.entityId}`,
      item: {
        kind: 'WIKI_DOC',
        wiki_doc: {
          entity_id: snapshot.entityId,
          base_version: 0,
          content_markdown: contentMarkdown,
          summary,
          deleted: false,
        },
      },
    },
  ]
}

async function submitCreate(): Promise<void> {
  if (submitting.value) {
    return
  }
  errorMessage.value = ''
  if (overlayGateActive.value) {
    errorMessage.value = '描图纸元数据尚未加载完成，暂不能创建词条，请等待加载完成或重试'
    return
  }
  const snapshot = captureFormSnapshot()
  if (snapshot.overlayId && isTerminalOverlayStatus(snapshot.overlayStatus)) {
    errorMessage.value = '此描图纸已终结，处于只读归档状态，请先退出只读归档或新建描图'
    return
  }
  if (!snapshot.name) {
    errorMessage.value = '请输入词条名称'
    return
  }
  const targetSpace = snapshot.overlayId ? snapshot.overlaySpacePath : snapshot.spacePath
  if (!targetSpace) {
    errorMessage.value = '请选择归属目录包'
    return
  }
  try {
    validateWorkspaceId(snapshot.workspaceId)
  } catch {
    errorMessage.value = '工作区标识格式无效（仅支持小写字母、数字、下划线或连字符）'
    return
  }
  if (snapshot.objectKind === 'event' && snapshot.eventTimeMode === 'range') {
    if (
      snapshot.eventEffectiveFrom &&
      snapshot.eventEffectiveTo &&
      snapshot.eventEffectiveFrom > snapshot.eventEffectiveTo
    ) {
      errorMessage.value = '最早可能时刻不能晚于最晚可能时刻'
      return
    }
  }
  if (snapshot.objectKind === 'process_instance') {
    if (!snapshot.processDefId) {
      errorMessage.value = '请选择或输入要绑定的过程定义标识'
      return
    }
    if (!Number.isInteger(snapshot.processDefVersion) || snapshot.processDefVersion <= 0) {
      errorMessage.value = '过程定义版本号必须为正整数'
      return
    }
  }

  submitController?.abort()
  const controller = new AbortController()
  submitController = controller
  submitting.value = true
  try {
    if (snapshot.overlayId) {
      if (!catalogLoaded.value || catalogError.value) {
        await loadWorkspaceCatalog()
      }
      if (controller.signal.aborted || !isSubmissionCurrent(snapshot)) {
        return
      }
      if (!catalogLoaded.value || catalogError.value) {
        errorMessage.value = `重名预检失败：无法读取目录注册表（${catalogError.value || '服务不可用'}），请重试`
        return
      }

      const snapshotKey = overlaySnapshotKeyFor(snapshot.overlayId, snapshot.overlayRevision)
      if (
        !overlayDiffLoaded.value ||
        overlayDiffError.value ||
        overlayDiffOverlayId.value !== snapshot.overlayId ||
        overlayDiffSnapshotKey.value !== snapshotKey
      ) {
        await loadOverlayDiffForValidation({
          overlay_id: snapshot.overlayId,
          current_rev: snapshot.overlayRevision,
          working_item_count: overlayState.workingCount,
        })
      }
      if (controller.signal.aborted || !isSubmissionCurrent(snapshot)) {
        return
      }
      if (
        !overlayDiffLoaded.value ||
        overlayDiffError.value ||
        overlayDiffOverlayId.value !== snapshot.overlayId ||
        overlayDiffSnapshotKey.value !== snapshotKey
      ) {
        errorMessage.value = `冲突预检失败：无法读取描图变更集（${overlayDiffError.value || '服务不可用'}），请重试`
        return
      }

      let overlayTitles: Map<string, string>
      let baseTitles: Map<string, string>
      try {
        ({ overlayTitles, baseTitles } = await resolveCollisionTitles(snapshot, controller.signal))
      } catch (error) {
        if (controller.signal.aborted || !isSubmissionCurrent(snapshot)) {
          return
        }
        errorMessage.value = `重名预检失败：无法读取词条标题（${errorText(error, '服务不可用')}），请重试`
        return
      }
      if (controller.signal.aborted || !isSubmissionCurrent(snapshot)) {
        return
      }
      const collision = findOverlayCollision(snapshot, overlayTitles, baseTitles)
      if (collision) {
        errorMessage.value = collision
        return
      }

      const resolvedVisibility = resolveOverlayVisibility(snapshot)
      const ops = buildOverlayOpsFromSnapshot(snapshot, resolvedVisibility)
      const response = await overlayApi.putOverlayWorking(snapshot.overlayId, ops, {
        signal: controller.signal,
      })
      if (controller.signal.aborted || !isSubmissionCurrent(snapshot)) {
        return
      }
      const rawStaged = (response as { staged?: unknown } | null)?.staged
      const stagedCount =
        typeof rawStaged === 'number' && Number.isFinite(rawStaged) && rawStaged >= 0
          ? Math.trunc(rawStaged)
          : ops.length
      const nextCount = overlayState.workingCount + stagedCount
      const nextOps =
        workingOpsOverlayId === snapshot.overlayId
          ? [...overlayState.workingOps, ...ops]
          : [...ops]
      workingOpsOverlayId = snapshot.overlayId
      setOverlayWorking(nextOps, nextCount)
      emit('created-in-overlay', {
        overlay_id: snapshot.overlayId,
        entity_id: snapshot.entityId,
        name: snapshot.name,
        object_kind: snapshot.objectKind,
        space_path: snapshot.overlaySpacePath,
      })
      return
    }

    const payload = buildPayloadFromSnapshot(snapshot)
    const result = await apiClient.value.createObject(payload, { signal: controller.signal })
    if (controller.signal.aborted || !isSubmissionCurrent(snapshot)) {
      return
    }
    createdResult.value = result
    emit('created', result)
  } catch (error) {
    if ((error as { name?: string } | null)?.name === 'AbortError') {
      return
    }
    if (snapshot.overlayId && !isSubmissionCurrent(snapshot)) {
      return
    }
    errorMessage.value = errorText(error, '创建词条失败，请稍后重试')
  } finally {
    if (submitController === controller) {
      submitController = null
      submitting.value = false
    }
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
  overlayDiffController?.abort()
  overlayDiffController = null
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
      :class="{ 'is-overlay': Boolean(activeOverlay) || overlayGateActive }"
      role="dialog"
      aria-modal="true"
      aria-labelledby="create-object-title"
      data-testid="create-object-modal"
    >
      <header class="create-modal__hd">
        <div id="create-object-title" class="create-modal__title">
          <span>{{ activeOverlay || overlayGateActive ? '+ 在描图中新建词条' : '+ 新建词条' }}</span>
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

      <div
        v-if="overlayGateActive"
        class="overlay-gate"
        data-testid="create-object-overlay-gate"
      >
        <div v-if="!overlayLoadError" class="overlay-gate__loading" role="status">
          正在加载描图纸元数据…
        </div>
        <div v-else class="overlay-gate__error" role="alert">
          <p>描图纸加载失败：{{ overlayLoadError }}</p>
          <button
            type="button"
            class="btn-sm"
            data-testid="create-object-overlay-retry"
            @click="emit('retry-overlay')"
          >
            重试加载
          </button>
        </div>
      </div>

      <form v-else class="create-modal__body" @submit.prevent="submitCreate">
        <div
          v-if="activeOverlay"
          class="overlay-lock-bar"
          data-testid="create-object-overlay-lock"
        >
          🔒 写入目标：描图纸 [{{ activeOverlay.title }}] · 目录已锁定 {{ activeOverlay.space_path }}（不修改底图）
        </div>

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
                  :disabled="Boolean(activeOverlay)"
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
            <span v-if="activeOverlay">将暂存至当前描图纸 Working Buffer，审批 Apply 前不修改底图</span>
            <span v-else>创建后将立即分配私有草稿并进入编辑态。</span>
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
              {{ submitting ? '创建中…' : activeOverlay ? '✓ 创建并加入描图纸' : '创建并进入编辑 →' }}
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

.overlay-lock-bar {
  padding: 8px 10px;
  border: 1px solid #4d7396;
  border-left: 3px solid #8db4d6;
  background: rgba(77, 115, 150, 0.15);
  color: #dce5f0;
  font-size: 12px;
  font-weight: 600;
}

.create-modal.is-overlay {
  width: min(620px, 100%);
  background: var(--erya-bg-elevated);
}

.create-modal.is-overlay .create-modal__hd {
  padding: 10px 14px;
  background: var(--erya-bg-surface);
}

.create-modal.is-overlay .kind-card {
  align-items: center;
  padding: 8px 6px;
  text-align: center;
}

.create-modal.is-overlay .kind-card__desc {
  text-align: center;
}

.overlay-gate {
  padding: 18px 16px;
  color: var(--erya-text-secondary);
  font-size: 12.5px;
}

.overlay-gate__loading {
  padding: 12px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-inset);
  color: var(--erya-text-secondary);
}

.overlay-gate__error {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px;
  border: 1px solid #9e3e42;
  background: var(--erya-signal-crimson-tint);
  color: #fadcdf;
}

.overlay-gate__error p {
  margin: 0;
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

.t-select:disabled {
  opacity: 0.85;
  cursor: not-allowed;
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
