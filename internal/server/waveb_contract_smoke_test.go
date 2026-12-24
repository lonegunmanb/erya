package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

func TestWaveBContractSmoke(t *testing.T) {
	t.Parallel()
	t.Run("wiki_comments_inbox", waveBWikiChain)
	t.Run("blob_media_session", waveBBlobChain)
	t.Run("archive_restore", waveBArchiveChain)
}

func waveBWikiChain(t *testing.T) {
	ctx := t.Context()
	owner := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:owner"}
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:editor"}
	var store collab.Store = &waveBCollabStore{}
	defer func() { waveBCheckErr(t, store.Close()) }()

	const entityID = "org:a"
	const space = "/research"
	put := waveBJSON(t, server.WikiPutReq{
		BaseVersion: 1, ContentMarkdown: "## 依据\n[[rel:cites->org:b@obs:report]]", Summary: "Add citation",
		RetractLinks: []collab.RetractLinkSpec{{Kind: collab.RetractPeerLink, LinkID: "link:old", Reason: "Correction"}},
	})
	doc := collab.WikiDocument{EntityID: entityID, Version: 1, ContentMarkdown: "## 依据", AuthorPrincipal: owner}
	_, err := store.PutWikiDocument(ctx, 0, doc)
	waveBCheckErr(t, err)
	proposal := collab.WikiProposal{
		ProposalID: "pr:1", EntityID: entityID, Status: collab.ProposalPending,
		BaseVersion: put.BaseVersion, ProposedMarkdown: put.ContentMarkdown, RetractLinks: put.RetractLinks,
		Summary: put.Summary, AuthorPrincipal: author,
		PendingLedgerAdds: []collab.PendingLedgerAddSpec{{Kind: collab.PrimitiveRelation,
			Predicate: "cites", Direction: collab.DirectionOutgoing, EntityID: "org:b", ObservationID: "report"}},
	}
	proposal, err = store.CreateWikiProposal(ctx, proposal)
	waveBCheckErr(t, err)
	waveBJSON(t, server.WikiPutResp{Proposal: &proposal})
	queued, err := store.ListWikiProposals(ctx, collab.WikiProposalFilter{EntityIDs: []string{entityID}, Status: collab.ProposalPending, Limit: 50})
	waveBCheckErr(t, err)
	if len(queued) != 1 || queued[0].ProposalID != proposal.ProposalID {
		t.Fatalf("queued proposals = %+v", queued)
	}
	waveBJSON(t, server.WikiProposalsResp{Proposals: queued})
	commentReq := waveBJSON(t, server.CommentAddReq{
		SpacePath: space, TargetKind: collab.CommentTargetWikiProposal, AnchorRef: "h2-1", Body: "Please verify the source",
	})
	target := collab.CommentTarget{Kind: commentReq.TargetKind, ID: proposal.ProposalID, SpacePath: commentReq.SpacePath}
	comment, err := store.CreateReviewComment(ctx, collab.ReviewComment{
		CommentID: "c:1", SpacePath: target.SpacePath, TargetKind: target.Kind, TargetID: target.ID,
		AnchorRef: commentReq.AnchorRef, Body: commentReq.Body, AuthorPrincipal: owner,
	})
	waveBCheckErr(t, err)
	for _, resolved := range []bool{true, false} {
		req := waveBJSON(t, server.CommentResolveReq{SpacePath: space, Resolved: resolved})
		comment, err = store.SetReviewCommentResolved(ctx, target, comment.CommentID, req.Resolved, owner)
		waveBCheckErr(t, err)
	}
	comments, err := store.ListReviewComments(ctx, target)
	waveBCheckErr(t, err)
	listed := waveBJSON(t, server.CommentsResp{Comments: comments})
	if len(listed.Comments) != 1 || listed.Comments[0].Resolved {
		t.Fatalf("comments after reopening = %+v", listed)
	}
	count, err := store.CountUnresolvedReviewComments(ctx, target)
	waveBCheckErr(t, err)
	inbox := waveBJSON(t, server.InboxResp{Items: []server.InboxItem{{
		Kind: server.InboxWikiProposal, SpacePath: space, EntityID: entityID, ProposalID: queued[0].ProposalID,
		PendingLedgerAdds: queued[0].PendingLedgerAdds, RetractLinks: queued[0].RetractLinks, UnresolvedCommentCount: &count,
	}}})
	item := inbox.Items[0]
	if item.ProposalID != comment.TargetID || item.UnresolvedCommentCount == nil || *item.UnresolvedCommentCount != 1 ||
		item.PendingLedgerAdds[0].ObservationID != "report" || item.RetractLinks[0].LinkID != "link:old" {
		t.Fatalf("bad inbox handoff: %+v", item)
	}

	waveBApproveWiki(t, store, item.ProposalID, owner)
	waveBReadWiki(t, store, entityID, space, author)
}

