package gate

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
)

// probePrincipal is the ID of a person that no limit names. It is not a
// stable ID that the server makes, so no record can hold it.
const probePrincipal = "lockout-probe"

// ErrNoLastingManager reports that only a temporary administrator can manage the
// gates.
var ErrNoLastingManager = errors.New("only a temporary administrator can manage the gates")

// errNoManagerSource reports a service with no managerSource.
var errNoManagerSource = errors.New("no check of who can delete an access limit is configured")

// managerSource gives the persons who can manage the gates.
type managerSource interface {
	// EachManager calls visit with the Subject of each person who can do
	// action on obj through a stored grant, with the credential of a session.
	// It leaves out a disabled person, a break-glass account, because the
	// access limits do not hold for it, and a temporary administrator, because
	// it cannot sign in again. When no person is left, it gives caller with its
	// own credential, unless caller is a break-glass account: a new
	// installation has only its bootstrap administrator. It returns
	// ErrNoLastingManager when caller is then a temporary administrator. It
	// stops when visit returns false or an error, and returns that error. It does not read the
	// access limits.
	EachManager(
		ctx context.Context, caller identity.Principal, action identity.Action, obj identity.Object,
		visit func(Subject) (bool, error),
	) error
}

// limitNames holds the stable IDs of the principals and the groups, and the
// actions, that the text of an access limit names.
type limitNames struct{ principals, groups, actions []string }

