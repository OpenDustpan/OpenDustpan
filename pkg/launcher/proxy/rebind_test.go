package proxy_test

import (
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/proxy"
)

// TestReboundAddressFailsClosed is the connect-time layer of the outbound
// guard, at the CONNECT of a tunnel. The rule host resolves to an allowed
// address, and the socket goes to another address at the connect. Guard
// under test: the Control check of the dial (guardControl in dial.go). When
// it is removed, the dial connects, the status is 200 and the checks below
// fail. The denial entry is the record with the fixed reason guard-refused.
func TestReboundAddressFailsClosed(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"other allowed address": "127.0.0.2",
		"private address":       "10.0.0.1",
		"metadata address":      "169.254.169.254",
		"mapped private":        "::ffff:10.0.0.1",
	}

	for name, to := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rebound := netip.MustParseAddr(to)
			e := newEnv(t, withRules(tunnelRules), withResolver(answering("127.0.0.1")),
				withConfig(func(cfg proxy.Config) proxy.Config { return proxy.WithReboundDial(cfg, rebound) }))

			_, _, status := e.connectRaw(t, testHost+":"+portOf(e))
			if status != http.StatusForbidden {
				t.Fatalf("status %d, want 403", status)
			}

			rec := e.sink.waitFor(t, 1)[0]
			if rec.Reason != proxy.ReasonGuardRefused || rec.Host != testHost {
				t.Errorf("record %+v, want guard-refused for %s", rec, testHost)
			}

			if strings.Contains(rec.Path, to) {
				t.Errorf("the record holds the rebound address: %+v", rec)
			}
		})
	}
}
