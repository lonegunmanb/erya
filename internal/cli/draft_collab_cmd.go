package cli

import (
	"encoding/json"
	"strings"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/spf13/cobra"
)

// extendDraftCollabCmd attaches Slice 065 collaborative draft subcommands
// (get --by-id, put --expected-rev, patch, delete --expected-rev, publish)
// onto the existing `erya draft` group without modifying wiki_cmd.go.
func extendDraftCollabCmd(cmd *cobra.Command, rt *Runtime) *cobra.Command {
	for _, sub := range cmd.Commands() {
		switch sub.Name() {
		case "get":
			decorateDraftGetCmd(sub, rt)
		case "put":
			decorateDraftPutCmd(sub, rt)
		case "rm":
			decorateDraftRmCmd(sub, rt)
		}
	}
	cmd.AddCommand(
		newDraftPatchCmd(rt),
		newDraftDeleteCmd(rt),
		newDraftPublishCmd(rt),
	)
	return cmd
}

func isDraftIDArg(arg string) bool {
	return strings.HasPrefix(arg, "drf_") ||
		strings.HasPrefix(arg, "draft:") ||
		strings.HasPrefix(arg, "draft_") ||
		strings.HasPrefix(arg, "draft-")
}

func decorateDraftGetCmd(cmd *cobra.Command, rt *Runtime) {
	origRunE := cmd.RunE
	var byID bool
	var delegationToken string
	cmd.Flags().BoolVar(&byID, "by-id", false, "treat argument as draft_id instead of entity_id")
	cmd.Flags().StringVar(&delegationToken, "delegation-token", "", "personal delegation credential token for agent access")
	cmd.RunE = func(c *cobra.Command, args []string) error {
		id := strings.TrimSpace(args[0])
		if id == "" {
			return usageError("draft or entity id must not be blank")
		}
		if !byID && !isDraftIDArg(id) && strings.TrimSpace(delegationToken) == "" {
			return origRunE(c, args)
		}
		client, err := rt.Client()
		if err != nil {
			return err
		}
		if byID || isDraftIDArg(id) {
			resp, err := client.GetDraftByID(c.Context(), id, delegationToken)
			if err != nil {
				return err
			}
			return writeJSONOutput(c, resp)
		}
		resp, err := client.GetDraftByEntity(c.Context(), id, delegationToken)
		if err != nil {
			return err
		}
		return writeJSONOutput(c, resp)
	}
}

func decorateDraftPutCmd(cmd *cobra.Command, rt *Runtime) {
	var expectedRev uint64
	var byID bool
	var operationID, delegationToken string
	cmd.Flags().Uint64Var(&expectedRev, "expected-rev", 0, "optimistic-lock expected draft revision (defaults to 0 for initial creation)")
	cmd.Flags().BoolVar(&byID, "by-id", false, "treat argument as draft_id instead of entity_id")
	cmd.Flags().StringVar(&operationID, "operation-id", "", "idempotency operation id")
	cmd.Flags().StringVar(&delegationToken, "delegation-token", "", "personal delegation credential token for agent access")
	cmd.RunE = func(c *cobra.Command, args []string) error {
		id := strings.TrimSpace(args[0])
		if id == "" {
			return usageError("draft or entity id must not be blank")
		}
		filePath, _ := c.Flags().GetString("file")
		summary, _ := c.Flags().GetString("summary")
		markdown, err := readMarkdownPayload(filePath, c)
		if err != nil {
			return err
		}
		rev := expectedRev
		req := server.DraftCollabPutReq{
			ExpectedRev:     &rev,
			ContentMarkdown: markdown,
			Summary:         summary,
			OperationID:     strings.TrimSpace(operationID),
		}
		client, err := rt.Client()
		if err != nil {
			return err
		}
		draftID, entityID := "", id
		if byID || isDraftIDArg(id) {
			draftID, entityID = id, ""
		}
		resp, err := client.PutDraftCAS(c.Context(), draftID, entityID, req, delegationToken)
		if err != nil {
			return err
		}
		return writeJSONOutput(c, resp)
	}
}

func decorateDraftRmCmd(cmd *cobra.Command, rt *Runtime) {
	var expectedRev uint64
	var delegationToken string
	cmd.Flags().Uint64Var(&expectedRev, "expected-rev", 0, "optimistic-lock expected draft revision")
	cmd.Flags().StringVar(&delegationToken, "delegation-token", "", "personal delegation credential token for agent access")
	cmd.RunE = func(c *cobra.Command, args []string) error {
		id := strings.TrimSpace(args[0])
		if id == "" {
			return usageError("entity id must not be blank")
		}
		client, err := rt.Client()
		if err != nil {
			return err
		}
		rev := expectedRev
		if c.Flags().Changed("expected-rev") {
			if rev == 0 {
				return usageError("--expected-rev must be > 0")
			}
		} else {
			draft, err := client.GetDraftByEntity(c.Context(), id, delegationToken)
			if err != nil {
				return err
			}
			rev = draft.DraftRev
		}
		return client.DeleteDraftByEntityCAS(c.Context(), id, rev, delegationToken)
	}
}

