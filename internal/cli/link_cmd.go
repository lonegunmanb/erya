package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/spf13/cobra"
)

type modifyLinkRequest struct {
	Predicate           string `json:"predicate"`
	EvidenceOriginSpace string `json:"evidence_origin_space"`
	EvidenceClaimID     string `json:"evidence_claim_id"`
}

type reviewLinkRequest struct {
	Side            domain.PeerReviewSide `json:"side"`
	ExpectedVersion uint64                `json:"expected_version"`
	Approve         bool                  `json:"approve"`
	Comment         string                `json:"comment"`
}

type revokeLinkRequest struct {
	Reason string `json:"reason"`
}

func newLinkCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("link", "Manage cross-space peer links")
	cmd.AddCommand(
		newLinkProposeCmd(rt),
		newLinkModifyCmd(rt),
		newLinkReviewCmd(rt),
		newLinkRevokeCmd(rt),
	)
	return cmd
}

func newLinkProposeCmd(rt *Runtime) *cobra.Command {
	var id, sourceSpace, sourceEntity, targetSpace, targetEntity string
	var predicate, evidenceSpace, evidenceClaim string
	cmd := &cobra.Command{
		Use:   "propose",
		Short: "Propose a cross-space peer link",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			req := domain.ProposePeerLinkReq{
				LinkID:              id,
				SourceSpacePath:     sourceSpace,
				SourceEntityID:      sourceEntity,
				TargetSpacePath:     targetSpace,
				TargetEntityID:      targetEntity,
				Predicate:           predicate,
				EvidenceOriginSpace: evidenceSpace,
				EvidenceClaimID:     evidenceClaim,
			}
			if err := validateProposeLinkReq(req); err != nil {
				return err
			}
			return runCatalogCommand(
				cmd, rt, http.MethodPost, "/api/v1/links", req, false,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf(
						"link %s proposed (accepted=%t epoch=%d)",
						escapeTextValue(id), resp.Accepted, resp.Epoch,
					)
				},
			)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&id, "id", "", "peer link identifier (required)")
	flags.StringVar(&sourceSpace, "source-space", "", "source space path (required)")
	flags.StringVar(&sourceEntity, "source-entity", "", "source entity id (required)")
	flags.StringVar(&targetSpace, "target-space", "", "target space path (required)")
	flags.StringVar(&targetEntity, "target-entity", "", "target entity id (required)")
	flags.StringVar(&predicate, "predicate", "", "link predicate (required)")
	flags.StringVar(&evidenceSpace, "evidence-space", "", "evidence origin space path (required)")
	flags.StringVar(&evidenceClaim, "evidence-claim", "", "evidence claim id (required)")
	return cmd
}

func validateProposeLinkReq(req domain.ProposePeerLinkReq) error {
	fields := []struct {
		name  string
		value string
	}{
		{"id", req.LinkID},
		{"source-space", req.SourceSpacePath},
		{"source-entity", req.SourceEntityID},
		{"target-space", req.TargetSpacePath},
		{"target-entity", req.TargetEntityID},
		{"predicate", req.Predicate},
		{"evidence-space", req.EvidenceOriginSpace},
		{"evidence-claim", req.EvidenceClaimID},
	}
	for _, field := range fields {
		if strings.TrimSpace(field.value) == "" {
			return usageError("--%s is required", field.name)
		}
	}
	return nil
}

func newLinkModifyCmd(rt *Runtime) *cobra.Command {
	var predicate, evidenceSpace, evidenceClaim string
	cmd := &cobra.Command{
		Use:   "modify <link-id>",
		Short: "Modify a pending peer link",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			linkID := args[0]
			if strings.TrimSpace(linkID) == "" {
				return usageError("link id must not be blank")
			}
			if strings.TrimSpace(predicate) == "" {
				return usageError("--predicate must not be blank")
			}
			if strings.TrimSpace(evidenceSpace) == "" {
				return usageError("--evidence-space must not be blank")
			}
			if strings.TrimSpace(evidenceClaim) == "" {
				return usageError("--evidence-claim must not be blank")
			}
			req := modifyLinkRequest{
				Predicate:           predicate,
				EvidenceOriginSpace: evidenceSpace,
				EvidenceClaimID:     evidenceClaim,
			}
			path := "/api/v1/links/" + url.PathEscape(linkID) + "/modify"
			return runCatalogCommand(
				cmd, rt, http.MethodPost, path, req, false,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf(
						"link %s modified (accepted=%t epoch=%d)",
						escapeTextValue(linkID), resp.Accepted, resp.Epoch,
					)
				},
			)
		},
	}
	cmd.Flags().StringVar(&predicate, "predicate", "", "link predicate (required)")
	cmd.Flags().StringVar(&evidenceSpace, "evidence-space", "", "evidence origin space path (required)")
	cmd.Flags().StringVar(&evidenceClaim, "evidence-claim", "", "evidence claim id (required)")
	return cmd
}

func newLinkReviewCmd(rt *Runtime) *cobra.Command {
	var sideRaw, comment string
	var expectedVersion uint64
	var approve, reject bool
	cmd := &cobra.Command{
		Use:   "review <link-id>",
		Short: "Approve or reject a peer link side",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			linkID := args[0]
			if strings.TrimSpace(linkID) == "" {
				return usageError("link id must not be blank")
			}
			side, err := parsePeerReviewSide(sideRaw)
			if err != nil {
				return err
			}
			if expectedVersion == 0 {
				return usageError("--expected-version must be positive")
			}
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
			req := reviewLinkRequest{
				Side:            side,
				ExpectedVersion: expectedVersion,
				Approve:         approve,
				Comment:         comment,
			}
			path := "/api/v1/links/" + url.PathEscape(linkID) + "/review"
			return runCatalogCommand(
				cmd, rt, http.MethodPost, path, req, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf(
						"link %s reviewed (accepted=%t epoch=%d)",
						escapeTextValue(linkID), resp.Accepted, resp.Epoch,
					)
				},
			)
		},
	}
	cmd.Flags().StringVar(&sideRaw, "side", "", "review side: SOURCE or TARGET (required)")
	cmd.Flags().Uint64Var(&expectedVersion, "expected-version", 0, "expected link version (required)")
	cmd.Flags().BoolVar(&approve, "approve", false, "approve the link side")
	cmd.Flags().BoolVar(&reject, "reject", false, "reject the link side")
	cmd.Flags().StringVar(&comment, "comment", "", "review comment (required)")
	return cmd
}

func parsePeerReviewSide(raw string) (domain.PeerReviewSide, error) {
	side := domain.PeerReviewSide(strings.ToUpper(strings.TrimSpace(raw)))
	switch side {
	case domain.PeerReviewSource, domain.PeerReviewTarget:
		return side, nil
	default:
		return "", usageError("invalid --side value %q", raw)
	}
}

func newLinkRevokeCmd(rt *Runtime) *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use:   "revoke <link-id>",
		Short: "Revoke a peer link",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			linkID := args[0]
			if strings.TrimSpace(linkID) == "" {
				return usageError("link id must not be blank")
			}
			if strings.TrimSpace(reason) == "" {
				return usageError("--reason must not be blank")
			}
			req := revokeLinkRequest{Reason: reason}
			path := "/api/v1/links/" + url.PathEscape(linkID) + "/revoke"
			return runCatalogCommand(
				cmd, rt, http.MethodPost, path, req, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf(
						"link %s revoked (accepted=%t epoch=%d)",
						escapeTextValue(linkID), resp.Accepted, resp.Epoch,
					)
				},
			)
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "revocation reason (required)")
	return cmd
}
