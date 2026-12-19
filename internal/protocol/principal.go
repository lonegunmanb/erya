package protocol

import (
	"errors"
	"fmt"
	"strings"
)

type PrincipalKind string

const (
	PrincipalUser   PrincipalKind = "USER"
	PrincipalAgent  PrincipalKind = "AGENT"
	PrincipalSystem PrincipalKind = "SYSTEM"
)

// CallerPrincipal identifies the human user or agent identity initiating an operation.
type CallerPrincipal struct {
	Kind           PrincipalKind `json:"kind"`
	IdentityID     string        `json:"identity_id"`
	OnBehalfOfUser string        `json:"on_behalf_of_user,omitempty"`
	BatchID        string        `json:"batch_id,omitempty"`
}

var ErrInvalidPrincipal = errors.New("protocol: invalid caller principal")

const (
	maxIdentityIDLen = 256
	maxBatchIDLen    = 128
)

// Validate enforces strict dual-principal identity constraints.
func (p CallerPrincipal) Validate() error {
	if err := validateIdentityID(p.IdentityID); err != nil {
		return err
	}
	switch p.Kind {
	case PrincipalUser:
		if !hasNonEmptyPrefix(p.IdentityID, "user:") {
			return invalidPrincipal("USER identity_id must start with non-empty user:")
		}
		if p.OnBehalfOfUser != "" {
			return invalidPrincipal("USER principal must not set on_behalf_of_user")
		}
	case PrincipalAgent:
		if !hasNonEmptyPrefix(p.IdentityID, "agent:") {
			return invalidPrincipal("AGENT identity_id must start with non-empty agent:")
		}
		if p.OnBehalfOfUser != "" {
			if !hasNonEmptyPrefix(p.OnBehalfOfUser, "user:") || containsWhitespaceOrControl(p.OnBehalfOfUser) {
				return invalidPrincipal("AGENT on_behalf_of_user must be a non-empty user: identity without whitespace or control characters")
			}
		}
	case PrincipalSystem:
		if !hasNonEmptyPrefix(p.IdentityID, "system:") {
			return invalidPrincipal("SYSTEM identity_id must start with non-empty system:")
		}
		if p.OnBehalfOfUser != "" {
			return invalidPrincipal("SYSTEM principal must not set on_behalf_of_user")
		}
	default:
		return invalidPrincipal(fmt.Sprintf("unknown principal kind %q", p.Kind))
	}
	if p.BatchID != "" {
		if len(p.BatchID) > maxBatchIDLen {
			return invalidPrincipal("batch_id exceeds maximum length")
		}
		if containsWhitespaceOrControl(p.BatchID) {
			return invalidPrincipal("batch_id must not contain whitespace or control characters")
		}
	}
	return nil
}

// IsHumanGovernanceAuthorized reports whether this principal is an authorized human user.
func (p CallerPrincipal) IsHumanGovernanceAuthorized() bool {
	return p.Validate() == nil && p.Kind == PrincipalUser && p.OnBehalfOfUser == ""
}

func invalidPrincipal(reason string) error {
	return fmt.Errorf("%w: %s", ErrInvalidPrincipal, reason)
}

func validateIdentityID(id string) error {
	if strings.TrimSpace(id) != id {
		return invalidPrincipal("identity_id must not have leading or trailing whitespace")
	}
	if id == "" {
		return invalidPrincipal("identity_id must not be empty")
	}
	if len(id) > maxIdentityIDLen {
		return invalidPrincipal("identity_id exceeds maximum length")
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x20 || id[i] == 0x7f {
			return invalidPrincipal("identity_id must not contain ASCII control characters")
		}
	}
	return nil
}

func hasNonEmptyPrefix(value, prefix string) bool {
	return len(value) > len(prefix) && strings.HasPrefix(value, prefix)
}

func containsWhitespaceOrControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isUnicodeSpace(r) {
			return true
		}
	}
	return false
}

func isUnicodeSpace(r rune) bool {
	switch r {
	case ' ', '\u00a0', '\u1680', '\u2028', '\u2029', '\u202f', '\u205f', '\u3000':
		return true
	default:
		return r >= '\u2000' && r <= '\u200a'
	}
}
