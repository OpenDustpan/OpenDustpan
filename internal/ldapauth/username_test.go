package ldapauth_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/ldapauth"
	"opendustpan.org/opendustpan/internal/ldaptest"
)

// TestAssertionLeavesOutTheTypedName checks that the username of an Assertion
// comes from the directory only. A username decides whether the account is a
// service principal, so a person must never choose it with the typed text.
func TestAssertionLeavesOutTheTypedName(t *testing.T) {
	t.Parallel()

	attribute := func(name string) func(c *ldapauth.Config) {
		return func(c *ldapauth.Config) { c.UserNameAttribute = name }
	}

	for name, tc := range map[string]struct {
		change func(c *ldapauth.Config)
		typed  string
		want   string
	}{
		"no attribute":                         {change: attribute(""), typed: "alice", want: ""},
		"no attribute and another letter case": {change: attribute(""), typed: "ALICE", want: ""},
		"an attribute that the entry does not have": {
			change: attribute("employeeNumber"), typed: "alice", want: "",
		},
		"the attribute of the directory": {change: attribute("uid"), typed: "ALICE", want: "alice"},
		"another attribute":              {change: attribute("description"), typed: "alice", want: "system-ops"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newSetup(t)
			s.dir.AddUser(ldaptest.User{
				Attributes: map[string][]string{
					"entryUUID": {uuidText(randomBytes(t, 16))}, "description": {"system-ops"},
					"userAccountControl": {"512"},
				},
				UserName: "alice", Password: goodPassword,
			})

			m := newMethod(t, s.configWith(tc.change))

			a, err := m.Verify(t.Context(), credentials(tc.typed, goodPassword), openGate{})
			if err != nil {
				t.Fatalf("Verify() = %v", err)
			}

			if a.UserName != tc.want {
				t.Errorf("username = %q, want %q", a.UserName, tc.want)
			}

			if a.Subject == "" {
				t.Error("the Assertion has no subject")
			}
		})
	}
}
