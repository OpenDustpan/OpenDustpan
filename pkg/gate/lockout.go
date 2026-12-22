package gate

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
)

// probePrincipal is the ID of a person that no limit names. It is not a
// stable ID that the server makes, so no record can hold it.
const probePrincipal = "lockout-probe"

// ManagerSource gives the persons who can manage the gates.
type ManagerSource interface {
	// EachManager calls visit with the Subject of each person who can do
	// action on obj through a stored grant, with the credential of a session.
	// It leaves out a disabled person, a break-glass account, because the
	// access limits do not hold for it, and a temporary administrator, because
	// it cannot sign in again. When no person is left, it gives caller with its
	// own credential, unless caller is a break-glass account: a new
	// installation has only its bootstrap administrator. It stops when visit
	// returns false or an error, and returns that error. It does not read the
	// access limits.
	EachManager(
		ctx context.Context, caller identity.Principal, action identity.Action, obj identity.Object,
		visit func(Subject) (bool, error),
	) error
}

// checkNoLockout refuses an access limit that leaves nobody who can manage the
// gates of its scope, because nobody could then delete the limit. It has two
// checks, and each one stops such a limit without the other:
//
//   - leavesAPerson asks about the limit alone, for persons that hold no
//     stored grant. It refuses a limit that has no exception, also on an
//     installation that has no person yet.
//   - leavesAManager asks about the persons who hold the action now, with the
//     stored limits. It refuses an exception that no manager meets.
//
// A policy that gives an error refuses its call, so it counts as a refusal.
// Both checks fail closed: with no answer, the save fails. A later change, for
// example of a grant or of a group, can still leave nobody. A break-glass
// account is outside the limits and can then delete the limit.
func (s *ConfigService) checkNoLockout(ctx context.Context, l AccessLimit, caller identity.Principal) error {
	names, err := s.engine.LimitNames(ctx, l.Policy)
	if err != nil {
		return fmt.Errorf("read the names of %s: %w", l.PolicyID(), err)
	}

	// The server evaluates a limit of a narrower scope for no action on the
	// installation, so such a text says something that never holds.
	if l.Scope.Level() != LevelInstallation &&
		slices.Contains(names.Actions, string(identity.ActionInstallationManageGates)) {
		return fmt.Errorf(
			"%w: only an access limit of the installation can name %s",
			ErrInvalid, identity.ActionInstallationManageGates,
		)
	}

	if err := s.checkPersons(ctx, l, names); err != nil {
		return err
	}

	return s.checkManagers(ctx, l, caller)
}

// checkPersons refuses l when l alone refuses a manage action of the gates to
// every person.
func (s *ConfigService) checkPersons(ctx context.Context, l AccessLimit, names LimitNames) error {
	calls := manageGatesCalls(l.Scope)

	for i := range calls {
		open, err := s.leavesAPerson(ctx, l, calls[i], names)
		if err != nil {
			return err
		}

		if !open {
			return fmt.Errorf(
				"%w: the access limit refuses %s to every person, so nobody could delete it: "+
					"name the actions that it forbids, or except a group with unless",
				ErrInvalid, calls[i].Action,
			)
		}
	}

	return nil
}

// checkManagers refuses l when no person who can manage the gates of its scope
// now could still do so.
func (s *ConfigService) checkManagers(ctx context.Context, l AccessLimit, caller identity.Principal) error {
	if l.Scope.Level() != LevelInstallation && l.Scope.Level() != LevelNamespace {
		return nil
	}

	// The first call is the one that deletes a limit of the scope.
	call := manageGatesCalls(l.Scope)[0]
	call.Principal = caller

	open, err := s.leavesAManager(ctx, l, call)
	if err != nil {
		return err
	}

	if !open {
		return fmt.Errorf(
			"%w: with the access limit, no person who holds %s could still use it, so nobody could delete the limit: "+
				"except a group with unless that has such a person",
			ErrInvalid, call.Action,
		)
	}

	return nil
}

// leavesAManager reports whether one of the managers can still do call when l
// is stored next to the other limits that hold for the object of call. It is
// true when there is no manager: l then takes the action from nobody.
func (s *ConfigService) leavesAManager(ctx context.Context, l AccessLimit, call AccessCall) (bool, error) {
	// Defense in depth: NewConfigService does not check this port, and a
	// service with no managers must refuse, not store.
	if s.managers == nil {
		return false, fmt.Errorf("%w: no check of who can delete an access limit is configured", ErrUnavailable)
	}

	limits, err := s.limitsWith(ctx, l)
	if err != nil {
		return false, err
	}

	found, open := false, false

	err = s.managers.EachManager(ctx, call.Principal, call.Action, call.Object, func(m Subject) (bool, error) {
		found = true

		passes, evalErr := s.anyPasses(ctx, limits, call, []Subject{m})
		open = open || passes

		return !open, evalErr
	})
	if err != nil {
		return false, fmt.Errorf("check who can delete %s: %w: %w", l.PolicyID(), ErrUnavailable, err)
	}

	return open || !found, nil
}

