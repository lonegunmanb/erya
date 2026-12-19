package protocol_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/protocol"
)

func TestValidateOutboxTable(t *testing.T) {
	t.Parallel()
	if err := protocol.ValidateOutboxTable(); err != nil {
		t.Fatalf("ValidateOutboxTable() error = %v", err)
	}

	boundaries := []protocol.HandoffBoundary{
		protocol.BoundarySpaceToJournal,
		protocol.BoundaryCatalogToSpace,
		protocol.BoundarySpaceToCatalog,
		protocol.BoundarySymlinkProjection,
	}
	states := []protocol.OutboxState{
		protocol.OutboxIdle,
		protocol.OutboxPendingAck,
		protocol.OutboxSettled,
	}
	verdicts := []protocol.AckVerdict{
		protocol.AckAccepted,
		protocol.AckDuplicateNoOp,
		protocol.AckStaleOrDeleted,
		protocol.AckRetryableError,
	}

	count := 0
	for _, boundary := range boundaries {
		for _, state := range states {
			for _, verdict := range verdicts {
				count++
				got, ok := protocol.LookupOutboxTransition(boundary, state, verdict)
				if !ok {
					t.Fatalf("LookupOutboxTransition(%q, %q, %q) not ok", boundary, state, verdict)
				}
				want := expectedDirective(state, verdict)
				if got != want {
					t.Fatalf("LookupOutboxTransition(%q, %q, %q) = %+v, want %+v",
						boundary, state, verdict, got, want)
				}
			}
		}
	}
	if count != 48 {
		t.Fatalf("transition count = %d, want 48", count)
	}

	failClosed := []struct {
		name     string
		boundary protocol.HandoffBoundary
		state    protocol.OutboxState
		verdict  protocol.AckVerdict
	}{
		{name: "unknown boundary", boundary: "UNKNOWN", state: protocol.OutboxIdle, verdict: protocol.AckAccepted},
		{name: "empty boundary", boundary: "", state: protocol.OutboxIdle, verdict: protocol.AckAccepted},
		{name: "unknown state", boundary: protocol.BoundarySpaceToJournal, state: "BOGUS", verdict: protocol.AckAccepted},
		{name: "empty state", boundary: protocol.BoundarySpaceToJournal, state: "", verdict: protocol.AckAccepted},
		{name: "unknown verdict", boundary: protocol.BoundarySpaceToJournal, state: protocol.OutboxIdle, verdict: "BOGUS"},
		{name: "empty verdict", boundary: protocol.BoundarySpaceToJournal, state: protocol.OutboxIdle, verdict: ""},
	}
	for _, tc := range failClosed {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := protocol.LookupOutboxTransition(tc.boundary, tc.state, tc.verdict)
			if ok || got != (protocol.OutboxDirective{}) {
				t.Fatalf("LookupOutboxTransition(%q, %q, %q) = (%+v, %v), want zero,false",
					tc.boundary, tc.state, tc.verdict, got, ok)
			}
		})
	}
}

func expectedDirective(state protocol.OutboxState, verdict protocol.AckVerdict) protocol.OutboxDirective {
	switch verdict {
	case protocol.AckAccepted, protocol.AckDuplicateNoOp, protocol.AckStaleOrDeleted:
		return protocol.OutboxDirective{NextState: protocol.OutboxSettled, ClearOutboxItem: true}
	default:
		if state == protocol.OutboxSettled {
			return protocol.OutboxDirective{NextState: protocol.OutboxSettled, ClearOutboxItem: false}
		}
		return protocol.OutboxDirective{NextState: protocol.OutboxPendingAck, ClearOutboxItem: false}
	}
}

