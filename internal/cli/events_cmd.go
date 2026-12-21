package cli

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/spf13/cobra"
)

type eventsPollOptions struct {
	AfterCursor   uint64
	ExpectedEpoch uint64
	SpacePrefix   string
	EventTypes    []string
	Limit         int
}

func newEventsCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("events", "Poll and stream cognitive events")
	cmd.AddCommand(newEventsPollCmd(rt), newEventsWatchCmd(rt))
	return cmd
}

func newEventsPollCmd(rt *Runtime) *cobra.Command {
	var opts eventsPollOptions
	var rawTypes []string
	cmd := &cobra.Command{
		Use:   "poll",
		Short: "Poll the event journal once",
		Args:  noPositionalArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.Limit < 0 {
				return usageError("--limit must be non-negative")
			}
			space, err := normalizeEventsSpace(opts.SpacePrefix)
			if err != nil {
				return err
			}
			types, err := normalizeEventTypes(rawTypes)
			if err != nil {
				return err
			}
			opts.SpacePrefix = space
			opts.EventTypes = types
			params := buildPollQuery(opts)
			client, err := rt.Client()
			if err != nil {
				return err
			}
			if err := rejectEventsURLQueryCollisions(client.baseURL.String(), params); err != nil {
				return err
			}
			var resp domain.JournalPollResp
			if err := pollEventsOnce(cmd.Context(), client, params, &resp); err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeJSONOutput(cmd, resp)
			}
			return writeEventsPollTable(cmd.OutOrStdout(), resp)
		},
	}
	cmd.Flags().Uint64Var(&opts.AfterCursor, "after-cursor", 0, "return events after this cursor")
	cmd.Flags().Uint64Var(&opts.ExpectedEpoch, "expected-epoch", 0, "expected journal epoch")
	cmd.Flags().StringVar(&opts.SpacePrefix, "space", "", "restrict events to a space prefix")
	cmd.Flags().StringSliceVar(&rawTypes, "event", nil, "event type filter (repeatable or comma-separated)")
	cmd.Flags().IntVar(&opts.Limit, "limit", 0, "maximum number of events to return")
	return cmd
}

func newEventsWatchCmd(rt *Runtime) *cobra.Command {
	var opts WatchOptions
	var rawTypes []string
	cmd := &cobra.Command{
		Use:   "watch",
		Short: "Stream journal events as single-line NDJSON",
		Args:  noPositionalArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("once") && cmd.Flags().Changed("count") {
				return usageError("--once and --count are mutually exclusive")
			}
			space, err := normalizeEventsSpace(opts.SpacePrefix)
			if err != nil {
				return err
			}
			types, err := normalizeEventTypes(rawTypes)
			if err != nil {
				return err
			}
			opts.SpacePrefix = space
			opts.EventTypes = types
			if err := opts.validate(); err != nil {
				return err
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			return WatchEvents(
				cmd.Context(), client, opts, cmd.OutOrStdout(), cmd.ErrOrStderr(),
			)
		},
	}
	cmd.Flags().Uint64Var(&opts.AfterCursor, "after-cursor", 0, "start streaming after this cursor")
	cmd.Flags().Uint64Var(&opts.ExpectedEpoch, "expected-epoch", 0, "expected journal epoch")
	cmd.Flags().StringVar(&opts.SpacePrefix, "space", "", "restrict events to a space prefix")
	cmd.Flags().StringSliceVar(&rawTypes, "event", nil, "event type filter (repeatable or comma-separated)")
	cmd.Flags().IntVar(&opts.Limit, "limit", 0, "maximum number of events per poll")
	cmd.Flags().BoolVar(&opts.TailOnly, "tail-only", false, "only receive events emitted after connecting")
	cmd.Flags().BoolVar(&opts.IncludeHeartbeats, "include-heartbeats", false, "emit heartbeat frames to stdout")
	cmd.Flags().BoolVar(&opts.Once, "once", false, "exit after the first event frame")
	cmd.Flags().IntVar(&opts.Count, "count", 0, "exit after this many event frames (0 = unlimited)")
	cmd.Flags().BoolVar(&opts.ExitOnGap, "exit-on-gap", false, "exit with conflict status on gap frames")
	cmd.Flags().DurationVar(&opts.ReconnectBackoff, "reconnect-backoff", 200*time.Millisecond,
		"initial reconnect backoff")
	cmd.Flags().DurationVar(&opts.MaxReconnectBackoff, "max-reconnect-backoff", 5*time.Second,
		"maximum reconnect backoff")
	cmd.Flags().IntVar(&opts.MaxReconnects, "max-reconnects", 0,
		"maximum consecutive reconnect attempts (0 = unlimited)")
	return cmd
}

func pollEventsOnce(
	ctx context.Context,
	client *Client,
	params url.Values,
	dst *domain.JournalPollResp,
) error {
	target, err := client.resolveTargetURL(eventsPollPath, params)
	if err != nil {
		return err
	}
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return generalError(nil, "failed to build request")
	}
	if err := client.applyHeaders(req, false, true); err != nil {
		return err
	}
	resp, err := client.httpClient.Do(req)
	if err != nil {
		return generalError(
			nil,
			"request failed: %s",
			sanitizeErrorText(err.Error(), client.opts.Token),
		)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		raw, readErr := readBoundedBody(resp.Body)
		if readErr != nil {
			return readErr
		}
		return handleResponse(resp.StatusCode, raw, dst, client.opts.Token)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return generalError(nil, "unexpected redirect response (refused to follow)")
	}
	return readFatalHTTPStatusError(resp, client.opts.Token, client.opts.Timeout, cancel)
}

func buildPollQuery(opts eventsPollOptions) url.Values {
	params := url.Values{}
	if opts.AfterCursor > 0 {
		params.Set("after_cursor", strconv.FormatUint(opts.AfterCursor, 10))
	}
	if opts.ExpectedEpoch > 0 {
		params.Set("expected_epoch", strconv.FormatUint(opts.ExpectedEpoch, 10))
	}
	if opts.SpacePrefix != "" {
		params.Set("space", opts.SpacePrefix)
	}
	if len(opts.EventTypes) > 0 {
		params.Set("types", strings.Join(opts.EventTypes, ","))
	}
	if opts.Limit > 0 {
		params.Set("limit", strconv.Itoa(opts.Limit))
	}
	return params
}

func normalizeEventsSpace(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if raw != "" && trimmed == "" {
		return "", usageError("--space must not be blank")
	}
	return trimmed, nil
}

func normalizeEventTypes(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				return nil, usageError("--event must not be blank")
			}
			out = append(out, trimmed)
		}
	}
	return out, nil
}

func writeEventsPollTable(w io.Writer, resp domain.JournalPollResp) error {
	rows := make([][]string, 0, len(resp.Records))
	for _, rec := range resp.Records {
		rows = append(rows, []string{
			strconv.FormatUint(rec.Cursor, 10),
			escapeTextValue(string(rec.Event.Type)),
			escapeTextValue(rec.Event.SpacePath),
			escapeTextValue(rec.Event.Summary),
		})
	}
	if err := WriteTable(w, []string{"CURSOR", "TYPE", "SPACE", "SUMMARY"}, rows); err != nil {
		return generalError(err, "failed to write events output")
	}
	return nil
}
