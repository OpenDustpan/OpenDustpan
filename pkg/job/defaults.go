package job

import (
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/gate"
)

// ReasonApprovalDefault records why the queued phase entered an approval wait.
// The gates of the phase hold the names and counts of the requirements.
const ReasonApprovalDefault = "the approval default added a requirement"

// QueuedDefaults returns the gates after a recheck and reports an increase.
// An incompatible change to a named requirement cannot reuse its signatures.
func QueuedDefaults(j *Job, defaults []Gate) ([]Gate, bool, error) {
	if j == nil || !validQueuedPhase(j) || checkGates(defaults) != nil {
		return nil, false, ErrInvalid
	}

	p := &j.Phases[j.Current]
	bind := bindsPreviousPlan(j)
	if !validStoredGates(j, p.Gates) || bind && !boundApprovals(j, p) {
		return nil, false, ErrInvalid
	}

	return mergeDefaults(j, p, defaults)
}

func mergeDefaults(j *Job, p *Phase, defaults []Gate) ([]Gate, bool, error) {
	out := CloneGates(p.Gates)
	changed := false

	for i := range defaults {
		d := &defaults[i]
		if !validDefault(j, d) {
			return nil, false, ErrInvalid
		}

		idx := slices.IndexFunc(out, func(g Gate) bool { return g.Name == d.Name })
		switch {
		case idx < 0:
			if signedFor(p.Approvals, d.Name) {
				return nil, false, ErrInvalid
			}

			out = append(out, *d)
			changed = true
		case !compatible(&out[idx], d):
			return nil, false, ErrInvalid
		default:
			changed = raiseGate(&out[idx], d) || changed
		}
	}

	if !validStoredGates(j, out) {
		return nil, false, ErrInvalid
	}

	return out, changed, nil
}

// raiseGate raises g to the count and the window of the default d, and reports
// a change. It never lowers a count, and never removes or widens a window. A
// signature whose step does not meet the shorter window then fills no slot.
func raiseGate(g, d *Gate) bool {
	changed := false

	if g.Approvals < d.Approvals {
		g.Approvals, changed = d.Approvals, true
	}

	if d.FreshAuth.Set && (!g.FreshAuth.Set || d.FreshAuth.Seconds < g.FreshAuth.Seconds) {
		g.FreshAuth, changed = d.FreshAuth, true
	}

	return changed
}

// validTimes reports whether the timeout and the window of the default d are in
// their bounds.
func validTimes(d *Gate) bool {
	return d.Timeout >= 0 && d.Timeout <= gate.MaxApprovalTimeout && validWindow(d.FreshAuth)
}

// validWindow reports whether a gate can enforce the window f. A window of 0
// asks for a step that is used once, and an approval cannot prove that.
func validWindow(f gate.FreshAuth) bool {
	if !f.Set {
		return true
	}

	_, err := gate.ParseFreshAuth(f.Seconds)

	return err == nil && f.Seconds > 0
}

func validQueuedPhase(j *Job) bool {
	if j == nil || j.State != StateQueued || j.Current < 0 || j.Current >= len(j.Phases) || !j.Spec.Unit.IsUnit() ||
		j.StartedBy == "" {
		return false
	}

	p := &j.Phases[j.Current]

	// A phase that a freeze or a manual lock stopped at its claim waits here
	// with that claim in its count.
	return p.Kind.Changes() && p.Operation == "" && (p.Claims == 0 || j.CanRunHeldAgain()) &&
		p.Executor == "" && matchesPhases(j)
}

func matchesPhases(j *Job) bool {
	kinds, err := PhasesFor(j.Spec.Executor, j.Spec.Operation, j.Spec.Purpose)
	if err != nil || len(kinds) != len(j.Phases) {
		return false
	}

	for i, k := range kinds {
		if k != j.Phases[i].Kind {
			return false
		}
	}

	return true
}

// Defense in depth: the approval service checks the binding at signature
// time. A restored approval must still name this plan.
func boundApprovals(j *Job, p *Phase) bool {
	plan := j.Phases[j.Current-1].Plan
	for i := range p.Approvals {
		a := &p.Approvals[i]
		if plan == nil || a.Plan == nil || *a.Plan != plan.Binding() {
			return false
		}
	}

	return true
}

func signedFor(approvals []Approval, name string) bool {
	for i := range approvals {
		if slices.Contains(approvals[i].For, name) {
			return true
		}
	}

	return false
}

// A signature records the name of its requirement. A change to the set
// of eligible principals cannot be resolved from that name alone.
func compatible(old, d *Gate) bool {
	return typeOf(old.Type) == GateApproval && old.BindPlan == d.BindPlan && old.AllowSelf == d.AllowSelf &&
		old.UnitOwners == d.UnitOwners && old.Scope == d.Scope && slices.Equal(old.UserIDs, d.UserIDs) &&
		slices.Equal(old.GroupIDs, d.GroupIDs) && slices.Equal(old.MachineIDs, d.MachineIDs) &&
		old.HumansOnly == d.HumansOnly
}

func validStoredGates(j *Job, out []Gate) bool {
	approvals := make([]Gate, 0, len(out))
	for i := range out {
		g := &out[i]
		if g.Type == GateConfirmation {
			continue
		}
		if typeOf(g.Type) != GateApproval || checkApproverIDs(g) != nil || g.Approvals < 1 ||
			g.Approvals > gate.MaxApprovalCount || !validWindow(g.FreshAuth) ||
			g.UnitOwners && !validScope(j, g) {
			return false
		}
		approvals = append(approvals, *g)
	}
	return checkGates(approvals) == nil
}

func bindsPreviousPlan(j *Job) bool {
	return j.Current > 0 && j.Phases[j.Current-1].Kind == PhasePlan
}

func validDefault(j *Job, d *Gate) bool {
	bind := bindsPreviousPlan(j)
	if d.Type != GateApproval || d.Approvals < 1 || d.Approvals > gate.MaxApprovalCount || d.BindPlan != bind ||
		d.AllowSelf ||
		!validTimes(d) ||
		checkApproverIDs(d) != nil ||
		d.UnitOwners == d.Scope.IsZero() {
		return false
	}
	if !d.UnitOwners && len(d.Groups)+len(d.Users)+len(d.MachineIDs) == 0 {
		return d.Name == string(gate.DefaultRequirement())
	}

	return validScope(j, d)
}

func validScope(j *Job, d *Gate) bool {
	key, ok := strings.CutPrefix(d.Name, "default/")
	scope, err := gate.ParseScopeKey(key)
	if !ok || err != nil || !scope.HoldsApprovalDefault() || scope.Namespace() != j.Spec.Unit.Namespace() ||
		scope.Key() != key {
		return false
	}
	if u, isUnit := scope.Unit(); isUnit && (u.Tool() != j.Spec.Unit.Tool() || u.UnitName() != j.Spec.Unit.UnitName()) {
		return false
	}
	if d.UnitOwners {
		return d.Scope.Key() == key && d.Scope.UnitID() == scopeID(scope, j)
	}
	return true
}

func scopeID(s gate.Scope, j *Job) string {
	if _, ok := s.Unit(); ok {
		return j.Spec.Unit.UnitID()
	}
	return ""
}