func waveBApproveWiki(t *testing.T, store collab.Store, proposalID string, owner protocol.CallerPrincipal) {
	t.Helper()
	ctx := t.Context()
	review := waveBJSON(t, server.WikiReviewReq{Approve: true, Comment: "Checked report"})
	proposal, lease, err := store.AcquireProposalApproval(ctx, proposalID)
	waveBCheckErr(t, err)
	if proposal.Status != collab.ProposalApproving {
		t.Fatalf("acquired proposal status = %s", proposal.Status)
	}
	if _, err := store.RejectWikiProposal(ctx, proposalID, owner, "Already in review"); !errors.Is(err, collab.ErrProposalNotPending) {
		t.Fatalf("rejection while approval lease held = %v", err)
	}
	if _, _, err := store.AcquireProposalApproval(ctx, proposalID); !errors.Is(err, collab.ErrProposalNotPending) {
		t.Fatalf("second acquisition = %v", err)
	}
	// Simulate a transient actor failure, then retry through the same interface.
	waveBCheckErr(t, store.ReleaseProposalApproval(ctx, lease))
	proposal, nextLease, err := store.AcquireProposalApproval(ctx, proposalID)
	waveBCheckErr(t, err)
	doc := collab.WikiDocument{
		EntityID: proposal.EntityID, Version: proposal.BaseVersion + 1, AuthorPrincipal: proposal.AuthorPrincipal,
		ContentMarkdown: "## 依据\n[[rel:cites->org:b#clm:c1#lnk:l1@obs:report]]",
	}
	if _, _, err := store.CommitProposalApproval(ctx, lease, doc, owner, review.Comment); !errors.Is(err, collab.ErrProposalNotPending) {
		t.Fatalf("released lease committed after reacquisition: %v", err)
	}
	committed, approved, err := store.CommitProposalApproval(ctx, nextLease, doc, owner, review.Comment)
	waveBCheckErr(t, err)
	reviewed := waveBJSON(t, server.WikiReviewResp{Proposal: approved, Document: &committed})
	if reviewed.Proposal.Status != collab.ProposalApproved || reviewed.Document.Version != 2 {
		t.Fatalf("bad approval handoff: %+v", reviewed)
	}
}

func waveBReadWiki(t *testing.T, store collab.Store, entityID, space string, author protocol.CallerPrincipal) {
	t.Helper()
	ctx := t.Context()
	draftReq := waveBJSON(t, server.DraftPutReq{ContentMarkdown: "## 新草稿", Summary: "Next edit"})
	draft, err := store.PutUserDraft(ctx, collab.UserDraft{
		OwnerUserID: author.IdentityID, EntityID: entityID, ContentMarkdown: draftReq.ContentMarkdown, Summary: draftReq.Summary,
	})
	waveBCheckErr(t, err)
	if _, err := store.GetUserDraft(ctx, "user:other", entityID); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("draft read by different owner = %v", err)
	}
	got, err := store.GetUserDraft(ctx, author.IdentityID, entityID)
	waveBCheckErr(t, err)
	drafts, err := store.ListUserDrafts(ctx, author.IdentityID)
	waveBCheckErr(t, err)
	if got != draft || len(waveBJSON(t, server.DraftsResp{Drafts: drafts}).Drafts) != 1 {
		t.Fatal("owner's draft missing from read or list")
	}
	doc, err := store.GetWikiDocument(ctx, entityID, 0)
	waveBCheckErr(t, err)
	read := waveBJSON(t, server.WikiReadResp{
		EntityID: doc.EntityID, OwnerSpacePath: space, Version: doc.Version, ContentMarkdown: doc.ContentMarkdown,
		Headings: []collab.Heading{{Level: 2, ID: "h2-1", Text: "依据"}}, HasUserDraft: got.EntityID == doc.EntityID,
		Entities:     map[string]server.WikiEntity{"org:b": {Name: "B", Visibility: domain.VisibilityPublic, SpacePath: "/source"}},
		Claims:       map[string]server.WikiClaim{"c1": {Predicate: "cites", Polarity: domain.PolarityPositive, Status: domain.StatusSupported}},
		Links:        map[string]server.WikiLink{"l1": {Status: domain.PeerLinkActive, Version: 1, Predicate: "cites"}},
		Observations: map[string]server.WikiObservation{"report": {Title: "Report", MediaCategory: domain.MediaDocument, Timestamps: []domain.MediaTimestamp{}}},
	})
	if !read.HasUserDraft || read.Version != 2 || !strings.Contains(read.ContentMarkdown, "#clm:c1#lnk:l1@obs:report") {
		t.Fatalf("bad hydration handoff: %+v", read)
	}
	waveBCheckErr(t, store.DeleteUserDraft(ctx, author.IdentityID, entityID))
}

