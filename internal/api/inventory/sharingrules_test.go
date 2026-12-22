package inventory_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	apiinventory "opendustpan.org/opendustpan/internal/api/inventory"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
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

	nsStore := &memNamespaceStore{namespaces: map[namespace.Name]namespace.Namespace{}}
	seedNamespace(t, nsStore)

	nsSvc, err := namespace.NewService(namespace.Config{Store: nsStore, Now: nil, Installation: "test-region"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	settings := &ruleMemory{Store: nil, rules: nil}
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
		OutputSharing: testOutputSharing(t, settings, nsStore, serviceAuthz),
		Outputs:       nil,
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
		Records:        nil,
		Moves:          nil,
		Authenticator:  subjectAuthenticator{},
		Authorizer:     routeAuthz,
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

type ruleMemory struct {
	outputshare.Store

	rules []outputshare.Rule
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

func (m *ruleMemory) Delete(
	ctx context.Context,
	obj identity.Object,
	id outputshare.ID,
	_ namespace.Fence,
	_ audit.Entry,
) error {
	if _, err := m.Get(ctx, obj, id); err != nil {
		return err
	}
	m.rules = nil
	return nil
}

const rulesBase = "/api/dustpan/v1/namespaces/acme"

// TestHeadChangesNoRule sends HEAD to each path of the rules, as a caller who may
// manage sharing. The mux gives HEAD to the route of GET. HEAD must read, and it
// must not save or remove. The store writes a rule and its audit entry in one call,
// so an unchanged list also means that no entry says that a rule changed.
func TestHeadChangesNoRule(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/units/ws-dev", "/collections/team", ""} {
		f := newRulesFixture(t, selectiveAuthorizer{deny: nil})
		url := rulesBase + path + "/sharing-rules"

		wantList := func(step, want string) {
			t.Helper()

			w := f.do(t, "alice", http.MethodGet, url, "")
			if got := w.Body.String(); w.Code != http.StatusOK || got != want {
				t.Fatalf("%s on %s left %d %s, want %s", step, url, w.Code, got, want)
			}
		}

		if w := f.do(t, "alice", http.MethodHead, url, `{"consumer":"acme"}`); w.Code != http.StatusOK {
			t.Fatalf("HEAD %s = %d, want 200", url, w.Code)
		}

		wantList("HEAD with a body", `{"rules":[]}`+"\n")

		w := f.do(t, "alice", http.MethodPost, url, `{"consumer":"acme"}`)

		var saved struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil || saved.ID == "" {
			t.Fatalf("save on %s: %d %s", url, w.Code, w.Body)
		}

		before := f.do(t, "alice", http.MethodGet, url, "").Body.String()

		if w = f.do(t, "alice", http.MethodHead, url+"/"+saved.ID, ""); w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("HEAD on one rule of %s = %d, want 405", url, w.Code)
		}

		wantList("HEAD on one rule", before)
	}
}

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
	if count != 9 {
		t.Fatalf("got %d rule routes, want 9", count)
	}
}

func TestSharingRulesRefuseABadBody(t *testing.T) {
	t.Parallel()
	f := newRulesFixture(t, selectiveAuthorizer{deny: nil})
	for _, body := range []string{`{"consumer":"principal:p-1"}`, `{"consumer":"other"}`, `{"consumer":"unit:elsewhere/ws-123"}`, `{"consumer":"elsewhere/col-123"}`, `{"consumer":"unit:other/UPPER"}`, `{"consumer":"acme","extra":true}`, `{"consumer":"acme"}{}`, strings.Repeat(" ", 2048) + `{"consumer":"acme"}`} {
		if w := f.do(t, "alice", http.MethodPost, rulesBase+"/sharing-rules", body); w.Code != 400 {
			t.Fatalf("bad rule: %d %s", w.Code, w.Body)
		}
	}
}

func TestSharingRulesNeedTheirActions(t *testing.T) {
	t.Parallel()
	for method, path := range map[string]string{http.MethodPost: "", http.MethodDelete: "/rule-1"} {
		// A new fixture for each call: the denial limiter keeps one entry for
		// each person, action and object in a window.
		f := newRulesFixture(
			t,
			selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitManageSharing: true}},
		)
		if w := f.do(t, "alice", method, rulesBase+"/sharing-rules"+path, `{"consumer":"acme"}`); w.Code != 403 {
			t.Fatalf("%s: %d %s", method, w.Code, w.Body)
		}
		checkDeniedEntries(t, f.audit, 1, identity.ActionUnitManageSharing)
	}
}

// checkDeniedEntries requires want audit entries, each with the outcome
// denied for action.
func checkDeniedEntries(t *testing.T, store *memAudit, want int, action identity.Action) {
	t.Helper()
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.entries) != want {
		t.Fatalf("audit entries: got %d, want %d: %+v", len(store.entries), want, store.entries)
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
		if w := f.do(t, "alice", http.MethodDelete, rulesBase+"/sharing-rules/"+id, ""); w.Code != 400 {
			t.Fatalf("%q: %d %s", id, w.Code, w.Body)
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
		checkDeniedEntries(t, f.audit, 1, action)
	}
}
