//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// ClaimGroup is one group that SeedClaimGroups stores. The group has the name
// Name, and a mapping from the directory group of the same name at the
// provider.
type ClaimGroup struct {
	Name string
	// Closed closes the group to the identity provider.
	Closed bool
	// Role is the built-in role that the group gets on the installation. It is
	// empty for a group with no grant. The role decides whether the group is
	// protected, so that the identity provider may not add a person to it.
	Role string
}

// claimGroupStore is the part of a store that SeedClaimGroups writes.
type claimGroupStore interface {
	CreateGroup(ctx context.Context, g principal.Group, e audit.Entry) error
	PutGroupMapping(ctx context.Context, m principal.GroupMapping, e audit.Entry) error
	CreateGrant(ctx context.Context, g access.Grant, f namespace.Fence, e audit.Entry, check access.GrantCheck) error
}

// SeedClaimGroups stores the groups, a mapping of each to the directory group
// of its name at the LDAP provider provider, and the close or the
// grant that the group asks for. The mapping has the source ldap, so a
// sign-in adds a membership only when it applies the groups with that
// source. No route writes a mapping, so this is a direct store write. It
// returns the group IDs by name.
func (e *Env) SeedClaimGroups(
	ctx context.Context, tb testing.TB, provider string, groups []ClaimGroup,
) map[string]string {
	tb.Helper()

	ids := make(map[string]string, len(groups))

	e.withStore(ctx, tb, func(st namespace.Store) error {
		store, ok := st.(claimGroupStore)
		if !ok {
			return fmt.Errorf("%w: %T", errNoClaimGroupStore, st)
		}

		at := time.Now().UTC().Truncate(time.Second)

		for _, cg := range groups {
			id, err := seedClaimGroup(ctx, store, provider, cg, at)
			if err != nil {
				return err
			}

			ids[cg.Name] = id
		}

		return nil
	})

	return ids
}

var (
	errNoClaimGroupStore  = errors.New("the store keeps no group mappings")
	errNoClaimMemberStore = errors.New("the store keeps no memberships")
)

// seedClaimGroup stores one group of SeedClaimGroups and returns its ID.
func seedClaimGroup(
	ctx context.Context, st claimGroupStore, provider string, cg ClaimGroup, at time.Time,
) (string, error) {
	id := "grp-" + strings.ReplaceAll(cg.Name, "-", "")
	g := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: id, Name: cg.Name, Description: "", Source: principal.SourceLocal,
		MemberCount: 0, ClosedToIdentityProvider: cg.Closed,
	}

	if err := st.CreateGroup(ctx, g, storetest.ServerChange(at, "group:"+id)); err != nil {
		return "", fmt.Errorf("create group %s: %w", cg.Name, err)
	}

	mapping := principal.GroupMapping{
		CreatedAt: at, Source: principal.MembershipSourceLDAP, SourceID: provider, ClaimValue: cg.Name, GroupID: id,
		CreatedBy: Subject,
	}

	if err := st.PutGroupMapping(ctx, mapping, storetest.ServerChange(at, "group-mapping:"+id)); err != nil {
		return "", fmt.Errorf("map group %s: %w", cg.Name, err)
	}

	if cg.Role == "" {
		return id, nil
	}

	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-claim-" + id,
		Role: cg.Role, CreatedBy: Subject,
		Subject: access.Subject{Kind: access.SubjectGroup, ID: id},
	}

	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}
	if err := st.CreateGrant(ctx, grant, fence, storetest.ServerChange(at, "grant:"+grant.ID), nil); err != nil {
		return "", fmt.Errorf("grant the role %s to group %s: %w", cg.Role, cg.Name, err)
	}

	return id, nil
}

// claimMemberStore is the part of a store that GroupNamesOfSubject reads.
type claimMemberStore interface {
	GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error)
	ListGroupsOf(ctx context.Context, id string, q principal.Query) ([]principal.Group, int64, error)
}

// PrincipalIDOfSubject returns the ID of the person with the sign-in subject.
func (e *Env) PrincipalIDOfSubject(ctx context.Context, tb testing.TB, subject string) string {
	tb.Helper()

	var id string

	e.withStore(ctx, tb, func(st namespace.Store) error {
		store, ok := st.(claimMemberStore)
		if !ok {
			return fmt.Errorf("%w: %T", errNoClaimMemberStore, st)
		}

		person, err := store.GetPrincipalBySubject(ctx, subject)
		if err != nil {
			return fmt.Errorf("read the person %s: %w", subject, err)
		}

		id = person.ID

		return nil
	})

	return id
}

// GroupNamesOfSubject returns the names of the groups that the person with
// the sign-in subject belongs to, in the order of the store.
func (e *Env) GroupNamesOfSubject(ctx context.Context, tb testing.TB, subject string) []string {
	tb.Helper()

	var names []string

	e.withStore(ctx, tb, func(st namespace.Store) error {
		store, ok := st.(claimMemberStore)
		if !ok {
			return fmt.Errorf("%w: %T", errNoClaimMemberStore, st)
		}

		person, err := store.GetPrincipalBySubject(ctx, subject)
		if err != nil {
			return fmt.Errorf("read the person %s: %w", subject, err)
		}

		groups, _, err := store.ListGroupsOf(
			ctx,
			person.ID,
			principal.Query{After: "", Low: "", High: "", Limit: principal.MaxLimit, InstallationOnly: false},
		)
		if err != nil {
			return fmt.Errorf("list the groups of %s: %w", subject, err)
		}

		for i := range groups {
			names = append(names, groups[i].Name)
		}

		return nil
	})

	return names
}
