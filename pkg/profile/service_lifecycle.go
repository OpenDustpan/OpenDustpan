package profile

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// Removal is the content of a delete. A non-zero IfLatest names the
// revision that the caller read.
type Removal struct {
	IfLatest int
	Reason   string
}

// Delete is the soft delete of a profile. The profile stays restorable until
// the end of the recovery window. A delete fails with an *InUseError
// (ErrInUse) while the newest revision of a live profile reads it, and with
// ErrDeletionProtected while its deletion protection is on. Each of these
// refusals writes an audit entry with the outcome failure.
func (s *Service) Delete(ctx context.Context, a *Actor, t Target, in Removal) error {
	p, err := s.findAuthorized(ctx, a, t, identity.ActionProfileManage)
	if err != nil {
		return err
	}

	if reasonErr := audit.ValidateReason(in.Reason); reasonErr != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, reasonErr)
	}

	fence, err := s.fence(ctx, t.Namespace)
	if err != nil {
		return err
	}

	e := s.entry(a, record{
		ns: t.Namespace, action: identity.ActionProfileManage, id: p.ID, name: p.Name, rev: 0,
		kind: audit.KindChange, reason: in.Reason,
	})

	// Defense in depth: the store checks the protection and the referrers
	// again in the transaction of the delete. These checks stay so that the
	// refusal names each referrer and writes its audit entry before the store
	// is asked, and they do not rely on the store.
	if p.DeletionProtection {
		return s.refuseLifecycle(ctx, e, fmt.Errorf(
			"%w: %s: turn deletion protection off in the settings of the profile, then delete it",
			ErrDeletionProtected, p.Name,
		))
	}

	refs, err := s.store.Referrers(ctx, t.Namespace, p.ID)
	if err != nil {
		return fmt.Errorf("read referrers of %s: %w", p.Name, err)
	}

	if len(refs) > 0 {
		inUse := &InUseError{
			Profile:       p.Name,
			Referrers:     refs,
			Attached:      nil,
			AttachedCount: 0,
			Jobs:          nil,
			JobsCount:     0,
			JobsUnchecked: false,
		}

		return s.refuseLifecycle(ctx, e, s.hideNames(ctx, a, t.Namespace, p.ID, inUse))
	}

	d := Deletion{Namespace: t.Namespace, ID: p.ID, Latest: in.IfLatest, PurgeAfter: e.At.Add(s.retention)}
	success := e
	success.Changes = append(success.Changes, audit.Change{
		Key: "purgeAfter", Old: nil, New: d.PurgeAfter.UTC().Format(time.RFC3339), Layer: "", TakesEffect: "",
	})

	if err = s.store.Delete(ctx, d, fence, []audit.Entry{success}); err != nil {
		if errors.Is(err, ErrInUse) || errors.Is(err, ErrDeletionProtected) {
			err = s.hideNames(ctx, a, t.Namespace, p.ID, err)

			return s.refuseLifecycle(ctx, e, s.readableUses(ctx, a, t.Namespace, err))
		}

		return fmt.Errorf("delete profile %s: %w", p.Name, err)
	}

	until := d.PurgeAfter.UTC().Format(time.RFC3339)
	s.notifyChange(ctx, a, lifecycleNotice{
		typ: notify.ProfileDeleted, p: p,
		summary: "The profile " + string(p.Name) + " was deleted. A restore can bring it back until " + until + ".",
		attrs:   map[string]string{"purge-after": until},
	})

	return nil
}

// readableUses returns err with only the attached objects and the jobs that a may
// read. A check that cannot answer leaves the object or the job out.
func (s *Service) readableUses(ctx context.Context, a *Actor, ns namespace.Name, err error) error {
	inUse, ok := errors.AsType[*InUseError](err)
	if !ok {
		return err
	}

	shown := *inUse
	shown.Attached = nil

	for i := range inUse.Attached {
		o := &inUse.Attached[i]
		// Defense in depth: do not rely on the store to scope each object or supply its stable ID.
		if _, _, keyErr := AttachmentObjectKey(*o); keyErr != nil || o.Namespace() != ns {
			continue
		}

		var action identity.Action

		switch {
		case o.IsUnit():
			action = identity.ActionUnitRead
		case o.IsCollection():
			action = identity.ActionCollectionRead
		default:
			action = identity.ActionNamespaceRead
		}

		if s.requireOn(ctx, a, *o, action) == nil {
			shown.Attached = append(shown.Attached, *o)
		}
	}

	shown.Jobs = map[job.ID]identity.Object{}

	for id := range inUse.Jobs {
		unit := inUse.Jobs[id]
		if unit.IsUnit() && s.requireOn(ctx, a, unit, identity.ActionJobRead) == nil {
			shown.Jobs[id] = unit
		}
	}

	return &shown
}