func waveBBlobChain(t *testing.T) {
	ctx := t.Context()
	var store blob.BlobStore = &waveBBlobStore{}
	defer func() { waveBCheckErr(t, store.Close()) }()
	meta, err := store.Put(ctx, strings.NewReader("recording"), blob.UploadOptions{
		SpacePath: "/research", Filename: "recording.mp3", Title: "Interview", MaxBytes: 50 << 20,
		Visibility: domain.VisibilityInternal,
	})
	waveBCheckErr(t, err)
	meta = waveBJSON(t, meta)
	obs := waveBJSON(t, domain.Observation{
		ID: "o1", SpacePath: meta.SpacePath, SourceID: "source:1", SourceKind: domain.SourceDirectRecord,
		Title: meta.Title, BlobID: meta.BlobID, ExternalURL: "https://example.test/interview", MediaCategory: meta.MediaCategory,
		Timestamps: []domain.MediaTimestamp{{Label: "开始", OffsetSec: 0}, {Label: "Introduction", OffsetSec: 12}},
	})
	graph := waveBJSON(t, domain.GraphObservationNode{
		ObsID: obs.ID, SpacePath: obs.SpacePath, Title: obs.Title, BlobID: obs.BlobID, ExternalURL: obs.ExternalURL,
		MediaCategory: obs.MediaCategory, Timestamps: obs.Timestamps,
	})
	hydrated := waveBJSON(t, server.WikiObservation{
		Title: graph.Title, BlobID: graph.BlobID, ExternalURL: graph.ExternalURL, MediaCategory: graph.MediaCategory, Timestamps: graph.Timestamps,
	})
	session := waveBJSON(t, server.SessionResp{ExpiresAt: time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)})
	stat, err := store.Stat(ctx, hydrated.BlobID)
	waveBCheckErr(t, err)
	if stat != meta || hydrated.Timestamps[1].OffsetSec != 12 || hydrated.MediaCategory != "AUDIO" || session.ExpiresAt.IsZero() {
		t.Fatalf("bad media handoff: %+v, %+v, %+v", stat, hydrated, session)
	}
	stream, err := store.Open(ctx, stat.BlobID)
	waveBCheckErr(t, err)
	defer func() { waveBCheckErr(t, stream.Close()) }()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/blobs/"+stat.BlobID, nil)
	req.Header.Set("Range", "bytes=1-3")
	recorder := httptest.NewRecorder()
	http.ServeContent(recorder, req, stat.Filename, stat.CreatedAt, stream)
	if recorder.Code != http.StatusPartialContent || recorder.Body.String() != "eco" {
		t.Fatalf("range response = %d %q", recorder.Code, recorder.Body.String())
	}
}

