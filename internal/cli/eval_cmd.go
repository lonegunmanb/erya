package cli

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/spf13/cobra"
)

type evalResponse struct {
	domain.UnionEvalResult
	CostMetrics *server.EvalCostMetrics `json:"cost_metrics,omitempty"`
}

type evalWireRequest struct {
	Mode            domain.ScopeMode  `json:"mode"`
	ViewerSpacePath string            `json:"viewer_space_path"`
	RootEntityIDs   []string          `json:"root_entity_ids"`
	CaseID          string            `json:"case_id,omitempty"`
	Budget          domain.EvalBudget `json:"budget,omitempty"`
}

type evalRevalidateResponse struct {
	Verdict domain.RevalidationVerdict `json:"verdict"`
	Valid   bool                       `json:"valid"`
}

type evalFlags struct {
	mode            string
	space           string
	roots           []string
	maxHops         int
	maxEntities     int
	maxFacts        int
	maxRows         int
	caseID          string
	allowIncomplete bool
}

func newEvalCmd(rt *Runtime) *cobra.Command {
	flags := &evalFlags{}
	cmd := &cobra.Command{
		Use:   "eval",
		Short: "Run a v2 union evaluation",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runEval(cmd, rt, flags)
		},
	}
	registerEvalFlags(cmd, flags)
	cmd.AddCommand(newEvalRevalidateCmd(rt))
	return cmd
}

func registerEvalFlags(cmd *cobra.Command, flags *evalFlags) {
	f := cmd.Flags()
	f.StringVar(&flags.mode, "mode", string(domain.ScopeModeRoots), "scope mode: ROOTS or DIRECTORY")
	f.StringVar(&flags.space, "space", "", "viewer space path (required)")
	f.StringArrayVar(&flags.roots, "root", nil, "root entity id (repeatable, required for ROOTS)")
	f.IntVar(&flags.maxHops, "max-hops", domain.DefaultExpandHops, "maximum expansion hops (0 disables expansion)")
	f.IntVar(&flags.maxEntities, "max-entities", 0, "maximum visited entities")
	f.IntVar(&flags.maxFacts, "max-facts", 0, "maximum facts read")
	f.IntVar(&flags.maxRows, "max-rows", 0, "maximum rows scanned")
	f.StringVar(&flags.caseID, "case", "", "case id for the evaluation")
	_ = f.MarkDeprecated("case", "use 'erya overlay' instead")
	f.SetOutput(io.Discard)
	f.BoolVar(&flags.allowIncomplete, "allow-incomplete", false, "exit 0 on INCOMPLETE_BUDGET_EXCEEDED")
}

func buildEvalScopeRequest(cmd *cobra.Command, flags *evalFlags) (evalWireRequest, error) {
	mode := domain.ScopeMode(strings.ToUpper(strings.TrimSpace(flags.mode)))
	if mode != domain.ScopeModeRoots && mode != domain.ScopeModeDirectory {
		return evalWireRequest{}, usageError("invalid --mode value %q", flags.mode)
	}
	if strings.TrimSpace(flags.space) == "" {
		return evalWireRequest{}, usageError("--space is required")
	}
	if mode == domain.ScopeModeRoots && len(flags.roots) == 0 {
		return evalWireRequest{}, usageError("--root is required for ROOTS mode")
	}
	for _, root := range flags.roots {
		if strings.TrimSpace(root) == "" {
			return evalWireRequest{}, usageError("--root entries must not be blank")
		}
	}
	if cmd.Flags().Changed("max-hops") && flags.maxHops < 0 {
		return evalWireRequest{}, usageError("--max-hops must be non-negative")
	}
	for _, item := range []struct {
		name  string
		value int
	}{
		{"max-entities", flags.maxEntities},
		{"max-facts", flags.maxFacts},
		{"max-rows", flags.maxRows},
	} {
		if item.value < 0 {
			return evalWireRequest{}, usageError("--%s must be non-negative", item.name)
		}
	}
	roots := flags.roots
	if roots == nil {
		roots = []string{}
	}
	req := evalWireRequest{
		Mode:            mode,
		ViewerSpacePath: flags.space,
		RootEntityIDs:   roots,
		CaseID:          flags.caseID,
		Budget: domain.EvalBudget{
			MaxVisitedEntities: flags.maxEntities,
			MaxFactsRead:       flags.maxFacts,
			MaxRowsScanned:     flags.maxRows,
		},
	}
	if cmd.Flags().Changed("max-hops") {
		hops := flags.maxHops
		req.Budget.MaxHops = &hops
	}
	return req, nil
}

func runEval(cmd *cobra.Command, rt *Runtime, flags *evalFlags) error {
	req, err := buildEvalScopeRequest(cmd, flags)
	if err != nil {
		return err
	}
	client, err := rt.Client()
	if err != nil {
		return err
	}
	var resp evalResponse
	if err := client.DoJSON(cmd.Context(), http.MethodPost, "/api/v1/eval", nil, req, &resp); err != nil {
		return err
	}
	return renderEvalResult(cmd, rt, resp, flags.allowIncomplete)
}

func renderEvalResult(cmd *cobra.Command, rt *Runtime, resp evalResponse, allowIncomplete bool) error {
	if resp.Status == domain.EvalIncompleteBudgetExceeded {
		if err := writeJSONOutput(cmd, resp); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(
			cmd.ErrOrStderr(),
			"evaluation incomplete (budget exceeded): %s\n",
			resp.RetryHint,
		); err != nil {
			return generalError(err, "failed to write diagnostic")
		}
		if allowIncomplete {
			return nil
		}
		return &CLIError{Code: ExitIncomplete, Message: "evaluation incomplete (budget exceeded)"}
	}
	if rt.opts.JSON {
		return writeJSONOutput(cmd, resp)
	}
	return writeEvalText(cmd, resp)
}

func writeEvalText(cmd *cobra.Command, resp evalResponse) error {
	out := cmd.OutOrStdout()
	switch resp.Status {
	case domain.EvalDelegatedToNib:
		if _, err := fmt.Fprintf(out, "DELEGATED_TO_NIB (task=%s)\n", resp.DelegationTaskID); err != nil {
			return generalError(err, "failed to write output")
		}
		return nil
	default:
		rowsRead := 0
		if resp.CostMetrics != nil {
			rowsRead = resp.CostMetrics.RowsRead
		}
		if _, err := fmt.Fprintf(
			out,
			"%s (publishable=%t roots=%d expand_hops=%d rows_read=%d)\n",
			resp.Status,
			resp.Publishable,
			len(resp.Manifest.RootEntityIDs),
			resp.Manifest.ExpandHops,
			rowsRead,
		); err != nil {
			return generalError(err, "failed to write output")
		}
		return nil
	}
}

func newEvalRevalidateCmd(rt *Runtime) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "revalidate",
		Short: "Revalidate an asynchronous evaluation result",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(file) == "" {
				return usageError("--file is required")
			}
			raw, err := readJSONObjectRaw(file, cmd.InOrStdin())
			if err != nil {
				return err
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp evalRevalidateResponse
			if err := client.DoJSON(
				cmd.Context(), http.MethodPost, "/api/v1/eval/revalidate", nil, raw, &resp,
			); err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeJSONOutput(cmd, resp)
			}
			if _, err := fmt.Fprintf(
				cmd.OutOrStdout(), "%s (valid=%t)\n", resp.Verdict, resp.Valid,
			); err != nil {
				return generalError(err, "failed to write output")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "path to revalidation request JSON, or - for stdin")
	return cmd
}