// Restore brings back the deleted profile id of the namespace ns within its
// recovery window. It addresses the profile by its ID only: a live profile
// can hold its name. ErrNotFound for a profile that is live, unknown, purged
// or past its window. ErrConflict when a live profile holds the name, or when
// the newest revision reads a profile that is not live: the error names that
// profile. Each refusal of the store writes an audit entry with the outcome
// failure. A profile whose newest revision has an execution block also needs
// profile:open, and a refusal for it writes an audit entry with the outcome
// denied.
func (s *Service) Restore(ctx context.Context, a *Actor, ns namespace.Name, id ID, reason string) (Profile, error) {
	if err := s.require(ctx, a, ns, identity.ActionProfileManage); err != nil {
		return Profile{}, err
	}

	if err := validateRestore(id, reason); err != nil {
		return Profile{}, err
	}

	fence, err := s.fence(ctx, ns)
	if err != nil {
		return Profile{}, err
	}

	e := s.entry(a, record{
		ns: ns, action: identity.ActionProfileManage, id: id, name: "", rev: 0, kind: audit.KindChange, reason: reason,
	})
	deleted := "deleted"
	e.Changes = []audit.Change{{Key: "state", Old: &deleted, New: "live", Layer: "", TakesEffect: ""}}

	latest, err := s.checkRestoredBlock(ctx, a, ns, id, e.At)
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrInvalid) {
			return Profile{}, s.refuseLifecycle(ctx, e, fmt.Errorf("restore profile %s: %w", id, err))
		}

		return Profile{}, err
	}

	p, err := s.store.Restore(ctx, Anchor{Namespace: ns, ID: id, Latest: latest}, fence, []audit.Entry{e})
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrConflict) || errors.Is(err, ErrLimit) {
			err = s.restoreConflict(ctx, a, ns, err)

			return Profile{}, s.refuseLifecycle(ctx, e, fmt.Errorf("restore profile %s: %w", id, err))
		}

		return Profile{}, fmt.Errorf("restore profile %s: %w", id, err)
	}

	s.notifyChange(ctx, a, lifecycleNotice{
		typ: notify.ProfileRestored, p: p, summary: "The profile " + string(p.Name) + " was restored.", attrs: nil,
	})

	return p, nil
}

// restoreConflict hides the names in a conflict from a caller who cannot
// read profiles in the namespace. Other errors pass through unchanged.
func (s *Service) restoreConflict(ctx context.Context, a *Actor, ns namespace.Name, err error) error {
	if errors.Is(err, ErrConflict) && s.require(ctx, a, ns, identity.ActionProfileRead) != nil {
		return fmt.Errorf("%w: a live profile holds the name, or the profile reads one that is not live: %s",
			ErrConflict, namesLeftOut)
	}

	return err
}

// validateRestore checks the target and the audit reason before reading the deleted profile.
func validateRestore(id ID, reason string) error {
	// Defense in depth: the handler parses the ID of the path too. This check
	// stays so that a new caller cannot restore by a name, and it does not
	// rely on the handler.
	if _, err := ParseID(string(id)); err != nil {
		return fmt.Errorf("%w: a restore names the profile by its ID", err)
	}

	if err := audit.ValidateReason(reason); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return nil
}

