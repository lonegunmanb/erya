package domain

import "errors"

var (
	ErrInvalidSpacePath      = errors.New("domain: invalid space path")
	ErrSpaceAlreadyExists    = errors.New("domain: space already exists")
	ErrSpaceNotFound         = errors.New("domain: space not found")
	ErrPeerLinkNotFound      = errors.New("domain: peer link not found")
	ErrStaleLinkVersion      = errors.New("domain: stale peer link version")
	ErrPermissionDenied      = errors.New("domain: permission denied")
	ErrGovernanceHumanOnly   = errors.New("domain: governance operation requires human USER principal")
	ErrInvalidAgentMode      = errors.New("domain: invalid agent mode")
	ErrEvalFactLimitExceeded = errors.New("domain: mangle evaluation exceeded created fact limit")
	ErrAgentModeReadOnly     = errors.New("domain: space agent_mode is READ_ONLY for agent writes")
	ErrEmptyMutation         = errors.New("domain: write mutation contains no changes")
	ErrReviewCommentEmpty    = errors.New("domain: human review annotation comment is required")
	ErrPendingNotFound       = errors.New("domain: pending revision not found or already resolved")
	ErrRevisionNotFound      = errors.New("domain: revision ID not found")
	ErrInvalidInput          = errors.New("domain: invalid input")
	ErrPredicateConflict     = errors.New("domain: predicate signature conflict")
	ErrBudgetExceeded        = errors.New("domain: evaluation budget exceeded")
	ErrSnapshotConflict      = errors.New("domain: snapshot manifest conflict")
	ErrPathConflict          = errors.New("domain: restore path is occupied")
	ErrRootCannotArchive     = errors.New("domain: root space cannot be archived")
)
