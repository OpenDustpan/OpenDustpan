package profile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/notify"
)

// Rollback saves the document of the revision to as a new revision on top of
// the revision base that the caller read. It is a save: it needs
// profile:write, the document must pass the checks of a new text, and its reads
// must still resolve. A routing change against the newest revision also needs
// profile:open, a change of a flag also needs profile:manage, and each source of
// the revision to that still exists needs unit:read-outputs. A refusal of one of
// these three writes an audit entry with the outcome denied. The revision to
// must not be retracted and must not be the newest revision. The reason of the
// new revision and of its audit entry is a.By.Reason.
func (s *Service) Rollback(ctx context.Context, a *Actor, t Target, base, to int) (Profile, Revision, error) {
	p, prev, err := s.prepare(ctx, a, t, base, a.By.Reason)
	if err != nil {
		return Profile{}, Revision{}, err
	}

	if to < 1 || to >= p.Latest {
		return Profile{}, Revision{}, fmt.Errorf(
			"%w: roll back to a revision from 1 to %d: revision %d is the newest revision", ErrInvalid,
			p.Latest-1, p.Latest,
		)
	}

	old, err := s.openable(ctx, a, p, to)
	if err != nil {
		return Profile{}, Revision{}, err
	}

	// The stored text can be older than a rule for new texts. The caller may not have
	// profile:read, so the answer names no part of the document.
	named, textErr := old.doc.checkNewText(p.Namespace)
	if textErr != nil {
		answer := fmt.Errorf(
			"%w: the document of revision %d breaks a rule for new documents: save a corrected document",
			ErrInvalid,
			to,
		)

		return Profile{}, Revision{}, s.recordStored(ctx, a, storedRefusal{
			profile: p, number: to, err: textErr, answer: answer,
		})
	}

	reads, err := s.resolveReads(
		ctx,
		a,
		readsJob{ns: p.Namespace, id: p.ID, name: p.Name, doc: old.doc, before: prev.reads, rev: to},
	)
	if err != nil {
		return Profile{}, Revision{}, s.hideReads(ctx, a, p, to, err)
	}

	unitsErr := s.checkStoredUnits(ctx, a, unitsJob{ns: p.Namespace, id: p.ID, name: p.Name, rev: to}, named, old.units)
	if unitsErr != nil {
		return Profile{}, Revision{}, unitsErr
	}

	return s.commit(ctx, a, p, pending{
		prev: prev.doc, doc: old.doc, reason: a.By.Reason, reads: reads,
		// The stored IDs, and not the names in the text: a new stack or workspace
		// with an old name is not the source that this revision had.
		units:    old.units,
		changes:  []audit.Change{{Key: "rollback to", Old: nil, New: itoa(to), Layer: "", TakesEffect: ""}},
		rollback: true,
		rev:      to,
	})
}

// hideReads returns the error for a rollback to revision number of p that the
// checks of its reads refused with err. A caller with profile:read gets err. Any
// other caller gets one error for each refusal: it names no part of the document,
// and it does not tell a profile that is gone from one that the caller cannot
// open. The audit entry keeps the outcome of err. A fault, which is no refusal,
// stays as it is, because the API answers it with no text.
func (s *Service) hideReads(ctx context.Context, a *Actor, p Profile, number int, err error) error {
	refusals := []error{ErrInvalid, ErrImportCycle, ErrLimit, identity.ErrDenied}
	if !slices.ContainsFunc(refusals, func(refusal error) bool { return errors.Is(err, refusal) }) {
		return err
	}

	readErr := s.requireProfile(ctx, a, p.Namespace, p.ID, identity.ActionProfileRead)
	if readErr == nil {
		return err
	}

	// A denial and a check that cannot answer both hide err.
	return &HiddenReadsError{Revision: number, err: readErr}
}

// Retract marks revision number of a profile as retracted: nobody opens it,
// imports it, tags it or rolls back to it. Its tags move to replacement, or,
// with a replacement of 0, to the newest earlier revision that is not
// retracted. It needs profile:manage, and a reason in a.By.Reason. The newest
// revision is never retracted: a person rolls back first. A move of the tags
// that is a routing change also needs profile:open, and a refusal writes an
// audit entry with the outcome denied. The retract writes an audit entry with
// each moved tag, and sends the notification profile.revision-retracted.
func (s *Service) Retract(ctx context.Context, a *Actor, t Target, number, replacement int) (Profile, Revision, error) {
	p, err := s.findAuthorized(ctx, a, t, identity.ActionProfileManage)
	if err != nil {
		return Profile{}, Revision{}, err
	}

	reason := a.By.Reason
	if strings.TrimSpace(reason) == "" {
		return Profile{}, Revision{}, fmt.Errorf("%w: a retract needs a reason", ErrInvalid)
	}

	if reasonErr := audit.ValidateReason(reason); reasonErr != nil {
		return Profile{}, Revision{}, fmt.Errorf("%w: %w", ErrInvalid, reasonErr)
	}

	r, err := s.retractable(ctx, p, number)
	if err != nil {
		return Profile{}, Revision{}, err
	}

	if replacement == 0 {
		if replacement, err = s.earlierReplacement(ctx, p, number); err != nil {
			return Profile{}, Revision{}, err
		}
	}

	tags, err := s.store.Tags(ctx, p.Namespace, p.ID)
	if err != nil {
		return Profile{}, Revision{}, fmt.Errorf("read tags of %s: %w", p.Name, err)
	}

	moving := tagNames(tags, number)

	// Each tag of the revision moves to the replacement: a tag move that is
	// a routing change needs profile:open. The replacement must not be
	// retracted, also when no tag moves.
	var flags []flagChange

	if len(moving) > 0 {
		flags, err = s.checkMove(ctx, a, p, number, replacement)
	} else {
		_, err = s.openable(ctx, a, p, replacement)
	}

	if err != nil {
		return Profile{}, Revision{}, err
	}

	return s.writeRetract(ctx, a, p, flaggedRetract{r: r, flags: flags, rt: Retract{
		Namespace: p.Namespace, Profile: p.ID, Number: number, Latest: p.Latest, Tags: moving,
		Record: Retraction{Replacement: replacement, Reason: reason, By: a.Principal.Subject, At: s.now().UTC()},
	}})
}