// checkRestoredBlock checks the right to bring back the execution block of the
// deleted profile id, and returns the number of the revision that it read. The
// restore puts the block in place as a rollback does, so it needs profile:open.
// The store compares the number in the transaction of the restore, so another
// block cannot come back with this check.
func (s *Service) checkRestoredBlock(
	ctx context.Context,
	a *Actor,
	ns namespace.Name,
	id ID,
	at time.Time,
) (int, error) {
	p, r, err := s.store.DeletedNewest(ctx, ns, id, at)
	if err != nil {
		return 0, fmt.Errorf("read the deleted profile %s: %w", id, err)
	}

	doc, err := ParseDocument(r.Document)
	if err != nil {
		// The caller may not have profile:read, so the answer names no part of the
		// document.
		return 0, fmt.Errorf("%w: the document of its newest revision %d is not valid", ErrInvalid, r.Number)
	}

	if mapGet(doc.root, topExecution) == nil {
		return r.Number, nil
	}

	err = s.requireProfile(ctx, a, ns, id, identity.ActionProfileOpen)
	if errors.Is(err, identity.ErrDenied) {
		var change documentChange
		change.p, change.rev, change.stored = p, r.Number, true
		return 0, s.refuse(ctx, a, change, []identity.Action{identity.ActionProfileOpen},
			&RoutingError{Changes: []string{topExecution}, MissingIDs: nil})
	}

	return r.Number, err
}

// ListDeleted reads one page of the deleted profiles of the namespace in q
// that are in their recovery window or wait for the purge. It leaves out each profile
// whose read an access limit refuses the caller.
func (s *Service) ListDeleted(ctx context.Context, a *Actor, q DeletedFilter) (DeletedPage, error) {
	if err := s.require(ctx, a, q.Namespace, identity.ActionProfileRead); err != nil {
		return DeletedPage{}, err
	}

	if gate.LimitsExist(ctx, s.authz) {
		page, err := s.unlimitedDeleted(ctx, a, q)
		if err != nil {
			return DeletedPage{}, fmt.Errorf("list deleted profiles: %w", err)
		}

		return page, nil
	}

	page, err := s.store.ListDeleted(ctx, q)
	if err != nil {
		return DeletedPage{}, fmt.Errorf("list deleted profiles: %w", err)
	}

	return page, nil
}

// SetSettings sets the settings of the profile at.ID to set and returns the
// profile. A non-zero at.Latest names the revision that the caller read. It
// needs profile:manage, as the delete that the deletion protection stops
// does. reason goes to the audit entry.
func (s *Service) SetSettings(ctx context.Context, a *Actor, at Anchor, set Settings, reason string) (Profile, error) {
	p, err := s.findAuthorized(
		ctx,
		a,
		Target{Namespace: at.Namespace, Ref: RefByID(at.ID)},
		identity.ActionProfileManage,
	)
	if err != nil {
		return Profile{}, err
	}

	if reasonErr := audit.ValidateReason(reason); reasonErr != nil {
		return Profile{}, fmt.Errorf("%w: %w", ErrInvalid, reasonErr)
	}

	fence, err := s.fence(ctx, at.Namespace)
	if err != nil {
		return Profile{}, err
	}

	e := s.entry(a, record{
		ns: at.Namespace, action: identity.ActionProfileManage, id: p.ID, name: p.Name, rev: 0,
		kind: audit.KindChange, reason: reason,
	})
	old := strconv.FormatBool(p.DeletionProtection)
	e.Changes = append(e.Changes, audit.Change{
		Key: "deletionProtection", Old: &old, New: strconv.FormatBool(set.DeletionProtection),
		Layer: "", TakesEffect: "",
	})

	updated, err := s.store.SetSettings(ctx, at, set, fence, []audit.Entry{e})
	if err != nil {
		return Profile{}, fmt.Errorf("change settings of %s: %w", p.Name, err)
	}

	return updated, nil
}

// refuseLifecycle writes the audit entry e with the outcome failure for the
// refusal err, and returns err. The reason of the entry says why the server refused.
// The reason that the caller gave moves to a change of the entry.
func (s *Service) refuseLifecycle(ctx context.Context, e audit.Entry, err error) error {
	if given := e.Reason; given != "" {
		// Defense in depth: the delete and the restore check the reason first. The audit
		// store lets a change hold a longer text with line breaks, and refuses the whole
		// entry for another hidden character. This check stays so that a new caller cannot
		// store such a text or lose the entry. It does not rely on the callers or on the
		// audit store.
		if audit.ValidateReason(given) != nil {
			given = givenReasonLeftOut
		}

		e.Changes = append(e.Changes, audit.Change{
			Key: keyGivenReason, Old: nil, New: given, Layer: "", TakesEffect: "",
		})
	}

	e.Outcome, e.Reason = audit.OutcomeFailure, refusalReason(err)

	return s.refused(ctx, e, err)
}
