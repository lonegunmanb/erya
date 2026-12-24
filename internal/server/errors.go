package server

import (
	"encoding/json"
	"net/http"
)

// APIError is the stable JSON error envelope returned by every REST handler.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

// WriteJSON writes payload with the given status as a JSON response.
func WriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// WriteError writes the stable error envelope with the given status.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	WriteJSON(w, status, APIError{Code: code, Message: message})
}

// WriteErrorWithDetails writes the stable error envelope with structured details.
func WriteErrorWithDetails(w http.ResponseWriter, status int, code, message string, details any) {
	WriteJSON(w, status, APIError{Code: code, Message: message, Details: details})
}

func writeInternalError(w http.ResponseWriter) {
	WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
}

func writeCommandRejected(w http.ResponseWriter, respErrorCode string) {
	status := statusForErrorCode(respErrorCode)
	if status == http.StatusInternalServerError {
		writeInternalError(w)
		return
	}
	WriteError(w, status, respErrorCode, "catalog command rejected")
}

func statusForErrorCode(code string) int {
	switch code {
	case "UNAUTHORIZED":
		return http.StatusUnauthorized
	case "PERMISSION_DENIED", "GOVERNANCE_HUMAN_ONLY", "AGENT_MODE_READ_ONLY",
		"AGENT_MODE_REJECTED", "PARTIAL_VISIBILITY_EDIT_FORBIDDEN":
		return http.StatusForbidden
	case "NOT_FOUND", "SPACE_NOT_FOUND", "ENTITY_NOT_FOUND", "PENDING_NOT_FOUND",
		"REVISION_NOT_FOUND":
		return http.StatusNotFound
	case "SPACE_ALREADY_EXISTS", "CONFLICT", "STALE_EPOCH",
		"STALE_LINK_VERSION", "SNAPSHOT_CONFLICT", "PREDICATE_CONFLICT", "PATH_CONFLICT",
		"STALE_WIKI_VERSION", "PROPOSAL_NOT_PENDING":
		return http.StatusConflict
	case "INVALID_INPUT", "INVALID_SPACE_PATH", "INVALID_MANGLE_RULE",
		"REVIEW_COMMENT_REQUIRED", "EMPTY_MUTATION", "INVALID_WIKI_SYNTAX":
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}
