// Package handoffaudit identifies audit errors in a handoff transaction.
package handoffaudit

import "errors"

// ErrReplacement marks a failure to validate or append the replacement entry.
// A failure to save the token, update the claim or commit does not carry it.
var ErrReplacement = errors.New("record handoff replacement")
