package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

func sp023AdminPrincipal() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
}

func sp023AgentPrincipal(batchID string) protocol.CallerPrincipal {
	return protocol.CallerPrincipal{
		Kind:           protocol.PrincipalAgent,
		IdentityID:     "agent:bot1",
		OnBehalfOfUser: "user:alice",
		BatchID:        batchID,
	}
}

func sp023CreateSpace(t *testing.T, api *testAPI, headers map[string]string, path string, mode domain.AgentMode) {
	t.Helper()
	body := map[string]any{"space_path": path}
	if mode != "" {
		body["explicit_mode"] = string(mode)
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/spaces", headers, body, http.StatusCreated)
}

func sp023SetupAgent(t *testing.T, api *testAPI, admin map[string]string, batchID string) map[string]string {
	t.Helper()
	grantTestPermission(t, api, admin, "/", "user:alice", int(domain.PermAll))
	grantTestPermission(t, api, admin, "/", "agent:bot1", int(domain.PermRead|domain.PermWrite))
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin,
		map[string]any{
			"agent_id":         "agent:bot1",
			"max_perm":         int(domain.PermRead | domain.PermWrite),
			"allowed_prefixes": []string{"/"},
		}, http.StatusOK)
	headers := headersFor(protocol.PrincipalAgent, "agent:bot1")
	headers[server.HeaderOnBehalfOf] = "user:alice"
	headers[server.HeaderBatchID] = batchID
	return headers
}

func sp023ScalarTerm(name string, arity int, origin string) domain.TermDef {
	roles := make([]domain.RoleDef, arity)
	for i := range roles {
		kind := "string"
		if i == 0 {
			kind = "person"
		}
		roles[i] = domain.RoleDef{Name: string(rune('a' + i)), EntityKind: kind}
	}
	return domain.TermDef{
		Name: name, Kind: domain.TermPredicate, Roles: roles,
		PublicBaseline: name == "public_note",
		Lifecycle:      domain.LifecycleActive, OriginSpace: origin, Version: 1,
	}
}

func sp023OntologyWrite(origin string, rules ...domain.RuleDef) domain.WriteMutation {
	predicates := []struct {
		name  string
		arity int
	}{
		{"removal", 2}, {"actor", 2}, {"passed_by", 2}, {"took_part", 2},
		{"custody_authorized", 2}, {"received_money", 2}, {"risk", 1},
		{"incident", 1}, {"exposure", 1}, {"derived", 1}, {"marker", 1},
		{"flagged", 1}, {"public_note", 2}, {"prefers", 2}, {"private_call", 2},
	}
	terms := make([]domain.TermDef, 0, len(predicates)+1)
	terms = append(terms, domain.TermDef{
		Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive,
		OriginSpace: origin, Version: 1,
	})
	for _, pred := range predicates {
		terms = append(terms, sp023ScalarTerm(pred.name, pred.arity, origin))
	}
	for i := range rules {
		if rules[i].Lifecycle == "" {
			rules[i].Lifecycle = domain.LifecycleActive
		}
		if rules[i].OriginSpace == "" {
			rules[i].OriginSpace = origin
		}
		if rules[i].Version == 0 {
			rules[i].Version = 1
		}
	}
	return domain.WriteMutation{Terms: terms, Rules: rules}
}

func sp023MutationBody(spacePath, summary string, mut domain.WriteMutation) map[string]any {
	return map[string]any{
		"space_path": spacePath,
		"summary":    summary,
		"mutation":   mut,
	}
}

func sp023PostMutation(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	body any,
	wantStatus int,
) space.ApplyMutationResp {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/mutations", headers, body)
	if status != wantStatus {
		t.Fatalf("POST /spaces/mutations status = %d body=%s, want %d", status, raw, wantStatus)
	}
	var resp space.ApplyMutationResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode ApplyMutationResp: %v body=%s", err, raw)
	}
	return resp
}

func sp023Query(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	body map[string]any,
) space.QuerySpaceResp {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/query", headers, body)
	if status != http.StatusOK {
		t.Fatalf("POST /spaces/query status = %d body=%s, want 200", status, raw)
	}
	var resp space.QuerySpaceResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode QuerySpaceResp: %v body=%s", err, raw)
	}
	return resp
}

func sp023EvalSnapshot(t *testing.T, api *testAPI, headers map[string]string, spacePath string) domain.EvalSnapshot {
	t.Helper()
	resp := sp023Query(t, api, headers, map[string]any{
		"space_path": spacePath,
		"kind":       "EVAL_SNAPSHOT",
	})
	if resp.Snapshot == nil {
		t.Fatalf("EVAL_SNAPSHOT %s returned nil snapshot", spacePath)
	}
	return *resp.Snapshot
}

