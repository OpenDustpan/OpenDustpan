package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/identity"
)

// errReachKind is a compare of the wrong kinds of reach. It is a fault of the
// code and not of the caller, and each check that gets it refuses.
var errReachKind = errors.New("the check got the wrong kind of reach")

// targetWalk marks the reach that a change can give: the reach of the principal
// or the group that is the target of a grant, a member add, a token issue or a
// trust rule. A disabled principal counts as if it were enabled, at each depth
// of the walk, because an enable needs no new approval of the change. In the
// reach of a caller, which has no targetWalk, a disabled principal gives
// nothing. Has, Covers and Missing check the kind, so that a compare cannot
// take one for the other.
type targetWalk struct {
	root     string
	disabled map[string]bool
}

// asCaller returns errReachKind when r is not the reach of a caller.
func (r Reach) asCaller() error {
	if r.target != nil {
		return fmt.Errorf("%w: want the reach of a caller", errReachKind)
	}

	return nil
}

// asTarget returns errReachKind when r is not the reach that a change gives.
func (r Reach) asTarget() error {
	if r.target == nil {
		return fmt.Errorf("%w: want the reach of a target", errReachKind)
	}

	return nil
}

// TargetReachOf returns the target reach of the principal with the ID id, with
// the rules of ReachOf for all else. An unknown or deleted principal has an
// empty reach.
func TargetReachOf(ctx context.Context, cfg ReachConfig, id string) (Reach, error) {
	if err := checkReachConfig(cfg); err != nil {
		return emptyTarget(), err
	}

	w := newReachWalker(cfg, id)
	w.target = true
	w.enqueue(id, "")

	return w.finishTarget(ctx)
}

// GroupTargetReachOf returns the target reach of the group with the ID
// groupID: the actions of the grants of the group alone, and of the grants of
// each service principal that the group can act as, followed transitively. It
// reads no grant of a member as a person. An unknown or deleted group has an
// empty reach. A group ID that is empty or malformed is ErrInvalid.
func GroupTargetReachOf(ctx context.Context, cfg ReachConfig, groupID string) (Reach, error) {
	w := newReachWalker(cfg, "")
	w.target = true

	return w.groupTarget(ctx, cfg, groupID)
}

// groupReachNow returns what the group with the ID groupID reaches now: a
// disabled principal gives nothing. Use it only for a change that takes a
// reach away. A change that gives a reach needs GroupTargetReachOf.
func groupReachNow(ctx context.Context, cfg ReachConfig, groupID string) (Reach, error) {
	return newReachWalker(cfg, "").groupTarget(ctx, cfg, groupID)
}

// groupTarget runs the walk from the group with the ID groupID.
func (w *reachWalker) groupTarget(ctx context.Context, cfg ReachConfig, groupID string) (Reach, error) {
	if err := checkReachConfig(cfg); err != nil {
		return emptyTarget(), err
	}

	if !validSubjectID(groupID) {
		return emptyTarget(), fmt.Errorf("%w: group ID %q", ErrInvalid, groupID)
	}

	if err := w.seedGroup(ctx, groupID); err != nil {
		return emptyTarget(), err
	}

	if err := w.expand(ctx); err != nil {
		return emptyTarget(), err
	}

	return w.finishTarget(ctx)
}

// Gives reports whether the change can give action on obj, along the chain that
// Reach.Has reads. It is not a proof that a caller holds the action. It returns
// an error only when a resolver fails.
func (r Reach) Gives(ctx context.Context, action identity.Action, obj identity.Object) (bool, error) {
	if err := r.asTarget(); err != nil {
		return false, err
	}

	return r.actionOn(ctx, action, obj)
}

// ProtectedBy reports whether r holds a protecting action on an object that is
// not confined to one namespace, as Protected computes it for a group. When r
// is protected, it calls cause one time with one grant that makes r protected:
// the grant ID, the action that the grant gives on its object, and the act-as
// path. When the grant gives a sensitive action and a data action, it names the
// sensitive one. The path holds the IDs of the service principals that r acts
// as to reach the holder of the grant, in order. It is empty when r holds the
// grant itself. Of several grants, it names the one with the shortest path,
// then the lowest grant ID, so the same reach names the same grant on each
// call. A nil cause is not called.
func (r Reach) ProtectedBy(
	ctx context.Context, cause func(grantID string, held HeldAction, actAs []string),
) (bool, error) {
	if err := r.asTarget(); err != nil {
		return false, err
	}

	p, err := r.protected(ctx)
	if err != nil {
		return false, err
	}

	if p.protected && cause != nil {
		cause(p.cause.grantID, p.cause.held, slices.Clone(p.cause.actAs))
	}

	return p.protected, nil
}

