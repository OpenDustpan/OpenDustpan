package inventory_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	apiinventory "opendustpan.org/opendustpan/internal/api/inventory"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

func newRulesFixture(t *testing.T, routeAuthz identity.Authorizer) lockFixture {
	t.Helper()
	return newRulesFixtureWith(t, routeAuthz, selectiveAuthorizer{deny: nil})
}

// newRulesFixtureWith returns a handler whose routes ask routeAuthz, and whose
// rule service asks serviceAuthz.
func newRulesFixtureWith(t *testing.T, routeAuthz, serviceAuthz identity.Authorizer) lockFixture {
	t.Helper()

	return newRulesFixtureWithOutputs(t, routeAuthz, serviceAuthz, nil)
}

// newRulesFixtureWithOutputs also takes the reader of the outputs of the
// producer.
func newRulesFixtureWithOutputs(
	t *testing.T, routeAuthz, serviceAuthz identity.Authorizer, outputs *outputsharesvc.Reader,
) lockFixture {
	t.Helper()

	return newRulesFixtureOf(t, rulesSetup{
		route: routeAuthz, service: serviceAuthz, outputs: outputs, records: nil, rules: newRuleMemory(),
	})
}

// rulesSetup is what a fixture of the sharing rules takes.
type rulesSetup struct {
	route, service identity.Authorizer
	outputs        *outputsharesvc.Reader
	records        idempotency.Store
	rules          *ruleMemory
}

