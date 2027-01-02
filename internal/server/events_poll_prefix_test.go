package server_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

func pollRecordSummaries(resp domain.JournalPollResp) []string {
	out := make([]string, len(resp.Records))
	for i, rec := range resp.Records {
		out[i] = rec.Event.Summary
	}
	return out
}

func TestEventsAPI_PollMultiPrefix(t *testing.T) {
	api := newStage6APIWithOptions(t, server.Options{})
	admin := adminHeaders()
	alice := headersFor(protocol.PrincipalUser, "user:alice")

	createTestSpaces(t, api, admin,
		"/sales", "/sales/pudong", "/sales_archive",
		"/support", "/support/tickets",
		"/internal", "/internal/hr",
	)
	setTestVaultFence(t, api, admin, "/internal/hr", true)
	grantTestPermission(t, api, admin, "/", "user:alice", int(domain.PermRead))

	waitEventsOutboxDrained(t, api)
	base := baselineEventPoll(t, api, admin)

	appendTestEvents(t, api,
		eventsTestEvent(domain.EventRevisionCommitted, "/sales", "sales-1"),
		eventsTestEvent(domain.EventRevisionCommitted, "/sales/pudong", "sales-pudong-1"),
		eventsTestEvent(domain.EventRevisionCommitted, "/sales_archive", "sales-archive-1"),
		eventsTestEvent(domain.EventRevisionCommitted, "/support", "support-1"),
		eventsTestEvent(domain.EventRevisionCommitted, "/support/tickets", "support-tickets-1"),
		eventsTestEvent(domain.EventRevisionCommitted, "/internal/hr", "hr-secret-1"),
		eventsTestEvent(domain.EventRevisionCommitted, "/internal", "internal-1"),
	)
	lastCursor := base.NextCursor + 7
	wantUnion := []string{"sales-1", "sales-pudong-1", "support-1", "support-tickets-1"}

	t.Run("repeated_and_comma_separated_params", func(t *testing.T) {
		paths := []string{
			fmt.Sprintf("/api/v1/events/poll?after_cursor=%d&space_prefix=/sales&space_prefix=/support&limit=100", base.NextCursor),
			fmt.Sprintf("/api/v1/events/poll?after_cursor=%d&space_prefixes=/sales,/support&limit=100", base.NextCursor),
			fmt.Sprintf("/api/v1/events/poll?after_cursor=%d&space_prefix=/sales,/support&limit=100", base.NextCursor),
			fmt.Sprintf("/api/v1/events/poll?after_cursor=%d&space_prefixes=/sales,/support&space_prefix=/sales&space=/sales&limit=100", base.NextCursor),
		}
		for _, path := range paths {
			status, raw := api.do(t, http.MethodGet, path, admin, nil)
			resp := decodePollResponse(t, status, raw)
			if resp.GapDetected || resp.JournalEpoch != base.JournalEpoch ||
				resp.NextCursor != lastCursor || resp.HasMore {
				t.Fatalf("poll %s envelope = %+v, want epoch=%d next=%d has_more=false",
					path, resp, base.JournalEpoch, lastCursor)
			}
			if got := pollRecordSummaries(resp); strings.Join(got, ",") != strings.Join(wantUnion, ",") {
				t.Fatalf("poll %s summaries = %v, want %v", path, got, wantUnion)
			}
		}
	})

	t.Run("pagination_gap_semantics_and_determinism", func(t *testing.T) {
		page1Path := fmt.Sprintf(
			"/api/v1/events/poll?after_cursor=%d&space_prefixes=/sales,/support&limit=2", base.NextCursor)
		status, raw := api.do(t, http.MethodGet, page1Path, admin, nil)
		page1 := decodePollResponse(t, status, raw)
		if got := pollRecordSummaries(page1); strings.Join(got, ",") != "sales-1,sales-pudong-1" ||
			page1.NextCursor != base.NextCursor+2 || !page1.HasMore {
			t.Fatalf("page1 = %+v summaries=%v", page1, got)
		}

		page2Path := fmt.Sprintf(
			"/api/v1/events/poll?after_cursor=%d&space_prefixes=/sales,/support&limit=2", page1.NextCursor)
		status, raw = api.do(t, http.MethodGet, page2Path, admin, nil)
		page2 := decodePollResponse(t, status, raw)
		if got := pollRecordSummaries(page2); strings.Join(got, ",") != "support-1,support-tickets-1" ||
			page2.NextCursor != base.NextCursor+5 || !page2.HasMore {
			t.Fatalf("page2 = %+v summaries=%v", page2, got)
		}

		page3Path := fmt.Sprintf(
			"/api/v1/events/poll?after_cursor=%d&space_prefixes=/sales,/support&limit=2", page2.NextCursor)
		status, raw = api.do(t, http.MethodGet, page3Path, admin, nil)
		page3 := decodePollResponse(t, status, raw)
		if len(page3.Records) != 0 || page3.NextCursor != lastCursor || page3.HasMore || page3.GapDetected {
			t.Fatalf("page3 = %+v, want empty next=%d", page3, lastCursor)
		}

		epochGapPath := fmt.Sprintf(
			"/api/v1/events/poll?expected_epoch=%d&space_prefixes=/sales,/support",
			base.JournalEpoch+9)
		status, raw = api.do(t, http.MethodGet, epochGapPath, admin, nil)
		epochGap := decodePollResponse(t, status, raw)
		if !epochGap.GapDetected || epochGap.GapReason != domain.GapEpochMismatch ||
			epochGap.JournalEpoch != base.JournalEpoch || epochGap.NextCursor != lastCursor {
			t.Fatalf("epoch gap = %+v, want EPOCH_MISMATCH epoch=%d next=%d",
				epochGap, base.JournalEpoch, lastCursor)
		}

		futureGapPath := fmt.Sprintf(
			"/api/v1/events/poll?after_cursor=%d&space_prefixes=/sales,/support",
			base.NextCursor+999)
		status, raw = api.do(t, http.MethodGet, futureGapPath, admin, nil)
		futureGap := decodePollResponse(t, status, raw)
		if !futureGap.GapDetected || futureGap.GapReason != domain.GapCursorInFuture ||
			futureGap.NextCursor != lastCursor {
			t.Fatalf("future gap = %+v, want CURSOR_IN_FUTURE next=%d", futureGap, lastCursor)
		}
	})

	t.Run("vault_fence_filtering_for_alice", func(t *testing.T) {
		path := fmt.Sprintf(
			"/api/v1/events/poll?after_cursor=%d&space_prefixes=/sales,/internal&limit=100",
			base.NextCursor)
		status, raw := api.do(t, http.MethodGet, path, alice, nil)
		resp := decodePollResponse(t, status, raw)
		if resp.GapDetected || resp.NextCursor != lastCursor {
			t.Fatalf("alice multi-prefix response = %+v, want next=%d", resp, lastCursor)
		}
		if got := pollRecordSummaries(resp); strings.Join(got, ",") != "sales-1,sales-pudong-1,internal-1" {
			t.Fatalf("alice summaries = %v, want sales-1,sales-pudong-1,internal-1", got)
		}
		for _, rec := range resp.Records {
			if rec.Event.SpacePath == "/internal/hr" {
				t.Fatalf("VaultFence event leaked to alice: %+v", rec)
			}
		}
	})

	t.Run("single_space_prefix_and_legacy_space_backward_compatible", func(t *testing.T) {
		cases := []struct {
			name string
			path string
			want string
		}{
			{
				name: "single space_prefix",
				path: fmt.Sprintf("/api/v1/events/poll?after_cursor=%d&space_prefix=/sales&limit=100", base.NextCursor),
				want: "sales-1,sales-pudong-1",
			},
			{
				name: "legacy space",
				path: fmt.Sprintf("/api/v1/events/poll?after_cursor=%d&space=/sales&limit=100", base.NextCursor),
				want: "sales-1,sales-pudong-1",
			},
			{
				name: "nested single space_prefix",
				path: fmt.Sprintf("/api/v1/events/poll?after_cursor=%d&space_prefix=/sales/pudong&limit=100", base.NextCursor),
				want: "sales-pudong-1",
			},
		}
		for _, tc := range cases {
			status, raw := api.do(t, http.MethodGet, tc.path, admin, nil)
			resp := decodePollResponse(t, status, raw)
			if got := strings.Join(pollRecordSummaries(resp), ","); got != tc.want {
				t.Fatalf("%s summaries = %q, want %q", tc.name, got, tc.want)
			}
			if resp.NextCursor != lastCursor || resp.GapDetected {
				t.Fatalf("%s response = %+v, want next=%d", tc.name, resp, lastCursor)
			}
		}
	})

	t.Run("oversized_and_invalid_prefixes_return_400", func(t *testing.T) {
		tooMany := url.Values{}
		tooMany.Set("after_cursor", strconv.FormatUint(base.NextCursor, 10))
		for i := 0; i < 65; i++ {
			tooMany.Add("space_prefix", fmt.Sprintf("/p%02d", i))
		}
		status, raw := api.do(t, http.MethodGet, "/api/v1/events/poll?"+tooMany.Encode(), admin, nil)
		assertAPIError(t, status, http.StatusBadRequest, "INVALID_INPUT", raw)

		commaList := make([]string, 65)
		for i := range commaList {
			commaList[i] = fmt.Sprintf("/p%02d", i)
		}
		status, raw = api.do(t, http.MethodGet,
			"/api/v1/events/poll?space_prefixes="+url.QueryEscape(strings.Join(commaList, ",")),
			admin, nil)
		assertAPIError(t, status, http.StatusBadRequest, "INVALID_INPUT", raw)

		atBound := url.Values{}
		atBound.Set("space_prefixes", strings.Join(commaList[:64], ","))
		status, raw = api.do(t, http.MethodGet, "/api/v1/events/poll?"+atBound.Encode(), admin, nil)
		if status != http.StatusOK {
			t.Fatalf("64 prefixes status = %d body=%s, want 200", status, raw)
		}

		badPaths := []string{
			"/api/v1/events/poll?space_prefix=/sales&space_prefix=/../bad",
			"/api/v1/events/poll?space_prefixes=/sales,,/support",
			"/api/v1/events/poll?space_prefix=/sales/",
			"/api/v1/events/poll?space_prefix=/sales@case-abc",
			"/api/v1/events/poll?space=/../bad",
		}
		for _, path := range badPaths {
			status, raw := api.do(t, http.MethodGet, path, admin, nil)
			assertAPIError(t, status, http.StatusBadRequest, "INVALID_INPUT", raw)
		}
	})
}
