package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
)

func TestParseStreamParams_SpacePrefixes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		query      string
		wantPrefix string
		wantList   []string
	}{
		{
			name:       "single space_prefix backward compatible",
			query:      "space_prefix=/sales",
			wantPrefix: "/sales",
			wantList:   []string{"/sales"},
		},
		{
			name:       "repeated space_prefix",
			query:      "space_prefix=/sales&space_prefix=/support",
			wantPrefix: "/sales",
			wantList:   []string{"/sales", "/support"},
		},
		{
			name:       "comma separated space_prefix",
			query:      "space_prefix=/sales,/support",
			wantPrefix: "/sales",
			wantList:   []string{"/sales", "/support"},
		},
		{
			name:       "repeated and comma separated space_prefixes",
			query:      "space_prefixes=/sales,/support&space_prefixes=/internal",
			wantPrefix: "/sales",
			wantList:   []string{"/sales", "/support", "/internal"},
		},
		{
			name:       "dedup across legacy space space_prefix and space_prefixes",
			query:      "space=/sales&space_prefix=/sales,/support&space_prefixes=/support,/sales",
			wantPrefix: "/sales",
			wantList:   []string{"/sales", "/support"},
		},
		{
			name:       "comma list trims surrounding whitespace",
			query:      "space_prefixes=/sales,%20/support",
			wantPrefix: "/sales",
			wantList:   []string{"/sales", "/support"},
		},
		{
			name:       "legacy space only",
			query:      "space=/internal",
			wantPrefix: "/internal",
			wantList:   []string{"/internal"},
		},
		{
			name:       "empty space_prefix means no filter",
			query:      "space_prefix=",
			wantPrefix: "",
			wantList:   nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/events/poll?"+tc.query, nil)
			params, err := ParseStreamParams(req)
			if err != nil {
				t.Fatalf("ParseStreamParams(%q): %v", tc.query, err)
			}
			if params.SpacePrefix != tc.wantPrefix {
				t.Fatalf("SpacePrefix = %q, want %q", params.SpacePrefix, tc.wantPrefix)
			}
			if !reflect.DeepEqual(params.SpacePrefixes, tc.wantList) {
				t.Fatalf("SpacePrefixes = %v, want %v", params.SpacePrefixes, tc.wantList)
			}
		})
	}
}

func TestParseStreamParamsOrFail_SpacePrefixErrorsReturn400(t *testing.T) {
	t.Parallel()
	tooMany := url.Values{}
	for i := 0; i < 65; i++ {
		tooMany.Add("space_prefix", fmt.Sprintf("/p%02d", i))
	}
	commaList := make([]string, 65)
	for i := range commaList {
		commaList[i] = fmt.Sprintf("/p%02d", i)
	}
	cases := []struct {
		name  string
		query string
	}{
		{name: "65 repeated space_prefix", query: tooMany.Encode()},
		{name: "65 comma separated space_prefixes", query: "space_prefixes=" + url.QueryEscape(strings.Join(commaList, ","))},
		{name: "invalid repeated prefix", query: "space_prefix=/sales&space_prefix=/../bad"},
		{name: "invalid comma entry", query: "space_prefixes=/sales,,/support"},
		{name: "trailing slash", query: "space_prefix=/sales/"},
		{name: "case overlay suffix", query: "space_prefix=/sales@case-abc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/events/poll?"+tc.query, nil)
			if _, err := ParseStreamParams(req); !errors.Is(err, domain.ErrInvalidJournalConfig) {
				t.Fatalf("ParseStreamParams(%q) error = %v, want ErrInvalidJournalConfig", tc.query, err)
			}

			rec := httptest.NewRecorder()
			req = httptest.NewRequest(http.MethodGet, "/api/v1/events/poll?"+tc.query, nil)
			if _, ok := parseStreamParamsOrFail(rec, req); ok {
				t.Fatalf("parseStreamParamsOrFail(%q) ok = true, want false", tc.query)
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
			var envelope struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
			}
			if envelope.Code != "INVALID_INPUT" {
				t.Fatalf("error code = %q, want INVALID_INPUT", envelope.Code)
			}
		})
	}
}

func TestParseStreamParamsOrFail_Accepts64Prefixes(t *testing.T) {
	t.Parallel()
	values := make([]string, 64)
	for i := range values {
		values[i] = fmt.Sprintf("/p%02d", i)
	}
	query := "space_prefixes=" + url.QueryEscape(strings.Join(values, ","))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/events/poll?"+query, nil)
	params, ok := parseStreamParamsOrFail(rec, req)
	if !ok {
		t.Fatalf("64 prefixes rejected: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(params.SpacePrefixes) != 64 {
		t.Fatalf("SpacePrefixes len = %d, want 64", len(params.SpacePrefixes))
	}
}
