package runnerapi_test

import (
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// proxyRuleDoc is a proxy rule set of the unit of the tests.
const proxyRuleDoc = `{"rules":[{"id":"status","operations":["plan"],"host":"status.example.com",` +
	`"mode":"tunnel"}]}`

// exec runs one statement on the database file of the server, as a restored backup
// or another release can change it.
func (p *proxyEnv) exec(stmt string, args ...any) {
	p.t.Helper()

	conn, err := sql.Open("sqlite3", "file:"+p.path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		p.t.Fatalf("open the database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			p.t.Errorf("close the database: %v", closeErr)
		}
	}()

	res, err := conn.ExecContext(p.t.Context(), stmt, args...)
	if err != nil {
		p.t.Fatalf("change the database: %v", err)
	}

	if n, err := res.RowsAffected(); err != nil || n != 1 {
		p.t.Fatalf("change the database: %d rows, %v; want 1", n, err)
	}
}

// saveProxyRule gives the unit of the job a proxy rule.
func (p *proxyEnv) saveProxyRule() {
	p.t.Helper()
	p.exec(`INSERT INTO proxy_rule_sets
		(namespace_id, scope_kind, unit_id, document, digest, version, updated_at_ms)
		SELECT id, 'unit', ?, ?, 'digest', 1, 1 FROM namespaces WHERE name = 'acme'`, proxyUnitID, proxyRuleDoc)
}

// setIsolation changes the stored isolation of the runner.
func (p *proxyEnv) setIsolation(iso runner.Isolation) {
	p.t.Helper()
	p.exec(`UPDATE runners SET isolation = ? WHERE id = ?`, string(iso), p.runner.id)
}

// deniedProxy returns the reasons of the denied entries.
func (p *proxyEnv) deniedProxy() []string {
	p.t.Helper()

	var reasons []string

	entries := p.auditEntries()
	for i := range entries {
		if entries[i].Outcome == audit.OutcomeDenied {
			reasons = append(reasons, entries[i].Reason)
		}
	}

	return reasons
}

// TestProxyPathsRefuseAProcessRunner sends each path of the proxy session for a unit
// with proxy rules from a runner whose isolation has no kernel boundary. Each path
// refuses alone: the isolation changes only before the path under test.
func TestProxyPathsRefuseAProcessRunner(t *testing.T) {
	t.Parallel()

	for _, iso := range []runner.Isolation{runner.IsolationProcess, "", "docker"} {
		for name, call := range map[string]func(p *proxyEnv, change func()) (int, []byte){
			"handoff": func(p *proxyEnv, change func()) (int, []byte) {
				change()

				return p.runner.call(opPath(p.work.Operation, "proxy-handoff"), nil)
			},
			"session": func(p *proxyEnv, change func()) (int, []byte) {
				x := p.newExchange(p.proxyHandoff())
				change()

				return p.proxyExchange(x)
			},
			"credential": func(p *proxyEnv, change func()) (int, []byte) {
				proxy, _ := p.openProxy()
				change()

				return proxy.do(proxy.post(protocol.PathProxyUpstreamCredential, nil))
			},
		} {
			t.Run(name+"/"+string(iso), func(t *testing.T) {
				t.Parallel()

				p := newProxyEnv(t)
				p.saveProxyRule()

				status, body := call(p, func() { p.setIsolation(iso) })
				checkIsolationRefusal(t, p, status, body)
			})
		}
	}
}

// checkIsolationRefusal checks the answer of a refused path and its one denied entry.
func checkIsolationRefusal(t *testing.T, p *proxyEnv, status int, body []byte) {
	t.Helper()

	if status != http.StatusForbidden || codeOf(t, body) != protocol.ErrorIsolationRefused {
		t.Errorf("answer = %d, want 403 isolation-refused", status)
	}

	if strings.Contains(string(body), proxyPassword) {
		t.Error("the answer holds the credential of the upstream proxy")
	}

	if got := p.deniedProxy(); len(got) != 1 || got[0] != "isolation-refused" {
		t.Errorf("denied entries = %v, want one with the reason isolation-refused", got)
	}
}

// TestProxyPathsOfADamagedRuleSet damages the stored rule set before each path. The path
// refuses, gives out nothing and writes one denied entry. The handoff of a runner that
// keeps rules does not read them.
func TestProxyPathsOfADamagedRuleSet(t *testing.T) {
	t.Parallel()

	for name, call := range map[string]func(p *proxyEnv, damage func()) (int, []byte){
		"handoff of a process runner": func(p *proxyEnv, damage func()) (int, []byte) {
			p.setIsolation(runner.IsolationProcess)
			damage()

			return p.runner.call(opPath(p.work.Operation, "proxy-handoff"), nil)
		},
		"session": func(p *proxyEnv, damage func()) (int, []byte) {
			x := p.newExchange(p.proxyHandoff())
			damage()

			return p.proxyExchange(x)
		},
		"credential": func(p *proxyEnv, damage func()) (int, []byte) {
			proxy, _ := p.openProxy()
			damage()

			return proxy.do(proxy.post(protocol.PathProxyUpstreamCredential, nil))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newProxyEnv(t)
			p.saveProxyRule()

			status, body := call(p, func() {
				p.exec(
					`UPDATE proxy_rule_sets SET document = ? WHERE unit_id = ?`,
					`{"rules":[{"id":"x"}]}`,
					proxyUnitID,
				)
			})
			if status != http.StatusUnprocessableEntity || codeOf(t, body) != protocol.ErrorRulesNotRenderable {
				t.Errorf("answer = %d, want 422 rules-not-renderable", status)
			}

			if strings.Contains(string(body), proxyPassword) {
				t.Error("the answer holds the credential of the upstream proxy")
			}

			if got := p.deniedProxy(); len(got) != 1 || got[0] != "rules-not-renderable" {
				t.Errorf("denied entries = %v, want one with the reason rules-not-renderable", got)
			}
		})
	}
}

// TestProxyPathsOfAUnitWithNoRule checks that a unit with no proxy rule runs on each
// isolation, and that its proxy session gets no credential.
func TestProxyPathsOfAUnitWithNoRule(t *testing.T) {
	t.Parallel()

	for _, iso := range []runner.Isolation{runner.IsolationProcess, runner.IsolationGVisor} {
		t.Run(string(iso), func(t *testing.T) {
			t.Parallel()

			checkNoRules(t, iso)
		})
	}
}

// checkNoRules checks the proxy session of a unit with no proxy rule on the isolation iso.
func checkNoRules(t *testing.T, iso runner.Isolation) {
	t.Helper()

	p := newProxyEnv(t)
	p.setIsolation(iso)

	proxy, resp := p.openProxy()
	if len(resp.Assignment.Rules) != 0 {
		t.Errorf("rules = %+v, want none", resp.Assignment.Rules)
	}

	// No job proxy starts, so a log would never get its end mark.
	if got := p.jobs.proxyOpen; got.Session != "" {
		t.Errorf("proxy log = %+v, want none", got)
	}

	status, body := proxy.do(proxy.post(protocol.PathProxyUpstreamCredential, nil))
	if status != http.StatusNotFound || codeOf(t, body) != protocol.ErrorNoUpstream {
		t.Errorf("upstream credential = %d, want 404 no-upstream", status)
	}

	if strings.Contains(string(body), proxyPassword) {
		t.Error("the answer holds the credential of the upstream proxy")
	}

	if got := p.deniedProxy(); len(got) != 1 || got[0] != "no-proxy-rules" {
		t.Errorf("denied entries = %v, want one with the reason no-proxy-rules", got)
	}
}
