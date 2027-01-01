package principal_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
)

// TestNewSignInPersonStoresNothing checks the person of a first sign-in: it is
// the person that SignInPrincipal makes, and the store does not hold it.
func TestNewSignInPersonStoresNothing(t *testing.T) {
	t.Parallel()

	f := newSignInFixture(t)

	p, err := f.svc.NewSignInPerson(signIn("corp:1", false, "", "Alice Doe"))
	if err != nil {
		t.Fatalf("NewSignInPerson() = %v", err)
	}

	if p.Subject != "corp:1" || p.DisplayName != "Alice Doe" || p.Kind != principal.KindPerson ||
		p.Source != principal.SourceOIDC || p.ID == "" || p.CreatedAt.IsZero() || p.BreakGlass || p.Namespace != "" {
		t.Errorf("person = %+v, want a plain person of the account", p)
	}

	if _, _, err := f.svc.SignInPrincipal(t.Context(), testEntry(), signIn("corp:1", false)); !errors.Is(
		err, principal.ErrNotFound,
	) {
		t.Errorf("read of the person = %v, want ErrNotFound", err)
	}
}

// TestNewSignInPersonHostile gives the function each subject and source that
// only the server makes, with no check before it.
func TestNewSignInPersonHostile(t *testing.T) {
	t.Parallel()

	f := newSignInFixture(t)

	for _, subject := range []string{
		"", "dev:admin", "local:lus-1", "housekeeping:sweep", "system:namespace-service:acme", "corp:a\nb",
	} {
		p, err := f.svc.NewSignInPerson(signIn(subject, true))
		if !errors.Is(err, principal.ErrInvalid) && !errors.Is(err, principal.ErrReservedSubject) {
			t.Errorf("subject %q = %+v, %v; want a refusal", subject, p, err)
		}
	}

	for source, want := range map[principal.Source]error{
		"": principal.ErrInvalid, "nowhere": principal.ErrInvalid, principal.SourceBuiltin: principal.ErrReservedSubject,
	} {
		in := signIn("corp:1", true)
		in.Source = source

		p, err := f.svc.NewSignInPerson(in)
		if !errors.Is(err, want) {
			t.Errorf("source %q = %+v, %v; want %v", source, p, err, want)
		}

		// The validation refuses the source too. The text is the one of the
		// check before it.
		if source == principal.SourceBuiltin && !strings.Contains(err.Error(), "a sign-in cannot use the source") {
			t.Errorf("source %q = %v, want the refusal of the sign-in", source, err)
		}
	}
}
