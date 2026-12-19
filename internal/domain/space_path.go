package domain

import (
	"fmt"
	"strings"
)

const maxSpacePathLength = 256

// SpaceTarget is a base directory path optionally overlaid by an @case-* scratch case.
type SpaceTarget struct {
	BasePath string `json:"base_path"`
	CaseID   string `json:"case_id,omitempty"`
}

func ParseSpaceTarget(raw string) (SpaceTarget, error) {
	if err := validateRawSpaceSyntax(raw); err != nil {
		return SpaceTarget{}, err
	}
	basePath, caseID, hasCase := strings.Cut(raw, "@")
	if err := validateBasePath(basePath); err != nil {
		return SpaceTarget{}, err
	}
	if hasCase {
		if err := validateCaseID(caseID); err != nil {
			return SpaceTarget{}, err
		}
	}
	return SpaceTarget{BasePath: basePath, CaseID: caseID}, nil
}

func NormalizeSpacePath(raw string) (string, error) {
	target, err := ParseSpaceTarget(raw)
	if err != nil {
		return "", err
	}
	if target.CaseID != "" {
		return "", invalidSpacePath("case overlay suffix is not allowed in a pure space path")
	}
	return target.BasePath, nil
}

func AncestorChain(spacePath string) ([]string, error) {
	norm, err := NormalizeSpacePath(spacePath)
	if err != nil {
		return nil, err
	}
	if norm == "/" {
		return []string{"/"}, nil
	}
	segments := strings.Split(norm[1:], "/")
	chain := make([]string, 0, len(segments)+1)
	chain = append(chain, "/")
	current := ""
	for _, seg := range segments {
		current += "/" + seg
		chain = append(chain, current)
	}
	return chain, nil
}

func IsStrictAncestor(ancestor, child string) bool {
	anc, err := NormalizeSpacePath(ancestor)
	if err != nil {
		return false
	}
	chd, err := NormalizeSpacePath(child)
	if err != nil {
		return false
	}
	if anc == chd {
		return false
	}
	if anc == "/" {
		return true
	}
	return strings.HasPrefix(chd, anc+"/")
}

func LowestCommonAncestor(paths []string) (string, error) {
	if len(paths) == 0 {
		return "", invalidSpacePath("cannot compute LCA of an empty path list")
	}
	common, err := spacePathSegments(paths[0])
	if err != nil {
		return "", err
	}
	for _, p := range paths[1:] {
		segs, err := spacePathSegments(p)
		if err != nil {
			return "", err
		}
		common = commonPrefixSegments(common, segs)
	}
	if len(common) == 0 {
		return "/", nil
	}
	return "/" + strings.Join(common, "/"), nil
}

func invalidSpacePath(reason string) error {
	return fmt.Errorf("%w: %s", ErrInvalidSpacePath, reason)
}

func validateRawSpaceSyntax(raw string) error {
	if raw == "" {
		return invalidSpacePath("space path must not be empty")
	}
	if len(raw) > maxSpacePathLength {
		return invalidSpacePath("space path exceeds 256 bytes")
	}
	if strings.TrimSpace(raw) != raw {
		return invalidSpacePath("space path must not have leading or trailing whitespace")
	}
	if strings.Contains(raw, `\`) {
		return invalidSpacePath("space path must not contain backslashes")
	}
	if strings.Contains(raw, "//") {
		return invalidSpacePath("space path must not contain double slashes")
	}
	if len(raw) > 1 && strings.HasSuffix(raw, "/") {
		return invalidSpacePath("space path must not have a trailing slash")
	}
	if strings.Count(raw, "@") > 1 {
		return invalidSpacePath("space path may contain at most one @ case separator")
	}
	if raw[0] != '/' {
		return invalidSpacePath("space path must start with /")
	}
	return nil
}

func validateBasePath(basePath string) error {
	if basePath == "/" {
		return nil
	}
	if basePath == "" || basePath[0] != '/' {
		return invalidSpacePath("base space path must start with /")
	}
	segments := strings.Split(basePath, "/")
	for _, seg := range segments[1:] {
		if seg == "" {
			return invalidSpacePath("base space path must not contain empty segments")
		}
		if !isLowerAlphaNum(seg[0]) {
			return invalidSpacePath("space path segment must start with a lowercase letter or digit")
		}
		for i := 1; i < len(seg); i++ {
			if !isSpacePathChar(seg[i]) {
				return invalidSpacePath("space path segment contains an invalid character")
			}
		}
	}
	return nil
}

func validateCaseID(caseID string) error {
	if len(caseID) < 6 || !strings.HasPrefix(caseID, "case-") {
		return invalidSpacePath("case id must start with case- and include an identifier")
	}
	for i := 0; i < len(caseID); i++ {
		if !isSpacePathChar(caseID[i]) {
			return invalidSpacePath("case id contains an invalid character")
		}
	}
	return nil
}

func isLowerAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func isSpacePathChar(b byte) bool {
	return isLowerAlphaNum(b) || b == '_' || b == '-'
}

func spacePathSegments(raw string) ([]string, error) {
	norm, err := NormalizeSpacePath(raw)
	if err != nil {
		return nil, err
	}
	if norm == "/" {
		return []string{}, nil
	}
	return strings.Split(norm[1:], "/"), nil
}

func commonPrefixSegments(a, b []string) []string {
	limit := len(a)
	if len(b) < limit {
		limit = len(b)
	}
	i := 0
	for i < limit && a[i] == b[i] {
		i++
	}
	return a[:i]
}
