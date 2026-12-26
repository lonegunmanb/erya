export const ERYA_URI_SCHEME = 'erya'
export const OBJECT_ID_PREFIX = 'obj:'
export const OBJECT_ID_PAYLOAD_LEN = 26

const MAX_WORKSPACE_ID_LEN = 64
const MAX_RESOURCE_ID_LEN = 256
const MAX_URI_LEN = 4096
const SHA256_HEX_LEN = 64
const MAX_UINT64 = 18446744073709551615n
const UPPER_HEX = '0123456789ABCDEF'

export type EryaResourceKind =
  | 'objects'
  | 'spaces'
  | 'drafts'
  | 'drafts/active'
  | 'manifests'
  | 'observations'
  | 'blobs'

export type EryaURIErrorCode =
  | 'INVALID_SCHEME'
  | 'INVALID_WORKSPACE_ID'
  | 'INVALID_OBJECT_ID'
  | 'INVALID_COLLECTION'
  | 'INVALID_PATH'
  | 'INVALID_QUERY'
  | 'INVALID_FRAGMENT'
  | 'INVALID_PERCENT_ENCODING'
  | 'DOT_SEGMENT'
  | 'DOUBLE_ENCODING'
  | 'CONTROL_CHAR'
  | 'ENCODED_SEPARATOR'
  | 'WORKSPACE_MISMATCH'

export interface CanonicalRef {
  workspace_id: string
  kind: EryaResourceKind
  entity_id?: string
  space_path?: string
  draft_id?: string
  manifest_digest?: string
  observation_id?: string
  blob_sha256?: string
  display_slug?: string
  version?: string
  fragment?: string
  is_external?: boolean
}

export class EryaURIError extends Error {
  readonly code: EryaURIErrorCode
  readonly reason: string
  readonly ref?: CanonicalRef

  constructor(code: EryaURIErrorCode, reason: string, ref?: CanonicalRef) {
    super(`${code}: ${reason}`)
    this.name = 'EryaURIError'
    this.code = code
    this.reason = reason
    this.ref = ref
  }
}

const utf8Encoder = new TextEncoder()
const utf8Decoder = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true })

export function validateWorkspaceId(raw: string): void {
  if (raw === '') {
    throw new EryaURIError('INVALID_WORKSPACE_ID', 'workspace_id must not be empty')
  }
  const bytes = utf8Encoder.encode(raw)
  if (bytes.length > MAX_WORKSPACE_ID_LEN) {
    throw new EryaURIError('INVALID_WORKSPACE_ID', 'workspace_id exceeds 64 bytes')
  }
  if (!/^[a-z0-9][a-z0-9_-]*$/.test(raw)) {
    throw new EryaURIError('INVALID_WORKSPACE_ID', 'workspace_id contains forbidden character')
  }
}

export function validateObjectId(raw: string): void {
  if (!raw.startsWith(OBJECT_ID_PREFIX)) {
    throw new EryaURIError('INVALID_OBJECT_ID', 'canonical object ID must start with obj:')
  }
  const payload = raw.slice(OBJECT_ID_PREFIX.length)
  if (payload.length !== OBJECT_ID_PAYLOAD_LEN) {
    throw new EryaURIError(
      'INVALID_OBJECT_ID',
      'canonical object ID payload must be 26 base32 characters',
    )
  }
  if (payload[0] < '0' || payload[0] > '7') {
    throw new EryaURIError('INVALID_OBJECT_ID', 'canonical object ID exceeds 128-bit range')
  }
  for (let i = 0; i < payload.length; i++) {
    if (!isCrockfordBase32Lower(payload.charCodeAt(i))) {
      throw new EryaURIError(
        'INVALID_OBJECT_ID',
        'canonical object ID contains non-base32 character',
      )
    }
  }
}

export function isCanonicalObjectId(raw: string): boolean {
  try {
    validateObjectId(raw)
    return true
  } catch {
    return false
  }
}

export function validateEntityId(raw: string): void {
  if (raw.startsWith(OBJECT_ID_PREFIX)) {
    validateObjectId(raw)
    return
  }
  validateLegacyEntityId(raw)
}