func newRulesFixtureOf(t *testing.T, in rulesSetup) lockFixture {
	t.Helper()

	nsStore := &memNamespaceStore{namespaces: map[namespace.Name]namespace.Namespace{}}
	seedNamespace(t, nsStore)

	nsSvc, err := namespace.NewService(namespace.Config{Store: nsStore, Now: nil, Installation: "test-region"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	cols := testCollectionService(t, nsStore)
	name, err := collection.ParseName("team")
	if err != nil {
		t.Fatal(err)
	}
	var actor audit.Entry
	actor.Subject = "alice"
	_, err = cols.Create(
		t.Context(),
		collection.Ref{Namespace: "acme", Name: name},
		actor,
	)
	if err != nil {
		t.Fatal(err)
	}
	auditStore := &memAudit{mu: sync.Mutex{}, entries: nil}

	handler, err := newCheckedHandler(t, apiinventory.Config{
		AddressGate:   nil,
		Placements:    nil,
		OutputSharing: testOutputSharing(t, in.rules, nsStore, in.service),
		Outputs:       in.outputs,
		Views:         nil,
		Namespaces:    nsSvc,
		Units: &memReader{
			entries: map[namespace.Name][]coreinventory.Entry{
				"acme": {outputsEntry("acme", "opentofu", "dev", "ws-dev")},
			},
			err: nil,
		},
		Deleted:        &memDeleted{entries: nil},
		History:        nil,
		Lifecycles:     testLifecycles(),
		ReadScope:      fixedScope{err: nil, ids: nil, all: true},
		Collections:    cols,
		Locks:          nil,
		Records:        in.records,
		Moves:          nil,
		Authenticator:  subjectAuthenticator{},
		Authorizer:     in.route,
		Audit:          orTestAudit(auditStore),
		OnAuditFailure: nil,
		DenialLimiter:  nil,
		Sessions:       nil,
		PublicURL:      "",
		Logger:         slog.New(slog.DiscardHandler),
		Now:            nil,
		StateGuard:     stategate.Off("the test keeps no gates"),
	})
	if err != nil {
		t.Fatalf("inventory handler: %v", err)
	}

	return lockFixture{handler: handler, store: nil, audit: auditStore}
}

// busyOutput is the name of an output. In ruleMemory, somebody else changes a
// rule that shares it before each removal.
const busyOutput = "busy"

type ruleMemory struct {
	outputshare.Store

	rules []outputshare.Rule
	// changes are the audit entries of the changes of a rule.
	changes []audit.Entry
	// records keeps the answers of the requests with a key.
	records idempotency.Store
}

func newRuleMemory() *ruleMemory {
	return &ruleMemory{Store: nil, rules: nil, changes: nil, records: nil}
}

func (m *ruleMemory) Put(_ context.Context, r outputshare.Rule, _ namespace.Fence, _ audit.Entry) error {
	if err := r.Validate(); err != nil {
		return err
	}
	m.rules = append(m.rules, r)
	return nil
}

func (m *ruleMemory) List(_ context.Context, obj identity.Object) ([]outputshare.Rule, error) {
	if len(m.rules) > 0 && m.rules[0].Producer != obj {
		return nil, outputshare.ErrUnknownObject
	}
	return m.rules, nil
}

func (m *ruleMemory) Get(_ context.Context, _ identity.Object, id outputshare.ID) (outputshare.Rule, error) {
	for i := range m.rules {
		r := &m.rules[i]
		if r.ID == id {
			return *r, nil
		}
	}
	return outputshare.Rule{}, outputshare.ErrNotFound
}

func (m *ruleMemory) Replace(
	ctx context.Context, c outputshare.Change, _ namespace.Fence, e audit.Entry,
) (outputshare.Rule, error) {
	rule, err := m.Get(ctx, c.Producer, c.ID)
	if err != nil {
		return rule, err
	}
	if rule.Version != c.Version {
		return outputshare.Rule{}, outputshare.ErrConflict
	}
	rule.Shares, rule.Version = c.Shares, rule.Version+1
	if done, ok := idempotency.CompletionFrom(ctx); ok {
		err = done.Finish(rule, func(token string, a idempotency.Answer) error {
			return m.records.Complete(ctx, done.Ref, token, a)
		})
		if err != nil {
			return outputshare.Rule{}, err
		}
	}
	m.rules, m.changes = []outputshare.Rule{rule}, append(m.changes, e)
	return rule, nil
}

func (m *ruleMemory) Delete(
	ctx context.Context,
	r outputshare.Removal,
	_ namespace.Fence,
	_ audit.Entry,
) error {
	rule, err := m.Get(ctx, r.Producer, r.ID)
	if err != nil {
		return err
	}
	if rule.Version != r.Version || slices.Contains(rule.Shares.Plain(), busyOutput) {
		return outputshare.ErrConflict
	}
	m.rules = nil
	return nil
}

const rulesBase = "/api/dustpan/v1/namespaces/acme"

func TestSharingRulesRoundTrip(t *testing.T) {
	t.Parallel()
	for target, path := range map[string]string{"acme/team": "/units/ws-dev", "opentofu:acme/dev": "/collections/team", "acme": ""} {
		f := newRulesFixture(t, selectiveAuthorizer{deny: nil})
		url := rulesBase + path + "/sharing-rules"
		w := f.do(t, "alice", http.MethodPost, url, `{"consumer":"`+target+`"}`)
		var saved struct {
			ID string `json:"id"`
		}
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &saved) != nil || saved.ID == "" {
			t.Fatalf("save %s: %d %s", target, w.Code, w.Body)
		}
		w = f.do(t, "alice", http.MethodGet, url, "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), saved.ID) {
			t.Fatalf("list: %d %s", w.Code, w.Body)
		}
		w = f.do(t, "alice", http.MethodDelete, url+"/"+saved.ID, "")
		if w.Code != 204 {
			t.Fatalf("delete: %d %s", w.Code, w.Body)
		}
	}
}

func TestSharingRulesRoutesDeclareActions(t *testing.T) {
	t.Parallel()
	f := newRulesFixture(t, selectiveAuthorizer{deny: nil})
	count := 0
	for _, r := range f.handler.Routes() {
		if !strings.Contains(r.Path, "/sharing-rules") {
			continue
		}
		count++
		want := identity.ActionUnitManageSharing
		if r.Method == http.MethodGet {
			want = identity.ActionNamespaceReadAccess
			if strings.Contains(r.Path, "/collections/") {
				want = identity.ActionCollectionReadAccess
			}
			if strings.Contains(r.Path, "/units/") {
				want = identity.ActionUnitReadAccess
			}
		}
		if len(r.Actions) != 1 || r.Actions[0] != want {
			t.Errorf("%s %s: %v want %s", r.Method, r.Path, r.Actions, want)
		}
	}
	if count != 15 {
		t.Fatalf("got %d rule routes, want 15", count)
	}
}

func TestSharingRulesRefuseABadBody(t *testing.T) {
	t.Parallel()
	f := newRulesFixture(t, selectiveAuthorizer{deny: nil})
	for _, body := range []string{`{"consumer":"principal:p-1"}`, `{"consumer":"other"}`, `{"consumer":"unit:elsewhere/ws-123"}`, `{"consumer":"elsewhere/col-123"}`, `{"consumer":"unit:other/UPPER"}`, `{"consumer":"acme","extra":true}`, `{"consumer":"acme"}{}`} {
		if w := f.do(t, "alice", http.MethodPost, rulesBase+"/sharing-rules", body); w.Code != 400 {
			t.Fatalf("bad rule: %d %s", w.Code, w.Body)
		}
	}
}

func TestSharingRulesNeedTheirActions(t *testing.T) {
	t.Parallel()
	for method, path := range map[string]string{http.MethodPost: "", http.MethodDelete: "/rule-1", http.MethodPut: "/rule-1"} {
		// A new fixture for each call: the denial limiter keeps one entry for
		// each person, action and object in a window.
		f := newRulesFixture(
			t,
			selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitManageSharing: true}},
		)
		if w := f.do(t, "alice", method, rulesBase+"/sharing-rules"+path, `{"consumer":"acme"}`); w.Code != 403 {
			t.Fatalf("%s: %d %s", method, w.Code, w.Body)
		}
		checkDeniedEntry(t, f.audit, identity.ActionUnitManageSharing)
	}
}

