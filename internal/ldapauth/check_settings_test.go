package ldapauth_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/ldapauth"
)

// TestCheckSettingsNamesTheField gives each setting a hostile value, with no
// password and no function. The error names the field and holds no value.
func TestCheckSettingsNamesTheField(t *testing.T) {
	t.Parallel()

	const canary = "canary-7f3a é!"

	s := newSetup(t)

	search := func(change func(g *ldapauth.Groups)) func(c *ldapauth.Config) {
		return func(c *ldapauth.Config) {
			c.Groups = ldapauth.Groups{
				Source: ldapauth.GroupsSearch, BaseDN: "dc=example", Filter: "(objectClass=*)",
				MemberAttribute: "member", MemberOfAttribute: "memberOf", NameAttribute: "cn",
			}
			change(&c.Groups)
		}
	}

	for field, change := range map[ldapauth.Field]func(c *ldapauth.Config){
		ldapauth.FieldURL:                  func(c *ldapauth.Config) { c.URL = canary },
		ldapauth.FieldBindDN:               func(c *ldapauth.Config) { c.BindDN = canary },
		ldapauth.FieldBaseDN:               func(c *ldapauth.Config) { c.BaseDN = canary },
		ldapauth.FieldUserFilter:           func(c *ldapauth.Config) { c.UserFilter = canary },
		ldapauth.FieldSubject:              func(c *ldapauth.Config) { c.Subject = canary },
		ldapauth.FieldUserNameAttribute:    func(c *ldapauth.Config) { c.UserNameAttribute = canary },
		ldapauth.FieldEmailAttribute:       func(c *ldapauth.Config) { c.EmailAttribute = canary },
		ldapauth.FieldNameAttribute:        func(c *ldapauth.Config) { c.NameAttribute = canary },
		ldapauth.FieldDisabledAttribute:    func(c *ldapauth.Config) { c.Disabled.Attribute = canary },
		ldapauth.FieldGroups:               func(c *ldapauth.Config) { c.Groups.Source = canary },
		ldapauth.FieldGroupBaseDN:          search(func(g *ldapauth.Groups) { g.BaseDN = canary }),
		ldapauth.FieldGroupFilter:          search(func(g *ldapauth.Groups) { g.Filter = canary }),
		ldapauth.FieldGroupMemberAttribute: search(func(g *ldapauth.Groups) { g.MemberAttribute = canary }),
		ldapauth.FieldGroupMemberOfAttribute: search(func(g *ldapauth.Groups) {
			g.Source, g.MemberOfAttribute = ldapauth.GroupsMemberOf, canary
		}),
		ldapauth.FieldGroupNameAttribute: search(func(g *ldapauth.Groups) { g.NameAttribute = canary }),
	} {
		t.Run(string(field), func(t *testing.T) {
			t.Parallel()

			cfg := s.configWith(change)
			cfg.Enabled, cfg.AllowPlain = nil, nil

			err := ldapauth.CheckSettings(cfg)

			got, ok := errors.AsType[*ldapauth.FieldError](err)
			if !ok || got.Field != field || !errors.Is(err, ldapauth.ErrConfig) {
				t.Fatalf("CheckSettings = %v, want a FieldError of %s", err, field)
			}

			if strings.Contains(err.Error(), "canary") {
				t.Errorf("the error shows the value: %v", err)
			}
		})
	}

	if err := ldapauth.CheckSettings(s.configWith(func(*ldapauth.Config) {})); err != nil {
		t.Errorf("CheckSettings refuses good settings: %v", err)
	}
}