export function normalizeCanonicalRef(ref: CanonicalRef): CanonicalRef {
  const copy: CanonicalRef = { ...ref }
  delete copy.display_slug
  return copy
}

export function equalCanonicalRef(a: CanonicalRef, b: CanonicalRef): boolean {
  return (
    a.workspace_id === b.workspace_id &&
    a.kind === b.kind &&
    (a.entity_id ?? '') === (b.entity_id ?? '') &&
    (a.space_path ?? '') === (b.space_path ?? '') &&
    (a.draft_id ?? '') === (b.draft_id ?? '') &&
    (a.manifest_digest ?? '') === (b.manifest_digest ?? '') &&
    (a.observation_id ?? '') === (b.observation_id ?? '') &&
    (a.blob_sha256 ?? '') === (b.blob_sha256 ?? '') &&
    (a.version ?? '') === (b.version ?? '') &&
    (a.fragment ?? '') === (b.fragment ?? '')
  )
}

export function parseEryaURIForWorkspace(raw: string, localWorkspaceId: string): CanonicalRef {
  validateWorkspaceId(localWorkspaceId)
  const ref = parseEryaURI(raw)
  if (ref.workspace_id !== localWorkspaceId) {
    const externalRef: CanonicalRef = { ...ref, is_external: true }
    throw new EryaURIError(
      'WORKSPACE_MISMATCH',
      'foreign workspace authority cannot be resolved locally',
      externalRef,
    )
  }
  return { ...ref, is_external: false }
}

export function parseEryaURI(raw: string): CanonicalRef {
  validateRawURIPrelim(raw)
  const rest = raw.slice(`${ERYA_URI_SCHEME}://`.length)
  const [beforeFrag, rawFrag, hasFrag] = cutFirst(rest, '#')
  const [beforeQuery, rawQuery, hasQuery] = cutFirst(beforeFrag, '?')
  const [rawAuthority, rawPath, hasPath] = cutFirst(beforeQuery, '/')

  validateWorkspaceId(rawAuthority)
  if (!hasPath || rawPath === '') {
    throw new EryaURIError('INVALID_PATH', 'URI path must not be empty')
  }
  const rawSegs = splitEncodedPathSegments(rawPath)
  const ref = parseCollectionPath(rawAuthority, rawSegs)

  if (hasQuery) {
    ref.version = parseVersionQuery(rawQuery)
  }
  if (hasFrag) {
    ref.fragment = parseFragment(rawFrag)
  }
  return ref
}

export function formatCanonicalURI(ref: CanonicalRef): string {
  const path = formatCanonicalPath(ref, '')
  return assembleURI(ref.workspace_id, path, ref.version ?? '', ref.fragment ?? '')
}

export function formatDisplayURI(ref: CanonicalRef, slug?: string): string {
  const canonical = formatCanonicalURI(ref)
  if (ref.kind !== 'objects') {
    return canonical
  }
  const cleanSlug = sanitizeDisplaySlug(slug ?? '')
  if (cleanSlug === '') {
    return canonical
  }
  const slugBudget = MAX_URI_LEN - utf8Encoder.encode(canonical).length - 1
  const boundedSlug = truncateSlugToEncodedBudget(cleanSlug, slugBudget)
  if (boundedSlug === '') {
    return canonical
  }
  const path = formatCanonicalPath(ref, boundedSlug)
  return assembleURI(ref.workspace_id, path, ref.version ?? '', ref.fragment ?? '')
}

export function sanitizeDisplaySlug(raw: string): string {
  let out = ''
  let lastHyphen = false
  for (const ch of raw) {
    const cp = ch.codePointAt(0) ?? 0
    if (
      ch === '~' ||
      ch === '/' ||
      ch === '\\' ||
      ch === '?' ||
      ch === '#' ||
      ch === '%' ||
      isControlCodePoint(cp) ||
      isGoUnicodeSpace(ch, cp)
    ) {
      if (out.length > 0 && !lastHyphen) {
        out += '-'
        lastHyphen = true
      }
      continue
    }
    out += ch
    lastHyphen = false
  }
  const clean = out.replace(/^-+|-+$/g, '')
  if (clean === '' || clean === '.' || clean === '..') {
    return ''
  }
  return clean
}

