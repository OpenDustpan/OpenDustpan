package principal_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// memberAddSpy counts each membership write that reaches the store, so a
// test proves that the service refuses the agent before the store does.
type memberAddSpy struct {
	principal.Store

	adds atomic.Int32
}

func (s *memberAddSpy) AddMember(
	ctx context.Context, m principal.Membership, e audit.Entry, check principal.MemberCheck, more principal.MemberAudit,
) error {
	s.adds.Add(1)

	return s.Store.AddMember(ctx, m, e, check, more)
}

// adminCaller is the administrator that changes the membership.
func adminCaller() identity.Principal {
	return identity.Principal{
		TemporaryAdministrator: false,
		TemporaryExpiresAt:     time.Time{},
		Subject:                "tester", DisplayName: "", Admin: true, TokenID: "", TokenExpiresAt: time.Time{},
		Kind:       "",
		Credential: "",
		JobID:      "",
	}
}

// TestAgentCannotJoinAGroupOrHoldAProtectedRole proves that the member add
// refuses a principal of the kind agent: Dusty acts for a person and holds
// no membership of its own.
func TestAgentCannotJoinAGroupOrHoldAProtectedRole(t *testing.T) {
	t.Parallel()

	spy := &memberAddSpy{Store: openStore(t), adds: atomic.Int32{}}

	svc, err := principal.NewService(principal.Config{
		TempAdmins: nil,
		Store:      spy,
		Guard:      principal.AdminOnlyGuard{},
		Namespaces: nil,
		Tokens:     nil,
		GroupReach: nil,
		Now:        nil,
		NewID:      nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	ctx := t.Context()

	sponsor, err := svc.CreatePrincipal(ctx, testEntry(), principal.Input{
		Subject: "sponsor@example.com", DisplayName: "", Kind: principal.KindPerson,
	})
	if err != nil {
		t.Fatalf("create the sponsor: %v", err)
	}

	group, err := svc.CreateGroup(ctx, testEntry(), principal.GroupInput{Name: "ops", Description: ""})
	if err != nil {
		t.Fatalf("create the group: %v", err)
	}

	dusty, err := svc.CreateAgent(ctx, testEntry(), principal.AgentInput{
		Subject: "dusty", Sponsors: []string{sponsor.ID}, FallbackGroup: "", Creator: sponsor.ID,
	})
	if err != nil {
		t.Fatalf("create the agent: %v", err)
	}

	caller := adminCaller()

	_, addErr := svc.AddMember(ctx, testEntry(), caller, group.ID, dusty.ID)
	if !errors.Is(addErr, principal.ErrInvalid) {
		t.Fatalf("add the agent to the group = %v, want ErrInvalid", addErr)
	}

	if n := spy.adds.Load(); n != 0 {
		t.Fatalf("member writes = %d, want 0: the service refuses the agent by itself", n)
	}

	page, err := svc.ListMembers(ctx, group.ID, principal.PageRequest{Prefix: "", Cursor: "", Limit: 0})
	if err != nil {
		t.Fatalf("list the members: %v", err)
	}

	if len(page.Items) != 0 || page.Total != 0 {
		t.Fatalf("members after a refused add = %+v, want none", page)
	}
}
