package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const qcVisibilityStallLimit = time.Second

func checkVisibilityStallLimit(elapsed time.Duration, op string) error {
	if elapsed > qcVisibilityStallLimit {
		return fmt.Errorf("%s stalled for %v", op, elapsed)
	}
	return nil
}

func requireWithinVisibilityStallLimit(t testing.TB, elapsed time.Duration, op string) {
	t.Helper()
	if err := checkVisibilityStallLimit(elapsed, op); err != nil {
		t.Fatal(err)
	}
}

func TestCLIV2_QC001_MultiConflictDetailsNotTruncated(t *testing.T) {
	t.Parallel()
	env := v2CLIEnv(t, "/d0", "/p1", "/p2")
	const count = 12
	for _, tc := range []struct {
		path, kind string
	}{
		{"/p1", "person"},
		{"/p2", "event"},
	} {
		terms := []domain.TermDef{
			cliTerm("person", domain.TermEntityKind, nil, false),
			cliTerm("event", domain.TermEntityKind, nil, false),
		}
		for i := 0; i < count; i++ {
			terms = append(terms, cliTerm(
				fmt.Sprintf("qc_conflict_%02d", i),
				domain.TermPredicate,
				[]domain.RoleDef{{Name: "who", EntityKind: tc.kind}},
				false,
			))
		}
		for i := range terms {
			terms[i].OriginSpace, terms[i].Visibility = tc.path, domain.VisibilityPublic
		}
		v2CLISeedMutation(t, env, tc.path, "conflicting ontology", domain.WriteMutation{Terms: terms})
	}
	res := v2CLIRun(t, env, v2Admin, "", "space", "imports", "/d0", "--import", "/p1", "--import", "/p2")
	v2CLIAPIError(t, res, ExitConflict, "PREDICATE_CONFLICT")
	if len(res.stderr) <= maxErrorBodySnippet {
		t.Fatalf("conflict stderr was truncated: %q", res.stderr)
	}
	for i := 0; i < count; i++ {
		predicate := fmt.Sprintf("qc_conflict_%02d", i)
		if !strings.Contains(res.stderr, predicate) {
			t.Fatalf("missing conflict predicate %q in stderr: %q", predicate, res.stderr)
		}
	}
	for _, origin := range []string{"/p1", "/p2"} {
		if !strings.Contains(res.stderr, origin) {
			t.Fatalf("missing conflict origin %q in stderr: %q", origin, res.stderr)
		}
	}
}

func TestCLIV2_QC006_MalformedRevalidatePayloadIsUsageError(t *testing.T) {
	t.Parallel()
	env := v2CLIEnv(t, "/d0")
	res := v2CLIRun(t, env, v2Admin, `{"current_request":`, "eval", "revalidate", "--file", "-")
	requireCLIExit(t, res, ExitUsage)
	if res.stdout != "" {
		t.Fatalf("malformed payload wrote stdout: %q", res.stdout)
	}
}

func TestCLIV2_QC002_LinkIDsPreserveBoundaryWhitespace(t *testing.T) {
	t.Parallel()
	env := v2CLIEnv(t, "/d0", "/d1")
	for _, path := range []string{"/d0", "/d1"} {
		v2CLIOK(t, env, v2Admin, "", "space", "visibility", path, "--package", "PUBLIC", "--default-object", "PUBLIC")
		v2CLIOK(t, env, v2Admin, "", "space", "imports", path, "--import", "/:ONTOLOGY_AND_RULES")
	}
	v2CLISeedPair(t, env)
	const baseID = "ticket-91"
	const spacedID = "ticket-91 "
	for _, id := range []string{baseID, spacedID} {
		v2CLIOK(t, env, v2Admin, "", "link", "propose", "--id", id,
			"--source-space", "/d0", "--source-entity", v2Jordan,
			"--target-space", "/d1", "--target-entity", v2Taylor,
			"--predicate", "flagged", "--evidence-space", "/d0", "--evidence-claim", "claim-jordan")
	}
	v2CLIOK(t, env, v2Admin, "", "link", "modify", spacedID,
		"--predicate", "vip", "--evidence-space", "/d0", "--evidence-claim", "claim-jordan")
	cat := v2CLICatalog(t, env)
	if cat.PeerLinks[spacedID].Predicate != "vip" || cat.PeerLinks[baseID].Predicate != "flagged" {
		t.Fatalf("modify affected wrong link: base=%+v spaced=%+v", cat.PeerLinks[baseID], cat.PeerLinks[spacedID])
	}
	v2CLIOK(t, env, v2Admin, "", "link", "review", spacedID, "--side", "TARGET",
		"--expected-version", strconv.FormatUint(cat.PeerLinks[spacedID].Version, 10),
		"--approve", "--comment", "verified evidence")
	cat = v2CLICatalog(t, env)
	if cat.PeerLinks[spacedID].Status != domain.PeerLinkActive ||
		cat.PeerLinks[baseID].Status != domain.PeerLinkPendingTarget {
		t.Fatalf("review affected wrong link: base=%+v spaced=%+v", cat.PeerLinks[baseID], cat.PeerLinks[spacedID])
	}
	v2CLIOK(t, env, v2Admin, "", "link", "revoke", spacedID, "--reason", "cleanup")
	cat = v2CLICatalog(t, env)
	if cat.PeerLinks[spacedID].Status != domain.PeerLinkRevoked ||
		cat.PeerLinks[baseID].Status != domain.PeerLinkPendingTarget {
		t.Fatalf("revoke affected wrong link: base=%+v spaced=%+v", cat.PeerLinks[baseID], cat.PeerLinks[spacedID])
	}
}

