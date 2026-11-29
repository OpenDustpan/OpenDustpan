package mfa

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// Completion is what PendingStore.CompletePending turns a pending sign-in
// into: the session, the digest of the secret of the session, and the audit
// entry of the sign-in. Its fields are unexported, so that only NewCompletion
// makes a value, and a store never sees a session with no ID, a digest of no
// secret or an entry with no action. The zero value is not a completion: its
// accessors return zero values, and a store refuses it with ErrInvalid.
type Completion struct {
	session *session.Session
	entry   *audit.Entry
	digest  session.Digest
}

// NewCompletion returns the completion of s with the digest d of its secret
// and the entry e. It returns ErrInvalid for a session with no ID, a zero
// digest, or an entry with no action. It checks no more: the store checks the
// session as session.Store.CreateSession does, and the audit log checks the
// entry.
func NewCompletion(s session.Session, d session.Digest, e audit.Entry) (Completion, error) {
	c := Completion{session: &s, entry: &e, digest: d}

	if err := c.Validate(); err != nil {
		return Completion{}, err
	}

	return c, nil
}

// Validate returns ErrInvalid for a completion with no session ID, a zero
// digest, or an entry with no action. NewCompletion and each store call it,
// so that a store refuses the zero Completion.
//
// Defense in depth: NewCompletion already refuses these values, and the
// unexported fields keep a caller from changing them. The call in each store
// stays so that the zero Completion, which no constructor makes, is refused
// before any write, and it does not rely on NewCompletion.
func (c Completion) Validate() error {
	switch {
	case c.Session().ID == "":
		return fmt.Errorf("%w: completion has no session ID", ErrInvalid)
	case c.digest == (session.Digest{}):
		return fmt.Errorf("%w: completion has no session secret digest", ErrInvalid)
	case c.Entry().Action == "":
		return fmt.Errorf("%w: completion entry has no action", ErrInvalid)
	default:
		return nil
	}
}

// Session returns the session that the sign-in makes. It returns the zero
// session for the zero Completion.
func (c Completion) Session() session.Session {
	var zero session.Session

	if c.session == nil {
		return zero
	}

	return *c.session
}

// Digest returns the digest of the secret of the session.
func (c Completion) Digest() session.Digest {
	return c.digest
}

// Entry returns the audit entry of the sign-in. It returns the zero entry for
// the zero Completion.
func (c Completion) Entry() audit.Entry {
	var zero audit.Entry

	if c.entry == nil {
		return zero
	}

	return *c.entry
}
