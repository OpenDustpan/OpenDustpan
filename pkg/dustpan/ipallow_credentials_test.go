package dustpan_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

type countedStackReads struct {
	*sqlite.Store

	reads *atomic.Int64
}

func (s countedStackReads) GetStack(ctx context.Context, ref stack.Ref) (stack.Stack, error) {
	s.reads.Add(1)

	return s.Store.GetStack(ctx, ref)
}

func TestIPAllowlistJobToken(t *testing.T) {
	t.Parallel()

	var reads atomic.Int64
	env := setupJobGate(t, func(st *sqlite.Store) (time.Time, []dustpan.Option) {
		dustpan.SeedInstallationList(t, st, dustpan.OpenInstallationList)
		now := time.Date(2026, time.October, 8, 21, 0, 0, 0, time.UTC)

		return now, []dustpan.Option{
			dustpan.WithIPAllowlists(true),
			dustpan.WithIPAllowlistStore(st),
			dustpan.WithStackStore(countedStackReads{Store: st, reads: &reads}),
		}
	})
	env.bindJobToStack(t)
	st := env.f.store
	seedIPNamespaceList(t, st, "acme")
	checkNamespaceCredential(t, env.f.server.Config.Handler, st, namespaceCredential{
		reads:         reads.Load,
		path:          "/api/stacks/acme/web/prod",
		authorization: "token " + env.token,
		action:        "namespace:read",
		reason:        "denied by policy on GET /api/stacks/{namespace}/{project}/{stack}",
		subject:       "alice",
	})
}

type namespaceCredential struct {
	reads                                        func() int64
	path, authorization, action, reason, subject string
}

func checkNamespaceCredential(t *testing.T, handler http.Handler, st *sqlite.Store, cred namespaceCredential) {
	t.Helper()

	const outside = "192.0.2.10"
	const inside = "198.51.100.7"
	const refusal = `{"message":"forbidden","code":403,"errorCode":"access.ip-not-allowed"}`

	get := func(addr string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, cred.path, nil)
		req.RemoteAddr = addr + ":4000"
		req.Header.Set("Authorization", cred.authorization)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		return rec
	}

	before := cred.reads()
	denied := get(outside)
	if denied.Code != http.StatusForbidden || strings.TrimSpace(denied.Body.String()) != refusal {
		t.Fatalf("outside the list: status %d, want 403 with only the IP refusal", denied.Code)
	}
	if cred.reads() != before || denied.Header().Get("ETag") != "" {
		t.Fatal("refusal read the resource or returned its revision")
	}
	checkCredentialDenial(t, st, outside, cred)

	if allowed := get(inside); allowed.Code != http.StatusOK {
		t.Fatalf("inside the list: status %d, want 200", allowed.Code)
	}
	if cred.reads() == before {
		t.Fatal("allowed request did not read the resource")
	}
	requireNoDenial(t, st, inside)
}

// checkCredentialDenial checks all entries for the client, including successes.
func checkCredentialDenial(t *testing.T, st *sqlite.Store, addr string, cred namespaceCredential) {
	t.Helper()

	count := 0
	for _, scope := range []namespace.Name{"acme", audit.ServerScope} {
		page, err := st.List(t.Context(), scope, audit.Page{Size: audit.MaxPageSize, Before: 0})
		if err != nil {
			t.Fatal("cannot read the audit entries")
		}

		for i := range page.Entries {
			e := &page.Entries[i]
			if e.SourceIP != addr {
				continue
			}
			count++
			if scope != "acme" || e.Outcome != audit.OutcomeDenied || e.Action != cred.action ||
				e.Reason != cred.reason || e.Subject != cred.subject {
				t.Fatal("unexpected audit entry for the refused request")
			}
		}
	}
	if count != 1 {
		t.Fatalf("audit entries for the refused request = %d, want 1", count)
	}
}