func TestCLIV2_QC003_EntityIDsPreserveBoundaryWhitespace(t *testing.T) {
	t.Parallel()
	env := v2CLIEnv(t, "/d0", "/d1")
	for _, path := range []string{"/d0", "/d1"} {
		v2CLIImportRoot(t, env, path)
	}
	const baseID = "ent:source"
	const spacedID = "ent:source "
	v2CLISeedMutation(t, env, "/d0", "source evidence", v2CLIFact("/d0", "source", baseID, "Source", cliAdminPrincipal))
	v2CLISeedMutation(t, env, "/d0", "spaced evidence", v2CLIFact("/d0", "source-spaced", spacedID, "Source Spaced", cliAdminPrincipal))
	v2CLIOK(t, env, v2Admin, "", "entity", "settings", spacedID, "--space", "/d0", "--auto-accept-links=true")
	cat := v2CLICatalog(t, env)
	if !cat.EntityRegistry[spacedID].AutoAcceptLinks || cat.EntityRegistry[baseID].AutoAcceptLinks {
		t.Fatalf("settings affected wrong entity: base=%+v spaced=%+v", cat.EntityRegistry[baseID], cat.EntityRegistry[spacedID])
	}
	v2CLIOK(t, env, v2Admin, "", "entity", "move", spacedID, "--from", "/d0", "--to", "/d1", "--visibility", "PUBLIC")
	cat = v2CLICatalog(t, env)
	if cat.EntityRegistry[spacedID].OwnerSpacePath != "/d1" || cat.EntityRegistry[baseID].OwnerSpacePath != "/d0" {
		t.Fatalf("move affected wrong entity: base=%+v spaced=%+v", cat.EntityRegistry[baseID], cat.EntityRegistry[spacedID])
	}
	blank := v2CLIRun(t, env, v2Admin, "", "entity", "settings", "   ", "--space", "/d0", "--auto-accept-links=true")
	requireCLIExit(t, blank, ExitUsage)
}

