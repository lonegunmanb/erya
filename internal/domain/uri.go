package domain

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// EryaURIScheme is the canonical URI scheme for all Erya resources.
	EryaURIScheme = "erya"

	// ObjectIDPrefix is the required prefix for 128-bit canonical object IDs.
	ObjectIDPrefix = "obj:"

	// ObjectIDPayloadLen is the exact Crockford Base32 length for 128-bit IDs.
	ObjectIDPayloadLen = 26

	maxWorkspaceIDLen = 64
	maxResourceIDLen  = 256
	maxURILen         = 4096
	sha256HexLen      = 64
	crockfordAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	upperHexDigits    = "0123456789ABCDEF"
)

// ResourceKind identifies one of the seven canonical Erya URI resource collections.
type ResourceKind string

const (
	ResourceKindObjects      ResourceKind = "objects"
	ResourceKindSpaces       ResourceKind = "spaces"
	ResourceKindDrafts       ResourceKind = "drafts"
	ResourceKindActiveDraft  ResourceKind = "drafts/active"
	ResourceKindManifests    ResourceKind = "manifests"
	ResourceKindObservations ResourceKind = "observations"
	ResourceKindBlobs        ResourceKind = "blobs"
)

// Structured URI error codes shared across Go and WebUI test vectors.
const (
	URIErrCodeInvalidScheme          = "INVALID_SCHEME"
	URIErrCodeInvalidWorkspaceID     = "INVALID_WORKSPACE_ID"
	URIErrCodeInvalidObjectID        = "INVALID_OBJECT_ID"
	URIErrCodeInvalidCollection      = "INVALID_COLLECTION"
	URIErrCodeInvalidPath            = "INVALID_PATH"
	URIErrCodeInvalidQuery           = "INVALID_QUERY"
	URIErrCodeInvalidFragment        = "INVALID_FRAGMENT"
	URIErrCodeInvalidPercentEncoding = "INVALID_PERCENT_ENCODING"
	URIErrCodeDotSegment             = "DOT_SEGMENT"
	URIErrCodeDoubleEncoding         = "DOUBLE_ENCODING"
	URIErrCodeControlChar            = "CONTROL_CHAR"
	URIErrCodeEncodedSeparator       = "ENCODED_SEPARATOR"
	URIErrCodeWorkspaceMismatch      = "WORKSPACE_MISMATCH"
)

var (
	ErrInvalidURI           = errors.New("domain: invalid erya URI")
	ErrInvalidWorkspaceID   = errors.New("domain: invalid workspace ID")
	ErrInvalidObjectID      = errors.New("domain: invalid canonical object ID")
	ErrURISchemeUnsupported = errors.New("domain: unsupported URI scheme")
	ErrURIDotSegment        = errors.New("domain: URI path contains forbidden dot segment")
	ErrURIDoubleEncoding    = errors.New("domain: URI contains forbidden double percent-encoding")
	ErrURIControlChar       = errors.New("domain: URI contains forbidden control character")
	ErrURIWorkspaceMismatch = errors.New("domain: URI workspace authority does not match local workspace")
)

// URIError is a structured error returned by Erya URI parsing and formatting.
type URIError struct {
	Code   string
	Reason string
}

func (e *URIError) Error() string {
	if e == nil {
		return ""
	}
	base := uriSentinelForCode(e.Code).Error()
	if e.Reason == "" {
		return fmt.Sprintf("%s (%s)", base, e.Code)
	}
	return fmt.Sprintf("%s (%s): %s", base, e.Code, e.Reason)
}

func (e *URIError) Unwrap() error {
	if e == nil {
		return nil
	}
	return uriSentinelForCode(e.Code)
}

func (e *URIError) Is(target error) bool {
	if e == nil {
		return false
	}
	return target == ErrInvalidURI || errors.Is(uriSentinelForCode(e.Code), target)
}

func uriSentinelForCode(code string) error {
	switch code {
	case URIErrCodeInvalidScheme:
		return ErrURISchemeUnsupported
	case URIErrCodeInvalidWorkspaceID:
		return ErrInvalidWorkspaceID
	case URIErrCodeInvalidObjectID:
		return ErrInvalidObjectID
	case URIErrCodeDotSegment:
		return ErrURIDotSegment
	case URIErrCodeDoubleEncoding:
		return ErrURIDoubleEncoding
	case URIErrCodeControlChar:
		return ErrURIControlChar
	case URIErrCodeWorkspaceMismatch:
		return ErrURIWorkspaceMismatch
	default:
		return ErrInvalidURI
	}
}

func newURIError(code string, _ error, reason string) error {
	return &URIError{Code: code, Reason: reason}
}

// WorkspaceID is the immutable authority identifier for an Erya workspace.
type WorkspaceID string

// ParseWorkspaceID validates and returns a canonical WorkspaceID.
func ParseWorkspaceID(raw string) (WorkspaceID, error) {
	if err := ValidateWorkspaceID(raw); err != nil {
		return "", err
	}
	return WorkspaceID(raw), nil
}

