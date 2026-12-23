package domain

const (
	MediaDocument = "DOCUMENT"
	MediaAudio    = "AUDIO"
	MediaVideo    = "VIDEO"
	MediaImage    = "IMAGE"
	MediaLink     = "LINK"
)

// MediaTimestamp is a labeled playback offset in seconds.
type MediaTimestamp struct {
	Label     string `json:"label"`
	OffsetSec int    `json:"offset_sec"`
}

const (
	ArchiveModeDirect  = "DIRECT"
	ArchiveModeCascade = "CASCADE"
)

type ArchiveKind string

const (
	ArchiveKindAll    ArchiveKind = "ALL"
	ArchiveKindSpace  ArchiveKind = "SPACE"
	ArchiveKindEntity ArchiveKind = "ENTITY"
	ArchiveKindClaim  ArchiveKind = "CLAIM"
)

type ArchiveSpaceReq struct {
	SpacePath   string `json:"space_path"`
	ConfirmPath string `json:"confirm_path"`
	Reason      string `json:"reason"`
}

type ArchiveEntitiesReq struct {
	SpacePath string   `json:"space_path"`
	EntityIDs []string `json:"entity_ids"`
	Reason    string   `json:"reason"`
}

// RestoreArchivedReq identifies a SPACE by archived path or an ENTITY by stable
// ID. Claim restoration is a separate ledger operation coordinated by the server.
type RestoreArchivedReq struct {
	Kind        ArchiveKind `json:"kind"`
	ID          string      `json:"id"`
	ToSpacePath string      `json:"to_space_path,omitempty"`
	WithParents bool        `json:"with_parents,omitempty"`
}

// ArchiveClaimScope pairs affected entities with their original ledger and batch
// so restoring ancestors or redirecting an entity can still find the tombstones.
type ArchiveClaimScope struct {
	ArchiveBatchID string   `json:"archive_batch_id"`
	SpacePath      string   `json:"space_path"`
	EntityIDs      []string `json:"entity_ids"`
}

type ArchiveMutationResult struct {
	ArchiveBatchID     string              `json:"archive_batch_id"`
	AffectedSpacePaths []string            `json:"affected_space_paths"`
	AffectedEntityIDs  []string            `json:"affected_entity_ids"`
	RevokedLinkIDs     []string            `json:"revoked_link_ids"`
	ClaimScopes        []ArchiveClaimScope `json:"claim_scopes,omitempty"`
}

// ArchivedCatalogItem describes a row in the archive bin. ID means a path for
// SPACE, an entity ID for ENTITY, and a space-local claim ID for CLAIM.
type ArchivedCatalogItem struct {
	Kind           ArchiveKind `json:"kind"`
	ID             string      `json:"id"`
	SpacePath      string      `json:"space_path"`
	Label          string      `json:"label,omitempty"`
	ArchivedAtSeq  uint64      `json:"archived_at_seq,omitempty"`
	ArchivedBy     string      `json:"archived_by,omitempty"`
	ArchiveBatchID string      `json:"archive_batch_id,omitempty"`
	ArchiveMode    string      `json:"archive_mode,omitempty"`
}

// ArchiveTombstoneID returns the deterministic ID for a claim archived in a
// batch. Batch IDs must be distinct and must not extend another ID followed by a
// hyphen, so each batch has an unambiguous tombstone prefix.
const ArchiveTombstonePrefix = "tb-archive-"

func ArchiveTombstoneID(batchID, claimID string) string {
	return ArchiveTombstonePrefix + batchID + "-" + claimID
}

// IsArchiveTombstone reports whether a tombstone carries valid archive
// provenance. Legacy or manual records that merely reuse the prefix return
// false and remain ordinary withdrawals.
func IsArchiveTombstone(tombstone Tombstone) bool {
	if evidenceIsBlank(tombstone.ArchiveBatchID) || evidenceIsBlank(tombstone.TargetID) {
		return false
	}
	if tombstone.TargetKind != TargetClaim {
		return false
	}
	return tombstone.ID == ArchiveTombstoneID(tombstone.ArchiveBatchID, tombstone.TargetID)
}