// retractable reads revision number of p and refuses the newest revision with
// ErrInvalid and a retracted revision with ErrConflict.
func (s *Service) retractable(ctx context.Context, p Profile, number int) (Revision, error) {
	if number < 1 || number >= p.Latest {
		return Revision{}, fmt.Errorf("%w: revision %d is the newest revision of %s or does not exist: latest is "+
			"never retracted, so roll back first", ErrInvalid, number, p.Name)
	}

	r, err := s.store.Revision(ctx, p.Namespace, p.ID, At{Number: number, Tag: ""})
	if err != nil {
		return Revision{}, fmt.Errorf("read revision %d of %s: %w", number, p.Name, err)
	}

	if r.Retracted != nil {
		return Revision{}, fmt.Errorf("%w: revision %d of %s is retracted already", ErrConflict, number, p.Name)
	}

	return r, nil
}

// earlierReplacement answers the newest revision of p before number that is
// not retracted. With none, it answers ErrInvalid: the caller names a
// replacement.
func (s *Service) earlierReplacement(ctx context.Context, p Profile, number int) (int, error) {
	revs, err := s.store.Revisions(ctx, p.Namespace, p.ID, number, number)
	if err != nil {
		return 0, fmt.Errorf("list revisions of %s: %w", p.Name, err)
	}

	for i := range revs {
		if revs[i].Retracted == nil {
			return revs[i].Number, nil
		}
	}

	return 0, fmt.Errorf("%w: revision %d of %s has no earlier revision that is not retracted: name a replacement",
		ErrInvalid, number, p.Name)
}

// flaggedRetract is a retract rt of the revision r, with the flags that the move of
// its tags sets or clears.
type flaggedRetract struct {
	r     Revision
	flags []flagChange
	rt    Retract
}

// writeRetract stores the retract in.rt of revision in.r of p with its audit entry,
// and sends the notification.
func (s *Service) writeRetract(
	ctx context.Context,
	a *Actor,
	p Profile,
	in flaggedRetract,
) (Profile, Revision, error) {
	r, rt := in.r, in.rt

	fence, err := s.fence(ctx, p.Namespace)
	if err != nil {
		return Profile{}, Revision{}, err
	}

	e := s.entry(a, record{
		ns: p.Namespace, action: identity.ActionProfileManage, id: p.ID, name: p.Name, rev: rt.Number,
		kind: audit.KindChange, reason: rt.Record.Reason,
	})
	e.Changes = append(e.Changes,
		audit.Change{Key: "retracted", Old: nil, New: itoa(rt.Number), Layer: "", TakesEffect: ""},
		audit.Change{Key: "replacement", Old: nil, New: itoa(rt.Record.Replacement), Layer: "", TakesEffect: ""})

	for _, name := range rt.Tags {
		e.Changes = append(e.Changes, tagAuditChange(name, rt.Number, rt.Record.Replacement))
	}

	if err = s.store.Retract(ctx, rt, fence, append([]audit.Entry{e}, flagEntries(&e, in.flags)...)); err != nil {
		return Profile{}, Revision{}, fmt.Errorf("retract revision %d of %s: %w", rt.Number, p.Name, err)
	}

	record := rt.Record
	r.Retracted = &record

	s.notify(ctx, &notice{
		typ: notify.ProfileRevisionRetracted, p: p, subject: a.Principal.Subject,
		summary: "Revision " + itoa(rt.Number) + " of profile " + string(p.Name) + " in namespace " +
			p.Namespace.String() + " was retracted. Its tags moved to revision " + itoa(rt.Record.Replacement) + ".",
		dedupe: itoa(rt.Number),
		attrs: map[string]string{
			"revision": itoa(rt.Number), "replacement": itoa(rt.Record.Replacement),
			"tags": strings.Join(tagStrings(rt.Tags), ","),
		},
	})

	return p, r, nil
}

func tagStrings(tags []TagName) []string {
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		out = append(out, string(t))
	}

	return out
}
