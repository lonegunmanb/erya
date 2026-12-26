package collab

import (
	"errors"
	"strings"

	"github.com/lonegunmanb/erya/internal/domain"
)

var (
	ErrNonObjectURI     = errors.New("collab: erya URI does not address an object resource")
	ErrMissingEntityRef = errors.New("collab: primitive does not carry an entity reference")
)

// EntityIDToCanonicalURI encodes an entity ID into a canonical erya://<ws_id>/objects/<encoded_id> URI.
// Legacy slash IDs such as org:mall/lease are single-segment encoded as org:mall%2Flease.
func EntityIDToCanonicalURI(wsID domain.WorkspaceID, entityID string) (string, error) {
	return domain.FormatCanonicalURI(domain.CanonicalRef{
		WorkspaceID: wsID,
		Kind:        domain.ResourceKindObjects,
		EntityID:    entityID,
	})
}

// EntityIDToDisplayURI encodes an entity ID into a display erya://<ws_id>/objects/[<slug>~]<encoded_id> URI.
// The display slug is sanitized to exclude '~', '/', and control characters.
func EntityIDToDisplayURI(wsID domain.WorkspaceID, entityID, slug string) (string, error) {
	return domain.FormatDisplayURI(domain.CanonicalRef{
		WorkspaceID: wsID,
		Kind:        domain.ResourceKindObjects,
		EntityID:    entityID,
	}, slug)
}

// URIToEntityRef strictly parses an erya:// object URI and marks IsExternal when
// localWS is provided and differs from the URI authority.
func URIToEntityRef(rawURI string, localWS domain.WorkspaceID) (domain.CanonicalRef, error) {
	if localWS != "" {
		if err := localWS.Validate(); err != nil {
			return domain.CanonicalRef{}, err
		}
	}
	ref, err := domain.ParseEryaURI(rawURI)
	if err != nil {
		return domain.CanonicalRef{}, err
	}
	if ref.Kind != domain.ResourceKindObjects || ref.EntityID == "" {
		return domain.CanonicalRef{}, ErrNonObjectURI
	}
	if localWS != "" {
		ref.IsExternal = !ref.IsLocalTo(localWS)
	}
	return ref, nil
}

// URIToPrimitiveTarget converts an erya:// object URI into the target token used inside
// Markdown primitives. Local objects with compact IDs (obj:<128bit>, person:wang,
// org:mall/lease) without version/fragment restore to their decoded entity ID;
// external/cross-workspace references (or versioned/fragmented/bare-ID references)
// normalize to a slug-free canonical erya:// URI preserving WorkspaceID.
func URIToPrimitiveTarget(rawURI string, localWS domain.WorkspaceID) (string, bool, error) {
	ref, err := URIToEntityRef(rawURI, localWS)
	if err != nil {
		return "", false, err
	}
	if localWS != "" && !ref.IsExternal && ref.Version == "" && ref.Fragment == "" && validEntityID(ref.EntityID) {
		return ref.EntityID, false, nil
	}
	canonical, err := domain.FormatCanonicalURI(ref.Normalized())
	if err != nil {
		return "", false, err
	}
	isExternal := localWS == "" || ref.IsExternal
	return escapeMarkdownURIFragmentBindings(canonical), isExternal, nil
}

// escapeMarkdownURIFragmentBindings percent-escapes the ':' delimiter in URI fragments
// that would otherwise collide with relation binding prefixes (#clm:, #lnk:, @obs:)
// when embedded inside Markdown primitive target slots.
func escapeMarkdownURIFragmentBindings(canonicalURI string) string {
	base, rawFrag, hasFrag := strings.Cut(canonicalURI, "#")
	if !hasFrag {
		return canonicalURI
	}
	switch {
	case strings.HasPrefix(rawFrag, "clm:"):
		rawFrag = "clm%3A" + rawFrag[len("clm:"):]
	case strings.HasPrefix(rawFrag, "lnk:"):
		rawFrag = "lnk%3A" + rawFrag[len("lnk:"):]
	}
	if strings.Contains(rawFrag, "@obs:") {
		rawFrag = strings.ReplaceAll(rawFrag, "@obs:", "%40obs%3A")
	}
	return base + "#" + rawFrag
}

