package gate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
)

// checkApprovers returns a with each group and user name resolved to its ID,
// or an error that wraps ErrApprovers when no one could meet an
// approval that asks for count approvals from a. It checks that each group
// name is valid and names a group that exists, that each user names an enabled principal,
// and, when the unit owners are not an approver, that the people who can
// approve are at least count. An approver list that names no one means any
// holder of the approve action, so it has no upper bound to check.
//
// The result holds the current name of each group in Groups and its ID in
// GroupIDs, each group once. It drops caller-supplied GroupIDs and UserIDs.
// Only the directory determines the identity behind a name.
//
// The approvers who count are the persons that a names as users, the persons
// among the enabled members of the groups that a names, and the machines that a
// names by ID unless HumansOnly is set. A disabled principal cannot approve,
// so it does not count. A
// user name or a group never admits a service principal or a workload.
// A list with both a machine and a fresh window gives ErrInvalid before
// any directory read. A person in two groups counts twice, so the check
// refuses a count only when even this upper bound is below it.
// A group can get members later, but a count above its members now
// cannot be met now, and the error says how many people can approve.
//
// Defense in depth: ApprovalDefault.Validate and ApprovalRule.Validate check
// the shape of the lists and the count; this check does not rely on them, and
// they do not rely on it.
func (s *ConfigService) checkApprovers(
	ctx context.Context, requirement RequirementName, a Approvers, count int, fresh FreshAuth,
) (Approvers, error) {
	// Check only on save. A restored requirement can contain both fields,
	// and the matcher still has to read it and exclude the machine.
	if fresh.Set && len(a.MachineIDs) != 0 {
		return a, fmt.Errorf("%w: requirement %s cannot have both machineIds and freshAuthSeconds: "+
			"remove the window or give the machine its own requirement", ErrInvalid, requirement)
	}

	if err := checkUserNames(a.Users); err != nil {
		return a, err
	}

	groups, members, err := s.resolveGroups(ctx, a.Groups)
	if err != nil {
		return a, err
	}

	ids, named, err := s.resolveUsers(ctx, a.Users)
	if err != nil {
		return a, err
	}

	// Validate the machine IDs even when only a person can approve. In
	// that case the machines add no slots to the count.
	persons := len(named)
	if err := s.resolveMachines(ctx, a.MachineIDs, named); err != nil {
		return a, err
	}

	a.UserIDs = ids
	a.Groups, a.GroupIDs = make([]string, len(groups)), make([]string, len(groups))

	for i, g := range groups {
		a.Groups[i], a.GroupIDs[i] = g.Name, g.ID
	}

	people := int64(len(named)) + members
	if a.HumansOnly {
		people = int64(persons) + members
	}

	if a.Empty() || a.UnitOwners || int64(count) <= people {
		return a, nil
	}

	return a, &ApproversError{
		Reason: ApproversCountAbove, Count: int64(count), People: people,
		detail: fmt.Sprintf(
			"count %d is more than the number of people who can approve (%d): lower the count or add approvers",
			count, people,
		),
	}
}

// currentNames returns a with the current name of each group that GroupIDs
// names, so a rename of a group shows in the rule. A group that no longer
// exists keeps its stored name, and it counts no one. A group with no ID, from
// a rule saved before the IDs existed, keeps its stored name too.
func (s *ConfigService) currentNames(ctx context.Context, a Approvers) (Approvers, error) {
	if len(a.GroupIDs) != len(a.Groups) {
		return a, nil
	}

	names := slices.Clone(a.Groups)

	for i, id := range a.GroupIDs {
		ref, _, err := s.groups.GroupByID(ctx, id)

		switch {
		case errors.Is(err, ErrNotFound):
			continue
		case err != nil:
			return a, fmt.Errorf("read the group %q: %w", id, err)
		default:
		}

		names[i] = ref.Name
	}

	a.Groups = names

	return a, nil
}

// resolveMachines checks that each ID names a principal that can approve with
// an access token, and adds it to named, the set of the approvers by ID.
//
// Defense in depth: the job service checks the ID and the kind of a machine at
// the approval. This check stays so that a rule never holds a name or an ID
// that no one can use.
func (s *ConfigService) resolveMachines(
	ctx context.Context, ids []string, named map[string]struct{},
) error {
	for _, id := range ids {
		if s.users == nil {
			return fmt.Errorf("%w: no user directory", ErrUnavailable)
		}

		ref, err := s.users.ResolveMachine(ctx, id)

		switch {
		case errors.Is(err, ErrNotFound):
			return newApproversError(
				ApproversMachineMissing,
				"machineIds holds a value that is not the ID of an enabled "+
					"service principal or person: give the ID of the principal, not its name",
			)
		case err != nil:
			return fmt.Errorf("%w: resolve the machine: %w", ErrUnavailable, err)
		case ref.ID != id:
			// Defense in depth: the directory adapter refuses another ID too.
			// This check stays so that it does not rely on any UserResolver.
			return fmt.Errorf("%w: inconsistent machine identity", ErrUnavailable)
		default:
		}

		named[id] = struct{}{}
	}

	return nil
}

