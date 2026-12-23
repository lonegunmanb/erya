package domain_test

import (
	"testing"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/domain"
)

func TestSlice044QC008_RestoreEventUsesAuthoritativeOwnerSpace(t *testing.T) {
	t.Parallel()
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	rootReader := catalogUser("user:rootreader")
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: "/vault", VaultFence: true,
	})
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind: catalog.CmdGrantPermission, Actor: admin, SpacePath: "/vault",
		SubjectID: admin.IdentityID, PermMask: domain.PermAll,
	})
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind: catalog.CmdGrantPermission, Actor: admin, SpacePath: "/",
		SubjectID: rootReader.IdentityID, PermMask: domain.PermRead,
	})
	seedArchiveActorSource(t, fix, "/vault", "entity:vault")
	commitArchiveActorCommand(t, fix, archiveActorReq(
		t, admin, archiveEntitiesCommand, "/vault", "archive_entities_req",
		domain.ArchiveEntitiesReq{SpacePath: "/vault", EntityIDs: []string{"entity:vault"}, Reason: "retired"},
	))

	resp := v2RequireAccepted(t, fix, restoreActorReq(t, admin, "", domain.RestoreArchivedReq{
		Kind: domain.ArchiveKindEntity, ID: "entity:vault",
	}))
	if resp.Event == nil || resp.Event.SpacePath != "/vault" || resp.Event.TargetID != "entity:vault" {
		t.Fatalf("restore event = %+v, want space_path=/vault target=entity:vault", resp.Event)
	}
	jenv := fix.journalEnvelope(t)
	if len(jenv.Domain.Records) == 0 {
		t.Fatal("journal recorded no events")
	}
	last := jenv.Domain.Records[len(jenv.Domain.Records)-1]
	if last.Event.SpacePath != "/vault" || last.Event.TargetID != "entity:vault" {
		t.Fatalf("journal restore event = %+v, want space_path=/vault target=entity:vault", last.Event)
	}

	snapshot := v2Snapshot(t, fix)
	adminPoll, err := domain.PollJournal(snapshot, jenv.Domain, admin, domain.JournalPollReq{
		AfterCursor: 0, SpacePrefix: "/vault", Limit: 100,
	})
	if err != nil {
		t.Fatalf("PollJournal admin: %v", err)
	}
	foundRestore := false
	for _, rec := range adminPoll.Records {
		if rec.Event.TargetID == "entity:vault" && rec.Event.SpacePath == "/vault" {
			foundRestore = true
		}
	}
	if !foundRestore {
		t.Fatalf("admin poll missed /vault restore event: %+v", adminPoll.Records)
	}
	rootPoll, err := domain.PollJournal(snapshot, jenv.Domain, rootReader, domain.JournalPollReq{
		AfterCursor: 0, SpacePrefix: "/vault", Limit: 100,
	})
	if err != nil {
		t.Fatalf("PollJournal root reader: %v", err)
	}
	for _, rec := range rootPoll.Records {
		if rec.Event.SpacePath == "/vault" {
			t.Fatalf("fenced /vault event leaked to root reader: %+v", rec)
		}
	}
}