// FormatEntityPrimitiveFromURI formats an erya:// object URI as a Markdown [[entity:...]] primitive.
// In redacted contexts (redacted == true), both any readable URI slug and the display label are stripped
// so restricted titles never leak via Markdown backfill.
func FormatEntityPrimitiveFromURI(rawURI string, localWS domain.WorkspaceID, label string, redacted bool) (string, error) {
	target, _, err := URIToPrimitiveTarget(rawURI, localWS)
	if err != nil {
		return "", err
	}
	if redacted || label == "" {
		return "[[" + string(PrimitiveEntity) + ":" + target + "]]", nil
	}
	return "[[" + string(PrimitiveEntity) + ":" + target + "|" + escapePrimitiveText(label) + "]]", nil
}

// PrimitiveToCanonicalRef extracts a normalized CanonicalRef from a parsed Markdown primitive,
// preserving any cross-workspace authority and version/fragment selectors parsed from an erya:// reference.
func PrimitiveToCanonicalRef(p ParsedPrimitive, localWS domain.WorkspaceID) (domain.CanonicalRef, error) {
	if localWS != "" {
		if err := localWS.Validate(); err != nil {
			return domain.CanonicalRef{}, err
		}
	}
	if ref, ok := p.CanonicalRef(); ok {
		if localWS != "" {
			ref.IsExternal = !ref.IsLocalTo(localWS)
		}
		return ref, nil
	}
	if p.EntityID == "" {
		return domain.CanonicalRef{}, ErrMissingEntityRef
	}
	if strings.HasPrefix(p.EntityID, domain.EryaURIScheme+"://") {
		return URIToEntityRef(p.EntityID, localWS)
	}
	if err := domain.ValidateEntityID(p.EntityID); err != nil {
		return domain.CanonicalRef{}, err
	}
	if err := localWS.Validate(); err != nil {
		return domain.CanonicalRef{}, err
	}
	return domain.CanonicalRef{
		WorkspaceID: localWS,
		Kind:        domain.ResourceKindObjects,
		EntityID:    p.EntityID,
	}, nil
}

// PrimitiveToCanonicalURI converts a parsed Markdown primitive into its slug-free canonical erya:// URI.
func PrimitiveToCanonicalURI(p ParsedPrimitive, localWS domain.WorkspaceID) (string, error) {
	ref, err := PrimitiveToCanonicalRef(p, localWS)
	if err != nil {
		return "", err
	}
	return domain.FormatCanonicalURI(ref)
}

// PrimitiveToDisplayURI converts a parsed Markdown primitive into an erya:// URI.
// When redacted is true, any readable slug and primitive display text are stripped
// and the minimal canonical URI is returned instead.
func PrimitiveToDisplayURI(p ParsedPrimitive, localWS domain.WorkspaceID, slug string, redacted bool) (string, error) {
	ref, err := PrimitiveToCanonicalRef(p, localWS)
	if err != nil {
		return "", err
	}
	if redacted {
		return domain.FormatCanonicalURI(ref)
	}
	if slug == "" {
		slug = p.Text
	}
	return domain.FormatDisplayURI(ref, slug)
}

// StripURIDisplaySlug parses an erya:// URI and returns its canonical form with any mutable
// display slug removed, preserving WorkspaceID, resource identity, version, and fragment.
func StripURIDisplaySlug(rawURI string) (string, error) {
	ref, err := domain.ParseEryaURI(rawURI)
	if err != nil {
		return "", err
	}
	return domain.FormatCanonicalURI(ref.Normalized())
}

// BackfillWikiMarkdownRedacted performs lossless primitive backfill and, when ctx is non-nil,
// applies redaction so restricted entity titles, display labels, and URI slugs cannot leak.
func BackfillWikiMarkdownRedacted(markdown string, primitives []ParsedPrimitive, ctx *RedactionContext) (string, error) {
	backfilled, err := BackfillWikiMarkdown(markdown, primitives)
	if err != nil {
		return "", err
	}
	if ctx == nil {
		return backfilled, nil
	}
	redacted, _ := RedactWikiMarkdown(backfilled, *ctx)
	return redacted, nil
}

func escapePrimitiveText(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\', '|', ']':
			out.WriteByte('\\')
			out.WriteByte(s[i])
		default:
			out.WriteByte(s[i])
		}
	}
	return out.String()
}
