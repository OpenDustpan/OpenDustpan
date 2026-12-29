package server_test

import (
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

func startRouteProbe(t *testing.T, f agentFixture) (sqlite.AgentProbes, agent.ProbeRef) {
	t.Helper()
	seedAgentPending(t, f.store, agentDocWithoutItem, "probe-canary")
	rows, err := f.store.AgentConnections().PendingAll(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatal("missing pending document")
	}
	p := f.store.AgentProbes(func() time.Time { return time.Unix(1700000000, 0) })
	id, err := p.Start(t.Context(), agent.ProbeInput{Pending: &rows[0], IfMatch: 0})
	if err != nil {
		t.Fatal("start probe")
	}
	return p, id
}

func TestAgentProbeDisconnect(t *testing.T) {
	t.Parallel()
	f := allowAgent(t)
	p, id := startRouteProbe(t, f)
	rec := serveAgent(t, f.handler, http.MethodDelete, "/api/agent/connection", "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatal("want empty 204")
	}
	checkProbeWrites(t, f, 2)
	got, err := p.Get(t.Context(), id)
	if err != nil || got.State != agent.CheckCanceled {
		t.Fatal("disconnect did not cancel the probe")
	}
}

func TestAgentProbeDenied(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			denied := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionServerManageAgent: true}}
			empty := newAgentFixture(t, denied)
			f := newAgentFixture(t, denied)
			p, id := startRouteProbe(t, f)
			absent := serveAgent(t, empty.handler, method, "/api/agent/connection", "")
			rec := serveAgent(t, f.handler, method, "/api/agent/connection", "")
			if rec.Code != http.StatusForbidden || absent.Code != rec.Code ||
				absent.Body.String() != rec.Body.String() {
				t.Fatal("connection denial reveals state")
			}
			body := decodeErrorBody(t, rec)
			if body.Message != "forbidden" || body.ErrorCode != errcode.AccessDenied || body.Reauthenticate != "" {
				t.Fatal("wrong denial body")
			}
			checkProbeDenial(t, f, method)
			checkProbeWrites(t, f, 1)
			checkProbeUnchanged(t, f, p, id)
		})
	}
}

func checkProbeDenial(t *testing.T, f agentFixture, method string) {
	t.Helper()
	if len(f.audit.entries) != 1 {
		t.Fatal("want one denial")
	}
	e := f.audit.entries[0]
	if e.Namespace != audit.ServerScope || e.Outcome != audit.OutcomeDenied ||
		e.Action != string(identity.ActionServerManageAgent) ||
		e.Reason != "denied by policy on "+method+" /api/agent/connection" {
		t.Fatal("wrong denial")
	}
}

func checkProbeUnchanged(t *testing.T, f agentFixture, p agent.Probes, id agent.ProbeRef) {
	t.Helper()
	got, err := p.Get(t.Context(), id)
	if err != nil || got.State != agent.CheckPending {
		t.Fatal("denial changed probe")
	}
	rows, err := f.store.AgentConnections().PendingAll(t.Context())
	if err != nil || len(rows) != 1 || rows[0].Probe != id {
		t.Fatal("denial changed pending document")
	}
}

// The seed writes one entry. Only the allowed disconnect can add another.
func checkProbeWrites(t *testing.T, f agentFixture, count int) {
	t.Helper()
	page, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: 100, Before: 0})
	if err != nil || page.More {
		t.Fatal("cannot read the connection audit")
	}
	writes := 0
	for i := range page.Entries {
		entry := &page.Entries[i]
		if entry.Action != string(identity.ActionServerManageAgent) {
			continue
		}
		if entry.Namespace != audit.ServerScope || entry.Outcome != audit.OutcomeSuccess {
			t.Fatal("wrong connection audit entry")
		}
		writes++
	}
	if writes != count {
		t.Fatalf("connection writes = %d, want %d", writes, count)
	}
}
