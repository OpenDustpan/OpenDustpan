package server

// Fail-closed checks of the agent list and the agent error codes.
//
// This file is an internal test, not a black-box _test package: each test
// sends hostile input to one unexported guard (agentPrincipalsOf,
// classifyPrincipal) alone. Through the HTTP handler, the stores always hold
// the agent record with its principal, because the connect writes both in
// one transaction and the restore refuses a record without its principal,
// and a grant read fails only on a broken store. So a black-box test cannot
// send a missing record or a failed grant read to the guard by itself.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestAgentPrincipalsOfFailsClosedWithoutTheAccessStore proves that the agent
// list answers an error and no row when the handler holds no access store,
// and that the error classifies as a server error and not as a success.
func TestAgentPrincipalsOfFailsClosedWithoutTheAccessStore(t *testing.T) {
	t.Parallel()

	h := new(Handler)

	res, err := h.agentPrincipalsOf(t.Context(), nil, principal.Page[principal.Principal]{
		Items: []principal.Principal{}, NextCursor: "", Total: 0,
	})
	if !errors.Is(err, errNoAccessStore) {
		t.Fatalf("agentPrincipalsOf without the access store = %v, want errNoAccessStore", err)
	}

	if res.body != nil || res.status != 0 {
		t.Fatalf("agentPrincipalsOf without the access store = %+v, want no row", res)
	}
}

var errGrantReadFailed = errors.New("the grants cannot be read")

// recordStore answers the read of the agent record and no other read.
type recordStore struct {
	principal.Store

	err error
}

func (s recordStore) GetAgentRecord(
	_ context.Context, id string,
) (principal.AgentRecord, []principal.AgentSponsor, error) {
	if s.err != nil {
		return principal.AgentRecord{}, nil, s.err
	}

	rec := principal.AgentRecord{PrincipalID: id, FallbackGroupID: "", CreatorID: "prn-sponsor", CreatedAt: time.Time{}}
	sponsor := principal.AgentSponsor{PrincipalID: id, SponsorID: "prn-sponsor", AddedBy: "", AddedAt: time.Time{}}

	return rec, []principal.AgentSponsor{sponsor}, nil
}

// noDirectory and noNamespaces are the ports that the access service needs
// to exist. The list of the agents reads neither of them.
type noDirectory struct{ access.Directory }

type noNamespaces struct{ access.Namespaces }

// grantStore answers the read of the grants of a subject and no other read.
type grantStore struct {
	access.Store

	err error
}

func (s grantStore) GrantsOf(context.Context, access.Subject) ([]access.Grant, error) {
	return nil, s.err
}

// agentListFixture returns a handler over the two stores and a page with one
// agent principal.
func agentListFixture(
	t *testing.T, records recordStore, grants grantStore,
) (*Handler, *principal.Service, principal.Page[principal.Principal]) {
	t.Helper()

	svc, err := principal.NewService(principal.Config{
		TempAdmins: nil, Store: records, Guard: principal.AdminOnlyGuard{}, GroupReach: nil,
		Namespaces: nil, Tokens: nil, Now: nil, NewID: nil,
	})
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}

	acc, err := access.NewService(access.ServiceConfig{
		Store: grants, Directory: noDirectory{Directory: nil}, Namespaces: noNamespaces{Namespaces: nil},
		Authorizer: new(access.Authorizer),
		Reach: access.ReachConfig{
			Grants: nil, Roles: nil, Callers: nil, Principals: nil, Collections: nil, Units: nil,
			Settings: access.FixedSettings(true),
			Now:      nil,
		},
		Now: nil, NewID: nil, BootstrapAdmins: nil, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("access service: %v", err)
	}

	h := new(Handler)
	h.access = acc

	page := principal.Page[principal.Principal]{
		Items: []principal.Principal{{
			CreatedAt: time.Time{}, UpdatedAt: time.Time{}, DisabledAt: time.Time{}, ID: "prn-agent",
			Subject: principal.AgentSubject, DisplayName: "", Kind: principal.KindAgent, Source: "",
			Namespace: "", GroupCount: 0, BreakGlass: false,
		}},
		NextCursor: "", Total: 1,
	}

	return h, svc, page
}

