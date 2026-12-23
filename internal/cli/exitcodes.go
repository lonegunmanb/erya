package cli

import (
	"errors"
	"fmt"
	"net/http"
)

// Deterministic Unix exit codes shared by every erya CLI command.
const (
	ExitOK         = 0
	ExitGeneral    = 1
	ExitUsage      = 2
	ExitAuth       = 3
	ExitNotFound   = 4
	ExitConflict   = 5
	ExitIncomplete = 6
)

// CLIError carries a deterministic exit code, optional stable API error code,
// and a user-facing message that never contains credentials.
type CLIError struct {
	Code    int
	APICode string
	Message string
	Cause   error
}

// Error renders the stable error text shown on stderr.
func (e *CLIError) Error() string {
	if e == nil {
		return ""
	}
	if e.APICode != "" {
		return fmt.Sprintf("%s: %s", e.APICode, e.Message)
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return "cli error"
}

// Unwrap exposes the underlying cause for errors.Is and errors.As.
func (e *CLIError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// ExitCode maps any error returned by the CLI to its deterministic exit code.
func ExitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	var cliErr *CLIError
	if errors.As(err, &cliErr) && cliErr != nil {
		return cliErr.Code
	}
	return ExitGeneral
}

// exitCodeForHTTPStatus maps HTTP API error statuses to CLI exit codes.
func exitCodeForHTTPStatus(status int) int {
	switch status {
	case http.StatusBadRequest:
		return ExitUsage
	case http.StatusUnauthorized, http.StatusForbidden:
		return ExitAuth
	case http.StatusNotFound:
		return ExitNotFound
	case http.StatusConflict:
		return ExitConflict
	default:
		return ExitGeneral
	}
}

func usageError(format string, args ...any) error {
	return &CLIError{Code: ExitUsage, Message: fmt.Sprintf(format, args...)}
}

func generalError(cause error, format string, args ...any) error {
	return &CLIError{
		Code:    ExitGeneral,
		Message: fmt.Sprintf(format, args...),
		Cause:   cause,
	}
}