func waveBArchiveChain(t *testing.T) {
	spaceReq := waveBJSON(t, server.ArchiveSpaceHTTPReq{SpacePath: "/research", ConfirmPath: "/research", Reason: "Inactive"})
	space := domain.ArchiveSpaceReq(spaceReq)
	entitiesReq := waveBJSON(t, server.ArchiveEntitiesHTTPReq{
		SpacePath: space.SpacePath, EntityIDs: []string{"org:a"}, Reason: space.Reason,
	})
	entities := domain.ArchiveEntitiesReq(entitiesReq)
	result := waveBJSON(t, domain.ArchiveMutationResult{
		ArchiveBatchID: "batch1", AffectedSpacePaths: []string{entities.SpacePath}, AffectedEntityIDs: entities.EntityIDs,
		RevokedLinkIDs: []string{"link:1"}, ClaimScopes: []domain.ArchiveClaimScope{
			{ArchiveBatchID: "batch1", SpacePath: entities.SpacePath, EntityIDs: entities.EntityIDs},
		},
	})
	archived := waveBJSON(t, domain.SpaceNode{
		Path: space.ConfirmPath, Archived: true, ArchiveBatchID: result.ArchiveBatchID,
		ArchiveMode: domain.ArchiveModeDirect, ArchivedBy: "user:owner", ArchivedAtSeq: 3,
	})
	bin := waveBJSON(t, server.ArchiveBinResp{Items: []domain.ArchivedCatalogItem{
		{Kind: domain.ArchiveKindSpace, ID: archived.Path, SpacePath: archived.Path, ArchiveBatchID: archived.ArchiveBatchID},
		{Kind: domain.ArchiveKindEntity, ID: result.AffectedEntityIDs[0], SpacePath: entities.SpacePath, ArchiveBatchID: result.ArchiveBatchID},
		{Kind: domain.ArchiveKindClaim, ID: "claim:1", SpacePath: entities.SpacePath, ArchiveBatchID: result.ArchiveBatchID},
	}})
	item := bin.Items[1]
	restore := waveBJSON(t, server.RestoreArchivedHTTPReq{
		Kind: item.Kind, ID: item.ID, ToSpacePath: "/active", RestoreLocalClaims: true,
	})
	domainReq := waveBJSON(t, domain.RestoreArchivedReq{Kind: restore.Kind, ID: restore.ID, ToSpacePath: restore.ToSpacePath, WithParents: restore.WithParents})
	if domainReq.ID != entities.EntityIDs[0] || !restore.RestoreLocalClaims || domainReq.ToSpacePath != "/active" {
		t.Fatalf("bad restore handoff: %+v", restore)
	}
	scope := result.ClaimScopes[0]
	id := domain.ArchiveTombstoneID(scope.ArchiveBatchID, bin.Items[2].ID)
	if id != "tb-archive-batch1-claim:1" {
		t.Fatalf("archive tombstone ID = %q", id)
	}
	retraction := waveBJSON(t, domain.Tombstone{ID: "tb-restore-1", TargetKind: domain.TargetTombstone, TargetID: id})
	if !strings.HasPrefix(retraction.TargetID, "tb-archive-"+item.ArchiveBatchID+"-") || scope.SpacePath != item.SpacePath {
		t.Fatalf("bad restore tombstone: %+v", retraction)
	}
}

func TestWaveBContracts_Adversarial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"explicit_false_and_zero_offset", waveBCheckZeroWire},
		{"legacy_shapes", waveBCheckLegacyWire},
		{"manual_and_foreign_batch_not_archive_tombstones", waveBCheckTombstonePrefix},
		{"structured_validation_and_error_codes", waveBCheckErrorWire},
	} {
		t.Run(tc.name, tc.run)
	}
}

func waveBCheckZeroWire(t *testing.T) {
	waveBCheckJSON(t, server.CommentResolveReq{SpacePath: "/research", Resolved: false}, `{"space_path":"/research","resolved":false}`)
	waveBCheckJSON(t, domain.MediaTimestamp{Label: "开始", OffsetSec: 0}, `{"label":"开始","offset_sec":0}`)
	waveBCheckJSON(t, server.InboxResp{Items: []server.InboxItem{}}, `{"items":[]}`)
	waveBCheckJSON(t, server.ArchiveBinResp{Items: []domain.ArchivedCatalogItem{}}, `{"items":[]}`)
	waveBCheckJSON(t, server.SessionResp{ExpiresAt: time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)},
		`{"expires_at":"2026-12-23T08:00:00Z"}`)
}

