package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"

	"github.com/spf13/cobra"
)

func overlayPath(id, suffix string) string { return "/api/v1/overlays/" + url.PathEscape(id) + suffix }

func overlayDelegation(cmd *cobra.Command) map[string]string {
	value, _ := cmd.Flags().GetString("delegation-token")
	return delegationHeaders(value)
}

func overlayRequest(cmd *cobra.Command, rt *Runtime, method, path string, query url.Values, body any) (json.RawMessage, error) {
	client, err := rt.Client()
	if err != nil {
		return nil, err
	}
	status, raw, err := client.doRawWithHeaders(cmd.Context(), method, path, query, overlayDelegation(cmd), body, true)
	if err != nil {
		return nil, err
	}
	if status >= 200 && status < 300 {
		return raw, nil
	}
	if status == http.StatusConflict && rt.opts.JSON {
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && json.Valid(trimmed) {
			_, _ = cmd.OutOrStdout().Write(trimmed)
			_, _ = cmd.OutOrStdout().Write([]byte("\n"))
		}
	}
	return nil, decodeAPIError(status, raw, rt.opts.Token)
}

func newOverlayCmd(rt *Runtime) *cobra.Command {
	cmd := &cobra.Command{Use: "overlay", Short: "Manage overlays"}
	cmd.AddCommand(
		overlayCreateCmd(rt), overlayListCmd(rt), overlayShowCmd(rt), overlayDescribeCmd(rt),
		overlayCheckpointCmd(rt), overlayDiscardWorkingCmd(rt), overlayRevisionsCmd(rt), overlayDiffCmd(rt),
		overlayRollbackCmd(rt), overlayEvalCmd(rt), overlayGraphDiffCmd(rt), overlayEntityCmd(rt),
		overlaySubmitCmd(rt), overlayApplyCmd(rt), overlayDiscardCmd(rt), overlayCommentCmd(rt), overlayImportCmd(rt),
		overlayIngestCmd(rt), overlayIngestStatusCmd(rt), overlayIngestCancelCmd(rt),
	)
	return cmd
}

func overlayJSONRun(rt *Runtime, method, path string, query url.Values, body any) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		raw, err := overlayRequest(cmd, rt, method, path, query, body)
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			return nil
		}
		if rt.opts.JSON {
			return writeJSONOutput(cmd, json.RawMessage(raw))
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(raw))
		return nil
	}
}

func overlayDescription(cmd *cobra.Command, desc, descFile string) (string, error) {
	descChanged := cmd.Flags().Changed("desc")
	fileChanged := cmd.Flags().Changed("desc-file")
	if descChanged && fileChanged {
		return "", usageError("--desc and --desc-file are mutually exclusive")
	}
	if !fileChanged {
		return desc, nil
	}
	data, err := os.ReadFile(descFile) //nolint:gosec // The CLI description file path is explicitly supplied by the caller.
	if err != nil {
		return "", generalError(err, "failed to read description")
	}
	return string(data), nil
}

func overlayCreateCmd(rt *Runtime) *cobra.Command {
	var space, title, desc, descFile string
	c := &cobra.Command{Use: "create", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		description, err := overlayDescription(cmd, desc, descFile)
		if err != nil {
			return err
		}
		return overlayJSONRun(rt, http.MethodPost, "/api/v1/overlays", nil, map[string]any{
			"space_path":           space,
			"title":                title,
			"description_markdown": description,
		})(cmd, nil)
	}}
	c.Flags().StringVar(&space, "space", "", "space path")
	c.Flags().StringVar(&title, "title", "", "title")
	c.Flags().StringVar(&desc, "desc", "", "description")
	c.Flags().StringVar(&descFile, "desc-file", "", "description file")
	_ = c.MarkFlagRequired("space")
	_ = c.MarkFlagRequired("title")
	return c
}

func overlayListCmd(rt *Runtime) *cobra.Command {
	var space, status string
	c := &cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		q := url.Values{}
		if space != "" {
			q.Set("space_path", space)
		}
		if status != "" {
			q.Set("status", status)
		}
		return overlayJSONRun(rt, http.MethodGet, "/api/v1/overlays", q, nil)(cmd, nil)
	}}
	c.Flags().StringVar(&space, "space", "", "space")
	c.Flags().StringVar(&status, "status", "", "status")
	return c
}

func overlayShowCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{Use: "show <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		return overlayJSONRun(rt, http.MethodGet, overlayPath(a[0], ""), nil, nil)(cmd, a)
	}}
}

