package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type processReplayRequest struct {
	EffectiveAt        string `json:"effective_at"`
	KnownAt            string `json:"known_at"`
	VerifiedSnapshotID string `json:"verified_snapshot_id,omitempty"`
	Dimension          string `json:"dimension,omitempty"`
}

type processDiffUpgradeRequest struct {
	TargetDefVersion uint64 `json:"target_def_version"`
	EffectiveAt      string `json:"effective_at"`
	KnownAt          string `json:"known_at"`
}

func newProcessCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("process", "Replay and diff process instances")
	cmd.AddCommand(
		newProcessReplayCmd(rt),
		newProcessDiffCmd(rt),
	)
	return cmd
}

func newProcessReplayCmd(rt *Runtime) *cobra.Command {
	var effectiveAt, knownAt, snapshot, dimension string
	cmd := &cobra.Command{
		Use:   "replay <instance-id>",
		Short: "Replay a process instance at a dual-time cut",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			instanceID := args[0]
			if strings.TrimSpace(instanceID) == "" {
				return usageError("instance id must not be blank")
			}
			if err := validateReplayCut(effectiveAt, knownAt); err != nil {
				return err
			}
			req := processReplayRequest{
				EffectiveAt:        effectiveAt,
				KnownAt:            knownAt,
				VerifiedSnapshotID: snapshot,
				Dimension:          dimension,
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			raw, err := client.ReplayProcess(cmd.Context(), instanceID, req)
			if err != nil {
				return err
			}
			if rt.opts.JSON {
				if err := writeRawJSON(cmd, raw); err != nil {
					return err
				}
			} else if err := writeReplayText(cmd.OutOrStdout(), raw); err != nil {
				return err
			}
			coverage := inspectReplayCoverage(raw)
			if !coverage.Complete {
				return &CLIError{Code: ExitIncomplete, Message: coverage.Diagnostic()}
			}
			return nil
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&effectiveAt, "effective-at", "", "effective time (RFC3339, required)")
	flags.StringVar(&knownAt, "known-at", "", "known time (RFC3339, required)")
	flags.StringVar(&snapshot, "snapshot", "", "verified snapshot id")
	flags.StringVar(&dimension, "dimension", "", "replay dimension")
	return cmd
}

func newProcessDiffCmd(rt *Runtime) *cobra.Command {
	var targetVersion uint64
	var effectiveAt, knownAt string
	cmd := &cobra.Command{
		Use:   "diff <instance-id>",
		Short: "Diff a process instance against a target definition version",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			instanceID := args[0]
			if strings.TrimSpace(instanceID) == "" {
				return usageError("instance id must not be blank")
			}
			if !cmd.Flags().Changed("target-version") || targetVersion == 0 {
				return usageError("--target-version is required and must be positive")
			}
			resolvedEffective, resolvedKnown, err := resolveDiffCut(
				effectiveAt,
				knownAt,
				cmd.Flags().Changed("effective-at"),
				cmd.Flags().Changed("known-at"),
				time.Now(),
			)
			if err != nil {
				return err
			}
			req := processDiffUpgradeRequest{
				TargetDefVersion: targetVersion,
				EffectiveAt:      resolvedEffective,
				KnownAt:          resolvedKnown,
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			raw, err := client.DiffUpgradeProcess(cmd.Context(), instanceID, req)
			if err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeRawJSON(cmd, raw)
			}
			return writeProcessDiffText(cmd.OutOrStdout(), raw)
		},
	}
	flags := cmd.Flags()
	flags.Uint64Var(&targetVersion, "target-version", 0, "target process definition version (required)")
	flags.StringVar(&effectiveAt, "effective-at", "", "effective time (RFC3339; defaults to --known-at or current UTC time)")
	flags.StringVar(&knownAt, "known-at", "", "known time (RFC3339; defaults to --effective-at or current UTC time)")
	return cmd
}

func validateReplayCut(effectiveAt, knownAt string) error {
	if strings.TrimSpace(effectiveAt) == "" {
		return usageError("--effective-at is required")
	}
	if strings.TrimSpace(knownAt) == "" {
		return usageError("--known-at is required")
	}
	if _, err := time.Parse(time.RFC3339, effectiveAt); err != nil {
		return usageError("--effective-at must be RFC3339")
	}
	if _, err := time.Parse(time.RFC3339, knownAt); err != nil {
		return usageError("--known-at must be RFC3339")
	}
	return nil
}