// namesOf returns what the text of l names.
func (s *ConfigService) namesOf(ctx context.Context, l AccessLimit) (limitNames, error) {
	principals, err := s.engine.LimitPrincipals(ctx, l.Policy)
	if err != nil {
		return limitNames{}, fmt.Errorf("principals: %w", err)
	}

	groups, err := s.engine.LimitGroups(ctx, l.Policy)
	if err != nil {
		return limitNames{}, fmt.Errorf("groups: %w", err)
	}

	actions, err := s.engine.LimitActions(ctx, l.Policy)
	if err != nil {
		return limitNames{}, fmt.Errorf("actions: %w", err)
	}

	return limitNames{principals: principals, groups: groups, actions: actions}, nil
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
//
// It returns the other limits that it read. The write stores l only while these
// are the stored ones, so two saves at the same time cannot leave nobody
// together.
func (s *ConfigService) checkNoLockout(
	ctx context.Context, l AccessLimit, caller identity.Principal,
) ([]ObjectRef, error) {
	names, err := s.namesOf(ctx, l)
	if err != nil {
		return nil, fmt.Errorf("read the names of %s: %w", l.PolicyID(), err)
	}

	// The server evaluates a limit of a narrower scope for no action on the
	// installation, so such a text says something that never holds.
	if l.Scope.Level() != LevelInstallation &&
		slices.Contains(names.actions, string(identity.ActionInstallationManageGates)) {
		return nil, fmt.Errorf(
			"%w: only an access limit of the installation can name %s",
			ErrInvalid, identity.ActionInstallationManageGates,
		)
	}

	if serverErr := s.checkHousekeepingNames(ctx, l, names); serverErr != nil {
		return nil, serverErr
	}

	if personErr := s.checkPersons(ctx, l, names); personErr != nil {
		return nil, personErr
	}

	limits, err := s.limitsWith(ctx, l)
	if err != nil {
		return nil, err
	}

	if managerErr := s.checkManagers(ctx, l, limits, caller); managerErr != nil {
		return nil, managerErr
	}

	others := make([]ObjectRef, 0, len(limits))
	for i := range limits[1:] {
		others = append(others, limits[1+i].Ref())
	}

	return others, nil
}

// housekeepingIDPrefix starts the ID of each housekeeping principal of the
// server.
const housekeepingIDPrefix = "prn-housekeeping-"

// checkHousekeepingNames refuses a limit that names a housekeeping principal of
// the server and not the credential kind of the server: such a limit would never
// hold for the principal that it names.
func (s *ConfigService) checkHousekeepingNames(ctx context.Context, l AccessLimit, names limitNames) error {
	housekeeping := slices.IndexFunc(names.principals, func(id string) bool {
		return strings.HasPrefix(strings.ToLower(id), housekeepingIDPrefix)
	})
	if housekeeping < 0 {
		return nil
	}

	named, err := s.engine.LimitNamesServer(ctx, l.Policy)
	if err != nil {
		return fmt.Errorf("read the credentials of %s: %w", l.PolicyID(), err)
	}

	if !named {
		return fmt.Errorf(
			"%w: the limit names the housekeeping principal %q, and a limit holds for the housekeeping of the server "+
				`only when it names the credential "server". To stop the principal, add `+
				`context.principal.credential == "server" to when. To leave it out, remove its name: `+
				`a limit without that credential does not hold for it`,
			ErrInvalid, names.principals[housekeeping],
		)
	}

	return nil
}

// checkPersons refuses l when l alone refuses a manage action of the gates to
// every person.
func (s *ConfigService) checkPersons(ctx context.Context, l AccessLimit, names limitNames) error {
	calls := manageGatesCalls(l.Scope)

	for i := range calls {
		open, err := s.leavesAPerson(ctx, l, calls[i], names)
		if err != nil {
			return err
		}

		if !open {
			return fmt.Errorf(
				"%w: the access limit refuses %s to each person that the server tries, with and without the "+
					"groups that it names, so it cannot show that somebody could delete the limit: name the actions that it forbids, or except a group with unless",
				ErrInvalid, calls[i].Action,
			)
		}
	}

	return nil
}

// checkManagers refuses l when no person who can manage the gates of its scope
// now could still do so with limits, which hold l.
func (s *ConfigService) checkManagers(
	ctx context.Context, l AccessLimit, limits []AccessLimit, caller identity.Principal,
) error {
	// A limit of a narrower scope takes no manage action, so it has no call.
	calls := manageGatesCalls(l.Scope)
	if len(calls) == 0 {
		return nil
	}

	// The first call is the one that deletes a limit of the scope.
	call := calls[0]
	call.Principal = caller

	asked, open, err := s.leavesAManager(ctx, limits, call)
	if errors.Is(err, ErrNoLastingManager) {
		return fmt.Errorf("%w: %w: give the role to a person first", ErrInvalid, ErrNoLastingManager)
	}

	if err != nil {
		return fmt.Errorf("check who can delete %s: %w: %w", l.PolicyID(), ErrUnavailable, err)
	}

	if !open {
		return fmt.Errorf(
			"%w: the server asked about %d persons who hold %s, at most %d, and with the access limit none of them "+
				"could still use it to delete the limit: except a group with unless that has such a person",
			ErrInvalid, asked, call.Action, maxManagers,
		)
	}

	return nil
}

// maxManagers is the most persons that one save asks about. Each one costs
// reads and an evaluation, so the walk needs an end. With none that passes up
// to there, the save fails.
const maxManagers = 500

// leavesAManager reports whether one of the managers can still do call under
// limits, and about how many it asked. It is true when there is no manager: the
// limits then take the action from nobody.
func (s *ConfigService) leavesAManager(
	ctx context.Context, limits []AccessLimit, call AccessCall,
) (int, bool, error) {
	// Defense in depth: NewConfigService does not check this port, and a
	// service with no managers must refuse, not store.
	if s.managers == nil {
		return 0, false, errNoManagerSource
	}

	found, open := 0, false

	err := s.managers.EachManager(ctx, call.Principal, call.Action, call.Object, func(m Subject) (bool, error) {
		found++

		passes, evalErr := s.anyPasses(ctx, limits, call, []Subject{m})
		open = open || passes

		return !open && found < maxManagers, evalErr
	})
	if err != nil {
		return found, false, fmt.Errorf("ask about each manager: %w", err)
	}

	return found, open || found == 0, nil
}

// limitsWith returns the limits that hold for the gates of the scope of l when
// l is stored: the stored ones of the installation and of the scope, with l in
// the place of the one that it replaces. l is the first one.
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
	ctx context.Context, l AccessLimit, call AccessCall, names limitNames,
) (bool, error) {
	return s.anyPasses(ctx, []AccessLimit{l}, call, probes(names))
}

