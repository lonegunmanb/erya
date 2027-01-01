import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../../api/client'
import type { IngestApi, IngestTaskStatus, SubmitOverlayIngestInput } from '../../api/ingest'
import {
  HttpOverlayApi,
  type ApplyOverlayInput,
  type OverlayApi,
  type OverlayComment,
  type OverlayGraphDiffQuery,
  type OverlayMeta,
} from '../../api/overlay'
import { HttpWikiApi, type BlobMeta, type BlobUploadOptions } from '../../api/wiki'
import { overlayState, resetOverlayState } from '../../stores/overlay'
import OverlayReviewDetailPane from '../inbox/OverlayReviewDetailPane.vue'
import OverlayIngestModal from './OverlayIngestModal.vue'
import SpaceOverlaysPane from './SpaceOverlaysPane.vue'

const mounted: VueWrapper[] = []

beforeEach(() => {
  resetOverlayState()
  document.body.innerHTML = ''
})

afterEach(() => {
  for (const wrapper of mounted.splice(0)) wrapper.unmount()
  vi.useRealTimers()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  resetOverlayState()
  document.body.innerHTML = ''
})

function track<T extends VueWrapper>(wrapper: T): T {
  mounted.push(wrapper)
  return wrapper
}

function jsonResponse(value: unknown, status = 200): Response {
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => JSON.stringify(value),
  } as Response
}

function makeRouter() {
  const Sink = { template: '<div />' }
  return createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/graph', component: Sink },
      { path: '/space', component: Sink },
    ],
  })
}

function makeWikiApi() {
  const uploadBlob = vi.fn(async (file: File | Blob, options: BlobUploadOptions): Promise<BlobMeta> => ({
    blob_id: 'blob-md-1',
    space_path: options.spacePath,
    visibility: 'INTERNAL',
    filename: file instanceof File ? file.name : 'upload.bin',
    content_type: 'text/markdown',
    media_category: 'DOCUMENT',
    size_bytes: 12,
    created_at: '2026-01-01T00:00:00Z',
  }))
  return { uploadBlob }
}

function makeIngestApi(overrides: Partial<IngestApi> = {}): IngestApi {
  return {
    submitOverlayIngest: vi.fn(async () => ({
      task_id: 'task-1',
      space_path: '/org/research',
      status: 'QUEUED',
    })),
    getOverlayIngestStatus: vi.fn(async () => ({
      task_id: 'task-1',
      space_path: '/org/research',
      status: 'SUCCEEDED',
      overlay_id: 'ov-ingested',
    })),
    cancelOverlayIngest: vi.fn(async (taskId: string) => ({
      task_id: taskId,
      space_path: '/org/research',
      status: 'CANCELED',
    })),
    ...overrides,
  }
}

function makeModalOverlayApi(listOverlays?: OverlayApi['listOverlays']): OverlayApi {
  return {
    listOverlays: vi.fn(listOverlays ?? (async () => [{
      overlay_id: 'ov-ingested',
      title: '编译描图',
      space_path: '/org/research',
      status: 'DRAFT',
      current_rev: 1,
    }])),
  } as unknown as OverlayApi
}

function selectFile(wrapper: VueWrapper, file: File): Promise<void> {
  const input = wrapper.get('[data-testid="overlay-ingest-file-input"]').element as HTMLInputElement
  Object.defineProperty(input, 'files', { value: [file], configurable: true })
  return wrapper.get('[data-testid="overlay-ingest-file-input"]').trigger('change')
}

function reviewMeta(overrides: Partial<OverlayMeta> = {}): OverlayMeta {
  return {
    overlay_id: 'ov-review',
    title: '待审描图',
    space_path: '/markets/us-sec',
    status: 'PENDING_REVIEW',
    current_rev: 3,
    description_markdown: '待审说明',
    ...overrides,
  } as OverlayMeta
}

function makeReviewApi(options: {
  meta?: OverlayMeta
  getOverlay?: (id: string) => Promise<OverlayMeta>
  comments?: OverlayComment[]
  commentsImpl?: (id: string) => Promise<{ comments: OverlayComment[] }>
  graphDiff?: unknown
  graphDiffImpl?: (id: string, query?: OverlayGraphDiffQuery) => Promise<unknown>
  applyOverlay?: (id: string, input: ApplyOverlayInput) => Promise<unknown>
  discardOverlay?: (id: string) => Promise<OverlayMeta>
} = {}): OverlayApi {
  const meta = options.meta ?? reviewMeta()
  return {
    getOverlay: vi.fn(options.getOverlay ?? (async () => ({ ...meta }))),
    listOverlayComments: vi.fn(async (id: string) => {
      if (options.commentsImpl) return options.commentsImpl(id)
      return { comments: options.comments ?? [] }
    }),
    getOverlayGraphDiff: vi.fn(async (id: string, query?: OverlayGraphDiffQuery) => {
      if (options.graphDiffImpl) return options.graphDiffImpl(id, query)
      return options.graphDiff ?? { nodes: [], edges: [] }
    }),
    applyOverlay: vi.fn(options.applyOverlay ?? (async () => ({ ok: true }))),
    discardOverlay: vi.fn(options.discardOverlay ?? (async () => ({ ...meta, status: 'DISCARDED' }))),
  } as unknown as OverlayApi
}