function truncateSlugToEncodedBudget(slug: string, budget: number): string {
  if (budget <= 0) {
    return ''
  }
  if (encodeURISegment(slug).length <= budget) {
    return slug
  }
  let out = ''
  let used = 0
  for (const ch of slug) {
    const encodedLen = encodeURISegment(ch).length
    if (used + encodedLen > budget) {
      break
    }
    out += ch
    used += encodedLen
  }
  const clean = out.replace(/-+$/g, '')
  if (clean === '' || clean === '.' || clean === '..') {
    return ''
  }
  return clean
}

function validateRawURIPrelim(raw: string): void {
  if (utf8Encoder.encode(raw).length > MAX_URI_LEN) {
    throw new EryaURIError('INVALID_PATH', 'URI exceeds maximum length')
  }
  for (const ch of raw) {
    const cp = ch.codePointAt(0) ?? 0
    if (isControlCodePoint(cp)) {
      throw new EryaURIError('CONTROL_CHAR', 'URI contains raw control character')
    }
    if (ch === '\\') {
      throw new EryaURIError('ENCODED_SEPARATOR', 'URI contains forbidden backslash')
    }
    if (ch === ' ') {
      throw new EryaURIError('INVALID_PATH', 'URI contains unencoded whitespace')
    }
  }
  if (!raw.startsWith(`${ERYA_URI_SCHEME}://`)) {
    throw new EryaURIError('INVALID_SCHEME', 'URI must use lowercase erya:// scheme')
  }
}

function splitEncodedPathSegments(rawPath: string): string[] {
  if (rawPath.endsWith('/')) {
    throw new EryaURIError('INVALID_PATH', 'URI path must not have trailing slash')
  }
  const segs = rawPath.split('/')
  for (const seg of segs) {
    if (seg === '') {
      throw new EryaURIError('INVALID_PATH', 'URI path contains empty segment')
    }
    if (seg === '.' || seg === '..') {
      throw new EryaURIError('DOT_SEGMENT', 'URI path contains dot segment')
    }
    inspectRawPercentEncoding(seg)
    const decoded = decodeSegmentOnce(seg)
    if (decoded === '.' || decoded === '..') {
      throw new EryaURIError('DOT_SEGMENT', 'URI path contains encoded dot segment')
    }
  }
  return segs
}

function parseCollectionPath(ws: string, rawSegs: string[]): CanonicalRef {
  if (rawSegs.length !== 2) {
    throw new EryaURIError(
      'INVALID_PATH',
      'URI path must contain exactly collection and identifier segments',
    )
  }
  switch (rawSegs[0]) {
    case 'objects':
      return parseObjectSegment(ws, rawSegs[1])
    case 'spaces':
      return parseSpaceSegment(ws, rawSegs[1])
    case 'drafts':
      return parseDraftSegment(ws, rawSegs[1])
    case 'manifests':
      return parseManifestSegment(ws, rawSegs[1])
    case 'observations':
      return parseObservationSegment(ws, rawSegs[1])
    case 'blobs':
      return parseBlobSegment(ws, rawSegs[1])
    default:
      throw new EryaURIError('INVALID_COLLECTION', 'unknown or encoded resource collection')
  }
}

function parseObjectSegment(ws: string, rawSeg: string): CanonicalRef {
  let slug = ''
  let entityId = ''
  const tildeIdx = rawSeg.lastIndexOf('~')
  if (tildeIdx >= 0) {
    slug = decodeSegmentOnce(rawSeg.slice(0, tildeIdx))
    validateDecodedSlug(slug)
    entityId = decodeSegmentOnce(rawSeg.slice(tildeIdx + 1))
  } else {
    entityId = decodeSegmentOnce(rawSeg)
    if (entityId === '.' || entityId === '..') {
      throw new EryaURIError('DOT_SEGMENT', 'decoded object segment is a dot segment')
    }
  }
  if (entityId === '') {
    throw new EryaURIError('INVALID_PATH', 'entity_id must not be empty')
  }
  validateEntityId(entityId)
  const ref: CanonicalRef = {
    workspace_id: ws,
    kind: 'objects',
    entity_id: entityId,
  }
  if (slug !== '') {
    ref.display_slug = slug
  }
  return ref
}

