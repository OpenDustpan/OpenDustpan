package server_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// proxyStatusTunnelDoc gives the host of proxyRuleDoc another mode.
const proxyStatusTunnelDoc = `{"rules":[{"id":"status-tunnel","operations":["plan"],` +
	`"host":"status.example.com","mode":"tunnel"}]}`

// TestProxyRulesSaveRefusesAScopeConflict saves a set that the proxy session
// could not join with the stored set of the other scope. The save answers 422
// that names the proxy rule, changes nothing and writes a denied entry.
func TestProxyRulesSaveRefusesAScopeConflict(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		first  string
		second string
		doc    string
		ruleID string
	}{
		{"unit set uses the id of a namespace rule", proxyNSPath, proxyUnitURL, proxyRuleDoc, "status"},
		{
			"unit set gives a namespace host another mode", proxyNSPath, proxyUnitURL, proxyStatusTunnelDoc,
			"status-tunnel",
		},
		{"namespace set uses the id of a unit rule", proxyUnitURL, proxyNSPath, proxyRuleDoc, "status"},
		{"namespace set gives a unit host another mode", proxyUnitURL, proxyNSPath, proxyStatusTunnelDoc, "status"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := newGateEnv(t, proxyAdmin())
			wantStatus(t, putProxy(t, g, tc.first, proxyRuleDoc, ""), http.StatusOK)

			rec := putProxy(t, g, tc.second, tc.doc, "")
			wantStatus(t, rec, http.StatusUnprocessableEntity)

			if !strings.Contains(rec.Body.String(), "proxy rule "+tc.ruleID) {
				t.Fatalf("answer = %s, want it to name proxy rule %s", rec.Body.String(), tc.ruleID)
			}

			if got := decodeProxySet(t, serveProxy(t, g, proxyGet(tc.second))); len(got.Rules) != 0 {
				t.Fatalf("refused scope = %+v, want no set", got)
			}

			denied := entriesOf(t, g.env.store, "acme", func(e *audit.Entry) bool {
				return e.Outcome == audit.OutcomeDenied && strings.Contains(e.Reason, "another scope")
			})
			if len(denied) != 1 {
				t.Fatalf("denied entries = %+v, want one for the refused save", denied)
			}

			// The joined read still answers the first set alone.
			unit := serveProxy(t, g, proxyGet(proxyUnitURL))
			wantStatus(t, unit, http.StatusOK)

			if joined := decodeProxySet(t, unit).Joined; len(joined) != 1 {
				t.Fatalf("joined = %+v, want the one stored rule", joined)
			}
		})
	}
}