// ValidateWorkspaceID enforces strict lowercase RFC 3986 reg-name subset rules.
func ValidateWorkspaceID(raw string) error {
	if raw == "" {
		return newURIError(URIErrCodeInvalidWorkspaceID, ErrInvalidWorkspaceID, "workspace_id must not be empty")
	}
	if len(raw) > maxWorkspaceIDLen {
		return newURIError(URIErrCodeInvalidWorkspaceID, ErrInvalidWorkspaceID, "workspace_id exceeds 64 bytes")
	}
	if !isLowerAlphaNum(raw[0]) {
		return newURIError(URIErrCodeInvalidWorkspaceID, ErrInvalidWorkspaceID, "workspace_id must start with [a-z0-9]")
	}
	for i := 1; i < len(raw); i++ {
		if !isSpacePathChar(raw[i]) {
			return newURIError(URIErrCodeInvalidWorkspaceID, ErrInvalidWorkspaceID, "workspace_id contains forbidden character")
		}
	}
	return nil
}

// Validate verifies the WorkspaceID is syntactically valid.
func (w WorkspaceID) Validate() error {
	return ValidateWorkspaceID(string(w))
}

// String returns the raw WorkspaceID string.
func (w WorkspaceID) String() string {
	return string(w)
}

// FormatWorkspaceIDFromEntropy deterministically derives a WorkspaceID from 128 bits of entropy.
func FormatWorkspaceIDFromEntropy(entropy [16]byte) WorkspaceID {
	return WorkspaceID("ws_" + encodeCrockfordBase32128(entropy))
}

// FormatObjectIDFromEntropy deterministically derives a canonical obj:<128bit_base32> ID.
func FormatObjectIDFromEntropy(entropy [16]byte) string {
	return ObjectIDPrefix + encodeCrockfordBase32128(entropy)
}

// IsCanonicalObjectID reports whether raw is a valid obj:<128bit_base32> identifier.
func IsCanonicalObjectID(raw string) bool {
	return ValidateObjectID(raw) == nil
}

// ValidateObjectID validates the strict obj:<128bit_base32> format.
func ValidateObjectID(raw string) error {
	if !strings.HasPrefix(raw, ObjectIDPrefix) {
		return newURIError(URIErrCodeInvalidObjectID, ErrInvalidObjectID, "canonical object ID must start with obj:")
	}
	payload := raw[len(ObjectIDPrefix):]
	if len(payload) != ObjectIDPayloadLen {
		return newURIError(URIErrCodeInvalidObjectID, ErrInvalidObjectID, "canonical object ID payload must be 26 base32 characters")
	}
	if payload[0] < '0' || payload[0] > '7' {
		return newURIError(URIErrCodeInvalidObjectID, ErrInvalidObjectID, "canonical object ID exceeds 128-bit range")
	}
	for i := 0; i < len(payload); i++ {
		if !isCrockfordBase32Lower(payload[i]) {
			return newURIError(URIErrCodeInvalidObjectID, ErrInvalidObjectID, "canonical object ID contains non-base32 character")
		}
	}
	return nil
}

// ValidateEntityID validates either a canonical obj:<128bit_base32> or a legacy entity ID.
func ValidateEntityID(raw string) error {
	if strings.HasPrefix(raw, ObjectIDPrefix) {
		return ValidateObjectID(raw)
	}
	return validateLegacyEntityID(raw)
}

// CanonicalRef is the parsed, normalized representation of an erya:// URI.
type CanonicalRef struct {
	WorkspaceID    WorkspaceID  `json:"workspace_id"`
	Kind           ResourceKind `json:"kind"`
	EntityID       string       `json:"entity_id,omitempty"`
	SpacePath      string       `json:"space_path,omitempty"`
	DraftID        string       `json:"draft_id,omitempty"`
	ManifestDigest string       `json:"manifest_digest,omitempty"`
	ObservationID  string       `json:"observation_id,omitempty"`
	BlobSHA256     string       `json:"blob_sha256,omitempty"`
	DisplaySlug    string       `json:"display_slug,omitempty"`
	Version        string       `json:"version,omitempty"`
	Fragment       string       `json:"fragment,omitempty"`
	IsExternal     bool         `json:"is_external,omitempty"`
}

// ResourceID returns the canonical identifier for the addressed resource collection.
func (r CanonicalRef) ResourceID() string {
	switch r.Kind {
	case ResourceKindObjects:
		return r.EntityID
	case ResourceKindSpaces:
		return r.SpacePath
	case ResourceKindDrafts:
		return r.DraftID
	case ResourceKindActiveDraft:
		return "active"
	case ResourceKindManifests:
		return r.ManifestDigest
	case ResourceKindObservations:
		return r.ObservationID
	case ResourceKindBlobs:
		return r.BlobSHA256
	default:
		return ""
	}
}

