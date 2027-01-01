package ldapauth_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/ldapauth"
	"opendustpan.org/opendustpan/internal/ldaptest"
)

// TestAReferralCarriesNoPasswordToAnotherHost proves that a sign-in connects to
// its own directory only. The answer of a bind, a search result reference and the
// result of a search name a second directory, which accepts the same certificate
// pool and would take each bind. The sign-in opens no connection there.
func TestAReferralCarriesNoPasswordToAnotherHost(t *testing.T) {
	t.Parallel()

	for name, fault := range map[string]ldaptest.Fault{
		"bind of the service account": ldaptest.FaultServiceBindReferral,
		"bind of the person":          ldaptest.FaultBindReferral,
		"search result reference":     ldaptest.FaultSearchReference,
		"search done":                 ldaptest.FaultSearchReferral,
	} {
		t.Run(name+" to ldaps", func(t *testing.T) {
			t.Parallel()
			checkReferral(t, fault, (*ldaptest.Server).LDAPSURL)
		})

		t.Run(name+" to ldap", func(t *testing.T) {
			t.Parallel()
			checkReferral(t, fault, (*ldaptest.Server).PlainURL)
		})
	}
}

// checkReferral signs in at a directory that answers with fault and the URL target
// of a second directory, and checks that the second directory gets nothing.
func checkReferral(t *testing.T, fault ldaptest.Fault, target func(*ldaptest.Server) string) {
	t.Helper()

	s := newSetup(t)
	s.addUser(t, testPerson("alice"), goodPassword, nil)

	other := ldaptest.Start(t)
	s.dir.SetReferral(target(other))
	s.dir.SetFault(fault)

	// The method trusts the second directory too, so a refused certificate cannot
	// hide a connection.
	pool := s.dir.CertPool()
	if !pool.AppendCertsFromPEM(other.CertificatePEM()) {
		t.Fatal("the certificate of the second directory did not parse")
	}

	m := newMethod(t, s.configWith(func(c *ldapauth.Config) { c.RootCAs = pool }))

	if _, err := m.Verify(t.Context(), credentials("alice", goodPassword), openGate{}); err == nil {
		t.Error("Verify() = nil, want an error for a referral")
	}

	if n := other.Connections(); n != 0 {
		t.Errorf("the second directory got %d connections, want 0", n)
	}

	if dns := other.Binds(); len(dns) != 0 {
		t.Errorf("the second directory got the binds %v, want none", dns)
	}

	if !slices.Contains(s.dir.Binds(), ldaptest.ServiceDN) {
		t.Error("the first directory got no bind of the service account")
	}
}
