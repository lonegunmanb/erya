package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/spf13/cobra"
)

func overlayImportCmd(rt *Runtime) *cobra.Command {
	var file string
	var batch int
	var stage, checkpoint bool
	var summary string
	var expected uint64
	c := &cobra.Command{Use: "import <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if batch < 1 || batch > 1000 {
			return usageError("--batch-size must be between 1 and 1000")
		}
		if file == "" {
			return usageError("--file is required")
		}
		if checkpoint && !stage {
			return usageError("--checkpoint requires --stage-only")
		}
		if (!stage || checkpoint) && !cmd.Flags().Changed("expected-rev") {
			return usageError("--expected-rev is required")
		}
		var in io.Reader = cmd.InOrStdin()
		var close func() error = func() error { return nil }
		if file != "-" {
			f, err := os.Open(file)
			if err != nil {
				return generalError(err, "failed to open import file")
			}
			in = f
			close = f.Close
		}
		defer close()
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
		items := make([]json.RawMessage, 0, batch)
		line := 0
		imported := 0
		current := expected
		send := func(batchItems []json.RawMessage) error {
			vals := make([]any, len(batchItems))
			for i, b := range batchItems {
				var v any
				if err := json.Unmarshal(b, &v); err != nil {
					return usageError("invalid NDJSON at line %d", line)
				}
				vals[i] = v
			}
			body := map[string]any{"items": vals, "stage_only": stage, "summary": summary}
			if !stage {
				body["expected_overlay_rev"] = current
			}
			raw, err := overlayRequest(cmd, rt, http.MethodPost, overlayPath(args[0], "/items:batch"), nil, body)
			if err != nil {
				return err
			}
			if !stage {
				var resp struct {
					CurrentRev uint64 `json:"current_rev"`
				}
				if json.Unmarshal(raw, &resp) == nil && resp.CurrentRev > 0 {
					current = resp.CurrentRev
				} else {
					current++
				}
			}
			imported += len(vals)
			return nil
		}
		for scanner.Scan() {
			line++
			b := append([]byte(nil), scanner.Bytes()...)
			if len(b) == 0 {
				continue
			}
			items = append(items, json.RawMessage(b))
			if len(items) == batch {
				if err := send(items); err != nil {
					return importFailure(cmd, stage, imported, err)
				}
				items = items[:0]
			}
		}
		if err := scanner.Err(); err != nil {
			return usageError("failed reading NDJSON: %v", err)
		}
		if len(items) > 0 {
			if err := send(items); err != nil {
				return importFailure(cmd, stage, imported, err)
			}
		}
		if imported == 0 {
			return usageError("import file is empty")
		}
		if checkpoint {
			_, err := overlayRequest(cmd, rt, http.MethodPost, overlayPath(args[0], "/checkpoint"), nil, map[string]any{"expected_overlay_rev": expected, "summary": summary})
			if err != nil {
				return err
			}
		}
		return nil
	}}
	c.Flags().StringVar(&file, "file", "", "NDJSON file or -")
	c.Flags().IntVar(&batch, "batch-size", 200, "items per request")
	c.Flags().BoolVar(&stage, "stage-only", false, "stage without committing")
	c.Flags().BoolVar(&checkpoint, "checkpoint", false, "checkpoint staged items")
	c.Flags().StringVar(&summary, "summary", "", "summary")
	c.Flags().Uint64Var(&expected, "expected-rev", 0, "expected overlay revision")
	return c
}
func importFailure(cmd *cobra.Command, stage bool, imported int, err error) error {
	if stage {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "import stopped after %d items; run erya overlay discard-working <id> to clean staged work\n", imported)
	}
	return err
}
