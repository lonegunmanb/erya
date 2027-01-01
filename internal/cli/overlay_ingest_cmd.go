package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const (
	overlayIngestPath           = "/api/v1/overlays/ingest"
	overlayIngestStatusOK       = "SUCCEEDED"
	overlayIngestStatusFailed   = "FAILED"
	overlayIngestStatusCanceled = "CANCELED"
)

var overlayIngestDelegationTokenRE = regexp.MustCompile(`erya_dlg_[A-Za-z0-9._~-]+`)

type overlayIngestOptions struct {
	space          string
	files          []string
	urls           []string
	title          string
	mode           string
	idempotencyKey string
	wait           bool
	pollInterval   time.Duration
}

type overlayIngestSource struct {
	SourceID    string `json:"source_id"`
	BlobID      string `json:"blob_id,omitempty"`
	Filename    string `json:"filename,omitempty"`
	ExternalURL string `json:"external_url,omitempty"`
}

type overlayIngestSubmitBody struct {
	SpacePath      string                `json:"space_path"`
	BatchTitle     string                `json:"batch_title,omitempty"`
	Mode           string                `json:"mode"`
	Sources        []overlayIngestSource `json:"sources"`
	IdempotencyKey string                `json:"idempotency_key,omitempty"`
}

type overlayIngestSubmitResponse struct {
	TaskID         string `json:"task_id"`
	SpacePath      string `json:"space_path"`
	IdempotencyKey string `json:"idempotency_key"`
	Status         string `json:"status"`
}

type overlayIngestStatusResponse struct {
	TaskID       string `json:"task_id"`
	SpacePath    string `json:"space_path"`
	Status       string `json:"status"`
	OverlayID    string `json:"overlay_id"`
	ErrorSummary string `json:"error_summary"`
}

func overlayIngestTaskPath(taskID, suffix string) string {
	return overlayIngestPath + "/" + url.PathEscape(taskID) + suffix
}

func overlayIngestCmd(rt *Runtime) *cobra.Command {
	var opts overlayIngestOptions
	c := &cobra.Command{
		Use:   "ingest",
		Short: "Submit a document or external-link knowledge compilation task",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runOverlayIngest(cmd, rt, opts)
		},
	}
	c.Flags().StringVar(&opts.space, "space", "", "target space path")
	c.Flags().StringArrayVar(&opts.files, "file", nil, "local file to upload (repeatable)")
	c.Flags().StringArrayVar(&opts.urls, "url", nil, "external URL source (repeatable)")
	c.Flags().StringVar(&opts.title, "title", "", "batch title")
	c.Flags().StringVar(&opts.mode, "mode", "single", "ingest mode: single or batch")
	c.Flags().StringVar(&opts.idempotencyKey, "idempotency-key", "", "optional idempotency key")
	c.Flags().BoolVar(&opts.wait, "wait", false, "wait for the ingest task to reach a terminal state")
	c.Flags().DurationVar(&opts.pollInterval, "poll-interval", time.Second, "status polling interval when --wait is set")
	return c
}

func overlayIngestStatusCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "ingest-status <task-id>",
		Short: "Show the status of a knowledge compilation task",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			taskID, err := requireOverlayIngestTaskID(args[0])
			if err != nil {
				return err
			}
			return overlayJSONRun(rt, http.MethodGet, overlayIngestTaskPath(taskID, ""), nil, nil)(cmd, args)
		},
	}
}

func overlayIngestCancelCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "ingest-cancel <task-id>",
		Short: "Cancel a knowledge compilation task",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			taskID, err := requireOverlayIngestTaskID(args[0])
			if err != nil {
				return err
			}
			return overlayJSONRun(rt, http.MethodPost, overlayIngestTaskPath(taskID, "/cancel"), nil, nil)(cmd, args)
		},
	}
}

