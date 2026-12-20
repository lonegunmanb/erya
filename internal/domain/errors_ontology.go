package domain

import "errors"

var (
	ErrInvalidTermIdentifier = errors.New("domain: invalid ontology identifier")
	ErrUnknownEntityKind     = errors.New("domain: unknown entity kind in role signature")
	ErrTermArityConflict     = errors.New("domain: predicate arity or role conflict")
	ErrInvalidMangleRule     = errors.New("domain: invalid or unstratified mangle rule")
	ErrInvalidPrincipleCard  = errors.New("domain: invalid principle card")
	ErrMissingInquiryPurpose = errors.New("domain: access request must state question and purpose")
	ErrNoPermittedAccessOpt  = errors.New("domain: no permitted minimum-exposure access option")
)
