package inventory_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc/headertest"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/identity"
)

// revocable refuses each action after revoked is set.
type revocable struct {
	selectiveAuthorizer

	revoked *atomic.Bool
}

func (a revocable) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	if a.revoked.Load() {
		return identity.ErrDenied
	}

	return nil
}

// lostRecords loses the record of each request before its answer is stored.
type lostRecords struct{ idempotency.Store }

func (lostRecords) Complete(context.Context, idempotency.Ref, string, idempotency.Answer) error {
	return idempotency.ErrLost
}

// keyedRules is a fixture whose server keeps replay records.
type keyedRules struct {
	lockFixture

	rules   *ruleMemory
	revoked *atomic.Bool
}

func newKeyedRules(t *testing.T, records idempotency.Store) keyedRules {
	t.Helper()

	reader, _ := producerReader(t, nil)
	rules, revoked := newRuleMemory(), &atomic.Bool{}
	rules.records = records

	return keyedRules{
		lockFixture: newRulesFixtureOf(t, rulesSetup{
			route: revocable{
				selectiveAuthorizer: selectiveAuthorizer{deny: nil},
				revoked:             revoked,
			},
			service: selectiveAuthorizer{deny: nil},
			outputs: reader,
			records: records,
			rules:   rules,
		}),
		rules: rules, revoked: revoked,
	}
}

// keyedPut is one change of a rule with the headers of the request.
type keyedPut struct{ user, path, body, version, key string }

func (f keyedRules) put(t *testing.T, c keyedPut) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, c.path, strings.NewReader(c.body))
	req.Header.Set("Authorization", "token "+c.user+"-token")
	req.Header.Set("If-Match", c.version)
	req.Header.Set("Idempotency-Key", c.key)

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)

	return rec
}

// wantRefused requires a refusal that is not a replay.
func wantRefused(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()

	if w.Code != status || !strings.Contains(w.Body.String(), `"`+code+`"`) ||
		w.Header().Get("Idempotent-Replayed") != "" {
		t.Fatalf("answer = %d %s, want %d %s and no replay", w.Code, w.Body, status, code)
	}
}

// ruleOn saves a rule and returns the first change of it.
func (f keyedRules) ruleOn(t *testing.T, path string) keyedPut {
	t.Helper()

	saved := readRule(t, f.do(t, "alice", http.MethodPost, path, `{"consumer":"acme"}`), http.StatusCreated)

	return keyedPut{
		user:    "alice",
		path:    path + "/" + saved.ID,
		body:    `{"outputs":["greeting"]}`,
		version: `"1"`,
		key:     "k",
	}
}

// recorded returns the answer that w holds.
func recorded(w *httptest.ResponseRecorder) headertest.Answer {
	return headertest.Answer{Status: w.Code, Header: w.Header(), Body: w.Body.String()}
}

// TestRuleChangeReplay sends the change of a rule of each producer two times with
// one key. The repeat gets the same answer, although the rule has another version
// now, and it writes no second audit entry.
func TestRuleChangeReplay(t *testing.T) {
	t.Parallel()

	for path, operation := range map[string]string{
		unitRules: "replaceUnitSharingRule",
		rulesBase + "/collections/team/sharing-rules": "replaceCollectionSharingRule",
		rulesBase + "/sharing-rules":                  "replaceNamespaceSharingRule",
	} {
		f := newKeyedRules(t, idempotencytest.NewMemory())
		change := f.ruleOn(t, path)

		first := f.put(t, change)
		if first.Code != http.StatusOK || first.Header().Get("ETag") != `"2"` ||
			first.Header().Get("Idempotent-Replayed") != "" {
			t.Fatalf("PUT %s = %d %v %s", path, first.Code, first.Header(), first.Body)
		}

		again := f.put(t, change)
		if again.Code != first.Code || again.Body.String() != first.Body.String() ||
			again.Header().Get("ETag") != `"2"` || again.Header().Get("Content-Type") != "application/json" ||
			again.Header().Get("Idempotent-Replayed") != "true" {
			t.Fatalf(
				"repeat of PUT %s = %d %v %s, want a replay of %s",
				path,
				again.Code,
				again.Header(),
				again.Body,
				first.Body,
			)
		}

		if n := len(f.rules.changes); n != 1 {
			t.Errorf("PUT %s two times wrote %d audit entries, want 1", path, n)
		}

		headertest.CheckRecord(t, operation, recorded(first), recorded(again))
	}
}

// TestRuleChangeKeptAnswerHasNoState proves that the answer that a repeat gets tells
// nothing about the state of the producer: the caller of the repeat may have no right
// to read it. The same change with no key shows the states.
func TestRuleChangeKeptAnswerHasNoState(t *testing.T) {
	t.Parallel()

	f := newKeyedRules(t, idempotencytest.NewMemory())
	change := f.ruleOn(t, unitRules)
	change.body = `{"outputs":["greeting","token","gone"]}`

	const states = `"outputs":[{"name":"gone","state":"unknown"},{"name":"greeting","state":"unknown"},` +
		`{"name":"token","state":"unknown"}],"secretOutputs":[],"warnings":[]`

	for _, turn := range []string{"first", "repeat"} {
		if w := f.put(t, change); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), states) {
			t.Fatalf("%s answer = %d %s, want no state", turn, w.Code, w.Body)
		}
	}

	plain := f.doVersion(t, http.MethodPut, change.path, change.body, `"2"`)
	for _, want := range []string{`"state":"plain"`, `"state":"secret"`, `"state":"not-found"`} {
		if !strings.Contains(plain.Body.String(), want) {
			t.Errorf("the answer with no key has no %s: %s", want, plain.Body)
		}
	}
}

