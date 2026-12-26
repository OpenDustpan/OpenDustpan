package inventory_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// doVersion sends a request of alice with an If-Match header. An empty version
// sends none.
func (f lockFixture) doVersion(t *testing.T, method, target, body, version string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "token alice-token")

	if version != "" {
		req.Header.Set("If-Match", version)
	}

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)

	return rec
}

// ruleDoc is a rule as a client reads it.
type ruleDoc struct {
	ID            string           `json:"id"`
	EachPlain     bool             `json:"sharesEachPlainOutput"`
	Outputs       []ruleOutputDoc  `json:"outputs"`
	SecretOutputs []ruleOutputDoc  `json:"secretOutputs"`
	Warnings      []ruleWarningDoc `json:"warnings"`
}

type ruleWarningDoc struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

type ruleOutputDoc struct {
	Name           string `json:"name"`
	State          string `json:"state"`
	ValueDelivered *bool  `json:"valueDelivered"`
}

func readRule(t *testing.T, w *httptest.ResponseRecorder, status int) ruleDoc {
	t.Helper()

	var doc ruleDoc
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &doc) != nil || doc.ID == "" {
		t.Fatalf("answer = %d %s, want %d with a rule", w.Code, w.Body, status)
	}

	return doc
}

// lines returns the outputs of a rule as "name:state".
func lines(outputs []ruleOutputDoc) string {
	texts := make([]string, len(outputs))
	for i := range outputs {
		texts[i] = outputs[i].Name + ":" + outputs[i].State
	}

	return strings.Join(texts, " ")
}

const unitRules = rulesBase + "/units/ws-dev/sharing-rules"

// allowedReads is a checker that allows each read.
type allowedReads struct{}

func (allowedReads) CheckRead(context.Context, *outputshare.ReadRequest) (outputshare.Decision, error) {
	return outputshare.Unfiltered(outputshare.ReadByPrincipal, false), nil
}

// producerReader reads a state with the plain output greeting and the secret
// output token. fail makes the read of the state fail.
func producerReader(t *testing.T, fail error) (*outputsharesvc.Reader, *outputsSource) {
	t.Helper()

	source := &outputsSource{
		after: nil,
		mu:    sync.Mutex{},
		moved: false,
		fail:  fail,
		reads: 0,
		stored: []outputshare.Output{
			{Name: "greeting", Secret: false, Value: json.RawMessage(`"hello"`), HoldsSecret: false},
			{Name: "token", Secret: true, Value: json.RawMessage(`"s3cr3t"`), HoldsSecret: false},
		},
	}

	reader, err := outputsharesvc.NewReader(outputsharesvc.ReaderConfig{
		States: &outputsStates{
			ids: map[string]bool{"ws-dev": true}, encrypted: map[string]bool{},
			empty: map[string]bool{}, stateID: "state-1",
		},
		Checker: allowedReads{},
		Sources: map[string]outputshare.Outputs{"opentofu": source},
	})
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}

	return reader, source
}

// wantRule requires the outputs of a rule and the version in the ETag header.
func wantRule(t *testing.T, w *httptest.ResponseRecorder, status int, want, version string) ruleDoc {
	t.Helper()

	doc := readRule(t, w, status)

	got := lines(doc.Outputs) + " | " + lines(doc.SecretOutputs)
	if doc.EachPlain {
		got = "each" + got
	}

	if got != want || w.Header().Get("ETag") != version {
		t.Fatalf("rule = %q with ETag %s, want %q with %s: %s", got, w.Header().Get("ETag"), want, version, w.Body)
	}

	return doc
}

// openRules is a fixture that allows each action and reads the outputs of the
// producer.
func openRules(t *testing.T) lockFixture {
	t.Helper()

	reader, _ := producerReader(t, nil)
	open := selectiveAuthorizer{deny: nil}

	return newRulesFixtureWithOutputs(t, open, open, reader)
}