// DisabledPrincipals returns the sorted IDs of the disabled principals that r
// counts: the principal of r itself and each one that r acts as. Each of them
// gives nothing now, so a caller of the API can see why the check refuses.
func (r Reach) DisabledPrincipals() []string {
	if r.target == nil {
		return []string{}
	}

	out := make([]string, 0, len(r.target.disabled))
	for id := range r.target.disabled {
		out = append(out, id)
	}

	slices.Sort(out)

	return out
}

// DisabledBehind returns the sorted IDs of the disabled principals that give
// the actions held: the principal of r itself and the principals on the act-as
// paths. It explains a refusal: a disabled principal does nothing now, and the
// check counts it.
func (r Reach) DisabledBehind(held []HeldAction) []string {
	out := []string{}
	if r.target == nil {
		return out
	}

	for i := range held {
		e := r.entries[reachTarget(held[i].Object)]
		if e == nil {
			continue
		}

		out = append(out, r.disabledOf(e.causes[held[i].Action].actAs)...)
		out = append(out, r.disabledOf([]string{r.target.root})...)
	}

	slices.Sort(out)

	return slices.Compact(out)
}

// DisabledText returns the end of a refusal text that names the disabled
// principals behind the actions missing, or "" when there is none. It names a
// principal only when holder, the reach of the caller, reads it.
func (r Reach) DisabledText(ctx context.Context, holder Reach, missing []HeldAction) string {
	var named []string

	for _, id := range r.DisabledBehind(missing) {
		readable, err := holder.Has(ctx, identity.ActionServerReadPrincipals, identity.PrincipalObject(id))
		if err == nil && readable {
			named = append(named, fmt.Sprintf("%q", id))
		}
	}

	if len(named) == 0 {
		return ""
	}

	// The list is bounded as the list of the missing actions is.
	rest := ""
	if n := len(named) - MaxReachReasonItems; n > 0 {
		named = named[:MaxReachReasonItems]
		rest = fmt.Sprintf(" and %d more", n)
	}

	return "; the check counts these disabled principals: " + strings.Join(named, ", ") + rest
}

// disabledOf returns the IDs of ids that are disabled principals of r, in the
// order of ids.
func (r Reach) disabledOf(ids []string) []string {
	out := []string{}

	for _, id := range ids {
		if r.target != nil && r.target.disabled[id] {
			out = append(out, id)
		}
	}

	return out
}

func emptyTarget() Reach {
	var none Reach

	return none
}

// finishTarget runs the walk to its end and returns the target reach.
func (w *reachWalker) finishTarget(ctx context.Context) (Reach, error) {
	if err := w.close(ctx); err != nil {
		return emptyTarget(), err
	}

	reach, err := w.finish(ctx)
	if err != nil {
		return emptyTarget(), err
	}

	reach.target = &targetWalk{root: w.root, disabled: w.disabled}

	return reach, nil
}

// targetCallers is the read of the subjects of a principal that can be
// disabled. The reads of a write transaction implement it, because their
// SubjectsOf gives a disabled principal no subject.
type targetCallers interface {
	GrantTargetSubjects(ctx context.Context, subject string) ([]Subject, error)
}

// targetSubjects returns the subjects of the principal with the ID id and the
// subject subject, also when it is disabled.
func targetSubjects(ctx context.Context, callers Callers, id, subject string) ([]Subject, error) {
	read := callers.SubjectsOf
	if t, ok := callers.(targetCallers); ok {
		read = t.GrantTargetSubjects
	}

	subjects, err := read(ctx, subject)
	if err != nil {
		return nil, err
	}

	// Defense in depth: a port that leaves out a disabled principal, and an
	// answer for another principal, would make the target reach too small.
	// This check does not rely on the query of the store.
	if !slices.Contains(subjects, Subject{Kind: SubjectPrincipal, ID: id}) {
		return nil, fmt.Errorf("%w: the target principal has no matching principal subject", ErrInvalid)
	}

	return subjects, nil
}