func requireOverlayIngestTaskID(raw string) (string, error) {
	taskID := strings.TrimSpace(raw)
	if taskID == "" {
		return "", usageError("task-id is required")
	}
	return taskID, nil
}

func normalizeOverlayIngestMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "single", "single_doc":
		return "SINGLE_DOC", nil
	case "batch", "topic_batch":
		return "TOPIC_BATCH", nil
	default:
		return "", usageError("--mode must be single or batch")
	}
}

func runOverlayIngest(cmd *cobra.Command, rt *Runtime, opts overlayIngestOptions) error {
	space := strings.TrimSpace(opts.space)
	if space == "" {
		return usageError("--space is required")
	}
	files := make([]string, 0, len(opts.files))
	for _, filePath := range opts.files {
		if strings.TrimSpace(filePath) == "" {
			return usageError("--file must not be empty")
		}
		files = append(files, filePath)
	}
	urls := make([]string, 0, len(opts.urls))
	for _, rawURL := range opts.urls {
		if strings.TrimSpace(rawURL) == "" {
			return usageError("--url must not be empty")
		}
		urls = append(urls, rawURL)
	}
	if len(files) == 0 && len(urls) == 0 {
		return usageError("at least one --file or --url is required")
	}
	mode, err := normalizeOverlayIngestMode(opts.mode)
	if err != nil {
		return err
	}
	if opts.pollInterval <= 0 {
		return usageError("--poll-interval must be greater than 0")
	}
	if err := validateOverlayIngestDelegation(cmd, files); err != nil {
		return err
	}
	client, err := rt.Client()
	if err != nil {
		return err
	}
	sources := make([]overlayIngestSource, 0, len(files)+len(urls))
	for _, filePath := range files {
		meta, uploadErr := uploadBlob(cmd.Context(), client, filePath, space, opts.title)
		if uploadErr != nil {
			return uploadErr
		}
		filename := strings.TrimSpace(meta.Filename)
		if filename == "" {
			filename = filepath.Base(filePath)
		}
		sources = append(sources, overlayIngestSource{
			SourceID: fmt.Sprintf("source-%d", len(sources)+1),
			BlobID:   meta.BlobID,
			Filename: filename,
		})
	}
	for _, rawURL := range urls {
		sources = append(sources, overlayIngestSource{
			SourceID:    fmt.Sprintf("source-%d", len(sources)+1),
			ExternalURL: rawURL,
		})
	}
	body := overlayIngestSubmitBody{
		SpacePath:      space,
		BatchTitle:     strings.TrimSpace(opts.title),
		Mode:           mode,
		Sources:        sources,
		IdempotencyKey: strings.TrimSpace(opts.idempotencyKey),
	}
	raw, err := overlayRequest(cmd, rt, http.MethodPost, overlayIngestPath, nil, body)
	if err != nil {
		return err
	}
	if !opts.wait {
		return writeOverlayRawResponse(cmd, rt, raw)
	}
	var submitted overlayIngestSubmitResponse
	if err := json.Unmarshal(raw, &submitted); err != nil {
		return generalError(err, "invalid ingest submit response from server")
	}
	taskID := strings.TrimSpace(submitted.TaskID)
	if taskID == "" {
		return generalError(nil, "ingest submit response is missing task_id")
	}
	return waitOverlayIngest(cmd, rt, taskID, opts.pollInterval)
}

func validateOverlayIngestDelegation(cmd *cobra.Command, files []string) error {
	if len(files) == 0 || len(overlayDelegation(cmd)) == 0 {
		return nil
	}
	return &CLIError{
		Code:    ExitAuth,
		APICode: "FORBIDDEN",
		Message: "delegation credentials are not permitted for overlay ingest with --file sources",
	}
}

func writeOverlayRawResponse(cmd *cobra.Command, rt *Runtime, raw json.RawMessage) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if rt.opts.JSON {
		return writeJSONOutput(cmd, json.RawMessage(raw))
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(raw))
	return nil
}