// Normalized returns a copy of r with DisplaySlug stripped so machine comparisons ignore slugs.
func (r CanonicalRef) Normalized() CanonicalRef {
	r.DisplaySlug = ""
	return r
}

// EqualCanonical reports whether two references address the same canonical resource, version, and fragment.
func (r CanonicalRef) EqualCanonical(other CanonicalRef) bool {
	return r.WorkspaceID == other.WorkspaceID &&
		r.Kind == other.Kind &&
		r.EntityID == other.EntityID &&
		r.SpacePath == other.SpacePath &&
		r.DraftID == other.DraftID &&
		r.ManifestDigest == other.ManifestDigest &&
		r.ObservationID == other.ObservationID &&
		r.BlobSHA256 == other.BlobSHA256 &&
		r.Version == other.Version &&
		r.Fragment == other.Fragment
}

// IsLocalTo reports whether r belongs to localWS.
func (r CanonicalRef) IsLocalTo(localWS WorkspaceID) bool {
	return localWS != "" && r.WorkspaceID == localWS
}

// CheckLocalWorkspace verifies that r belongs to localWS.
// If it belongs to another workspace, it returns a copy with IsExternal=true and ErrURIWorkspaceMismatch.
func (r CanonicalRef) CheckLocalWorkspace(localWS WorkspaceID) (CanonicalRef, error) {
	if err := localWS.Validate(); err != nil {
		return CanonicalRef{}, err
	}
	if r.WorkspaceID != localWS {
		r.IsExternal = true
		return r, newURIError(URIErrCodeWorkspaceMismatch, ErrURIWorkspaceMismatch, "foreign workspace authority cannot be resolved locally")
	}
	r.IsExternal = false
	return r, nil
}

// ParseEryaURIForWorkspace parses raw and verifies its authority matches localWS.
// On workspace mismatch, the returned CanonicalRef is marked IsExternal=true alongside ErrURIWorkspaceMismatch.
func ParseEryaURIForWorkspace(raw string, localWS WorkspaceID) (CanonicalRef, error) {
	if err := localWS.Validate(); err != nil {
		return CanonicalRef{}, err
	}
	ref, err := ParseEryaURI(raw)
	if err != nil {
		return CanonicalRef{}, err
	}
	return ref.CheckLocalWorkspace(localWS)
}

// ParseEryaURI strictly parses and normalizes an erya:// URI per RFC 3986 / WHATWG rules.
func ParseEryaURI(raw string) (CanonicalRef, error) {
	if err := validateRawURIPrelim(raw); err != nil {
		return CanonicalRef{}, err
	}
	rest := raw[len(EryaURIScheme+"://"):]
	beforeFrag, rawFrag, hasFrag := strings.Cut(rest, "#")
	beforeQuery, rawQuery, hasQuery := strings.Cut(beforeFrag, "?")

	rawAuthority, rawPath, hasPath := strings.Cut(beforeQuery, "/")
	if err := ValidateWorkspaceID(rawAuthority); err != nil {
		return CanonicalRef{}, err
	}
	if !hasPath || rawPath == "" {
		return CanonicalRef{}, newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "URI path must not be empty")
	}
	rawSegs, err := splitEncodedPathSegments(rawPath)
	if err != nil {
		return CanonicalRef{}, err
	}
	ref, err := parseCollectionPath(WorkspaceID(rawAuthority), rawSegs)
	if err != nil {
		return CanonicalRef{}, err
	}
	if hasQuery {
		version, err := parseVersionQuery(rawQuery)
		if err != nil {
			return CanonicalRef{}, err
		}
		ref.Version = version
	}
	if hasFrag {
		frag, err := parseFragment(rawFrag)
		if err != nil {
			return CanonicalRef{}, err
		}
		ref.Fragment = frag
	}
	return ref, nil
}

// FormatCanonicalURI formats ref into its minimal canonical erya:// URI without any display slug.
func FormatCanonicalURI(ref CanonicalRef) (string, error) {
	path, err := formatCanonicalPath(ref, "")
	if err != nil {
		return "", err
	}
	return assembleURI(ref.WorkspaceID, path, ref.Version, ref.Fragment)
}

// FormatDisplayURI formats ref into a human-friendly erya:// URI with an optional sanitized display slug.
// If encoding the optional slug would exceed maxURILen, the slug is truncated at UTF-8 rune boundaries
// (or omitted if no budget remains) without altering the canonical resource identity.
func FormatDisplayURI(ref CanonicalRef, slug string) (string, error) {
	canonical, err := FormatCanonicalURI(ref)
	if err != nil {
		return "", err
	}
	if ref.Kind != ResourceKindObjects {
		return canonical, nil
	}
	cleanSlug := SanitizeDisplaySlug(slug)
	if cleanSlug == "" {
		return canonical, nil
	}
	slugBudget := maxURILen - len(canonical) - 1 // reserve 1 byte for '~'
	cleanSlug = truncateSlugToEncodedBudget(cleanSlug, slugBudget)
	if cleanSlug == "" {
		return canonical, nil
	}
	path, err := formatCanonicalPath(ref, cleanSlug)
	if err != nil {
		return "", err
	}
	return assembleURI(ref.WorkspaceID, path, ref.Version, ref.Fragment)
}