func TestCLIV2_QC004_MixedEntityScalarClaimUsesDefaultVisibility(t *testing.T) {
	env := v2CLIEnv(t, "/d0")
	v2CLIImportRoot(t, env, "/d0")
	v2CLISeedMutation(t, env, "/d0", "existing evidence", v2CLIFact("/d0", "existing", "ent:existing", "Existing", cliAdminPrincipal))
	v2CLIOK(t, env, v2Admin, "", "space", "visibility", "/d0", "--package", "PUBLIC", "--default-object", "PUBLIC")
	const obs = "obs-scalar"
	mutation := domain.WriteMutation{
		Observations: []domain.Observation{cliObservation(obs, "/d0", "Scalar", cliAdminPrincipal)},
		Mentions:     []domain.ScopedMention{cliMention("ent:scalar", obs, "person", "Scalar")},
		Claims: []domain.Claim{cliClaim(
			"claim-scalar", obs, "public_note", []string{"ent:scalar", "verified"},
			domain.PolarityPositive, cliAdminPrincipal,
		)},
	}
	start := time.Now()
	raw := v2CLIAdminHTTP(t, env, http.MethodPost, "/spaces/mutations", map[string]any{
		"space_path": "/d0", "summary": "mixed entity scalar", "mutation": mutation,
	}, http.StatusOK)
	requireWithinVisibilityStallLimit(t, time.Since(start), "mixed entity/scalar claim")
	resp := decodeCLIJSON[space.ApplyMutationResp](t, string(raw))
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("mixed claim did not commit: %s", raw)
	}
	cat := v2CLICatalog(t, env)
	if meta := cat.EntityRegistry["ent:scalar"]; meta.Visibility != domain.VisibilityPublic {
		t.Fatalf("new entity visibility = %q, want PUBLIC", meta.Visibility)
	}
	if meta := cat.EntityRegistry["ent:existing"]; meta.Visibility != domain.VisibilityInternal {
		t.Fatalf("previously registered entity visibility changed: %+v", meta)
	}
	if _, exists := cat.EntityRegistry["verified"]; exists {
		t.Fatalf("scalar literal was registered as an entity")
	}
}

func TestCLIV2_QC005_QueuedAndRejectedWritesSkipPropagationAndApprovalAppliesDefault(t *testing.T) {
	env := v2CLIEnv(t, "/d0")
	v2CLIImportRoot(t, env, "/d0")
	v2CLIOK(t, env, v2Admin, "", "space", "visibility", "/d0", "--package", "PUBLIC", "--default-object", "PUBLIC")
	grantPermission(t, env, userHeaders(v2Admin), "/d0", "user:bob", 3)
	bob := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:bob"}
	body := v2CLIJSON(t, v2CLIFact("/d0", "reviewed", "ent:reviewed", "Reviewed", bob))
	start := time.Now()
	res := runCLIOnEnv(t, env, body, "--identity", "user:bob", "space", "mutate", "/d0",
		"--summary", "submitted evidence", "--file", "-", "--json")
	requireWithinVisibilityStallLimit(t, time.Since(start), "queued write")
	requireCLIExit(t, res, ExitOK)
	applied := decodeCLIJSON[space.ApplyMutationResp](t, res.stdout)
	if !applied.Accepted || applied.Result.Outcome != domain.OutcomeQueuedForReview ||
		applied.Result.Pending == nil || applied.Result.Revision != nil {
		t.Fatalf("non-owner write was not queued: %s", res.stdout)
	}
	if _, exists := v2CLICatalog(t, env).EntityRegistry["ent:reviewed"]; exists {
		t.Fatalf("queued write registered entity before approval")
	}
	v2CLIOK(t, env, v2Admin, "", "space", "review", "/d0", applied.Result.Pending.ID,
		"--approve", "--comment", "approved")
	meta, exists := v2CLICatalog(t, env).EntityRegistry["ent:reviewed"]
	if !exists || meta.Visibility != domain.VisibilityPublic {
		t.Fatalf("approved entity visibility = %+v, want PUBLIC", meta)
	}

	rejectedBody := v2CLIJSON(t, v2CLIFact("/d0", "rejected", "ent:rejected", "Rejected", bob))
	rejectedRes := runCLIOnEnv(t, env, rejectedBody, "--identity", "user:bob", "space", "mutate", "/d0",
		"--summary", "rejected evidence", "--file", "-", "--json")
	requireCLIExit(t, rejectedRes, ExitOK)
	rejected := decodeCLIJSON[space.ApplyMutationResp](t, rejectedRes.stdout)
	if rejected.Result.Outcome != domain.OutcomeQueuedForReview || rejected.Result.Pending == nil {
		t.Fatalf("second non-owner write was not queued: %s", rejectedRes.stdout)
	}
	v2CLIOK(t, env, v2Admin, "", "space", "review", "/d0", rejected.Result.Pending.ID,
		"--reject", "--comment", "rejected")
	if _, exists := v2CLICatalog(t, env).EntityRegistry["ent:rejected"]; exists {
		t.Fatalf("rejected write registered entity")
	}
}