func sp023SeedObservationAndMention(
	spacePath string,
	seqPrefix string,
	mentionID string,
	author protocol.CallerPrincipal,
	withClaimID string,
	predicate string,
	args []string,
) domain.WriteMutation {
	obsID := "obs_" + seqPrefix
	mut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: obsID, SpacePath: spacePath, SourceID: "src-" + obsID,
			SourceKind: domain.SourceDirectRecord, Excerpt: "evidence " + seqPrefix,
			Author: author,
		}},
		Mentions: []domain.ScopedMention{{
			ID: mentionID, ObsID: obsID, EntityKind: "person", SurfaceText: mentionID,
		}},
	}
	if withClaimID != "" {
		mut.Claims = []domain.Claim{{
			ID: withClaimID, ObsID: obsID, Predicate: predicate,
			ArgMentionIDs: args, Polarity: domain.PolarityPositive, Author: author,
		}}
	}
	return mut
}

func sp023ClaimOnlyMutation(
	claimID, obsID, predicate string,
	args []string,
	author protocol.CallerPrincipal,
) domain.WriteMutation {
	return domain.WriteMutation{Claims: []domain.Claim{{
		ID: claimID, ObsID: obsID, Predicate: predicate,
		ArgMentionIDs: args, Polarity: domain.PolarityPositive, Author: author,
	}}}
}

