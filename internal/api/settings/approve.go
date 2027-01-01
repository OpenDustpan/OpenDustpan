package settings

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/profileattachsvc"
	"opendustpan.org/opendustpan/internal/unitsettingssvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// approve checks the write of next over cur, and sets next.Approval, the approval
// of the code location after the write, for the store. A nil next is a reset. A
// job of the unit gives the profiles of the unit to the code of this location. So
// a change of the location needs the actions of an attach on each profile that
// covers the unit, and unit:manage is not enough.
//
// A write that keeps the location passes with no action on the profiles. For a unit
// that a profile covers, a write approves the location only when the caller holds
// the actions and has seen the connection (seenConnection).
//
// Defense in depth: the start of a job and each open of a profile compare the
// location with the approved one. This check stays so that a refused write
// changes nothing, and it does not rely on them.
func (h *Handler) approve(
	r *http.Request, p identity.Principal, cur *unitsettingssvc.View, next *unitsettings.Settings,
) error {
	if h.coverage == nil {
		return nil
	}

	ctx := r.Context()
	unit := cur.Settings.Unit
	now := cur.LocationNow()

	var after unitsettings.ApprovedLocation
	if next != nil {
		after = cur.LocationAfter(next)
	}

	may := func(ctx context.Context, action identity.Action, obj identity.Object) error {
		return h.guard.Decide(ctx, p, action, obj)
	}
	must := func(ctx context.Context, action identity.Action, obj identity.Object) error {
		return h.guard.Authorize(ctx, r, p, action, obj)
	}

	kept := after == now
	if kept {
		must = may
	}

	first := now.Repository == "" && cur.Settings.Approved.Repository == ""

	ids, err := h.coverage.CheckLocation(ctx, profileattachsvc.LocationChecks{
		Must: must, May: may, First: first,
	}, unit)
	if kept && (errors.Is(err, identity.ErrDenied) || errors.Is(err, profile.ErrInvalid)) {
		return nil // The write keeps the stored approval.
	}

	if err != nil {
		return fmt.Errorf("check the profiles of the unit: %w", err)
	}

	if next != nil && (len(ids) == 0 || seenConnection(cur, next, after)) {
		next.Approval = &unitsettings.Approval{Location: after, Attachments: ids}
	}

	return nil
}

// readNotice checks coverage only when the effective location differs from
// the approved one. Units without profiles need no approval to start jobs.
func (h *Handler) readNotice(ctx context.Context, v *unitsettingssvc.View) (string, error) {
	notice := approvalNotice(v.LocationNow(), v.Settings.Approved)
	if notice == "" || h.coverage == nil {
		return "", nil
	}

	covered, err := h.coverage.CoversUnit(ctx, v.Settings.Unit)
	if errors.Is(err, profile.ErrInvalid) {
		// A damaged attachment cannot rule out coverage. Keep the settings
		// and their version readable, just as a write can keep the location.
		return notice, nil
	}

	if err != nil {
		return "", fmt.Errorf("check the profiles of the unit: %w", err)
	}

	if !covered {
		return "", nil
	}

	return notice, nil
}

// approvalNotice returns the text for a caller when the effective location now is
// not the approved one, or "" when nothing waits. A write that keeps the settings
// can leave a new default connection without an approval, and the answer must not
// look as if the write approved it.
func approvalNotice(now, approved unitsettings.ApprovedLocation) string {
	if now.Repository == "" || now == approved {
		return ""
	}

	connection := "no connection"
	if now.Connection != "" {
		connection = "connection " + now.Connection
	}

	return fmt.Sprintf("the code location with %s and repository %q waits for an approval, and a job of the unit "+
		"gets no profile from it: a person who can attach the profiles of the unit must save the settings and name "+
		"the connection", connection, now.Repository)
}

// seenConnection reports whether the caller of the write of next knows the
// connection of the location after. A new default connection of the namespace
// changes the location with no write, and it changes no version. A client that
// sends the same settings again, or changes another field, must not approve it.
// So a connection that is not the approved one must be in the write by its ID,
// unless the write sets the first repository of the unit. A write that clears the
// repository gives no code the profiles, and it removes the approval.
func seenConnection(cur *unitsettingssvc.View, next *unitsettings.Settings, after unitsettings.ApprovedLocation) bool {
	approved := cur.Settings.Approved

	return after.Repository == "" || next.CodeLocation.Connection != "" ||
		(approved.Repository != "" && approved.Connection == after.Connection) ||
		cur.LocationNow().Repository == ""
}
