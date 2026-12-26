import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory } from 'vue-router'
import { createEryaRouter } from '../router'
import WikiWorkspaceView from '../views/WikiWorkspaceView.vue'
import type { WikiApi, WikiReadResp } from '../api/wiki'
import {
  EryaURIError,
  equalCanonicalRef,
  formatCanonicalURI,
  formatDisplayURI,
  isCanonicalObjectId,
  normalizeCanonicalRef,
  parseEryaURI,
  parseEryaURIForWorkspace,
  sanitizeDisplaySlug,
  type CanonicalRef,
} from './eryaUri'

interface ValidVector {
  name: string
  input: string
  expected: {
    workspace_id: string
    kind: CanonicalRef['kind']
    entity_id?: string
    space_path?: string
    draft_id?: string
    manifest_digest?: string
    observation_id?: string
    blob_sha256?: string
    display_slug?: string
    version?: string
    fragment?: string
    canonical_uri: string
  }
}

interface InvalidVector {
  name: string
  input: string
  error_code: string
}

interface CrossWorkspaceVector {
  name: string
  local_workspace_id: string
  input: string
  expected_workspace_id: string
  expected_entity_id: string
  error_code: string
}

interface ObjectIdVector {
  name: string
  id: string
  valid: boolean
}

interface UriVectorsFixture {
  schema_version: number
  local_workspace_id: string
  valid: ValidVector[]
  invalid: InvalidVector[]
  cross_workspace: CrossWorkspaceVector[]
  object_id_validation: ObjectIdVector[]
}

const vectorsPath = resolve(__dirname, '../../../testdata/uri_vectors.json')
const vectors = JSON.parse(readFileSync(vectorsPath, 'utf-8')) as UriVectorsFixture

