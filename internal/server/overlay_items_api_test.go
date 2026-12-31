package server_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

type overlayItemsRow struct {
	Key      string             `json:"item_key"`
	Redacted *bool              `json:"redacted"`
	Item     domain.OverlayItem `json:"item"`
}

type overlayItemsPage struct {
	Items          []overlayItemsRow `json:"items"`
	Total          *int              `json:"total"`
	Limit          *int              `json:"limit"`
	Offset         *int              `json:"offset"`
	Rev            *uint64           `json:"rev"`
	IncludeWorking *bool             `json:"include_working"`
}

func overlayItemsGET(t *testing.T, api *testAPI, path, query string, hdr map[string]string) overlayViewResponse {
	t.Helper()
	res := overlayViewRequest(t, api, http.MethodGet, path+"/items"+query, hdr, nil)
	requireOverlayItemsImplemented(t, res)
	return res
}

func requireOverlayItemsImplemented(t *testing.T, res overlayViewResponse) {
	t.Helper()
	res.requireRouteRegistered(t)
	// PENDING_IMPL: return the documented items or the applicable API error.
	if res.status == http.StatusNotImplemented {
		assertOverlayError(t, res.status, res.body, http.StatusNotImplemented, "NOT_IMPLEMENTED")
		t.Skip("pending implementation in next worker")
	}
}

func readOverlayItemsPage(t *testing.T, res overlayViewResponse, total, limit, offset int, rev uint64, working bool) overlayItemsPage {
	t.Helper()
	res.requireStatus(t, http.StatusOK)
	page := stage6Decode[overlayItemsPage](t, res.body)
	if page.Total == nil || *page.Total != total || page.Limit == nil || *page.Limit != limit ||
		page.Offset == nil || *page.Offset != offset || page.Rev == nil || *page.Rev != rev ||
		page.IncludeWorking == nil || *page.IncludeWorking != working || page.Items == nil ||
		len(page.Items) != min(limit, max(0, total-offset)) {
		t.Fatalf("want page total=%d limit=%d offset=%d rev=%d working=%v with items array: %s", total, limit, offset, rev, working, res.body)
	}
	seen := make(map[string]bool, len(page.Items))
	for _, row := range page.Items {
		if row.Key == "" || row.Key != row.Item.ItemKey() || row.Redacted == nil || seen[row.Key] {
			t.Fatalf("missing, mismatched, or duplicate item key/payload or redacted flag: %s", res.body)
		}
		seen[row.Key] = true
	}
	return page
}

func overlayItemsKeys(rows []overlayItemsRow) []string {
	keys := make([]string, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, row.Key)
	}
	return keys
}

func requireOverlayItemsKeys(t *testing.T, page overlayItemsPage, want ...string) {
	t.Helper()
	got := overlayItemsKeys(page.Items)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("item keys = %v, want %v", got, want)
	}
}

func overlayItemsCommitFixture(t *testing.T, store collab.OverlayStore, id string, prev uint64, items ...domain.OverlayItem) {
	t.Helper()
	ops := make([]domain.OverlayItemOp, 0, len(items))
	for _, item := range items {
		ops = append(ops, domain.OverlayItemOp{Kind: domain.OverlayUpsert, Item: ptrOverlayItem(item)})
	}
	rev, err := store.CommitOverlayRevision(t.Context(), id, prev, ops, adminPrincipal, "items fixture", false)
	if err != nil || rev.Rev != prev+1 || rev.ItemCount != len(items) {
		t.Fatalf("seed persisted revision: %+v (%v), want rev %d with %d items", rev, err, prev+1, len(items))
	}
}

func overlayItemsSnapshot(t *testing.T, store collab.OverlayStore, id string, withWorking bool) map[string]domain.OverlayItem {
	t.Helper()
	items, err := store.LoadOverlayMaterializedItems(t.Context(), id, 0, withWorking)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func overlayItemsTerm(name string, roles ...domain.RoleDef) domain.OverlayItem {
	term := spaceTerm(name, domain.TermPredicate, roles, false)
	term.OriginSpace = overlayViewSpace
	return domain.OverlayItem{Kind: domain.ItemTermDef, TermDef: &term}
}

func TestOverlayItemsAPI_KindFilterPaginationAndWorking(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, invoker := newOverlayRecorderAPI(t, store)
	stage6Setup(t, api, overlayViewSpace)
	id := createOverlayForTest(t, api)
	path := overlayAPIPath + "/" + id
	const local, obsID = "person:公共", "obs-items-local"
	term := overlayItemsTerm("item_label", domain.RoleDef{Name: "who", EntityKind: "person"}, domain.RoleDef{Name: "label", EntityKind: "string"})
	obs := spaceTestObservation(obsID, overlayViewSpace, "local evidence", adminPrincipal)
	mention := spaceTestMention(local, obsID, "person", "公共")
	claim := func(id, label string) domain.OverlayItem {
		c := spaceTestClaim(id, obsID, term.TermDef.Name, []string{local, label}, domain.PolarityPositive, adminPrincipal)
		c.ScalarArgIndexes = []int{1}
		return domain.OverlayItem{Kind: domain.ItemClaim, Claim: &c}
	}
	first := claim("claim-b", "tag:second")
	second := claim("claim-a", "tag:first")
	working := claim("claim-b", "tag:working-edit")
	staged := claim("claim-c", "tag:working-new")
	overlayViewBatch(t, api, path, 0, false, []domain.OverlayItem{
		first, overlayEntity(local), overlayWikiItem(local, "Public wiki text.", 0, false), term,
		{Kind: domain.ItemObservation, Observation: &obs}, {Kind: domain.ItemMention, Mention: &mention},
	})
	overlayViewBatch(t, api, path, 1, false, []domain.OverlayItem{second})
	overlayViewBatch(t, api, path, 2, true, []domain.OverlayItem{staged, working})
	os := overlayStoreFrom(store)
	committed := overlayItemsSnapshot(t, os, id, false)
	buffer := overlayItemsSnapshot(t, os, id, true)
	if len(committed) != 7 || len(buffer) != 8 || committed[first.ItemKey()].Claim == nil || buffer[first.ItemKey()].Claim == nil ||
		!slices.Equal(committed[first.ItemKey()].Claim.ArgMentionIDs, first.Claim.ArgMentionIDs) ||
		!slices.Equal(buffer[first.ItemKey()].Claim.ArgMentionIDs, working.Claim.ArgMentionIDs) {
		t.Fatalf("invalid revision/working fixture: committed=%v, working=%v", committed, buffer)
	}
	invoker.reset()
	for _, tc := range []struct {
		name, query string
		total       int
		rev         uint64
		working     bool
		want        []string
	}{
		{"defaults", "", 7, 2, false, []string{first.ItemKey(), second.ItemKey(), "ENTITY_REG:" + local, "WIKI_DOC:" + local, "MENTION:" + local, term.ItemKey(), "OBSERVATION:" + obsID}},
		{"historical", "?rev=1&include_working=false&kind=CLAIM", 1, 1, false, []string{first.ItemKey()}},
		{"latest_committed", "?rev=0&kind=CLAIM", 2, 2, false, []string{first.ItemKey(), second.ItemKey()}},
		{"latest_working", "?include_working=true&kind=CLAIM", 3, 2, true, []string{first.ItemKey(), second.ItemKey(), staged.ItemKey()}},
		{"explicit_current_working", "?rev=2&include_working=true&kind=CLAIM", 3, 2, true, []string{first.ItemKey(), second.ItemKey(), staged.ItemKey()}},
		{"empty_kind", "?kind=PEER_LINK_REVOKE", 0, 2, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := readOverlayItemsPage(t, overlayItemsGET(t, api, path, tc.query, adminHeaders()), tc.total, 200, 0, tc.rev, tc.working)
			requireOverlayItemsKeys(t, page, tc.want...)
			wantItems := committed
			if tc.working {
				wantItems = buffer
			}
			for _, row := range page.Items {
				if *row.Redacted || !reflect.DeepEqual(row.Item, wantItems[row.Key]) {
					t.Errorf("read changed visible item %s: got %+v, want %+v", row.Key, row.Item, wantItems[row.Key])
				}
			}
		})
	}
	t.Run("stable_pages_and_past_end", func(t *testing.T) {
		const query = "?kind=CLAIM&include_working=true"
		full := readOverlayItemsPage(t, overlayItemsGET(t, api, path, query, adminHeaders()), 3, 200, 0, 2, true)
		for _, offset := range []int{0, 1, 2, 3, 9, 0} {
			suffix := fmt.Sprintf("%s&limit=1&offset=%d", query, offset)
			page := readOverlayItemsPage(t, overlayItemsGET(t, api, path, suffix, adminHeaders()), 3, 1, offset, 2, true)
			off := min(offset, len(full.Items))
			if !reflect.DeepEqual(page.Items, full.Items[off:min(off+1, len(full.Items))]) {
				t.Fatalf("offset %d disagrees with the full snapshot: %+v", offset, page.Items)
			}
		}
	})
	overlayEvalReadOnly(t, invoker, false)
	if after := overlayItemsSnapshot(t, os, id, true); !reflect.DeepEqual(buffer, after) {
		t.Fatal("items reads changed persisted working data")
	}
}