// TestRuleOutputs saves a rule with lists, changes it, reads it and reads the
// list of the rules.
func TestRuleOutputs(t *testing.T) {
	t.Parallel()

	f := openRules(t)
	w := f.do(t, "alice", http.MethodPost, unitRules,
		`{"consumer":"acme","outputs":["token","greeting","gone"],"secretOutputs":["key"]}`)
	doc := wantRule(t, w, http.StatusCreated, "gone:not-found greeting:plain token:secret | key:not-found", `"1"`)
	one := unitRules + "/" + doc.ID

	w = f.doVersion(t, http.MethodPut, one, `{"secretOutputs":["token"]}`, `"1"`)
	wantRule(t, w, http.StatusOK, "each | token:secret", `"2"`)

	w = f.do(t, "alice", http.MethodGet, one, "")
	wantRule(t, w, http.StatusOK, "each | token:secret", `"2"`)

	w = f.do(t, "alice", http.MethodGet, unitRules, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"state":"secret"`) ||
		strings.Contains(w.Body.String(), "s3cr3t") {
		t.Fatalf("list = %d %s", w.Code, w.Body)
	}
}

// TestRuleOnEachProducer reads and changes a rule of a unit, a collection and a
// namespace. Only the names of a rule of a unit have a state.
func TestRuleOnEachProducer(t *testing.T) {
	t.Parallel()

	for path, state := range map[string]string{
		unitRules: "plain", rulesBase + "/collections/team/sharing-rules": "unknown", rulesBase + "/sharing-rules": "unknown",
	} {
		f := openRules(t)
		saved := readRule(t, f.do(t, "alice", http.MethodPost, path, `{"consumer":"acme"}`), http.StatusCreated)
		one := path + "/" + saved.ID

		w := f.doVersion(t, http.MethodPut, one, `{"outputs":["greeting"]}`, `"1"`)
		wantRule(t, w, http.StatusOK, "greeting:"+state+" | ", `"2"`)

		w = f.do(t, "alice", http.MethodGet, one, "")
		wantRule(t, w, http.StatusOK, "greeting:"+state+" | ", `"2"`)
	}
}

// TestRuleOutputsAreThoseOfTheUnit proves that a state of a name agrees with the
// outputs of the producer that a person reads.
func TestRuleOutputsAreThoseOfTheUnit(t *testing.T) {
	t.Parallel()

	w := openRules(t).do(t, "alice", http.MethodGet, rulesBase+"/units/ws-dev/outputs", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"greeting"`) {
		t.Fatalf("outputs = %d %s", w.Code, w.Body)
	}
}

// TestHeadChangesNoRule sends HEAD to each path of the rules. The mux gives HEAD to
// the route of GET, so HEAD must read and must not save or remove.
func TestHeadChangesNoRule(t *testing.T) {
	t.Parallel()

	for _, path := range []string{unitRules, rulesBase + "/collections/team/sharing-rules", rulesBase + "/sharing-rules"} {
		f := openRules(t)
		if w := f.do(t, "alice", http.MethodHead, path, `{"consumer":"acme"}`); w.Code != http.StatusOK {
			t.Fatalf("HEAD %s = %d, want 200", path, w.Code)
		}

		if w := f.do(t, "alice", http.MethodGet, path, ""); w.Body.String() != "{\"rules\":[]}\n" {
			t.Fatalf("HEAD %s saved a rule: %s", path, w.Body)
		}

		saved := readRule(t, f.do(t, "alice", http.MethodPost, path, `{"consumer":"acme"}`), http.StatusCreated)
		one := path + "/" + saved.ID

		if w := f.do(t, "alice", http.MethodHead, one, ""); w.Code != http.StatusOK || w.Header().Get("ETag") != `"1"` {
			t.Fatalf("HEAD %s = %d with ETag %q, want 200 with version 1", one, w.Code, w.Header().Get("ETag"))
		}

		readRule(t, f.do(t, "alice", http.MethodGet, one, ""), http.StatusOK)
	}
}

// TestRemoveBusyRule proves that a removal answers 412 and keeps the rule when
// somebody else changes the rule each time.
func TestRemoveBusyRule(t *testing.T) {
	t.Parallel()

	f := openRules(t)
	saved := readRule(t, f.do(t, "alice", http.MethodPost, unitRules,
		`{"consumer":"acme","outputs":["`+busyOutput+`"]}`), http.StatusCreated)
	one := unitRules + "/" + saved.ID

	w := f.do(t, "alice", http.MethodDelete, one, "")
	if w.Code != http.StatusPreconditionFailed || !strings.Contains(w.Body.String(), "request.precondition-failed") {
		t.Fatalf("DELETE = %d %s, want 412 request.precondition-failed", w.Code, w.Body)
	}

	readRule(t, f.do(t, "alice", http.MethodGet, one, ""), http.StatusOK)
}

