package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/spf13/cobra"
)

const (
	overlayImportDefaultBatchSize = 200
	overlayImportMaxBatchSize     = 1000
	overlayImportMaxLineBytes     = 16 * 1024 * 1024
)

type overlayImportOptions struct {
	file        string
	batchSize   int
	stageOnly   bool
	checkpoint  bool
	summary     string
	expectedRev uint64
	expectedSet bool
}

type overlayImportState struct {
	cmd           *cobra.Command
	rt            *Runtime
	overlayID     string
	opts          overlayImportOptions
	items         []json.RawMessage
	lineNo        int
	imported      int
	batches       int
	currentRev    uint64
	checkpointRaw json.RawMessage
}

func openOverlayImportFile(cmd *cobra.Command, file string) (io.Reader, func() error, error) {
	if file == "-" {
		stdin := cmd.InOrStdin()
		if stdin == nil {
			stdin = bytes.NewReader(nil)
		}
		return stdin, func() error { return nil }, nil
	}
	handle, err := os.Open(file) //nolint:gosec // The CLI import file path is explicitly supplied by the caller.
	if err != nil {
		return nil, nil, generalError(err, "failed to open import file")
	}
	return handle, handle.Close, nil
}

func nextOverlayRev(raw json.RawMessage, fallback uint64) uint64 {
	var resp struct {
		CurrentRev *uint64 `json:"current_rev"`
		Rev        *uint64 `json:"rev"`
	}
	if err := json.Unmarshal(raw, &resp); err == nil {
		if resp.CurrentRev != nil {
			return *resp.CurrentRev
		}
		if resp.Rev != nil {
			return *resp.Rev
		}
	}
	return fallback + 1
}

func importFailure(cmd *cobra.Command, overlayID string, stageOnly bool, imported, batches int, err error) error {
	if stageOnly {
		_, _ = fmt.Fprintf(
			cmd.ErrOrStderr(),
			"import stopped after %d items in %d batch(es); run erya overlay discard-working %s to clean staged work\n",
			imported, batches, overlayID,
		)
	} else {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "import stopped after %d items in %d batch(es)\n", imported, batches)
	}
	return err
}

func validateOverlayImportOptions(opts overlayImportOptions) error {
	if opts.file == "" {
		return usageError("--file is required")
	}
	if opts.batchSize < 1 || opts.batchSize > overlayImportMaxBatchSize {
		return usageError("--batch-size must be between 1 and %d", overlayImportMaxBatchSize)
	}
	if opts.checkpoint && !opts.stageOnly {
		return usageError("--checkpoint requires --stage-only")
	}
	if (!opts.stageOnly || opts.checkpoint) && !opts.expectedSet {
		return usageError("--expected-rev is required")
	}
	return nil
}

func (s *overlayImportState) consume(reader io.Reader) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), overlayImportMaxLineBytes)
	for scanner.Scan() {
		s.lineNo++
		trimmed := bytes.TrimSpace(scanner.Bytes())
		if len(trimmed) == 0 {
			continue
		}
		if trimmed[0] != '{' || !json.Valid(trimmed) {
			return s.fail(usageError("invalid NDJSON at line %d", s.lineNo))
		}
		s.items = append(s.items, json.RawMessage(append([]byte(nil), trimmed...)))
		if len(s.items) == s.opts.batchSize {
			if err := s.flush(); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return s.fail(usageError("failed reading NDJSON: %v", err))
	}
	if len(s.items) > 0 {
		return s.flush()
	}
	return nil
}

func (s *overlayImportState) flush() error {
	body := map[string]any{
		"items":      s.items,
		"stage_only": s.opts.stageOnly,
		"summary":    s.opts.summary,
	}
	if !s.opts.stageOnly {
		body["expected_overlay_rev"] = s.currentRev
	}
	raw, err := overlayRequest(s.cmd, s.rt, http.MethodPost, overlayPath(s.overlayID, "/items:batch"), nil, body)
	if err != nil {
		return s.fail(err)
	}
	if !s.opts.stageOnly {
		s.currentRev = nextOverlayRev(raw, s.currentRev)
	}
	s.imported += len(s.items)
	s.batches++
	s.items = s.items[:0]
	return nil
}

func (s *overlayImportState) checkpoint() error {
	raw, err := overlayRequest(s.cmd, s.rt, http.MethodPost, overlayPath(s.overlayID, "/checkpoint"), nil, map[string]any{
		"expected_overlay_rev": s.opts.expectedRev,
		"summary":              s.opts.summary,
	})
	if err != nil {
		return s.fail(err)
	}
	s.checkpointRaw = raw
	return nil
}

func (s *overlayImportState) fail(err error) error {
	return importFailure(s.cmd, s.overlayID, s.opts.stageOnly, s.imported, s.batches, err)
}

func (s *overlayImportState) writeResult() error {
	result := map[string]any{
		"overlay_id":     s.overlayID,
		"items_imported": s.imported,
		"batches":        s.batches,
		"stage_only":     s.opts.stageOnly,
	}
	if !s.opts.stageOnly {
		result["current_rev"] = s.currentRev
	}
	if trimmed := bytes.TrimSpace(s.checkpointRaw); len(trimmed) > 0 && json.Valid(trimmed) {
		result["checkpoint"] = json.RawMessage(trimmed)
	}
	if s.rt.opts.JSON {
		return writeJSONOutput(s.cmd, result)
	}
	_, _ = fmt.Fprintf(s.cmd.OutOrStdout(), "imported %d items in %d batches\n", s.imported, s.batches)
	return nil
}

func runOverlayImport(cmd *cobra.Command, rt *Runtime, overlayID string, opts overlayImportOptions) error {
	if err := validateOverlayImportOptions(opts); err != nil {
		return err
	}
	reader, closeFn, err := openOverlayImportFile(cmd, opts.file)
	if err != nil {
		return err
	}
	defer func() { _ = closeFn() }()

	state := &overlayImportState{
		cmd:        cmd,
		rt:         rt,
		overlayID:  overlayID,
		opts:       opts,
		items:      make([]json.RawMessage, 0, min(opts.batchSize, overlayImportMaxBatchSize)),
		currentRev: opts.expectedRev,
	}
	if err := state.consume(reader); err != nil {
		return err
	}
	if state.imported == 0 {
		return usageError("import file is empty")
	}
	if opts.checkpoint {
		if err := state.checkpoint(); err != nil {
			return err
		}
	}
	return state.writeResult()
}

func overlayImportCmd(rt *Runtime) *cobra.Command {
	opts := overlayImportOptions{}
	c := &cobra.Command{
		Use:   "import <overlay-id>",
		Short: "Stream NDJSON overlay items in batches",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			runOpts := opts
			runOpts.expectedSet = cmd.Flags().Changed("expected-rev")
			return runOverlayImport(cmd, rt, args[0], runOpts)
		},
	}
	c.Flags().StringVar(&opts.file, "file", "", "NDJSON file or -")
	c.Flags().IntVar(&opts.batchSize, "batch-size", overlayImportDefaultBatchSize, "items per request")
	c.Flags().BoolVar(&opts.stageOnly, "stage-only", false, "stage without committing")
	c.Flags().BoolVar(&opts.checkpoint, "checkpoint", false, "checkpoint staged items")
	c.Flags().StringVar(&opts.summary, "summary", "", "summary")
	c.Flags().Uint64Var(&opts.expectedRev, "expected-rev", 0, "expected overlay revision")
	return c
}
