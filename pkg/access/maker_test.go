package access_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestCanActAs sends each kind of maker to the decision of the act-as path:
// a path through a direct grant, through a group, on the installation and
// as a bootstrap admin holds; no grant, a grant of another principal, an
// ended membership, a disabled maker, a maker that is not a principal, an
// empty maker and a principal ID that does not parse hold none.
func TestCanActAs(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.installationService(t, "prn-ci", "ci-deploy")
	f.installationService(t, "prn-other", "other-bot")

	for _, subject := range []string{"tina", "gina", "olga", "nora", "dora", "lena"} {
		f.person(t, subject)
	}

	ci, err := identity.ParsePrincipalObject("prn-ci")
	if err != nil {
		t.Fatalf("parse the principal object: %v", err)
	}

	other, err := identity.ParsePrincipalObject("prn-other")
	if err != nil {
		t.Fatalf("parse the principal object: %v", err)
	}

	f.grant(t, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-tina"}, access.RoleTokenManager, ci)
	f.grant(t, f.group(t, "deployers", "gina"), access.RoleTokenManager, ci)
	f.grant(t, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-olga"}, access.RoleTokenManager,
		identity.ServerObject())
	f.grant(t, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-nora"}, access.RoleTokenManager, other)
	f.grant(t, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-dora"}, access.RoleTokenManager, ci)
	f.grant(t, f.group(t, "former", "lena"), access.RoleTokenManager, ci)

	disableErr := f.store.DisablePrincipal(t.Context(), "prn-dora",
		storetest.ServerChange(time.Unix(1, 0), "principal:prn-dora"))
	if disableErr != nil {
		t.Fatalf("disable dora: %v", disableErr)
	}

	removeErr := f.store.RemoveMember(t.Context(), "grp-former", "prn-lena",
		storetest.ServerChange(time.Unix(1, 0), "group:grp-former"))
	if removeErr != nil {
		t.Fatalf("remove lena: %v", removeErr)
	}

	tests := []struct {
		name        string
		maker       access.Maker
		principalID string
		want        bool
	}{
		{"a direct grant on the principal", access.Maker{ID: "prn-tina", Subject: "tina"}, "prn-ci", true},
		{"a grant to a group of the maker", access.Maker{ID: "prn-gina", Subject: "gina"}, "prn-ci", true},
		{"a grant on the installation", access.Maker{ID: "prn-olga", Subject: "olga"}, "prn-ci", true},
		{"a bootstrap admin", access.Maker{ID: "", Subject: "admin"}, "prn-ci", true},
		{"a grant on another principal", access.Maker{ID: "prn-nora", Subject: "nora"}, "prn-ci", false},
		{"a disabled maker", access.Maker{ID: "prn-dora", Subject: "dora"}, "prn-ci", false},
		{"an ended membership", access.Maker{ID: "prn-lena", Subject: "lena"}, "prn-ci", false},
		{"a maker that is not a principal", access.Maker{ID: "prn-ghost", Subject: "ghost"}, "prn-ci", false},
		{"an empty maker", access.Maker{ID: "", Subject: ""}, "prn-ci", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, gotErr := f.svc.CanActAs(t.Context(), tc.maker, tc.principalID)
			if gotErr != nil {
				t.Fatalf("CanActAs(%+v, %q): %v", tc.maker, tc.principalID, gotErr)
			}

			if got != tc.want {
				t.Fatalf("CanActAs(%+v, %q) = %t, want %t", tc.maker, tc.principalID, got, tc.want)
			}
		})
	}

	// A principal ID that does not parse cannot be decided: the caller keeps
	// the token and refuses its use.
	got, err := f.svc.CanActAs(t.Context(), access.Maker{ID: "prn-tina", Subject: "tina"}, "../prn-ci")
	if got || !errors.Is(err, access.ErrInvalid) {
		t.Fatalf("CanActAs with a bad principal ID = %t, %v; want false and ErrInvalid", got, err)
	}
}

// TestCanActAsIgnoresAPrincipalMadeAgainWithTheSubject removes the maker and
// makes a principal with the same subject, with the act-as right. The new
// principal has a new ID, so it is not the maker of the old token: the old
// maker has no path, and the new principal has its own.
func TestCanActAsIgnoresAPrincipalMadeAgainWithTheSubject(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.installationService(t, "prn-ci", "ci-deploy")
	f.person(t, "mara")

	ci, err := identity.ParsePrincipalObject("prn-ci")
	if err != nil {
		t.Fatalf("parse the principal object: %v", err)
	}

	f.grant(t, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-mara"}, access.RoleTokenManager, ci)

	old := access.Maker{ID: "prn-mara", Subject: "mara"}

	if got, canErr := f.svc.CanActAs(t.Context(), old, "prn-ci"); canErr != nil || !got {
		t.Fatalf("CanActAs of the maker before the removal = %t, %v; want true", got, canErr)
	}

	deleteErr := f.store.DeletePrincipal(t.Context(), "prn-mara",
		storetest.ServerChange(time.Unix(1, 0), "principal:prn-mara"))
	if deleteErr != nil {
		t.Fatalf("delete the maker: %v", deleteErr)
	}

	f.installationService(t, "prn-mara-again", "mara")
	f.grant(t, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-mara-again"}, access.RoleTokenManager, ci)

	if got, canErr := f.svc.CanActAs(t.Context(), old, "prn-ci"); canErr != nil || got {
		t.Fatalf("CanActAs of the removed maker = %t, %v; want false", got, canErr)
	}

	again := access.Maker{ID: "prn-mara-again", Subject: "mara"}

	if got, canErr := f.svc.CanActAs(t.Context(), again, "prn-ci"); canErr != nil || !got {
		t.Fatalf("CanActAs of the new principal = %t, %v; want true", got, canErr)
	}

	// A maker with no ID has no path through a subject of a principal: only a
	// bootstrap subject holds one.
	got, canErr := f.svc.CanActAs(t.Context(), access.Maker{ID: "", Subject: "mara"}, "prn-ci")
	if canErr != nil || got {
		t.Fatalf("CanActAs of a maker with no ID = %t, %v; want false", got, canErr)
	}
}
