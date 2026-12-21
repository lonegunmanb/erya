package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/spf13/cobra"
)

const (
	spaceMutationsPath   = "/api/v1/spaces/mutations"
	spaceReviewPathBase  = "/api/v1/spaces/pending/"
	spaceRollbackBotPath = "/api/v1/spaces/rollback-bot"
	spaceQueryPath       = "/api/v1/spaces/query"
	spaceHoistPath       = "/api/v1/spaces/hoist"
)

type spaceMutationRequest struct {
	SpacePath            string               `json:"space_path"`
	ViaSymlinkLinkID     string               `json:"via_symlink_link_id,omitempty"`
	ExpectedSymlinkEpoch uint64               `json:"expected_symlink_epoch,omitempty"`
	Summary              string               `json:"summary"`
	Mutation             domain.WriteMutation `json:"mutation"`
}

type reviewPendingRequest struct {
	SpacePath string `json:"space_path"`
	Approve   bool   `json:"approve"`
	Comment   string `json:"comment"`
}

type rollbackBotRequest struct {
	SpacePath string                `json:"space_path"`
	Req       domain.BotRollbackReq `json:"req"`
}

type spaceQueryRequest struct {
	SpacePath     string             `json:"space_path"`
	Kind          space.QueryKind    `json:"kind"`
	CaseID        string             `json:"case_id,omitempty"`
	EvalOpts      domain.EvalOptions `json:"eval_opts,omitempty"`
	FromRevID     uint64             `json:"from_rev_id,omitempty"`
	ToRevID       uint64             `json:"to_rev_id,omitempty"`
	CandidateRule *domain.RuleDef    `json:"candidate_rule,omitempty"`
	MaskAfterSeq  uint64             `json:"mask_after_seq,omitempty"`
}

type hoistRequest struct {
	ChildSpacePath    string                `json:"child_space_path"`
	AncestorSpacePath string                `json:"ancestor_space_path"`
	OpID              string                `json:"op_id"`
	Hoist             domain.HoistEntityReq `json:"hoist"`
}

func newSpaceCmd(rt *Runtime) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "space",
		Short: "Manage spaces: mutations, review, rollback, queries and hoisting",
	}
	cmd.AddCommand(
		newSpaceMutateCmd(rt),
		newSpaceReviewCmd(rt),
		newSpaceRollbackBotCmd(rt),
		newSpaceQueryCmd(rt),
		newSpaceHoistCmd(rt),
	)
	return cmd
}

func newSpaceMutateCmd(rt *Runtime) *cobra.Command {
	var summary, file, viaSymlink string
	var expectedEpoch uint64
	cmd := &cobra.Command{
		Use:   "mutate <space-path>",
		Short: "Apply a mutation to a space",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(summary) == "" {
				return usageError("--summary must not be blank")
			}
			if file == "" {
				return usageError("--file is required")
			}
			var mutation domain.WriteMutation
			if err := readJSONPayload(file, cmd.InOrStdin(), &mutation); err != nil {
				return err
			}
			req := spaceMutationRequest{
				SpacePath:            args[0],
				ViaSymlinkLinkID:     viaSymlink,
				ExpectedSymlinkEpoch: expectedEpoch,
				Summary:              summary,
				Mutation:             mutation,
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp space.ApplyMutationResp
			if err := client.DoJSON(cmd.Context(), http.MethodPost, spaceMutationsPath, nil, req, &resp); err != nil {
				return err
			}
			if err := ensureAccepted(resp.Accepted, resp.ErrorCode); err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeJSONOutput(cmd, resp)
			}
			return writeApplyOutcome(cmd.OutOrStdout(), resp.Result)
		},
	}
	cmd.Flags().StringVar(&summary, "summary", "", "mutation summary (required)")
	cmd.Flags().StringVar(&file, "file", "", "path to WriteMutation JSON, or - for stdin (required)")
	cmd.Flags().StringVar(&viaSymlink, "via-symlink", "", "symlink link id for write-through")
	cmd.Flags().Uint64Var(&expectedEpoch, "expected-epoch", 0, "expected symlink epoch")
	return cmd
}

