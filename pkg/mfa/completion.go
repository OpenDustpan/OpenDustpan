package mfa

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// Completion is the value that completes a pending sign-in: the session, the
// digest of its secret and the audit entry of the completion. Build it only
// with NewCompletion. Its fields are unexported so that a zero session ID, a
// zero digest or an entry with no action never reaches an adapter.
type Completion struct {
	session session.Session
	digest  session.Digest
	entry   audit.Entry
}

// NewCompletion builds c from s, sd and e. It returns ErrInvalid for a zero
// session ID, a zero digest or an entry with no action.
func NewCompletion(s session.Session, sd session.Digest, e audit.Entry) (Completion, error) {
	if s.ID == "" {
		return Completion{}, fmt.Errorf("%w: the session has no ID", ErrInvalid)
	}

	if sd == (session.Digest{}) {
		return Completion{}, fmt.Errorf("%w: the digest of the session secret is zero", ErrInvalid)
	}

	if e.Action == "" {
		return Completion{}, fmt.Errorf("%w: the entry has no action", ErrInvalid)
	}

	return Completion{session: s, digest: sd, entry: e}, nil
}

// Session returns the session of c.
func (c *Completion) Session() session.Session { return c.session }

// Digest returns the digest of the session secret of c.
func (c *Completion) Digest() session.Digest { return c.digest }

// Entry returns the audit entry of c.
func (c *Completion) Entry() audit.Entry { return c.entry }
