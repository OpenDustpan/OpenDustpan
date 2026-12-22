package principal

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
)

// ErrNoGroupTrust reports a Service with no trust port: it cannot check the
// reach of the caller or the fresh authentication, so it changes no trust.
var ErrNoGroupTrust = errors.New("the server cannot change the trust of a group")

// GroupTrust says whether a group is trusted from the identity provider: the
// identity provider may then add members to the group although the group is
// protected. It holds who set the trust and when. Its zero value is "not
// trusted". Only NewGroupTrust makes a trusted value, so a trust with no
// setter or no time cannot exist.
type GroupTrust struct {
	at time.Time
	by string
}

// NewGroupTrust returns the trust that the subject by set at the time at. It
// returns ErrInvalid for an empty subject, a subject with a hidden character such as
// CR or LF, or a zero time.
func NewGroupTrust(by string, at time.Time) (GroupTrust, error) {
	if by == "" {
		return GroupTrust{}, fmt.Errorf("%w: the trust of a group needs the subject that set it", ErrInvalid)
	}

	if ident.HasHidden(by) {
		return GroupTrust{}, fmt.Errorf("%w: the subject that set the trust holds a hidden character", ErrInvalid)
	}

	if at.IsZero() {
		return GroupTrust{}, fmt.Errorf("%w: the trust of a group needs the time of the change", ErrInvalid)
	}

	return GroupTrust{by: by, at: at}, nil
}

// Trusted reports whether the group is trusted from the identity provider.
func (t GroupTrust) Trusted() bool {
	return t.by != ""
}

// SetBy returns the subject that set the trust, or "" when there is none.
func (t GroupTrust) SetBy() string {
	return t.by
}

// SetAt returns the time of the change that set the trust, or the zero time.
func (t GroupTrust) SetAt() time.Time {
	return t.at
}

// GroupTrustChangeKey is the key of the audit change of a trust change.
const GroupTrustChangeKey = "trustedFromIdentityProvider"

// Values of the audit change of a trust change.
const (
	groupTrustOn  = "on"
	groupTrustOff = "off"
)

// GroupTrustChange returns the audit change of a trust change from before to
// after. A store builds it in the transaction of the write, so the old value
// is the value that the write replaced.
func GroupTrustChange(before, after GroupTrust) audit.Change {
	old := groupTrustText(before)

	return audit.Change{Key: GroupTrustChangeKey, Old: &old, New: groupTrustText(after), Layer: "", TakesEffect: ""}
}

func groupTrustText(t GroupTrust) string {
	if t.Trusted() {
		return groupTrustOn
	}

	return groupTrustOff
}

// GroupTrustStore keeps the trust of the groups. No other write of a group
// reads or changes the trust: a new group is not trusted, and an update of a
// group keeps the value.
type GroupTrustStore interface {
	// GroupTrusts returns the trust of each group of ids that exists and is
	// trusted. A group that is not trusted, that was deleted or that is
	// unknown has no key. It returns ErrInvalid for more than MaxLimit IDs.
	GroupTrusts(ctx context.Context, ids []string) (map[string]GroupTrust, error)
	// SetGroupTrust replaces the trust of the group groupID with t. The zero
	// GroupTrust clears it. It runs check in the transaction of the write,
	// before the write, and appends e with GroupTrustChange in the same
	// transaction. An error of check or of the append changes nothing. It
	// returns ErrNotFound when no such group exists, ErrManagedByDirectory
	// when the source of the group is not SourceLocal, and ErrInvalid for a
	// nil check. The writes of one group and the group claims of a sign-in
	// run one after the other, so the last commit wins.
	SetGroupTrust(ctx context.Context, groupID string, t GroupTrust, e audit.Entry, check MemberCheck) error
}

// GroupTrustReach gives the check of a trust change. access.Service meets it.
type GroupTrustReach interface {
	// GroupTrustCheck returns the check that a change of the trust of the
	// group groupID, by caller, runs in its write transaction: caller still
	// holds server:manage-sign-in on the installation, and the reach of
	// caller covers the reach of the group. The check refuses with an error
	// that wraps identity.ErrDenied or access.ErrEscalation, also when it
	// cannot read what it needs.
	GroupTrustCheck(ctx context.Context, caller identity.Principal, groupID string) MemberCheck
	// GroupOpenCheck returns the check that a change by caller that opens the
	// closed group groupID to the identity provider runs in its write
	// transaction: the reach of caller covers the reach of the group, and for
	// a protected group caller also holds server:manage-sign-in on the
	// installation. The check refuses as the check of GroupTrustCheck does.
	GroupOpenCheck(ctx context.Context, caller identity.Principal, groupID string) MemberCheck
}

// groupTrustGuards are the ports of a trust change. WithGroupTrust is the only
// place that sets them.
type groupTrustGuards struct {
	reach GroupTrustReach
	fresh freshstep.Guard
}

// WithGroupTrust returns a copy of s that can change the trust of a group.
// reach checks the caller in the write transaction, and fresh asks for a fresh
// authentication. A Service without both refuses each trust change with
// ErrNoGroupTrust.
func (s *Service) WithGroupTrust(reach GroupTrustReach, fresh freshstep.Guard) *Service {
	out := *s
	out.trust = groupTrustGuards{reach: reach, fresh: fresh}

	return &out
}

// GroupTrusts returns the trust of each trusted group of ids.
func (s *Service) GroupTrusts(ctx context.Context, ids []string) (map[string]GroupTrust, error) {
	trusts, err := s.store.GroupTrusts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("read the trust of %d groups: %w", len(ids), err)
	}

	return trusts, nil
}

// TrustGroup marks the group with the ID id as trusted from the identity
// provider, with the entry e. The caller becomes the setter. A group that is
// trusted already gets the new setter and the new time.
func (s *Service) TrustGroup(ctx context.Context, e audit.Entry, caller identity.Principal, id string) error {
	t, err := NewGroupTrust(caller.Subject, s.Now())
	if err != nil {
		return fmt.Errorf("trust group %q: %w", id, err)
	}

	if err := s.setGroupTrust(ctx, e, caller, id, t); err != nil {
		return fmt.Errorf("trust group %q: %w", id, err)
	}

	return nil
}

// ClearGroupTrust ends the trust of the group with the ID id, with the entry
// e. The memberships of the group stay.
func (s *Service) ClearGroupTrust(ctx context.Context, e audit.Entry, caller identity.Principal, id string) error {
	if err := s.setGroupTrust(ctx, e, caller, id, GroupTrust{by: "", at: time.Time{}}); err != nil {
		return fmt.Errorf("clear the trust of group %q: %w", id, err)
	}

	return nil
}

func (s *Service) setGroupTrust(
	ctx context.Context, e audit.Entry, caller identity.Principal, id string, t GroupTrust,
) error {
	if s.trust.reach == nil || s.trust.fresh.IsZero() {
		return ErrNoGroupTrust
	}

	// Defense in depth: the route asks for the fresh step too. This check
	// stays so that a new caller of the Service cannot skip it.
	if err := s.trust.fresh.Require(ctx, caller.Subject); err != nil {
		return err
	}

	check := s.trust.reach.GroupTrustCheck(ctx, caller, id)

	return s.store.SetGroupTrust(ctx, id, t, change(e, s.Now(), GroupRef(id)), check)
}
