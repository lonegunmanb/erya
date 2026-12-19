package domain

import "errors"

var (
	ErrInvalidSpacePath      = errors.New("domain: invalid space path")
	ErrSpaceAlreadyExists    = errors.New("domain: space already exists")
	ErrSpaceNotFound         = errors.New("domain: space not found")
	ErrPermissionDenied      = errors.New("domain: permission denied")
	ErrGovernanceHumanOnly   = errors.New("domain: governance operation requires human USER principal")
	ErrInvalidAgentMode      = errors.New("domain: invalid agent mode")
	ErrEvalFactLimitExceeded = errors.New("domain: mangle evaluation exceeded created fact limit")
)