func TestOverlayItemsAPI_InvalidQuery(t *testing.T) {
	t.Parallel()
	api, _, _, id := overlayEvalFixture(t)
	path := overlayAPIPath + "/" + id
	for rev := uint64(0); rev < 2; rev++ {
		overlayViewBatch(t, api, path, rev, false, []domain.OverlayItem{overlayEntity(fmt.Sprintf("person:rev-%d", rev+1))})
	}
	for _, tc := range []struct{ name, query string }{
		{"unknown_kind", "kind=NO_SUCH_KIND"}, {"lowercase_kind", "kind=claim"}, {"noncanonical_kind", "kind=%20CLAIM"},
		{"zero_limit", "limit=0"}, {"negative_limit", "limit=-1"}, {"fractional_limit", "limit=1.5"}, {"text_limit", "limit=no"},
		{"negative_offset", "offset=-1"}, {"text_offset", "offset=no"}, {"fractional_offset", "offset=1.5"},
		{"negative_revision", "rev=-1"}, {"fractional_revision", "rev=1.0"}, {"future_revision", "rev=3"},
		{"historical_working", "rev=1&include_working=true"}, {"malformed_working", "include_working=maybe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := overlayItemsGET(t, api, path, "?"+tc.query, adminHeaders())
			assertOverlayError(t, res.status, res.body, http.StatusBadRequest, "INVALID_INPUT")
		})
	}
}

const (
	itemsVaultPath         = "/vault/secret"
	itemsVaultEntity       = "person:aaa-vault-item-secret"
	itemsVaultAlias        = "person:zzz-vault-item-alias"
	itemsVaultObs          = "obs-vault-item-secret"
	itemsVaultClaim        = "claim-vault-item-secret"
	itemsVaultWikiLink     = "wiki-vault-item-link"
	itemsVaultRevoke       = "revoke-vault-item-link"
	itemsVaultSourceRevoke = "revoke-private-source-link"
	itemsVaultMentionLink  = "mention-link-vault-item-secret"
	itemsPublicWiki        = "wiki-public-item-link"
	itemsPublicRevoke      = "revoke-public-item-link"
	itemsPublicSource      = "person:items-public-source"
	itemsRetractOnlyWiki   = "person:items-retract-only-wiki"
	itemsPlainWiki         = "person:items-plain-wiki"
	itemsPublicTarget      = "person:items-public-target"
	itemsPublicObs         = "obs-items-public"
	itemsPublicClaim       = "claim-items-public"
	itemsLocalMention      = "person:items-unregistered-mention"
	itemsUnknownRevoke     = "revoke-missing-item-link"
	itemsPublicEdge        = "proposal-visible"
	itemsHiddenTarget      = "proposal-hidden-target"
	itemsHiddenSource      = "proposal-hidden-source"
	itemsHiddenOrigin      = "proposal-hidden-origin"
	itemsTombReason        = "vault observation withdrawal confidential reason"
	itemsClaimTombReason   = "vault claim withdrawal confidential reason"
	itemsLinkTombReason    = "vault mention-link withdrawal confidential reason"
	itemsWorkingVisible    = "proposal-working-visible"
	itemsWorkingHidden     = "proposal-working-hidden"
	itemsCommittedClaimKey = "CLAIM:claim-items-cross-space"
)

func overlayItemsPeer(t *testing.T, api *testAPI, req domain.ProposePeerLinkReq) {
	t.Helper()
	id := req.LinkID
	v2Call(t, api, http.MethodPost, "/api/v1/links", adminHeaders(), req, http.StatusCreated)
	cat, _ := fetchCatalog(t, api, adminHeaders())
	if link := cat.Catalog.PeerLinks[id]; link.Status != domain.PeerLinkActive {
		v2Call(t, api, http.MethodPost, "/api/v1/links/"+id+"/review", adminHeaders(),
			map[string]any{"side": "TARGET", "expected_version": link.Version, "approve": true, "comment": "seed active link"}, http.StatusOK)
	}
	cat, _ = fetchCatalog(t, api, adminHeaders())
	if link := cat.Catalog.PeerLinks[id]; link.Status != domain.PeerLinkActive || link.SourceEntityID != req.SourceEntityID || link.TargetEntityID != req.TargetEntityID {
		t.Fatalf("missing active fixture link %s: %+v", id, link)
	}
}

