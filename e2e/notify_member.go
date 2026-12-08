//go:build e2e

package e2e

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// memberStore is what SeedMember needs of the store of the in-process server:
// every SQL adapter serves these ports from one database.
type memberStore interface {
	principal.Store
	access.Store
	access.Directory
	access.Namespaces
	access.Callers
	access.PrincipalNamespaces
	access.Units
}

// MemberPrincipalID is the stable ID of the stored person of SeedMember, the creator
// of the subscriptions that the member writes. It
// differs from MemberSubject, so a test that confuses the two fails.
const MemberPrincipalID = "prn-e2e-member-id"

// SeedMember stores the person MemberSubject as a principal record, gives it
// the role in the namespace ns, and returns its access token. The grant is a
// direct store write: the installation API takes a grant only with a fresh
// sign-in, and a server that runs the worker has no sign-in in these tests.
// Only the in-process server takes it. The subject is what the member token
// signs in as, and the stable ID of the record is what a subscription keeps.
func (e *Env) SeedMember(ctx context.Context, tb testing.TB, ns namespace.Name, role string) string {
	tb.Helper()

	token, ok := e.MemberToken()
	if !ok || e.inprocess == nil {
		tb.Skip("the member token exists in the in-process server only")
	}

	st, ok := e.inprocess.(memberStore)
	if !ok {
		tb.Fatalf("the store of the in-process server is %T, want the ports of a member", e.inprocess)
	}

	at := time.Now().UTC().Truncate(time.Millisecond)

	err := st.CreatePrincipal(ctx, principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: MemberPrincipalID, Subject: MemberSubject,
		DisplayName: MemberSubject, Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "",
		GroupCount: 0, BreakGlass: false,
	}, storetest.ServerChange(at, "principal:"+MemberPrincipalID))
	if err != nil {
		tb.Fatalf("store the member: %v", err)
	}

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now: nil, Store: st, Callers: st, Collections: nil, Units: st, Principals: st,
	})
	if err != nil {
		tb.Fatalf("authorizer of the member grant: %v", err)
	}

	svc, err := access.NewService(access.ServiceConfig{
		Store: st, Directory: st, Namespaces: st, Authorizer: authz,
		Reach: access.ReachConfig{
			Grants: st, Roles: st, Callers: st, Principals: st, Collections: nil, Units: st, Settings: nil,
			Now: nil,
		},
		Now: nil, NewID: nil, BootstrapAdmins: nil, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		tb.Fatalf("access service of the member grant: %v", err)
	}

	granter := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Subject: "e2e-member-seed",
		DisplayName: "", Admin: true, TokenID: "", TokenExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: "", JobID: "",
	}

	entry := audit.Entry{
		At: at, Namespace: ns, Subject: granter.Subject, IDPSubject: "", TokenID: "", Action: "grant:create",
		Object: identity.NamespaceObject(ns).String(), Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: sweepSeedIP, UserAgent: "e2e-member-seed", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: audit.PrincipalKindPerson, JobID: "", Reason: "", Origin: nil,
	}

	_, err = svc.Grant(ctx, entry, granter, access.GrantInput{
		ExpiresAt: nil, Object: identity.NamespaceObject(ns), Role: role,
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: MemberPrincipalID},
	})
	if err != nil {
		tb.Fatalf("grant %s on %s to the member: %v", role, ns, err)
	}

	return token
}
