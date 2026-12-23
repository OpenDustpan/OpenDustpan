package session_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/session"
)

// TestCheckFirstBinding proves that only the binding of a directory with a
// person who signed in is a lost record.
func TestCheckFirstBinding(t *testing.T) {
	t.Parallel()

	if err := session.CheckFirstBinding("ldap:ldaps://h", 1); !errors.Is(err, session.ErrBindingLost) {
		t.Errorf("a directory with a person who signed in = %v, want ErrBindingLost", err)
	}

	if err := session.CheckFirstBinding("ldap:ldaps://h", 0); err != nil {
		t.Errorf("a directory with people that an administrator made = %v, want nil", err)
	}

	if err := session.CheckFirstBinding("https://idp.example", 1); err != nil {
		t.Errorf("an issuer = %v, want nil", err)
	}
}

// TestBindProvidersNamesTheRebindProcedure proves that both start errors name
// the provider ID and the call that solves them.
func TestBindProvidersNamesTheRebindProcedure(t *testing.T) {
	t.Parallel()

	next := []session.Provider{{
		ID: "corp", Issuer: "", UserinfoURL: "", SubjectClaim: "", DirectoryURL: "ldaps://new.example.org",
	}}

	for name, tc := range map[string]struct {
		store *memoryProviders
		want  error
	}{
		"a lost record": {
			&memoryProviders{err: session.ErrBindingLost, issuers: nil}, session.ErrBindingLost,
		},
		"another URL": {
			&memoryProviders{err: nil, issuers: map[string]string{"corp": "ldap:ldaps://ldap.example.org"}},
			session.ErrIssuerChanged,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := session.BindProviders(t.Context(), tc.store, next, time.Unix(1, 0))
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			for _, text := range []string{
				`"corp"`, "without the LDAP flags", "POST /api/server/sign-in-providers/corp/rebind",
			} {
				if !strings.Contains(err.Error(), text) {
					t.Errorf("err = %q, want it to hold %q", err, text)
				}
			}
		})
	}
}