describe('eryaUri shared testdata/uri_vectors.json alignment', () => {
  it('webui_parser_passes_shared_uri_vectors (valid cases)', () => {
    expect(vectors.valid.length).toBeGreaterThan(0)
    for (const tc of vectors.valid) {
      const parsed = parseEryaURIForWorkspace(tc.input, vectors.local_workspace_id)
      expect(parsed.workspace_id, tc.name).toBe(tc.expected.workspace_id)
      expect(parsed.kind, tc.name).toBe(tc.expected.kind)
      expect(parsed.entity_id ?? '', tc.name).toBe(tc.expected.entity_id ?? '')
      expect(parsed.space_path ?? '', tc.name).toBe(tc.expected.space_path ?? '')
      expect(parsed.draft_id ?? '', tc.name).toBe(tc.expected.draft_id ?? '')
      expect(parsed.manifest_digest ?? '', tc.name).toBe(tc.expected.manifest_digest ?? '')
      expect(parsed.observation_id ?? '', tc.name).toBe(tc.expected.observation_id ?? '')
      expect(parsed.blob_sha256 ?? '', tc.name).toBe(tc.expected.blob_sha256 ?? '')
      expect(parsed.display_slug ?? '', tc.name).toBe(tc.expected.display_slug ?? '')
      expect(parsed.version ?? '', tc.name).toBe(tc.expected.version ?? '')
      expect(parsed.fragment ?? '', tc.name).toBe(tc.expected.fragment ?? '')
      expect(formatCanonicalURI(parsed), tc.name).toBe(tc.expected.canonical_uri)
    }
  })

  it('webui_parser_passes_shared_uri_vectors (invalid cases)', () => {
    expect(vectors.invalid.length).toBeGreaterThan(0)
    for (const tc of vectors.invalid) {
      let caught: unknown
      try {
        parseEryaURI(tc.input)
      } catch (err) {
        caught = err
      }
      expect(caught, `expected error for ${tc.name}`).toBeInstanceOf(EryaURIError)
      expect((caught as EryaURIError).code, tc.name).toBe(tc.error_code)
    }
  })

  it('webui_parser_passes_shared_uri_vectors (cross_workspace cases)', () => {
    expect(vectors.cross_workspace.length).toBeGreaterThan(0)
    for (const tc of vectors.cross_workspace) {
      let caught: unknown
      try {
        parseEryaURIForWorkspace(tc.input, tc.local_workspace_id)
      } catch (err) {
        caught = err
      }
      expect(caught, `expected error for ${tc.name}`).toBeInstanceOf(EryaURIError)
      const uriErr = caught as EryaURIError
      expect(uriErr.code, tc.name).toBe(tc.error_code)
      expect(uriErr.ref?.is_external, tc.name).toBe(true)
      expect(uriErr.ref?.workspace_id, tc.name).toBe(tc.expected_workspace_id)
      expect(uriErr.ref?.entity_id, tc.name).toBe(tc.expected_entity_id)
    }
  })

  it('webui_parser_passes_shared_uri_vectors (object_id_validation cases)', () => {
    expect(vectors.object_id_validation.length).toBeGreaterThan(0)
    for (const tc of vectors.object_id_validation) {
      expect(isCanonicalObjectId(tc.id), tc.name).toBe(tc.valid)
    }
  })

  it('normalizes display slugs and preserves canonical equality across renames', () => {
    const a = parseEryaURI('erya://ws_01/objects/unit-301~obj:01j9x7k2m9a1b2c3d4e5f6g7h8')
    const b = parseEryaURI('erya://ws_01/objects/shop-a~obj:01j9x7k2m9a1b2c3d4e5f6g7h8')
    expect(equalCanonicalRef(a, b)).toBe(true)
    expect(normalizeCanonicalRef(a).display_slug).toBeUndefined()
    expect(formatDisplayURI(a, '商铺 / 301~A')).toBe(
      'erya://ws_01/objects/%E5%95%86%E9%93%BA-301-A~obj:01j9x7k2m9a1b2c3d4e5f6g7h8',
    )
    expect(sanitizeDisplaySlug('..')).toBe('')
  })

  it('QC-012 matches Go Unicode parity for supplementary CJK, BOM, and Roman numerals', () => {
    expect(formatCanonicalURI(parseEryaURI('erya://ws_01/objects/𠀀%3Ax'))).toBe(
      'erya://ws_01/objects/%F0%A0%80%80:x',
    )
    expect(formatCanonicalURI(parseEryaURI('erya://ws_01/objects/a#%EF%BB%BFnote'))).toBe(
      'erya://ws_01/objects/a#%EF%BB%BFnote',
    )
    expect(
      formatDisplayURI({ workspace_id: 'ws_01', kind: 'objects', entity_id: 'a' }, 'A\uFEFFB'),
    ).toBe('erya://ws_01/objects/A%EF%BB%BFB~a')
    expect(() => parseEryaURI('erya://ws_01/objects/Ⅳ')).toThrowError(EryaURIError)
    try {
      parseEryaURI('erya://ws_01/objects/Ⅳ')
    } catch (err) {
      expect((err as EryaURIError).code).toBe('INVALID_PATH')
    }
  })

  it('QC-013 WikiWorkspaceView copy button requires clipboard writeText success', async () => {
    const serverDisplayURI = 'erya://ws_01/objects/lease~org:lease'
    const mockWiki: WikiReadResp & { canonical_uri: string; display_uri: string } = {
      entity_id: 'org:lease',
      owner_space_path: '/a',
      version: 1,
      content_markdown: '# Lease\n',
      headings: [{ level: 1, id: 'h1-1', text: 'Lease' }],
      has_redacted_content: false,
      has_user_draft: false,
      entities: { 'org:lease': { name: 'Lease', visibility: 'PUBLIC', space_path: '/a' } },
      claims: {},
      links: {},
      observations: {},
      canonical_uri: 'erya://ws_01/objects/org:lease',
      display_uri: serverDisplayURI,
    }
    const api = {
      getWiki: vi.fn().mockResolvedValue(mockWiki),
      getCatalog: vi.fn().mockResolvedValue({ catalog: { spaces: {}, entity_registry: {}, peer_links: {} } }),
      listInbox: vi.fn().mockResolvedValue({ items: [], has_more: false }),
      listWikiProposals: vi.fn().mockResolvedValue({ proposals: [] }),
    } as unknown as WikiApi

    const router = createEryaRouter(createMemoryHistory())
    await router.push('/objects/org:lease')
    await router.isReady()

    const originalClipboard = navigator.clipboard
    try {
      // 1. No Clipboard API available -> must not report success, shows failure state.
      Object.defineProperty(navigator, 'clipboard', { value: undefined, configurable: true })
      const wrapper = mount(WikiWorkspaceView, {
        props: { api },
        global: { plugins: [router] },
      })
      await flushPromises()
      const btn = wrapper.get('[data-testid="copy-display-uri-btn"]')
      await btn.trigger('click')
      await flushPromises()
      expect(btn.attributes('data-copy-state')).toBe('failed')
      expect(btn.text()).not.toContain('已复制')

      // 2. writeText rejected -> must not report success, shows failure state.
      const rejectWrite = vi.fn().mockRejectedValue(new Error('denied'))
      Object.defineProperty(navigator, 'clipboard', {
        value: { writeText: rejectWrite },
        configurable: true,
      })
      await btn.trigger('click')
      await flushPromises()
      expect(rejectWrite).toHaveBeenCalledWith(serverDisplayURI)
      expect(btn.attributes('data-copy-state')).toBe('failed')
      expect(btn.text()).not.toContain('已复制')

      // 3. writeText fulfilled -> writes exact server display_uri and shows copied state.
      const resolveWrite = vi.fn().mockResolvedValue(undefined)
      Object.defineProperty(navigator, 'clipboard', {
        value: { writeText: resolveWrite },
        configurable: true,
      })
      await btn.trigger('click')
      await flushPromises()
      expect(resolveWrite).toHaveBeenCalledWith(serverDisplayURI)
      expect(btn.attributes('data-copy-state')).toBe('copied')
      expect(btn.text()).toContain('已复制')
      wrapper.unmount()
    } finally {
      Object.defineProperty(navigator, 'clipboard', { value: originalClipboard, configurable: true })
    }
  })
})
