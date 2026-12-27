package ldaptest_test

import (
	"crypto/tls"
	"slices"
	"strings"
	"testing"

	"github.com/go-ldap/ldap/v3"

	"opendustpan.org/opendustpan/internal/ldaptest"
)

// dial binds as the service account over TLS.
func dial(t *testing.T, s *ldaptest.Server) *ldap.Conn {
	t.Helper()

	conn, err := ldap.DialURL(s.LDAPSURL(), ldap.DialWithTLSConfig(&tls.Config{
		RootCAs: s.CertPool(), MinVersion: tls.VersionTLS12,
	}))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Logf("close: %v", err)
		}
	})

	if err := conn.Bind(ldaptest.ServiceDN, s.ServicePassword()); err != nil {
		t.Fatalf("bind: %v", err)
	}

	return conn
}

// TestFilters checks that the directory reads a wildcard, a substring and
// a nested filter as a directory does. The tests of a method rely on it:
// a filter injection that passes the escape must find an entry here.
func TestFilters(t *testing.T) {
	t.Parallel()

	s := ldaptest.Start(t)
	s.AddUser(ldaptest.User{Attributes: nil, UserName: "alice", Password: "a"})
	s.AddUser(ldaptest.User{Attributes: nil, UserName: "bob", Password: "b"})

	conn := dial(t, s)

	cases := []struct {
		filter string
		want   int
	}{
		{"(uid=*)", 2},
		{"(uid=al*)", 1},
		{"(uid=*o*)", 1},
		{"(uid=ALICE)", 1},
		{`(uid=\2a)`, 0},
		{"(|(uid=alice)(uid=bob))", 2},
		{"(&(objectClass=person)(!(uid=alice)))", 1},
	}

	for _, tc := range cases {
		res, err := conn.Search(ldap.NewSearchRequest(ldaptest.PeopleDN, ldap.ScopeWholeSubtree,
			ldap.NeverDerefAliases, 0, 0, false, tc.filter, []string{"uid"}, nil))
		if err != nil {
			t.Fatalf("search %s: %v", tc.filter, err)
		}

		if len(res.Entries) != tc.want {
			t.Fatalf("search %s found %d entries, want %d", tc.filter, len(res.Entries), tc.want)
		}
	}
}

// TestBinds checks the binds of the directory, the unauthenticated bind
// included, and that it records no password.
func TestBinds(t *testing.T) {
	t.Parallel()

	s := ldaptest.Start(t)
	dn := s.AddUser(ldaptest.User{Attributes: nil, UserName: "alice", Password: "secret-a"})
	conn := dial(t, s)

	if err := conn.Bind(dn, "wrong"); !ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) {
		t.Fatalf("bind with a wrong password = %v, want invalid credentials", err)
	}

	if err := conn.UnauthenticatedBind(dn); err != nil {
		t.Fatalf("unauthenticated bind = %v, want success", err)
	}

	if err := conn.Bind(dn, "secret-a"); err != nil {
		t.Fatalf("bind = %v", err)
	}

	for _, b := range s.Binds() {
		if b == "secret-a" || b == "wrong" {
			t.Fatalf("binds = %q, hold a password", s.Binds())
		}
	}
}

// TestMemberFilters checks that a search by a member gives the same groups
// with the index and with a scan. A filter in an "or" or a "not" uses the scan.
func TestMemberFilters(t *testing.T) {
	t.Parallel()

	s := ldaptest.Start(t)
	alice := s.AddUser(ldaptest.User{Attributes: nil, UserName: "alice", Password: "a"})
	s.AddGroup(ldaptest.Group{Name: "one", Users: []string{"alice"}, Groups: nil, Link: ldaptest.LinkBoth})
	s.AddGroup(ldaptest.Group{Name: "two", Users: []string{"alice", "alice"}, Groups: nil, Link: ldaptest.LinkBoth})
	s.AddGroup(ldaptest.Group{Name: "outer", Users: nil, Groups: []string{"one"}, Link: ldaptest.LinkBoth})
	s.AddGroup(ldaptest.Group{Name: "hidden", Users: []string{"alice"}, Groups: nil, Link: ldaptest.LinkMemberOf})

	conn := dial(t, s)

	search := func(base, filter string) []string {
		res, err := conn.Search(ldap.NewSearchRequest(base, ldap.ScopeWholeSubtree,
			ldap.NeverDerefAliases, 0, 0, false, filter, []string{"cn"}, nil))
		if err != nil {
			t.Fatalf("search %s: %v", filter, err)
		}

		names := make([]string, 0, len(res.Entries))
		for _, e := range res.Entries {
			names = append(names, e.GetAttributeValue("cn"))
		}

		return names
	}

	for _, tc := range []struct {
		name, base, filter string
		want               []string
	}{
		{"alone", ldaptest.GroupsDN, "(member=" + alice + ")", []string{"one", "two"}},
		{"another case", ldaptest.GroupsDN, "(MEMBER=" + strings.ToUpper(alice) + ")", []string{"one", "two"}},
		{"in an and", ldaptest.GroupsDN, "(&(objectClass=groupOfNames)(member=" + alice + "))", []string{"one", "two"}},
		{"the rest of the and", ldaptest.GroupsDN, "(&(member=" + alice + ")(cn=two))", []string{"two"}},
		{"another part refuses", ldaptest.GroupsDN, "(&(member=" + alice + ")(!(cn=one)))", []string{"two"}},
		{"in an or", ldaptest.GroupsDN, "(|(member=" + alice + ")(cn=outer))", []string{"one", "two", "outer"}},
		{"in a not", ldaptest.GroupsDN, "(&(cn=*)(!(member=" + alice + ")))", []string{"outer", "hidden"}},
		{"a group", ldaptest.GroupsDN, "(member=" + ldaptest.GroupDN("one") + ")", []string{"outer"}},
		{"outside the base", ldaptest.PeopleDN, "(member=" + alice + ")", []string{}},
		{"no member", ldaptest.GroupsDN, "(member=" + ldaptest.UserDN("bob") + ")", []string{}},
	} {
		if got := search(tc.base, tc.filter); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %s found %q, want %q", tc.name, tc.filter, got, tc.want)
		}
	}

	s.RemoveGroup("one")

	if got := search(ldaptest.GroupsDN, "(member="+alice+")"); !slices.Equal(got, []string{"two"}) {
		t.Errorf("after a group is removed: found %q, want two", got)
	}
}