func truncateSlugToEncodedBudget(slug string, budget int) string {
	if budget <= 0 {
		return ""
	}
	if len(encodeURISegment(slug)) <= budget {
		return slug
	}
	var b strings.Builder
	used := 0
	for _, r := range slug {
		var buf [utf8.UTFMax]byte
		n := utf8.EncodeRune(buf[:], r)
		encLen := 0
		for i := 0; i < n; i++ {
			if isUnescapedURISegmentByte(buf[i]) {
				encLen++
			} else {
				encLen += 3
			}
		}
		if used+encLen > budget {
			break
		}
		b.Write(buf[:n])
		used += encLen
	}
	clean := strings.TrimRight(b.String(), "-")
	if clean == "" || clean == "." || clean == ".." {
		return ""
	}
	return clean
}

// SanitizeDisplaySlug strips forbidden characters (including '~', '/', '\', and control chars) from a display slug.
func SanitizeDisplaySlug(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	lastHyphen := false
	for _, r := range raw {
		if r == '~' || r == '/' || r == '\\' || r == '?' || r == '#' || r == '%' || isControlRune(r) || unicode.IsSpace(r) {
			if b.Len() > 0 && !lastHyphen {
				b.WriteByte('-')
				lastHyphen = true
			}
			continue
		}
		b.WriteRune(r)
		lastHyphen = false
	}
	clean := strings.Trim(b.String(), "-")
	if clean == "" || clean == "." || clean == ".." {
		return ""
	}
	return clean
}

func validateRawURIPrelim(raw string) error {
	if len(raw) > maxURILen {
		return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "URI exceeds maximum length")
	}
	for _, r := range raw {
		if isControlRune(r) {
			return newURIError(URIErrCodeControlChar, ErrURIControlChar, "URI contains raw control character")
		}
		if r == '\\' {
			return newURIError(URIErrCodeEncodedSeparator, ErrInvalidURI, "URI contains forbidden backslash")
		}
		if r == ' ' {
			return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "URI contains unencoded whitespace")
		}
	}
	if !strings.HasPrefix(raw, EryaURIScheme+"://") {
		return newURIError(URIErrCodeInvalidScheme, ErrURISchemeUnsupported, "URI must use lowercase erya:// scheme")
	}
	return nil
}

func splitEncodedPathSegments(rawPath string) ([]string, error) {
	if strings.HasSuffix(rawPath, "/") {
		return nil, newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "URI path must not have trailing slash")
	}
	segs := strings.Split(rawPath, "/")
	for _, seg := range segs {
		if seg == "" {
			return nil, newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "URI path contains empty segment")
		}
		if seg == "." || seg == ".." {
			return nil, newURIError(URIErrCodeDotSegment, ErrURIDotSegment, "URI path contains dot segment")
		}
		if err := inspectRawPercentEncoding(seg); err != nil {
			return nil, err
		}
		decoded, err := decodeSegmentOnce(seg)
		if err != nil {
			return nil, err
		}
		if decoded == "." || decoded == ".." {
			return nil, newURIError(URIErrCodeDotSegment, ErrURIDotSegment, "URI path contains encoded dot segment")
		}
	}
	return segs, nil
}

func parseCollectionPath(ws WorkspaceID, rawSegs []string) (CanonicalRef, error) {
	if len(rawSegs) != 2 {
		return CanonicalRef{}, newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "URI path must contain exactly collection and identifier segments")
	}
	ref := CanonicalRef{WorkspaceID: ws}
	switch rawSegs[0] {
	case string(ResourceKindObjects):
		return parseObjectSegment(ref, rawSegs[1])
	case string(ResourceKindSpaces):
		return parseSpaceSegment(ref, rawSegs[1])
	case string(ResourceKindDrafts):
		return parseDraftSegment(ref, rawSegs[1])
	case string(ResourceKindManifests):
		return parseManifestSegment(ref, rawSegs[1])
	case string(ResourceKindObservations):
		return parseObservationSegment(ref, rawSegs[1])
	case string(ResourceKindBlobs):
		return parseBlobSegment(ref, rawSegs[1])
	default:
		return CanonicalRef{}, newURIError(URIErrCodeInvalidCollection, ErrInvalidURI, "unknown or encoded resource collection")
	}
}

