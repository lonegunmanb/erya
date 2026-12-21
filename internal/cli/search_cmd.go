package cli

import (
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/search"
	"github.com/spf13/cobra"
)

const searchPath = "/api/v1/search"

var reservedSearchQueryKeys = []string{"q", "space", "kind", "limit"}

func newSearchCmd(rt *Runtime) *cobra.Command {
	var spacePrefix, kindsRaw string
	var limit int
	cmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Search across readable spaces",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := strings.TrimSpace(args[0])
			if query == "" {
				return usageError("search query must not be blank")
			}
			if limit < 0 {
				return usageError("--limit must be non-negative")
			}
			kinds, err := parseSearchKinds(kindsRaw)
			if err != nil {
				return err
			}
			params := url.Values{}
			params.Set("q", query)
			trimmedSpace := strings.TrimSpace(spacePrefix)
			if trimmedSpace == "" && spacePrefix != "" {
				return usageError("--space must not be blank")
			}
			if trimmedSpace != "" {
				params.Set("space", trimmedSpace)
			}
			if kinds != "" {
				params.Set("kind", kinds)
			}
			if limit > 0 {
				params.Set("limit", strconv.Itoa(limit))
			}
			if err := rejectSearchURLQueryCollisions(rt.opts.Server, params); err != nil {
				return err
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp search.SearchResponse
			if err := client.DoJSON(cmd.Context(), http.MethodGet, searchPath, params, nil, &resp); err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeJSONOutput(cmd, resp)
			}
			return writeSearchTable(cmd.OutOrStdout(), resp)
		},
	}
	cmd.Flags().StringVar(&spacePrefix, "space", "", "restrict results to a space prefix")
	cmd.Flags().StringVar(&kindsRaw, "kind", "", "comma-separated kinds: ENTITY, TERM, OBSERVATION, REVISION")
	cmd.Flags().IntVar(&limit, "limit", 0, "maximum number of hits (0 uses server default)")
	return cmd
}

func rejectSearchURLQueryCollisions(serverURL string, explicit url.Values) error {
	parsed, err := url.Parse(serverURL)
	if err != nil {
		return usageError("invalid server URL")
	}
	baseQuery := parsed.Query()
	for _, key := range reservedSearchQueryKeys {
		if explicit.Has(key) && baseQuery.Has(key) {
			return usageError("server URL query parameter %s conflicts with the explicit search argument",
				strconv.Quote(key))
		}
	}
	return nil
}

func parseSearchKinds(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if raw != "" {
			return "", usageError("--kind must not be blank")
		}
		return "", nil
	}
	parts := strings.Split(trimmed, ",")
	kinds := make([]string, 0, len(parts))
	for _, part := range parts {
		value := strings.ToUpper(strings.TrimSpace(part))
		switch value {
		case string(search.DocEntity), string(search.DocTerm),
			string(search.DocObservation), string(search.DocRevision):
			kinds = append(kinds, value)
		default:
			return "", usageError("invalid --kind value")
		}
	}
	return strings.Join(kinds, ","), nil
}

func writeSearchTable(w io.Writer, resp search.SearchResponse) error {
	rows := make([][]string, 0, len(resp.Hits))
	for _, hit := range resp.Hits {
		rows = append(rows, []string{hit.SpacePath, string(hit.Kind), hit.Title, hit.Snippet})
	}
	if err := WriteTable(w, []string{"SPACE", "KIND", "TITLE", "SNIPPET"}, rows); err != nil {
		return generalError(err, "failed to write output")
	}
	return nil
}