function validateDecodedSlug(slug: string): void {
  if (slug === '') {
    throw new EryaURIError('INVALID_PATH', "display slug before '~' must not be empty")
  }
  if (slug === '.' || slug === '..') {
    throw new EryaURIError('DOT_SEGMENT', 'display slug must not be a dot segment')
  }
  if (slug.includes('/')) {
    throw new EryaURIError('ENCODED_SEPARATOR', "display slug must not contain '/'")
  }
  if (hasResidualPercentHex(slug)) {
    throw new EryaURIError(
      'DOUBLE_ENCODING',
      'display slug contains residual percent-encoding sequence',
    )
  }
}

function parseSpaceSegment(ws: string, rawSeg: string): CanonicalRef {
  const decoded = decodeSegmentOnce(rawSeg)
  if (containsSlashDotComponent(decoded)) {
    throw new EryaURIError('DOT_SEGMENT', 'space path contains dot segment')
  }
  const norm = normalizeSpacePathStrict(decoded)
  return {
    workspace_id: ws,
    kind: 'spaces',
    space_path: norm,
  }
}

function parseDraftSegment(ws: string, rawSeg: string): CanonicalRef {
  if (rawSeg === 'active') {
    return { workspace_id: ws, kind: 'drafts/active' }
  }
  const decoded = decodeSegmentOnce(rawSeg)
  if (decoded === 'active') {
    throw new EryaURIError('INVALID_PATH', 'active draft segment must not be percent-encoded')
  }
  validateSimpleResourceId(decoded, 'draft_id')
  return {
    workspace_id: ws,
    kind: 'drafts',
    draft_id: decoded,
  }
}

function parseManifestSegment(ws: string, rawSeg: string): CanonicalRef {
  const decoded = decodeSegmentOnce(rawSeg)
  validateManifestDigest(decoded)
  return {
    workspace_id: ws,
    kind: 'manifests',
    manifest_digest: decoded,
  }
}

function parseObservationSegment(ws: string, rawSeg: string): CanonicalRef {
  const decoded = decodeSegmentOnce(rawSeg)
  validateObservationId(decoded)
  return {
    workspace_id: ws,
    kind: 'observations',
    observation_id: decoded,
  }
}

function parseBlobSegment(ws: string, rawSeg: string): CanonicalRef {
  const decoded = decodeSegmentOnce(rawSeg)
  validateLowerSha256Hex(decoded)
  return {
    workspace_id: ws,
    kind: 'blobs',
    blob_sha256: decoded,
  }
}

function parseVersionQuery(rawQuery: string): string {
  inspectRawPercentEncoding(rawQuery)
  if (rawQuery.includes('&')) {
    throw new EryaURIError('INVALID_QUERY', 'only single ?version=<v> query parameter is supported')
  }
  const [key, rawVal, ok] = cutFirst(rawQuery, '=')
  if (!ok || key !== 'version') {
    throw new EryaURIError('INVALID_QUERY', 'unsupported query parameter; expected version')
  }
  const val = decodeSegmentOnce(rawVal)
  validateVersionString(val)
  return val
}

function parseFragment(rawFrag: string): string {
  if (rawFrag === '') {
    throw new EryaURIError('INVALID_FRAGMENT', 'fragment must not be empty')
  }
  inspectRawPercentEncoding(rawFrag)
  const frag = decodeSegmentOnce(rawFrag)
  validateFragmentString(frag)
  return frag
}