func TestSpaceAPI_FourNumbersAndWikipediaGovernanceOverHTTP(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	adminPrincipal := sp023AdminPrincipal()
	sp023CreateSpace(t, api, admin, "/case", domain.AgentModeReviewRequired)
	rule := domain.RuleDef{
		ID: "r_took_part", MangleClause: "took_part(P, I) :- removal(E, I), actor(E, P).",
	}
	sp023PostMutation(t, api, admin, sp023MutationBody("/case", "register ontology",
		sp023OntologyWrite("/case", rule)), http.StatusOK)

	story := domain.WriteMutation{
		Observations: []domain.Observation{
			{ID: "obs_removal", SpacePath: "/case", SourceID: "src-removal",
				SourceKind: domain.SourceDirectRecord, Excerpt: "removal record", Author: adminPrincipal},
			{ID: "obs_actor", SpacePath: "/case", SourceID: "src-actor",
				SourceKind: domain.SourceFirsthandWitness, Excerpt: "actor witness", Author: adminPrincipal},
		},
		Claims: []domain.Claim{
			{ID: "c_removal", ObsID: "obs_removal", Predicate: "removal",
				ArgMentionIDs: []string{"m:r1", "B1"}, Polarity: domain.PolarityPositive, Author: adminPrincipal},
			{ID: "c_actor_a", ObsID: "obs_actor", Predicate: "actor",
				ArgMentionIDs: []string{"m:r1", "m:a"}, Polarity: domain.PolarityPositive, Author: adminPrincipal},
			{ID: "c_actor_b", ObsID: "obs_actor", Predicate: "actor",
				ArgMentionIDs: []string{"m:r1", "m:b"}, Polarity: domain.PolarityPositive, Author: adminPrincipal},
			{ID: "c_actor_c", ObsID: "obs_actor", Predicate: "actor",
				ArgMentionIDs: []string{"m:r1", "m:c"}, Polarity: domain.PolarityPositive, Author: adminPrincipal},
			{ID: "c_actor_d", ObsID: "obs_actor", Predicate: "actor",
				ArgMentionIDs: []string{"m:r1", "m:d"}, Polarity: domain.PolarityPositive, Author: adminPrincipal},
			{ID: "c_passed_e", ObsID: "obs_actor", Predicate: "passed_by",
				ArgMentionIDs: []string{"m:r1", "m:e"}, Polarity: domain.PolarityPositive, Author: adminPrincipal},
		},
	}
	for _, id := range []string{"m:r1", "m:a", "m:b", "m:c", "m:d", "m:e"} {
		story.Mentions = append(story.Mentions, domain.ScopedMention{
			ID: id, ObsID: "obs_actor", EntityKind: "person", SurfaceText: id,
		})
	}
	sp023PostMutation(t, api, admin, sp023MutationBody("/case", "four numbers story", story), http.StatusOK)
	snap := sp023EvalSnapshot(t, api, admin, "/case")
	for _, actor := range []string{"m:a", "m:b", "m:c", "m:d"} {
		fact := domain.QueryFactStatus(snap, "took_part", actor, "B1")
		if fact.Status != domain.StatusSupported {
			t.Fatalf("took_part(%s,B1) status = %s, want SUPPORTED", actor, fact.Status)
		}
	}
	if got := domain.QueryFactStatus(snap, "took_part", "m:e", "B1").Status; got != domain.StatusUnknown {
		t.Fatalf("took_part(m:e,B1) status = %s, want UNKNOWN", got)
	}

	contested := domain.WriteMutation{
		Observations: []domain.Observation{
			{ID: "obs_w1", SpacePath: "/case", SourceID: "src-w1",
				SourceKind: domain.SourceDirectRecord, Excerpt: "paid", Author: adminPrincipal},
			{ID: "obs_w2", SpacePath: "/case", SourceID: "src-w2",
				SourceKind: domain.SourceDirectRecord, Excerpt: "did not pay", Author: adminPrincipal},
		},
		Claims: []domain.Claim{
			{ID: "c_money_pos", ObsID: "obs_w1", Predicate: "received_money",
				ArgMentionIDs: []string{"m:d", "B1"}, Polarity: domain.PolarityPositive, Author: adminPrincipal},
			{ID: "c_money_neg", ObsID: "obs_w2", Predicate: "received_money",
				ArgMentionIDs: []string{"m:d", "B1"}, Polarity: domain.PolarityNegative, Author: adminPrincipal},
		},
	}
	for i := 1; i <= 3; i++ {
		obsID := "obs_rep_" + string(rune('0'+i))
		claimID := "c_money_rep_" + string(rune('0'+i))
		contested.Observations = append(contested.Observations, domain.Observation{
			ID: obsID, SpacePath: "/case", SourceID: "src-" + obsID,
			SourceKind: domain.SourceHearsayRepost, CitesObsIDs: []string{"obs_w1"},
			Excerpt: "repost " + obsID, Author: adminPrincipal,
		})
		contested.Claims = append(contested.Claims, domain.Claim{
			ID: claimID, ObsID: obsID, Predicate: "received_money",
			ArgMentionIDs: []string{"m:d", "B1"}, Polarity: domain.PolarityPositive, Author: adminPrincipal,
		})
	}
	sp023PostMutation(t, api, admin, sp023MutationBody("/case", "contested 3:1 reports", contested), http.StatusOK)
	snap = sp023EvalSnapshot(t, api, admin, "/case")
	money := domain.QueryFactStatus(snap, "received_money", "m:d", "B1")
	if money.Status != domain.StatusContested {
		t.Fatalf("received_money status = %s, want CONTESTED", money.Status)
	}
	if !slices.Equal(money.SupportingRootObsIDs, []string{"obs_w1"}) {
		t.Fatalf("received_money supporting roots = %v, want collapsed [obs_w1]", money.SupportingRootObsIDs)
	}
	if !slices.Equal(money.RefutingRootObsIDs, []string{"obs_w2"}) {
		t.Fatalf("received_money refuting roots = %v, want [obs_w2]", money.RefutingRootObsIDs)
	}

	if err := api.cluster.WaitOutboxDrained(10 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained before receipt seed: %v", err)
	}
	const receiptID = "rcpt_w1"
	sp023SeedReceipt(t, api, "/case", domain.JudgmentReceipt{
		ID: receiptID, Summary: "saved received_money judgment",
		DependedFactKeys: []string{domain.CanonicalFactKey("received_money", []string{"m:d", "B1"})},
		DependedObsIDs:   []string{"obs_w1"},
	})
	rawSeeded := sp023Query(t, api, admin, map[string]any{"space_path": "/case", "kind": "RAW_STATE"})
	if _, ok := rawSeeded.State.Receipts[receiptID]; !ok {
		t.Fatalf("seeded receipt missing from RAW_STATE: %+v", rawSeeded.State.Receipts)
	}
	retract := domain.WriteMutation{Tombstones: []domain.Tombstone{{
		ID: "tb_w1", TargetKind: domain.TargetObservation, TargetID: "obs_w1",
		Reason: "witness recanted", Author: adminPrincipal,
	}}}
	retractResp := sp023PostMutation(t, api, admin, sp023MutationBody("/case", "retract witness", retract), http.StatusOK)
	if !slices.Contains(retractResp.Result.FlaggedReceiptIDs, receiptID) {
		t.Fatalf("retraction flagged receipts = %v, want %s", retractResp.Result.FlaggedReceiptIDs, receiptID)
	}
	rawAfterRetract := sp023Query(t, api, admin, map[string]any{"space_path": "/case", "kind": "RAW_STATE"})
	if rawAfterRetract.State == nil {
		t.Fatalf("RAW_STATE after retraction missing state")
	}
	flagged, ok := rawAfterRetract.State.Receipts[receiptID]
	if !ok || !flagged.NeedsReview || strings.TrimSpace(flagged.ReviewReason) == "" {
		t.Fatalf("persisted receipt = %+v ok=%v, want NeedsReview with reason", flagged, ok)
	}
	snap = sp023EvalSnapshot(t, api, admin, "/case")
	if got := domain.QueryFactStatus(snap, "received_money", "m:d", "B1").Status; got != domain.StatusRefuted {
		t.Fatalf("received_money after retraction = %s, want REFUTED", got)
	}
	if got := domain.QueryFactStatus(snap, "took_part", "m:d", "B1").Status; got != domain.StatusSupported {
		t.Fatalf("independently grounded took_part(m:d,B1) = %s, want SUPPORTED", got)
	}
	diff := sp023Query(t, api, admin, map[string]any{
		"space_path": "/case", "kind": "REVISION_DIFF", "from_rev_id": 3, "to_rev_id": 4,
	})
	if diff.Diff == nil || len(diff.Diff.Changes) == 0 {
		t.Fatalf("REVISION_DIFF 3..4 returned no changes: %+v", diff.Diff)
	}

	sp023CreateSpace(t, api, admin, "/ops-review", domain.AgentModeReviewRequired)
	sp023PostMutation(t, api, admin, sp023MutationBody("/ops-review", "register ontology",
		sp023OntologyWrite("/ops-review")), http.StatusOK)
	sp023PostMutation(t, api, admin, sp023MutationBody("/ops-review", "seed mention",
		sp023SeedObservationAndMention("/ops-review", "review_seed", "m:seed", adminPrincipal, "", "", nil)),
		http.StatusOK)
	agent := sp023SetupAgent(t, api, admin, "batch-bad-99")
	agentPrincipal := sp023AgentPrincipal("batch-bad-99")

	queued := sp023PostMutation(t, api, agent, sp023MutationBody("/ops-review", "agent claim",
		sp023ClaimOnlyMutation("claim-review-1", "obs_review_seed", "flagged", []string{"m:seed"}, agentPrincipal)),
		http.StatusAccepted)
	if queued.Result.Outcome != domain.OutcomeQueuedForReview || queued.Result.Pending == nil {
		t.Fatalf("agent review enqueue = %+v, want QUEUED_FOR_REVIEW with pending", queued.Result)
	}
	pendingID := queued.Result.Pending.ID
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/pending/"+pendingID+"/review", admin,
		map[string]any{"space_path": "/ops-review", "approve": true, "comment": "   "})
	assertAPIError(t, status, http.StatusBadRequest, "REVIEW_COMMENT_REQUIRED", raw)
	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/pending/"+pendingID+"/review", agent,
		map[string]any{"space_path": "/ops-review", "approve": true, "comment": "self approve"})
	assertAPIError(t, status, http.StatusForbidden, "PERMISSION_DENIED", raw)
	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/pending/"+pendingID+"/review", admin,
		map[string]any{"space_path": "/ops-review", "approve": true, "comment": "证据充分，同意入库"})
	if status != http.StatusOK {
		t.Fatalf("review approve status = %d body=%s", status, raw)
	}
	var reviewResp space.ReviewPendingResp
	if err := json.Unmarshal(raw, &reviewResp); err != nil || !reviewResp.Accepted ||
		reviewResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("review approve resp = %+v err=%v", reviewResp, err)
	}
	snap = sp023EvalSnapshot(t, api, admin, "/ops-review")
	if got := domain.QueryFactStatus(snap, "flagged", "m:seed").Status; got != domain.StatusSupported {
		t.Fatalf("approved flagged fact = %s, want SUPPORTED", got)
	}

	sp023CreateSpace(t, api, admin, "/ops-auto", domain.AgentModeAutopilot)
	sp023PostMutation(t, api, admin, sp023MutationBody("/ops-auto", "register ontology",
		sp023OntologyWrite("/ops-auto")), http.StatusOK)
	sp023PostMutation(t, api, admin, sp023MutationBody("/ops-auto", "seed mention",
		sp023SeedObservationAndMention("/ops-auto", "auto_seed", "m:auto_seed", adminPrincipal, "", "", nil)),
		http.StatusOK)
	botWrite := sp023PostMutation(t, api, agent, sp023MutationBody("/ops-auto", "faulty batch",
		sp023SeedObservationAndMention("/ops-auto", "bot_bad", "m:bot_bad", agentPrincipal,
			"claim-bot-bad", "flagged", []string{"m:bot_bad"})), http.StatusOK)
	if botWrite.Result.Revision == nil || !botWrite.Result.Revision.IsBot ||
		botWrite.Result.Revision.BatchID != "batch-bad-99" {
		t.Fatalf("autopilot bot revision = %+v", botWrite.Result.Revision)
	}
	botRevID := botWrite.Result.Revision.RevID
	mustAPICommand(t, api, http.MethodPut, "/api/v1/spaces/mode", admin,
		map[string]any{"space_path": "/ops-auto", "explicit_mode": "REVIEW_REQUIRED"}, http.StatusOK)
	pendingWrite := sp023PostMutation(t, api, agent, sp023MutationBody("/ops-auto", "reviewed claim",
		sp023ClaimOnlyMutation("claim-approved-1", "obs_auto_seed", "flagged",
			[]string{"m:auto_seed"}, agentPrincipal)), http.StatusAccepted)
	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/pending/"+pendingWrite.Result.Pending.ID+"/review",
		admin, map[string]any{"space_path": "/ops-auto", "approve": true, "comment": "人工核验通过"})
	if status != http.StatusOK {
		t.Fatalf("ops-auto review approve status = %d body=%s", status, raw)
	}
	var approvedResp space.ReviewPendingResp
	if err := json.Unmarshal(raw, &approvedResp); err != nil {
		t.Fatalf("decode approved: %v body=%s", err, raw)
	}
	if approvedResp.Result.Revision == nil || approvedResp.Result.Revision.ApprovedBy == nil {
		t.Fatalf("approved revision missing reviewer annotation: %+v", approvedResp.Result.Revision)
	}
	approvedRevID := approvedResp.Result.Revision.RevID

	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/rollback-bot", agent,
		map[string]any{"space_path": "/ops-auto", "req": domain.BotRollbackReq{
			AgentIdentity: "agent:bot1", BatchID: "batch-bad-99", Reason: "agent cannot rollback",
		}})
	assertAPIError(t, status, http.StatusForbidden, "PERMISSION_DENIED", raw)
	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/rollback-bot", admin,
		map[string]any{"space_path": "/ops-auto", "req": domain.BotRollbackReq{
			AgentIdentity: "agent:bot1", BatchID: "batch-bad-99", Reason: "回退故障批次",
		}})
	if status != http.StatusOK {
		t.Fatalf("rollback-bot status = %d body=%s", status, raw)
	}
	var rollbackResp space.RollbackBotResp
	if err := json.Unmarshal(raw, &rollbackResp); err != nil || !rollbackResp.Accepted {
		t.Fatalf("rollback-bot resp = %+v err=%v", rollbackResp, err)
	}
	if !slices.Contains(rollbackResp.Result.RolledBackRevIDs, botRevID) {
		t.Fatalf("rolled back ids = %v, want bot rev %d", rollbackResp.Result.RolledBackRevIDs, botRevID)
	}
	if !slices.Contains(rollbackResp.Result.SkippedApprovedIDs, approvedRevID) {
		t.Fatalf("skipped approved ids = %v, want approved rev %d",
			rollbackResp.Result.SkippedApprovedIDs, approvedRevID)
	}
	snap = sp023EvalSnapshot(t, api, admin, "/ops-auto")
	if got := domain.QueryFactStatus(snap, "flagged", "m:bot_bad").Status; got == domain.StatusSupported {
		t.Fatalf("faulty bot claim still SUPPORTED after rollback")
	}
	if got := domain.QueryFactStatus(snap, "flagged", "m:auto_seed").Status; got != domain.StatusSupported {
		t.Fatalf("human-approved claim = %s, want SUPPORTED after rollback", got)
	}
}