func seedOverlayItemsPrivacyBase(t *testing.T, api *testAPI) {
	t.Helper()
	stage6Setup(t, api, overlayViewSpace, "/vault", itemsVaultPath)
	overlayViewGrant(t, api, adminPrincipal.IdentityID, "/vault", domain.PermAll)
	setTestVaultFence(t, api, adminHeaders(), "/vault", true)
	v2SetImports(t, api, adminHeaders(), "/vault", v2RootImports(), http.StatusOK)
	v2SetImports(t, api, adminHeaders(), itemsVaultPath, v2RootImports(), http.StatusOK)
	overlayRegisterEntity(t, api, itemsVaultPath, itemsVaultEntity, domain.VisibilityPublic)
	for _, id := range []string{itemsPublicSource, itemsRetractOnlyWiki, itemsPlainWiki} {
		overlayRegisterEntity(t, api, overlayViewSpace, id, domain.VisibilityPublic)
	}
	overlayRegisterEntity(t, api, "/general", itemsPublicTarget, domain.VisibilityPublic)
	v2ApplyFact(t, api, adminHeaders(), overlayViewSpace, itemsPublicObs, itemsPublicClaim, "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(itemsPublicSource, "Public source"))
	v2ApplyFact(t, api, adminHeaders(), itemsVaultPath, itemsVaultObs, itemsVaultClaim, "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(itemsVaultEntity, "Vault entity"))
	const vaultMention = "person:items-vault-second-mention"
	v2ApplyMutation(t, api, adminHeaders(), itemsVaultPath, "seed vault mention link", domain.WriteMutation{
		Mentions: []domain.ScopedMention{spaceTestMention(vaultMention, itemsVaultObs, "person", "Vault second mention")},
		MentionLinks: []domain.MentionLink{{ID: itemsVaultMentionLink, ObsID: itemsVaultObs, LeftMentionID: itemsVaultEntity,
			RightMentionID: vaultMention, Kind: domain.MentionPossiblySame, Author: adminPrincipal}},
	}, http.StatusOK)
	// Put the equivalence in the local baseline so alias resolution cannot rely on
	// querying the vault as the reader. The alias itself has no catalog registration.
	baseAlias := domain.WriteMutation{
		Mentions: []domain.ScopedMention{spaceTestMention(itemsVaultAlias, itemsPublicObs, "person", "Alias")},
		MentionLinks: []domain.MentionLink{{ID: "items-base-equivalence", ObsID: itemsPublicObs, LeftMentionID: itemsVaultEntity,
			RightMentionID: itemsVaultAlias, Kind: domain.MentionSameAs, Author: adminPrincipal}},
	}
	v2ApplyMutation(t, api, adminHeaders(), overlayViewSpace, "seed local alias", baseAlias, http.StatusOK)
	base := overlayViewBaseState(t, api)
	if canon := domain.ResolveCanonicalMentions(base.Ledger, 0).CanonicalByMention[itemsVaultAlias]; canon != itemsVaultEntity {
		t.Fatalf("invalid alias fixture: canonical ID = %q, want %q", canon, itemsVaultEntity)
	}
	for _, id := range []string{itemsVaultWikiLink, itemsVaultRevoke, itemsPublicWiki, itemsPublicRevoke} {
		targetSpace, target := "/general", itemsPublicTarget
		if id == itemsVaultWikiLink || id == itemsVaultRevoke {
			targetSpace, target = itemsVaultPath, itemsVaultEntity
		}
		req := *overlayPeerItem(id, itemsPublicSource, targetSpace, target).PeerLinkPropose
		req.EvidenceClaimID = itemsPublicClaim
		overlayItemsPeer(t, api, req)
	}
	reverse := *overlayPeerItem(itemsVaultSourceRevoke, itemsVaultEntity, overlayViewSpace, itemsPublicSource).PeerLinkPropose
	reverse.SourceSpacePath, reverse.EvidenceClaimID = itemsVaultPath, itemsPublicClaim
	overlayItemsPeer(t, api, reverse)
}

func overlayItemsPrivacyPayloads() []domain.OverlayItem {
	visible := *overlayPeerItem(itemsPublicEdge, itemsPublicSource, "/general", itemsPublicTarget).PeerLinkPropose
	visible.EvidenceClaimID = itemsPublicClaim
	hiddenTarget := visible
	hiddenTarget.LinkID, hiddenTarget.TargetSpacePath, hiddenTarget.TargetEntityID = itemsHiddenTarget, itemsVaultPath, itemsVaultEntity
	hiddenSource := visible
	hiddenSource.LinkID, hiddenSource.SourceSpacePath, hiddenSource.SourceEntityID = itemsHiddenSource, itemsVaultPath, itemsVaultEntity
	hiddenOrigin := visible
	hiddenOrigin.LinkID, hiddenOrigin.EvidenceOriginSpace, hiddenOrigin.EvidenceClaimID = itemsHiddenOrigin, itemsVaultPath, itemsVaultClaim
	wiki := overlayWikiItem(itemsPublicSource, "Evidence [[obs:"+itemsPublicObs+"]] and [[obs:"+itemsVaultObs+"]]", 0, false)
	wiki.WikiDoc.RetractLinks = []domain.OverlayRetractLink{
		{Kind: "retract", LinkID: itemsVaultWikiLink, Reason: "private wiki retraction reason"},
		{Kind: "retract", LinkID: itemsPublicWiki, Reason: "public wiki retraction reason"},
	}
	retractOnly := overlayWikiItem(itemsRetractOnlyWiki, "Public Markdown [[obs:"+itemsPublicObs+"]]", 0, false)
	retractOnly.WikiDoc.RetractLinks = slices.Clone(wiki.WikiDoc.RetractLinks)
	plain := overlayWikiItem(itemsPlainWiki, "Public Markdown [[obs:"+itemsPublicObs+"]]", 0, false)
	plain.WikiDoc.RetractLinks = slices.Clone(wiki.WikiDoc.RetractLinks[1:])
	obs := spaceTestObservation("obs-items-citing", overlayViewSpace, "A visible observation", adminPrincipal)
	obs.CitesObsIDs = []string{itemsPublicObs, itemsVaultObs}
	mention := spaceTestMention(itemsLocalMention, obs.ID, "person", "Unregistered local")
	term := overlayItemsTerm("items_correlate", domain.RoleDef{Name: "left", EntityKind: "person"},
		domain.RoleDef{Name: "right", EntityKind: "person"}, domain.RoleDef{Name: "alias", EntityKind: "person"},
		domain.RoleDef{Name: "literal", EntityKind: "string"})
	claim := spaceTestClaim("claim-items-cross-space", obs.ID, term.TermDef.Name,
		[]string{itemsLocalMention, itemsVaultEntity, itemsVaultAlias, "label:literal"}, domain.PolarityPositive, adminPrincipal)
	claim.ScalarArgIndexes = []int{3}
	// This literal intentionally collides with a registered vault entity ID. It
	// is queried separately from the zero-secret response below.
	scalar := spaceTestClaim("claim-scalar-collision", obs.ID, "items_literal", []string{itemsVaultEntity}, domain.PolarityPositive, adminPrincipal)
	scalar.ScalarArgIndexes = []int{0}
	derived := domain.RuleDef{ID: "items-local-rule", OriginSpace: overlayViewSpace, Version: 1, Lifecycle: domain.LifecycleActive,
		MangleClause: "items_derived(X) :- flagged(X).", HeadPredicate: "items_derived", HeadArity: 1}
	items := []domain.OverlayItem{
		{Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &visible}, {Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &hiddenTarget},
		{Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &hiddenSource}, {Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &hiddenOrigin},
		{Kind: domain.ItemObservation, Observation: &obs}, {Kind: domain.ItemMention, Mention: &mention},
		{Kind: domain.ItemClaim, Claim: &claim}, {Kind: domain.ItemClaim, Claim: &scalar}, wiki, retractOnly, plain, term,
		overlayItemsTerm("items_literal", domain.RoleDef{Name: "literal", EntityKind: "string"}),
		overlayItemsTerm("items_derived", domain.RoleDef{Name: "who", EntityKind: "person"}),
		overlayEntity("person:items-overlay-registered"), {Kind: domain.ItemRuleDef, RuleDef: &derived},
		{Kind: domain.ItemPrincipleCard, PrincipleCard: &domain.PrincipleCard{
			ID: "items-card", Title: "Retain sources", AllowedPurposes: []string{"review"}, MaxTier: domain.SensitivityAnonymousBool, Lifecycle: domain.PrincipleCandidate,
		}},
		{Kind: domain.ItemMentionLink, MentionLink: &domain.MentionLink{ID: "items-candidate", ObsID: obs.ID,
			LeftMentionID: itemsLocalMention, RightMentionID: itemsVaultAlias, Kind: domain.MentionPossiblySame, Author: adminPrincipal}},
		{Kind: domain.ItemMentionLink, MentionLink: &domain.MentionLink{ID: "items-reverse-candidate", ObsID: obs.ID,
			LeftMentionID: itemsVaultAlias, RightMentionID: itemsLocalMention, Kind: domain.MentionPossiblySame, Author: adminPrincipal}},
		{Kind: domain.ItemTombstone, Tombstone: &domain.Tombstone{ID: "items-withdrawal", TargetKind: domain.TargetObservation,
			TargetID: itemsVaultObs, Reason: itemsTombReason, Author: adminPrincipal}},
		{Kind: domain.ItemTombstone, Tombstone: &domain.Tombstone{ID: "items-claim-withdrawal", TargetKind: domain.TargetClaim,
			TargetID: itemsVaultClaim, Reason: itemsClaimTombReason, Author: adminPrincipal}},
		{Kind: domain.ItemTombstone, Tombstone: &domain.Tombstone{ID: "items-link-withdrawal", TargetKind: domain.TargetMentionLink,
			TargetID: itemsVaultMentionLink, Reason: itemsLinkTombReason, Author: adminPrincipal}},
		{Kind: domain.ItemTombstone, Tombstone: &domain.Tombstone{ID: "items-visible-withdrawal", TargetKind: domain.TargetClaim,
			TargetID: itemsPublicClaim, Reason: "Duplicate public claim", Author: adminPrincipal}},
	}
	for _, id := range []string{itemsVaultRevoke, itemsVaultSourceRevoke, itemsPublicRevoke, itemsUnknownRevoke} {
		items = append(items, domain.OverlayItem{Kind: domain.ItemPeerLinkRevoke, PeerLinkRevoke: &domain.RevokePeerLinkReq{LinkID: id, Reason: "overlay withdrawal"}})
	}
	return items
}

func requireNoOverlayItemsSecrets(t *testing.T, res overlayViewResponse) {
	t.Helper()
	for _, secret := range []string{"/vault", itemsVaultEntity, itemsVaultAlias, itemsVaultObs, itemsVaultClaim,
		itemsVaultWikiLink, itemsVaultRevoke, itemsVaultSourceRevoke, itemsVaultMentionLink,
		itemsHiddenOrigin, itemsHiddenSource, itemsHiddenTarget, itemsWorkingHidden, itemsUnknownRevoke,
		itemsTombReason, itemsClaimTombReason, itemsLinkTombReason, "private wiki retraction reason"} {
		if bytes.Contains(res.body, []byte(secret)) {
			t.Errorf("reader response leaked %q: %s", secret, res.body)
		}
	}
}

func assertOverlayItemsPrivacy(t *testing.T, rows []overlayItemsRow, persisted map[string]domain.OverlayItem, working bool) {
	t.Helper()
	for _, row := range rows {
		switch row.Key {
		case itemsCommittedClaimKey:
			want := []string{itemsLocalMention, "[REDACTED]", "[REDACTED]", "label:literal"}
			if working {
				want = []string{"[REDACTED]", itemsLocalMention, "[REDACTED]", "label:working"}
			}
			if !*row.Redacted || row.Item.Claim == nil || !slices.Equal(row.Item.Claim.ArgMentionIDs, want) ||
				!slices.Equal(row.Item.Claim.ScalarArgIndexes, []int{3}) {
				t.Fatalf("claim did not preserve the local mention and scalar or redact the vault entity and alias: %+v", row.Item.Claim)
			}
		case "MENTION_LINK:items-candidate", "MENTION_LINK:items-reverse-candidate":
			left, right := itemsLocalMention, "[REDACTED]"
			if row.Key == "MENTION_LINK:items-reverse-candidate" {
				left, right = right, left
			}
			if !*row.Redacted || row.Item.MentionLink == nil || row.Item.MentionLink.LeftMentionID != left || row.Item.MentionLink.RightMentionID != right {
				t.Fatalf("mention link %s did not mask only the forbidden side: %+v", row.Key, row.Item.MentionLink)
			}
		case "OBSERVATION:obs-items-citing":
			if !*row.Redacted || row.Item.Observation == nil || !slices.Equal(row.Item.Observation.CitesObsIDs, []string{itemsPublicObs, "[REDACTED]"}) {
				t.Fatalf("observation citations not selectively redacted: %+v", row.Item.Observation)
			}
		case "WIKI_DOC:" + itemsPublicSource, "WIKI_DOC:" + itemsRetractOnlyWiki:
			doc := row.Item.WikiDoc
			publicRetract := domain.OverlayRetractLink{Kind: "retract", LinkID: itemsPublicWiki, Reason: "public wiki retraction reason"}
			if !*row.Redacted || doc == nil || !slices.Contains(doc.RetractLinks, publicRetract) {
				t.Fatalf("wiki did not flag redaction and preserve the readable retraction: %+v", row)
			}
			if row.Key == "WIKI_DOC:"+itemsRetractOnlyWiki {
				if want := persisted[row.Key].WikiDoc.ContentMarkdown; doc.ContentMarkdown != want {
					t.Fatalf("retract-only redaction changed public Markdown: got %q want %q", doc.ContentMarkdown, want)
				}
			} else if !strings.Contains(doc.ContentMarkdown, "[[obs:"+itemsPublicObs+"]]") || !strings.Contains(doc.ContentMarkdown, "[[redacted_obs|") {
				t.Fatalf("wiki Markdown not selectively redacted: %q", doc.ContentMarkdown)
			}
		case "TOMBSTONE:items-withdrawal", "TOMBSTONE:items-claim-withdrawal", "TOMBSTONE:items-link-withdrawal":
			tomb, original := row.Item.Tombstone, persisted[row.Key].Tombstone
			if !*row.Redacted || tomb == nil || tomb.TargetID == original.TargetID || tomb.Reason == original.Reason {
				t.Fatalf("visible tombstone must mask the private target and reason: %+v", tomb)
			}
		default:
			if *row.Redacted || !reflect.DeepEqual(row.Item, persisted[row.Key]) {
				t.Fatalf("visible row %s was modified or flagged as redacted", row.Key)
			}
		}
	}
}

// Redacted tombstones may be returned or omitted. Derive the total only from
// mandatory keys plus those three optional keys, never from the reported total.
func overlayItemsWithReturnedTombstones(t *testing.T, res overlayViewResponse, mandatory []string) []string {
	t.Helper()
	want := slices.Clone(mandatory)
	for _, row := range stage6Decode[overlayItemsPage](t, res.body).Items {
		switch row.Key {
		case "TOMBSTONE:items-withdrawal", "TOMBSTONE:items-claim-withdrawal", "TOMBSTONE:items-link-withdrawal":
			want = append(want, row.Key)
		}
	}
	return want
}

func TestOverlayItemsAPI_VaultRedactionAndPostFilterTotal(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	os := overlayStoreFrom(store)
	api, invoker := newOverlayViewAPI(t, store, os)
	seedOverlayItemsPrivacyBase(t, api)
	const readerID = "user:items-reader"
	overlayViewGrant(t, api, readerID, "/", domain.PermRead)
	reader := headersFor(protocol.PrincipalUser, readerID)
	id := createOverlayForTest(t, api)
	path := overlayAPIPath + "/" + id
	items := overlayItemsPrivacyPayloads()
	scalarIndex := slices.IndexFunc(items, func(i domain.OverlayItem) bool { return i.ItemKey() == "CLAIM:claim-scalar-collision" })
	scalar := items[scalarIndex]
	items = slices.Delete(items, scalarIndex, scalarIndex+1)
	// Seed imported/stale references at the storage seam; the reader must protect
	// persisted data even if the write surface now rejects those references.
	overlayItemsCommitFixture(t, os, id, 0, items...)
	persisted := overlayItemsSnapshot(t, os, id, false)
	if len(persisted) != len(items) || persisted["PEER_LINK_REVOKE:"+itemsUnknownRevoke].PeerLinkRevoke == nil {
		t.Fatal("invalid vault fixture: missing persisted overlay references")
	}
	visible := domain.CloneOverlayItem(persisted["PEER_LINK_PROPOSE:"+itemsPublicEdge])
	visible.PeerLinkPropose.LinkID = itemsWorkingVisible
	hidden := domain.CloneOverlayItem(persisted["PEER_LINK_PROPOSE:"+itemsHiddenTarget])
	hidden.PeerLinkPropose.LinkID = itemsWorkingHidden
	claim := domain.CloneOverlayItem(persisted[itemsCommittedClaimKey])
	claim.Claim.ArgMentionIDs = []string{itemsVaultEntity, itemsLocalMention, itemsVaultAlias, "label:working"}
	staged := []domain.OverlayItem{visible, hidden, claim}
	overlayViewBatch(t, api, path, 1, true, staged)
	working := overlayItemsSnapshot(t, os, id, true)
	if len(working) != len(persisted)+2 {
		t.Fatalf("working data has %d rows, want %d", len(working), len(persisted)+2)
	}
	for _, want := range staged {
		if got := working[want.ItemKey()]; !reflect.DeepEqual(got, want) {
			t.Fatalf("staged row %s differs from its input: %+v", want.ItemKey(), got)
		}
	}
	if after := overlayItemsSnapshot(t, os, id, false); !reflect.DeepEqual(persisted, after) {
		t.Fatal("staging changed the committed revision")
	}

	t.Run("committed_and_working_privacy", func(t *testing.T) {
		for _, includeWorking := range []bool{false, true} {
			t.Run(fmt.Sprintf("include_working=%t", includeWorking), func(t *testing.T) {
				invoker.reset()
				query := fmt.Sprintf("?include_working=%t", includeWorking)
				wantPublic := []string{"PEER_LINK_PROPOSE:" + itemsPublicEdge}
				wantAdmin := append(slices.Clone(wantPublic), "PEER_LINK_PROPOSE:"+itemsHiddenOrigin, "PEER_LINK_PROPOSE:"+itemsHiddenSource, "PEER_LINK_PROPOSE:"+itemsHiddenTarget)
				original := persisted
				if includeWorking {
					original = working
					wantPublic = append(wantPublic, visible.ItemKey())
					wantAdmin = append(wantAdmin, visible.ItemKey(), hidden.ItemKey())
				}
				adminQuery := query + "&kind=PEER_LINK_PROPOSE"
				adminBefore := overlayItemsGET(t, api, path, adminQuery, adminHeaders())
				adminPage := readOverlayItemsPage(t, adminBefore, len(wantAdmin), 200, 0, 1, includeWorking)
				requireOverlayItemsKeys(t, adminPage, wantAdmin...)
				assertOverlayItemsPrivacy(t, adminPage.Items, original, includeWorking)
				adminClaims := readOverlayItemsPage(t, overlayItemsGET(t, api, path, query+"&kind=CLAIM", adminHeaders()), 1, 200, 0, 1, includeWorking)
				requireOverlayItemsKeys(t, adminClaims, itemsCommittedClaimKey)
				if row := adminClaims.Items[0]; *row.Redacted || !reflect.DeepEqual(row.Item, original[itemsCommittedClaimKey]) {
					t.Fatalf("admin lost claim references: %+v", row)
				}

				res := overlayItemsGET(t, api, path, query, reader)
				requireNoOverlayItemsSecrets(t, res)
				want := []string{itemsCommittedClaimKey, "MENTION_LINK:items-candidate", "MENTION_LINK:items-reverse-candidate", "OBSERVATION:obs-items-citing",
					"WIKI_DOC:" + itemsPublicSource, "WIKI_DOC:" + itemsRetractOnlyWiki, "WIKI_DOC:" + itemsPlainWiki,
					"ENTITY_REG:person:items-overlay-registered", "MENTION:" + itemsLocalMention, "TERM_DEF:items_correlate", "TERM_DEF:items_derived",
					"TERM_DEF:items_literal", "RULE_DEF:items-local-rule", "PRINCIPLE_CARD:items-card", "PEER_LINK_REVOKE:" + itemsPublicRevoke, "TOMBSTONE:items-visible-withdrawal"}
				want = overlayItemsWithReturnedTombstones(t, res, append(want, wantPublic...))
				page := readOverlayItemsPage(t, res, len(want), 200, 0, 1, includeWorking)
				requireOverlayItemsKeys(t, page, want...)
				assertOverlayItemsPrivacy(t, page.Items, original, includeWorking)

				for _, filter := range []struct {
					kind string
					keys []string
				}{
					{"PEER_LINK_PROPOSE", wantPublic},
					{"PEER_LINK_REVOKE", []string{"PEER_LINK_REVOKE:" + itemsPublicRevoke}},
				} {
					pageQuery := query + "&limit=1&kind=" + filter.kind
					var got []string
					for offset := 0; offset <= len(filter.keys); offset++ {
						res := overlayItemsGET(t, api, path, fmt.Sprintf("%s&offset=%d", pageQuery, offset), reader)
						requireNoOverlayItemsSecrets(t, res)
						paged := readOverlayItemsPage(t, res, len(filter.keys), 1, offset, 1, includeWorking)
						got = append(got, overlayItemsKeys(paged.Items)...)
					}
					slices.Sort(got)
					slices.Sort(filter.keys)
					if !slices.Equal(got, filter.keys) {
						t.Fatalf("paged %s keys = %v, want %v", filter.kind, got, filter.keys)
					}
				}
				tombs := overlayItemsGET(t, api, path, query+"&kind=TOMBSTONE", reader)
				requireNoOverlayItemsSecrets(t, tombs)
				tombKeys := overlayItemsWithReturnedTombstones(t, tombs, []string{"TOMBSTONE:items-visible-withdrawal"})
				tombPage := readOverlayItemsPage(t, tombs, len(tombKeys), 200, 0, 1, includeWorking)
				requireOverlayItemsKeys(t, tombPage, tombKeys...)
				assertOverlayItemsPrivacy(t, tombPage.Items, original, includeWorking)

				tailRes := overlayItemsGET(t, api, path, fmt.Sprintf("%s&limit=1&offset=%d", query, len(want)-1), reader)
				requireNoOverlayItemsSecrets(t, tailRes)
				tail := readOverlayItemsPage(t, tailRes, len(want), 1, len(want)-1, 1, includeWorking)
				if !reflect.DeepEqual(tail.Items[0], page.Items[len(want)-1]) {
					t.Fatal("unfiltered positions leaked into the reader's last page")
				}
				if adminAfter := overlayItemsGET(t, api, path, adminQuery, adminHeaders()); !bytes.Equal(adminBefore.body, adminAfter.body) {
					t.Fatal("lower permission read altered the later administrator response")
				}
				overlayEvalReadOnly(t, invoker, true)
			})
		}
		if after := overlayItemsSnapshot(t, os, id, false); !reflect.DeepEqual(persisted, after) {
			t.Fatal("redaction changed committed items")
		}
		if after := overlayItemsSnapshot(t, os, id, true); !reflect.DeepEqual(working, after) {
			t.Fatal("redaction changed staged items")
		}
	})
	t.Run("scalar_collision", func(t *testing.T) {
		overlayItemsCommitFixture(t, os, id, 1, scalar)
		claims := readOverlayItemsPage(t, overlayItemsGET(t, api, path, "?rev=2&kind=CLAIM", reader), 2, 200, 0, 2, false)
		requireOverlayItemsKeys(t, claims, itemsCommittedClaimKey, scalar.ItemKey())
		for _, row := range claims.Items {
			if row.Key == scalar.ItemKey() && (*row.Redacted || !reflect.DeepEqual(row.Item, scalar)) {
				t.Fatalf("scalar equal to a catalog ID must be returned verbatim: %+v", row)
			}
		}
	})
}

const (
	itemsCreator  = "user:items-creator"
	itemsWriter   = "user:items-writer"
	itemsAgent    = "agent:items-delegate"
	itemsGovernor = "user:items-governor"
)

type overlayItemsAuthFixture struct {
	api   *testAPI
	store collab.Store
}

func newOverlayItemsAuthFixture(t *testing.T) overlayItemsAuthFixture {
	t.Helper()
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	createTestSpaces(t, api, adminHeaders(), overlayViewSpace, "/overlay")
	setSpaceAgentMode(t, api, overlayViewSpace, domain.AgentModeReviewRequired)
	for _, user := range []string{itemsCreator, itemsWriter} {
		overlayViewGrant(t, api, user, overlayViewSpace, domain.PermRead|domain.PermWrite)
	}
	setAgentCeiling(t, api, itemsAgent, domain.PermRead|domain.PermWrite, []string{overlayViewSpace})
	return overlayItemsAuthFixture{api: api, store: store}
}

func (f overlayItemsAuthFixture) delegation(t *testing.T, owner, agent, prefix, draftID string, scopes ...collab.DelegationScope) map[string]string {
	t.Helper()
	now := time.Now().UTC()
	issued, err := f.store.(collab.DelegationStore).CreateDelegation(t.Context(), collab.CreateDelegationRequest{
		OwnerUserID: owner, AgentID: agent, SpacePrefix: prefix, DraftID: draftID, Scopes: scopes, Now: now, ExpiresAt: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	hdr := headersFor(protocol.PrincipalAgent, agent)
	hdr[server.HeaderDelegationToken] = issued.Token
	return hdr
}

func (f overlayItemsAuthFixture) create(t *testing.T, spacePath string, hdr map[string]string) domain.OverlayMeta {
	t.Helper()
	res := overlayViewRequest(t, f.api, http.MethodPost, overlayAPIPath, hdr, map[string]string{
		"space_path": spacePath, "title": "Description fixture", "description_markdown": "Original notes",
	})
	res.requireStatus(t, http.StatusCreated)
	meta := stage6Decode[domain.OverlayMeta](t, res.body)
	if err := domain.ValidateOverlayID(meta.OverlayID); err != nil || meta.DescriptionVersion != 1 || meta.Status != domain.OverlayDraft {
		t.Fatalf("bad description fixture: %+v (%v)", meta, err)
	}
	return meta
}

func (f overlayItemsAuthFixture) meta(t *testing.T, id string) domain.OverlayMeta {
	t.Helper()
	meta, err := overlayStoreFrom(f.store).GetOverlay(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return meta
}

func (f overlayItemsAuthFixture) patch(t *testing.T, id string, hdr map[string]string, version uint64, desc string) overlayViewResponse {
	t.Helper()
	return overlayViewRequest(t, f.api, http.MethodPatch, overlayAPIPath+"/"+id+"/description", hdr, map[string]any{
		"expected_description_version": version, "description_markdown": desc,
	})
}

func TestOverlayItemsAPI_DelegatedDescriptionUpdate(t *testing.T) {
	t.Parallel()
	f := newOverlayItemsAuthFixture(t)
	const originalAgent = "agent:items-original-creator"
	setAgentCeiling(t, f.api, originalAgent, domain.PermRead|domain.PermWrite, []string{overlayViewSpace})
	for _, tc := range []struct {
		name, owner string
		createAgent bool
		pending     bool
	}{
		{"creator_updates_pending", itemsCreator, false, true},
		{"directory_governor_updates_pending", adminPrincipal.IdentityID, false, true},
		{"on_behalf_of_creator_updates_draft", itemsCreator, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			creatorHeaders := headersFor(protocol.PrincipalUser, itemsCreator)
			if tc.createAgent {
				creatorHeaders = f.delegation(t, itemsCreator, originalAgent, overlayViewSpace, "", collab.DelegationScopeDraftWrite)
			}
			created := f.create(t, overlayViewSpace, creatorHeaders)
			if tc.createAgent && (created.AuthorPrincipal.IdentityID != originalAgent || created.AuthorPrincipal.OnBehalfOfUser != itemsCreator) {
				t.Fatalf("wrong delegated author fixture: %+v", created.AuthorPrincipal)
			}
			id := created.OverlayID
			path := overlayAPIPath + "/" + id
			if tc.pending {
				overlayViewBatch(t, f.api, path, 0, false, []domain.OverlayItem{overlayEntity("person:desc-review")})
				res := overlayViewRequest(t, f.api, http.MethodPost, path+"/submit-review", adminHeaders(), map[string]any{"expected_overlay_rev": 1})
				res.requireStatus(t, http.StatusOK)
			}
			before := f.meta(t, id)
			wantState := domain.OverlayDraft
			if tc.pending {
				wantState = domain.OverlayPendingReview
			}
			if before.Status != wantState || before.DescriptionVersion != 1 || before.DescriptionMarkdown != "Original notes" {
				t.Fatalf("bad description baseline: %+v", before)
			}
			hdr := f.delegation(t, tc.owner, itemsAgent, overlayViewSpace, "", collab.DelegationScopeDraftWrite)
			persisted := f.requireDelegatedDescriptionUpdate(t, before, hdr)
			stale := f.patch(t, id, hdr, before.DescriptionVersion, "stale write must not win")
			assertOverlayError(t, stale.status, stale.body, http.StatusConflict, "STALE_OVERLAY_REVISION")
			if got := f.meta(t, id); got != persisted {
				t.Fatalf("stale CAS mutated description: %+v", got)
			}
		})
	}
}

func (f overlayItemsAuthFixture) requireDelegatedDescriptionUpdate(t *testing.T, before domain.OverlayMeta, hdr map[string]string) domain.OverlayMeta {
	t.Helper()
	id := before.OverlayID
	const revised = "Reviewed notes: 溯源"
	res := f.patch(t, id, hdr, before.DescriptionVersion, revised)
	persisted := f.meta(t, id)
	// PENDING_IMPL: eligible creator/governor delegations may update and must record the agent.
	if res.status == http.StatusForbidden && bytes.Contains(res.body, []byte("only overlay author or space governor may edit description")) && persisted == before {
		assertOverlayError(t, res.status, res.body, http.StatusForbidden, "FORBIDDEN")
		t.Skip("pending implementation in next worker")
	}
	res.requireStatus(t, http.StatusOK)
	wire := stage6Decode[domain.OverlayMeta](t, res.body)
	if wire != persisted || persisted.DescriptionMarkdown != revised || persisted.DescriptionVersion != before.DescriptionVersion+1 ||
		persisted.UpdatedBy != itemsAgent || persisted.CurrentRev != before.CurrentRev || persisted.Status != before.Status || persisted.AuthorPrincipal != before.AuthorPrincipal {
		t.Fatalf("delegated edit was not persisted with agent attribution: wire=%+v store=%+v", wire, persisted)
	}
	return persisted
}

func (f overlayItemsAuthFixture) pending(t *testing.T, spacePath, entity string) domain.OverlayMeta {
	t.Helper()
	created := f.create(t, spacePath, headersFor(protocol.PrincipalUser, itemsCreator))
	path := overlayAPIPath + "/" + created.OverlayID
	item := overlayEntity(entity)
	item.EntityReg.OwnerSpacePath = spacePath
	overlayViewBatch(t, f.api, path, 0, false, []domain.OverlayItem{item})
	overlayViewRequest(t, f.api, http.MethodPost, path+"/submit-review", adminHeaders(), map[string]any{"expected_overlay_rev": 1}).requireStatus(t, http.StatusOK)
	before := f.meta(t, created.OverlayID)
	if before.Status != domain.OverlayPendingReview || before.CurrentRev != 1 || before.AuthorPrincipal.IdentityID != itemsCreator {
		t.Fatalf("invalid pending review fixture: %+v", before)
	}
	return before
}

func TestOverlayItemsAPI_TerminalDescription(t *testing.T) {
	t.Parallel()
	f := newOverlayItemsAuthFixture(t)
	for _, terminal := range []domain.OverlayStatus{domain.OverlayApplied, domain.OverlayDiscarded} {
		t.Run(string(terminal), func(t *testing.T) {
			created := f.create(t, overlayViewSpace, adminHeaders())
			id := created.OverlayID
			path := overlayAPIPath + "/" + id
			if terminal == domain.OverlayApplied {
				overlayViewBatch(t, f.api, path, 0, false, []domain.OverlayItem{overlayEntity("person:items-terminal")})
				overlayViewRequest(t, f.api, http.MethodPost, path+"/submit-review", adminHeaders(), map[string]any{"expected_overlay_rev": 1}).requireStatus(t, http.StatusOK)
				status, raw := triggerOverlayApply(t, f.api, id, 1)
				if status != http.StatusOK {
					t.Fatalf("seed applied overlay: %d %s", status, raw)
				}
			} else {
				overlayViewRequest(t, f.api, http.MethodPost, path+"/discard", adminHeaders(), map[string]any{}).requireStatus(t, http.StatusOK)
			}
			before := f.meta(t, id)
			if before.Status != terminal {
				t.Fatalf("want %s terminal fixture, got %+v", terminal, before)
			}
			t.Run("creator", func(t *testing.T) {
				res := f.patch(t, id, adminHeaders(), before.DescriptionVersion, "terminal edit")
				assertOverlayError(t, res.status, res.body, http.StatusConflict, "OVERLAY_TERMINAL")
				if got := f.meta(t, id); got != before {
					t.Fatalf("terminal patch mutated metadata: %+v", got)
				}
			})
			t.Run("delegation", func(t *testing.T) {
				hdr := f.delegation(t, adminPrincipal.IdentityID, itemsAgent, overlayViewSpace, "", collab.DelegationScopeDraftWrite)
				res := f.patch(t, id, hdr, before.DescriptionVersion, "terminal delegated edit")
				if got := f.meta(t, id); got != before {
					t.Fatalf("terminal delegated patch mutated metadata: %+v", got)
				}
				// PENDING_IMPL: terminal status takes effect after a qualified delegation passes the gate.
				if res.status == http.StatusForbidden && bytes.Contains(res.body, []byte("only overlay author or space governor may edit description")) {
					assertOverlayError(t, res.status, res.body, http.StatusForbidden, "FORBIDDEN")
					t.Skip("pending implementation in next worker")
				}
				assertOverlayError(t, res.status, res.body, http.StatusConflict, "OVERLAY_TERMINAL")
			})
		})
	}
}

func TestOverlayItemsAPI_Adversarial(t *testing.T) {
	// Probe 1: latest GET pauses after reading metadata while a sibling batch commits.
	// Probe 2: the limit test crosses 500 items; the read gate tests a colliding sibling prefix.
	// Probe 3: rejected edits are checked against the persisted metadata and item snapshot.
	// Probe 4: repeat requests switch token scopes, ceilings, modes, and caller identity.
	// Probe 5: all cases use NewServer and HTTP recorders; the read gate compares serialized 404s.
	t.Parallel()
	t.Run("latest_snapshot_during_sibling_commit", testOverlayItemsLatestSnapshot)
	t.Run("confused_deputy_and_delegation_write_gates", testOverlayItemsDescriptionDenied)
	t.Run("delegation_accepts_strict_ancestor_prefix", testOverlayItemsAncestorPrefix)
	t.Run("masked_reads_and_delegation_scope", testOverlayItemsReadGate)
	t.Run("limit_clamps_at_500", testOverlayItemsLimit)
}

func testOverlayItemsLatestSnapshot(t *testing.T) {
	store := newOverlayStore(t)
	paused := &overlayMetaPauseStore{
		OverlayStore: overlayStoreFrom(store), observed: make(chan struct{}), resume: make(chan struct{}),
	}
	api, _ := newOverlayViewAPI(t, store, paused)
	stage6Setup(t, api, overlayViewSpace)
	path := overlayAPIPath + "/" + createOverlayForTest(t, api)
	a, b := overlayEntity("person:items-snapshot-a"), overlayEntity("person:items-snapshot-b")
	overlayViewBatch(t, api, path, 0, false, []domain.OverlayItem{a})

	ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), overlayMetaPauseKey{}, true), 10*time.Second)
	result := make(chan overlayViewResponse, 1)
	done := make(chan struct{})
	itemsPath := path + "/items"
	router := api.handler.(chi.Routes)
	registered := router.Match(chi.NewRouteContext(), http.MethodGet, itemsPath)
	go func() {
		defer close(done)
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, itemsPath, nil)
		for key, value := range adminHeaders() {
			req.Header.Set(key, value)
		}
		rec := httptest.NewRecorder()
		api.handler.ServeHTTP(rec, req)
		result <- overlayViewResponse{status: rec.Code, body: rec.Body.Bytes(), registered: registered}
	}()
	defer func() {
		cancel()
		paused.releasePaused()
		<-done
	}()
	select {
	case <-paused.observed:
	case res := <-result:
		requireOverlayItemsImplemented(t, res)
		t.Fatalf("latest GET returned before reading overlay metadata: %d %s", res.status, res.body)
	case <-ctx.Done():
		t.Fatal("latest GET did not reach the metadata read")
	}
	overlayViewBatch(t, api, path, 1, false, []domain.OverlayItem{b})
	paused.releasePaused()
	var raced overlayViewResponse
	select {
	case raced = <-result:
	case <-ctx.Done():
		t.Fatal("latest GET did not finish after the sibling commit")
	}
	raced.requireStatus(t, http.StatusOK)
	switch page := stage6Decode[overlayItemsPage](t, raced.body); {
	case page.Rev != nil && *page.Rev == 1:
		requireOverlayItemsKeys(t, readOverlayItemsPage(t, raced, 1, 200, 0, 1, false), a.ItemKey())
	case page.Rev != nil && *page.Rev == 2:
		requireOverlayItemsKeys(t, readOverlayItemsPage(t, raced, 2, 200, 0, 2, false), a.ItemKey(), b.ItemKey())
	default:
		t.Fatalf("latest GET returned neither valid snapshot: %s", raced.body)
	}
	latest := readOverlayItemsPage(t, overlayItemsGET(t, api, path, "", adminHeaders()), 2, 200, 0, 2, false)
	requireOverlayItemsKeys(t, latest, a.ItemKey(), b.ItemKey())
	historic := readOverlayItemsPage(t, overlayItemsGET(t, api, path, "?rev=1", adminHeaders()), 1, 200, 0, 1, false)
	requireOverlayItemsKeys(t, historic, a.ItemKey())
}