func TestCLIV2_QC004_MentionlessMixedClaimUsesDefaultVisibility(t *testing.T) {
	env := v2CLIEnv(t, "/d0")
	v2CLIImportRoot(t, env, "/d0")
	v2CLIOK(t, env, v2Admin, "", "space", "visibility", "/d0", "--package", "PUBLIC", "--default-object", "PUBLIC")
	const obs = "obs-bare"
	mutation := domain.WriteMutation{
		Observations: []domain.Observation{cliObservation(obs, "/d0", "Bare", cliAdminPrincipal)},
		Claims: []domain.Claim{cliClaim(
			"claim-bare", obs, "public_note", []string{"ent:bare", "verified"},
			domain.PolarityPositive, cliAdminPrincipal,
		)},
	}
	start := time.Now()
	raw := v2CLIAdminHTTP(t, env, http.MethodPost, "/spaces/mutations", map[string]any{
		"space_path": "/d0", "summary": "mentionless mixed claim", "mutation": mutation,
	}, http.StatusOK)
	requireWithinVisibilityStallLimit(t, time.Since(start), "mentionless mixed claim")
	resp := decodeCLIJSON[space.ApplyMutationResp](t, string(raw))
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("mentionless claim did not commit: %s", raw)
	}
	cat := v2CLICatalog(t, env)
	meta, exists := cat.EntityRegistry["ent:bare"]
	if !exists || meta.Visibility != domain.VisibilityPublic {
		t.Fatalf("mentionless entity visibility = %+v, want PUBLIC", meta)
	}
	if _, exists := cat.EntityRegistry["verified"]; exists {
		t.Fatalf("scalar literal was registered as an entity")
	}
}

func TestCLIV2_QC005_MentionlessApprovalAppliesDefault(t *testing.T) {
	env := v2CLIEnv(t, "/d0")
	v2CLIImportRoot(t, env, "/d0")
	v2CLIOK(t, env, v2Admin, "", "space", "visibility", "/d0", "--package", "PUBLIC", "--default-object", "PUBLIC")
	grantPermission(t, env, userHeaders(v2Admin), "/d0", "user:bob", 3)
	bob := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:bob"}
	const obs = "obs-bare-review"
	mutation := domain.WriteMutation{
		Observations: []domain.Observation{cliObservation(obs, "/d0", "Bare Review", bob)},
		Claims: []domain.Claim{cliClaim(
			"claim-bare-review", obs, "public_note", []string{"ent:bare-review", "verified"},
			domain.PolarityPositive, bob,
		)},
	}
	body := v2CLIJSON(t, mutation)
	start := time.Now()
	res := runCLIOnEnv(t, env, body, "--identity", "user:bob", "space", "mutate", "/d0",
		"--summary", "mentionless review", "--file", "-", "--json")
	requireWithinVisibilityStallLimit(t, time.Since(start), "mentionless queued write")
	requireCLIExit(t, res, ExitOK)
	applied := decodeCLIJSON[space.ApplyMutationResp](t, res.stdout)
	if !applied.Accepted || applied.Result.Outcome != domain.OutcomeQueuedForReview || applied.Result.Pending == nil {
		t.Fatalf("mentionless write was not queued: %s", res.stdout)
	}
	if _, exists := v2CLICatalog(t, env).EntityRegistry["ent:bare-review"]; exists {
		t.Fatalf("queued mentionless write registered entity before approval")
	}
	v2CLIOK(t, env, v2Admin, "", "space", "review", "/d0", applied.Result.Pending.ID,
		"--approve", "--comment", "approved")
	meta, exists := v2CLICatalog(t, env).EntityRegistry["ent:bare-review"]
	if !exists || meta.Visibility != domain.VisibilityPublic {
		t.Fatalf("approved mentionless entity visibility = %+v, want PUBLIC", meta)
	}
}

