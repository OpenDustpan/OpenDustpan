package principal_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/principal"
)

func TestValidateName(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		want error
		name string
	}{
		{name: "ci-deploy", want: nil},
		{name: "0", want: nil},
		{name: "ci.deploy_1@acme+prod", want: nil},
		{name: strings.Repeat("a", 128), want: nil},
		{name: "", want: principal.ErrInvalid},
		{name: strings.Repeat("a", 129), want: principal.ErrInvalid},
		{name: "-ci", want: principal.ErrInvalid},
		{name: ".ci", want: principal.ErrInvalid},
		{name: "ci deploy", want: principal.ErrInvalid},
		{name: "ci/deploy", want: principal.ErrInvalid},
		{name: "../acme", want: principal.ErrInvalid},
		{name: "ci\n", want: principal.ErrInvalid},
		{name: "ci\x00", want: principal.ErrInvalid},
		{name: "ci\u200bdeploy", want: principal.ErrInvalid},
		{name: "c\u0456", want: principal.ErrInvalid},
		{name: "ci\xff", want: principal.ErrInvalid},
		{name: principal.NamespaceSubjectPrefix + "prn-1", want: principal.ErrInvalid},
		{name: "housekeeping:token-sweep", want: principal.ErrInvalid},
		{name: "dev:alice", want: principal.ErrInvalid},
		{name: "principal:prn-1", want: principal.ErrInvalid},
		{name: "admin", want: principal.ErrReservedSubject},
		{name: "admin-2", want: principal.ErrReservedSubject},
	} {
		if err := principal.ValidateName(tc.name); !errors.Is(err, tc.want) {
			t.Errorf("ValidateName(%q) = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// TestNamespaceSubjectIsReserved sends the subject of an existing service
// principal of a namespace to each way that names a principal of the
// installation. No way makes or finds a principal with it, in any letter case.
func TestNamespaceSubjectIsReserved(t *testing.T) {
	t.Parallel()

	svc, st := openPrincipalService(t, nil)
	putNamespacePrincipal(t, st, "prn-existing")

	ctx := t.Context()

	for _, subject := range []string{
		"namespace-principal:prn-existing",
		"Namespace-Principal:prn-existing",
		"NAMESPACE-PRINCIPAL:prn-existing",
		"namespace-principal:prn-other",
		"namespace-principal:",
	} {
		if err := principal.ValidateSubject(subject); !errors.Is(err, principal.ErrReservedSubject) {
			t.Errorf("ValidateSubject(%q) = %v, want ErrReservedSubject", subject, err)
		}

		for _, kind := range []principal.Kind{principal.KindPerson, principal.KindService, principal.KindWorkload} {
			_, err := svc.CreatePrincipal(ctx, testEntry(),
				principal.Input{Subject: subject, DisplayName: "", Kind: kind})
			if !errors.Is(err, principal.ErrReservedSubject) {
				t.Errorf("create the %s %q = %v, want ErrReservedSubject", kind, subject, err)
			}
		}

		for _, create := range []bool{false, true} {
			_, made, err := svc.SignInPrincipal(ctx, testEntry(), signIn(subject, create))
			if made || !errors.Is(err, principal.ErrReservedSubject) {
				t.Errorf("sign in as %q with create %t = made %t, %v; want ErrReservedSubject",
					subject, create, made, err)
			}
		}
	}
}

// TestValidateChecksANamespaceSubject sends rows straight to Validate, as a
// restore or another version could store them. Each case breaks one rule.
func TestValidateChecksANamespaceSubject(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)
	good := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-1",
		Subject: "namespace-principal:prn-1", DisplayName: "d", Kind: principal.KindService,
		Source: principal.SourceLocal, Namespace: "acme", GroupCount: 0, BreakGlass: false,
	}.WithStoredName("ci-deploy")

	if err := good.Validate(); err != nil {
		t.Fatalf("a valid row = %v", err)
	}

	for name, change := range map[string]func(*principal.Principal){
		"the subject of another ID": func(p *principal.Principal) { p.Subject = "namespace-principal:prn-2" },
		"a chosen subject":          func(p *principal.Principal) { p.Subject = "ci-deploy" },
		"an ID of another form": func(p *principal.Principal) {
			p.ID, p.Subject = "ci/deploy", "namespace-principal:ci/deploy"
		},
		"a source of a provider": func(p *principal.Principal) { p.Source = principal.SourceOIDC },
		"no name":                func(p *principal.Principal) { *p = p.WithStoredName("") },
		"a hostile name":         func(p *principal.Principal) { *p = p.WithStoredName("admin\n\u202e/x") },
		"a person with a name": func(p *principal.Principal) {
			p.Kind, p.Subject = principal.KindPerson, "alice"
		},
		"a service of the installation with a name": func(p *principal.Principal) {
			p.Namespace, p.Subject = "", "ci-deploy"
		},
	} {
		p := good
		change(&p)

		if err := p.Validate(); err == nil {
			t.Errorf("%s: Validate accepts %+v", name, p)
		}
	}
}

// TestNamespacePrincipalPagesFollowTheName reads the principals of a
// namespace in pages of one. The names have another order than the IDs, so a
// cursor of the subject skips or repeats a row.
func TestNamespacePrincipalPagesFollowTheName(t *testing.T) {
	t.Parallel()

	svc, st := openPrincipalService(t, nil)
	for _, id := range []string{"prn-3", "prn-1", "prn-2"} {
		putNamespacePrincipal(t, st, id)
	}

	req := principal.PageRequest{Prefix: "", Cursor: "", Limit: 1}

	var got []string

	for range 4 {
		page, err := svc.ListNamespacePrincipals(t.Context(), "acme", req)
		if err != nil {
			t.Fatalf("list: %v", err)
		}

		for i := range page.Items {
			got = append(got, page.Items[i].Name())
		}

		if page.NextCursor == "" {
			break
		}

		req.Cursor = page.NextCursor
	}

	if want := []string{"name-prn-1", "name-prn-2", "name-prn-3"}; !slices.Equal(got, want) {
		t.Errorf("names = %v, want %v", got, want)
	}
}

// TestAnEmptyDisplayNameTakesTheName proves that an update with an empty
// display name gives a service principal of a namespace its name back, and not
// its subject.
func TestAnEmptyDisplayNameTakesTheName(t *testing.T) {
	t.Parallel()

	svc, st := openPrincipalService(t, nil)
	putNamespacePrincipal(t, st, "prn-1")

	empty := ""

	p, err := svc.UpdateNamespacePrincipal(t.Context(), testEntry(), "acme", "prn-1",
		principal.Change{DisplayName: &empty})
	if err != nil || p.DisplayName != "name-prn-1" {
		t.Errorf("display name = %q, %v; want the name of the principal", p.DisplayName, err)
	}
}