func parseObjectSegment(ref CanonicalRef, rawSeg string) (CanonicalRef, error) {
	var slug, entityID string
	if idx := strings.LastIndexByte(rawSeg, '~'); idx >= 0 {
		var err error
		slug, err = decodeSegmentOnce(rawSeg[:idx])
		if err != nil {
			return CanonicalRef{}, err
		}
		if err := validateDecodedSlug(slug); err != nil {
			return CanonicalRef{}, err
		}
		entityID, err = decodeSegmentOnce(rawSeg[idx+1:])
		if err != nil {
			return CanonicalRef{}, err
		}
	} else {
		var err error
		entityID, err = decodeSegmentOnce(rawSeg)
		if err != nil {
			return CanonicalRef{}, err
		}
		if entityID == "." || entityID == ".." {
			return CanonicalRef{}, newURIError(URIErrCodeDotSegment, ErrURIDotSegment, "decoded object segment is a dot segment")
		}
	}
	if entityID == "" {
		return CanonicalRef{}, newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "entity_id must not be empty")
	}
	if err := ValidateEntityID(entityID); err != nil {
		return CanonicalRef{}, err
	}
	ref.Kind = ResourceKindObjects
	ref.EntityID = entityID
	ref.DisplaySlug = slug
	return ref, nil
}

func validateDecodedSlug(slug string) error {
	if slug == "" {
		return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "display slug before '~' must not be empty")
	}
	if slug == "." || slug == ".." {
		return newURIError(URIErrCodeDotSegment, ErrURIDotSegment, "display slug must not be a dot segment")
	}
	if strings.ContainsRune(slug, '/') {
		return newURIError(URIErrCodeEncodedSeparator, ErrInvalidURI, "display slug must not contain '/'")
	}
	if hasResidualPercentHex(slug) {
		return newURIError(URIErrCodeDoubleEncoding, ErrURIDoubleEncoding, "display slug contains residual percent-encoding sequence")
	}
	return nil
}

func parseSpaceSegment(ref CanonicalRef, rawSeg string) (CanonicalRef, error) {
	decoded, err := decodeSegmentOnce(rawSeg)
	if err != nil {
		return CanonicalRef{}, err
	}
	if containsSlashDotComponent(decoded) {
		return CanonicalRef{}, newURIError(URIErrCodeDotSegment, ErrURIDotSegment, "space path contains dot segment")
	}
	norm, err := NormalizeSpacePath(decoded)
	if err != nil {
		return CanonicalRef{}, newURIError(URIErrCodeInvalidPath, ErrInvalidURI, err.Error())
	}
	ref.Kind = ResourceKindSpaces
	ref.SpacePath = norm
	return ref, nil
}

func parseDraftSegment(ref CanonicalRef, rawSeg string) (CanonicalRef, error) {
	if rawSeg == "active" {
		ref.Kind = ResourceKindActiveDraft
		return ref, nil
	}
	decoded, err := decodeSegmentOnce(rawSeg)
	if err != nil {
		return CanonicalRef{}, err
	}
	if decoded == "active" {
		return CanonicalRef{}, newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "active draft segment must not be percent-encoded")
	}
	if err := validateSimpleResourceID(decoded, "draft_id"); err != nil {
		return CanonicalRef{}, err
	}
	ref.Kind = ResourceKindDrafts
	ref.DraftID = decoded
	return ref, nil
}

func parseManifestSegment(ref CanonicalRef, rawSeg string) (CanonicalRef, error) {
	decoded, err := decodeSegmentOnce(rawSeg)
	if err != nil {
		return CanonicalRef{}, err
	}
	if err := validateURIManifestDigest(decoded); err != nil {
		return CanonicalRef{}, err
	}
	ref.Kind = ResourceKindManifests
	ref.ManifestDigest = decoded
	return ref, nil
}

func parseObservationSegment(ref CanonicalRef, rawSeg string) (CanonicalRef, error) {
	decoded, err := decodeSegmentOnce(rawSeg)
	if err != nil {
		return CanonicalRef{}, err
	}
	if err := validateObservationID(decoded); err != nil {
		return CanonicalRef{}, err
	}
	ref.Kind = ResourceKindObservations
	ref.ObservationID = decoded
	return ref, nil
}

func parseBlobSegment(ref CanonicalRef, rawSeg string) (CanonicalRef, error) {
	decoded, err := decodeSegmentOnce(rawSeg)
	if err != nil {
		return CanonicalRef{}, err
	}
	if err := validateLowerSHA256Hex(decoded); err != nil {
		return CanonicalRef{}, err
	}
	ref.Kind = ResourceKindBlobs
	ref.BlobSHA256 = decoded
	return ref, nil
}

func parseVersionQuery(rawQuery string) (string, error) {
	if err := inspectRawPercentEncoding(rawQuery); err != nil {
		return "", err
	}
	if strings.ContainsRune(rawQuery, '&') {
		return "", newURIError(URIErrCodeInvalidQuery, ErrInvalidURI, "only single ?version=<v> query parameter is supported")
	}
	key, rawVal, ok := strings.Cut(rawQuery, "=")
	if !ok || key != "version" {
		return "", newURIError(URIErrCodeInvalidQuery, ErrInvalidURI, "unsupported query parameter; expected version")
	}
	val, err := decodeSegmentOnce(rawVal)
	if err != nil {
		return "", err
	}
	if err := validateVersionString(val); err != nil {
		return "", err
	}
	return val, nil
}