func TestSpaceAPI_RWSymlinkDirectWriteThroughAndPreviewZeroLeakage(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	adminPrincipal := sp023AdminPrincipal()
	for _, path := range []string{
		"/china", "/china/pudong", "/overseas", "/overseas/sg", "/overseas/ro",
		"/sales", "/internal", "/internal/hr",
	} {
		sp023CreateSpace(t, api, admin, path, domain.AgentModeAutopilot)
	}
	for _, path := range []string{"/china/pudong", "/overseas/sg", "/sales", "/internal/hr"} {
		sp023PostMutation(t, api, admin, sp023MutationBody(path, "register ontology",
			sp023OntologyWrite(path)), http.StatusOK)
	}

	visibleSeed := sp023SeedObservationAndMention("/sales", "sales_shared", "person:shared",
		adminPrincipal, "claim_sales_shared", "public_note", []string{"person:shared", "safe"})
	sp023PostMutation(t, api, admin, sp023MutationBody("/sales", "seed visible entity", visibleSeed), http.StatusOK)
	hrShared := sp023SeedObservationAndMention("/internal/hr", "hr_shared", "person:shared",
		adminPrincipal, "claim_hr_shared", "public_note", []string{"person:shared", "safe"})
	sp023PostMutation(t, api, admin, sp023MutationBody("/internal/hr", "seed shared in hr", hrShared), http.StatusOK)
	hrSecret := sp023SeedObservationAndMention("/internal/hr", "hr_secret", "person:secret",
		adminPrincipal, "claim_hr_secret", "public_note", []string{"person:secret", "classified"})
	sp023PostMutation(t, api, admin, sp023MutationBody("/internal/hr", "seed secret in hr", hrSecret), http.StatusOK)
	setTestVaultFence(t, api, admin, "/internal/hr", true)
	if err := api.cluster.WaitOutboxDrained(10 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}

	status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", admin,
		map[string]any{"entity_id": "person:secret"})
	assertAPIError(t, status, http.StatusNotFound, "ENTITY_NOT_FOUND", raw)
	if _, leaked := rawJSONObject(t, raw)["restricted_refs"]; leaked {
		t.Fatalf("zero-leak preview exposed restricted_refs: %s", raw)
	}
	status, raw = api.do(t, http.MethodPost, "/api/v1/entities/preview", admin,
		map[string]any{"entity_id": "person:shared"})
	if status != http.StatusOK {
		t.Fatalf("preview shared status = %d body=%s", status, raw)
	}
	var preview domain.GraphPreviewResp
	if err := json.Unmarshal(raw, &preview); err != nil {
		t.Fatalf("decode preview: %v body=%s", err, raw)
	}
	if preview.RestrictedRefs != 1 {
		t.Fatalf("preview restricted_refs = %d, want 1 body=%s", preview.RestrictedRefs, raw)
	}
	if len(preview.VisibleFootprints) == 0 {
		t.Fatalf("preview visible_footprints empty: %s", raw)
	}

	link := domain.SymlinkDef{
		LinkID: "link-zhang", ViaSpacePath: "/overseas/sg", HostSpacePath: "/china/pudong",
		EntityID: "person:zhang", Mode: domain.SymlinkRW,
		AllowedPredicates: []string{"public_note", "prefers"}, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, link, http.StatusCreated)
	hostMut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs_host_zhang", SpacePath: "/china/pudong", SourceID: "src-host-zhang",
			SourceKind: domain.SourceDirectRecord, Excerpt: "host record", Author: adminPrincipal,
		}},
		Mentions: []domain.ScopedMention{{
			ID: "person:zhang", ObsID: "obs_host_zhang", EntityKind: "person", SurfaceText: "张三",
		}},
		Claims: []domain.Claim{
			{ID: "claim_host_public", ObsID: "obs_host_zhang", Predicate: "public_note",
				ArgMentionIDs: []string{"person:zhang", "safe"}, Polarity: domain.PolarityPositive, Author: adminPrincipal},
			{ID: "claim_host_prefers", ObsID: "obs_host_zhang", Predicate: "prefers",
				ArgMentionIDs: []string{"person:zhang", "tea"}, Polarity: domain.PolarityPositive, Author: adminPrincipal},
		},
	}
	writeBody := map[string]any{
		"space_path":             "/overseas/sg",
		"via_symlink_link_id":    "link-zhang",
		"expected_symlink_epoch": 1,
		"summary":                "write through RW symlink",
		"mutation":               hostMut,
	}
	writeResp := sp023PostMutation(t, api, admin, writeBody, http.StatusOK)
	if !writeResp.Accepted || writeResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("write-through resp = %+v", writeResp)
	}
	if err := api.cluster.WaitOutboxDrained(10 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	hostSnap := sp023EvalSnapshot(t, api, admin, "/china/pudong")
	if got := domain.QueryFactStatus(hostSnap, "public_note", "person:zhang", "safe").Status; got != domain.StatusSupported {
		t.Fatalf("host public_note = %s, want SUPPORTED", got)
	}
	viaSnap := sp023EvalSnapshot(t, api, admin, "/overseas/sg")
	if got := domain.QueryFactStatus(viaSnap, "public_note", "person:zhang", "safe").Status; got != domain.StatusSupported {
		t.Fatalf("via projected public_note = %s, want SUPPORTED", got)
	}
	rawResp := sp023Query(t, api, admin, map[string]any{"space_path": "/china/pudong", "kind": "RAW_STATE"})
	if rawResp.State == nil || len(rawResp.State.Revisions) == 0 {
		t.Fatalf("host raw state missing revisions")
	}
	lastRev := rawResp.State.Revisions[len(rawResp.State.Revisions)-1]
	if lastRev.ViaSymlink != "/overseas/sg" {
		t.Fatalf("host revision ViaSymlink = %q, want /overseas/sg", lastRev.ViaSymlink)
	}

	roLink := domain.SymlinkDef{
		LinkID: "link-ro", ViaSpacePath: "/overseas/ro", HostSpacePath: "/china/pudong",
		EntityID: "person:zhang", Mode: domain.SymlinkRO,
		AllowedPredicates: []string{"public_note"}, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, roLink, http.StatusCreated)
	roBody := map[string]any{
		"space_path": "/overseas/ro", "via_symlink_link_id": "link-ro",
		"expected_symlink_epoch": 1, "summary": "ro attempt", "mutation": hostMut,
	}
	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/mutations", admin, roBody)
	assertAPIError(t, status, http.StatusForbidden, "SYMLINK_READ_ONLY", raw)
	staleBody := map[string]any{
		"space_path": "/overseas/sg", "via_symlink_link_id": "link-zhang",
		"expected_symlink_epoch": 99, "summary": "stale attempt", "mutation": hostMut,
	}
	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/mutations", admin, staleBody)
	assertAPIError(t, status, http.StatusConflict, "STALE_EPOCH", raw)
}