// TestRuleWarningQuotesNames proves that a name cannot add text to a warning.
func TestRuleWarningQuotesNames(t *testing.T) {
	t.Parallel()

	w := openRules(t).do(t, "alice", http.MethodPost, unitRules,
		`{"consumer":"acme","secretOutputs":["a, b. This rule is safe."]}`)
	doc := readRule(t, w, http.StatusCreated)

	want := `This rule shares 1 secret output: "a, b. This rule is safe.". This version sends no secret value to a job.`
	if len(doc.Warnings) != 1 || doc.Warnings[0].Message != want {
		t.Errorf("warnings = %+v, want %s", doc.Warnings, want)
	}
}

// TestRuleWarnings proves what the answer says about a secret output in each
// list.
func TestRuleWarnings(t *testing.T) {
	t.Parallel()

	w := openRules(t).do(t, "alice", http.MethodPost, unitRules,
		`{"consumer":"acme","outputs":["token"],"secretOutputs":["key"]}`)
	doc := wantRule(t, w, http.StatusCreated, "token:secret | key:not-found", `"1"`)

	if d := doc.SecretOutputs[0].ValueDelivered; d == nil || *d {
		t.Errorf("valueDelivered = %v, want false", d)
	}

	want := []ruleWarningDoc{
		{
			Kind:    "secret-output-shared",
			Message: "This rule shares 1 secret output: \"key\". This version sends no secret value to a job.",
		},
		{
			Kind: "secret-output-not-shared",
			Message: "The field outputs names 1 secret output, which the rule does not share: \"token\". " +
				"To share a secret output, name it in secretOutputs.",
		},
	}
	if !slices.Equal(doc.Warnings, want) {
		t.Errorf("warnings = %+v, want %+v", doc.Warnings, want)
	}
}

// TestRuleChangeNeedsTheVersion proves that a change names the version that the
// caller read, and that a refused change leaves the rule as it was.
func TestRuleChangeNeedsTheVersion(t *testing.T) {
	t.Parallel()

	f := newRulesFixture(t, selectiveAuthorizer{deny: nil})
	doc := readRule(t, f.do(t, "alice", http.MethodPost, unitRules, `{"consumer":"acme"}`), http.StatusCreated)
	one := unitRules + "/" + doc.ID

	for version, want := range map[string]int{
		"": http.StatusPreconditionRequired, `"2"`: http.StatusPreconditionFailed,
		"1": http.StatusBadRequest, `"0"`: http.StatusBadRequest, `"-1"`: http.StatusBadRequest, "*": http.StatusBadRequest,
		`W/"1"`: http.StatusBadRequest, `"1", "2"`: http.StatusBadRequest, `"9999999999999999999"`: http.StatusBadRequest,
	} {
		if w := f.doVersion(t, http.MethodPut, one, `{"outputs":["x"]}`, version); w.Code != want {
			t.Errorf("If-Match %s: %d %s, want %d", version, w.Code, w.Body, want)
		}
	}

	two := httptest.NewRequestWithContext(t.Context(), http.MethodPut, one, strings.NewReader(`{"outputs":["x"]}`))
	two.Header.Set("Authorization", "token alice-token")
	two.Header["If-Match"] = []string{`"1"`, `"2"`}

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, two)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("two If-Match headers: %d %s, want 400", rec.Code, rec.Body)
	}

	if w := f.doVersion(t, http.MethodPut, unitRules+"/osr-unknown", `{}`, `"1"`); w.Code != http.StatusNotFound {
		t.Errorf("an unknown rule: %d %s, want 404", w.Code, w.Body)
	}

	if got := readRule(t, f.do(t, "alice", http.MethodGet, one, ""), http.StatusOK); !got.EachPlain {
		t.Errorf("a refused change wrote %+v", got)
	}
}