func newSpaceReviewCmd(rt *Runtime) *cobra.Command {
	var approve, reject bool
	var comment string
	cmd := &cobra.Command{
		Use:   "review <space-path> <pending-id>",
		Short: "Approve or reject a pending revision",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			approveSet := cmd.Flags().Changed("approve")
			rejectSet := cmd.Flags().Changed("reject")
			if approveSet && rejectSet {
				return usageError("--approve and --reject are mutually exclusive")
			}
			if !approveSet && !rejectSet {
				return usageError("exactly one of --approve or --reject is required")
			}
			if (approveSet && !approve) || (rejectSet && !reject) {
				return usageError("the review decision flag must be true")
			}
			if strings.TrimSpace(comment) == "" {
				return usageError("--comment must not be blank")
			}
			req := reviewPendingRequest{SpacePath: args[0], Approve: approve, Comment: comment}
			path := spaceReviewPathBase + url.PathEscape(args[1]) + "/review"
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp space.ReviewPendingResp
			if err := client.DoJSON(cmd.Context(), http.MethodPost, path, nil, req, &resp); err != nil {
				return err
			}
			if err := ensureAccepted(resp.Accepted, resp.ErrorCode); err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeJSONOutput(cmd, resp)
			}
			return writeApplyOutcome(cmd.OutOrStdout(), resp.Result)
		},
	}
	cmd.Flags().BoolVar(&approve, "approve", false, "approve the pending revision")
	cmd.Flags().BoolVar(&reject, "reject", false, "reject the pending revision")
	cmd.Flags().StringVar(&comment, "comment", "", "review comment (required)")
	return cmd
}

func newSpaceRollbackBotCmd(rt *Runtime) *cobra.Command {
	var agent, reason, batch string
	var fromRev, toRev uint64
	var includeHumanApproved bool
	cmd := &cobra.Command{
		Use:   "rollback-bot <space-path>",
		Short: "Roll back bot-authored revisions",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			agentID := strings.TrimSpace(agent)
			if agentID == "" {
				return usageError("--agent is required")
			}
			if strings.TrimSpace(reason) == "" {
				return usageError("--reason must not be blank")
			}
			req := rollbackBotRequest{
				SpacePath: args[0],
				Req: domain.BotRollbackReq{
					AgentIdentity:        agentID,
					BatchID:              batch,
					FromRevID:            fromRev,
					ToRevID:              toRev,
					Reason:               reason,
					IncludeHumanApproved: includeHumanApproved,
				},
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp space.RollbackBotResp
			if err := client.DoJSON(cmd.Context(), http.MethodPost, spaceRollbackBotPath, nil, req, &resp); err != nil {
				return err
			}
			if err := ensureAccepted(resp.Accepted, resp.ErrorCode); err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeJSONOutput(cmd, resp)
			}
			return writeRollbackOutcome(cmd.OutOrStdout(), resp.Result)
		},
	}
	cmd.Flags().StringVar(&agent, "agent", "", "agent identity to roll back (required)")
	cmd.Flags().StringVar(&reason, "reason", "", "rollback reason (required)")
	cmd.Flags().StringVar(&batch, "batch", "", "batch id to roll back")
	cmd.Flags().Uint64Var(&fromRev, "from-rev", 0, "first revision id in rollback range")
	cmd.Flags().Uint64Var(&toRev, "to-rev", 0, "last revision id in rollback range")
	cmd.Flags().BoolVar(&includeHumanApproved, "include-human-approved", false, "include human-approved bot revisions")
	return cmd
}