function formatCanonicalPath(ref: CanonicalRef, cleanSlug: string): string {
  validateWorkspaceId(ref.workspace_id)
  switch (ref.kind) {
    case 'objects': {
      const id = ref.entity_id ?? ''
      validateEntityId(id)
      const encodedId = encodeURISegment(id)
      if (cleanSlug !== '') {
        return `objects/${encodeURISegment(cleanSlug)}~${encodedId}`
      }
      return `objects/${encodedId}`
    }
    case 'spaces': {
      const norm = normalizeSpacePathStrict(ref.space_path ?? '')
      return `spaces/${encodeURISegment(norm)}`
    }
    case 'drafts': {
      const draftId = ref.draft_id ?? ''
      if (draftId === 'active') {
        throw new EryaURIError('INVALID_PATH', 'use drafts/active for active draft')
      }
      validateSimpleResourceId(draftId, 'draft_id')
      return `drafts/${encodeURISegment(draftId)}`
    }
    case 'drafts/active':
      return 'drafts/active'
    case 'manifests': {
      const digest = ref.manifest_digest ?? ''
      validateManifestDigest(digest)
      return `manifests/${encodeURISegment(digest)}`
    }
    case 'observations': {
      const obsId = ref.observation_id ?? ''
      validateObservationId(obsId)
      return `observations/${encodeURISegment(obsId)}`
    }
    case 'blobs': {
      const sha = ref.blob_sha256 ?? ''
      validateLowerSha256Hex(sha)
      return `blobs/${sha}`
    }
    default:
      throw new EryaURIError('INVALID_COLLECTION', 'unsupported resource kind')
  }
}

function assembleURI(ws: string, path: string, version: string, fragment: string): string {
  let uri = `${ERYA_URI_SCHEME}://${ws}/${path}`
  if (version !== '') {
    validateVersionString(version)
    uri += `?version=${version}`
  }
  if (fragment !== '') {
    validateFragmentString(fragment)
    uri += `#${encodeURISegment(fragment)}`
  }
  if (utf8Encoder.encode(uri).length > MAX_URI_LEN) {
    throw new EryaURIError('INVALID_PATH', 'formatted URI exceeds maximum length')
  }
  return uri
}

function inspectRawPercentEncoding(raw: string): void {
  for (let i = 0; i < raw.length; i++) {
    if (raw.charCodeAt(i) !== 0x25) {
      continue
    }
    if (
      i + 2 >= raw.length ||
      !isHexChar(raw.charCodeAt(i + 1)) ||
      !isHexChar(raw.charCodeAt(i + 2))
    ) {
      throw new EryaURIError('INVALID_PERCENT_ENCODING', 'malformed percent-encoding escape')
    }
    const b = (hexVal(raw.charCodeAt(i + 1)) << 4) | hexVal(raw.charCodeAt(i + 2))
    if (
      b === 0x25 &&
      i + 4 < raw.length &&
      isHexChar(raw.charCodeAt(i + 3)) &&
      isHexChar(raw.charCodeAt(i + 4))
    ) {
      throw new EryaURIError('DOUBLE_ENCODING', 'double percent-encoding is forbidden')
    }
    if (b <= 0x1f || b === 0x7f) {
      throw new EryaURIError('CONTROL_CHAR', 'percent-encoded control character is forbidden')
    }
    if (b === 0x5c) {
      throw new EryaURIError('ENCODED_SEPARATOR', 'percent-encoded backslash is forbidden')
    }
    i += 2
  }
}

function decodeSegmentOnce(raw: string): string {
  if (!raw.includes('%')) {
    return raw
  }
  const bytes: number[] = []
  for (let i = 0; i < raw.length; ) {
    if (raw.charCodeAt(i) === 0x25) {
      const b = (hexVal(raw.charCodeAt(i + 1)) << 4) | hexVal(raw.charCodeAt(i + 2))
      bytes.push(b)
      i += 3
      continue
    }
    const cp = raw.codePointAt(i) ?? 0
    const step = cp > 0xffff ? 2 : 1
    const encoded = utf8Encoder.encode(raw.slice(i, i + step))
    for (const eb of encoded) {
      bytes.push(eb)
    }
    i += step
  }
  let decoded: string
  try {
    decoded = utf8Decoder.decode(new Uint8Array(bytes))
  } catch {
    throw new EryaURIError('INVALID_PERCENT_ENCODING', 'decoded segment is not valid UTF-8')
  }
  for (const ch of decoded) {
    if (isControlCodePoint(ch.codePointAt(0) ?? 0)) {
      throw new EryaURIError('CONTROL_CHAR', 'decoded segment contains control character')
    }
  }
  return decoded
}

