package dustpan_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/ldapauth"
	"opendustpan.org/opendustpan/internal/oauth"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestNewServerRefusesAHostileLDAPSubject sends each attribute other than
// entryUUID and objectGUID to NewServer as the LDAP subject, as if the flag
// parser did not check it.
func TestNewServerRefusesAHostileLDAPSubject(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(p *dustpan.LDAPProvider){
		"dn":                              func(p *dustpan.LDAPProvider) { p.Subject = "dn" },
		"DN":                              func(p *dustpan.LDAPProvider) { p.Subject = "DN" },
		"entryDN":                         func(p *dustpan.LDAPProvider) { p.Subject = "entryDN" },
		"distinguishedName":               func(p *dustpan.LDAPProvider) { p.Subject = "distinguishedName" },
		"uid":                             func(p *dustpan.LDAPProvider) { p.Subject = "uid" },
		"mail":                            func(p *dustpan.LDAPProvider) { p.Subject = "Mail" },
		"sAMAccountName":                  func(p *dustpan.LDAPProvider) { p.Subject = "sAMAccountName" },
		"userPrincipalName":               func(p *dustpan.LDAPProvider) { p.Subject = "userPrincipalName" },
		"OID":                             func(p *dustpan.LDAPProvider) { p.Subject = "0.9.2342.19200300.100.1.1" },
		"OID cn":                          func(p *dustpan.LDAPProvider) { p.Subject = "2.5.4.3" },
		"cn":                              func(p *dustpan.LDAPProvider) { p.Subject = "cn" },
		"displayName":                     func(p *dustpan.LDAPProvider) { p.Subject = "displayName" },
		"employeeNumber":                  func(p *dustpan.LDAPProvider) { p.Subject = "employeeNumber" },
		"telephoneNumber":                 func(p *dustpan.LDAPProvider) { p.Subject = "telephoneNumber" },
		"krbPrincipalName":                func(p *dustpan.LDAPProvider) { p.Subject = "krbPrincipalName" },
		"nsUniqueId":                      func(p *dustpan.LDAPProvider) { p.Subject = "nsUniqueId" },
		"ipaUniqueID":                     func(p *dustpan.LDAPProvider) { p.Subject = "ipaUniqueID" },
		"GUID":                            func(p *dustpan.LDAPProvider) { p.Subject = "GUID" },
		"orclGUID":                        func(p *dustpan.LDAPProvider) { p.Subject = "orclGUID" },
		"ibm-entryUUID":                   func(p *dustpan.LDAPProvider) { p.Subject = "ibm-entryUUID" },
		"OID entryUUID":                   func(p *dustpan.LDAPProvider) { p.Subject = "1.3.6.1.1.16.4" },
		"leading space":                   func(p *dustpan.LDAPProvider) { p.Subject = " uid" },
		"trailing space":                  func(p *dustpan.LDAPProvider) { p.Subject = "uid " },
		"leading space on a listed name":  func(p *dustpan.LDAPProvider) { p.Subject = " entryUUID" },
		"trailing space on a listed name": func(p *dustpan.LDAPProvider) { p.Subject = "entryUUID " },
		"user name attribute":             func(p *dustpan.LDAPProvider) { p.Subject, p.UserNameAttribute = "entryUUID", "entryUUID" },
		"email attribute":                 func(p *dustpan.LDAPProvider) { p.Subject, p.EmailAttribute = "objectGUID", "OBJECTGUID" },
		"display name of the default":     func(p *dustpan.LDAPProvider) { p.Subject, p.NameAttribute = "", "entryUUID" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := ldapProvider()
			change(&p)

			opts := append(auditSinkServerOptions(t, openAuditStore(t)),
				dustpan.WithPublicURL("https://dustpan.example"), dustpan.WithLDAPProvider(p))

			_, err := dustpan.NewServer(opts...)
			if !errors.Is(err, ldapauth.ErrSubjectAttribute) {
				t.Fatalf("NewServer error = %v, want ErrSubjectAttribute", err)
			}

			// The refusal of a space comes from ldapSubject itself, not
			// from the allowlist of ldapauth.
			if strings.Contains(name, "space") && !strings.Contains(err.Error(), "space at its start") {
				t.Fatalf("NewServer error = %v, want one about the space", err)
			}
		})
	}
}

// TestNewServerRefusesAHostileOIDCIssuer sends an issuer with a query, a
// fragment or user information to NewServer, as if the flag parser did not
// check it. The error never holds the user information.
func TestNewServerRefusesAHostileOIDCIssuer(t *testing.T) {
	t.Parallel()

	for name, issuer := range map[string]string{
		"query and fragment": "https://idp.example?x=1#f",
		"query":              "https://idp.example/?x=1",
		"fragment":           "https://idp.example#f",
		"empty query":        "https://idp.example?",
		"user information":   "https://user:" + "pw" + "@idp.example",
		"space":              "https://idp.example/a b",
		"upper-case scheme":  "HTTPS://idp.example",
		"non-ASCII host":     "https://b\u00fccher.example/",
		"trailing dot host":  "https://idp.example./",
		"port over 65535":    "https://idp.example:99999/",
		"dot-dot segment":    "https://idp.example/a/../b",
		"dot segment":        "https://idp.example/./x",
		"right-to-left mark": "https://idp.example/a\u202eb",
		"over 512 bytes":     "https://idp.example/" + strings.Repeat("a", 600),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := oidcProvider("corp")
			p.Issuer = issuer

			opts := append(auditSinkServerOptions(t, openAuditStore(t)),
				dustpan.WithPublicURL("https://dustpan.example"), dustpan.WithOIDCProvider(p))

			_, err := dustpan.NewServer(opts...)
			if !errors.Is(err, session.ErrIssuer) {
				t.Fatalf("NewServer with the issuer %q = %v, want ErrIssuer", issuer, err)
			}

			// The guard of NewServer runs before the client is made: the
			// refusal does not come from the client.
			if errors.Is(err, oauth.ErrConfig) {
				t.Fatalf("NewServer with the issuer %q = %v, want the refusal before the sign-in client", issuer, err)
			}

			if strings.Contains(err.Error(), "pw@") {
				t.Fatalf("the error holds the user information: %v", err)
			}
		})
	}
}