func newSpaceQueryCmd(rt *Runtime) *cobra.Command {
	var kind, caseID, ruleFile string
	var asOfSeq, fromRev, toRev, maskAfterSeq uint64
	cmd := &cobra.Command{
		Use:   "query <space-path>",
		Short: "Query a space snapshot, diff, replay report or raw state",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			queryKind, err := parseQueryKind(kind)
			if err != nil {
				return err
			}
			if queryKind == space.QueryReplayRule && ruleFile == "" {
				return usageError("--rule-file is required for REPLAY_RULE")
			}
			if queryKind == space.QueryRevisionDiff && toRev == 0 {
				return usageError("--to-rev must be positive for REVISION_DIFF")
			}
			req := spaceQueryRequest{
				SpacePath:    args[0],
				Kind:         queryKind,
				CaseID:       caseID,
				EvalOpts:     domain.EvalOptions{AsOfSeq: asOfSeq},
				FromRevID:    fromRev,
				ToRevID:      toRev,
				MaskAfterSeq: maskAfterSeq,
			}
			if ruleFile != "" {
				var rule domain.RuleDef
				if err := readJSONPayload(ruleFile, cmd.InOrStdin(), &rule); err != nil {
					return err
				}
				req.CandidateRule = &rule
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp space.QuerySpaceResp
			if err := client.DoJSON(cmd.Context(), http.MethodPost, spaceQueryPath, nil, req, &resp); err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeJSONOutput(cmd, resp)
			}
			return writeQueryOutcome(cmd.OutOrStdout(), queryKind, resp)
		},
	}
	cmd.Flags().StringVar(&kind, "kind", string(space.QueryEvalSnapshot),
		"query kind: EVAL_SNAPSHOT, REVISION_DIFF, REPLAY_RULE, RAW_STATE")
	cmd.Flags().StringVar(&caseID, "case", "", "case id for the query")
	cmd.Flags().Uint64Var(&asOfSeq, "as-of-seq", 0, "evaluate the snapshot as of journal sequence")
	cmd.Flags().Uint64Var(&fromRev, "from-rev", 0, "first revision id for REVISION_DIFF")
	cmd.Flags().Uint64Var(&toRev, "to-rev", 0, "last revision id for REVISION_DIFF")
	cmd.Flags().Uint64Var(&maskAfterSeq, "mask-after-seq", 0, "mask journal events after sequence")
	cmd.Flags().StringVar(&ruleFile, "rule-file", "", "path to candidate RuleDef JSON, or - for stdin")
	return cmd
}

func newSpaceHoistCmd(rt *Runtime) *cobra.Command {
	var child, ancestor, opID, file string
	cmd := &cobra.Command{
		Use:   "hoist",
		Short: "Hoist an entity to an ancestor space",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			trimmedOpID := strings.TrimSpace(opID)
			if strings.TrimSpace(child) == "" {
				return usageError("--child is required")
			}
			if strings.TrimSpace(ancestor) == "" {
				return usageError("--ancestor is required")
			}
			if trimmedOpID == "" {
				return usageError("--op-id must not be blank")
			}
			if file == "" {
				return usageError("--file is required")
			}
			var hoist domain.HoistEntityReq
			if err := readJSONPayload(file, cmd.InOrStdin(), &hoist); err != nil {
				return err
			}
			req := hoistRequest{
				ChildSpacePath:    child,
				AncestorSpacePath: ancestor,
				OpID:              trimmedOpID,
				Hoist:             hoist,
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp space.ApplyMutationResp
			if err := client.DoJSON(cmd.Context(), http.MethodPost, spaceHoistPath, nil, req, &resp); err != nil {
				return err
			}
			if err := ensureAccepted(resp.Accepted, resp.ErrorCode); err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeJSONOutput(cmd, resp)
			}
			return writeApplyOutcome(cmd.OutOrStdout(), resp.Result)
		},
	}
	cmd.Flags().StringVar(&child, "child", "", "child space path (required)")
	cmd.Flags().StringVar(&ancestor, "ancestor", "", "ancestor space path (required)")
	cmd.Flags().StringVar(&opID, "op-id", "", "hoist operation id (required)")
	cmd.Flags().StringVar(&file, "file", "", "path to HoistEntityReq JSON, or - for stdin (required)")
	return cmd
}

func parseQueryKind(raw string) (space.QueryKind, error) {
	normalized := space.QueryKind(strings.ToUpper(strings.TrimSpace(raw)))
	switch normalized {
	case space.QueryEvalSnapshot, space.QueryRevisionDiff, space.QueryReplayRule, space.QueryRawState:
		return normalized, nil
	default:
		return "", usageError("invalid --kind value")
	}
}

func ensureAccepted(accepted bool, errorCode string) error {
	if accepted {
		return nil
	}
	if errorCode == "" {
		return generalError(nil, "command rejected by server")
	}
	return &CLIError{Code: ExitGeneral, APICode: errorCode, Message: "command rejected by server"}
}

func writeJSONOutput(cmd *cobra.Command, value any) error {
	if err := WriteJSON(cmd.OutOrStdout(), value); err != nil {
		return generalError(err, "failed to write output")
	}
	return nil
}