// TestRuleChangeKeyOfAnotherPrincipal sends the request of one principal, with its key,
// as another one. It is a new request, so the old version refuses it.
func TestRuleChangeKeyOfAnotherPrincipal(t *testing.T) {
	t.Parallel()

	f := newKeyedRules(t, idempotencytest.NewMemory())
	change := f.ruleOn(t, unitRules)

	if w := f.put(t, change); w.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", w.Code, w.Body)
	}

	change.user = "bob"
	wantRefused(t, f.put(t, change), http.StatusPreconditionFailed, errcode.RequestPreconditionFailed)
}

// TestRuleChangeLargeBodyWithAKey proves that the route itself refuses a body over its
// limit, also with a key.
func TestRuleChangeLargeBodyWithAKey(t *testing.T) {
	t.Parallel()

	f := newKeyedRules(t, idempotencytest.NewMemory())
	change := f.ruleOn(t, unitRules)
	change.body = `{"outputs":["` + strings.Repeat("a", 600<<10) + `"]}`

	wantRefused(t, f.put(t, change), http.StatusRequestEntityTooLarge, errcode.RequestBodyTooLarge)
}

// TestRuleChangeKeyRefusals sends requests that must get no stored answer.
func TestRuleChangeKeyRefusals(t *testing.T) {
	t.Parallel()

	f := newKeyedRules(t, idempotencytest.NewMemory())
	change := f.ruleOn(t, unitRules)

	if w := f.put(t, change); w.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", w.Code, w.Body)
	}

	other := change
	other.body = `{"outputs":["token"]}`
	wantRefused(t, f.put(t, other), http.StatusUnprocessableEntity, errcode.RequestIdempotencyKeyReused)

	other = change
	other.version = `"2"`
	wantRefused(t, f.put(t, other), http.StatusUnprocessableEntity, errcode.RequestIdempotencyKeyReused)

	other = change
	other.key = strings.Repeat("k", idempotency.MaxKeyLength+1)
	wantRefused(t, f.put(t, other), http.StatusBadRequest, errcode.RequestIdempotencyKeyInvalid)

	other = change
	other.key = "new"
	wantRefused(t, f.put(t, other), http.StatusPreconditionFailed, errcode.RequestPreconditionFailed)

	// A request that another version refused frees its key, so the corrected request can use it.
	other.version = `"2"`
	if w := f.put(t, other); w.Code != http.StatusOK {
		t.Fatalf("the corrected request = %d %s, want 200", w.Code, w.Body)
	}

	f.revoked.Store(true)
	wantRefused(t, f.put(t, change), http.StatusForbidden, errcode.AccessDenied)

	if n := len(f.rules.changes); n != 2 {
		t.Errorf("%d audit entries, want 2", n)
	}
}

// TestRuleChangeLostKey proves that a change whose key another request took
// changes nothing.
func TestRuleChangeLostKey(t *testing.T) {
	t.Parallel()

	f := newKeyedRules(t, lostRecords{idempotencytest.NewMemory()})
	change := f.ruleOn(t, unitRules)

	wantRefused(t, f.put(t, change), http.StatusConflict, errcode.RequestIdempotencyKeyLost)

	if len(f.rules.changes) != 0 || f.rules.rules[0].Version != 1 {
		t.Errorf("the lost request wrote %+v", f.rules.rules[0])
	}
}

// TestRuleChangeWithNoRecords proves that a server with no replay records
// refuses the key and changes nothing.
func TestRuleChangeWithNoRecords(t *testing.T) {
	t.Parallel()

	f := newKeyedRules(t, nil)
	change := f.ruleOn(t, unitRules)

	wantRefused(t, f.put(t, change), http.StatusBadRequest, errcode.RequestIdempotencyKeyUnavailable)

	if len(f.rules.changes) != 0 {
		t.Error("the refused request changed the rule")
	}
}

// TestRuleChangeDeniedByTheService lets the route allow the change and the rule
// service deny it, with a key. The denial writes one entry, and the key keeps no
// answer that changes the refusal of a repeat.
func TestRuleChangeDeniedByTheService(t *testing.T) {
	t.Parallel()

	records, rules := idempotencytest.NewMemory(), newRuleMemory()
	rules.records = records
	reader, _ := producerReader(t, nil)
	f := keyedRules{
		lockFixture: newRulesFixtureOf(t, rulesSetup{
			route:   selectiveAuthorizer{deny: nil},
			service: selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitManageSharing: true}},
			outputs: reader, records: records, rules: rules,
		}),
		rules: rules, revoked: nil,
	}
	change := keyedPut{user: "alice", path: unitRules + "/rule-1", body: `{}`, version: `"1"`, key: "k"}

	wantRefused(t, f.put(t, change), http.StatusForbidden, errcode.AccessDenied)
	checkDeniedEntry(t, f.audit, identity.ActionUnitManageSharing)
	wantRefused(t, f.put(t, change), http.StatusForbidden, errcode.AccessDenied)
}