// limitsWith returns the limits that hold for the gates of the scope of l when
// l is stored: the stored ones of the installation and of the scope, with l in
// the place of the one that it replaces.
func (s *ConfigService) limitsWith(ctx context.Context, l AccessLimit) ([]AccessLimit, error) {
	scopes := []Scope{InstallationScope()}
	if l.Scope.Level() != LevelInstallation {
		scopes = append(scopes, l.Scope)
	}

	out := []AccessLimit{l}

	for _, scope := range scopes {
		stored, err := s.store.AccessLimits().List(ctx, scope)
		if err != nil {
			return nil, fmt.Errorf("read the access limits of %s: %w", scope, err)
		}

		for i := range stored {
			if stored[i].PolicyID() != l.PolicyID() {
				out = append(out, stored[i])
			}
		}
	}

	return out, nil
}

// manageGatesCalls returns the calls that manage the gates in the reach of a
// limit of scope. A limit of a collection or of a unit reaches none: the
// server checks each of these calls on the namespace.
func manageGatesCalls(scope Scope) []AccessCall {
	var none identity.Principal

	if scope.Level() == LevelInstallation {
		return []AccessCall{
			{Principal: none, Action: identity.ActionInstallationManageGates, Object: identity.ServerObject()},
			{
				Principal: none,
				Action:    identity.ActionNamespaceManageGates,
				Object:    identity.NamespaceObject(probePrincipal),
			},
		}
	}

	if scope.Level() == LevelNamespace {
		return []AccessCall{{
			Principal: none, Action: identity.ActionNamespaceManageGates,
			Object: identity.NamespaceObject(scope.Namespace()),
		}}
	}

	return nil
}

// leavesAPerson reports whether the limit l alone lets a person with a session
// do call.
func (s *ConfigService) leavesAPerson(
	ctx context.Context, l AccessLimit, call AccessCall, names LimitNames,
) (bool, error) {
	return s.anyPasses(ctx, []AccessLimit{l}, call, probes(names))
}

// probes returns the persons to ask about a limit alone. A person that the
// limit does not name is in no group, in every named group, in one of them,
// and in all but one. Each named principal is in no group and in every named
// group. The number of probes grows with the number of names, and not with its
// square.
func probes(names LimitNames) []Subject {
	// Two probes for the person that is not named, and two for each name.
	const each = 2

	out := make([]Subject, 0, each+each*len(names.Groups)+each*len(names.Principals))
	out = append(out, probe(probePrincipal, nil), probe(probePrincipal, names.Groups))

	for i := range names.Groups {
		out = append(out,
			probe(probePrincipal, names.Groups[i:i+1]),
			probe(probePrincipal, slices.Delete(slices.Clone(names.Groups), i, i+1)),
		)
	}

	for _, id := range names.Principals {
		out = append(out, probe(id, nil), probe(id, names.Groups))
	}

	return out
}

// probe returns a person with a session.
func probe(id string, groups []string) Subject {
	return Subject{
		ID: "", PrincipalID: id, GroupIDs: groups, Kind: PrincipalPerson, Credential: CredentialSession,
		AuthAt: time.Time{}, BreakGlassAccount: false, Job: nil,
	}
}

// anyPasses reports whether limits let one of persons do call right after a
// sign-in.
func (s *ConfigService) anyPasses(
	ctx context.Context, limits []AccessLimit, call AccessCall, persons []Subject,
) (bool, error) {
	set := PolicySet{Schema: Schema{Version: accessSchema(), PathSets: nil}, Policies: nil}
	for _, l := range limits {
		set.Policies = append(set.Policies, accessLimitPolicy(l))
	}

	requests := make([]Request, 0, len(persons))
	for i := range persons {
		requests = append(requests, Request{
			ID: strconv.Itoa(i), Principal: persons[i].PolicyPrincipal(), Groups: persons[i].GroupIDs,
			Action: string(call.Action), Resource: call.Object, Facts: nil,
			Access: &AccessFacts{
				Schema:         accessSchema(),
				Principal:      PrincipalFacts{Kind: persons[i].Kind, Credential: persons[i].Credential},
				AuthAgeSeconds: 0,
				Unit:           AccessUnitFacts{Collection: "", Labels: nil},
				Ref:            "", RefProtected: false, EventSource: "",
			},
		})
	}

	answers, err := s.engine.Evaluate(ctx, set, requests)
	if err != nil {
		return false, fmt.Errorf("evaluate the access limits: %w: %w", ErrUnavailable, err)
	}

	// Fail closed: an answer that is missing says nothing about its person.
	if len(answers) != len(requests) {
		return false, fmt.Errorf(
			"evaluate the access limits: %w: the engine gave %d answers for %d requests",
			ErrUnavailable, len(answers), len(requests),
		)
	}

	return slices.ContainsFunc(answers, func(a Answer) bool {
		return len(a.Matched) == 0 && len(a.Diagnostics) == 0
	}), nil
}
