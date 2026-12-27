package access_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

func TestProtectedMemberReach(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.accountAdministrator(t, "acct")
	f.installationService(t, "prn-ci", "ci")
	group := f.group(t, "operators", "ci")
	f.grant(t, group, access.RoleInstallationOperator, identity.ServerObject())
	ctx := t.Context()
	protected, err := access.Protected(ctx, f.reach(), group.ID)
	if err != nil || !protected {
		t.Fatalf("protected = %t, %v", protected, err)
	}
	reach, err := access.GroupTargetReachOf(ctx, f.reach(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id   string
		want bool
	}{{"prn-ci", true}, {"prn-acct", false}} {
		holder, err := access.ReachOf(ctx, f.reach(), tc.id)
		if err != nil {
			t.Fatal(err)
		}
		got, err := holder.Covers(ctx, reach)
		if err != nil || got != tc.want {
			t.Fatalf("cover for %s = %t, %v", tc.id, got, err)
		}
	}
}

// A namespace principal cannot join a group. Exercise the namespace edge
// directly in the walker, with a grant on the namespace itself.
func TestTokenIssuerReach(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"direct", false}, {"namespace", false}, {"chain", false}, {"downstream", false}, {"independent", true}, {"same group", true}, {"self", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.person(t, "issuer")
			issuer, action, obj := issuerCase(t, f, tc.name)
			ctx := t.Context()
			normal, err := access.ReachOf(ctx, f.reach(), issuer)
			if err != nil {
				t.Fatal(err)
			}
			if has, readErr := normal.Has(ctx, action, obj); readErr != nil || !has {
				t.Fatalf("ordinary reach = %t, %v", has, readErr)
			}
			holder, err := access.TokenIssuerReach(ctx, f.reach(), issuer, "prn-p")
			if err != nil {
				t.Fatal(err)
			}
			if has, readErr := holder.Has(ctx, action, obj); readErr != nil || has != tc.want {
				t.Fatalf("issuer reach = %t, %v, want %t", has, readErr, tc.want)
			}
		})
	}
}

func TestTokenIssuerRejectsInvalidRecipient(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, id := range []string{"", "bad/id"} {
		_, err := access.TokenIssuerReach(t.Context(), f.reach(), "prn-issuer", id)
		if !errors.Is(err, access.ErrInvalid) {
			t.Fatalf("recipient %q = %v", id, err)
		}
	}
}

func issuerCase(t *testing.T, f *fixture, name string) (string, identity.Action, identity.Object) {
	t.Helper()
	issuer := "prn-issuer"
	f.installationService(t, "prn-q", "q")
	f.installationService(t, "prn-r", "r")
	obj := identity.ServerObject()
	action := identity.ActionServerBackup
	if name == "namespace" {
		f.namespaceBot(t, "prn-p", "p", "acme")
		obj = identity.NamespaceObject("acme")
		action = identity.ActionUnitRead
		role := f.tokenRole(t, "namespace-tokens")
		f.grant(t, prn("issuer"), role.ID, obj)
		f.grant(t, prn("p"), access.RoleViewer, obj)
	} else {
		f.installationService(t, "prn-p", "p")
		grant := func(from, to string) {
			f.grant(t, prn(from), access.RoleTokenManager, identity.PrincipalObject("prn-"+to))
		}
		switch name {
		case "chain":
			grant("issuer", "q")
			grant("q", "p")
		default:
			grant("issuer", "p")
		}
		var members []string
		switch name {
		case "downstream":
			grant("p", "r")
			members = []string{"r"}
		case "independent":
			grant("issuer", "q")
			members = []string{"p", "q"}
		case "same group":
			members = []string{"p", "issuer"}
		case "self":
			issuer = "prn-p"
			members = []string{"p"}
		default:
			members = []string{"p"}
		}
		f.grant(t, f.group(t, "ops", members...), access.RoleInstallationOperator, obj)
	}
	return issuer, action, obj
}
