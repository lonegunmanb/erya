package cli

import (
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/spf13/cobra"
)

func newAuthCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("auth", "Manage authentication and personal delegation credentials")
	cmd.AddCommand(newAuthDelegationCmd(rt))
	return cmd
}

func newAuthDelegationCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("delegation", "Create, list, and revoke personal agent delegation credentials")
	cmd.AddCommand(
		newAuthDelegationCreateCmd(rt),
		newAuthDelegationListCmd(rt),
		newAuthDelegationRevokeCmd(rt),
	)
	return cmd
}

func newAuthDelegationCreateCmd(rt *Runtime) *cobra.Command {
	var agentID, draftID, spacePrefix, parentDelegationID string
	var readSpacePrefixes, writeSpacePrefixes []string
	var scopes []string
	var ttl time.Duration
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Issue a personal-bound delegation credential for an agent",
		Args:  noPositionalArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(agentID) == "" {
				return usageError("--agent is required")
			}
			parsedScopes, err := parseDelegationScopesFlag(scopes)
			if err != nil {
				return err
			}
			if strings.TrimSpace(draftID) == "" && strings.TrimSpace(spacePrefix) == "" &&
				len(readSpacePrefixes) == 0 && len(writeSpacePrefixes) == 0 {
				return usageError("--draft-id, --space-prefix, --read-space-prefix, or --write-space-prefix is required")
			}
			if ttl < time.Second || ttl%time.Second != 0 {
				return usageError("--ttl must be a positive whole number of seconds (at least 1s)")
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			resp, err := client.CreateDelegation(cmd.Context(), server.DelegationCreateReq{
				AgentID:            strings.TrimSpace(agentID),
				Scopes:             parsedScopes,
				DraftID:            strings.TrimSpace(draftID),
				SpacePrefix:        strings.TrimSpace(spacePrefix),
				ReadSpacePrefixes:  readSpacePrefixes,
				WriteSpacePrefixes: writeSpacePrefixes,
				ParentDelegationID: strings.TrimSpace(parentDelegationID),
				TTLSeconds:         int64(ttl / time.Second),
			})
			if err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&agentID, "agent", "", "target agent identity id (e.g. agent:assistant)")
	flags.StringSliceVar(&scopes, "scope", nil, "delegation scopes: draft:read, draft:write, wiki:publish, events:poll, observation:write (repeatable or comma-separated)")
	flags.StringVar(&draftID, "draft-id", "", "restrict credential to a single draft_id")
	flags.StringVar(&spacePrefix, "space-prefix", "", "restrict credential to entities under a space path prefix")
	flags.StringSliceVar(&readSpacePrefixes, "read-space-prefix", nil, "read space path prefix (repeatable or comma-separated)")
	flags.StringSliceVar(&writeSpacePrefixes, "write-space-prefix", nil, "write space path prefix (repeatable or comma-separated)")
	flags.StringVar(&parentDelegationID, "parent-delegation-id", "", "derive a narrowed child delegation from an existing parent delegation")
	flags.DurationVar(&ttl, "ttl", time.Hour, "credential lifetime (e.g. 30m, 1h)")
	return cmd
}

func parseDelegationScopesFlag(raw []string) ([]collab.DelegationScope, error) {
	out := make([]collab.DelegationScope, 0, len(raw))
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			scope := collab.DelegationScope(trimmed)
			if !scope.Valid() {
				return nil, usageError("invalid --scope %q (must be draft:read, draft:write, wiki:publish, events:poll, or observation:write)", trimmed)
			}
			out = append(out, scope)
		}
	}
	if len(out) == 0 {
		return nil, usageError("--scope is required")
	}
	return out, nil
}

func newAuthDelegationListCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List your personal delegation credentials",
		Args:  noPositionalArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := rt.Client()
			if err != nil {
				return err
			}
			resp, err := client.ListDelegations(cmd.Context())
			if err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
}

func newAuthDelegationRevokeCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <delegation-id>",
		Short: "Revoke a personal delegation credential immediately",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			delegationID := strings.TrimSpace(args[0])
			if delegationID == "" {
				return usageError("delegation id must not be blank")
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			resp, err := client.RevokeDelegation(cmd.Context(), delegationID)
			if err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
}