func TestCallerPrincipal_Validate(t *testing.T) {
	t.Parallel()
	maxIdentity := "user:" + strings.Repeat("a", 256-len("user:"))
	maxBatch := strings.Repeat("b", 128)

	valid := []struct {
		name      string
		p         protocol.CallerPrincipal
		wantGov   bool
		wantValid bool
	}{
		{
			name:      "valid human user",
			p:         protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"},
			wantValid: true,
			wantGov:   true,
		},
		{
			name:      "valid human user with batch",
			p:         protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice", BatchID: "batch-1"},
			wantValid: true,
			wantGov:   true,
		},
		{
			name:      "valid user max identity length",
			p:         protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: maxIdentity, BatchID: maxBatch},
			wantValid: true,
			wantGov:   true,
		},
		{
			name:      "valid agent",
			p:         protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:extractor"},
			wantValid: true,
			wantGov:   false,
		},
		{
			name: "valid agent on behalf of user",
			p: protocol.CallerPrincipal{
				Kind:           protocol.PrincipalAgent,
				IdentityID:     "agent:extractor",
				OnBehalfOfUser: "user:alice",
				BatchID:        "batch-2",
			},
			wantValid: true,
			wantGov:   false,
		},
		{
			name:      "valid system",
			p:         protocol.CallerPrincipal{Kind: protocol.PrincipalSystem, IdentityID: "system:clock"},
			wantValid: true,
			wantGov:   false,
		},
		{
			name:      "valid system prefix-only",
			p:         protocol.CallerPrincipal{Kind: protocol.PrincipalSystem, IdentityID: "system:"},
			wantValid: true,
			wantGov:   false,
		},
		{
			name:      "valid utf8 suffix",
			p:         protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:尔雅管理员"},
			wantValid: true,
			wantGov:   true,
		},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.p.Validate()
			if tc.wantValid && err != nil {
				t.Fatalf("Validate() error = %v, want nil", err)
			}
			if got := tc.p.IsHumanGovernanceAuthorized(); got != tc.wantGov {
				t.Fatalf("IsHumanGovernanceAuthorized() = %v, want %v", got, tc.wantGov)
			}
		})
	}

	invalid := []struct {
		name string
		p    protocol.CallerPrincipal
	}{
		{name: "empty identity", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser}},
		{name: "user missing prefix", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "alice"}},
		{name: "user empty suffix", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:"}},
		{name: "user leading space", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: " user:alice"}},
		{name: "user trailing space", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice "}},
		{name: "user control char", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:ali\nce"}},
		{name: "user nul char", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:ali\x00ce"}},
		{name: "user del char", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:ali\x7fce"}},
		{name: "user too long", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: maxIdentity + "a"}},
		{name: "user with delegation", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice", OnBehalfOfUser: "user:bob"}},
		{name: "agent missing prefix", p: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "bot:extractor"}},
		{name: "agent empty suffix", p: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:"}},
		{name: "agent wrong delegation prefix", p: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:bot", OnBehalfOfUser: "agent:other"}},
		{name: "agent delegation empty suffix", p: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:bot", OnBehalfOfUser: "user:"}},
		{name: "agent delegation whitespace", p: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:bot", OnBehalfOfUser: "user:al ice"}},
		{name: "agent delegation control", p: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:bot", OnBehalfOfUser: "user:ali\tce"}},
		{name: "agent delegation unicode space", p: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:bot", OnBehalfOfUser: "user:\u00a0alice"}},
		{name: "agent identity control", p: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:bo\nt"}},
		{name: "system missing prefix", p: protocol.CallerPrincipal{Kind: protocol.PrincipalSystem, IdentityID: "root"}},
		{name: "system with delegation", p: protocol.CallerPrincipal{Kind: protocol.PrincipalSystem, IdentityID: "system:clock", OnBehalfOfUser: "user:alice"}},
		{name: "unknown kind", p: protocol.CallerPrincipal{Kind: "GUEST", IdentityID: "user:alice"}},
		{name: "empty kind", p: protocol.CallerPrincipal{Kind: "", IdentityID: "user:alice"}},
		{name: "batch too long", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice", BatchID: maxBatch + "c"}},
		{name: "batch with space", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice", BatchID: "batch 1"}},
		{name: "batch with tab", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice", BatchID: "batch\t1"}},
		{name: "batch with control", p: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice", BatchID: "batch\x001"}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.p.Validate()
			if err == nil {
				t.Fatalf("Validate() = nil, want error")
			}
			if !errors.Is(err, protocol.ErrInvalidPrincipal) {
				t.Fatalf("Validate() error = %v, want wrapping ErrInvalidPrincipal", err)
			}
			if tc.p.IsHumanGovernanceAuthorized() {
				t.Fatalf("IsHumanGovernanceAuthorized() = true, want false for invalid principal")
			}
		})
	}
}

func TestClassifyAckVerdict(t *testing.T) {
	t.Parallel()
	invokeErr := errors.New("network unreachable")
	cases := []struct {
		name      string
		boundary  protocol.HandoffBoundary
		resp      string
		invokeErr error
		want      protocol.AckVerdict
	}{
		{name: "accepted", boundary: protocol.BoundarySpaceToJournal, resp: `{"accepted":true}`, want: protocol.AckAccepted},
		{name: "ok", boundary: protocol.BoundarySpaceToJournal, resp: `{"ok":true}`, want: protocol.AckAccepted},
		{name: "ok overrides accepted false", boundary: protocol.BoundarySpaceToJournal, resp: `{"accepted":false,"ok":true}`, want: protocol.AckAccepted},
		{name: "duplicate", boundary: protocol.BoundarySpaceToJournal, resp: `{"duplicate":true}`, want: protocol.AckDuplicateNoOp},
		{name: "duplicate beats accepted", boundary: protocol.BoundarySpaceToJournal, resp: `{"duplicate":true,"accepted":true}`, want: protocol.AckDuplicateNoOp},
		{name: "stale epoch", boundary: protocol.BoundaryCatalogToSpace, resp: `{"stale_epoch":true}`, want: protocol.AckStaleOrDeleted},
		{name: "stale epoch camel", boundary: protocol.BoundaryCatalogToSpace, resp: `{"staleEpoch":true}`, want: protocol.AckStaleOrDeleted},
		{name: "ignored stale", boundary: protocol.BoundarySpaceToCatalog, resp: `{"ignored_stale":true}`, want: protocol.AckStaleOrDeleted},
		{name: "ignored stale camel", boundary: protocol.BoundarySpaceToCatalog, resp: `{"ignoredStale":true}`, want: protocol.AckStaleOrDeleted},
		{name: "poison not found snake", boundary: protocol.BoundarySymlinkProjection, resp: `{"error_code":"NOT_FOUND"}`, want: protocol.AckStaleOrDeleted},
		{name: "poison stale epoch snake", boundary: protocol.BoundarySymlinkProjection, resp: `{"error_code":"STALE_EPOCH","accepted":true}`, want: protocol.AckStaleOrDeleted},
		{name: "poison invalid input", boundary: protocol.BoundarySpaceToJournal, resp: `{"error_code":"INVALID_INPUT"}`, want: protocol.AckStaleOrDeleted},
		{name: "poison permission denied", boundary: protocol.BoundarySpaceToJournal, resp: `{"error_code":"PERMISSION_DENIED"}`, want: protocol.AckStaleOrDeleted},
		{name: "poison agent mode rejected", boundary: protocol.BoundarySpaceToJournal, resp: `{"error_code":"AGENT_MODE_REJECTED"}`, want: protocol.AckStaleOrDeleted},
		{name: "poison invalid space path", boundary: protocol.BoundarySpaceToJournal, resp: `{"error_code":"INVALID_SPACE_PATH"}`, want: protocol.AckStaleOrDeleted},
		{name: "poison camel errorCode", boundary: protocol.BoundarySpaceToJournal, resp: `{"errorCode":"PERMISSION_DENIED"}`, want: protocol.AckStaleOrDeleted},
		{name: "unknown error code accepted", boundary: protocol.BoundarySpaceToJournal, resp: `{"error_code":"INTERNAL","accepted":true}`, want: protocol.AckAccepted},
		{name: "invoke error beats accepted", boundary: protocol.BoundarySpaceToJournal, resp: `{"accepted":true}`, invokeErr: invokeErr, want: protocol.AckRetryableError},
		{name: "invalid json", boundary: protocol.BoundarySpaceToJournal, resp: `{`, want: protocol.AckRetryableError},
		{name: "empty payload", boundary: protocol.BoundarySpaceToJournal, resp: ``, want: protocol.AckRetryableError},
		{name: "empty object", boundary: protocol.BoundarySpaceToJournal, resp: `{}`, want: protocol.AckRetryableError},
		{name: "null payload", boundary: protocol.BoundarySpaceToJournal, resp: `null`, want: protocol.AckRetryableError},
		{name: "accepted false", boundary: protocol.BoundarySpaceToJournal, resp: `{"accepted":false}`, want: protocol.AckRetryableError},
		{name: "wrong field type", boundary: protocol.BoundarySpaceToJournal, resp: `{"accepted":"yes"}`, want: protocol.AckRetryableError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := protocol.ClassifyAckVerdict(tc.boundary, []byte(tc.resp), tc.invokeErr)
			if got != tc.want {
				t.Fatalf("ClassifyAckVerdict(%q) = %q, want %q", tc.resp, got, tc.want)
			}
		})
	}
}

func TestProtocol_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("Axis1_IdentityPrecedenceAndGovernance", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name      string
			principal protocol.CallerPrincipal
			wantValid bool
			wantGov   bool
		}{
			{
				name: "USER smuggling OnBehalfOfUser",
				principal: protocol.CallerPrincipal{
					Kind:           protocol.PrincipalUser,
					IdentityID:     "user:alice",
					OnBehalfOfUser: "user:mallory",
				},
				wantValid: false,
				wantGov:   false,
			},
			{
				name: "AGENT attempting human governance",
				principal: protocol.CallerPrincipal{
					Kind:           protocol.PrincipalAgent,
					IdentityID:     "agent:approver",
					OnBehalfOfUser: "user:alice",
				},
				wantValid: true,
				wantGov:   false,
			},
			{
				name: "AGENT delegation without user prefix",
				principal: protocol.CallerPrincipal{
					Kind:           protocol.PrincipalAgent,
					IdentityID:     "agent:runner",
					OnBehalfOfUser: "agent:other",
				},
				wantValid: false,
				wantGov:   false,
			},
			{
				name: "SYSTEM attempting human governance",
				principal: protocol.CallerPrincipal{
					Kind:       protocol.PrincipalSystem,
					IdentityID: "system:scheduler",
				},
				wantValid: true,
				wantGov:   false,
			},
			{
				name: "AGENT identity using USER prefix",
				principal: protocol.CallerPrincipal{
					Kind:       protocol.PrincipalAgent,
					IdentityID: "user:alice",
				},
				wantValid: false,
				wantGov:   false,
			},
			{
				name: "USER identity using AGENT prefix",
				principal: protocol.CallerPrincipal{
					Kind:       protocol.PrincipalUser,
					IdentityID: "agent:bot",
				},
				wantValid: false,
				wantGov:   false,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				err := tc.principal.Validate()
				if gotValid := err == nil; gotValid != tc.wantValid {
					t.Fatalf("Validate() err = %v, want valid=%v", err, tc.wantValid)
				}
				if gotGov := tc.principal.IsHumanGovernanceAuthorized(); gotGov != tc.wantGov {
					t.Fatalf("IsHumanGovernanceAuthorized() = %v, want %v", gotGov, tc.wantGov)
				}
			})
		}
	})

	t.Run("Axis2_FailClosedUnknownBoundariesAndPayloads", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name       string
			boundary   protocol.HandoffBoundary
			state      protocol.OutboxState
			verdict    protocol.AckVerdict
			resp       string
			wantLookup bool
			wantCls    protocol.AckVerdict
		}{
			{name: "unknown boundary", boundary: "SPACE_TO_ELSEWHERE", state: protocol.OutboxPendingAck, verdict: protocol.AckAccepted, resp: `{"accepted":true}`, wantLookup: false, wantCls: protocol.AckAccepted},
			{name: "unknown state", boundary: protocol.BoundarySpaceToJournal, state: "LOST", verdict: protocol.AckAccepted, resp: `{"accepted":true}`, wantLookup: false, wantCls: protocol.AckAccepted},
			{name: "unknown verdict", boundary: protocol.BoundarySpaceToJournal, state: protocol.OutboxPendingAck, verdict: "MAYBE", resp: `{"duplicate":true}`, wantLookup: false, wantCls: protocol.AckDuplicateNoOp},
			{name: "empty payload", boundary: protocol.BoundarySpaceToJournal, state: protocol.OutboxPendingAck, verdict: protocol.AckRetryableError, resp: ``, wantLookup: true, wantCls: protocol.AckRetryableError},
			{name: "invalid json payload", boundary: protocol.BoundarySpaceToJournal, state: protocol.OutboxPendingAck, verdict: protocol.AckRetryableError, resp: `not-json`, wantLookup: true, wantCls: protocol.AckRetryableError},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				d, ok := protocol.LookupOutboxTransition(tc.boundary, tc.state, tc.verdict)
				if tc.wantLookup {
					if !ok {
						t.Fatalf("LookupOutboxTransition(%q, %q, %q) not found", tc.boundary, tc.state, tc.verdict)
					}
				} else if ok || d != (protocol.OutboxDirective{}) {
					t.Fatalf("LookupOutboxTransition(%q, %q, %q) = (%+v, %v), want zero,false",
						tc.boundary, tc.state, tc.verdict, d, ok)
				}
				if got := protocol.ClassifyAckVerdict(tc.boundary, []byte(tc.resp), nil); got != tc.wantCls {
					t.Fatalf("ClassifyAckVerdict(%q) = %q, want %q", tc.resp, got, tc.wantCls)
				}
			})
		}
	})

	t.Run("Axis3_ArrivalOrderPrecedenceAndRetryStability", func(t *testing.T) {
		t.Parallel()
		stale := protocol.ClassifyAckVerdict(protocol.BoundarySpaceToJournal, []byte(`{"accepted":true,"error_code":"STALE_EPOCH"}`), nil)
		if stale != protocol.AckStaleOrDeleted {
			t.Fatalf("stale poison verdict = %q, want %q", stale, protocol.AckStaleOrDeleted)
		}
		dup := protocol.ClassifyAckVerdict(protocol.BoundarySpaceToJournal, []byte(`{"accepted":true,"duplicate":true}`), nil)
		if dup != protocol.AckDuplicateNoOp {
			t.Fatalf("duplicate verdict = %q, want %q", dup, protocol.AckDuplicateNoOp)
		}
		for _, boundary := range []protocol.HandoffBoundary{
			protocol.BoundarySpaceToJournal,
			protocol.BoundaryCatalogToSpace,
			protocol.BoundarySpaceToCatalog,
			protocol.BoundarySymlinkProjection,
		} {
			d, ok := protocol.LookupOutboxTransition(boundary, protocol.OutboxSettled, protocol.AckRetryableError)
			if !ok || d.NextState != protocol.OutboxSettled || d.ClearOutboxItem {
				t.Fatalf("settled retry transition(%q) = (%+v, %v), want settled without clear", boundary, d, ok)
			}
			d, ok = protocol.LookupOutboxTransition(boundary, protocol.OutboxIdle, protocol.AckRetryableError)
			if !ok || d.NextState != protocol.OutboxPendingAck || d.ClearOutboxItem {
				t.Fatalf("idle retry transition(%q) = (%+v, %v), want pending_ack", boundary, d, ok)
			}
		}
	})

	t.Run("Axis4_ControlCharacterAndLengthInjection", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name      string
			principal protocol.CallerPrincipal
		}{
			{name: "empty identity", principal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: ""}},
			{name: "newline injection", principal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice\nadmin"}},
			{name: "carriage return injection", principal: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:bot\r"}},
			{name: "tab in delegation", principal: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:bot", OnBehalfOfUser: "user:al\tice"}},
			{name: "del char in batch", principal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice", BatchID: "batch\x7f"}},
			{name: "oversized identity", principal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:" + strings.Repeat("x", 252)}},
			{name: "oversized batch", principal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice", BatchID: strings.Repeat("x", 129)}},
			{name: "padded identity", principal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: " user:alice"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if err := tc.principal.Validate(); err == nil || !errors.Is(err, protocol.ErrInvalidPrincipal) {
					t.Fatalf("Validate() error = %v, want ErrInvalidPrincipal", err)
				}
			})
		}
	})

	t.Run("Axis5_PoisonSettleVsNetworkRetryAndJSONContract", func(t *testing.T) {
		t.Parallel()
		networkErr := errors.New("connection reset")
		retryVerdict := protocol.ClassifyAckVerdict(protocol.BoundarySpaceToJournal, []byte(`{"accepted":true}`), networkErr)
		if retryVerdict != protocol.AckRetryableError {
			t.Fatalf("network error verdict = %q, want %q", retryVerdict, protocol.AckRetryableError)
		}
		directive, ok := protocol.LookupOutboxTransition(protocol.BoundarySpaceToJournal, protocol.OutboxPendingAck, retryVerdict)
		if !ok || directive.NextState != protocol.OutboxPendingAck || directive.ClearOutboxItem {
			t.Fatalf("retry directive = (%+v, %v), want pending_ack without clear", directive, ok)
		}

		poison := protocol.ClassifyAckVerdict(protocol.BoundarySpaceToJournal, []byte(`{"error_code":"NOT_FOUND"}`), nil)
		if poison != protocol.AckStaleOrDeleted {
			t.Fatalf("poison verdict = %q, want %q", poison, protocol.AckStaleOrDeleted)
		}
		poisonDirective, ok := protocol.LookupOutboxTransition(protocol.BoundarySpaceToJournal, protocol.OutboxPendingAck, poison)
		if !ok || poisonDirective.NextState != protocol.OutboxSettled || !poisonDirective.ClearOutboxItem {
			t.Fatalf("poison directive = (%+v, %v), want settled+clear", poisonDirective, ok)
		}

		createdAt := time.Date(2026, 12, 19, 7, 0, 0, 0, time.UTC)
		env := protocol.OutboxEnvelope{
			MessageID:       "m-1",
			Boundary:        protocol.BoundarySpaceToJournal,
			SenderActorType: "SpaceActor",
			SenderActorID:   "/general",
			TargetActorType: "EventJournalActor",
			TargetActorID:   "global",
			TargetMethod:    "Append",
			Principal: &protocol.CallerPrincipal{
				Kind:           protocol.PrincipalAgent,
				IdentityID:     "agent:bot",
				OnBehalfOfUser: "user:alice",
				BatchID:        "b-1",
			},
			Payload:   json.RawMessage(`{"event":"claim","id":"c1"}`),
			CreatedAt: createdAt,
		}
		wantJSON := `{"message_id":"m-1","boundary":"SPACE_TO_JOURNAL","sender_actor_type":"SpaceActor","sender_actor_id":"/general","target_actor_type":"EventJournalActor","target_actor_id":"global","target_method":"Append","principal":{"kind":"AGENT","identity_id":"agent:bot","on_behalf_of_user":"user:alice","batch_id":"b-1"},"payload":{"event":"claim","id":"c1"},"created_at":"2026-12-19T07:00:00Z"}`
		raw, err := json.Marshal(env)
		if err != nil {
			t.Fatalf("json.Marshal() error = %v", err)
		}
		if string(raw) != wantJSON {
			t.Fatalf("JSON shape = %s\nwant        = %s", raw, wantJSON)
		}
		var decoded protocol.OutboxEnvelope
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("json.Unmarshal() error = %v", err)
		}
		rawAgain, err := json.Marshal(decoded)
		if err != nil {
			t.Fatalf("second json.Marshal() error = %v", err)
		}
		if string(rawAgain) != wantJSON {
			t.Fatalf("round-trip JSON = %s\nwant             = %s", rawAgain, wantJSON)
		}
		if decoded.Principal == nil || *decoded.Principal != *env.Principal {
			t.Fatalf("principal round-trip mismatch: %+v", decoded.Principal)
		}
		if string(decoded.Payload) != string(env.Payload) {
			t.Fatalf("payload round-trip = %s, want %s", decoded.Payload, env.Payload)
		}
		if !decoded.CreatedAt.Equal(createdAt) {
			t.Fatalf("created_at round-trip = %s, want %s", decoded.CreatedAt, createdAt)
		}

		noPrincipal := env
		noPrincipal.Principal = nil
		unknownEnvRaw, err := json.Marshal(noPrincipal)
		if err != nil {
			t.Fatalf("json.Marshal(no principal) error = %v", err)
		}
		if strings.Contains(string(unknownEnvRaw), `"principal"`) {
			t.Fatalf("nil principal must be omitted, got %s", unknownEnvRaw)
		}
		wake, err := json.Marshal(protocol.WakeEnvelope{
			TargetActorType: "SpaceActor",
			TargetActorID:   "/general",
			TargetMethod:    "DrainOutbox",
		})
		if err != nil {
			t.Fatalf("json.Marshal(wake) error = %v", err)
		}
		wantWake := `{"target_actor_type":"SpaceActor","target_actor_id":"/general","target_method":"DrainOutbox"}`
		if string(wake) != wantWake {
			t.Fatalf("wake JSON = %s, want %s", wake, wantWake)
		}
	})
}