func writeApplyOutcome(w io.Writer, result domain.ApplyResult) error {
	var line string
	switch result.Outcome {
	case domain.OutcomeCommitted:
		revID := uint64(0)
		if result.Revision != nil {
			revID = result.Revision.RevID
		}
		line = fmt.Sprintf("COMMITTED (rev=%d)", revID)
	case domain.OutcomeQueuedForReview:
		pendingID := ""
		if result.Pending != nil {
			pendingID = result.Pending.ID
		}
		line = fmt.Sprintf("QUEUED_FOR_REVIEW (pending_id=%s)", pendingID)
	default:
		line = string(result.Outcome)
	}
	if _, err := fmt.Fprintln(w, line); err != nil {
		return generalError(err, "failed to write output")
	}
	return nil
}

func writeRollbackOutcome(w io.Writer, result domain.BotRollbackResult) error {
	revID := uint64(0)
	if result.RollbackRevision != nil {
		revID = result.RollbackRevision.RevID
	}
	if _, err := fmt.Fprintf(
		w,
		"ROLLBACK (rev=%d rolled_back=%d skipped_approved=%d tombstoned=%d)\n",
		revID,
		len(result.RolledBackRevIDs),
		len(result.SkippedApprovedIDs),
		result.TombstoneCount,
	); err != nil {
		return generalError(err, "failed to write output")
	}
	return nil
}

func writeQueryOutcome(w io.Writer, kind space.QueryKind, resp space.QuerySpaceResp) error {
	switch {
	case resp.Snapshot != nil:
		rows := make([][]string, 0, len(resp.Snapshot.OrderedFacts))
		for _, fact := range resp.Snapshot.OrderedFacts {
			rows = append(rows, []string{
				fact.Predicate,
				strings.Join(fact.Args, ","),
				string(fact.Status),
			})
		}
		if err := WriteTable(w, []string{"PREDICATE", "ARGS", "STATUS"}, rows); err != nil {
			return generalError(err, "failed to write output")
		}
		return nil
	case resp.Diff != nil:
		return writeRevisionDiffOutcome(w, resp.Diff)
	case resp.ReplayReport != nil:
		return writeReplayReportOutcome(w, resp.ReplayReport)
	case resp.State != nil:
		if _, err := fmt.Fprintf(
			w,
			"RAW_STATE (space=%s revisions=%d pending=%d)\n",
			resp.State.SpacePath,
			len(resp.State.Revisions),
			len(resp.State.PendingQueue),
		); err != nil {
			return generalError(err, "failed to write output")
		}
		return nil
	default:
		if _, err := fmt.Fprintln(w, kind); err != nil {
			return generalError(err, "failed to write output")
		}
		return nil
	}
}

func writeRevisionDiffOutcome(w io.Writer, diff *domain.RevisionDiff) error {
	if _, err := fmt.Fprintf(
		w,
		"REVISION_DIFF (from_rev=%d to_rev=%d changes=%d)\n",
		diff.FromRevID,
		diff.ToRevID,
		len(diff.Changes),
	); err != nil {
		return generalError(err, "failed to write output")
	}
	rows := make([][]string, 0, len(diff.Changes))
	for _, change := range diff.Changes {
		rows = append(rows, []string{
			change.FactKey,
			string(change.BeforeStatus),
			string(change.AfterStatus),
			strings.Join(change.AddedRoots, ","),
			strings.Join(change.RemovedRoots, ","),
		})
	}
	if err := WriteTable(
		w,
		[]string{"FACT_KEY", "BEFORE", "AFTER", "ADDED_ROOTS", "REMOVED_ROOTS"},
		rows,
	); err != nil {
		return generalError(err, "failed to write output")
	}
	return nil
}

func writeReplayReportOutcome(w io.Writer, report *domain.ReplayReport) error {
	if _, err := fmt.Fprintf(
		w,
		"REPLAY_RULE (mask_after_seq=%d baseline_facts=%d candidate_facts=%d rule_fires=%d newly_derived=%d)\n",
		report.MaskAfterSeq,
		report.BaselineFactCount,
		report.CandidateFactCount,
		report.RuleFireCount,
		len(report.NewlyDerivedFacts),
	); err != nil {
		return generalError(err, "failed to write output")
	}
	rows := make([][]string, 0, len(report.NewlyDerivedFacts))
	for _, fact := range report.NewlyDerivedFacts {
		rows = append(rows, []string{fact})
	}
	if err := WriteTable(w, []string{"NEWLY_DERIVED_FACT"}, rows); err != nil {
		return generalError(err, "failed to write output")
	}
	return nil
}
