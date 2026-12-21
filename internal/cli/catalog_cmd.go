package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/spf13/cobra"
)

type catalogGetResponse struct {
	Catalog           domain.CatalogState `json:"catalog"`
	AllowedPrefixes   []string            `json:"allowed_prefixes"`
	DeniedVaultFences []string            `json:"denied_vault_fences"`
}

type catalogCommandResponse struct {
	Accepted  bool            `json:"accepted"`
	ErrorCode string          `json:"error_code,omitempty"`
	Epoch     uint64          `json:"epoch"`
	Event     json.RawMessage `json:"event,omitempty"`
}

type createSpaceRequest struct {
	SpacePath    string            `json:"space_path"`
	ExplicitMode *domain.AgentMode `json:"explicit_mode,omitempty"`
	VaultFence   bool              `json:"vault_fence"`
}

type setSpaceModeRequest struct {
	SpacePath    string            `json:"space_path"`
	ExplicitMode *domain.AgentMode `json:"explicit_mode,omitempty"`
}

type setVaultFenceRequest struct {
	SpacePath  string `json:"space_path"`
	VaultFence bool   `json:"vault_fence"`
}

type grantPermissionRequest struct {
	SpacePath string                `json:"space_path"`
	SubjectID string                `json:"subject_id"`
	PermMask  domain.PermissionMask `json:"perm_mask"`
}

type setAgentCeilingRequest struct {
	AgentID         string                `json:"agent_id"`
	MaxPerm         domain.PermissionMask `json:"max_perm"`
	AllowedPrefixes []string              `json:"allowed_prefixes"`
}

func newCatalogCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("catalog", "Inspect the space catalog")
	cmd.AddCommand(newCatalogGetCmd(rt))
	return cmd
}

func newCatalogGetCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get",
		Short: "Show the catalog visible to the caller",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runCatalogGet(cmd, rt)
		},
	}
}

func runCatalogGet(cmd *cobra.Command, rt *Runtime) error {
	client, err := rt.Client()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := client.DoJSON(cmd.Context(), http.MethodGet, "/api/v1/catalog", nil, nil, &raw); err != nil {
		return err
	}
	if rt.opts.JSON {
		return writeRawJSON(cmd, raw)
	}
	var resp catalogGetResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return generalError(err, "failed to decode catalog response")
	}
	return writeCatalogText(cmd, resp)
}

func writeRawJSON(cmd *cobra.Command, raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(trimmed)); err != nil {
		return generalError(err, "failed to write json output")
	}
	return nil
}

func writeCatalogText(cmd *cobra.Command, resp catalogGetResponse) error {
	out := cmd.OutOrStdout()
	if err := WriteTable(out, []string{"SPACE", "MODE", "VAULT_FENCE"}, catalogSpaceRows(resp)); err != nil {
		return generalError(err, "failed to write catalog spaces")
	}
	if _, err := fmt.Fprintln(out); err != nil {
		return generalError(err, "failed to write catalog output")
	}
	if err := WriteTable(
		out,
		[]string{"LINK_ID", "MODE", "HOST", "VIA", "ENTITY", "ACTIVE"},
		catalogSymlinkRows(resp),
	); err != nil {
		return generalError(err, "failed to write catalog symlinks")
	}
	return nil
}

