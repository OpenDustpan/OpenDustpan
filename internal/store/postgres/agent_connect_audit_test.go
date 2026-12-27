package postgres_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestConnectAppendsInEachNamespace connects the agent with a grant on each of two
// namespaces. The entry of each grant goes to the audit log of its namespace, so the
// connect uses the lock that the check of that grant took.
func TestConnectAppendsInEachNamespace(t *testing.T) {
	t.Parallel()

	s := openUnitStateStore(t)
	seedServerPerson(t, s, "prn-a")

	p := serverPerson("prn-agent", principal.AgentSubject)
	p.Kind = principal.KindAgent

	names := []namespace.Name{"beta", "acme"}
	entries := make([]audit.Entry, 0, 3+len(names))
	entries = append(
		entries,
		storetest.ServerChange(serverAuditAt(), principal.Ref(p.ID)),
		storetest.ServerChange(serverAuditAt(), "agent:"+p.ID),
		storetest.ServerChange(serverAuditAt(), "agent:"+p.ID+"#sponsor:prn-a"),
	)
	grants := make([]agent.GrantWrite, 0, len(names))
	before := make(map[namespace.Name]int, len(names))

	for _, name := range names {
		fence, err := (&jobDomain{s: s}).CreateNamespace(t.Context(), name)
		if err != nil {
			t.Fatalf("CreateNamespace(%s) = %v", name, err)
		}

		g := mixedGrant(0)
		g.Object, g.Role = identity.NamespaceObject(name), access.RoleAgentTools
		g.Subject.ID = p.ID

		e := mixedGrantEntry(g)
		e.Namespace = name

		allow := func(context.Context, access.GrantReads) error { return nil }
		grants = append(grants, agent.GrantWrite{Grant: g, Fence: fence, Check: allow})
		entries = append(entries, e)
		before[name] = postgres.AuditCountForTest(t, s, name)
	}

	w, err := agent.NewConnectWrite(p, []string{"prn-a"}, grants, entries)
	if err != nil {
		t.Fatalf("NewConnectWrite = %v", err)
	}

	if err = s.ConnectModel(t.Context(), w); err != nil {
		t.Fatalf("ConnectModel = %v", err)
	}

	for _, name := range names {
		if got := postgres.AuditCountForTest(t, s, name) - before[name]; got != 1 {
			t.Errorf("audit entries of %s = %d more, want 1", name, got)
		}
	}
}
