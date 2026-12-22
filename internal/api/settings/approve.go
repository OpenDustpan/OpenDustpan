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

// approve checks the write of next over cur, and returns the approval of the code
// location after the write for the store. A nil next is a reset. A job of the unit gives the
// profiles of the unit to the code of this location. So a change of the location
// needs the actions of an attach on each profile that covers the unit, and
// unit:manage is not enough.
//
// A write that keeps the location passes with no action on the profiles. For a unit
// that a profile covers, it approves the location only when the caller holds the
// actions and the write changes no other setting. A new default connection of the
// namespace changes the location with no write, and a save of another field must
// not approve it unseen.
//
// Defense in depth: the start of a job and each open of a profile compare the
// location with the approved one. This check stays so that a refused write
// changes nothing, and it does not rely on them.
func (h *Handler) approve(
	r *http.Request, p identity.Principal, cur *unitsettingssvc.View, next *unitsettings.Settings,
) (*unitsettings.Approval, error) {
	if h.coverage == nil {
		return nil, nil //nolint:nilnil // no profiles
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

	ids, err := h.coverage.CheckLocation(ctx, profileattachsvc.LocationChecks{Must: must, May: may}, unit, first)
	if kept && (errors.Is(err, identity.ErrDenied) || errors.Is(err, profile.ErrInvalid)) {
		return nil, nil //nolint:nilnil // the write keeps the stored approval
	}

	if err != nil {
		return nil, fmt.Errorf("check the profiles of the unit: %w", err)
	}

	if kept && len(ids) > 0 && !sameSettings(&cur.Settings, next) {
		return nil, nil //nolint:nilnil // the write keeps the stored approval
	}

	return &unitsettings.Approval{Location: after, Attachments: ids}, nil
}

// sameSettings reports whether the write of next changes no setting of cur.
func sameSettings(cur, next *unitsettings.Settings) bool {
	if next == nil {
		return cur.Version == 0
	}

	written := next.Canonical()
	written.Approved = cur.Approved

	return unitsettings.Equal(cur, &written)
}
