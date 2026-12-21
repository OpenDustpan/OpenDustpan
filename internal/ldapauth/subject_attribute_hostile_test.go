package ldapauth_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/ldapauth"
	"opendustpan.org/opendustpan/pkg/session"
)

// hostileSubjectNames are the names that no layer may take as the subject:
// names of a DN, a user name, an email or another value that can change, the
// stable IDs that the server does not support, OIDs, and names that are not
// valid.
func hostileSubjectNames() []string {
	return []string{
		"dn", "DN", "entryDN", "distinguishedName", "uid", "UID", "mail", "Mail", "userid", "sAMAccountName",
		"userPrincipalName", "rfc822Mailbox", "cn", "displayName", "telephoneNumber", "givenName", "sn",
		"employeeNumber", "mailPrimaryAddress", "proxyAddresses", "krbPrincipalName",
		"nsUniqueId", "NSUNIQUEID", "ipaUniqueID", "GUID", "orclGUID", "ibm-entryUUID", "objectSid",
		"0.9.2342.19200300.100.1.1", "2.5.4.3", "1.3.6.1.1.16.4", "1.2.840.113556.1.4.2",
		"", " uid", "uid ", " entryUUID", "entryUUID ", "entryUUID\n", "entry_uuid", "entryUUID;binary", "attribute",
		"entryUUID,objectGUID",
	}
}

// TestNewMethodRefusesAHostileSubjectAttribute sends each hostile name to
// NewMethod as the subject, as if the flag parser and NewServer did not check
// it.
func TestNewMethodRefusesAHostileSubjectAttribute(t *testing.T) {
	t.Parallel()

	s := newSetup(t)

	// The last names are allowed at the flag. NewMethod takes the exact kind
	// only.
	for _, name := range append(hostileSubjectNames(), "entryuuid", "OBJECTGUID") {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := s.configWith(func(c *ldapauth.Config) { c.Subject = ldapauth.SubjectKind(name) })

			_, err := ldapauth.NewMethod(cfg)
			if !errors.Is(err, ldapauth.ErrConfig) || !strings.Contains(err.Error(), "entryUUID or objectGUID") {
				t.Fatalf("NewMethod() = %v, want ErrConfig that names entryUUID or objectGUID", err)
			}
		})
	}

	for name, change := range map[string]func(c *ldapauth.Config){
		"the user name attribute": func(c *ldapauth.Config) { c.UserNameAttribute = "entryUUID" },
		"the email attribute":     func(c *ldapauth.Config) { c.EmailAttribute = "ENTRYUUID" },
		"the name attribute":      func(c *ldapauth.Config) { c.NameAttribute = "entryUUID" },
	} {
		t.Run("same as "+name, func(t *testing.T) {
			t.Parallel()

			if _, err := ldapauth.NewMethod(s.configWith(change)); !errors.Is(err, ldapauth.ErrConfig) {
				t.Fatalf("NewMethod() = %v, want ErrConfig", err)
			}
		})
	}
}

// TestParseSubject proves the refusal of the function itself, and that each
// allowed spelling gives the exact kind.
func TestParseSubject(t *testing.T) {
	t.Parallel()

	for _, name := range hostileSubjectNames() {
		kind, err := ldapauth.ParseSubject(name)
		if kind != "" || !errors.Is(err, ldapauth.ErrSubjectAttribute) ||
			!strings.Contains(err.Error(), "use entryUUID or objectGUID") {
			t.Errorf("ParseSubject(%q) = %q, %v, want ErrSubjectAttribute that names the two values", name, kind, err)
		}
	}

	for name, want := range map[string]ldapauth.SubjectKind{
		"entryUUID": ldapauth.SubjectEntryUUID, "entryuuid": ldapauth.SubjectEntryUUID,
		"objectGUID": ldapauth.SubjectObjectGUID, "OBJECTGUID": ldapauth.SubjectObjectGUID,
	} {
		if kind, err := ldapauth.ParseSubject(name, "uid", "mail", ""); err != nil || kind != want {
			t.Errorf("ParseSubject(%q) = %q, %v, want %q", name, kind, err, want)
		}

		if kind, err := ldapauth.ParseSubject(name, "uid", strings.ToUpper(name)); kind != "" ||
			!errors.Is(err, ldapauth.ErrSubjectAttribute) {
			t.Errorf("ParseSubject(%q) with the same email attribute = %q, %v, want ErrSubjectAttribute", name, kind, err)
		}
	}
}

// TestCheckSubjectText sends subjects that are not text to the last check of
// the method, as if the check of the UUID form did not run.
func TestCheckSubjectText(t *testing.T) {
	t.Parallel()

	for name, s := range map[string]string{
		"empty": "", "binary": "\xff\xfe\x00\x01", "a control character": "42\n", "a format character": "42\u202e",
		"over the limit": strings.Repeat("a", session.MaxAssertionSubject+1),
	} {
		if err := ldapauth.CheckSubjectTextForTest(s); err == nil {
			t.Errorf("%s: checkSubjectText() = nil, want an error", name)
		}
	}

	if err := ldapauth.CheckSubjectTextForTest(strings.Repeat("a", session.MaxAssertionSubject)); err != nil {
		t.Errorf("checkSubjectText() at the limit = %v, want nil", err)
	}
}