function encodeURISegment(s: string): string {
  const bytes = utf8Encoder.encode(s)
  let out = ''
  for (const b of bytes) {
    if (isUnescapedSegmentByte(b)) {
      out += String.fromCharCode(b)
    } else {
      out += `%${UPPER_HEX[b >> 4]}${UPPER_HEX[b & 0x0f]}`
    }
  }
  return out
}

function isUnescapedSegmentByte(b: number): boolean {
  if (
    (b >= 0x61 && b <= 0x7a) ||
    (b >= 0x41 && b <= 0x5a) ||
    (b >= 0x30 && b <= 0x39)
  ) {
    return true
  }
  return b === 0x2d || b === 0x2e || b === 0x5f || b === 0x3a
}

function validateLegacyEntityId(raw: string): void {
  const byteLen = utf8Encoder.encode(raw).length
  if (raw === '' || byteLen > MAX_RESOURCE_ID_LEN) {
    throw new EryaURIError('INVALID_PATH', 'entity_id length out of bounds')
  }
  if (containsSlashDotComponent(raw)) {
    throw new EryaURIError('DOT_SEGMENT', 'entity_id contains dot segment')
  }
  if (raw.startsWith('/') || raw.endsWith('/') || raw.includes('//')) {
    throw new EryaURIError('INVALID_PATH', 'entity_id contains empty slash component')
  }
  if (raw.startsWith(':') || raw.endsWith(':')) {
    throw new EryaURIError('INVALID_PATH', "entity_id must not start or end with ':'")
  }
  for (const ch of raw) {
    if (!isLegacyEntityIdChar(ch)) {
      throw new EryaURIError('INVALID_PATH', 'entity_id contains forbidden character')
    }
  }
}

function isLegacyEntityIdChar(ch: string): boolean {
  if (/^[A-Za-z0-9._:/-]$/.test(ch)) {
    return true
  }
  if (ch === '~' || ch === '%' || ch === '\\') {
    return false
  }
  return /^[\p{L}\p{Nd}\p{M}]$/u.test(ch)
}

function isGoUnicodeSpace(ch: string, cp: number): boolean {
  if (
    cp === 0x09 ||
    cp === 0x0a ||
    cp === 0x0b ||
    cp === 0x0c ||
    cp === 0x0d ||
    cp === 0x20 ||
    cp === 0x85 ||
    cp === 0xa0
  ) {
    return true
  }
  return /^\p{Zs}$/u.test(ch)
}

function normalizeSpacePathStrict(raw: string): string {
  if (raw === '' || !raw.startsWith('/')) {
    throw new EryaURIError('INVALID_PATH', 'space path must start with /')
  }
  if (raw === '/') {
    return '/'
  }
  if (raw.endsWith('/') || raw.includes('//')) {
    throw new EryaURIError('INVALID_PATH', 'space path must not have empty segments')
  }
  const segs = raw.slice(1).split('/')
  for (const seg of segs) {
    if (!/^[a-z0-9][a-z0-9_-]*$/.test(seg)) {
      throw new EryaURIError('INVALID_PATH', 'space path segment contains forbidden character')
    }
  }
  return '/' + segs.join('/')
}

function validateObservationId(raw: string): void {
  const byteLen = utf8Encoder.encode(raw).length
  if (raw === '' || byteLen > MAX_RESOURCE_ID_LEN) {
    throw new EryaURIError('INVALID_PATH', 'observation_id length out of bounds')
  }
  if (containsSlashDotComponent(raw)) {
    throw new EryaURIError('DOT_SEGMENT', 'observation_id contains dot segment')
  }
  if (raw.startsWith('/') || raw.endsWith('/') || raw.includes('//')) {
    throw new EryaURIError('INVALID_PATH', 'observation_id contains empty slash component')
  }
  if (!/^[A-Za-z0-9._:/-]+$/.test(raw)) {
    throw new EryaURIError('INVALID_PATH', 'observation_id contains forbidden character')
  }
}