// probes returns the persons to ask about a limit alone. A person that the
// limit does not name is in no group, in every named group, in one of them,
// and in all but one. Each named principal is in no group and in every named
// group. The number of probes grows with the number of names, and not with its
// square.
func probes(names limitNames) []Subject {
	// Two probes for the person that is not named, and two for each name.
	const each = 2

	out := make([]Subject, 0, each+each*len(names.groups)+each*len(names.principals))
	out = append(out, probe(probePrincipal, nil), probe(probePrincipal, names.groups))

	for i := range names.groups {
		out = append(out,
			probe(probePrincipal, names.groups[i:i+1]),
			probe(probePrincipal, slices.Delete(slices.Clone(names.groups), i, i+1)),
		)
	}

	for _, id := range names.principals {
		out = append(out, probe(id, nil), probe(id, names.groups))
	}

	return out
}

// probe returns a person with a session.
func probe(id string, groups []string) Subject {
	return Subject{
		ID: "", PrincipalID: id, GroupIDs: groups, Kind: PrincipalPerson, Credential: CredentialSession,
		AuthAt: time.Time{}, BreakGlassAccount: false, Housekeeping: false, Job: nil,
	}
}

// freshSignInSeconds is the longest age of a sign-in at which a person must
// pass. The age of a real call is rarely 0, so a limit that lets only a new
// sign-in pass must leave time for the delete.
const freshSignInSeconds = 300

// wholeNumbers finds the numbers in the text of a policy.
var wholeNumbers = regexp.MustCompile(`\d+`)

// probeAges returns the ages of a sign-in, in seconds, at which a person must
// pass limits: right after it, freshSignInSeconds later, and next to each number
// of the policies between them. A direct comparison of the age with a number
// changes its answer only there. A policy that calculates with the age can pass
// at each of these ages and refuse the others.
func probeAges(limits []AccessLimit) []int64 {
	ages := []int64{0, freshSignInSeconds}

	for i := range limits {
		for _, text := range wholeNumbers.FindAllString(limits[i].Policy, -1) {
			n, err := strconv.ParseInt(text, 10, 64)
			if err != nil || n > freshSignInSeconds {
				continue
			}

			ages = append(ages, max(n-1, 0), n, min(n+1, freshSignInSeconds))
		}
	}

	slices.Sort(ages)

	return slices.Compact(ages)
}

// agesOf returns the ages to ask about for person. Only a session has a time of
// the sign-in: each other credential has the age that authAge gives it, so a
// limit on a recent sign-in refuses it.
func agesOf(person *Subject, session []int64) []int64 {
	if person.Credential != CredentialSession {
		return []int64{unknownAuthAgeSeconds}
	}

	return session
}

// anyPasses reports whether limits let one of persons do call at each age of
// agesOf.
func (s *ConfigService) anyPasses(
	ctx context.Context, limits []AccessLimit, call AccessCall, persons []Subject,
) (bool, error) {
	set := PolicySet{Schema: Schema{Version: accessSchema(), PathSets: nil}, Policies: nil}
	for i := range limits {
		set.Policies = append(set.Policies, accessLimitPolicy(limits[i]))
	}

	session := probeAges(limits)
	requests := make([]Request, 0, len(persons)*len(session))
	// owners holds the index of the person of each request.
	owners := make([]int, 0, len(persons)*len(session))

	for i := range persons {
		person := &persons[i]

		for _, age := range agesOf(person, session) {
			owners = append(owners, i)
			requests = append(requests, Request{
				ID: strconv.Itoa(len(requests)), Principal: person.PolicyPrincipal(), Groups: person.GroupIDs,
				Action: string(call.Action), Resource: call.Object, Facts: nil,
				Access: &AccessFacts{
					Schema:         accessSchema(),
					Principal:      PrincipalFacts{Kind: person.Kind, Credential: person.Credential},
					AuthAgeSeconds: age,
					Unit:           AccessUnitFacts{Collection: "", Labels: nil},
					Ref:            "", RefProtected: false, EventSource: "",
				},
			})
		}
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

	refused := make([]bool, len(persons))
	for i := range answers {
		if len(answers[i].Matched) != 0 || len(answers[i].Diagnostics) != 0 {
			refused[owners[i]] = true
		}
	}

	return slices.Contains(refused, false), nil
}
