package ldapauth_test

import (
	"crypto/tls"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/ldapauth"
	"opendustpan.org/opendustpan/internal/ldaptest"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

type directoryTLSCase struct {
	version                            uint16
	startTLS, all, match, other, allow bool
}

func TestLDAPSRefusesTLS12ByDefault(t *testing.T) {
	t.Parallel()
	checkDirectoryTLS(t, directoryTLSCase{tls.VersionTLS12, false, false, false, false, false})
}

func TestStartTLSRefusesTLS12ByDefault(t *testing.T) {
	t.Parallel()
	checkDirectoryTLS(t, directoryTLSCase{tls.VersionTLS12, true, false, false, false, false})
}

func TestLDAPTLSKeyIsExact(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]directoryTLSCase{
		"other port":     {tls.VersionTLS12, false, false, false, true, false},
		"uppercase host": {tls.VersionTLS12, false, false, true, false, true},
		"StartTLS":       {tls.VersionTLS12, true, false, true, false, true},
		"all":            {tls.VersionTLS12, false, true, false, false, true},
		"floor":          {tls.VersionTLS11, false, true, false, false, false},
		"modern":         {tls.VersionTLS13, false, false, false, false, true},
	} {
		t.Run(name, func(t *testing.T) { t.Parallel(); checkDirectoryTLS(t, tc) })
	}
}

func checkDirectoryTLS(t *testing.T, tc directoryTLSCase) {
	t.Helper()
	peer := &tls.Config{MinVersion: tc.version, MaxVersion: tc.version}
	s := setup{dir: ldaptest.StartWithTLS(t, peer), off: new(atomic.Bool)}
	s.addUser(t, testPerson("alice"), goodPassword, nil)
	var logs syncBuffer
	cfg := s.configWith(func(c *ldapauth.Config) {
		c.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		if tc.startTLS {
			c.URL, c.StartTLS = s.dir.PlainNameURL(), true
		}
		c.URL = strings.Replace(c.URL, "127.0.0.1", "LOCALHOST", 1)
	})
	u, err := url.Parse(cfg.URL)
	if err != nil {
		t.Fatal(err)
	}
	dest := strings.ToLower(u.Host)
	var keys []string
	if tc.match {
		keys = []string{dest}
	}
	if tc.other {
		keys = []string{"localhost:389"}
	}
	cfg.TLS, err = tlspolicy.New(tc.all, keys)
	if err != nil {
		t.Fatal(err)
	}
	_, err = newMethod(t, cfg).Verify(t.Context(), credentials("alice", goodPassword), openGate{})
	if tc.allow {
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	if !errors.Is(err, session.ErrMethodUnavailable) || !strings.Contains(logs.String(), dest) ||
		!strings.Contains(logs.String(), "--tls12-destinations") {
		t.Fatalf("expected logged version refusal for %s, got %v and %s", dest, err, logs.String())
	}
}