// resolveDiffCut validates every supplied diff timestamp and defaults only
// omitted flags. An omitted flag defaults to the other supplied timestamp;
// when both are omitted, both default to the current UTC time truncated to
// seconds.
func resolveDiffCut(
	effectiveAt, knownAt string,
	effectiveSet, knownSet bool,
	now time.Time,
) (string, string, error) {
	if effectiveSet {
		if strings.TrimSpace(effectiveAt) == "" {
			return "", "", usageError("--effective-at must not be blank")
		}
		if _, err := time.Parse(time.RFC3339, effectiveAt); err != nil {
			return "", "", usageError("--effective-at must be RFC3339")
		}
	}
	if knownSet {
		if strings.TrimSpace(knownAt) == "" {
			return "", "", usageError("--known-at must not be blank")
		}
		if _, err := time.Parse(time.RFC3339, knownAt); err != nil {
			return "", "", usageError("--known-at must be RFC3339")
		}
	}
	defaultCut := now.UTC().Truncate(time.Second).Format(time.RFC3339)
	switch {
	case !effectiveSet && !knownSet:
		return defaultCut, defaultCut, nil
	case effectiveSet && !knownSet:
		return effectiveAt, effectiveAt, nil
	case !effectiveSet && knownSet:
		return knownAt, knownAt, nil
	default:
		return effectiveAt, knownAt, nil
	}
}

type replayCoverageSummary struct {
	Complete bool
	Reason   string
	Outcome  string
}

func (s replayCoverageSummary) Diagnostic() string {
	reason := s.Reason
	if reason == "" {
		reason = s.Outcome
	}
	if reason == "" {
		return "replay coverage incomplete"
	}
	return "replay coverage incomplete: " + reason
}

func inspectReplayCoverage(raw json.RawMessage) replayCoverageSummary {
	var view struct {
		InputCoverage *struct {
			Complete bool   `json:"complete"`
			Outcome  string `json:"outcome"`
			Reason   string `json:"reason"`
		} `json:"input_coverage"`
		CoverageProof *struct {
			WindowClosed        bool `json:"window_closed"`
			PermissionsComplete bool `json:"permissions_complete"`
			NotTruncated        bool `json:"not_truncated"`
		} `json:"coverage_proof"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		return replayCoverageSummary{Complete: true}
	}
	if view.InputCoverage != nil && !view.InputCoverage.Complete {
		return replayCoverageSummary{
			Complete: false,
			Reason:   view.InputCoverage.Reason,
			Outcome:  view.InputCoverage.Outcome,
		}
	}
	if view.CoverageProof != nil {
		if !view.CoverageProof.PermissionsComplete {
			return replayCoverageSummary{Complete: false, Reason: "PERMISSIONS_INCOMPLETE"}
		}
		if !view.CoverageProof.NotTruncated {
			return replayCoverageSummary{Complete: false, Reason: "TRUNCATED"}
		}
		if !view.CoverageProof.WindowClosed {
			return replayCoverageSummary{Complete: false, Reason: "WINDOW_NOT_CLOSED"}
		}
	}
	return replayCoverageSummary{Complete: true}
}

func writeReplayText(w io.Writer, raw json.RawMessage) error {
	var view struct {
		State          string   `json:"state"`
		HeldCandidates []string `json:"held_candidates"`
		Conflict       bool     `json:"conflict"`
		InputCoverage  *struct {
			Complete bool   `json:"complete"`
			Outcome  string `json:"outcome"`
			Reason   string `json:"reason"`
		} `json:"input_coverage"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		return generalError(err, "failed to decode replay response")
	}
	coverage := "complete"
	if view.InputCoverage != nil && !view.InputCoverage.Complete {
		coverage = "incomplete"
		if view.InputCoverage.Reason != "" {
			coverage += " (" + view.InputCoverage.Reason + ")"
		}
	}
	if _, err := fmt.Fprintf(
		w,
		"state=%s coverage=%s conflict=%t held_candidates=%d\n",
		escapeTextValue(view.State),
		coverage,
		view.Conflict,
		len(view.HeldCandidates),
	); err != nil {
		return generalError(err, "failed to write replay output")
	}
	return nil
}

