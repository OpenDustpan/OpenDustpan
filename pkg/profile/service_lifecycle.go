package profile

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Removal is the content of a delete. A non-zero IfLatest names the
// revision that the caller read.
type Removal struct {
	IfLatest int
	Reason   string
}

// SettingsChange is the content of a change of the settings of a profile. A
// non-zero IfLatest names the revision that the caller read.
type SettingsChange struct {
	Settings Settings
	IfLatest int
	Reason   string
}

// Delete is the soft delete of a profile. The profile stays restorable until
// the end of the recovery window. A delete fails with an *InUseError
// (ErrInUse) while the newest revision of a live profile reads it, and with
// ErrDeletionProtected while its deletion protection is on. Each of these
// refusals writes an audit entry with the outcome failure.
func (s *Service) Delete(ctx context.Context, a *Actor, t Target, in Removal) error {
	if err := s.require(ctx, a, t.Namespace, identity.ActionProfileManage); err != nil {
		return err
	}

	if err := audit.ValidateReason(in.Reason); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	p, err := s.store.Get(ctx, t.Namespace, t.Ref)
	if err != nil {
		return fmt.Errorf("get profile %s: %w", t.Ref, err)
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
		return s.refuseLifecycle(ctx, fence, e, fmt.Errorf(
			"%w: %s: turn deletion protection off in the settings of the profile, then delete it",
			ErrDeletionProtected, p.Name))
	}

	refs, err := s.store.Referrers(ctx, t.Namespace, p.ID)
	if err != nil {
		return fmt.Errorf("read referrers of %s: %w", p.Name, err)
	}

	if len(refs) > 0 {
		return s.refuseLifecycle(ctx, fence, e, &InUseError{Profile: p.Name, Referrers: refs})
	}

	d := Deletion{Anchor: Anchor{Namespace: t.Namespace, ID: p.ID, Latest: in.IfLatest}, PurgeAfter: e.At.Add(s.retention)}
	e.Changes = append(e.Changes, audit.Change{
		Key: "purgeAfter", Old: nil, New: d.PurgeAfter.UTC().Format(time.RFC3339), Layer: "", TakesEffect: "",
	})

	if err = s.store.Delete(ctx, d, fence, []audit.Entry{e}); err != nil {
		if errors.Is(err, ErrInUse) || errors.Is(err, ErrDeletionProtected) {
			return s.refuseLifecycle(ctx, fence, e, err)
		}

		return fmt.Errorf("delete profile %s: %w", p.Name, err)
	}

	return nil
}

// Restore brings back the deleted profile id of the namespace ns within its
// recovery window. It addresses the profile by its ID only: a live profile
// can hold its name. ErrNotFound for a profile that is live, unknown, purged
// or past its window. ErrConflict when a live profile holds the name, or when
// the newest revision reads a profile that is not live: the error names that
// profile. Each refusal of the store writes an audit entry with the outcome
// failure.
func (s *Service) Restore(ctx context.Context, a *Actor, ns namespace.Name, id ID, reason string) (Profile, error) {
	if err := s.require(ctx, a, ns, identity.ActionProfileManage); err != nil {
		return Profile{}, err
	}

	// Defense in depth: the handler parses the ID of the path too. This check
	// stays so that a new caller cannot restore by a name, and it does not
	// rely on the handler.
	if _, err := ParseID(string(id)); err != nil {
		return Profile{}, fmt.Errorf("%w: a restore names the profile by its ID", err)
	}

	if err := audit.ValidateReason(reason); err != nil {
		return Profile{}, fmt.Errorf("%w: %w", ErrInvalid, err)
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

	p, err := s.store.Restore(ctx, Anchor{Namespace: ns, ID: id, Latest: 0}, fence, []audit.Entry{e})
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrConflict) || errors.Is(err, ErrLimit) {
			return Profile{}, s.refuseLifecycle(ctx, fence, e, fmt.Errorf("restore profile %s: %w", id, err))
		}

		return Profile{}, fmt.Errorf("restore profile %s: %w", id, err)
	}

	return p, nil
}

// ListDeleted reads one page of the deleted profiles of the namespace in q
// that are in their recovery window or wait for the purge.
func (s *Service) ListDeleted(ctx context.Context, a *Actor, q DeletedFilter) (DeletedPage, error) {
	if err := s.require(ctx, a, q.Namespace, identity.ActionProfileRead); err != nil {
		return DeletedPage{}, err
	}

	page, err := s.store.ListDeleted(ctx, q)
	if err != nil {
		return DeletedPage{}, fmt.Errorf("list deleted profiles: %w", err)
	}

	return page, nil
}

// SetSettings changes the settings of a profile and returns it. It needs
// profile:manage, as the delete that the deletion protection stops does.
func (s *Service) SetSettings(ctx context.Context, a *Actor, t Target, in SettingsChange) (Profile, error) {
	if err := s.require(ctx, a, t.Namespace, identity.ActionProfileManage); err != nil {
		return Profile{}, err
	}

	if err := audit.ValidateReason(in.Reason); err != nil {
		return Profile{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	p, err := s.store.Get(ctx, t.Namespace, t.Ref)
	if err != nil {
		return Profile{}, fmt.Errorf("get profile %s: %w", t.Ref, err)
	}

	fence, err := s.fence(ctx, t.Namespace)
	if err != nil {
		return Profile{}, err
	}

	e := s.entry(a, record{
		ns: t.Namespace, action: identity.ActionProfileManage, id: p.ID, name: p.Name, rev: 0,
		kind: audit.KindChange, reason: in.Reason,
	})
	old := strconv.FormatBool(p.DeletionProtection)
	e.Changes = append(e.Changes, audit.Change{
		Key: "deletionProtection", Old: &old, New: strconv.FormatBool(in.Settings.DeletionProtection),
		Layer: "", TakesEffect: "",
	})

	at := Anchor{Namespace: t.Namespace, ID: p.ID, Latest: in.IfLatest}

	updated, err := s.store.SetSettings(ctx, at, in.Settings, fence, []audit.Entry{e})
	if err != nil {
		return Profile{}, fmt.Errorf("change settings of %s: %w", p.Name, err)
	}

	return updated, nil
}

// refuseLifecycle writes the audit entry e with the outcome failure for the
// refusal err, and returns err. A failed write of the entry joins its error.
func (s *Service) refuseLifecycle(ctx context.Context, fence namespace.Fence, e audit.Entry, err error) error {
	e.Outcome = audit.OutcomeFailure

	if _, appendErr := s.audit.Append(ctx, fence, e); appendErr != nil {
		return errors.Join(err, fmt.Errorf("record refused %s: %w", e.Action, appendErr))
	}

	return err
}
