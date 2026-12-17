package main

import (
	"crypto/tls"
	"net/url"
	"testing"

	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func TestSyslogTLSConfigUsesPolicy(t *testing.T) {
	t.Parallel()
	u, err := url.Parse("syslog+tls://logs.example:6514")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		keys []string
		want uint16
	}{
		{nil, tls.VersionTLS13}, {[]string{u.Host}, tls.VersionTLS12}, {[]string{"logs.example:6515"}, tls.VersionTLS13},
	} {
		policy, err := tlspolicy.New(false, tc.keys)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := syslogTLSConfig(u, policy)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.MinVersion != tc.want || cfg.ServerName != u.Hostname() {
			t.Fatalf("keys %v: got %s for %s", tc.keys, tls.VersionName(cfg.MinVersion), cfg.ServerName)
		}
	}
}
