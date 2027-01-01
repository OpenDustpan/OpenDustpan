package main

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// storedTestURL is the directory of the entries of the tests, and storedTestRef is
// an entry with a listed variable.
const (
	storedTestURL = "ldaps://ldap.example.org="
	storedTestRef = storedTestURL + "env:DUSTPAN_LDAP_PASSWORD_CORP"
)

// TestStoredLDAPOptions checks the start flags of the LDAP providers of the API. A
// refused list fails the start, and each listed variable is cleared also then.
func TestStoredLDAPOptions(t *testing.T) {
	t.Parallel()

	const name = "DUSTPAN_LDAP_PASSWORD_CORP"

	for label, tc := range map[string]struct {
		refs, ranges string
		want         int
		text         string
		cleared      []string
	}{
		"no flag":                {"", "", 0, "", nil},
		"one reference":          {storedTestRef, "", 1, "", []string{name}},
		"a range":                {storedTestRef, "10.20.0.0/16", 1, "", []string{name}},
		"a name of the operator": {storedTestURL + "env:CORP_BIND_PASSWORD", "", 1, "", []string{"CORP_BIND_PASSWORD"}},
		"the database":           {storedTestRef + "," + storedTestURL + "env:DUSTPAN_DATABASE", "", 0, "--" + storedLDAPRefsFlag, []string{name}},
		"a relative file":        {storedTestURL + "file:password", "", 0, "--" + storedLDAPRefsFlag, nil},
		"a password":             {"hunter2-of-the-test", "", 0, "--" + storedLDAPRefsFlag, nil},
		"no directory": {
			"env:DUSTPAN_LDAP_PASSWORD_CORP", "", 0, "<directory URL>=<reference>", []string{name},
		},
		"a second directory": {
			storedTestRef + ",ldap://b.example=env:DUSTPAN_LDAP_PASSWORD_CORP", "", 1, "", []string{name},
		},
		"two times":              {storedTestRef + "," + storedTestRef, "", 0, "--" + storedLDAPRefsFlag, []string{name}},
		"a range of everything":  {storedTestRef, "0.0.0.0/0", 0, "--" + storedLDAPRangesFlag, []string{name}},
		"a range that is a name": {storedTestRef, "corp", 0, "--" + storedLDAPRangesFlag, []string{name}},
	} {
		l := defaultLDAP()
		l.storedPasswordRefs, l.storedRanges = tc.refs, tc.ranges
		env := &fakeEnv{vars: map[string]string{}, cleared: nil, reads: 0}
		maps.Copy(env.vars, map[string]string{name: ldapTestPassword, "CORP_BIND_PASSWORD": ldapTestPassword})

		opts, err := l.storedLDAPOptions(env.get, env.unset)
		if len(opts) != tc.want || (err == nil) != (tc.text == "") {
			t.Errorf("%s: %d options, %v; want %d and an error with %q", label, len(opts), err, tc.want, tc.text)
		}

		if err != nil && (!strings.Contains(err.Error(), tc.text) || strings.Contains(err.Error(), ldapTestPassword)) {
			t.Errorf("%s: %v, want the flag %q and no password", label, err, tc.text)
		}

		slices.Sort(env.cleared)

		if !slices.Equal(slices.Compact(env.cleared), tc.cleared) {
			t.Errorf("%s: cleared %v, want %v", label, env.cleared, tc.cleared)
		}
	}
}

// TestCheckStoredLDAPFlags checks the refusals before the server opens the database.
func TestCheckStoredLDAPFlags(t *testing.T) {
	t.Parallel()

	for flag, value := range map[string]string{
		storedLDAPRefsFlag:   storedTestURL + "file:relative",
		storedLDAPRangesFlag: "0.0.0.0/0",
	} {
		t.Run(flag, func(t *testing.T) {
			t.Parallel()

			arg := "--" + flag
			err := parseCheckFlags(t, arg, value).checkSignInFlags()
			if err == nil || !strings.Contains(err.Error(), arg) {
				t.Fatalf("checkSignInFlags = %v, want a refusal of %s", err, arg)
			}

			if err := parseCheckFlags(t, "--components", "worker", arg, value).checkSignInFlags(); err != nil {
				t.Fatalf("worker without the API: %v", err)
			}
		})
	}
}