describe('OverlayIngestModal', () => {
  it('ingest_modal_uploads_md_submits_url_polls_and_emits_open_graph', async () => {
    vi.useFakeTimers()
    const router = makeRouter()
    await router.push('/space')
    await router.isReady()
    const wikiApi = makeWikiApi()
    const overlayApi = makeModalOverlayApi()
    const getStatus = vi.fn<IngestApi['getOverlayIngestStatus']>()
      .mockResolvedValueOnce({ task_id: 'task-1', space_path: '/org/research', status: 'RUNNING' })
      .mockResolvedValueOnce({
        task_id: 'task-1',
        space_path: '/org/research',
        status: 'SUCCEEDED',
        overlay_id: 'ov-ingested',
      })
    const ingestApi = makeIngestApi({ getOverlayIngestStatus: getStatus })
    const wrapper = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi,
        wikiApi,
        ingestApi,
        pollIntervalMs: 1000,
      },
      global: { plugins: [router] },
    }))

    const file = new File(['# 研究笔记'], 'notes.md', { type: 'text/markdown' })
    await selectFile(wrapper, file)
    await flushPromises()
    expect(wikiApi.uploadBlob).toHaveBeenCalledWith(file, { spacePath: '/org/research' })
    expect(wrapper.get('[data-testid="overlay-ingest-file-status"]').attributes('data-status')).toBe('uploaded')
    expect(wrapper.get('[data-testid="overlay-ingest-file-status"]').text()).toBe('已上传')
    expect(wrapper.get('[data-testid="overlay-ingest-file-blob-id"]').text()).toContain('blob-md-1')

    await wrapper.get('[data-testid="overlay-ingest-urls"]').setValue('https://example.com/news')
    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()

    const submitted = (ingestApi.submitOverlayIngest as ReturnType<typeof vi.fn>).mock.calls[0][0] as SubmitOverlayIngestInput
    expect(submitted).toEqual({
      space_path: '/org/research',
      mode: 'SINGLE_DOC',
      sources: [
        { blob_id: 'blob-md-1', filename: 'notes.md' },
        { external_url: 'https://example.com/news' },
      ],
    })
    expect(getStatus).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').attributes('data-status')).toBe('RUNNING')
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').text()).toBe('编译中')

    await vi.advanceTimersByTimeAsync(1000)
    await flushPromises()
    expect(getStatus).toHaveBeenCalledTimes(2)
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').attributes('data-status')).toBe('SUCCEEDED')
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').text()).toBe('已完成')
    expect(overlayApi.listOverlays).toHaveBeenCalledWith({ space_path: '/org/research' })
    expect(overlayState.spaceOverlays.map((row) => row.overlay_id)).toContain('ov-ingested')
    expect(wrapper.emitted('completed')?.[0]).toEqual([
      { spacePath: '/org/research', overlayId: 'ov-ingested', taskId: 'task-1' },
    ])

    await wrapper.get('[data-testid="overlay-ingest-open-graph"]').trigger('click')
    await flushPromises()
    expect(wrapper.emitted('open-graph')?.[0]).toEqual([
      { spacePath: '/org/research', overlayId: 'ov-ingested' },
    ])
    expect(router.currentRoute.value.path).toBe('/graph')
    expect(router.currentRoute.value.query).toMatchObject({
      space: '/org/research',
      overlay: 'ov-ingested',
    })
  })

  it('ingest_modal_surfaces_ssrf_400_nib_503_and_source_count_bounds', async () => {
    const submit = vi.fn<IngestApi['submitOverlayIngest']>()
    const ingestApi = makeIngestApi({ submitOverlayIngest: submit })
    const wrapper = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi: makeModalOverlayApi(),
        wikiApi: makeWikiApi(),
        ingestApi,
      },
    }))

    await wrapper.get('[data-testid="overlay-ingest-urls"]').setValue('http://127.0.0.1/secret')
    submit.mockRejectedValueOnce(new ApiError(400, 'FORBIDDEN_EXTERNAL_URL', 'external URL is not allowed'))
    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="overlay-ingest-error"]').text()).toContain('私网')
    expect((wrapper.get('[data-testid="overlay-ingest-urls"]').element as HTMLTextAreaElement).value)
      .toBe('http://127.0.0.1/secret')

    submit.mockRejectedValueOnce(new ApiError(503, 'NIB_UNAVAILABLE', 'nib ingest dispatcher is unavailable'))
    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="overlay-ingest-error"]').text()).toContain('暂不可用')

    const manyUrls = Array.from({ length: 21 }, (_, index) => `https://example.com/${index}`).join('\n')
    await wrapper.get('[data-testid="overlay-ingest-urls"]').setValue(manyUrls)
    expect(wrapper.get('[data-testid="overlay-ingest-source-count"]').text()).toContain('21 / 20')
    expect(wrapper.get('[data-testid="overlay-ingest-error"]').text()).toContain('最多投递 20 份来源')
    const callsBefore = submit.mock.calls.length
    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    expect(submit.mock.calls.length).toBe(callsBefore)
  })

  it('ingest_modal_cancel_task_stops_polling_and_close_or_unmount_aborts_without_cancel_api', async () => {
    vi.useFakeTimers()
    const getStatus = vi.fn<IngestApi['getOverlayIngestStatus']>(async () => ({
      task_id: 'task-1',
      space_path: '/org/research',
      status: 'RUNNING',
    }))
    const cancel = vi.fn(async (taskId: string) => ({
      task_id: taskId,
      space_path: '/org/research',
      status: 'CANCELED',
    }))
    const ingestApi = makeIngestApi({ getOverlayIngestStatus: getStatus, cancelOverlayIngest: cancel })
    const wrapper = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi: makeModalOverlayApi(),
        wikiApi: makeWikiApi(),
        ingestApi,
        pollIntervalMs: 1000,
      },
    }))

    await wrapper.get('[data-testid="overlay-ingest-urls"]').setValue('https://example.com/a')
    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    expect(getStatus).toHaveBeenCalledTimes(1)

    await wrapper.get('[data-testid="overlay-ingest-cancel"]').trigger('click')
    await flushPromises()
    expect(cancel).toHaveBeenCalledWith('task-1')
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').attributes('data-status')).toBe('CANCELED')
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').text()).toBe('已取消')
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(getStatus).toHaveBeenCalledTimes(1)

    const signals: Array<AbortSignal | undefined> = []
    const hangingGetStatus = vi.fn<IngestApi['getOverlayIngestStatus']>((_taskId, options) => {
      signals.push(options?.signal)
      return new Promise<IngestTaskStatus>(() => {})
    })
    const hangingCancel = vi.fn(async (taskId: string) => ({
      task_id: taskId,
      space_path: '/org/research',
      status: 'CANCELED',
    }))
    const hangingApi = makeIngestApi({
      getOverlayIngestStatus: hangingGetStatus,
      cancelOverlayIngest: hangingCancel,
    })
    const closable = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi: makeModalOverlayApi(),
        wikiApi: makeWikiApi(),
        ingestApi: hangingApi,
        pollIntervalMs: 1000,
      },
    }))
    await closable.get('[data-testid="overlay-ingest-urls"]').setValue('https://example.com/b')
    await closable.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    expect(signals.at(-1)?.aborted).toBe(false)
    await closable.get('[data-testid="overlay-ingest-close"]').trigger('click')
    expect(signals.at(-1)?.aborted).toBe(true)
    expect(hangingCancel).not.toHaveBeenCalled()

    const unmountable = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi: makeModalOverlayApi(),
        wikiApi: makeWikiApi(),
        ingestApi: hangingApi,
        pollIntervalMs: 1000,
      },
    }))
    signals.length = 0
    await unmountable.get('[data-testid="overlay-ingest-urls"]').setValue('https://example.com/c')
    await unmountable.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    expect(signals.at(-1)?.aborted).toBe(false)
    unmountable.unmount()
    expect(signals.at(-1)?.aborted).toBe(true)
    expect(hangingCancel).not.toHaveBeenCalled()
  })

  it('ingest_modal_upload_uses_real_http_wiki_api_receiver_and_multipart_fields', async () => {
    let resolveFetch: (response: Response) => void = () => {}
    const fetchPromise = new Promise<Response>((resolve) => {
      resolveFetch = resolve
    })
    const fetchMock = vi.fn((_input: RequestInfo | URL, _init?: RequestInit) => fetchPromise)
    vi.stubGlobal('fetch', fetchMock)
    const wrapper = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi: makeModalOverlayApi(),
        wikiApi: new HttpWikiApi(),
        ingestApi: makeIngestApi(),
      },
    }))

    const file = new File(['# 研究笔记'], 'notes.md', { type: 'text/markdown' })
    await selectFile(wrapper, file)
    await flushPromises()
    expect(wrapper.get('[data-testid="overlay-ingest-file-status"]').attributes('data-status')).toBe('uploading')
    expect(wrapper.get('[data-testid="overlay-ingest-file-status"]').text()).toBe('上传中')
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const [url, init] = fetchMock.mock.calls[0]
    expect(String(url)).toBe('/api/v1/blobs')
    expect(init?.method).toBe('POST')
    const body = init?.body as FormData
    expect(body.get('space_path')).toBe('/org/research')
    const uploadedFile = body.get('file') as File
    expect(uploadedFile.name).toBe('notes.md')

    resolveFetch(jsonResponse({
      blob_id: 'blob-md-1',
      space_path: '/org/research',
      visibility: 'INTERNAL',
      filename: 'notes.md',
      content_type: 'text/markdown',
      media_category: 'DOCUMENT',
      size_bytes: 7,
      created_at: '2026-01-01T00:00:00Z',
    }))
    await flushPromises()
    expect(wrapper.get('[data-testid="overlay-ingest-file-status"]').attributes('data-status')).toBe('uploaded')
    expect(wrapper.get('[data-testid="overlay-ingest-file-status"]').text()).toBe('已上传')
    expect(wrapper.get('[data-testid="overlay-ingest-file-blob-id"]').text()).toContain('blob-md-1')
  })

  it('ingest_modal_cancel_preserves_running_then_succeeds_and_routes_result', async () => {
    vi.useFakeTimers()
    const listOverlays = vi.fn(async () => [{
      overlay_id: 'ov-1',
      title: '编译描图',
      space_path: '/org/research',
      status: 'DRAFT',
      current_rev: 1,
    }])
    const getStatus = vi.fn<IngestApi['getOverlayIngestStatus']>()
      .mockResolvedValueOnce({ task_id: 'task-1', space_path: '/org/research', status: 'RUNNING' })
      .mockResolvedValueOnce({
        task_id: 'task-1',
        space_path: '/org/research',
        status: 'SUCCEEDED',
        overlay_id: 'ov-1',
      })
    const cancel = vi.fn(async (taskId: string) => ({
      task_id: taskId,
      space_path: '/org/research',
      status: 'RUNNING',
    }))
    const ingestApi = makeIngestApi({ getOverlayIngestStatus: getStatus, cancelOverlayIngest: cancel })
    const wrapper = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi: makeModalOverlayApi(listOverlays),
        wikiApi: makeWikiApi(),
        ingestApi,
        pollIntervalMs: 1000,
      },
    }))

    await wrapper.get('[data-testid="overlay-ingest-urls"]').setValue('https://example.com/a')
    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').attributes('data-status')).toBe('RUNNING')

    await wrapper.get('[data-testid="overlay-ingest-cancel"]').trigger('click')
    await flushPromises()
    expect(cancel).toHaveBeenCalledWith('task-1')
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').attributes('data-status')).toBe('SUCCEEDED')
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').text()).toBe('已完成')
    expect(wrapper.find('[data-testid="overlay-ingest-open-graph"]').exists()).toBe(true)
    expect(listOverlays).toHaveBeenCalledWith({ space_path: '/org/research' })
    expect(overlayState.spaceOverlays.map((row) => row.overlay_id)).toContain('ov-1')
    expect(wrapper.emitted('completed')?.[0]).toEqual([
      { spacePath: '/org/research', overlayId: 'ov-1', taskId: 'task-1' },
    ])
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(getStatus).toHaveBeenCalledTimes(2)
  })

  it('ingest_modal_cancel_immediate_succeeded_refreshes_result', async () => {
    vi.useFakeTimers()
    const listOverlays = vi.fn(async () => [{
      overlay_id: 'ov-2',
      title: '编译描图',
      space_path: '/org/research',
      status: 'DRAFT',
      current_rev: 1,
    }])
    const getStatus = vi.fn<IngestApi['getOverlayIngestStatus']>()
      .mockResolvedValueOnce({ task_id: 'task-1', space_path: '/org/research', status: 'RUNNING' })
    const cancel = vi.fn(async (taskId: string) => ({
      task_id: taskId,
      space_path: '/org/research',
      status: 'SUCCEEDED',
      overlay_id: 'ov-2',
    }))
    const ingestApi = makeIngestApi({ getOverlayIngestStatus: getStatus, cancelOverlayIngest: cancel })
    const wrapper = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi: makeModalOverlayApi(listOverlays),
        wikiApi: makeWikiApi(),
        ingestApi,
        pollIntervalMs: 1000,
      },
    }))

    await wrapper.get('[data-testid="overlay-ingest-urls"]').setValue('https://example.com/b')
    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="overlay-ingest-cancel"]').trigger('click')
    await flushPromises()
    expect(cancel).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').attributes('data-status')).toBe('SUCCEEDED')
    expect(listOverlays).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-testid="overlay-ingest-open-graph"]').exists()).toBe(true)
    expect(getStatus).toHaveBeenCalledTimes(1)
  })

  it('ingest_modal_cancel_failure_resumes_poll_and_recovers', async () => {
    vi.useFakeTimers()
    const getStatus = vi.fn<IngestApi['getOverlayIngestStatus']>()
      .mockResolvedValueOnce({ task_id: 'task-1', space_path: '/org/research', status: 'RUNNING' })
      .mockResolvedValueOnce({
        task_id: 'task-1',
        space_path: '/org/research',
        status: 'SUCCEEDED',
        overlay_id: 'ov-3',
      })
    const cancel = vi.fn(async () => {
      throw new Error('temporary network failure')
    })
    const ingestApi = makeIngestApi({ getOverlayIngestStatus: getStatus, cancelOverlayIngest: cancel })
    const wrapper = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi: makeModalOverlayApi(),
        wikiApi: makeWikiApi(),
        ingestApi,
        pollIntervalMs: 1000,
      },
    }))

    await wrapper.get('[data-testid="overlay-ingest-urls"]').setValue('https://example.com/c')
    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="overlay-ingest-cancel"]').trigger('click')
    await flushPromises()
    expect(cancel).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').attributes('data-status')).toBe('SUCCEEDED')
    expect(wrapper.find('[data-testid="overlay-ingest-task-error"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="overlay-ingest-open-graph"]').exists()).toBe(true)
    expect(getStatus).toHaveBeenCalledTimes(2)
  })

  it('ingest_modal_failed_retry_clears_old_task_and_keeps_form_editable', async () => {
    vi.useFakeTimers()
    const submit = vi.fn<IngestApi['submitOverlayIngest']>()
      .mockResolvedValueOnce({ task_id: 'task-1', space_path: '/org/research', status: 'QUEUED' })
      .mockRejectedValueOnce(new ApiError(503, 'NIB_UNAVAILABLE', 'nib unavailable'))
      .mockResolvedValueOnce({ task_id: 'task-2', space_path: '/org/research', status: 'QUEUED' })
    const getStatus = vi.fn<IngestApi['getOverlayIngestStatus']>((taskId) => {
      if (taskId === 'task-1') {
        return Promise.resolve({
          task_id: 'task-1',
          space_path: '/org/research',
          status: 'FAILED',
          error_summary: 'compile failed',
        })
      }
      return Promise.resolve({
        task_id: 'task-2',
        space_path: '/org/research',
        status: 'RUNNING',
      })
    })
    const cancel = vi.fn(async (taskId: string) => ({
      task_id: taskId,
      space_path: '/org/research',
      status: 'CANCELED',
    }))
    const ingestApi = makeIngestApi({
      submitOverlayIngest: submit,
      getOverlayIngestStatus: getStatus,
      cancelOverlayIngest: cancel,
    })
    const wrapper = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi: makeModalOverlayApi(),
        wikiApi: makeWikiApi(),
        ingestApi,
        pollIntervalMs: 1000,
      },
    }))

    await wrapper.get('[data-testid="overlay-ingest-urls"]').setValue('https://example.com/retry')
    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    expect(getStatus).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').attributes('data-status')).toBe('FAILED')
    expect(wrapper.find('[data-testid="overlay-ingest-cancel"]').exists()).toBe(false)

    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    expect(submit).toHaveBeenCalledTimes(2)
    expect(wrapper.find('[data-testid="overlay-ingest-task"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="overlay-ingest-cancel"]').exists()).toBe(false)
    expect((wrapper.get('[data-testid="overlay-ingest-urls"]').element as HTMLTextAreaElement).disabled).toBe(false)
    expect(wrapper.get('[data-testid="overlay-ingest-error"]').text()).toContain('暂不可用')
    expect(getStatus).toHaveBeenCalledTimes(1)
    expect(cancel).not.toHaveBeenCalled()

    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    expect(submit).toHaveBeenCalledTimes(3)
    expect(wrapper.get('[data-testid="overlay-ingest-task-id"]').text()).toBe('task-2')
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').attributes('data-status')).toBe('RUNNING')
    expect(getStatus).toHaveBeenCalledTimes(2)
    expect(getStatus).toHaveBeenLastCalledWith('task-2', expect.anything())
    expect(cancel).not.toHaveBeenCalled()
  })

  it('ingest_modal_recovers_missing_overlay_id_and_aborts_lookup_on_close', async () => {
    vi.useFakeTimers()
    const listOverlays = vi.fn(async () => [{
      overlay_id: 'ov-1',
      title: '编译描图',
      space_path: '/org/research',
      status: 'DRAFT',
      current_rev: 1,
    }])
    const submit = vi.fn(async () => ({
      task_id: 'task-1',
      space_path: '/org/research',
      status: 'QUEUED',
    }))
    const getStatus = vi.fn<IngestApi['getOverlayIngestStatus']>()
      .mockResolvedValueOnce({ task_id: 'task-1', space_path: '/org/research', status: 'SUCCEEDED' })
      .mockResolvedValueOnce({
        task_id: 'task-1',
        space_path: '/org/research',
        status: 'SUCCEEDED',
        overlay_id: 'ov-1',
      })
    const ingestApi = makeIngestApi({ submitOverlayIngest: submit, getOverlayIngestStatus: getStatus })
    const wrapper = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi: makeModalOverlayApi(listOverlays),
        wikiApi: makeWikiApi(),
        ingestApi,
        pollIntervalMs: 1000,
      },
    }))

    await wrapper.get('[data-testid="overlay-ingest-urls"]').setValue('https://example.com/recover')
    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    expect(getStatus).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').attributes('data-status')).toBe('SUCCEEDED')
    expect(wrapper.find('[data-testid="overlay-ingest-open-graph"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="overlay-ingest-result-lookup"]').exists()).toBe(true)
    expect(submit).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(1000)
    await flushPromises()
    expect(getStatus).toHaveBeenCalledTimes(2)
    expect(wrapper.find('[data-testid="overlay-ingest-open-graph"]').exists()).toBe(true)
    expect(submit).toHaveBeenCalledTimes(1)
    expect(listOverlays).toHaveBeenCalledTimes(1)
    await wrapper.get('[data-testid="overlay-ingest-open-graph"]').trigger('click')
    expect(wrapper.emitted('open-graph')?.[0]).toEqual([
      { spacePath: '/org/research', overlayId: 'ov-1' },
    ])

    const signals: Array<AbortSignal | undefined> = []
    const hangingStatus = vi.fn<IngestApi['getOverlayIngestStatus']>()
      .mockResolvedValueOnce({ task_id: 'task-1', space_path: '/org/research', status: 'SUCCEEDED' })
      .mockImplementationOnce((_taskId, options) => {
        signals.push(options?.signal)
        return new Promise<IngestTaskStatus>(() => {})
      })
    const closable = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi: makeModalOverlayApi(),
        wikiApi: makeWikiApi(),
        ingestApi: makeIngestApi({ getOverlayIngestStatus: hangingStatus }),
        pollIntervalMs: 1000,
      },
    }))
    await closable.get('[data-testid="overlay-ingest-urls"]').setValue('https://example.com/lookup')
    await closable.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(1000)
    await flushPromises()
    expect(signals).toHaveLength(1)
    expect(signals[0]?.aborted).toBe(false)
    await closable.get('[data-testid="overlay-ingest-close"]').trigger('click')
    expect(signals[0]?.aborted).toBe(true)
  })

  it('ingest_modal_ignores_drop_while_task_is_active', async () => {
    vi.useFakeTimers()
    const wikiApi = makeWikiApi()
    const getStatus = vi.fn<IngestApi['getOverlayIngestStatus']>(async () => ({
      task_id: 'task-1',
      space_path: '/org/research',
      status: 'RUNNING',
    }))
    const ingestApi = makeIngestApi({ getOverlayIngestStatus: getStatus })
    const wrapper = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi: makeModalOverlayApi(),
        wikiApi,
        ingestApi,
        pollIntervalMs: 1000,
      },
    }))

    await wrapper.get('[data-testid="overlay-ingest-urls"]').setValue('https://example.com/a')
    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    const dropEvent = new Event('drop', { bubbles: true, cancelable: true }) as DragEvent
    Object.defineProperty(dropEvent, 'dataTransfer', {
      value: { files: [new File(['# dropped'], 'dropped.md', { type: 'text/markdown' })] },
    })
    wrapper.get('[data-testid="overlay-ingest-dropzone"]').element.dispatchEvent(dropEvent)
    await flushPromises()
    expect(wikiApi.uploadBlob).not.toHaveBeenCalled()
  })

  it('ingest_modal_clears_transient_poll_error_after_recovery', async () => {
    vi.useFakeTimers()
    const getStatus = vi.fn<IngestApi['getOverlayIngestStatus']>()
      .mockRejectedValueOnce(new Error('network down'))
      .mockResolvedValueOnce({ task_id: 'task-1', space_path: '/org/research', status: 'RUNNING' })
      .mockResolvedValueOnce({
        task_id: 'task-1',
        space_path: '/org/research',
        status: 'SUCCEEDED',
        overlay_id: 'ov-1',
      })
    const ingestApi = makeIngestApi({ getOverlayIngestStatus: getStatus })
    const wrapper = track(mount(OverlayIngestModal, {
      props: {
        open: true,
        spacePath: '/org/research',
        overlayApi: makeModalOverlayApi(),
        wikiApi: makeWikiApi(),
        ingestApi,
        pollIntervalMs: 1000,
      },
    }))

    await wrapper.get('[data-testid="overlay-ingest-urls"]').setValue('https://example.com/recover-error')
    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="overlay-ingest-task-error"]').text()).toContain('network down')

    await vi.advanceTimersByTimeAsync(1000)
    await flushPromises()
    expect(wrapper.find('[data-testid="overlay-ingest-task-error"]').exists()).toBe(false)

    await vi.advanceTimersByTimeAsync(1000)
    await flushPromises()
    expect(wrapper.get('[data-testid="overlay-ingest-task-status"]').attributes('data-status')).toBe('SUCCEEDED')
    expect(wrapper.find('[data-testid="overlay-ingest-open-graph"]').exists()).toBe(true)
  })
})