// resolveUsers preserves subject order, ignores caller IDs and returns the set
// of the persons by ID. Resolve a repeated subject only once so it cannot
// acquire two IDs during a concurrent change.
func (s *ConfigService) resolveUsers(ctx context.Context, names []string) ([]string, map[string]struct{}, error) {
	persons := make(map[string]struct{}, len(names))
	if len(names) == 0 {
		return nil, persons, nil
	}

	ids := make([]string, len(names))
	resolved := make(map[string]UserRef, len(names))

	for i, name := range names {
		ref, ok := resolved[name]
		if !ok {
			var err error
			ref, err = s.resolveUser(ctx, name)
			if err != nil {
				return nil, nil, err
			}

			resolved[name] = ref
		}

		ids[i] = ref.ID
		if ref.Person {
			persons[ref.ID] = struct{}{}
		}
	}

	return ids, persons, nil
}

// resolveUser refuses incomplete or mismatched directory answers before the
// rule or default reaches the store.
func (s *ConfigService) resolveUser(ctx context.Context, name string) (UserRef, error) {
	if s.users == nil {
		return UserRef{}, fmt.Errorf("%w: no user directory", ErrUnavailable)
	}

	ref, err := s.users.ResolveUser(ctx, name)

	switch {
	case errors.Is(err, ErrNotFound):
		return UserRef{}, newApproversError(ApproversUserMissing, "no enabled principal can approve as the named user")
	case err != nil:
		return UserRef{}, fmt.Errorf("%w: resolve the approver: %w", ErrUnavailable, err)
	case ref.Name != name || ref.ID == "":
		// Defense in depth: the directory adapter refuses a principal with no ID
		// or another subject too. This check stays so that it does not rely on
		// userDirectory or on any other UserResolver.
		return UserRef{}, fmt.Errorf("%w: inconsistent approver identity", ErrUnavailable)
	default:
		return ref, nil
	}
}

// ResolveGroups resolves each group name to the group with that name now, and
// returns the groups with their IDs, each group once (a name in another case
// is the same group). It returns an error that wraps ErrApprovers, with the
// reason ApproversGroupInvalid for a name that is not valid and
// ApproversGroupMissing for a group that does not exist. Every code that
// turns the group names of a rule or a policy into an enforced approver list
// calls it, so the enforcement matches a member by ID and never by name.
func ResolveGroups(ctx context.Context, dir GroupResolver, names []string) ([]GroupRef, error) {
	seen := make(map[string]struct{}, len(names))
	groups := make([]GroupRef, 0, len(names))

	for _, name := range names {
		ref, err := dir.ResolveGroup(ctx, name)

		switch {
		case errors.Is(err, ErrInvalid):
			return nil, newApproversError(ApproversGroupInvalid,
				fmt.Sprintf("the group name %q is not valid: use letters, digits, '-', '_' and '.'", name))
		case errors.Is(err, ErrNotFound):
			return nil, newApproversError(ApproversGroupMissing,
				fmt.Sprintf("the group %q does not exist: make the group first", name))
		case err != nil:
			return nil, fmt.Errorf("read the group %q: %w", name, err)
		default:
		}

		if _, again := seen[ref.ID]; again {
			continue
		}

		seen[ref.ID] = struct{}{}

		groups = append(groups, ref)
	}

	return groups, nil
}

// resolveGroups resolves the group names and returns the groups and the number
// of persons who are members of them now. It counts the members by the ID of the group, so a
// group that someone deleted and made again between the two reads is not
// counted.
func (s *ConfigService) resolveGroups(ctx context.Context, names []string) ([]GroupRef, int64, error) {
	resolved, err := ResolveGroups(ctx, s.groups, names)
	if err != nil {
		return nil, 0, err
	}

	groups := make([]GroupRef, 0, len(resolved))
	people := int64(0)

	for _, ref := range resolved {
		current, members, err := s.groups.GroupByID(ctx, ref.ID)

		switch {
		case errors.Is(err, ErrNotFound):
			return nil, 0, newApproversError(ApproversGroupMissing,
				fmt.Sprintf("the group %q does not exist: make the group first", ref.Name))
		case err != nil:
			return nil, 0, fmt.Errorf("read the group %q: %w", ref.ID, err)
		default:
		}

		groups = append(groups, current)

		people += members.Persons
	}

	return groups, people, nil
}

// checkUserNames checks the entire list before any directory read so that a
// malformed name cannot reveal whether an earlier user exists.
func checkUserNames(names []string) error {
	for _, name := range names {
		if err := checkUserName(name); err != nil {
			return err
		}
	}

	return nil
}

// checkUserName returns an error that wraps ErrApprovers for a user name
// that is not a name: one that is not UTF-8, one with a control, format or
// separator character, or one with white space at its start or its end. The
// name of a user from an identity provider can hold characters that an API
// subject cannot, so the check is not stricter.
func checkUserName(name string) error {
	if !utf8.ValidString(name) {
		// Defense in depth: Approvers.Validate refuses a name that is not
		// UTF-8 first. This check stays so that a new caller cannot skip it.
		return newApproversError(ApproversUserInvalid, "the user name is not UTF-8")
	}

	if strings.TrimSpace(name) != name {
		return newApproversError(ApproversUserInvalid,
			fmt.Sprintf("the user name %q starts or ends with white space", name))
	}

	// Defense in depth: the approval default and rule routes in
	// internal/api/server refuse a hidden character in an approver user name
	// before they call the store. This check does not rely on them, so that a
	// new caller of the domain cannot skip it.
	if r, found := ident.FirstHidden(name); found {
		return newApproversError(ApproversUserInvalid,
			fmt.Sprintf("the user name %q holds the control, format or separator character %U", name, r))
	}

	return nil
}
