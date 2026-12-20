package domain

import "errors"

var ErrEntityNotFound = errors.New("domain: entity not found in any readable space")