func catalogSpaceRows(resp catalogGetResponse) [][]string {
	paths := make([]string, 0, len(resp.Catalog.Spaces))
	for path := range resp.Catalog.Spaces {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	rows := make([][]string, 0, len(paths))
	for _, path := range paths {
		node := resp.Catalog.Spaces[path]
		mode := "-"
		if node.ExplicitAgentMode != nil {
			mode = string(*node.ExplicitAgentMode)
		}
		rows = append(rows, []string{
			escapeTextValue(path),
			mode,
			strconv.FormatBool(node.VaultFence),
		})
	}
	return rows
}

func catalogSymlinkRows(resp catalogGetResponse) [][]string {
	ids := make([]string, 0, len(resp.Catalog.Symlinks))
	for id := range resp.Catalog.Symlinks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	rows := make([][]string, 0, len(ids))
	for _, id := range ids {
		link := resp.Catalog.Symlinks[id]
		rows = append(rows, []string{
			escapeTextValue(link.LinkID),
			string(link.Mode),
			escapeTextValue(link.HostSpacePath),
			escapeTextValue(link.ViaSpacePath),
			escapeTextValue(link.EntityID),
			strconv.FormatBool(link.Active),
		})
	}
	return rows
}

func escapeTextValue(value string) string {
	var b strings.Builder
	for _, r := range value {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
				_, _ = fmt.Fprintf(&b, "\\u%04x", r)
				continue
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

func escapeTextValues(values []string) []string {
	escaped := make([]string, len(values))
	for i, value := range values {
		escaped[i] = escapeTextValue(value)
	}
	return escaped
}

func normalizeAgentHumanOnlyDenial(rt *Runtime, err error) error {
	const (
		permissionDenied    = "PERMISSION_DENIED"
		governanceHumanOnly = "GOVERNANCE_HUMAN_ONLY"
		principalKindAgent  = "AGENT"
	)
	if rt == nil || rt.opts.PrincipalKind != principalKindAgent {
		return err
	}
	var cliErr *CLIError
	if !errors.As(err, &cliErr) || cliErr == nil {
		return err
	}
	if cliErr.Code != ExitAuth || cliErr.APICode != permissionDenied {
		return err
	}
	normalized := *cliErr
	normalized.APICode = governanceHumanOnly
	return &normalized
}

func runCatalogCommand(
	cmd *cobra.Command,
	rt *Runtime,
	method, path string,
	payload any,
	humanOnlyGovernance bool,
	text func(catalogCommandResponse) string,
) error {
	client, err := rt.Client()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := client.DoJSON(cmd.Context(), method, path, nil, payload, &raw); err != nil {
		if humanOnlyGovernance {
			return normalizeAgentHumanOnlyDenial(rt, err)
		}
		return err
	}
	if rt.opts.JSON {
		return writeRawJSON(cmd, raw)
	}
	var resp catalogCommandResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return generalError(err, "failed to decode command response")
	}
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), text(resp)); err != nil {
		return generalError(err, "failed to write command output")
	}
	return nil
}

func newSpaceCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("space", "Manage and govern spaces")
	cmd.AddCommand(
		newSpaceCreateCmd(rt),
		newSpaceModeCmd(rt),
		newSpaceVaultFenceCmd(rt),
		newSpaceGrantCmd(rt),
	)
	addSpaceMutationCmds(cmd, rt)
	return cmd
}

func newSpaceCreateCmd(rt *Runtime) *cobra.Command {
	var modeRaw string
	var vaultFence bool
	cmd := &cobra.Command{
		Use:   "create <space-path>",
		Short: "Create a space",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload := createSpaceRequest{SpacePath: args[0], VaultFence: vaultFence}
			if cmd.Flags().Changed("mode") {
				mode, err := parseAgentMode(modeRaw)
				if err != nil {
					return err
				}
				payload.ExplicitMode = &mode
			}
			return runCatalogCommand(
				cmd, rt, http.MethodPost, "/api/v1/spaces", payload, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf(
						"space %s created (accepted=%t epoch=%d)",
						escapeTextValue(args[0]), resp.Accepted, resp.Epoch,
					)
				},
			)
		},
	}
	cmd.Flags().StringVar(&modeRaw, "mode", "", "explicit agent mode: READ_ONLY, REVIEW_REQUIRED, AUTOPILOT")
	cmd.Flags().BoolVar(&vaultFence, "vault-fence", false, "enable the VaultFence on the new space")
	return cmd
}

func newSpaceModeCmd(rt *Runtime) *cobra.Command {
	var modeRaw string
	var inherit bool
	cmd := &cobra.Command{
		Use:   "mode <space-path>",
		Short: "Set or clear a space agent mode",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload := setSpaceModeRequest{SpacePath: args[0]}
			if !inherit {
				mode, err := parseAgentMode(modeRaw)
				if err != nil {
					return err
				}
				payload.ExplicitMode = &mode
			}
			return runCatalogCommand(
				cmd, rt, http.MethodPut, "/api/v1/spaces/mode", payload, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf(
						"space %s mode updated (accepted=%t epoch=%d)",
						escapeTextValue(args[0]), resp.Accepted, resp.Epoch,
					)
				},
			)
		},
	}
	cmd.Flags().StringVar(&modeRaw, "mode", "", "explicit agent mode: READ_ONLY, REVIEW_REQUIRED, AUTOPILOT")
	cmd.Flags().BoolVar(&inherit, "inherit", false, "clear the explicit mode and inherit from ancestors")
	cmd.MarkFlagsMutuallyExclusive("mode", "inherit")
	cmd.MarkFlagsOneRequired("mode", "inherit")
	return cmd
}

func newSpaceVaultFenceCmd(rt *Runtime) *cobra.Command {
	var enabled bool
	cmd := &cobra.Command{
		Use:   "vault-fence <space-path>",
		Short: "Enable or disable a space VaultFence",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload := setVaultFenceRequest{SpacePath: args[0], VaultFence: enabled}
			return runCatalogCommand(
				cmd, rt, http.MethodPut, "/api/v1/spaces/vault-fence", payload, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf(
						"space %s vault_fence=%t (accepted=%t epoch=%d)",
						escapeTextValue(args[0]), enabled, resp.Accepted, resp.Epoch,
					)
				},
			)
		},
	}
	cmd.Flags().BoolVar(&enabled, "enabled", false, "VaultFence state for the space")
	_ = cmd.MarkFlagRequired("enabled")
	return cmd
}