func TestCLIV2_QC013_UnrelatedCatalogUpdateDoesNotSatisfyVisibilityWait(t *testing.T) {
	t.Parallel()
	env := v2CLIEnv(t, "/d0", "/d1")
	v2CLIImportRoot(t, env, "/d0")
	v2CLIOK(t, env, v2Admin, "", "space", "visibility", "/d0", "--package", "PUBLIC", "--default-object", "PUBLIC")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		client := env.httpServer.Client()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			body := fmt.Sprintf(`{"space_path":"/d1","subject_id":"user:bg%d","perm_mask":3}`, i)
			req, err := http.NewRequest(http.MethodPut, env.baseURL()+"/api/v1/spaces/grants", strings.NewReader(body))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			for key, value := range userHeaders(v2Admin) {
				req.Header.Set(key, value)
			}
			resp, err := client.Do(req)
			if err == nil {
				_ = resp.Body.Close()
			}
		}
	}()
	entities := make([]string, 0, 5)
	for i := 0; i < 5; i++ {
		obs := fmt.Sprintf("obs-race-%d", i)
		entity := fmt.Sprintf("ent:race-%d", i)
		entities = append(entities, entity)
		mutation := domain.WriteMutation{
			Observations: []domain.Observation{cliObservation(obs, "/d0", "Race", cliAdminPrincipal)},
			Mentions:     []domain.ScopedMention{cliMention(entity, obs, "person", "Race")},
			Claims: []domain.Claim{cliClaim(
				fmt.Sprintf("claim-race-%d", i), obs, "flagged", []string{entity},
				domain.PolarityPositive, cliAdminPrincipal,
			)},
		}
		raw := v2CLIAdminHTTP(t, env, http.MethodPost, "/spaces/mutations", map[string]any{
			"space_path": "/d0", "summary": fmt.Sprintf("race %d", i), "mutation": mutation,
		}, http.StatusOK)
		resp := decodeCLIJSON[space.ApplyMutationResp](t, string(raw))
		if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
			t.Fatalf("race mutation %d did not commit: %s", i, raw)
		}
	}
	close(stop)
	wg.Wait()
	cat := v2CLICatalog(t, env)
	for _, entity := range entities {
		meta, exists := cat.EntityRegistry[entity]
		if !exists || meta.Visibility != domain.VisibilityPublic {
			t.Fatalf("entity %q visibility = %+v, want PUBLIC", entity, meta)
		}
	}
}

func TestCLIV2_QC004_IsolatedMentionDoesNotBlockClaimVisibility(t *testing.T) {
	env := v2CLIEnv(t, "/d0")
	v2CLIImportRoot(t, env, "/d0")
	v2CLISeedMutation(t, env, "/d0", "existing evidence", v2CLIFact("/d0", "existing", "ent:existing", "Existing", cliAdminPrincipal))
	v2CLIOK(t, env, v2Admin, "", "space", "visibility", "/d0", "--package", "PUBLIC", "--default-object", "PUBLIC")
	const obs = "obs-isolated"
	mutation := domain.WriteMutation{
		Observations: []domain.Observation{cliObservation(obs, "/d0", "Isolated", cliAdminPrincipal)},
		Mentions: []domain.ScopedMention{
			cliMention("ent:claimed", obs, "person", "Claimed"),
			cliMention("ent:isolated", obs, "person", "Isolated"),
		},
		Claims: []domain.Claim{cliClaim(
			"claim-isolated", obs, "public_note", []string{"ent:claimed", "verified"},
			domain.PolarityPositive, cliAdminPrincipal,
		)},
	}
	start := time.Now()
	raw := v2CLIAdminHTTP(t, env, http.MethodPost, "/spaces/mutations", map[string]any{
		"space_path": "/d0", "summary": "isolated mention batch", "mutation": mutation,
	}, http.StatusOK)
	requireWithinVisibilityStallLimit(t, time.Since(start), "isolated mention batch")
	resp := decodeCLIJSON[space.ApplyMutationResp](t, string(raw))
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("isolated mention batch did not commit: %s", raw)
	}
	cat := v2CLICatalog(t, env)
	if meta := cat.EntityRegistry["ent:claimed"]; meta.Visibility != domain.VisibilityPublic {
		t.Fatalf("claimed entity visibility = %q, want PUBLIC", meta.Visibility)
	}
	if meta, exists := cat.EntityRegistry["ent:isolated"]; !exists || meta.Visibility != domain.VisibilityPublic {
		t.Fatalf("isolated mention registry entry = %+v (exists=%t), want PUBLIC", meta, exists)
	}
	if meta := cat.EntityRegistry["ent:existing"]; meta.Visibility != domain.VisibilityInternal {
		t.Fatalf("previously registered entity visibility changed: %+v", meta)
	}
}