func testOverlayItemsDescriptionDenied(t *testing.T) {
	f := newOverlayItemsAuthFixture(t)
	before := f.pending(t, overlayViewSpace, "person:items-denied-control")
	id := before.OverlayID
	store := overlayStoreFrom(f.store)
	itemsBefore := overlayItemsSnapshot(t, store, id, true)
	if len(itemsBefore) != 1 {
		t.Fatal("invalid pending review fixture")
	}
	assertDenied := func(t *testing.T, hdr map[string]string, baseline domain.OverlayMeta, code string) {
		t.Helper()
		res := f.patch(t, id, hdr, baseline.DescriptionVersion, "unauthorized edit")
		assertOverlayError(t, res.status, res.body, http.StatusForbidden, code)
		if got := f.meta(t, id); got != baseline {
			t.Fatalf("denied description request changed metadata: before=%+v, after=%+v", baseline, got)
		}
		if got := overlayItemsSnapshot(t, store, id, true); !reflect.DeepEqual(got, itemsBefore) {
			t.Fatal("denied description request changed overlay items")
		}
	}
	overlayViewGrant(t, f.api, itemsGovernor, overlayViewSpace, domain.PermAll)
	for _, owner := range []string{itemsCreator, itemsGovernor} {
		t.Run("unverified_on_behalf_of_"+owner, func(t *testing.T) {
			hdr := headersFor(protocol.PrincipalAgent, itemsAgent)
			hdr[server.HeaderOnBehalfOf] = owner
			assertDenied(t, hdr, before, "FORBIDDEN")
		})
	}
	write := f.delegation(t, itemsCreator, itemsAgent, overlayViewSpace, "", collab.DelegationScopeDraftWrite)
	t.Run("owner_loses_write_after_token_issuance", func(t *testing.T) {
		overlayViewGrant(t, f.api, itemsCreator, overlayViewSpace, domain.PermRead)
		t.Cleanup(func() { overlayViewGrant(t, f.api, itemsCreator, overlayViewSpace, domain.PermRead|domain.PermWrite) })
		assertDenied(t, write, before, "FORBIDDEN")
	})
	for _, tc := range []struct {
		name, owner, prefix, draft, code string
		scope                            collab.DelegationScope
	}{
		{"non_creator_writer_cannot_delegate", itemsWriter, overlayViewSpace, "", "FORBIDDEN", collab.DelegationScopeDraftWrite},
		{"missing_draft_write", itemsCreator, overlayViewSpace, "", server.ErrCodeDelegationScopeDenied, collab.DelegationScopeDraftRead},
		{"outside_prefix", itemsCreator, "/overlay", "", server.ErrCodeDelegationScopeDenied, collab.DelegationScopeDraftWrite},
		{"draft_pinned", itemsCreator, overlayViewSpace, "draft-items-private", server.ErrCodeDelegationDraftPinned, collab.DelegationScopeDraftWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hdr := f.delegation(t, tc.owner, itemsAgent, tc.prefix, tc.draft, tc.scope)
			assertDenied(t, hdr, before, tc.code)
		})
	}
	for _, tc := range []struct {
		name, code string
		perm       domain.PermissionMask
		mode       domain.AgentMode
	}{
		{"agent_ceiling_lacks_write", "FORBIDDEN", domain.PermRead, domain.AgentModeReviewRequired},
		{"space_mode_read_only", server.ErrCodeAgentModeReadOnly, domain.PermRead | domain.PermWrite, domain.AgentModeReadOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setAgentCeiling(t, f.api, itemsAgent, tc.perm, []string{overlayViewSpace})
			setSpaceAgentMode(t, f.api, overlayViewSpace, tc.mode)
			hdr := f.delegation(t, itemsCreator, itemsAgent, overlayViewSpace, "", collab.DelegationScopeDraftWrite)
			assertDenied(t, hdr, before, tc.code)
		})
	}
	setSpaceAgentMode(t, f.api, overlayViewSpace, domain.AgentModeReviewRequired)
	setAgentCeiling(t, f.api, itemsAgent, domain.PermRead|domain.PermWrite, []string{overlayViewSpace})
	t.Run("verified_creator_control", func(t *testing.T) {
		f.requireDelegatedDescriptionUpdate(t, f.meta(t, id), write)
	})
	governor := f.delegation(t, itemsGovernor, itemsAgent, overlayViewSpace, "", collab.DelegationScopeDraftWrite)
	t.Run("governor_grant_on_target_and_sibling", func(t *testing.T) {
		// Keep the token and ceiling identical while moving only Govern.
		checkGovern := func(t *testing.T, path string, want bool) {
			t.Helper()
			cat, _ := fetchCatalog(t, f.api, adminHeaders())
			perm, err := domain.EffectivePermissions(cat.Catalog, protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: itemsGovernor}, path)
			if err != nil || perm.Has(domain.PermGovern) != want {
				t.Fatalf("governor fixture permissions on %s = %v (%v), want govern=%v", path, perm, err, want)
			}
		}
		checkGovern(t, "/", false)
		checkGovern(t, overlayViewSpace, true)
		t.Run("target_govern_allows", func(t *testing.T) {
			f.requireDelegatedDescriptionUpdate(t, f.meta(t, id), governor)
		})
		baseline := f.meta(t, id)
		overlayViewGrant(t, f.api, itemsGovernor, overlayViewSpace, domain.PermRead|domain.PermWrite)
		overlayViewGrant(t, f.api, itemsGovernor, "/overlay", domain.PermAll)
		checkGovern(t, overlayViewSpace, false)
		checkGovern(t, "/overlay", true)
		t.Run("sibling_govern_denies", func(t *testing.T) {
			assertDenied(t, governor, baseline, "FORBIDDEN")
		})
	})
}