func parseFragment(rawFrag string) (string, error) {
	if rawFrag == "" {
		return "", newURIError(URIErrCodeInvalidFragment, ErrInvalidURI, "fragment must not be empty")
	}
	if err := inspectRawPercentEncoding(rawFrag); err != nil {
		return "", err
	}
	frag, err := decodeSegmentOnce(rawFrag)
	if err != nil {
		return "", err
	}
	if err := validateFragmentString(frag); err != nil {
		return "", err
	}
	return frag, nil
}

func formatCanonicalPath(ref CanonicalRef, cleanSlug string) (string, error) {
	if err := ref.WorkspaceID.Validate(); err != nil {
		return "", err
	}
	switch ref.Kind {
	case ResourceKindObjects:
		if err := ValidateEntityID(ref.EntityID); err != nil {
			return "", err
		}
		encodedID := encodeURISegment(ref.EntityID)
		if cleanSlug != "" {
			return string(ResourceKindObjects) + "/" + encodeURISegment(cleanSlug) + "~" + encodedID, nil
		}
		return string(ResourceKindObjects) + "/" + encodedID, nil
	case ResourceKindSpaces:
		norm, err := NormalizeSpacePath(ref.SpacePath)
		if err != nil {
			return "", newURIError(URIErrCodeInvalidPath, ErrInvalidURI, err.Error())
		}
		return string(ResourceKindSpaces) + "/" + encodeURISegment(norm), nil
	case ResourceKindDrafts:
		if ref.DraftID == "active" {
			return "", newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "use ResourceKindActiveDraft for /drafts/active")
		}
		if err := validateSimpleResourceID(ref.DraftID, "draft_id"); err != nil {
			return "", err
		}
		return string(ResourceKindDrafts) + "/" + encodeURISegment(ref.DraftID), nil
	case ResourceKindActiveDraft:
		return string(ResourceKindActiveDraft), nil
	case ResourceKindManifests:
		if err := validateURIManifestDigest(ref.ManifestDigest); err != nil {
			return "", err
		}
		return string(ResourceKindManifests) + "/" + encodeURISegment(ref.ManifestDigest), nil
	case ResourceKindObservations:
		if err := validateObservationID(ref.ObservationID); err != nil {
			return "", err
		}
		return string(ResourceKindObservations) + "/" + encodeURISegment(ref.ObservationID), nil
	case ResourceKindBlobs:
		if err := validateLowerSHA256Hex(ref.BlobSHA256); err != nil {
			return "", err
		}
		return string(ResourceKindBlobs) + "/" + ref.BlobSHA256, nil
	default:
		return "", newURIError(URIErrCodeInvalidCollection, ErrInvalidURI, "unsupported resource kind")
	}
}

func assembleURI(ws WorkspaceID, path, version, fragment string) (string, error) {
	var b strings.Builder
	b.WriteString(EryaURIScheme)
	b.WriteString("://")
	b.WriteString(string(ws))
	b.WriteByte('/')
	b.WriteString(path)
	if version != "" {
		if err := validateVersionString(version); err != nil {
			return "", err
		}
		b.WriteString("?version=")
		b.WriteString(version)
	}
	if fragment != "" {
		if err := validateFragmentString(fragment); err != nil {
			return "", err
		}
		b.WriteByte('#')
		b.WriteString(encodeURISegment(fragment))
	}
	uri := b.String()
	if len(uri) > maxURILen {
		return "", newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "formatted URI exceeds maximum length")
	}
	return uri, nil
}

func inspectRawPercentEncoding(raw string) error {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '%' {
			continue
		}
		if i+2 >= len(raw) || !isHexByte(raw[i+1]) || !isHexByte(raw[i+2]) {
			return newURIError(URIErrCodeInvalidPercentEncoding, ErrInvalidURI, "malformed percent-encoding escape")
		}
		b := (hexVal(raw[i+1]) << 4) | hexVal(raw[i+2])
		if b == '%' && i+4 < len(raw) && isHexByte(raw[i+3]) && isHexByte(raw[i+4]) {
			return newURIError(URIErrCodeDoubleEncoding, ErrURIDoubleEncoding, "double percent-encoding is forbidden")
		}
		if b <= 0x1F || b == 0x7F {
			return newURIError(URIErrCodeControlChar, ErrURIControlChar, "percent-encoded control character is forbidden")
		}
		if b == '\\' {
			return newURIError(URIErrCodeEncodedSeparator, ErrInvalidURI, "percent-encoded backslash is forbidden")
		}
		i += 2
	}
	return nil
}