describe('SpaceOverlaysPane ingest entry', () => {
  it('mounts the ingest modal and refreshes the directory overlays after completion', async () => {
    const listOverlays = vi.fn(async () => [])
    const wrapper = track(mount(SpaceOverlaysPane, {
      props: { spacePath: '/org/research' },
      global: {
        provide: {
          overlayApi: { listOverlays } as unknown as OverlayApi,
          wikiApi: makeWikiApi(),
          ingestApi: makeIngestApi(),
        },
      },
    }))
    await flushPromises()
    expect(listOverlays).toHaveBeenCalledTimes(1)

    await wrapper.get('[data-testid="ingest-overlay-button"]').trigger('click')
    const modal = wrapper.findComponent(OverlayIngestModal)
    expect(modal.exists()).toBe(true)
    modal.vm.$emit('completed', {
      spacePath: '/org/research',
      overlayId: 'ov-ingested',
      taskId: 'task-1',
    })
    await flushPromises()
    expect(listOverlays).toHaveBeenCalledTimes(2)
  })

  it('shares one navigation and one overlay list refresh after ingest completion', async () => {
    const router = makeRouter()
    await router.push('/space')
    await router.isReady()
    const listOverlays = vi.fn(async () => [{
      overlay_id: 'ov-ingested',
      title: '编译描图',
      space_path: '/org/research',
      status: 'DRAFT',
      current_rev: 1,
    }])
    const wrapper = track(mount(SpaceOverlaysPane, {
      props: { spacePath: '/org/research' },
      global: {
        plugins: [router],
        provide: {
          overlayApi: { listOverlays } as unknown as OverlayApi,
          wikiApi: makeWikiApi(),
          ingestApi: makeIngestApi(),
        },
      },
    }))
    await flushPromises()
    expect(listOverlays).toHaveBeenCalledTimes(1)

    await wrapper.get('[data-testid="ingest-overlay-button"]').trigger('click')
    await wrapper.get('[data-testid="overlay-ingest-urls"]').setValue('https://example.com/news')
    await wrapper.get('[data-testid="overlay-ingest-submit"]').trigger('click')
    await flushPromises()
    expect(listOverlays).toHaveBeenCalledTimes(2)
    expect(wrapper.find('[data-testid="overlay-card-ov-ingested"]').exists()).toBe(true)

    const pushSpy = vi.spyOn(router, 'push')
    await wrapper.get('[data-testid="overlay-ingest-open-graph"]').trigger('click')
    await flushPromises()
    expect(pushSpy).toHaveBeenCalledTimes(1)
    expect(router.currentRoute.value.path).toBe('/graph')
  })
})