// TestAgentPrincipalsOfFailsClosedWithoutTheRecord proves that an agent
// principal with no agent record makes the list answer an error and no row.
// With the guard after the read of the record removed, the list answers the
// principal with no sponsors and no creator, and the test fails.
func TestAgentPrincipalsOfFailsClosedWithoutTheRecord(t *testing.T) {
	t.Parallel()

	h, svc, page := agentListFixture(
		t, recordStore{Store: nil, err: principal.ErrNotFound}, grantStore{Store: nil, err: nil},
	)

	res, err := h.agentPrincipalsOf(t.Context(), svc, page)
	if !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("agentPrincipalsOf of an agent without a record = %v, want ErrNotFound", err)
	}

	if res.body != nil || res.status != 0 {
		t.Fatalf("agentPrincipalsOf of an agent without a record = %+v, want no row", res)
	}
}

// TestAgentPrincipalsOfFailsClosedOnAFailedGrantRead proves that a failed read
// of the ceiling grants makes the list answer an error and no row. With the
// guard after the grant read removed, the list answers the row with no
// ceiling grants, and the test fails.
func TestAgentPrincipalsOfFailsClosedOnAFailedGrantRead(t *testing.T) {
	t.Parallel()

	h, svc, page := agentListFixture(
		t, recordStore{Store: nil, err: nil}, grantStore{Store: nil, err: errGrantReadFailed},
	)

	res, err := h.agentPrincipalsOf(t.Context(), svc, page)
	if !errors.Is(err, errGrantReadFailed) {
		t.Fatalf("agentPrincipalsOf with a failed grant read = %v, want the read error", err)
	}

	if res.body != nil || res.status != 0 {
		t.Fatalf("agentPrincipalsOf with a failed grant read = %+v, want no row", res)
	}
}

// TestClassifyPrincipalMapsTheAgentCodes proves that a refused sponsor list
// answers 400 agent.sponsor-invalid and the subject of the agent record for
// another kind answers 400 agent.subject-reserved, and not the general codes
// that the same errors also wrap.
func TestClassifyPrincipalMapsTheAgentCodes(t *testing.T) {
	t.Parallel()

	noSponsor := principal.ValidateAgentRecord(principal.AgentInput{
		Subject: principal.AgentSubject, Sponsors: nil, FallbackGroup: "", Creator: "prn-admin",
	})
	repeated := principal.ValidateAgentRecord(principal.AgentInput{
		Subject: principal.AgentSubject, Sponsors: []string{"prn-a", "prn-a"}, FallbackGroup: "", Creator: "prn-a",
	})

	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{name: "no sponsor", err: noSponsor, code: errcode.AgentSponsorInvalid},
		{name: "repeated sponsor", err: repeated, code: errcode.AgentSponsorInvalid},
		{
			name: "wrapped sponsor sentinel",
			err:  fmt.Errorf("connect: %w", principal.ErrAgentSponsorInvalid),
			code: errcode.AgentSponsorInvalid,
		},
		{name: "agent subject", err: principal.ValidateSubject(principal.AgentSubject), code: errcode.AgentSubjectReserved},
		{name: "admin subject", err: principal.ValidateSubject("admin"), code: errcode.PrincipalReservedSubject},
	} {
		got, ok := classifyPrincipal(tc.err)
		if !ok {
			t.Fatalf("classifyPrincipal of %s (%v) did not map the error", tc.name, tc.err)
		}

		if got.status != http.StatusBadRequest || got.code != tc.code {
			t.Errorf("classifyPrincipal of %s = %d %q, want 400 %q", tc.name, got.status, got.code, tc.code)
		}
	}
}
