package profile

import (
	"context"
	"errors"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// keyGivenReason is the key of the change that keeps the reason that a person gave
// for a refused request.
const keyGivenReason = "given reason"

// givenReasonLeftOut replaces a given reason that an audit entry cannot hold.
const givenReasonLeftOut = "left out: the text is not a valid reason"

const (
	reasonSource = "refused: a source of a login block needs unit:read-outputs"
	reasonFault  = "refused: a check of the server did not answer"
)

// refusalClass is a class of refusal with the reason of its audit entry.
type refusalClass struct {
	err    error
	reason string
}

// refusalReasons returns the reason of each class. The first class that an error has
// counts.
func refusalReasons() []refusalClass {
	return []refusalClass{
		{ErrFlagChange, "refused: a change of a flag needs profile:manage"},
		{ErrUnknownObject, "refused: a source of a login block does not exist, or the caller cannot see it"},
		{ErrDeletionProtected, "refused: the deletion protection of the profile is on"},
		{ErrInUse, "refused: another profile reads the profile"},
		{ErrImportCycle, "refused: the imports make a cycle"},
		{ErrProvider, "refused: the server cannot use a login block of the document"},
		{ErrNeverStore, "refused: the document breaks a rule of $neverStore"},
		{ErrFinal, "refused: the document changes a final value"},
		{ErrReference, "refused: the document has a reference that is not valid"},
		{ErrSchemaVersion, "refused: the document has a schema version that the server does not read"},
		{ErrLimit, "refused: the profile passes a limit"},
		{ErrNotFound, "refused: no deleted profile has the ID"},
		{ErrConflict, "refused: the profile does not agree with the live profiles"},
		{ErrInvalid, "refused: the document or one of its reads is not valid"},
		// Last, because a change of a flag wraps a denial too.
		{identity.ErrDenied, "refused: a change of the routing or a new read needs profile:open"},
	}
}

// refusalReason returns the reason of the audit entry of a write that err refused. It
// is a fixed text for each class, with no name and no value: a reader of the audit
// log can lack profile:read. The entry names the profile by its stable ID, and the
// revision, and a person with profile:read finds the cause there. The guide of the
// audit log lists each text.
func refusalReason(err error) string {
	if _, ok := errors.AsType[*SourceError](err); ok {
		return reasonSource
	}

	for _, class := range refusalReasons() {
		if errors.Is(err, class.err) {
			return class.reason
		}
	}

	return reasonFault
}

// recordStored writes the audit entry of a write of p that the text of its stored
// revision number refused with err. The caller sent no such text, so the entry is the
// only record of the cause.
func (s *Service) recordStored(ctx context.Context, a *Actor, p Profile, number int, err error) {
	e := s.entry(a, record{
		ns: p.Namespace, action: identity.ActionProfileWrite, id: p.ID, name: p.Name, rev: number,
		kind: audit.KindChange, reason: refusalReason(err),
	})
	e.Outcome = audit.OutcomeFailure

	s.recordRefusal(ctx, e)
}

// refuseStored writes the entry of recordStored and returns err with no name for a
// caller with no profile:read. A fault, which is no refusal, stays as it is and
// writes no entry.
func (s *Service) refuseStored(ctx context.Context, a *Actor, p Profile, number int, err error) error {
	if withoutNames(err) == nil {
		return err
	}

	s.recordStored(ctx, a, p, number, err)

	return s.hideNames(ctx, a, p.Namespace, p.ID, err)
}