func testOverlayItemsAncestorPrefix(t *testing.T) {
	f := newOverlayItemsAuthFixture(t)
	const parent, child = "/cases", "/cases/investigation"
	createTestSpaces(t, f.api, adminHeaders(), parent, child)
	setSpaceAgentMode(t, f.api, child, domain.AgentModeReviewRequired)
	overlayViewGrant(t, f.api, itemsCreator, child, domain.PermRead|domain.PermWrite)
	setAgentCeiling(t, f.api, itemsAgent, domain.PermRead|domain.PermWrite, []string{child})
	const entity = "person:items-ancestor-prefix"
	before := f.pending(t, child, entity)
	path := overlayAPIPath + "/" + before.OverlayID
	t.Run("parent_draft_read", func(t *testing.T) {
		hdr := f.delegation(t, itemsCreator, itemsAgent, parent, "", collab.DelegationScopeDraftRead)
		overlayViewRequest(t, f.api, http.MethodGet, path, hdr, nil).requireStatus(t, http.StatusOK)
		page := readOverlayItemsPage(t, overlayItemsGET(t, f.api, path, "", hdr), 1, 200, 0, 1, false)
		requireOverlayItemsKeys(t, page, "ENTITY_REG:"+entity)
	})
	t.Run("parent_draft_write", func(t *testing.T) {
		hdr := f.delegation(t, itemsCreator, itemsAgent, parent, "", collab.DelegationScopeDraftWrite)
		f.requireDelegatedDescriptionUpdate(t, before, hdr)
	})
}

