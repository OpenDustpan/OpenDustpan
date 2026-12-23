package session_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/session"
)

// TestCheckFirstBinding is the table of the first bindings that a store may and
// may not record.
func TestCheckFirstBinding(t *testing.T) {
	t.Parallel()

	const directory, issuer, oauth = "ldap:ldaps://h", "https://idp.example", "oauth:https://idp.example/user"

	for _, tc := range []struct {
		want                error
		name, binding       string
		signedIn, fromLDAPs int64
	}{
		{name: "a directory with an LDAP person", binding: directory, signedIn: 1, fromLDAPs: 1, want: session.ErrBindingLost},
		{name: "a directory with a person who signed in", binding: directory, signedIn: 1, fromLDAPs: 0, want: session.ErrBindingLost},
		{name: "a directory with people of an administrator", binding: directory, signedIn: 0, fromLDAPs: 0, want: nil},
		{name: "an issuer with its people", binding: issuer, signedIn: 1, fromLDAPs: 0, want: nil},
		{name: "an issuer with LDAP people", binding: issuer, signedIn: 2, fromLDAPs: 1, want: session.ErrProviderHasDirectory},
		{name: "an OAuth provider with LDAP people", binding: oauth, signedIn: 1, fromLDAPs: 1, want: session.ErrProviderHasDirectory},
	} {
		if err := session.CheckFirstBinding(tc.binding, tc.signedIn, tc.fromLDAPs); !errors.Is(err, tc.want) {
			t.Errorf("%s = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// TestBindProvidersNamesABackup proves that the start error names no rebind
// when a rebind would refuse the ID.
func TestBindProvidersNamesABackup(t *testing.T) {
	t.Parallel()

	next := []session.Provider{{
		ID: "corp", Issuer: "", UserinfoURL: "", SubjectClaim: "", DirectoryURL: "ldaps://ldap.example.org",
	}}
	store := &memoryProviders{err: session.CheckFirstBinding("ldap:ldaps://ldap.example.org", 1, 0), issuers: nil}

	err := session.BindProviders(t.Context(), store, next, time.Unix(1, 0))
	if !errors.Is(err, session.ErrBindingLost) {
		t.Fatalf("err = %v, want ErrBindingLost", err)
	}

	if text := err.Error(); !strings.Contains(text, "restore a backup") || strings.Contains(text, "POST ") {
		t.Errorf("err = %q, want it to name a backup and no rebind", text)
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
