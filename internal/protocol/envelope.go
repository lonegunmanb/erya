package protocol

import (
	"context"
	"encoding/json"
	"time"
)

const (
	DefaultStepRPCTimeout      = 30 * time.Second
	DefaultFastActorRPCTimeout = 5 * time.Second
	DefaultRelayPublishTimeout = 2 * time.Second
	DefaultOutboxRetryPeriod   = 5 * time.Second
	DefaultRelayWakeDelay      = 10 * time.Millisecond

	TopicActorBus  = "erya.actor.bus"
	TopicActorWake = "erya.actor.wake"
)

type HandoffBoundary string

const (
	BoundarySpaceToJournal    HandoffBoundary = "SPACE_TO_JOURNAL"
	BoundaryCatalogToSpace    HandoffBoundary = "CATALOG_TO_SPACE"
	BoundarySpaceToCatalog    HandoffBoundary = "SPACE_TO_CATALOG"
	BoundarySymlinkProjection HandoffBoundary = "SYMLINK_PROJECTION"
)

type AckVerdict string

const (
	AckAccepted       AckVerdict = "ACK_ACCEPTED"
	AckDuplicateNoOp  AckVerdict = "ACK_DUPLICATE_NO_OP"
	AckStaleOrDeleted AckVerdict = "ACK_STALE_OR_DELETED"
	AckRetryableError AckVerdict = "ACK_RETRYABLE_ERROR"
)

type OutboxEnvelope struct {
	MessageID       string           `json:"message_id"`
	Boundary        HandoffBoundary  `json:"boundary"`
	SenderActorType string           `json:"sender_actor_type"`
	SenderActorID   string           `json:"sender_actor_id"`
	TargetActorType string           `json:"target_actor_type"`
	TargetActorID   string           `json:"target_actor_id"`
	TargetMethod    string           `json:"target_method"`
	Principal       *CallerPrincipal `json:"principal,omitempty"`
	Payload         json.RawMessage  `json:"payload"`
	CreatedAt       time.Time        `json:"created_at"`
}

type AckOutboxReq struct {
	MessageID string     `json:"message_id"`
	Verdict   AckVerdict `json:"verdict"`
}

type AckOutboxResp struct {
	Cleared bool `json:"cleared"`
	Empty   bool `json:"empty"`
}

type WakeEnvelope struct {
	TargetActorType string `json:"target_actor_type"`
	TargetActorID   string `json:"target_actor_id"`
	TargetMethod    string `json:"target_method"`
	Reason          string `json:"reason,omitempty"`
}

// Publisher decouples actorrt (002) from relay (003) with zero circular imports.
type Publisher interface {
	PublishOutbox(ctx context.Context, env OutboxEnvelope) error
	PublishWake(ctx context.Context, wake WakeEnvelope) error
}