// checkDeniedEntry requires one audit entry, with the outcome denied for action.
func checkDeniedEntry(t *testing.T, store *memAudit, action identity.Action) {
	t.Helper()
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.entries) != 1 {
		t.Fatalf("audit entries: got %d, want 1: %+v", len(store.entries), store.entries)
	}
	for i := range store.entries {
		e := &store.entries[i]
		if e.Outcome != audit.OutcomeDenied || e.Action != string(action) || e.Subject != "alice" ||
			e.Namespace != "acme" {
			t.Fatalf("audit entry %d: %+v", i, e)
		}
	}
}

// TestSharingRulesRefuseABadRuleID lets the route allow the removal and the
// rule service deny it. Only the check of the handler answers 400 for a bad
// rule ID; without it, the service answers 403.
func TestSharingRulesRefuseABadRuleID(t *testing.T) {
	t.Parallel()
	f := newRulesFixtureWith(
		t,
		selectiveAuthorizer{deny: nil},
		selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitManageSharing: true}},
	)
	for _, id := range []string{"UPPER", "rule.1", "rule%20one", "rule%0A1", "rule%2F..", strings.Repeat("a", outputshare.MaxIDBytes+1)} {
		for _, method := range []string{http.MethodDelete, http.MethodPut} {
			w := f.doVersion(t, method, rulesBase+"/sharing-rules/"+id, `{}`, `"1"`)
			if w.Code != 400 {
				t.Fatalf("%s %q: %d %s", method, id, w.Code, w.Body)
			}
		}
	}
}

func TestSharingRulesHostile(t *testing.T) {
	t.Parallel()
	for path, action := range map[string]identity.Action{"": identity.ActionNamespaceReadAccess, "/collections/team": identity.ActionCollectionReadAccess, "/units/ws-dev": identity.ActionUnitReadAccess} {
		f := newRulesFixture(t, selectiveAuthorizer{deny: map[identity.Action]bool{action: true}})
		if w := f.do(t, "alice", http.MethodGet, rulesBase+path+"/sharing-rules", ""); w.Code != 403 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		checkDeniedEntry(t, f.audit, action)
		f = newRulesFixture(t, selectiveAuthorizer{deny: map[identity.Action]bool{action: true}})
		if w := f.do(t, "alice", http.MethodGet, rulesBase+path+"/sharing-rules/rule-1", ""); w.Code != 403 {
			t.Fatalf("one rule of %s: %d %s", path, w.Code, w.Body)
		}
		checkDeniedEntry(t, f.audit, action)
	}
}

// TestSharingRulesRefuseAWrappedEnd proves that a body with a complete rule is refused
// when its last read fails with an error that wraps io.EOF.
func TestSharingRulesRefuseAWrappedEnd(t *testing.T) {
	t.Parallel()

	f := newRulesFixture(t, selectiveAuthorizer{deny: nil})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, rulesBase+"/sharing-rules", io.MultiReader(
		strings.NewReader(`{"consumer":"acme"}`), iotest.ErrReader(fmt.Errorf("the connection ended: %w", io.EOF)),
	))
	req.Header.Set("Authorization", "token alice-token")

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("answer = %d %s, want 400", rec.Code, rec.Body)
	}
}