func ingestTaskTerminal(status string) bool {
	switch status {
	case overlayIngestStatusOK, overlayIngestStatusFailed, overlayIngestStatusCanceled:
		return true
	default:
		return false
	}
}

func waitOverlayIngest(cmd *cobra.Command, rt *Runtime, taskID string, pollInterval time.Duration) error {
	for {
		raw, err := overlayRequest(cmd, rt, http.MethodGet, overlayIngestTaskPath(taskID, ""), nil, nil)
		if err != nil {
			return err
		}
		var status overlayIngestStatusResponse
		if err := json.Unmarshal(raw, &status); err != nil {
			return generalError(err, "invalid ingest status response from server")
		}
		if ingestTaskTerminal(status.Status) {
			return renderOverlayIngestTerminal(cmd, rt, taskID, raw, status)
		}
		timer := time.NewTimer(pollInterval)
		select {
		case <-cmd.Context().Done():
			if !timer.Stop() {
				<-timer.C
			}
			return generalError(cmd.Context().Err(), "ingest wait canceled")
		case <-timer.C:
		}
	}
}

func renderOverlayIngestTerminal(
	cmd *cobra.Command,
	rt *Runtime,
	taskID string,
	raw json.RawMessage,
	status overlayIngestStatusResponse,
) error {
	if status.Status == overlayIngestStatusOK {
		overlayID := strings.TrimSpace(status.OverlayID)
		approvalURL := overlayApprovalLink(rt.opts.Server, status.SpacePath, overlayID)
		if rt.opts.JSON {
			var payload map[string]any
			if err := json.Unmarshal(raw, &payload); err == nil && payload != nil {
				if approvalURL != "" {
					payload["approval_url"] = approvalURL
				}
				return writeJSONOutput(cmd, payload)
			}
			return writeJSONOutput(cmd, json.RawMessage(raw))
		}
		if overlayID != "" {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "overlay_id: %s\n", overlayID)
		}
		if approvalURL != "" {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "approval_url: %s\n", approvalURL)
		}
		return nil
	}
	delegationToken, _ := cmd.Flags().GetString("delegation-token")
	summary := sanitizeOverlayIngestSummary(status.ErrorSummary, rt.opts.Token, delegationToken)
	if summary == "" {
		summary = "ingest task ended without an error summary"
	}
	if rt.opts.JSON {
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err == nil && payload != nil {
			payload["error_summary"] = summary
			_ = writeJSONOutput(cmd, payload)
		} else {
			_ = writeJSONOutput(cmd, map[string]any{
				"task_id":       taskID,
				"status":        status.Status,
				"error_summary": summary,
			})
		}
	} else {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "task_id: %s\nstatus: %s\nerror_summary: %s\n", taskID, status.Status, summary)
	}
	return &CLIError{
		Code:    ExitIncomplete,
		Message: fmt.Sprintf("ingest task %s %s: %s", taskID, status.Status, summary),
	}
}

func sanitizeOverlayIngestSummary(raw, token, delegationToken string) string {
	cleaned := sanitizeErrorText(strings.TrimSpace(raw), token)
	if delegationToken != "" {
		cleaned = strings.ReplaceAll(cleaned, delegationToken, "[REDACTED]")
	}
	cleaned = overlayIngestDelegationTokenRE.ReplaceAllString(cleaned, "[REDACTED]")
	return sanitizeErrorText(cleaned, "")
}

func overlayApprovalLink(serverURL, spacePath, overlayID string) string {
	overlayID = strings.TrimSpace(overlayID)
	if overlayID == "" {
		return ""
	}
	query := url.Values{}
	if space := strings.TrimSpace(spacePath); space != "" {
		query.Set("space", space)
	}
	query.Set("overlay", overlayID)
	link := "/inbox?" + query.Encode()
	base := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	if base == "" {
		return link
	}
	return base + link
}
