package tofuunit

import (
	"context"
	"errors"
	"strings"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// HoldRefusal explains a blocked write. Only a reader of this exact workspace
// gets its stable ID. A job token never learns the ID of another job here.
func (u Rules) HoldRefusal(ctx context.Context, p identity.Principal, unit identity.Object, err error) (string, bool) {
	if !errors.Is(err, changehold.ErrHeld) {
		return "", false
	}

	held, ok := errors.AsType[*changehold.HeldError](err)
	if !ok || held == nil || !sameWorkspace(unit, held) || p.Subject == "" || u.Authz == nil ||
		identity.Probe(ctx, u.Authz, p, identity.ActionUnitRead, unit) != nil {
		return "A change hold stopped this write.", true
	}

	detail := "Workspace " + unit.UnitName() + " has a change hold."
	if job.ValidID(job.ID(held.Job)) && u.canReadHoldingJob(ctx, p, unit) {
		detail += " Job " + held.Job + " holds it."
	}

	if held.Running {
		return detail + " Wait for the end of the job, then try again.", true
	}

	return detail + " Examine the infrastructure, then run " + held.ReleaseCommand(), true
}

func sameWorkspace(unit identity.Object, held *changehold.HeldError) bool {
	return unit.Tool() == Tool && unit.Namespace().String() == held.Namespace && unit.UnitName() == held.Name &&
		unit.UnitID() == held.UnitID && strings.HasPrefix(held.UnitID, "ws-") && changehold.KnownUnitID(held.UnitID)
}

func (u Rules) canReadHoldingJob(ctx context.Context, p identity.Principal, unit identity.Object) bool {
	ns := identity.NamespaceObject(unit.Namespace())
	return !p.ClaimsJob() && identity.Probe(ctx, u.Authz, p, identity.ActionNamespaceRead, ns) == nil &&
		identity.Probe(ctx, u.Authz, p, identity.ActionJobRead, unit) == nil
}