func newDraftPatchCmd(rt *Runtime) *cobra.Command {
	var baseRev uint64
	var operationID, file, opsJSON, summary, delegationToken string
	cmd := &cobra.Command{
		Use:   "patch <draft-id>",
		Short: "Apply an atomic semantic patch batch to a draft",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			draftID := strings.TrimSpace(args[0])
			if draftID == "" {
				return usageError("draft id must not be blank")
			}
			if !cmd.Flags().Changed("base-rev") {
				return usageError("--base-rev is required")
			}
			ops, err := decodeDraftPatchOps(cmd, file, opsJSON)
			if err != nil {
				return err
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			resp, err := client.PatchDraft(cmd.Context(), draftID, server.DraftSemanticPatchReq{
				BaseRev:     baseRev,
				OperationID: strings.TrimSpace(operationID),
				Operations:  ops,
				Summary:     summary,
			}, delegationToken)
			if err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
	flags := cmd.Flags()
	flags.Uint64Var(&baseRev, "base-rev", 0, "base draft revision the patch was computed against (required)")
	flags.StringVar(&operationID, "operation-id", "", "idempotency operation id")
	flags.StringVar(&file, "file", "", "path to JSON array of patch operations, or - for stdin")
	flags.StringVar(&opsJSON, "ops", "", "inline JSON array of patch operations")
	flags.StringVar(&summary, "summary", "", "optional draft summary update")
	flags.StringVar(&delegationToken, "delegation-token", "", "personal delegation credential token for agent access")
	return cmd
}

func decodeDraftPatchOps(cmd *cobra.Command, file, opsJSON string) ([]collab.PatchOperation, error) {
	var raw []byte
	var err error
	switch {
	case strings.TrimSpace(opsJSON) != "":
		raw = []byte(opsJSON)
	case strings.TrimSpace(file) != "":
		raw, err = readPayloadBytes(file, cmd.InOrStdin())
		if err != nil {
			return nil, err
		}
	default:
		return nil, usageError("either --ops or --file is required")
	}
	var ops []collab.PatchOperation
	if err := json.Unmarshal(raw, &ops); err != nil {
		return nil, usageError("invalid patch operations JSON: %s", err.Error())
	}
	if len(ops) == 0 {
		return nil, usageError("at least one patch operation is required")
	}
	return ops, nil
}

func newDraftDeleteCmd(rt *Runtime) *cobra.Command {
	var expectedRev uint64
	var delegationToken string
	cmd := &cobra.Command{
		Use:   "delete <draft-id>",
		Short: "Delete a draft by draft_id with optimistic-lock expected_rev",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			draftID := strings.TrimSpace(args[0])
			if draftID == "" {
				return usageError("draft id must not be blank")
			}
			if !cmd.Flags().Changed("expected-rev") || expectedRev == 0 {
				return usageError("--expected-rev is required and must be > 0")
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			return client.DeleteDraftCAS(cmd.Context(), draftID, expectedRev, delegationToken)
		},
	}
	flags := cmd.Flags()
	flags.Uint64Var(&expectedRev, "expected-rev", 0, "optimistic-lock expected draft revision (required)")
	flags.StringVar(&delegationToken, "delegation-token", "", "personal delegation credential token for agent access")
	return cmd
}

func newDraftPublishCmd(rt *Runtime) *cobra.Command {
	var draftID, summary, delegationToken string
	var expectedDraftRev, expectedDocVersion uint64
	cmd := &cobra.Command{
		Use:   "publish <entity-id>",
		Short: "Publish a draft revision atomically with dual-CAS version checks",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := strings.TrimSpace(args[0])
			if entityID == "" {
				return usageError("entity id must not be blank")
			}
			if strings.TrimSpace(draftID) == "" {
				return usageError("--draft-id is required")
			}
			if !cmd.Flags().Changed("expected-draft-rev") || expectedDraftRev == 0 {
				return usageError("--expected-draft-rev is required and must be > 0")
			}
			if !cmd.Flags().Changed("expected-document-version") {
				return usageError("--expected-document-version is required")
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			resp, err := client.PublishDraft(cmd.Context(), entityID, server.WikiPublishDraftReq{
				DraftID:                 strings.TrimSpace(draftID),
				ExpectedDraftRev:        expectedDraftRev,
				ExpectedDocumentVersion: expectedDocVersion,
				Summary:                 summary,
			}, delegationToken)
			if err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&draftID, "draft-id", "", "draft id to publish (required)")
	flags.Uint64Var(&expectedDraftRev, "expected-draft-rev", 0, "expected draft revision (required)")
	flags.Uint64Var(&expectedDocVersion, "expected-document-version", 0, "expected official wiki document version (required)")
	flags.StringVar(&summary, "summary", "", "publish summary")
	flags.StringVar(&delegationToken, "delegation-token", "", "personal delegation credential token for agent access")
	return cmd
}
