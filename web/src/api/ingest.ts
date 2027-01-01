import { ApiError, EryaApiClient } from './client'
import { activeCredentials } from './session'

export type IngestMode = 'SINGLE_DOC' | 'TOPIC_BATCH'

export interface IngestSourceInput {
  source_id?: string
  blob_id?: string
  filename?: string
  external_url?: string
}

export interface SubmitOverlayIngestInput {
  space_path: string
  batch_title?: string
  mode: IngestMode
  sources: IngestSourceInput[]
  idempotency_key?: string
}

export interface IngestTaskSubmitResponse {
  task_id: string
  space_path: string
  idempotency_key?: string
  status: string
}

export interface IngestTaskStatus {
  task_id: string
  space_path: string
  status: string
  overlay_id?: string
  error_summary?: string
  author_principal?: unknown
  [key: string]: unknown
}

export interface IngestApiOptions {
  signal?: AbortSignal
  delegationToken?: string
  headers?: Record<string, string>
}

export interface IngestApi {
  submitOverlayIngest(input: SubmitOverlayIngestInput, options?: IngestApiOptions): Promise<IngestTaskSubmitResponse>
  getOverlayIngestStatus(taskId: string, options?: IngestApiOptions): Promise<IngestTaskStatus>
  cancelOverlayIngest(taskId: string, options?: IngestApiOptions): Promise<IngestTaskStatus>
}

const TERMINAL_INGEST_STATUSES = new Set(['SUCCEEDED', 'FAILED', 'CANCELED', 'CANCELLED', 'ABORTED'])

export function normalizeIngestStatus(status: unknown): string {
  return typeof status === 'string' ? status.trim().toUpperCase() : ''
}

export function isTerminalIngestStatus(status: unknown): boolean {
  return TERMINAL_INGEST_STATUSES.has(normalizeIngestStatus(status))
}

export function isIngestSuccessStatus(status: unknown): boolean {
  return normalizeIngestStatus(status) === 'SUCCEEDED'
}

export function formatIngestError(cause: unknown): string {
  if (cause instanceof ApiError) {
    switch (cause.code) {
      case 'FORBIDDEN_EXTERNAL_URL':
        return '禁止投递私网或非法外链（仅允许公网 http/https 地址）。'
      case 'INVALID_INPUT':
        return '投递参数无效：单次最多 20 份来源，且附件必须属于当前目录。'
      case 'UNSUPPORTED_MEDIA_TYPE':
        return '不支持的文件格式，请上传受支持的文档或音视频文件。'
      case 'FORBIDDEN':
        return '无权执行该知识编译操作（禁止委托递归或无权取消任务）。'
      case 'AGENT_MODE_READ_ONLY':
        return '当前 AI 助手处于只读模式，无法发起或取消知识编译任务。'
      case 'NOT_FOUND':
        return '目标空间、附件或知识编译任务不存在。'
      case 'NIB_UNAVAILABLE':
        return '知识编译服务暂不可用（nib 调度器未启用），请稍后重试或联系管理员。'
      case 'SPACE_NOT_FOUND':
        return '目标目录不存在。'
      case 'SPACE_ARCHIVED':
        return '目标目录已归档，无法发起知识编译。'
      case 'CONFLICT':
        return '知识编译幂等键冲突，请刷新后重试。'
      default:
        break
    }
    if (cause.status === 503) return '知识编译服务暂不可用（nib 调度器未启用），请稍后重试。'
    if (cause.status === 403) return cause.message.trim() || '无权执行该操作。'
    if (cause.status === 404) return cause.message.trim() || '目标资源不存在。'
    if (cause.status === 400) return cause.message.trim() || '投递参数无效。'
    if (cause.message.trim() !== '') return cause.message.trim()
  }
  if (cause instanceof Error && cause.name === 'AbortError') return '请求已取消。'
  if (cause instanceof Error && cause.message.trim() !== '') return cause.message.trim()
  return '知识编译请求失败，请稍后重试。'
}

function ingestPath(taskId: string, suffix = ''): string {
  return `/api/v1/overlays/ingest/${encodeURIComponent(taskId)}${suffix}`
}

export class HttpIngestApi implements IngestApi {
  private readonly client: EryaApiClient

  constructor(client?: EryaApiClient) {
    this.client = client ?? new EryaApiClient({ getCredentials: () => activeCredentials() })
  }

  private request<T>(method: string, url: string, options: IngestApiOptions = {}, body?: unknown): Promise<T> {
    return this.client.request<T>(method, url, {
      body,
      signal: options.signal,
      delegationToken: options.delegationToken,
      headers: options.headers,
    })
  }

  submitOverlayIngest(input: SubmitOverlayIngestInput, options?: IngestApiOptions): Promise<IngestTaskSubmitResponse> {
    return this.request<IngestTaskSubmitResponse>('POST', '/api/v1/overlays/ingest', options, input)
  }

  getOverlayIngestStatus(taskId: string, options?: IngestApiOptions): Promise<IngestTaskStatus> {
    return this.request<IngestTaskStatus>('GET', ingestPath(taskId), options)
  }

  cancelOverlayIngest(taskId: string, options?: IngestApiOptions): Promise<IngestTaskStatus> {
    return this.request<IngestTaskStatus>('POST', ingestPath(taskId, '/cancel'), options)
  }
}

export const createIngestApi = (client?: EryaApiClient): IngestApi => new HttpIngestApi(client)

let defaultIngestApi: IngestApi | null = null

function ingestApi(): IngestApi {
  if (!defaultIngestApi) defaultIngestApi = new HttpIngestApi()
  return defaultIngestApi
}

export function submitOverlayIngest(
  input: SubmitOverlayIngestInput,
  options?: IngestApiOptions,
): Promise<IngestTaskSubmitResponse> {
  return ingestApi().submitOverlayIngest(input, options)
}

export function getOverlayIngestStatus(taskId: string, options?: IngestApiOptions): Promise<IngestTaskStatus> {
  return ingestApi().getOverlayIngestStatus(taskId, options)
}

export function cancelOverlayIngest(taskId: string, options?: IngestApiOptions): Promise<IngestTaskStatus> {
  return ingestApi().cancelOverlayIngest(taskId, options)
}
