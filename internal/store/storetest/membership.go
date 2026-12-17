// Package storetest shares test fixtures between the SQL stores.
package storetest

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// CreateGroupWithMember creates a local group and verifies its active member.
func CreateGroupWithMember(ctx context.Context, s principal.Store, name, subject string) (string, error) {
	p, err := s.GetPrincipalBySubject(ctx, subject)
	if err != nil {
		return "", fmt.Errorf("get member: %w", err)
	}

	at := time.Now().UTC()
	g := principal.Group{
		ID: ident.NewID("grp-"), Name: name, Source: principal.SourceLocal, CreatedAt: at, UpdatedAt: at,
		Description: "", MemberCount: 0, ClosedToIdentityProvider: false,
	}

	if err = s.CreateGroup(ctx, g, storetest.ServerChange(at, principal.GroupRef(g.ID))); err != nil {
		return "", fmt.Errorf("create group: %w", err)
	}

	m := principal.Membership{
		AddedAt: at, SuspendedAt: time.Time{}, GroupID: g.ID, PrincipalID: p.ID,
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}
	allow := func(context.Context, principal.GroupReads) error { return nil }
	entry := storetest.ServerChange(at, principal.MemberRef(g.ID, p.ID))

	if err = s.AddMember(ctx, m, entry, allow, nil); err != nil {
		return "", fmt.Errorf("add member: %w", err)
	}

	active, err := s.IsActiveMemberOfAny(ctx, p.ID, []string{g.ID})
	if err != nil {
		return "", fmt.Errorf("check added member: %w", err)
	}

	if !active {
		return "", fmt.Errorf("%w: new membership is inactive", principal.ErrInvalid)
	}

	return g.ID, nil
}

// RemoveGroupMember ends the membership and verifies that it no longer counts.
func RemoveGroupMember(ctx context.Context, s principal.Store, groupID, subject string) error {
	p, err := s.GetPrincipalBySubject(ctx, subject)
	if err != nil {
		return fmt.Errorf("get member: %w", err)
	}

	entry := storetest.ServerChange(time.Now().UTC(), principal.MemberRef(groupID, p.ID))
	if err = s.RemoveMember(ctx, groupID, p.ID, entry); err != nil {
		return fmt.Errorf("remove member: %w", err)
	}

	active, err := s.IsActiveMemberOfAny(ctx, p.ID, []string{groupID})
	if err != nil {
		return fmt.Errorf("check removed member: %w", err)
	}

	if active {
		return fmt.Errorf("%w: removed membership is active", principal.ErrInvalid)
	}

	return nil
}