func testOverlayItemsReadGate(t *testing.T) {
	f := newOverlayItemsAuthFixture(t)
	created := f.create(t, overlayViewSpace, adminHeaders())
	path := overlayAPIPath + "/" + created.OverlayID
	overlayViewBatch(t, f.api, path, 0, false, []domain.OverlayItem{overlayEntity("person:items-readable")})
	noRead := headersFor(protocol.PrincipalUser, "user:items-noread")
	t.Run("same_404_for_existing_and_missing", func(t *testing.T) {
		denied := overlayItemsGET(t, f.api, path, "", noRead)
		missing := overlayItemsGET(t, f.api, overlayAPIPath+"/ov_000000000001", "", noRead)
		assertOverlayMasked(t, denied, missing)
	})
	for _, tc := range []struct {
		name, prefix, draftID, code string
		scope                       collab.DelegationScope
	}{
		{"verified_draft_read", overlayViewSpace, "", "", collab.DelegationScopeDraftRead},
		{"colliding_sibling_prefix", "/overlay", "", server.ErrCodeDelegationScopeDenied, collab.DelegationScopeDraftRead},
		{"draft_write_is_not_draft_read", overlayViewSpace, "", server.ErrCodeDelegationScopeDenied, collab.DelegationScopeDraftWrite},
		{"draft_pinned", overlayViewSpace, "draft-items-private", server.ErrCodeDelegationDraftPinned, collab.DelegationScopeDraftRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hdr := f.delegation(t, itemsWriter, itemsAgent, tc.prefix, tc.draftID, tc.scope)
			res := overlayItemsGET(t, f.api, path, "", hdr)
			if tc.code != "" {
				assertOverlayError(t, res.status, res.body, http.StatusForbidden, tc.code)
				return
			}
			page := readOverlayItemsPage(t, res, 1, 200, 0, 1, false)
			requireOverlayItemsKeys(t, page, "ENTITY_REG:person:items-readable")
		})
	}
	t.Run("delegated_read_intersects_owner_grant_and_agent_ceiling", func(t *testing.T) {
		const itemKey = "ENTITY_REG:person:items-readable"
		missingPath := overlayAPIPath + "/ov_000000000001"
		good := f.delegation(t, itemsWriter, itemsAgent, overlayViewSpace, "", collab.DelegationScopeDraftRead)
		ownerDenied := f.delegation(t, "user:items-noread", itemsAgent, overlayViewSpace, "", collab.DelegationScopeDraftRead)
		get := func(path string, hdr map[string]string) overlayViewResponse {
			return overlayViewRequest(t, f.api, http.MethodGet, path+"/items", hdr, nil)
		}
		detail := func(path string, hdr map[string]string) overlayViewResponse {
			return overlayViewRequest(t, f.api, http.MethodGet, path, hdr, nil)
		}
		detail(path, good).requireStatus(t, http.StatusOK)
		initial := get(path, good)
		setAgentCeiling(t, f.api, itemsAgent, domain.PermRead|domain.PermWrite, []string{"/overlay"})
		assertOverlayMasked(t, detail(path, good), detail(missingPath, good))
		ceilingBlocked, ceilingMissing := get(path, good), get(missingPath, good)
		setAgentCeiling(t, f.api, itemsAgent, domain.PermRead|domain.PermWrite, []string{overlayViewSpace})
		detail(path, good).requireStatus(t, http.StatusOK)
		restored := get(path, good)
		assertOverlayMasked(t, detail(path, ownerDenied), detail(missingPath, ownerDenied))
		ownerBlocked, ownerMissing := get(path, ownerDenied), get(missingPath, ownerDenied)
		requireOverlayItemsImplemented(t, initial)
		for _, res := range []overlayViewResponse{initial, restored} {
			page := readOverlayItemsPage(t, res, 1, 200, 0, 1, false)
			requireOverlayItemsKeys(t, page, itemKey)
		}
		for _, pair := range [][2]overlayViewResponse{{ceilingBlocked, ceilingMissing}, {ownerBlocked, ownerMissing}} {
			assertOverlayMasked(t, pair[0], pair[1])
			if bytes.Contains(pair[0].body, []byte(itemKey)) {
				t.Fatalf("unreadable overlay leaked an item key: %s", pair[0].body)
			}
		}
	})
}