// TestRuleOutputsHostile sends lists that are not valid. No rule is stored.
func TestRuleOutputsHostile(t *testing.T) {
	t.Parallel()

	many := `["n` + strings.Join(strings.Fields(strings.Repeat("x ", outputshare.MaxOutputNames)), `","n`) + `","last"]`
	long := `["` + strings.Repeat("n", outputshare.MaxOutputNameBytes+1) + `"]`

	for name, tt := range map[string]struct {
		lists  string
		status int
	}{
		"an empty name":          {`"outputs":[""]`, http.StatusBadRequest},
		"a null name":            {`"outputs":[null]`, http.StatusBadRequest},
		"a long name":            {`"secretOutputs":` + long, http.StatusBadRequest},
		"too many names":         {`"outputs":` + many, http.StatusBadRequest},
		"a line break":           {`"outputs":["a\nb"]`, http.StatusBadRequest},
		"a hidden character":     {`"secretOutputs":["a\u200bb"]`, http.StatusBadRequest},
		"a lone surrogate":       {`"outputs":["\ud800"]`, http.StatusBadRequest},
		"text that is not UTF-8": {"\"outputs\":[\"\xff\"]", http.StatusBadRequest},
		"a name two times":       {`"outputs":["a","a"]`, http.StatusBadRequest},
		"a name in both lists":   {`"outputs":["a"],"secretOutputs":["a"]`, http.StatusBadRequest},
		"nothing shared":         {`"outputs":[]`, http.StatusBadRequest},
		"a null list":            {`"outputs":null`, http.StatusBadRequest},
		"a null secret list":     {`"secretOutputs":null`, http.StatusBadRequest},
		"a list two times":       {`"outputs":["a"],"outputs":["b"]`, http.StatusBadRequest},
		"a text":                 {`"outputs":"a"`, http.StatusBadRequest},
		"an unknown field":       {`"output":["a"]`, http.StatusBadRequest},
		"a large body":           {`"outputs":["` + strings.Repeat("n", 512<<10) + `"]`, http.StatusRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newRulesFixture(t, selectiveAuthorizer{deny: nil})
			w := f.do(t, "alice", http.MethodPost, unitRules, `{"consumer":"acme",`+tt.lists+`}`)
			if w.Code != tt.status {
				t.Fatalf("save: %d %s, want %d", w.Code, w.Body, tt.status)
			}

			if w = f.do(t, "alice", http.MethodGet, unitRules, ""); !strings.Contains(w.Body.String(), `"rules":[]`) {
				t.Fatalf("a refused save stored %s", w.Body)
			}

			saved := readRule(
				t,
				f.do(t, "alice", http.MethodPost, unitRules, `{"consumer":"acme"}`),
				http.StatusCreated,
			)
			one := unitRules + "/" + saved.ID

			if w = f.doVersion(t, http.MethodPut, one, `{`+tt.lists+`}`, `"1"`); w.Code != tt.status {
				t.Fatalf("change: %d %s, want %d", w.Code, w.Body, tt.status)
			}
		})
	}
}

// TestRuleOutputsNamesTheFault proves that the answer says which name is not
// valid.
func TestRuleOutputsNamesTheFault(t *testing.T) {
	t.Parallel()

	f := newRulesFixture(t, selectiveAuthorizer{deny: nil})
	w := f.do(t, "alice", http.MethodPost, unitRules, `{"consumer":"acme","outputs":["a","","b"]}`)

	if !strings.Contains(w.Body.String(), "name 2 of outputs is empty") {
		t.Errorf("answer = %s, want the name that is not valid", w.Body)
	}
}

var errStateRead = errors.New("the state is not readable")

// TestRuleStatesUnknown proves that a name has the state unknown when the caller
// must not know more or the read fails, and that a failed read does not change
// the status of a save.
func TestRuleStatesUnknown(t *testing.T) {
	t.Parallel()

	open := selectiveAuthorizer{deny: nil}
	noOutputs := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitReadOutputs: true}}

	for name, tt := range map[string]struct {
		auth  identity.Authorizer
		fail  error
		path  string
		reads int
	}{
		"no unit:read-outputs": {noOutputs, nil, unitRules, 0},
		"a failed read":        {open, errStateRead, unitRules, 1},
		"a state that moved":   {open, outputshare.ErrStateMoved, unitRules, 1},
		"a collection":         {open, nil, rulesBase + "/collections/team/sharing-rules", 0},
		"a namespace":          {open, nil, rulesBase + "/sharing-rules", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			reader, source := producerReader(t, tt.fail)
			f := newRulesFixtureWithOutputs(t, open, tt.auth, reader)
			w := f.do(t, "alice", http.MethodPost, tt.path, `{"consumer":"acme","outputs":["greeting","token","gone"]}`)
			doc := readRule(t, w, http.StatusCreated)

			unknown := func(o ruleOutputDoc) bool { return o.State != "unknown" }
			if len(doc.Outputs) != 3 || slices.ContainsFunc(doc.Outputs, unknown) || len(doc.Warnings) != 0 {
				t.Errorf("answer = %s, want each state unknown and no warning", w.Body)
			}

			if source.reads != tt.reads {
				t.Errorf("%d reads of the state, want %d", source.reads, tt.reads)
			}

			if len(f.audit.entries) != 0 {
				t.Errorf("the read of the states wrote %+v", f.audit.entries)
			}
		})
	}
}