func overlayDescribeCmd(rt *Runtime) *cobra.Command {
	var version uint64
	var desc, descFile string
	c := &cobra.Command{Use: "describe <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		description, err := overlayDescription(cmd, desc, descFile)
		if err != nil {
			return err
		}
		return overlayJSONRun(rt, http.MethodPatch, overlayPath(a[0], "/description"), nil, map[string]any{
			"expected_description_version": version,
			"description_markdown":         description,
		})(cmd, a)
	}}
	c.Flags().Uint64Var(&version, "expected-version", 0, "expected description version")
	c.Flags().StringVar(&desc, "desc", "", "description")
	c.Flags().StringVar(&descFile, "desc-file", "", "description file")
	_ = c.MarkFlagRequired("expected-version")
	return c
}

func expectedRevFlag(c *cobra.Command, p *uint64) {
	c.Flags().Uint64Var(p, "expected-rev", 0, "expected overlay revision")
}

func requireExpectedRev(cmd *cobra.Command) error {
	if !cmd.Flags().Changed("expected-rev") {
		return usageError("--expected-rev is required")
	}
	return nil
}

func overlayCheckpointCmd(rt *Runtime) *cobra.Command {
	var rev uint64
	var summary string
	c := &cobra.Command{Use: "checkpoint <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		if err := requireExpectedRev(cmd); err != nil {
			return err
		}
		return overlayJSONRun(rt, http.MethodPost, overlayPath(a[0], "/checkpoint"), nil, map[string]any{
			"expected_overlay_rev": rev,
			"summary":              summary,
		})(cmd, a)
	}}
	expectedRevFlag(c, &rev)
	c.Flags().StringVar(&summary, "summary", "", "summary")
	return c
}

func overlayDiscardWorkingCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{Use: "discard-working <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		return overlayJSONRun(rt, http.MethodDelete, overlayPath(a[0], "/working"), nil, nil)(cmd, a)
	}}
}

func overlayRevisionsCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{Use: "revisions <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		return overlayJSONRun(rt, http.MethodGet, overlayPath(a[0], "/revisions"), nil, nil)(cmd, a)
	}}
}

func overlayDiffCmd(rt *Runtime) *cobra.Command {
	var from, to uint64
	c := &cobra.Command{Use: "diff <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		if !cmd.Flags().Changed("from") || from == 0 {
			return usageError("--from is required")
		}
		if !cmd.Flags().Changed("to") || to == 0 {
			return usageError("--to is required")
		}
		q := url.Values{"from_rev": {strconv.FormatUint(from, 10)}, "to_rev": {strconv.FormatUint(to, 10)}}
		return overlayJSONRun(rt, http.MethodGet, overlayPath(a[0], "/diff"), q, nil)(cmd, a)
	}}
	c.Flags().Uint64Var(&from, "from", 0, "from revision")
	c.Flags().Uint64Var(&to, "to", 0, "to revision")
	return c
}

func overlayRollbackCmd(rt *Runtime) *cobra.Command {
	var rev, to uint64
	var summary string
	c := &cobra.Command{Use: "rollback <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		if !cmd.Flags().Changed("to") || to == 0 {
			return usageError("--to is required")
		}
		if err := requireExpectedRev(cmd); err != nil {
			return err
		}
		return overlayJSONRun(rt, http.MethodPost, overlayPath(a[0], "/rollback"), nil, map[string]any{
			"target_rev":           to,
			"expected_overlay_rev": rev,
			"summary":              summary,
		})(cmd, a)
	}}
	c.Flags().Uint64Var(&to, "to", 0, "target revision")
	expectedRevFlag(c, &rev)
	c.Flags().StringVar(&summary, "summary", "", "summary")
	return c
}

func overlayEvalCmd(rt *Runtime) *cobra.Command {
	var rev uint64
	var working bool
	var maxCreatedFacts int
	c := &cobra.Command{Use: "eval <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		body := map[string]any{}
		if cmd.Flags().Changed("rev") {
			body["rev"] = rev
		}
		if cmd.Flags().Changed("include-working") {
			body["include_working"] = working
		}
		if cmd.Flags().Changed("max-created-facts") {
			if maxCreatedFacts < 0 {
				return usageError("--max-created-facts must be non-negative")
			}
			body["max_created_facts"] = maxCreatedFacts
		}
		return overlayJSONRun(rt, http.MethodPost, overlayPath(a[0], "/eval"), nil, body)(cmd, a)
	}}
	c.Flags().Uint64Var(&rev, "rev", 0, "revision")
	c.Flags().BoolVar(&working, "include-working", false, "include working")
	c.Flags().IntVar(&maxCreatedFacts, "max-created-facts", 0, "maximum created facts")
	return c
}