func waveBCheckLegacyWire(t *testing.T) {
	waveBCheckJSON(t, waveBJSON(t, domain.Observation{ID: "o1"}),
		`{"id":"o1","space_path":"","source_id":"","source_kind":"","excerpt":"","seq":0,"author":{"kind":"","identity_id":""}}`)
	waveBCheckJSON(t, waveBJSON(t, domain.GraphObservationNode{ObsID: "o1"}), `{"obs_id":"o1"}`)
	waveBCheckJSON(t, waveBJSON(t, domain.SpaceNode{Path: "/research"}), `{"path":"/research"}`)
	waveBCheckJSON(t, waveBJSON(t, domain.EntityMeta{EntityID: "org:a", OwnerSpacePath: "/research"}),
		`{"entity_id":"org:a","owner_space_path":"/research"}`)
}

func waveBCheckTombstonePrefix(t *testing.T) {
	for _, tc := range []struct {
		id      string
		matches bool
	}{
		{domain.ArchiveTombstoneID("batch1", "c-2"), true},
		{domain.ArchiveTombstoneID("batch10", "c-2"), false},
		{"tb-manual-c-1", false},
	} {
		if got := strings.HasPrefix(tc.id, "tb-archive-batch1-"); got != tc.matches {
			t.Errorf("batch1 prefix matches %q = %t, want %t", tc.id, got, tc.matches)
		}
	}
}

func waveBCheckErrorWire(t *testing.T) {
	rec := httptest.NewRecorder()
	server.WriteErrorWithDetails(rec, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, "Invalid wiki syntax",
		server.WikiValidationDetails{Errors: []collab.ValidationError{{Line: 3, Col: 7, Code: "INVALID_ID", Message: "invalid entity ID"}}})
	var wire struct {
		Code    string                       `json:"code"`
		Details server.WikiValidationDetails `json:"details"`
	}
	waveBCheckErr(t, json.Unmarshal(rec.Body.Bytes(), &wire))
	if wire.Code != "INVALID_WIKI_SYNTAX" || len(wire.Details.Errors) != 1 || wire.Details.Errors[0].Col != 7 {
		t.Fatalf("malformed validation error: %s", rec.Body.String())
	}
}

func waveBJSON[T any](t *testing.T, in T) T {
	t.Helper()
	data, err := json.Marshal(in)
	waveBCheckErr(t, err)
	var out T
	waveBCheckErr(t, json.Unmarshal(data, &out))
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("%T round trip changed %+v to %+v (%s)", in, in, out, data)
	}
	return out
}

func waveBCheckJSON(t *testing.T, value any, want string) {
	t.Helper()
	data, err := json.Marshal(value)
	waveBCheckErr(t, err)
	var gotFields, wantFields map[string]any
	waveBCheckErr(t, json.Unmarshal(data, &gotFields))
	waveBCheckErr(t, json.Unmarshal([]byte(want), &wantFields))
	if !reflect.DeepEqual(gotFields, wantFields) {
		t.Fatalf("%T JSON = %s, want %s", value, data, want)
	}
}

func waveBCheckErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Each mock holds the single fixture used by the smoke chain.
type waveBCollabStore struct {
	doc      collab.WikiDocument
	proposal collab.WikiProposal
	lease    collab.ProposalApprovalLease
	leaseNum int
	draft    collab.UserDraft
	comment  collab.ReviewComment
	saga     collab.WikiSagaOperation
}

func (s *waveBCollabStore) GetWikiDocument(_ context.Context, entityID string, version uint64) (collab.WikiDocument, error) {
	if s.doc.EntityID != entityID || (version != 0 && s.doc.Version != version) {
		return collab.WikiDocument{}, collab.ErrNotFound
	}
	return s.doc, nil
}

func (s *waveBCollabStore) PutWikiDocument(_ context.Context, baseVersion uint64, doc collab.WikiDocument) (collab.WikiDocument, error) {
	if s.doc.Version != baseVersion {
		return collab.WikiDocument{}, collab.ErrStaleWikiVersion
	}
	s.doc = doc
	return doc, nil
}

func (s *waveBCollabStore) CreateWikiProposal(_ context.Context, proposal collab.WikiProposal) (collab.WikiProposal, error) {
	s.proposal = proposal
	return proposal, nil
}

func (s *waveBCollabStore) GetWikiProposal(_ context.Context, id string) (collab.WikiProposal, error) {
	if id != s.proposal.ProposalID {
		return collab.WikiProposal{}, collab.ErrNotFound
	}
	return s.proposal, nil
}