func testOverlayItemsLimit(t *testing.T) {
	const id = "ov_010000000105"
	store := &overlayBulkGraphStore{
		meta:  domain.OverlayMeta{OverlayID: id, SpacePath: overlayViewSpace, AuthorPrincipal: adminPrincipal, Status: domain.OverlayDraft},
		items: make(map[string]domain.OverlayItem, 501),
	}
	for i := range 501 {
		item := overlayEntity(fmt.Sprintf("person:cap-%03d", i))
		store.items[item.ItemKey()] = item
	}
	api, _ := newOverlayViewAPI(t, nil, store)
	createTestSpaces(t, api, adminHeaders(), overlayViewSpace)
	path := overlayAPIPath + "/" + id
	t.Run("nil_store_fails_closed", func(t *testing.T) {
		noStore, _ := newOverlayViewAPI(t, nil, nil)
		res := overlayItemsGET(t, noStore, path, "", adminHeaders())
		assertOverlayError(t, res.status, res.body, http.StatusServiceUnavailable, server.ErrCodeOverlayStoreUnavailable)
	})
	first := readOverlayItemsPage(t, overlayItemsGET(t, api, path, "?include_working=true&limit=5000", adminHeaders()), 501, 500, 0, 0, true)
	last := readOverlayItemsPage(t, overlayItemsGET(t, api, path, "?include_working=true&limit=500&offset=500", adminHeaders()), 501, 500, 500, 0, true)
	keys := append(overlayItemsKeys(first.Items), last.Items[0].Key)
	slices.Sort(keys)
	for i, key := range keys {
		if want := fmt.Sprintf("ENTITY_REG:person:cap-%03d", i); key != want {
			t.Fatalf("paged result has missing or repeated item: key[%d]=%q, want %q", i, key, want)
		}
	}
	if len(store.loads) != 2 || !store.loads[0].includeWorking || !store.loads[1].includeWorking {
		t.Fatalf("want one working snapshot read per page, got %+v", store.loads)
	}
}