func overlayGraphDiffCmd(rt *Runtime) *cobra.Command {
	var rev uint64
	var working bool
	var center string
	var maxNodes int
	var diffOnly bool
	c := &cobra.Command{Use: "graph-diff <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		if maxNodes <= 0 {
			return usageError("--max-nodes must be positive")
		}
		q := url.Values{
			"diff_only": {strconv.FormatBool(diffOnly)},
			"max_nodes": {strconv.Itoa(maxNodes)},
		}
		if rev != 0 {
			q.Set("rev", strconv.FormatUint(rev, 10))
		}
		if working {
			q.Set("include_working", "true")
		}
		if center != "" {
			q.Set("center_entity_id", center)
		}
		return overlayJSONRun(rt, http.MethodGet, overlayPath(a[0], "/graph-diff"), q, nil)(cmd, a)
	}}
	c.Flags().Uint64Var(&rev, "rev", 0, "revision")
	c.Flags().BoolVar(&working, "include-working", false, "include working")
	c.Flags().StringVar(&center, "center-entity", "", "center entity")
	c.Flags().BoolVar(&diffOnly, "diff-only", true, "diff only")
	c.Flags().IntVar(&maxNodes, "max-nodes", 200, "max nodes")
	return c
}

func overlayEntityCmd(rt *Runtime) *cobra.Command {
	var rev uint64
	var working bool
	c := &cobra.Command{Use: "entity <overlay-id> <entity-id>", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, a []string) error {
		q := url.Values{}
		if rev != 0 {
			q.Set("rev", strconv.FormatUint(rev, 10))
		}
		if working {
			q.Set("include_working", "true")
		}
		return overlayJSONRun(rt, http.MethodGet, overlayPath(a[0], "/entities/"+url.PathEscape(a[1])), q, nil)(cmd, a)
	}}
	c.Flags().Uint64Var(&rev, "rev", 0, "revision")
	c.Flags().BoolVar(&working, "include-working", false, "include working")
	return c
}

func overlaySubmitCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{Use: "submit <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		return overlayJSONRun(rt, http.MethodPost, overlayPath(a[0], "/submit-review"), nil, map[string]any{})(cmd, a)
	}}
}

func overlayApplyCmd(rt *Runtime) *cobra.Command {
	var rev uint64
	var op, summary string
	c := &cobra.Command{Use: "apply <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		if err := requireExpectedRev(cmd); err != nil {
			return err
		}
		body := map[string]any{"expected_overlay_rev": rev}
		if op != "" {
			body["operation_id"] = op
		}
		if summary != "" {
			body["apply_summary"] = summary
		}
		return overlayJSONRun(rt, http.MethodPost, overlayPath(a[0], "/apply"), nil, body)(cmd, a)
	}}
	expectedRevFlag(c, &rev)
	c.Flags().StringVar(&op, "operation-id", "", "operation id")
	c.Flags().StringVar(&summary, "summary", "", "summary")
	return c
}

func overlayDiscardCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{Use: "discard <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		return overlayJSONRun(rt, http.MethodPost, overlayPath(a[0], "/discard"), nil, nil)(cmd, a)
	}}
}

func overlayCommentCmd(rt *Runtime) *cobra.Command {
	root := &cobra.Command{Use: "comment", Short: "Manage overlay comments"}
	root.AddCommand(&cobra.Command{Use: "list <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		return overlayJSONRun(rt, http.MethodGet, overlayPath(a[0], "/comments"), nil, nil)(cmd, a)
	}})
	var body, anchor, reply string
	add := &cobra.Command{Use: "add <overlay-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		payload := map[string]any{"body": body}
		if anchor != "" {
			payload["anchor_ref"] = anchor
		}
		if reply != "" {
			payload["parent_comment_id"] = reply
		}
		return overlayJSONRun(rt, http.MethodPost, overlayPath(a[0], "/comments"), nil, payload)(cmd, a)
	}}
	add.Flags().StringVar(&body, "body", "", "body")
	add.Flags().StringVar(&anchor, "anchor", "", "anchor")
	add.Flags().StringVar(&reply, "reply-to", "", "reply")
	_ = add.MarkFlagRequired("body")
	var resolved bool
	resolve := &cobra.Command{Use: "resolve <overlay-id> <comment-id>", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, a []string) error {
		return overlayJSONRun(rt, http.MethodPost, overlayPath(a[0], "/comments/"+url.PathEscape(a[1])+"/resolve"), nil, map[string]any{"resolved": resolved})(cmd, a)
	}}
	resolve.Flags().BoolVar(&resolved, "resolved", true, "resolved")
	root.AddCommand(add, resolve)
	return root
}
