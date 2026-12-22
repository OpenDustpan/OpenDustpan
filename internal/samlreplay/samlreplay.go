// Package samlreplay records the SAML assertions that the servers of an
// installation used, so that one signed assertion gives one sign-in only. The
// package holds the port Store and the check of the time of a record. The
// conformance suite is in package samlreplaytest.
package samlreplay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/session"
)

// The limits of the time of an assertion.
const (
	// MaxLife is how far after now the NotOnOrAfter of an assertion may be.
	MaxLife = time.Hour
	// ClockSkew is how long after its NotOnOrAfter the server still accepts an
	// assertion, because the clock of the identity provider can differ. A
	// record lives until the end of that time, or a replay in it would pass.
	ClockSkew = 2 * time.Minute
	// PruneDelay is how long an ended record stays before a prune deletes it. The
	// clocks of two servers can differ, and a clock can go back. Without the
	// delay, a prune by a server whose clock is ahead lets a replay pass at a
	// server that still accepts the assertion.
	PruneDelay = MaxLife
	// recordPrecision is the precision of a time in the store.
	recordPrecision = time.Millisecond
	// maxUntilAhead is how far after now the until time of a record may be.
	maxUntilAhead = MaxLife + ClockSkew + recordPrecision
)

// The limits of the text of a record, in bytes.
const (
	// MaxAssertionIDLength is the largest length of the ID of an assertion.
	MaxAssertionIDLength = 1024
	// MaxProviderIDLength is the largest length of the ID of a provider.
	MaxProviderIDLength = 256
)

// Digest is what a Store keeps in place of the ID of an assertion: its SHA-256.
// The ID is text from outside, so the store never holds it.
type Digest [sha256.Size]byte

// DigestOf returns the digest of the assertion ID id.
func DigestOf(id string) Digest {
	return sha256.Sum256([]byte(id))
}

// String returns the digest in lower-case hex, the form a store keeps.
func (d Digest) String() string {
	return hex.EncodeToString(d[:])
}

// Store is the persistence port for the records of used assertions. All servers
// of an installation share it, so an assertion that one server used is refused
// at every other server, and after a restart. A record belongs to the
// installation, so a write carries no namespace fence.
type Store interface {
	// UseAssertion records the assertion with the digest d of the provider
	// providerID until the time until, in one atomic step. It returns
	// session.ErrReplay, and changes nothing, when a record of the same
	// provider and digest exists and its until is after at. A record whose
	// until is at or before at is replaced. It returns session.ErrMethodInput,
	// and writes nothing, for a value that Validate refuses. Of any number of
	// concurrent calls for one provider and digest, one returns nil.
	UseAssertion(ctx context.Context, providerID string, d Digest, at, until time.Time) error
	// PruneAssertions deletes the records whose until is PruneDelay or more before
	// at, and returns how many it deleted. The delay is part of the port, so a
	// caller cannot leave it out. A prune changes no answer of UseAssertion while
	// the clocks of the servers differ by less than PruneDelay.
	PruneAssertions(ctx context.Context, at time.Time) (int64, error)
}

// Validate applies the input rules of Store.UseAssertion and returns
// session.ErrMethodInput for a value that fails them. Each store calls it at its
// own boundary, before it writes.
func Validate(providerID string, d Digest, at, until time.Time) error {
	switch {
	case providerID == "" || len(providerID) > MaxProviderIDLength || ident.HasHidden(providerID):
		return fmt.Errorf("%w: the provider ID is empty, holds a hidden character or is longer than %d bytes",
			session.ErrMethodInput, MaxProviderIDLength)
	case d == Digest{}:
		return fmt.Errorf("%w: the assertion digest is zero", session.ErrMethodInput)
	case until.IsZero() || until.UnixMilli() <= at.UnixMilli():
		// A store keeps whole milliseconds. A record that ends in the millisecond
		// of its use refuses nothing, so such a use is not recorded.
		return fmt.Errorf("%w: the until time is not after now", session.ErrMethodInput)
	case until.After(at.Add(maxUntilAhead)):
		return fmt.Errorf("%w: the until time is more than %s after now", session.ErrMethodInput, maxUntilAhead)
	}

	return nil
}

// Assertions records used assertions in a Store.
type Assertions struct {
	store Store
	now   func() time.Time
}

// New returns the Assertions that records in store. The clock now gives the time
// at which a record starts. A nil store or a nil clock returns
// session.ErrMethodInput.
func New(store Store, now func() time.Time) (*Assertions, error) {
	if store == nil || now == nil {
		return nil, fmt.Errorf("%w: the store and the clock of used assertions are required", session.ErrMethodInput)
	}

	return &Assertions{store: store, now: now}, nil
}

// Use records the assertion id of the provider providerID. A SAML method calls it,
// and not the Store, because it adds the clock skew and rounds the end up.
//
// id is the ID of the Assertion element, read from the signed bytes. The ID of the
// Response can be unsigned, so an attacker can change it. notOnOrAfter is the last
// time at which the method accepts the assertion, before the skew. When the
// Conditions and the SubjectConfirmationData have different ends, that is the later
// one, or the record ends too early. The record lives for ClockSkew longer.
//
// It returns session.ErrReplay for an assertion that a server used before. It
// returns session.ErrMethodInput for an empty or too long ID, for an assertion
// with no end, for one that ended, and for one that ends more than MaxLife after
// now. It returns another error when the record cannot be written. The caller
// then refuses the sign-in.
func (a *Assertions) Use(ctx context.Context, providerID, id string, notOnOrAfter time.Time) error {
	// Defense in depth: the store checks the provider ID and the time again, and
	// the SAML method checks the time of the assertion. This check stays so that
	// neither can let a hostile value in alone.
	if providerID == "" || len(providerID) > MaxProviderIDLength || id == "" || len(id) > MaxAssertionIDLength {
		return fmt.Errorf("%w: the provider ID and the assertion ID are required and limited", session.ErrMethodInput)
	}

	now := a.now()
	if notOnOrAfter.IsZero() || notOnOrAfter.After(now.Add(MaxLife)) {
		return fmt.Errorf(
			"%w: the assertion has no end, or ends more than %s after now",
			session.ErrMethodInput,
			MaxLife,
		)
	}

	// The store cuts a time to whole milliseconds. Round up, or a replay in the
	// last part of a millisecond passes.
	until := notOnOrAfter.Add(ClockSkew + recordPrecision - 1).Truncate(recordPrecision)

	if err := a.store.UseAssertion(ctx, providerID, DigestOf(id), now, until); err != nil {
		return fmt.Errorf("use assertion: %w", err)
	}

	return nil
}
