package dustpan

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/placementtest"
	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Exercise each refusal with a fresh audit log and refusal limiter. The
// handler and the service share responsibility for one durable denial.
func TestMountedHoldReleaseDenials(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, token, subject, query, body string
		status                            int
		role                              string
		action                            identity.Action
		scope                             namespace.Name
	}{
		{"no namespace read", "b", "user:bob", "", holdReleaseJSON, http.StatusNotFound, "", identity.ActionNamespaceRead, "acme"},
		{"viewer", "b", "user:bob", "", holdReleaseJSON, http.StatusForbidden, access.RoleViewer, identity.ActionUnitWriteForced, "acme"},
		{"unexpected query", "a", "user:al", "?unexpected=true", holdReleaseJSON, http.StatusNotFound, "", identity.ActionUnitWriteForced, audit.ServerScope},
		{"invalid body", "a", "user:al", "", `{"reason":"private-input"}`, http.StatusBadRequest, "", identity.ActionUnitWriteForced, "acme"},
		{"stale confirmation", "a", "user:al", "", `{"jobs":["job-other"],"reason":"private-input"}`, http.StatusConflict, "", identity.ActionUnitWriteForced, "acme"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client, target, cfg := deniedHoldFixture(t, tc.role)
			data := client.call(t, target+"/release"+tc.query, holdPersonalKey(tc.token), tc.body, tc.status)
			if strings.Contains(data, "job-lost") || strings.Contains(data, "private-input") {
				t.Fatal("refusal exposed a hold or echoed input")
			}
			entries := holdDenialEntries(t, cfg, tc.scope)
			checkHoldDenial(t, entries, tc.subject, "tok-"+tc.token, tc.action)
			preview := client.call(t, target, holdPersonalKey("a"), "", http.StatusOK)
			if !strings.Contains(preview, `"job-lost"`) {
				t.Fatal("refusal changed the hold")
			}
		})
	}
}

func checkHoldDenial(t *testing.T, entries []audit.Entry, subject, token string, action identity.Action) {
	t.Helper()
	count := 0
	for i := range entries {
		e := &entries[i]
		if e.TokenID != token {
			continue
		}
		count++
		if e.Subject != subject || e.Outcome != audit.OutcomeDenied || e.Reason == "" ||
			strings.Contains(e.Reason, "private-input") ||
			e.Action != string(action) {
			t.Errorf("wrong audit: subject %s action %s outcome %s reason %q", e.Subject, e.Action, e.Outcome, e.Reason)
		}
	}
	if count != 1 {
		t.Fatalf("got %d token audit entries, want one denial", count)
	}
}

func deniedHoldFixture(t *testing.T, role string) (holdHTTPClient, string, *settings) {
	t.Helper()
	path := sqlitetest.Path(t)
	st, err := OpenStore(t.Context(), "sqlite:"+path, WithStoreInsecureTransport())
	if err != nil {
		t.Fatal(err)
	}
	srv, cfg := holdHTTPServer(t, st)
	ns := createNamespaceOverHTTP(t, srv, st, "acme")
	ws, err := srv.workspaces.Create(
		t.Context(),
		workspace.Ref{Namespace: ns.Name, Name: "web"},
		placementtest.Workspace(t, st, ns.Fence()),
	)
	if err != nil {
		t.Fatal(err)
	}
	seedCLIHold(t, path)
	client := holdHTTPClient{handler: srv.Handler()}
	target := "/api/dustpan/v1/namespaces/acme/units/" + ws.ID.String() + "/change-hold"

	if role != "" {
		obj := identity.NamespaceObject(ns.Name)
		fence, entry := storetest.GrantWrite(t, st, obj, ns.CreatedAt, "grant:test")
		grants, ok := st.StorePorts.(access.Store)
		if !ok {
			t.Fatal("missing access store")
		}
		var g access.Grant
		g.CreatedAt, g.Object, g.ID, g.Role = ns.CreatedAt, obj, "grt-viewer-test", role
		g.CreatedBy, g.Subject.Kind, g.Subject.ID = "admin", access.SubjectPrincipal, "prn-other"
		if err = grants.CreateGrant(t.Context(), g, fence, entry, nil); err != nil {
			t.Fatal(err)
		}
	}
	return client, target, cfg
}

func holdDenialEntries(t *testing.T, cfg *settings, scope namespace.Name) []audit.Entry {
	t.Helper()
	log, err := auditStoreOf(cfg)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := log.List(t.Context(), scope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatal(err)
	}
	return entries.Entries
}

// ADR 382 requires repeatable domain denials to use the same limiter as
// the HTTP guard. A stale release can be retried while the hold stays open.
func TestMountedHoldReleaseAggregatesStaleDenials(t *testing.T) {
	t.Parallel()
	client, target, cfg := deniedHoldFixture(t, "")
	const body = `{"jobs":["job-other"],"reason":"private-input"}`
	before := cfg.denialLimiter.Len()
	for range 2 {
		client.call(t, target+"/release", holdPersonalKey("a"), body, http.StatusConflict)
		entries := holdDenialEntries(t, cfg, "acme")
		checkHoldDenial(t, entries, "user:al", "tok-a", identity.ActionUnitWriteForced)
	}
	if cfg.denialLimiter.Len() != before+1 {
		t.Fatal("stale release bypassed the shared denial limiter")
	}
}