func TestCLIV2_QC005_IsolatedMentionApprovalDoesNotBlockClaimVisibility(t *testing.T) {
	env := v2CLIEnv(t, "/d0")
	v2CLIImportRoot(t, env, "/d0")
	v2CLIOK(t, env, v2Admin, "", "space", "visibility", "/d0", "--package", "PUBLIC", "--default-object", "PUBLIC")
	grantPermission(t, env, userHeaders(v2Admin), "/d0", "user:bob", 3)
	bob := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:bob"}
	const obs = "obs-isolated-review"
	mutation := domain.WriteMutation{
		Observations: []domain.Observation{cliObservation(obs, "/d0", "Isolated Review", bob)},
		Mentions: []domain.ScopedMention{
			cliMention("ent:claimed-review", obs, "person", "Claimed"),
			cliMention("ent:isolated-review", obs, "person", "Isolated"),
		},
		Claims: []domain.Claim{cliClaim(
			"claim-isolated-review", obs, "public_note", []string{"ent:claimed-review", "verified"},
			domain.PolarityPositive, bob,
		)},
	}
	body := v2CLIJSON(t, mutation)
	start := time.Now()
	res := runCLIOnEnv(t, env, body, "--identity", "user:bob", "space", "mutate", "/d0",
		"--summary", "isolated mention review", "--file", "-", "--json")
	requireWithinVisibilityStallLimit(t, time.Since(start), "isolated mention queued write")
	requireCLIExit(t, res, ExitOK)
	applied := decodeCLIJSON[space.ApplyMutationResp](t, res.stdout)
	if !applied.Accepted || applied.Result.Outcome != domain.OutcomeQueuedForReview || applied.Result.Pending == nil {
		t.Fatalf("isolated mention write was not queued: %s", res.stdout)
	}
	if _, exists := v2CLICatalog(t, env).EntityRegistry["ent:claimed-review"]; exists {
		t.Fatalf("queued isolated mention write registered entity before approval")
	}
	approveStart := time.Now()
	v2CLIOK(t, env, v2Admin, "", "space", "review", "/d0", applied.Result.Pending.ID,
		"--approve", "--comment", "approved")
	requireWithinVisibilityStallLimit(t, time.Since(approveStart), "isolated mention approval")
	cat := v2CLICatalog(t, env)
	if meta := cat.EntityRegistry["ent:claimed-review"]; meta.Visibility != domain.VisibilityPublic {
		t.Fatalf("approved claimed entity visibility = %q, want PUBLIC", meta.Visibility)
	}
	if meta, exists := cat.EntityRegistry["ent:isolated-review"]; !exists || meta.Visibility != domain.VisibilityPublic {
		t.Fatalf("isolated mention registry entry = %+v (exists=%t), want PUBLIC after approval", meta, exists)
	}
}

func TestCLIV2_QC015_SameAsRecanonicalizedClaimUsesDefaultVisibility(t *testing.T) {
	env := v2CLIEnv(t, "/d0")
	v2CLIImportRoot(t, env, "/d0")
	v2CLISeedMutation(t, env, "/d0", "old claim", v2CLIFact("/d0", "old", "ent:z", "Zed", cliAdminPrincipal))
	v2CLIOK(t, env, v2Admin, "", "entity", "settings", "ent:z", "--space", "/d0", "--auto-accept-links=true")
	v2CLIOK(t, env, v2Admin, "", "space", "visibility", "/d0", "--package", "PUBLIC", "--default-object", "PUBLIC")
	const obs = "obs-same-as"
	mutation := domain.WriteMutation{
		Observations: []domain.Observation{cliObservation(obs, "/d0", "Same As", cliAdminPrincipal)},
		Mentions:     []domain.ScopedMention{cliMention("ent:a", obs, "person", "A")},
		MentionLinks: []domain.MentionLink{{
			ID:             "link-same-as",
			ObsID:          obs,
			LeftMentionID:  "ent:a",
			RightMentionID: "ent:z",
			Kind:           domain.MentionSameAs,
			Author:         cliAdminPrincipal,
		}},
	}
	start := time.Now()
	raw := v2CLIAdminHTTP(t, env, http.MethodPost, "/spaces/mutations", map[string]any{
		"space_path": "/d0", "summary": "same as recanonicalization", "mutation": mutation,
	}, http.StatusOK)
	requireWithinVisibilityStallLimit(t, time.Since(start), "same-as recanonicalization")
	resp := decodeCLIJSON[space.ApplyMutationResp](t, string(raw))
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("same-as mutation did not commit: %s", raw)
	}
	cat := v2CLICatalog(t, env)
	metaA, exists := cat.EntityRegistry["ent:a"]
	if !exists || metaA.Visibility != domain.VisibilityPublic {
		t.Fatalf("recanonicalized entity visibility = %+v, want PUBLIC", metaA)
	}
	metaZ, exists := cat.EntityRegistry["ent:z"]
	if !exists || !metaZ.AutoAcceptLinks || metaZ.Visibility != domain.VisibilityInternal {
		t.Fatalf("existing ent:z settings were not preserved: %+v", metaZ)
	}
	found := false
	for _, locator := range cat.EntityFactIndex["ent:a"] {
		if locator.OriginSpacePath == "/d0" && locator.ClaimID == "claim-old" &&
			slices.Contains(locator.EntityArgIDs, "ent:a") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("existing claim was not indexed under ent:a: %+v", cat.EntityFactIndex["ent:a"])
	}
}