type processChangedGuard struct {
	ID         string `json:"id"`
	OldVersion uint64 `json:"old_version"`
	NewVersion uint64 `json:"new_version"`
}

type processChangedRole struct {
	Name      string `json:"name"`
	OldTypeID string `json:"old_type_id,omitempty"`
	NewTypeID string `json:"new_type_id,omitempty"`
}

type processChangedTransition struct {
	ID       string `json:"id,omitempty"`
	OldID    string `json:"old_id,omitempty"`
	Change   string `json:"change"`
	OldFrom  string `json:"old_from_state,omitempty"`
	OldTo    string `json:"old_to_state,omitempty"`
	OldEvent string `json:"old_event_kind,omitempty"`
	OldGuard string `json:"old_guard_rule_id,omitempty"`
	OldMatch string `json:"old_match_clause,omitempty"`
	NewFrom  string `json:"new_from_state,omitempty"`
	NewTo    string `json:"new_to_state,omitempty"`
	NewEvent string `json:"new_event_kind,omitempty"`
	NewGuard string `json:"new_guard_rule_id,omitempty"`
	NewMatch string `json:"new_match_clause,omitempty"`
}

func writeProcessDiffText(w io.Writer, raw json.RawMessage) error {
	var view struct {
		ChangedGuards      []processChangedGuard      `json:"changed_guards"`
		ChangedRoles       []processChangedRole       `json:"changed_roles"`
		ChangedTransitions []processChangedTransition `json:"changed_transitions"`
		Replay             struct {
			Pinned json.RawMessage `json:"pinned"`
			Target json.RawMessage `json:"target"`
		} `json:"replay"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		return generalError(err, "failed to decode diff response")
	}
	if _, err := fmt.Fprintf(
		w,
		"changed_guards=%d changed_roles=%d changed_transitions=%d\n",
		len(view.ChangedGuards),
		len(view.ChangedRoles),
		len(view.ChangedTransitions),
	); err != nil {
		return generalError(err, "failed to write diff output")
	}
	for _, guard := range view.ChangedGuards {
		if _, err := fmt.Fprintf(
			w,
			"guard %s old_version=%d new_version=%d\n",
			escapeTextValue(guard.ID),
			guard.OldVersion,
			guard.NewVersion,
		); err != nil {
			return generalError(err, "failed to write diff output")
		}
	}
	for _, role := range view.ChangedRoles {
		if _, err := fmt.Fprintf(
			w,
			"role %s old_type_id=%s new_type_id=%s\n",
			escapeTextValue(role.Name),
			escapeTextValue(role.OldTypeID),
			escapeTextValue(role.NewTypeID),
		); err != nil {
			return generalError(err, "failed to write diff output")
		}
	}
	for _, transition := range view.ChangedTransitions {
		name := transition.ID
		if name == "" {
			name = transition.OldID
		}
		if _, err := fmt.Fprintf(
			w,
			"transition %s change=%s old_id=%s old_from=%s old_to=%s old_event=%s old_guard=%s old_match=%s new_from=%s new_to=%s new_event=%s new_guard=%s new_match=%s\n",
			escapeTextValue(name),
			escapeTextValue(transition.Change),
			escapeTextValue(transition.OldID),
			escapeTextValue(transition.OldFrom),
			escapeTextValue(transition.OldTo),
			escapeTextValue(transition.OldEvent),
			escapeTextValue(transition.OldGuard),
			escapeTextValue(transition.OldMatch),
			escapeTextValue(transition.NewFrom),
			escapeTextValue(transition.NewTo),
			escapeTextValue(transition.NewEvent),
			escapeTextValue(transition.NewGuard),
			escapeTextValue(transition.NewMatch),
		); err != nil {
			return generalError(err, "failed to write diff output")
		}
	}
	if _, err := fmt.Fprintf(
		w,
		"pinned=%s target=%s\n",
		rawOrNull(view.Replay.Pinned),
		rawOrNull(view.Replay.Target),
	); err != nil {
		return generalError(err, "failed to write diff output")
	}
	return nil
}

func rawOrNull(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "null"
	}
	return string(trimmed)
}