describe('OverlayReviewDetailPane CE-33 confirmation', () => {
  it('review_detail_pane_requires_second_confirm_when_unresolved_or_candidate_present', async () => {
    const apply = vi.fn(async () => ({ ok: true }))
    const api = makeReviewApi({
      comments: [
        { comment_id: 'c1', body: '请核对实体归属', resolved: false },
        { comment_id: 'c2', body: '请复核候选关系', resolved: false },
      ],
      graphDiff: {
        nodes: [],
        edges: [
          {
            from_entity: 'company:a',
            to_entity: 'company:b',
            predicate: '$possibly_same',
            status: 'ADDED',
            is_candidate: true,
          },
          {
            from_entity: 'company:a',
            to_entity: 'company:c',
            predicate: '$possibly_same',
            status: 'REMOVED',
            is_candidate: true,
          },
        ],
      },
      applyOverlay: apply,
    })
    const wrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-review',
        spacePath: '/markets/us-sec',
        api,
        canApprove: true,
        item: { unresolved_comment_count: 2 } as never,
      },
      attachTo: document.body,
    }))
    await flushPromises()

    const banner = wrapper.get('[data-testid="overlay-review-risk-banner"]')
    expect(banner.text()).toContain('2 条未解决疑问')
    expect(banner.text()).toContain('1 条待消歧候选虚线')

    await wrapper.get('[data-testid="overlay-approval-comment"]').setValue('已核查带疑合入')
    await wrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()

    expect(apply).not.toHaveBeenCalled()
    const confirmModal = wrapper.get('[data-testid="overlay-apply-confirm-modal"]')
    expect(confirmModal.text()).toContain('2 条未解决疑问')
    expect(confirmModal.text()).toContain('1 条待消歧候选虚线')
    expect(confirmModal.text()).toContain('$possibly_same')

    await wrapper.get('[data-testid="overlay-apply-confirm-cancel"]').trigger('click')
    expect(wrapper.find('[data-testid="overlay-apply-confirm-modal"]').exists()).toBe(false)
    expect(apply).not.toHaveBeenCalled()

    await wrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="overlay-apply-confirm-accept"]').trigger('click')
    await flushPromises()
    expect(apply).toHaveBeenCalledWith('ov-review', {
      expected_overlay_rev: 3,
      apply_summary: '已核查带疑合入',
    })
  })

  it('review_detail_pane_handles_409_stale_revision_and_diff_fetch_failure', async () => {
    let getOverlayCalls = 0
    const staleApply = vi.fn(async () => {
      throw new ApiError(409, 'STALE_OVERLAY_REVISION', '描图纸版本已更新')
    })
    const staleApi = makeReviewApi({
      getOverlay: async () => {
        getOverlayCalls += 1
        return reviewMeta({ current_rev: getOverlayCalls === 1 ? 3 : 4 })
      },
      comments: [{ comment_id: 'c1', body: '未决疑问', resolved: false }],
      graphDiff: {
        nodes: [],
        edges: [{
          from_entity: 'company:a',
          to_entity: 'company:b',
          predicate: '$possibly_same',
          status: 'ADDED',
          is_candidate: true,
        }],
      },
      applyOverlay: staleApply,
    })
    const staleWrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-review',
        spacePath: '/markets/us-sec',
        api: staleApi,
        canApprove: true,
      },
      attachTo: document.body,
    }))
    await flushPromises()
    await staleWrapper.get('[data-testid="overlay-approval-comment"]').setValue('带疑批准')
    await staleWrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    await staleWrapper.get('[data-testid="overlay-apply-confirm-accept"]').trigger('click')
    await flushPromises()

    expect(staleApply).toHaveBeenCalledTimes(1)
    expect(staleWrapper.find('[data-testid="overlay-apply-confirm-modal"]').exists()).toBe(false)
    expect(staleApi.getOverlay).toHaveBeenCalledTimes(2)
    expect(staleApi.listOverlayComments).toHaveBeenCalledTimes(2)
    expect(staleApi.getOverlayGraphDiff).toHaveBeenCalledTimes(4)
    expect(staleWrapper.get('[data-testid="overlay-version-banner"]').text()).toBe('⚠ 审阅期间已更新 v3 → v4')
    expect(staleWrapper.get('[data-testid="overlay-apply-button"]').text()).toContain('(校验 v4)')
    expect(staleWrapper.get('[data-testid="overlay-action-error"]').text()).toContain('重新确认')

    const degradedApply = vi.fn(async () => ({ ok: true }))
    const degradedApi = makeReviewApi({
      graphDiffImpl: async () => {
        throw new ApiError(503, 'OVERLAY_STORE_UNAVAILABLE', 'graph diff unavailable')
      },
      applyOverlay: degradedApply,
    })
    const degradedWrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-review',
        spacePath: '/markets/us-sec',
        api: degradedApi,
        canApprove: true,
      },
      attachTo: document.body,
    }))
    await flushPromises()
    expect(degradedWrapper.get('[data-testid="overlay-review-risk-banner"]').text()).toContain('候选虚线计数不可用')
    expect(degradedWrapper.get('[data-testid="overlay-graph-diff-degraded"]').text()).toContain('图谱差异')
    await degradedWrapper.get('[data-testid="overlay-approval-comment"]').setValue('降级确认')
    await degradedWrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    expect(degradedApply).not.toHaveBeenCalled()
    expect(degradedWrapper.find('[data-testid="overlay-apply-confirm-modal"]').exists()).toBe(true)
    await degradedWrapper.get('[data-testid="overlay-apply-confirm-accept"]').trigger('click')
    await flushPromises()
    expect(degradedApply).toHaveBeenCalledWith('ov-review', {
      expected_overlay_rev: 3,
      apply_summary: '降级确认',
    })
  })

  it('review_detail_pane_blocks_empty_summary_before_modal_and_skips_modal_when_clean', async () => {
    const apply = vi.fn(async () => ({ ok: true }))
    const api = makeReviewApi({ applyOverlay: apply })
    const wrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-review',
        spacePath: '/markets/us-sec',
        api,
        canApprove: true,
        item: { unresolved_comment_count: 0 } as never,
      },
      attachTo: document.body,
    }))
    await flushPromises()
    expect(wrapper.find('[data-testid="overlay-review-risk-banner"]').exists()).toBe(false)

    await wrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    expect(apply).not.toHaveBeenCalled()
    expect(wrapper.find('[data-testid="overlay-apply-confirm-modal"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="overlay-validation-error"]').text()).toContain('请先填写审批批注')

    await wrapper.get('[data-testid="overlay-approval-comment"]').setValue('干净通过')
    await wrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="overlay-apply-confirm-modal"]').exists()).toBe(false)
    expect(apply).toHaveBeenCalledWith('ov-review', {
      expected_overlay_rev: 3,
      apply_summary: '干净通过',
    })
  })

  it('review_detail_pane_requires_confirmation_for_truncated_diff', async () => {
    const apply = vi.fn(async () => ({ ok: true }))
    const nodes = Array.from({ length: 200 }, (_, index) => ({
      entity_id: `entity:${index}`,
      status: 'ADDED',
    }))
    const api = makeReviewApi({
      graphDiff: {
        nodes,
        edges: [],
        truncated: true,
        total_changed_entities: 205,
      },
      applyOverlay: apply,
    })
    const wrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-review',
        spacePath: '/markets/us-sec',
        api,
        canApprove: true,
        item: { unresolved_comment_count: 0, current_rev: 3 } as never,
      },
      attachTo: document.body,
    }))
    await flushPromises()

    const banner = wrapper.get('[data-testid="overlay-review-risk-banner"]')
    expect(banner.text()).toContain('图谱差异已截断')
    expect(wrapper.get('[data-testid="overlay-graph-diff-degraded"]').text()).toContain('共 205 个变更实体')
    await wrapper.get('[data-testid="overlay-approval-comment"]').setValue('截断确认')
    await wrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    expect(apply).not.toHaveBeenCalled()
    expect(wrapper.find('[data-testid="overlay-apply-confirm-modal"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="overlay-apply-confirm-summary"]').text()).toContain('候选虚线计数不完整')
    await wrapper.get('[data-testid="overlay-apply-confirm-accept"]').trigger('click')
    await flushPromises()
    expect(apply).toHaveBeenCalledWith('ov-review', {
      expected_overlay_rev: 3,
      apply_summary: '截断确认',
    })
  })

  it('review_detail_pane_binds_graph_diff_to_metadata_revision', async () => {
    const apply = vi.fn(async () => ({ ok: true }))
    const graphQueries: Array<OverlayGraphDiffQuery | undefined> = []
    const api = makeReviewApi({
      getOverlay: async () => reviewMeta({ current_rev: 4 }),
      graphDiffImpl: async (_id, query) => {
        graphQueries.push(query)
        if (query?.rev === 4) {
          return {
            nodes: [],
            edges: [{
              from_entity: 'company:a',
              to_entity: 'company:b',
              predicate: '$possibly_same',
              status: 'ADDED',
              is_candidate: true,
            }],
            truncated: false,
            total_changed_entities: 1,
          }
        }
        return { nodes: [], edges: [], truncated: false, total_changed_entities: 0 }
      },
      applyOverlay: apply,
    })
    const wrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-review',
        spacePath: '/markets/us-sec',
        api,
        canApprove: true,
        item: { unresolved_comment_count: 0, current_rev: 3 } as never,
      },
      attachTo: document.body,
    }))
    await flushPromises()

    expect(graphQueries.some((query) => query?.rev === 3)).toBe(true)
    expect(graphQueries.some((query) => query?.rev === 4)).toBe(true)
    expect(wrapper.get('[data-testid="overlay-version-banner"]').text()).toBe('⚠ 审阅期间已更新 v3 → v4')
    expect(wrapper.get('[data-testid="overlay-review-risk-banner"]').text()).toContain('1 条待消歧候选虚线')
    await wrapper.get('[data-testid="overlay-approval-comment"]').setValue('v4 带疑批准')
    await wrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    expect(apply).not.toHaveBeenCalled()
    expect(wrapper.find('[data-testid="overlay-apply-confirm-modal"]').exists()).toBe(true)
    await wrapper.get('[data-testid="overlay-apply-confirm-accept"]').trigger('click')
    await flushPromises()
    expect(apply).toHaveBeenCalledWith('ov-review', {
      expected_overlay_rev: 4,
      apply_summary: 'v4 带疑批准',
    })
  })

  it('review_detail_pane_invalidates_old_confirmation_when_revision_changes', async () => {
    let metaRev = 3
    const apply = vi.fn(async () => ({ ok: true }))
    const api = makeReviewApi({
      getOverlay: async () => reviewMeta({ current_rev: metaRev }),
      graphDiff: {
        nodes: [],
        edges: [{
          from_entity: 'company:a',
          to_entity: 'company:b',
          predicate: '$possibly_same',
          status: 'ADDED',
          is_candidate: true,
        }],
        truncated: false,
        total_changed_entities: 1,
      },
      applyOverlay: apply,
    })
    const wrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-review',
        spacePath: '/markets/us-sec',
        api,
        canApprove: true,
        item: { unresolved_comment_count: 0, current_rev: 3 } as never,
      },
      attachTo: document.body,
    }))
    await flushPromises()
    await wrapper.get('[data-testid="overlay-approval-comment"]').setValue('v3 确认')
    await wrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="overlay-apply-confirm-modal"]').exists()).toBe(true)
    expect(apply).not.toHaveBeenCalled()

    metaRev = 4
    await wrapper.setProps({ item: { unresolved_comment_count: 0, current_rev: 4 } as never })
    await flushPromises()
    expect(wrapper.find('[data-testid="overlay-apply-confirm-modal"]').exists()).toBe(false)
    expect(apply).not.toHaveBeenCalled()
    expect(wrapper.get('[data-testid="overlay-action-error"]').text()).toContain('原二次确认已失效')
    expect(wrapper.get('[data-testid="overlay-apply-button"]').text()).toContain('(校验 v4)')

    await wrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="overlay-apply-confirm-modal"]').exists()).toBe(true)
    await wrapper.get('[data-testid="overlay-apply-confirm-accept"]').trigger('click')
    await flushPromises()
    expect(apply).toHaveBeenCalledTimes(1)
    expect(apply).toHaveBeenCalledWith('ov-review', {
      expected_overlay_rev: 4,
      apply_summary: 'v3 确认',
    })
  })

  it('review_detail_pane_uses_refreshed_comment_list_over_stale_inbox_count', async () => {
    let getOverlayCalls = 0
    let commentCalls = 0
    const apply = vi.fn(async () => {
      throw new ApiError(409, 'STALE_OVERLAY_REVISION', '描图纸版本已更新')
    })
    const api = makeReviewApi({
      getOverlay: async () => {
        getOverlayCalls += 1
        return reviewMeta({ current_rev: getOverlayCalls === 1 ? 3 : 4 })
      },
      commentsImpl: async () => {
        commentCalls += 1
        return {
          comments: [{
            comment_id: 'c1',
            body: '未决疑问',
            resolved: commentCalls !== 1,
          }],
        }
      },
      graphDiff: { nodes: [], edges: [], truncated: false, total_changed_entities: 0 },
      applyOverlay: apply,
    })
    const wrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-review',
        spacePath: '/markets/us-sec',
        api,
        canApprove: true,
        item: { unresolved_comment_count: 1, current_rev: 3 } as never,
      },
      attachTo: document.body,
    }))
    await flushPromises()
    expect(wrapper.get('[data-testid="overlay-review-risk-banner"]').text()).toContain('1 条未解决疑问')

    await wrapper.get('[data-testid="overlay-approval-comment"]').setValue('尝试批准')
    await wrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="overlay-apply-confirm-accept"]').trigger('click')
    await flushPromises()

    expect(apply).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-testid="overlay-review-risk-banner"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="overlay-comment-summary"]').text()).toContain('0 条未解决')
  })

  it('review_detail_pane_blocks_direct_apply_when_comments_fail', async () => {
    const apply = vi.fn(async () => ({ ok: true }))
    const api = makeReviewApi({
      commentsImpl: async () => {
        throw new ApiError(503, 'OVERLAY_STORE_UNAVAILABLE', 'comments unavailable')
      },
      graphDiff: { nodes: [], edges: [], truncated: false, total_changed_entities: 0 },
      applyOverlay: apply,
    })
    const wrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-review',
        spacePath: '/markets/us-sec',
        api,
        canApprove: true,
        item: { unresolved_comment_count: 0, current_rev: 3 } as never,
      },
      attachTo: document.body,
    }))
    await flushPromises()
    expect(wrapper.get('[data-testid="overlay-review-risk-banner"]').text()).toContain('留言状态待确认')
    expect(wrapper.get('[data-testid="overlay-comments-uncertain"]').text()).toContain('留言加载失败')

    await wrapper.get('[data-testid="overlay-approval-comment"]').setValue('留言失败但确认')
    await wrapper.get('[data-testid="overlay-apply-button"]').trigger('click')
    await flushPromises()
    expect(apply).not.toHaveBeenCalled()
    expect(wrapper.find('[data-testid="overlay-apply-confirm-modal"]').exists()).toBe(true)
  })

  it('review_detail_pane_aborts_superseded_graph_diff_requests', async () => {
    const graphSignals: Array<AbortSignal | undefined> = []
    const fetchMock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/graph-diff')) {
        graphSignals.push(init?.signal ?? undefined)
        return new Promise<Response>(() => {})
      }
      if (url.includes('/comments')) {
        return Promise.resolve(jsonResponse({ comments: [] }))
      }
      return Promise.resolve(jsonResponse(reviewMeta({
        overlay_id: url.includes('/ov-b') ? 'ov-b' : 'ov-a',
        current_rev: 3,
      })))
    })
    vi.stubGlobal('fetch', fetchMock)
    const wrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-a',
        spacePath: '/markets/us-sec',
        api: new HttpOverlayApi(),
        canApprove: true,
        item: { unresolved_comment_count: 0, current_rev: 3 } as never,
      },
      attachTo: document.body,
    }))
    await flushPromises()
    expect(graphSignals).toHaveLength(1)
    expect(graphSignals[0]?.aborted).toBe(false)

    await wrapper.setProps({ overlayId: 'ov-b' })
    await flushPromises()
    expect(graphSignals).toHaveLength(2)
    expect(graphSignals[0]?.aborted).toBe(true)
    expect(graphSignals[1]?.aborted).toBe(false)

    wrapper.unmount()
    expect(graphSignals[1]?.aborted).toBe(true)
  })

  it('review_detail_pane_confirm_modal_traps_focus_and_blocks_background_discard', async () => {
    const apply = vi.fn(async () => ({ ok: true }))
    const discard = vi.fn(async () => reviewMeta({ status: 'DISCARDED' }))
    const api = makeReviewApi({
      graphDiff: {
        nodes: [],
        edges: [{
          from_entity: 'company:a',
          to_entity: 'company:b',
          predicate: '$possibly_same',
          status: 'ADDED',
          is_candidate: true,
        }],
        truncated: false,
        total_changed_entities: 1,
      },
      applyOverlay: apply,
      discardOverlay: discard,
    })
    const wrapper = track(mount(OverlayReviewDetailPane, {
      props: {
        overlayId: 'ov-review',
        spacePath: '/markets/us-sec',
        api,
        canApprove: true,
        item: { unresolved_comment_count: 0, current_rev: 3 } as never,
      },
      attachTo: document.body,
    }))
    await flushPromises()
    await wrapper.get('[data-testid="overlay-approval-comment"]').setValue('键盘确认')
    const applyButton = wrapper.get('[data-testid="overlay-apply-button"]')
    await applyButton.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    wrapper.get('[data-testid="overlay-apply-confirm-modal"]')
    const dialog = wrapper.get('.overlay-confirm-dialog').element
    expect(dialog.contains(document.activeElement)).toBe(true)
    const discardButton = wrapper.get('[data-testid="overlay-discard-button"]').element as HTMLButtonElement
    expect(discardButton.disabled).toBe(true)

    for (let index = 0; index < 4; index += 1) {
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Tab', bubbles: true }))
      expect(dialog.contains(document.activeElement)).toBe(true)
      expect(document.activeElement).not.toBe(discardButton)
    }
    for (let index = 0; index < 2; index += 1) {
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Tab', shiftKey: true, bubbles: true }))
      expect(dialog.contains(document.activeElement)).toBe(true)
    }

    await wrapper.get('[data-testid="overlay-apply-confirm-cancel"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="overlay-apply-confirm-modal"]').exists()).toBe(false)
    expect(document.activeElement).toBe(applyButton.element)
    expect(apply).not.toHaveBeenCalled()
    expect(discard).not.toHaveBeenCalled()
  })
})