func decodeSegmentOnce(raw string) (string, error) {
	if !strings.ContainsRune(raw, '%') {
		if !utf8.ValidString(raw) {
			return "", newURIError(URIErrCodeInvalidPercentEncoding, ErrInvalidURI, "segment is not valid UTF-8")
		}
		return raw, nil
	}
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '%' {
			b := (hexVal(raw[i+1]) << 4) | hexVal(raw[i+2])
			out = append(out, b)
			i += 2
			continue
		}
		out = append(out, raw[i])
	}
	decoded := string(out)
	if !utf8.ValidString(decoded) {
		return "", newURIError(URIErrCodeInvalidPercentEncoding, ErrInvalidURI, "decoded segment is not valid UTF-8")
	}
	for _, r := range decoded {
		if isControlRune(r) {
			return "", newURIError(URIErrCodeControlChar, ErrURIControlChar, "decoded segment contains control character")
		}
	}
	return decoded, nil
}

func encodeURISegment(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isUnescapedURISegmentByte(c) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(upperHexDigits[c>>4])
		b.WriteByte(upperHexDigits[c&0x0F])
	}
	return b.String()
}

func isUnescapedURISegmentByte(c byte) bool {
	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
		return true
	}
	switch c {
	case '-', '.', '_', ':':
		return true
	default:
		return false
	}
}

func validateLegacyEntityID(raw string) error {
	if raw == "" || len(raw) > maxResourceIDLen {
		return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "entity_id length out of bounds")
	}
	if containsSlashDotComponent(raw) {
		return newURIError(URIErrCodeDotSegment, ErrURIDotSegment, "entity_id contains dot segment")
	}
	if strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") || strings.Contains(raw, "//") {
		return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "entity_id contains empty slash component")
	}
	if raw[0] == ':' || raw[len(raw)-1] == ':' {
		return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "entity_id must not start or end with ':'")
	}
	for _, r := range raw {
		if !isLegacyEntityIDRune(r) {
			return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "entity_id contains forbidden character")
		}
	}
	return nil
}

func isLegacyEntityIDRune(r rune) bool {
	if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
		return true
	}
	switch r {
	case '.', '_', ':', '/', '-':
		return true
	case '~', '%', '\\':
		return false
	default:
		return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
	}
}

func validateObservationID(raw string) error {
	if raw == "" || len(raw) > maxResourceIDLen {
		return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "observation_id length out of bounds")
	}
	if containsSlashDotComponent(raw) {
		return newURIError(URIErrCodeDotSegment, ErrURIDotSegment, "observation_id contains dot segment")
	}
	if strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") || strings.Contains(raw, "//") {
		return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "observation_id contains empty slash component")
	}
	for i := 0; i < len(raw); i++ {
		if !isSimpleResourceIDByte(raw[i]) && raw[i] != '/' {
			return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "observation_id contains forbidden character")
		}
	}
	return nil
}

func validateSimpleResourceID(raw, label string) error {
	if raw == "" || len(raw) > maxResourceIDLen {
		return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, label+" length out of bounds")
	}
	if raw == "." || raw == ".." {
		return newURIError(URIErrCodeDotSegment, ErrURIDotSegment, label+" must not be a dot segment")
	}
	if strings.ContainsRune(raw, '/') {
		return newURIError(URIErrCodeEncodedSeparator, ErrInvalidURI, label+" must not contain '/'")
	}
	for i := 0; i < len(raw); i++ {
		if !isSimpleResourceIDByte(raw[i]) {
			return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, label+" contains forbidden character")
		}
	}
	return nil
}

func validateURIManifestDigest(raw string) error {
	if strings.ContainsRune(raw, '/') {
		return newURIError(URIErrCodeEncodedSeparator, ErrInvalidURI, "manifest digest must not contain '/'")
	}
	if !strings.HasPrefix(raw, "sha256:") {
		return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "manifest digest must start with sha256:")
	}
	return validateLowerSHA256Hex(raw[len("sha256:"):])
}

func validateLowerSHA256Hex(raw string) error {
	if strings.ContainsRune(raw, '/') {
		return newURIError(URIErrCodeEncodedSeparator, ErrInvalidURI, "sha256 digest must not contain '/'")
	}
	if len(raw) != sha256HexLen {
		return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "sha256 digest must be 64 lowercase hex characters")
	}
	for i := 0; i < len(raw); i++ {
		if !isLowerHexByte(raw[i]) {
			return newURIError(URIErrCodeInvalidPath, ErrInvalidURI, "sha256 digest must be lowercase hexadecimal")
		}
	}
	return nil
}

func validateVersionString(raw string) error {
	if raw == "" || len(raw) > 20 || raw[0] < '1' || raw[0] > '9' {
		return newURIError(URIErrCodeInvalidQuery, ErrInvalidURI, "version must be a positive base-10 integer")
	}
	for i := 1; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return newURIError(URIErrCodeInvalidQuery, ErrInvalidURI, "version must contain only ASCII digits")
		}
	}
	if _, err := strconv.ParseUint(raw, 10, 64); err != nil {
		return newURIError(URIErrCodeInvalidQuery, ErrInvalidURI, "version exceeds uint64 range")
	}
	return nil
}

