package runnerapi_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/proxysessionsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// Change only one reference, after the previous gate has succeeded.
func TestProxyExportRefusal(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*proxyEnv) func() (int, []byte){
		"handoff": func(p *proxyEnv) func() (int, []byte) {
			return func() (int, []byte) { return p.runner.call(opPath(p.work.Operation, "proxy-handoff"), nil) }
		},
		"session": func(p *proxyEnv) func() (int, []byte) {
			x := p.newExchange(p.proxyHandoff())
			return func() (int, []byte) { return p.proxyExchange(x) }
		},
		"upstream": func(p *proxyEnv) func() (int, []byte) {
			proxy, _ := p.openProxy()
			return func() (int, []byte) { return proxy.do(proxy.post(protocol.PathProxyUpstreamCredential, nil)) }
		},
	} {
		for _, field := range []string{"credential", "clientCertificate", "serverTrust"} {
			t.Run(name+"/"+field, func(t *testing.T) {
				t.Parallel()
				p := newProxyEnv(t)
				p.saveProxyRule()
				call := prepare(p)
				before := len(p.auditEntries())
				doc := `{"rules":[{"id":"rulecanary","operations":["plan"],"host":"hostcanary.example.com",` +
					`"mode":"inspect","methods":["GET"],"paths":["/v1/**"],"` + field + `":"exportcanary"}]}`
				p.exec("UPDATE proxy_rule_sets SET document = ? WHERE unit_id = ?", doc, proxyUnitID)
				status, body := call()
				if status != http.StatusUnprocessableEntity || codeOf(t, body) != protocol.ErrorRulesNotRenderable {
					t.Errorf("status = %d, want 422 rules-not-renderable", status)
				}
				checkExportDenial(t, p, before, body)
			})
		}
	}
}

func checkExportDenial(t *testing.T, p *proxyEnv, before int, body []byte) {
	t.Helper()
	var response map[string]string
	decode(t, body, &response)
	if len(response) != 2 || response["message"] != proxysessionsvc.ErrRulesNotRenderable.Error() {
		t.Error("unexpected error message or extra response fields")
	}

	entries := p.auditEntries()
	if len(entries) != before+1 {
		t.Fatalf("audit delta = %d, want one", len(entries)-before)
	}
	e := &entries[before]
	rule := runner.AuditRules()[runner.EventHandoffRefused]
	if e.Namespace != "acme" || e.JobID != p.work.Job || e.Action != string(rule.Action) || e.Kind != rule.Kind ||
		e.Outcome != audit.OutcomeDenied || e.Reason != "rules-not-renderable" {
		t.Error("wrong refusal scope, event or reason")
	}
	checkDeniedChanges(t, e)
	checkExportMarkers(t, body, e)
}

func checkDeniedChanges(t *testing.T, e *audit.Entry) {
	t.Helper()
	if len(e.Changes) != 3 || e.Changes[0].Key != "event" || e.Changes[0].New != string(runner.EventHandoffRefused) ||
		e.Changes[1].Key != "reason" || e.Changes[1].New != e.Reason || e.Changes[2].Key != "kind" || e.Changes[2].New != string(runner.SessionKindProxy) {
		t.Error("unexpected denial metadata")
	}
}

func checkExportMarkers(t *testing.T, body []byte, e *audit.Entry) {
	t.Helper()
	for _, marker := range []string{"canary", proxyPassword, proxyUser, proxyUpstreamURL} {
		if strings.Contains(string(body), marker) || strings.Contains(fmt.Sprintf("%+v", e), marker) {
			t.Error("response or audit exposed rule or upstream data")
		}
	}
}