func TestSpaceAPI_HoistAndCoordination(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	adminPrincipal := sp023AdminPrincipal()
	sp023CreateSpace(t, api, admin, "/org", domain.AgentModeAutopilot)
	sp023CreateSpace(t, api, admin, "/org/team", domain.AgentModeAutopilot)
	sp023CreateSpace(t, api, admin, "/portal", domain.AgentModeAutopilot)
	for _, path := range []string{"/org", "/org/team"} {
		sp023PostMutation(t, api, admin, sp023MutationBody(path, "register ontology",
			sp023OntologyWrite(path)), http.StatusOK)
	}
	childSeed := sp023SeedObservationAndMention("/org/team", "team_zhang", "person:zhang",
		adminPrincipal, "claim-team-1", "public_note", []string{"person:zhang", "safe"})
	sp023PostMutation(t, api, admin, sp023MutationBody("/org/team", "seed child entity", childSeed), http.StatusOK)
	link := domain.SymlinkDef{
		LinkID: "link-portal", ViaSpacePath: "/portal", HostSpacePath: "/org/team",
		EntityID: "person:zhang", Mode: domain.SymlinkRW,
		AllowedPredicates: []string{"public_note"}, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, link, http.StatusCreated)
	hoistBody := map[string]any{
		"child_space_path": "/org/team", "ancestor_space_path": "/org", "op_id": "op-hoist-1",
		"hoist": domain.HoistEntityReq{
			CanonicalEntityID: "person:zhang", GlobalAnchorID: "anchor:client_zhang",
			SelectedClaimIDs: []string{"claim-team-1"}, Summary: "公开事实上提",
		},
	}
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", admin, hoistBody)
	if status != http.StatusOK {
		t.Fatalf("hoist status = %d body=%s", status, raw)
	}
	var hoistResp space.ApplyMutationResp
	if err := json.Unmarshal(raw, &hoistResp); err != nil || !hoistResp.Accepted {
		t.Fatalf("hoist resp = %+v err=%v body=%s", hoistResp, err, raw)
	}
	if err := api.cluster.WaitOutboxDrained(10 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	catEnv, _ := fetchCatalog(t, api, admin)
	gotLink, ok := catEnv.Catalog.Symlinks["link-portal"]
	if !ok || !gotLink.Active || gotLink.HostSpacePath != "/org" ||
		gotLink.EntityID != "anchor:client_zhang" || gotLink.Epoch != 2 {
		t.Fatalf("redirected symlink = %+v ok=%v, want /org anchor:client_zhang epoch 2", gotLink, ok)
	}
	snap := sp023EvalSnapshot(t, api, admin, "/org")
	if got := domain.QueryFactStatus(snap, "public_note", "anchor:client_zhang", "safe").Status; got != domain.StatusSupported {
		t.Fatalf("ancestor hoisted public_note = %s, want SUPPORTED", got)
	}

	begin, err := api.cluster.Catalog().BeginCoordination(context.Background(), catalog.BeginCoordReq{
		OpID: "op-held", Actor: adminPrincipal, SpacePath: "/org",
	})
	if err != nil || !begin.Started {
		t.Fatalf("hold coordination = %+v err=%v", begin, err)
	}
	defer func() {
		_, _ = api.cluster.Catalog().FinishCoordination(context.Background(),
			catalog.FinishCoordReq{OpID: "op-held", Abort: true})
	}()
	busyBody := map[string]any{
		"child_space_path": "/org/team", "ancestor_space_path": "/org", "op_id": "op-hoist-busy",
		"hoist": domain.HoistEntityReq{
			CanonicalEntityID: "person:zhang", GlobalAnchorID: "anchor:client_zhang",
			Summary: "busy check",
		},
	}
	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/hoist", admin, busyBody)
	assertAPIError(t, status, http.StatusConflict, "COORDINATION_BUSY", raw)
}

func TestSpaceAPI_Adversarial(t *testing.T) {
	t.Parallel()
	admin := adminHeaders()
	cases := []struct {
		name       string
		prepare    func(t *testing.T, api *testAPI, admin map[string]string)
		method     string
		path       string
		headers    func() map[string]string
		body       func() any
		wantStatus int
		wantCode   string
	}{
		{
			name: "no-read query is denied",
			prepare: func(t *testing.T, api *testAPI, admin map[string]string) {
				sp023CreateSpace(t, api, admin, "/private", domain.AgentModeAutopilot)
			},
			method: http.MethodPost, path: "/api/v1/spaces/query",
			headers: func() map[string]string { return headersFor(protocol.PrincipalUser, "user:alice") },
			body: func() any {
				return map[string]any{"space_path": "/private", "kind": "RAW_STATE"}
			},
			wantStatus: http.StatusForbidden, wantCode: "PERMISSION_DENIED",
		},
		{
			name: "downward hoist is forbidden",
			prepare: func(t *testing.T, api *testAPI, admin map[string]string) {
				sp023CreateSpace(t, api, admin, "/org", domain.AgentModeAutopilot)
				sp023CreateSpace(t, api, admin, "/org/team", domain.AgentModeAutopilot)
			},
			method: http.MethodPost, path: "/api/v1/spaces/hoist", headers: adminHeaders,
			body: func() any {
				return map[string]any{
					"child_space_path": "/org", "ancestor_space_path": "/org/team",
					"op_id": "op-down", "hoist": domain.HoistEntityReq{
						CanonicalEntityID: "person:zhang", GlobalAnchorID: "anchor:zhang",
						Summary: "downward",
					},
				}
			},
			wantStatus: http.StatusForbidden, wantCode: "DEMOTION_FORBIDDEN",
		},
		{
			name: "same-path hoist is forbidden",
			prepare: func(t *testing.T, api *testAPI, admin map[string]string) {
				sp023CreateSpace(t, api, admin, "/org", domain.AgentModeAutopilot)
			},
			method: http.MethodPost, path: "/api/v1/spaces/hoist", headers: adminHeaders,
			body: func() any {
				return map[string]any{
					"child_space_path": "/org", "ancestor_space_path": "/org",
					"op_id": "op-same", "hoist": domain.HoistEntityReq{
						CanonicalEntityID: "person:zhang", GlobalAnchorID: "anchor:zhang",
						Summary: "same",
					},
				}
			},
			wantStatus: http.StatusForbidden, wantCode: "DEMOTION_FORBIDDEN",
		},
		{
			name: "parallel hoist is invalid input",
			prepare: func(t *testing.T, api *testAPI, admin map[string]string) {
				sp023CreateSpace(t, api, admin, "/org", domain.AgentModeAutopilot)
				sp023CreateSpace(t, api, admin, "/other", domain.AgentModeAutopilot)
			},
			method: http.MethodPost, path: "/api/v1/spaces/hoist", headers: adminHeaders,
			body: func() any {
				return map[string]any{
					"child_space_path": "/org", "ancestor_space_path": "/other",
					"op_id": "op-parallel", "hoist": domain.HoistEntityReq{
						CanonicalEntityID: "person:zhang", GlobalAnchorID: "anchor:zhang",
						Summary: "parallel",
					},
				}
			},
			wantStatus: http.StatusBadRequest, wantCode: "INVALID_INPUT",
		},
		{
			name: "empty review comment returns review comment required",
			prepare: func(t *testing.T, api *testAPI, admin map[string]string) {
				sp023CreateSpace(t, api, admin, "/review", domain.AgentModeReviewRequired)
				sp023PostMutation(t, api, admin, sp023MutationBody("/review", "register ontology",
					sp023OntologyWrite("/review")), http.StatusOK)
				sp023PostMutation(t, api, admin, sp023MutationBody("/review", "seed mention",
					sp023SeedObservationAndMention("/review", "seed", "m:seed",
						sp023AdminPrincipal(), "", "", nil)), http.StatusOK)
				agent := sp023SetupAgent(t, api, admin, "")
				agentP := sp023AgentPrincipal("")
				queued := sp023PostMutation(t, api, agent, sp023MutationBody("/review", "queue agent",
					sp023ClaimOnlyMutation("c-q", "obs_seed", "flagged",
						[]string{"m:seed"}, agentP)), http.StatusAccepted)
				if queued.Result.Pending == nil || queued.Result.Pending.ID != "pend-1" {
					t.Fatalf("unexpected pending revision: %+v", queued.Result.Pending)
				}
			},
			method: http.MethodPost, path: "/api/v1/spaces/pending/pend-1/review",
			headers: adminHeaders,
			body: func() any {
				return map[string]any{"space_path": "/review", "approve": true, "comment": ""}
			},
			wantStatus: http.StatusBadRequest, wantCode: "REVIEW_COMMENT_REQUIRED",
		},
		{
			name: "agent rollback-bot is forbidden",
			prepare: func(t *testing.T, api *testAPI, admin map[string]string) {
				sp023CreateSpace(t, api, admin, "/auto", domain.AgentModeAutopilot)
				sp023SetupAgent(t, api, admin, "batch-1")
			},
			method: http.MethodPost, path: "/api/v1/spaces/rollback-bot",
			headers: func() map[string]string {
				h := headersFor(protocol.PrincipalAgent, "agent:bot1")
				h[server.HeaderOnBehalfOf] = "user:alice"
				h[server.HeaderBatchID] = "batch-1"
				return h
			},
			body: func() any {
				return map[string]any{"space_path": "/auto", "req": domain.BotRollbackReq{
					AgentIdentity: "agent:bot1", BatchID: "batch-1", Reason: "denied",
				}}
			},
			wantStatus: http.StatusForbidden, wantCode: "PERMISSION_DENIED",
		},
		{
			name: "invalid query kind is rejected",
			prepare: func(t *testing.T, api *testAPI, admin map[string]string) {
				sp023CreateSpace(t, api, admin, "/query", domain.AgentModeAutopilot)
			},
			method: http.MethodPost, path: "/api/v1/spaces/query", headers: adminHeaders,
			body: func() any {
				return map[string]any{"space_path": "/query", "kind": "NOT_A_KIND"}
			},
			wantStatus: http.StatusBadRequest, wantCode: "INVALID_INPUT",
		},
		{
			name: "blank preview entity returns not found without restricted refs",
			prepare: func(t *testing.T, api *testAPI, admin map[string]string) {
				sp023CreateSpace(t, api, admin, "/blank", domain.AgentModeAutopilot)
			},
			method: http.MethodPost, path: "/api/v1/entities/preview", headers: adminHeaders,
			body:       func() any { return map[string]any{"entity_id": ""} },
			wantStatus: http.StatusNotFound, wantCode: "ENTITY_NOT_FOUND",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api := newTestAPI(t, server.Options{})
			tc.prepare(t, api, admin)
			status, raw := api.do(t, tc.method, tc.path, tc.headers(), tc.body())
			assertAPIError(t, status, tc.wantStatus, tc.wantCode, raw)
			if tc.name == "blank preview entity returns not found without restricted refs" {
				if _, leaked := rawJSONObject(t, raw)["restricted_refs"]; leaked {
					t.Fatalf("blank preview leaked restricted_refs: %s", raw)
				}
			}
		})
	}
}