func newSpaceGrantCmd(rt *Runtime) *cobra.Command {
	var subject string
	var permRaw string
	cmd := &cobra.Command{
		Use:   "grant <space-path>",
		Short: "Grant or clear permissions on a space",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			mask, err := parsePermMask(permRaw)
			if err != nil {
				return err
			}
			payload := grantPermissionRequest{
				SpacePath: args[0],
				SubjectID: subject,
				PermMask:  mask,
			}
			return runCatalogCommand(
				cmd, rt, http.MethodPut, "/api/v1/spaces/grants", payload, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf(
						"space %s grant %s perm=%d (accepted=%t epoch=%d)",
						escapeTextValue(args[0]), escapeTextValue(subject),
						mask, resp.Accepted, resp.Epoch,
					)
				},
			)
		},
	}
	cmd.Flags().StringVar(&subject, "subject", "", "grant subject identity id")
	cmd.Flags().StringVar(&permRaw, "perm", "", "permission mask: NONE, READ, WRITE, GOVERN, ALL")
	_ = cmd.MarkFlagRequired("subject")
	_ = cmd.MarkFlagRequired("perm")
	return cmd
}

func newAgentCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("agent", "Manage agent ceilings")
	ceiling := newGroupCommand("ceiling", "Manage agent permission ceilings")
	ceiling.AddCommand(newAgentCeilingSetCmd(rt))
	cmd.AddCommand(ceiling)
	return cmd
}

func newAgentCeilingSetCmd(rt *Runtime) *cobra.Command {
	var maxPermRaw string
	var prefixes []string
	cmd := &cobra.Command{
		Use:   "set <agent-id>",
		Short: "Set an agent permission ceiling",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			mask, err := parsePermMask(maxPermRaw)
			if err != nil {
				return err
			}
			if err := validatePrefixes(prefixes); err != nil {
				return err
			}
			payload := setAgentCeilingRequest{
				AgentID:         args[0],
				MaxPerm:         mask,
				AllowedPrefixes: prefixes,
			}
			return runCatalogCommand(
				cmd, rt, http.MethodPut, "/api/v1/agents/ceilings", payload, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf(
						"agent %s ceiling perm=%d prefixes=%s (accepted=%t epoch=%d)",
						escapeTextValue(args[0]), mask,
						strings.Join(escapeTextValues(prefixes), ","),
						resp.Accepted, resp.Epoch,
					)
				},
			)
		},
	}
	cmd.Flags().StringVar(&maxPermRaw, "max-perm", "", "maximum permission mask for the agent")
	cmd.Flags().StringSliceVar(&prefixes, "prefix", nil, "allowed space prefix (repeatable)")
	_ = cmd.MarkFlagRequired("max-perm")
	_ = cmd.MarkFlagRequired("prefix")
	return cmd
}

func validatePrefixes(prefixes []string) error {
	if len(prefixes) == 0 {
		return usageError("at least one --prefix is required")
	}
	for _, prefix := range prefixes {
		if strings.TrimSpace(prefix) == "" {
			return usageError("--prefix entries must not be empty")
		}
	}
	return nil
}

func parsePermMask(raw string) (domain.PermissionMask, error) {
	if strings.TrimSpace(raw) == "" {
		return domain.PermNone, usageError("permission mask must not be empty")
	}
	var mask domain.PermissionMask
	noneSeen := false
	for _, token := range strings.Split(raw, ",") {
		normalized := strings.ToUpper(strings.TrimSpace(token))
		switch normalized {
		case "NONE":
			noneSeen = true
		case "READ":
			mask |= domain.PermRead
		case "WRITE":
			mask |= domain.PermWrite
		case "GOVERN":
			mask |= domain.PermGovern
		case "ALL":
			mask |= domain.PermAll
		default:
			return domain.PermNone, usageError("invalid permission token %q", normalized)
		}
	}
	if noneSeen && mask != domain.PermNone {
		return domain.PermNone, usageError("permission NONE cannot be combined with other permissions")
	}
	return mask, nil
}

func parseAgentMode(raw string) (domain.AgentMode, error) {
	mode := domain.AgentMode(strings.ToUpper(strings.TrimSpace(raw)))
	if !mode.Valid() {
		return "", usageError("invalid agent mode %q", raw)
	}
	return mode, nil
}
