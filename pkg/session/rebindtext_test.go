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
		want          error
		name, binding string
		people        [3]int64
	}{
		{session.ErrBindingLost, "a directory with an LDAP person", directory, [3]int64{1, 1, 0}},
		{session.ErrBindingLost, "a directory with a person who signed in", directory, [3]int64{1, 0, 0}},
		{session.ErrBindingLost, "a directory with a person of another provider", directory, [3]int64{2, 1, 1}},
		{nil, "a directory with people of an administrator", directory, [3]int64{0, 0, 0}},
		{nil, "an issuer with people of an administrator", issuer, [3]int64{0, 0, 0}},
		{session.ErrProviderHasPeople, "an issuer with a person who signed in", issuer, [3]int64{1, 0, 0}},
		{session.ErrProviderHasPeople, "an issuer with LDAP people", issuer, [3]int64{2, 1, 0}},
		{session.ErrProviderHasPeople, "an OAuth provider with people of another one", oauth, [3]int64{1, 0, 1}},
	} {
		err := session.CheckFirstBinding(tc.binding, tc.people[0], tc.people[1], tc.people[2])
		if !errors.Is(err, tc.want) {
			t.Errorf("%s = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// TestBindProvidersNamesABackup proves that the start error names no rebind
// when a rebind would refuse the ID.
func TestBindProvidersNamesABackup(t *testing.T) {
	t.Parallel()

	next := []session.Provider{{
		ID: "corp", Issuer: "", UserinfoURL: "",
		CASServerURL: "", CASSubjectAttribute: "", HeaderIssuer: "", HeaderKeySource: "",
		DirectoryURL: "ldaps://ldap.example.org",
	}}

	for _, people := range [][3]int64{{1, 0, 0}, {2, 1, 1}} {
		store := &memoryProviders{
			err: session.CheckFirstBinding(
				"ldap:ldaps://ldap.example.org",
				people[0],
				people[1],
				people[2],
			),
			issuers: nil,
		}

		err := session.BindProviders(t.Context(), store, next, time.Unix(1, 0))
		if err == nil || !errors.Is(err, session.ErrBindingLost) {
			t.Fatalf("%+v: err = %v, want ErrBindingLost", people, err)
		}

		if text := err.Error(); !strings.Contains(text, "restore a backup") || strings.Contains(text, "POST ") {
			t.Errorf("%+v: err = %q, want it to name a backup and no rebind", people, text)
		}
	}
}

// TestBindProvidersNamesTheRebindProcedure proves that both start errors name
// the provider ID and the call that solves them.
func TestBindProvidersNamesTheRebindProcedure(t *testing.T) {
	t.Parallel()

	next := []session.Provider{{
		ID: "corp", Issuer: "", UserinfoURL: "",
		CASServerURL: "", CASSubjectAttribute: "", HeaderIssuer: "", HeaderKeySource: "",
		DirectoryURL: "ldaps://new.example.org",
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