func (s *waveBCollabStore) ListWikiProposals(_ context.Context, filter collab.WikiProposalFilter) ([]collab.WikiProposal, error) {
	if s.proposal.Status == filter.Status && filter.Limit > 0 && len(filter.EntityIDs) == 1 && filter.EntityIDs[0] == s.proposal.EntityID {
		return []collab.WikiProposal{s.proposal}, nil
	}
	return nil, nil
}

func (s *waveBCollabStore) ListWikiProposalCandidates(_ context.Context, entityIDs []string, limit int) ([]collab.WikiProposalCandidate, error) {
	if s.proposal.ProposalID == "" || s.proposal.Status != collab.ProposalPending || limit == 0 {
		return nil, nil
	}
	if entityIDs != nil {
		found := false
		for _, id := range entityIDs {
			if id == s.proposal.EntityID {
				found = true
				break
			}
		}
		if !found {
			return nil, nil
		}
	}
	return []collab.WikiProposalCandidate{{
		ProposalID: s.proposal.ProposalID,
		EntityID:   s.proposal.EntityID,
		Status:     s.proposal.Status,
		CreatedAt:  s.proposal.CreatedAt,
	}}, nil
}

func (s *waveBCollabStore) AcquireProposalApproval(ctx context.Context, id string) (collab.WikiProposal, collab.ProposalApprovalLease, error) {
	proposal, err := s.GetWikiProposal(ctx, id)
	if err != nil {
		return collab.WikiProposal{}, collab.ProposalApprovalLease{}, err
	}
	if proposal.Status != collab.ProposalPending {
		return collab.WikiProposal{}, collab.ProposalApprovalLease{}, collab.ErrProposalNotPending
	}
	s.leaseNum++
	s.lease = collab.ProposalApprovalLease{ProposalID: id, Token: strconv.Itoa(s.leaseNum)}
	s.proposal.Status = collab.ProposalApproving
	return s.proposal, s.lease, nil
}

func (s *waveBCollabStore) ReleaseProposalApproval(_ context.Context, lease collab.ProposalApprovalLease) error {
	if s.lease != lease || s.proposal.Status != collab.ProposalApproving {
		return collab.ErrProposalNotPending
	}
	s.proposal.Status = collab.ProposalPending
	return nil
}

func (s *waveBCollabStore) ReclaimStaleProposalApproval(_ context.Context, id string) (bool, error) {
	if id != s.proposal.ProposalID || s.proposal.Status != collab.ProposalApproving {
		return false, nil
	}
	s.proposal.Status = collab.ProposalPending
	return true, nil
}

func (s *waveBCollabStore) PutWikiSagaOperation(_ context.Context, operation collab.WikiSagaOperation) error {
	s.saga = operation
	return nil
}

func (s *waveBCollabStore) GetWikiSagaOperation(_ context.Context, operationID string) (collab.WikiSagaOperation, error) {
	if operationID == "" || s.saga.OperationID != operationID {
		return collab.WikiSagaOperation{}, collab.ErrNotFound
	}
	return s.saga, nil
}

func (s *waveBCollabStore) CommitProposalApproval(ctx context.Context, lease collab.ProposalApprovalLease, doc collab.WikiDocument, reviewer protocol.CallerPrincipal, comment string) (collab.WikiDocument, collab.WikiProposal, error) {
	if s.lease != lease || s.proposal.Status != collab.ProposalApproving {
		return collab.WikiDocument{}, collab.WikiProposal{}, collab.ErrProposalNotPending
	}
	committed, err := s.PutWikiDocument(ctx, s.proposal.BaseVersion, doc)
	if err != nil {
		return collab.WikiDocument{}, collab.WikiProposal{}, err
	}
	s.proposal.Status = collab.ProposalApproved
	s.proposal.ReviewedBy, s.proposal.ReviewComment = &reviewer, comment
	return committed, s.proposal, nil
}

func (s *waveBCollabStore) RejectWikiProposal(_ context.Context, id string, reviewer protocol.CallerPrincipal, comment string) (collab.WikiProposal, error) {
	if id != s.proposal.ProposalID || s.proposal.Status != collab.ProposalPending {
		return collab.WikiProposal{}, collab.ErrProposalNotPending
	}
	s.proposal.Status = collab.ProposalRejected
	s.proposal.ReviewedBy, s.proposal.ReviewComment = &reviewer, comment
	return s.proposal, nil
}

