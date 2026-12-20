// Package rulestore holds the RuleStore port of the job proxy: the store of
// the proxy rule set of each namespace and each unit. It is a package of its
// own, so the launcher, which links package jobproxy, links no store, no
// namespace and no audit code.
package rulestore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Errors of the port. A document that Parse refuses gives jobproxy.ErrInvalid.
var (
	// ErrNotFound is the error for a scope that has no stored proxy rule set.
	ErrNotFound = errors.New("the scope has no proxy rule set")
	// ErrConflict is the error for a write that names a version that is not
	// the stored version.
	ErrConflict = errors.New("the proxy rule set changed since it was read")
	// ErrScopeConflict is the error for a proxy rule set that cannot be
	// joined with the stored set of another scope of a unit: the two sets use
	// one ID, or give one host and port two modes. The error that wraps it
	// wraps jobproxy.ErrInvalid too, and its text names the proxy rule and the
	// other scope.
	ErrScopeConflict = errors.New("the proxy rule set conflicts with the proxy rule set of another scope")
)

// unitIDPattern is the shape of a stable unit ID in a scope.
var unitIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Scope names the owner of a stored proxy rule set: a namespace, or one unit
// of the namespace by its stable unit ID. A blueprint version holds its
// proxy rule set in the blueprint version, not in this store.
type Scope struct {
	Namespace namespace.Name
	// UnitID is the stable ID of the unit, or empty for the proxy rule set
	// of the namespace.
	UnitID string
}

// Stored is a proxy rule set as the store keeps it. Document holds the bytes
// that the caller saved, so a person reads the document as they wrote it.
type Stored struct {
	Scope    Scope
	Document []byte
	// Digest is the lowercase hex SHA-256 of Document.
	Digest string
	// Version is a count of writes. The first write gives 1.
	Version int64
	// UpdatedAt is the time of the last write, in Unix milliseconds.
	UpdatedAt int64
}

// Change is one write of a proxy rule set: the scope, the document and the
// version that the caller read.
type Change struct {
	Scope    Scope
	Document []byte
	// Expected is the version that the caller read, or 0 for a scope that
	// has no proxy rule set.
	Expected int64
}

// DocumentDigest returns the lowercase hex SHA-256 of doc, the Digest of a
// stored proxy rule set.
func DocumentDigest(doc []byte) string {
	sum := sha256.Sum256(doc)

	return hex.EncodeToString(sum[:])
}

// ValidScope checks the shape of s: a namespace name, and a unit ID that is
// empty or from 1 to 64 letters, digits, _ or -.
func ValidScope(s Scope) error {
	if _, err := namespace.ParseName(string(s.Namespace)); err != nil {
		return fmt.Errorf("%w: the scope names no valid namespace", jobproxy.ErrInvalid)
	}

	if s.UnitID != "" && !unitIDPattern.MatchString(s.UnitID) {
		return fmt.Errorf("%w: the scope names no valid unit ID", jobproxy.ErrInvalid)
	}

	return nil
}

// Handle is a RuleStore as a value. A SQL adapter returns it from its
// ProxyRules method, so that the wiring finds the store of any adapter through
// one method set, with no interface in the result.
type Handle struct {
	RuleStore
}

// RuleStore keeps the proxy rule set of each namespace and each unit. A SQL
// adapter serves it from the database of the namespace. Every write carries
// the fence of the namespace and the audit entry of the change. The store
// checks the fence, checks the version and appends the entry in the
// transaction of the write, and it changes nothing when one of them fails
// (fail closed).
//
// The store checks no grant: the caller checks the action on the namespace
// or the unit. The store does not check that the unit exists.
//
// A version is a count of writes. A write names the version that the caller
// read, and 0 names a scope with no proxy rule set. The check runs in the
// transaction of the write, so two writers with one version cannot both win.
type RuleStore interface {
	// Get returns the proxy rule set of scope. It returns ErrNotFound when
	// the scope has none, and jobproxy.ErrInvalid for a scope that fails ValidScope.
	// A unit scope never returns the set of its namespace, and a scope of one
	// namespace never returns a set of another namespace.
	Get(ctx context.Context, scope Scope) (Stored, error)
	// Put stores c.Document as the proxy rule set of c.Scope and returns the
	// stored set, with Version one above the stored one, Digest of the
	// document and UpdatedAt set to e.At. It returns:
	//   - jobproxy.ErrInvalid when the scope fails ValidScope, when the
	//     document fails jobproxy.Parse with no allowed range, or when e names another namespace than
	//     the scope.
	//   - ErrConflict when c.Expected is not the stored version (0 when the
	//     scope has a set already).
	//   - ErrScopeConflict (and jobproxy.ErrInvalid) when the document cannot
	//     be joined with the stored set of another scope of a unit (see
	//     CheckJoin): for a unit scope the set of its namespace, for a
	//     namespace scope the set of each of its units. The check reads those
	//     sets in the transaction of the write.
	//   - namespace.ErrFenced when the fence is stale or belongs to another
	//     namespace than the scope.
	Put(ctx context.Context, c Change, fence namespace.Fence, e audit.Entry) (Stored, error)
	// Delete removes the proxy rule set of scope. It returns ErrNotFound
	// when the scope has none, and jobproxy.ErrInvalid, ErrConflict and
	// namespace.ErrFenced as Put does. On an error it changes nothing.
	Delete(ctx context.Context, scope Scope, expected int64, fence namespace.Fence, e audit.Entry) error
	// ListUnits returns the stored proxy rule set of each unit of the
	// namespace ns, in the order of the unit ID. It returns no set of the
	// namespace itself and no set of another namespace, and an empty list for
	// a namespace with no unit set. It returns jobproxy.ErrInvalid for a name
	// that is not a valid namespace name.
	ListUnits(ctx context.Context, ns namespace.Name) ([]Stored, error)
}

// CheckJoin returns an error that wraps ErrScopeConflict and
// jobproxy.ErrInvalid when doc, the proxy rule set of scope, cannot be joined
// by jobproxy.Join with others, the stored sets of the other scopes:
//   - for a unit scope, others holds the set of its namespace, or nothing;
//   - for a namespace scope, others holds the set of each unit of it.
//
// The join puts the namespace set first, as the proxy session does, so the
// proxy rule that the error names is the one of the unit set. It returns the
// error of jobproxy.Parse for a document that does not parse, doc and a stored
// set both, so a stored set that is not valid fails closed.
func CheckJoin(scope Scope, doc []byte, others []Stored) error {
	set, err := jobproxy.Parse(doc)
	if err != nil {
		return fmt.Errorf("proxy rule set: %w", err)
	}

	for i := range others {
		other := &others[i]

		stored, parseErr := jobproxy.Parse(other.Document)
		if parseErr != nil {
			return fmt.Errorf("stored proxy rule set of %s: %w", scopeLabel(other.Scope), parseErr)
		}

		// The order of the proxy session: the namespace set first.
		var joinErr error
		if scope.UnitID == "" {
			_, joinErr = jobproxy.Join(set, stored)
		} else {
			_, joinErr = jobproxy.Join(stored, set)
		}

		if joinErr != nil {
			return fmt.Errorf("%w: %s and %s: %w", ErrScopeConflict, scopeLabel(scope), scopeLabel(other.Scope),
				joinErr)
		}
	}

	return nil
}

// scopeLabel names scope in the text of an error: "the namespace set" or
// "the set of unit <ID>".
func scopeLabel(scope Scope) string {
	if scope.UnitID == "" {
		return "the namespace set"
	}

	return "the set of unit " + scope.UnitID
}