function validateSimpleResourceId(raw: string, label: string): void {
  const byteLen = utf8Encoder.encode(raw).length
  if (raw === '' || byteLen > MAX_RESOURCE_ID_LEN) {
    throw new EryaURIError('INVALID_PATH', `${label} length out of bounds`)
  }
  if (raw === '.' || raw === '..') {
    throw new EryaURIError('DOT_SEGMENT', `${label} must not be a dot segment`)
  }
  if (raw.includes('/')) {
    throw new EryaURIError('ENCODED_SEPARATOR', `${label} must not contain '/'`)
  }
  if (!/^[A-Za-z0-9._:-]+$/.test(raw)) {
    throw new EryaURIError('INVALID_PATH', `${label} contains forbidden character`)
  }
}

function validateManifestDigest(raw: string): void {
  if (raw.includes('/')) {
    throw new EryaURIError('ENCODED_SEPARATOR', "manifest digest must not contain '/'")
  }
  if (!raw.startsWith('sha256:')) {
    throw new EryaURIError('INVALID_PATH', 'manifest digest must start with sha256:')
  }
  validateLowerSha256Hex(raw.slice('sha256:'.length))
}

function validateLowerSha256Hex(raw: string): void {
  if (raw.includes('/')) {
    throw new EryaURIError('ENCODED_SEPARATOR', "sha256 digest must not contain '/'")
  }
  if (raw.length !== SHA256_HEX_LEN || !/^[0-9a-f]{64}$/.test(raw)) {
    throw new EryaURIError('INVALID_PATH', 'sha256 digest must be 64 lowercase hex characters')
  }
}

function validateVersionString(raw: string): void {
  if (!/^[1-9][0-9]{0,19}$/.test(raw)) {
    throw new EryaURIError('INVALID_QUERY', 'version must be a positive base-10 integer')
  }
  if (BigInt(raw) > MAX_UINT64) {
    throw new EryaURIError('INVALID_QUERY', 'version exceeds uint64 range')
  }
}

function validateFragmentString(raw: string): void {
  const byteLen = utf8Encoder.encode(raw).length
  if (raw === '' || byteLen > MAX_RESOURCE_ID_LEN) {
    throw new EryaURIError('INVALID_FRAGMENT', 'fragment length out of bounds')
  }
  if (hasResidualPercentHex(raw)) {
    throw new EryaURIError(
      'DOUBLE_ENCODING',
      'fragment contains residual percent-encoding sequence',
    )
  }
  for (const ch of raw) {
    const cp = ch.codePointAt(0) ?? 0
    if (isControlCodePoint(cp) || ch === '\\' || ch === '#') {
      throw new EryaURIError('INVALID_FRAGMENT', 'fragment contains forbidden character')
    }
  }
}

function hasResidualPercentHex(s: string): boolean {
  for (let i = 0; i + 2 < s.length; i++) {
    if (
      s.charCodeAt(i) === 0x25 &&
      isHexChar(s.charCodeAt(i + 1)) &&
      isHexChar(s.charCodeAt(i + 2))
    ) {
      return true
    }
  }
  return false
}

function containsSlashDotComponent(s: string): boolean {
  if (s === '.' || s === '..') {
    return true
  }
  return s.split('/').some((part) => part === '.' || part === '..')
}

function cutFirst(input: string, sep: string): [string, string, boolean] {
  const idx = input.indexOf(sep)
  if (idx < 0) {
    return [input, '', false]
  }
  return [input.slice(0, idx), input.slice(idx + sep.length), true]
}

function isCrockfordBase32Lower(c: number): boolean {
  if (c >= 0x30 && c <= 0x39) {
    return true
  }
  if (c >= 0x61 && c <= 0x7a) {
    return c !== 0x69 && c !== 0x6c && c !== 0x6f && c !== 0x75
  }
  return false
}

function isHexChar(c: number): boolean {
  return (
    (c >= 0x30 && c <= 0x39) ||
    (c >= 0x61 && c <= 0x66) ||
    (c >= 0x41 && c <= 0x46)
  )
}

function hexVal(c: number): number {
  if (c >= 0x30 && c <= 0x39) {
    return c - 0x30
  }
  if (c >= 0x61 && c <= 0x66) {
    return c - 0x61 + 10
  }
  return c - 0x41 + 10
}

function isControlCodePoint(cp: number): boolean {
  return cp <= 0x1f || (cp >= 0x7f && cp <= 0x9f)
}