func (s *waveBCollabStore) GetUserDraft(_ context.Context, ownerUserID, entityID string) (collab.UserDraft, error) {
	if s.draft.OwnerUserID != ownerUserID || s.draft.EntityID != entityID {
		return collab.UserDraft{}, collab.ErrNotFound
	}
	return s.draft, nil
}

func (s *waveBCollabStore) ListUserDrafts(_ context.Context, ownerUserID string) ([]collab.UserDraft, error) {
	if s.draft.OwnerUserID != ownerUserID {
		return nil, nil
	}
	return []collab.UserDraft{s.draft}, nil
}

func (s *waveBCollabStore) PutUserDraft(_ context.Context, draft collab.UserDraft) (collab.UserDraft, error) {
	s.draft = draft
	return draft, nil
}

func (s *waveBCollabStore) DeleteUserDraft(ctx context.Context, ownerUserID, entityID string) error {
	if _, err := s.GetUserDraft(ctx, ownerUserID, entityID); err != nil {
		return err
	}
	s.draft = collab.UserDraft{}
	return nil
}

func (s *waveBCollabStore) CreateReviewComment(_ context.Context, comment collab.ReviewComment) (collab.ReviewComment, error) {
	s.comment = comment
	return comment, nil
}

func (s *waveBCollabStore) ListReviewComments(_ context.Context, target collab.CommentTarget) ([]collab.ReviewComment, error) {
	if s.comment.TargetID != target.ID || s.comment.TargetKind != target.Kind || s.comment.SpacePath != target.SpacePath {
		return nil, nil
	}
	return []collab.ReviewComment{s.comment}, nil
}

func (s *waveBCollabStore) SetReviewCommentResolved(ctx context.Context, target collab.CommentTarget, id string, resolved bool, by protocol.CallerPrincipal) (collab.ReviewComment, error) {
	comments, err := s.ListReviewComments(ctx, target)
	if err != nil {
		return collab.ReviewComment{}, err
	}
	if len(comments) != 1 || comments[0].CommentID != id {
		return collab.ReviewComment{}, collab.ErrNotFound
	}
	s.comment.Resolved, s.comment.ResolvedBy = resolved, nil
	if resolved {
		s.comment.ResolvedBy = &by
	}
	return s.comment, nil
}

func (s *waveBCollabStore) CountUnresolvedReviewComments(ctx context.Context, target collab.CommentTarget) (int, error) {
	comments, err := s.ListReviewComments(ctx, target)
	if len(comments) == 1 && !comments[0].Resolved {
		return 1, err
	}
	return 0, err
}

func (*waveBCollabStore) Close() error { return nil }

type waveBBlobStore struct {
	meta blob.BlobMeta
	data []byte
}

func (s *waveBBlobStore) Put(_ context.Context, src io.Reader, opts blob.UploadOptions) (blob.BlobMeta, error) {
	data, err := io.ReadAll(io.LimitReader(src, opts.MaxBytes+1))
	if err != nil {
		return blob.BlobMeta{}, err
	}
	if int64(len(data)) > opts.MaxBytes {
		return blob.BlobMeta{}, blob.ErrBlobTooLarge
	}
	s.data = data
	s.meta = blob.BlobMeta{
		BlobID: "recording1", SpacePath: opts.SpacePath, Visibility: opts.Visibility, Filename: opts.Filename,
		Title: opts.Title, SizeBytes: int64(len(data)), ContentType: "audio/mpeg", MediaCategory: domain.MediaAudio,
	}
	return s.meta, nil
}

func (s *waveBBlobStore) Stat(_ context.Context, id string) (blob.BlobMeta, error) {
	if id != s.meta.BlobID {
		return blob.BlobMeta{}, blob.ErrBlobNotFound
	}
	return s.meta, nil
}

func (s *waveBBlobStore) Open(ctx context.Context, id string) (io.ReadSeekCloser, error) {
	if _, err := s.Stat(ctx, id); err != nil {
		return nil, err
	}
	return waveBReadSeekCloser{Reader: bytes.NewReader(s.data)}, nil
}

func (*waveBBlobStore) Close() error { return nil }

type waveBReadSeekCloser struct{ *bytes.Reader }

func (waveBReadSeekCloser) Close() error { return nil }
