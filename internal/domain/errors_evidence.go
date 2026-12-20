package domain

import "errors"

var ErrInvalidObservation = errors.New("domain: invalid observation")
var ErrInvalidMention = errors.New("domain: invalid scoped mention")
var ErrInvalidClaim = errors.New("domain: invalid claim")
var ErrInvalidMentionLink = errors.New("domain: invalid mention link")
var ErrInvalidTombstone = errors.New("domain: invalid retraction tombstone")
var ErrConflictingID = errors.New("domain: duplicate ID with conflicting payload")
