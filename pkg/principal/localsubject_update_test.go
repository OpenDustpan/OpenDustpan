package principal_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
)

// TestUpdatePrincipalOfALocalUser checks the change of the display name of a
// person with a subject of a local user, and the refusal of a stored record
// with such a subject that no create of a local user makes.
func TestUpdatePrincipalOfALocalUser(t *testing.T) {
	t.Parallel()

	person := func(change func(*principal.Principal)) principal.Principal {
		p := stored("prn-local", principal.LocalSubjectPrefix+"lus-1")
		p.Source = principal.SourceLocal
		change(&p)

		return p
	}

	for name, tc := range map[string]struct {
		stored  principal.Principal
		newName string
		want    error
	}{
		"local user": {
			stored: person(func(*principal.Principal) {}), newName: "New name", want: nil,
		},
		"name with a control character": {
			stored: person(func(*principal.Principal) {}), newName: "New\nname", want: principal.ErrInvalid,
		},
		"service principal": {
			stored:  person(func(p *principal.Principal) { p.Kind = principal.KindService }),
			newName: "New name", want: principal.ErrInvalid,
		},
		"another source": {
			stored:  person(func(p *principal.Principal) { p.Source = principal.SourceOIDC }),
			newName: "New name", want: principal.ErrInvalid,
		},
		"prefix in another case": {
			stored:  person(func(p *principal.Principal) { p.Subject = "Local:lus-1" }),
			newName: "New name", want: principal.ErrReservedSubject,
		},
		"space in the ID": {
			stored:  person(func(p *principal.Principal) { p.Subject = principal.LocalSubjectPrefix + "lus 1" }),
			newName: "New name", want: principal.ErrInvalid,
		},
		"person of a namespace": {
			stored:  person(func(p *principal.Principal) { p.Namespace = "acme" }),
			newName: "New name", want: principal.ErrInvalid,
		},
		"no local user ID": {
			stored:  person(func(p *principal.Principal) { p.Subject = principal.LocalSubjectPrefix }),
			newName: "New name", want: principal.ErrReservedSubject,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newSignInFixture(t)
			f.put(t, tc.stored)

			got, err := f.svc.UpdatePrincipal(t.Context(), testEntry(), adminCaller(), tc.stored.ID,
				principal.Change{DisplayName: &tc.newName})
			if !errors.Is(err, tc.want) {
				t.Fatalf("UpdatePrincipal = %v, want %v", err, tc.want)
			}

			if tc.want == nil && (got.DisplayName != tc.newName || got.Subject != tc.stored.Subject) {
				t.Errorf("principal = %+v, want the new name and the same subject", got)
			}
		})
	}
}