func TestCLIV2_QC001_VisibilityStallLimitRejectsSlowPropagation(t *testing.T) {
	if qcVisibilityStallLimit != time.Second {
		t.Fatalf("qcVisibilityStallLimit = %v, want %v", qcVisibilityStallLimit, time.Second)
	}
	affectedPaths := []string{
		"mixed entity/scalar claim",
		"queued write",
		"mentionless mixed claim",
		"mentionless queued write",
		"isolated mention batch",
		"isolated mention queued write",
		"isolated mention approval",
		"same-as recanonicalization",
	}
	for _, op := range affectedPaths {
		if err := checkVisibilityStallLimit(1500*time.Millisecond, op); err == nil {
			t.Fatalf("path %q accepted 1.5s propagation delay, want stall failure", op)
		}
		if err := checkVisibilityStallLimit(999*time.Millisecond, op); err != nil {
			t.Fatalf("path %q rejected sub-1s latency: %v", op, err)
		}
	}

	env := v2CLIEnv(t, "/d0")
	v2CLIImportRoot(t, env, "/d0")
	v2CLIOK(t, env, v2Admin, "", "space", "visibility", "/d0", "--package", "PUBLIC", "--default-object", "PUBLIC")

	targetURL, err := url.Parse(env.baseURL())
	if err != nil {
		t.Fatalf("parse baseURL: %v", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(targetURL)
	delayed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rawDelay := r.Header.Get("X-Test-Propagation-Delay"); rawDelay != "" {
			if d, parseErr := time.ParseDuration(rawDelay); parseErr == nil && d > 0 {
				time.Sleep(d)
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	defer delayed.Close()

	sendMutation := func(id, delay string) time.Duration {
		t.Helper()
		payload := v2CLIJSON(t, map[string]any{
			"space_path": "/d0",
			"summary":    "stall gate probe " + id,
			"mutation":   v2CLIFact("/d0", id, "ent:"+id, "Probe "+id, cliAdminPrincipal),
		})
		req, reqErr := http.NewRequest(http.MethodPost, delayed.URL+"/api/v1/spaces/mutations", strings.NewReader(payload))
		if reqErr != nil {
			t.Fatalf("new request: %v", reqErr)
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range userHeaders(v2Admin) {
			req.Header.Set(k, v)
		}
		if delay != "" {
			req.Header.Set("X-Test-Propagation-Delay", delay)
		}
		start := time.Now()
		resp, doErr := delayed.Client().Do(req)
		elapsed := time.Since(start)
		if doErr != nil {
			t.Fatalf("mutation %s failed: %v", id, doErr)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("mutation %s status = %d, want 200", id, resp.StatusCode)
		}
		return elapsed
	}

	fastElapsed := sendMutation("fast", "")
	if err := checkVisibilityStallLimit(fastElapsed, "normal sub-1s mutation"); err != nil {
		t.Fatalf("normal sub-1s mutation unexpectedly failed stall gate: %v", err)
	}
	slowElapsed := sendMutation("slow", "1500ms")
	if err := checkVisibilityStallLimit(slowElapsed, "injected 1.5s propagation delay"); err == nil {
		t.Fatalf("1.5s delayed mutation (%v) unexpectedly passed <=1s stall gate", slowElapsed)
	}
}