func validateFragmentString(raw string) error {
	if raw == "" || len(raw) > maxResourceIDLen {
		return newURIError(URIErrCodeInvalidFragment, ErrInvalidURI, "fragment length out of bounds")
	}
	if !utf8.ValidString(raw) {
		return newURIError(URIErrCodeInvalidPercentEncoding, ErrInvalidURI, "fragment is not valid UTF-8")
	}
	if hasResidualPercentHex(raw) {
		return newURIError(URIErrCodeDoubleEncoding, ErrURIDoubleEncoding, "fragment contains residual percent-encoding sequence")
	}
	for _, r := range raw {
		if isControlRune(r) || r == '\\' || r == '#' {
			return newURIError(URIErrCodeInvalidFragment, ErrInvalidURI, "fragment contains forbidden character")
		}
	}
	return nil
}

func hasResidualPercentHex(s string) bool {
	for i := 0; i+2 < len(s); i++ {
		if s[i] == '%' && isHexByte(s[i+1]) && isHexByte(s[i+2]) {
			return true
		}
	}
	return false
}

func containsSlashDotComponent(s string) bool {
	if s == "." || s == ".." {
		return true
	}
	for _, part := range strings.Split(s, "/") {
		if part == "." || part == ".." {
			return true
		}
	}
	return false
}

func encodeCrockfordBase32128(b [16]byte) string {
	var out [ObjectIDPayloadLen]byte
	// 128 bits packed right-aligned in 130 bits (2 leading zero bits).
	out[0] = crockfordAlphabet[(b[0]&0xE0)>>5]
	out[1] = crockfordAlphabet[b[0]&0x1F]
	out[2] = crockfordAlphabet[(b[1]&0xF8)>>3]
	out[3] = crockfordAlphabet[((b[1]&0x07)<<2)|((b[2]&0xC0)>>6)]
	out[4] = crockfordAlphabet[(b[2]&0x3E)>>1]
	out[5] = crockfordAlphabet[((b[2]&0x01)<<4)|((b[3]&0xF0)>>4)]
	out[6] = crockfordAlphabet[((b[3]&0x0F)<<1)|((b[4]&0x80)>>7)]
	out[7] = crockfordAlphabet[(b[4]&0x7C)>>2]
	out[8] = crockfordAlphabet[((b[4]&0x03)<<3)|((b[5]&0xE0)>>5)]
	out[9] = crockfordAlphabet[b[5]&0x1F]
	out[10] = crockfordAlphabet[(b[6]&0xF8)>>3]
	out[11] = crockfordAlphabet[((b[6]&0x07)<<2)|((b[7]&0xC0)>>6)]
	out[12] = crockfordAlphabet[(b[7]&0x3E)>>1]
	out[13] = crockfordAlphabet[((b[7]&0x01)<<4)|((b[8]&0xF0)>>4)]
	out[14] = crockfordAlphabet[((b[8]&0x0F)<<1)|((b[9]&0x80)>>7)]
	out[15] = crockfordAlphabet[(b[9]&0x7C)>>2]
	out[16] = crockfordAlphabet[((b[9]&0x03)<<3)|((b[10]&0xE0)>>5)]
	out[17] = crockfordAlphabet[b[10]&0x1F]
	out[18] = crockfordAlphabet[(b[11]&0xF8)>>3]
	out[19] = crockfordAlphabet[((b[11]&0x07)<<2)|((b[12]&0xC0)>>6)]
	out[20] = crockfordAlphabet[(b[12]&0x3E)>>1]
	out[21] = crockfordAlphabet[((b[12]&0x01)<<4)|((b[13]&0xF0)>>4)]
	out[22] = crockfordAlphabet[((b[13]&0x0F)<<1)|((b[14]&0x80)>>7)]
	out[23] = crockfordAlphabet[(b[14]&0x7C)>>2]
	out[24] = crockfordAlphabet[((b[14]&0x03)<<3)|((b[15]&0xE0)>>5)]
	out[25] = crockfordAlphabet[b[15]&0x1F]
	return string(out[:])
}

func isCrockfordBase32Lower(c byte) bool {
	if c >= '0' && c <= '9' {
		return true
	}
	if c >= 'a' && c <= 'z' {
		return c != 'i' && c != 'l' && c != 'o' && c != 'u'
	}
	return false
}

func isSimpleResourceIDByte(c byte) bool {
	if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
		return true
	}
	return c == '.' || c == '_' || c == ':' || c == '-'
}

func isLowerHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
}

func isHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func hexVal(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

func isControlRune(r rune) bool {
	return r <= 0x1F || (r >= 0x7F && r <= 0x9F)
}
