package pulumi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/pulumi"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errPlaceFailed is the error that the stack store gives when the transaction
// of the create and the placement fails.
var errPlaceFailed = errors.New("the store is down")

// fakePlacer has one rule: the project "web" goes into the collection
// "payments".
type fakePlacer struct {
	missing bool
	remade  bool
	invalid bool
}

func TestPlacementRefusalsAreAudited(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, project string
		placer        *fakePlacer
	}{
		{"no matching rule", "other", newFake()},
		{"removed collection", "web", &fakePlacer{missing: true, remade: false, invalid: false}},
		{"replacement collection", "web", &fakePlacer{missing: false, remade: true, invalid: false}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := newTestAudit()
			h, stores := newPlacingHandler(t, selectiveAuthorizer{deny: nil}, log,
				stategate.Off("the test keeps no gates"), tc.placer.placer())
			postStack(t, h, tc.project, unknownStackName)
			entries, err := log.List(t.Context(), "acme", audit.Page{Size: 0, Before: 0})
			if err != nil || len(entries.Entries) != 1 {
				t.Fatalf("refusal audit has %d entries, %v, want 1", len(entries.Entries), err)
			}
			e := entries.Entries[0]
			if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionCollectionCreateUnit) ||
				e.Namespace != "acme" || e.Subject != "tester" || e.Reason == "" {
				t.Errorf("refusal audit = %+v", e)
			}
			if len(stores.created) != 0 {
				t.Fatal("a refused placement created a stack")
			}
		})
	}
}

// newFake returns a fakePlacer whose collection exists.
func newFake() *fakePlacer {
	return &fakePlacer{missing: false, remade: false, invalid: false}
}

// orderedPlacer holds an ordered list of rules and places a new stack by the
// first rule that matches it, as the store does.
type orderedPlacer struct {
	rules []collection.Rule
	// ids maps the name of a collection to its stable ID.
	ids map[string]string
}

func (f *orderedPlacer) Place(
	_ context.Context, ns namespace.Name, tool, project, stackName string,
) (collection.Rule, error) {
	rule, ok := collection.FirstMatch(f.rules, tool, project, stackName)
	if !ok {
		return collection.Rule{}, &collection.PlacementError{
			Namespace: ns, Tool: tool, Project: project, Stack: stackName,
		}
	}

	return rule, nil
}

func (f *orderedPlacer) CollectionID(_ context.Context, obj identity.Object) (string, bool, error) {
	id, ok := f.ids[obj.CollectionName()]

	return id, ok, nil
}

// placer returns the Placer that uses f.
func (f *orderedPlacer) placer() *pulumi.Placer {
	return &pulumi.Placer{Rules: f, Collections: f}
}

// ruleSpec holds the fields of a Pulumi placement rule that a test makes.
type ruleSpec struct {
	id             string
	project        string
	stack          string
	collectionID   string
	collectionName string
	position       int
}

// byRule returns a rule of the Pulumi tool for the patterns and the
// collection that the spec names.
func byRule(spec ruleSpec) collection.Rule {
	return collection.Rule{
		CreatedAt: time.Unix(1, 0), ID: spec.id, Namespace: "acme", Tool: collection.ToolPulumi,
		Project: collection.Pattern(spec.project), Stack: collection.Pattern(spec.stack),
		CollectionID: spec.collectionID, CollectionName: collection.Name(spec.collectionName),
		CreatedBy: "tester", Position: spec.position,
	}
}

func (f *fakePlacer) Place(
	_ context.Context, ns namespace.Name, tool, project, stackName string,
) (collection.Rule, error) {
	if project != "web" {
		return collection.Rule{}, &collection.PlacementError{
			Namespace: ns, Tool: tool, Project: project, Stack: stackName,
		}
	}

	id := "col-1"
	if f.invalid {
		id = "payments"
	}
	return collection.Rule{
		CreatedAt: time.Unix(1, 0), ID: "plr-1", Namespace: ns, Tool: tool, Project: "web", Stack: "*",
		CollectionID: id, CollectionName: "payments", CreatedBy: "tester", Position: 1,
	}, nil
}

func (f *fakePlacer) CollectionID(_ context.Context, _ identity.Object) (string, bool, error) {
	if f.missing {
		return "", false, nil
	}
	if f.remade {
		return "col-2", true, nil
	}
	if f.invalid {
		return "payments", true, nil
	}

	return "col-1", true, nil
}

// placer returns the Placer that uses f.
func (f *fakePlacer) placer() *pulumi.Placer {
	return &pulumi.Placer{Rules: f, Collections: f}
}

// postStack sends the request that "pulumi stack init" sends for the stack
// "prod" of project in the namespace acme.
func postStack(t *testing.T, h http.Handler, project, stackName string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/api/stacks/acme/"+project, strings.NewReader(`{"stackName":"`+stackName+`"}`),
	)
	req.Header.Set("Authorization", "token test-token")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

// checkErrorCode fails unless the error answer body holds the errorCode want.
// An empty want accepts any body.
func checkErrorCode(t *testing.T, body []byte, want string) {
	t.Helper()

	if want == "" {
		return
	}

	var doc struct {
		ErrorCode string `json:"errorCode"`
		Message   string `json:"message"`
	}

	if err := json.Unmarshal(body, &doc); err != nil || doc.ErrorCode != want {
		t.Fatalf("errorCode = %q (%v), want %q", doc.ErrorCode, err, want)
	}

	if want == errcode.PlacementNoMatch && !strings.Contains(doc.Message, "opendustpan placement add") {
		t.Fatalf("message %q does not name the placement rules", doc.Message)
	}
}

// placementCase is one request to make a stack and what the server does.
type placementCase struct {
	authz       identity.Authorizer
	placer      *pulumi.Placer
	placeErr    error
	name        string
	project     string
	stackName   string
	wantCode    string
	wantStatus  int
	wantCreated int
}

// TestCreateStackPlacement proves that a new stack goes into the collection of
// the first matching rule, that a stack no rule matches is refused with the
// named error and is not made, that a caller without collection:create-unit
// gets 403 and no stack is made, that a failed create-and-place leaves no
// stack, and that a server with no Placer makes no stack.
func TestCreateStackPlacement(t *testing.T) {
	t.Parallel()

	allow := selectiveAuthorizer{deny: nil}
	denyCreateUnit := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionCollectionCreateUnit: true}}

	tests := []placementCase{
		{
			name:        "a match places the stack",
			project:     "web",
			stackName:   "prod",
			authz:       allow,
			placer:      newFake().placer(),
			placeErr:    nil,
			wantStatus:  http.StatusOK,
			wantCode:    "",
			wantCreated: 1,
		},
		{
			name: "no match is refused and makes no stack", project: "other", stackName: "absent", authz: allow,
			placer: newFake().placer(), placeErr: nil, wantStatus: http.StatusUnprocessableEntity,
			wantCode: errcode.PlacementNoMatch, wantCreated: 0,
		},
		{
			name: "a stack that exists is a conflict before a missing rule", project: "other", stackName: "prod",
			authz: allow, placer: newFake().placer(), placeErr: nil, wantStatus: http.StatusConflict,
			wantCode: errcode.StackAlreadyExists, wantCreated: 0,
		},
		{
			name:        "a caller without collection:create-unit gets 403",
			project:     "web",
			stackName:   "prod",
			authz:       denyCreateUnit,
			placer:      newFake().placer(),
			placeErr:    nil,
			wantStatus:  http.StatusForbidden,
			wantCode:    "",
			wantCreated: 0,
		},
		{
			name: "a missing collection refuses the stack", project: "web", stackName: "prod", authz: allow,
			placer:   (&fakePlacer{missing: true, remade: false, invalid: false}).placer(),
			placeErr: nil, wantStatus: http.StatusConflict,
			wantCode: errcode.CollectionNotFound, wantCreated: 0,
		},
		{
			name: "a remade collection refuses the stack", project: "web", stackName: "prod", authz: allow,
			placer:   (&fakePlacer{missing: false, remade: true, invalid: false}).placer(),
			placeErr: nil, wantStatus: http.StatusConflict,
			wantCode: errcode.CollectionNotFound, wantCreated: 0,
		},
		{
			name: "an invalid stored ID refuses the stack", project: "web", stackName: "prod", authz: allow,
			placer:   (&fakePlacer{missing: false, remade: false, invalid: true}).placer(),
			placeErr: nil, wantStatus: http.StatusConflict,
			wantCode: errcode.CollectionNotFound, wantCreated: 0,
		},
		{
			name: "a failed create and placement makes no stack", project: "web", stackName: "prod", authz: allow,
			placer: newFake().placer(), placeErr: errPlaceFailed, wantStatus: http.StatusInternalServerError,
			wantCode: "", wantCreated: 0,
		},
		{
			name: "a server with no Placer makes no stack", project: "web", stackName: "prod", authz: allow,
			placer: nil, placeErr: nil, wantStatus: http.StatusNotImplemented,
			wantCode: errcode.PlacementUnavailable, wantCreated: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h, stores := newPlacingHandler(t, tt.authz, nil, stategate.Off("the test keeps no gates"), tt.placer)
			stores.placeErr = tt.placeErr

			rec := postStack(t, h, tt.project, tt.stackName)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body.String(), tt.wantStatus)
			}

			checkErrorCode(t, rec.Body.Bytes(), tt.wantCode)

			if len(stores.created) != tt.wantCreated || len(stores.placed) != tt.wantCreated {
				t.Fatalf(
					"created %d, placed %d; want %d of each",
					len(stores.created),
					len(stores.placed),
					tt.wantCreated,
				)
			}
		})
	}
}

// TestCreateStackFirstRuleWins proves that a stack that matches two rules
// goes into the collection of the first one.
func TestCreateStackFirstRuleWins(t *testing.T) {
	t.Parallel()

	narrow := byRule(
		ruleSpec{
			id:             "plr-narrow",
			project:        "*",
			stack:          "dev",
			collectionID:   "col-2",
			collectionName: "payments-prod",
			position:       1,
		},
	)
	wide := byRule(
		ruleSpec{
			id:             "plr-wide",
			project:        "*",
			stack:          "*",
			collectionID:   "col-1",
			collectionName: "payments",
			position:       2,
		},
	)
	p := &orderedPlacer{
		rules: []collection.Rule{narrow, wide},
		ids:   map[string]string{"payments": "col-1", "payments-prod": "col-2"},
	}

	h, stores := newPlacingHandler(t, selectiveAuthorizer{deny: nil}, nil,
		stategate.Off("the test keeps no gates"), p.placer())

	if rec := postStack(t, h, "web", "dev"); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s, want 200", rec.Code, rec.Body.String())
	}

	got := stores.placed[0]
	if got.Collection.String() != "acme/payments-prod" || got.CollectionID != "col-2" {
		t.Fatalf("the stack went into %s (%s), want acme/payments-prod (col-2)", got.Collection, got.CollectionID)
	}
}

// TestCreateStackCatchAllPlacesRest proves that a catch-all rule after a
// narrow rule places only the stacks that the narrow rule does not match.
func TestCreateStackCatchAllPlacesRest(t *testing.T) {
	t.Parallel()

	narrow := byRule(
		ruleSpec{
			id:             "plr-narrow",
			project:        "*",
			stack:          "prod*",
			collectionID:   "col-2",
			collectionName: "payments-prod",
			position:       1,
		},
	)
	wide := byRule(
		ruleSpec{
			id:             "plr-wide",
			project:        "*",
			stack:          "*",
			collectionID:   "col-1",
			collectionName: "payments",
			position:       2,
		},
	)
	p := &orderedPlacer{
		rules: []collection.Rule{narrow, wide},
		ids:   map[string]string{"payments": "col-1", "payments-prod": "col-2"},
	}

	h, stores := newPlacingHandler(t, selectiveAuthorizer{deny: nil}, nil,
		stategate.Off("the test keeps no gates"), p.placer())

	if rec := postStack(t, h, "web", "prod-eu"); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if got := stores.placed[0]; got.Collection.String() != "acme/payments-prod" {
		t.Fatalf("the narrow rule did not place the stack: %s", got.Collection)
	}

	h2, stores2 := newPlacingHandler(t, selectiveAuthorizer{deny: nil}, nil,
		stategate.Off("the test keeps no gates"), p.placer())

	if rec := postStack(t, h2, "web", "anything-else"); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if got := stores2.placed[0]; got.Collection.String() != "acme/payments" {
		t.Fatalf("the catch-all did not place the stack: %s", got.Collection)
	}
}

// TestCreateStackPlacementByRule proves that a refused create writes one
// audit entry that names the unit, so a user can ask why the stack is missing.
func TestCreateStackPlacementByRule(t *testing.T) {
	t.Parallel()

	log := newTestAudit()
	other := byRule(
		ruleSpec{
			id:             "plr-other",
			project:        "other",
			stack:          "*",
			collectionID:   "col-1",
			collectionName: "payments",
			position:       1,
		},
	)
	p := &orderedPlacer{rules: []collection.Rule{other}, ids: map[string]string{"payments": "col-1"}}

	h, stores := newPlacingHandler(t, selectiveAuthorizer{deny: nil}, log,
		stategate.Off("the test keeps no gates"), p.placer())

	rec := postStack(t, h, "web", unknownStackName)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d %s, want 422", rec.Code, rec.Body.String())
	}

	checkErrorCode(t, rec.Body.Bytes(), errcode.PlacementNoMatch)

	if len(stores.created) != 0 || len(stores.placed) != 0 {
		t.Fatal("a refused placement created a stack")
	}

	entries, err := log.List(t.Context(), "acme", audit.Page{Size: 0, Before: 0})
	if err != nil || len(entries.Entries) != 1 {
		t.Fatalf("refusal audit has %d entries, %v, want 1", len(entries.Entries), err)
	}

	e := entries.Entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionCollectionCreateUnit) ||
		e.Namespace != "acme" || e.Subject != "tester" || e.Reason == "" {
		t.Errorf("refusal audit = %+v", e)
	}

	if e.Object != "pulumi:acme/web/"+unknownStackName {
		t.Errorf("refusal audit names %q, want the unit pulumi:acme/web/%s", e.Object, unknownStackName)
	}
}

// TestCreateStackPlacementMissingCollection proves that a rule whose
// collection does not exist answers with the Pulumi error shape: code 409,
// the message that names the collection, and the code of a missing
// collection.
func TestCreateStackPlacementMissingCollection(t *testing.T) {
	t.Parallel()

	h, _ := newPlacingHandler(
		t, selectiveAuthorizer{deny: nil}, nil, stategate.Off("the test keeps no gates"),
		(&fakePlacer{missing: true, remade: false, invalid: false}).placer(),
	)

	rec := postStack(t, h, "web", "prod")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d %s, want 409", rec.Code, rec.Body.String())
	}

	var doc struct {
		Message   string `json:"message"`
		Code      int    `json:"code"`
		ErrorCode string `json:"errorCode"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode the answer %s: %v", rec.Body.String(), err)
	}

	if doc.Code != http.StatusConflict || doc.ErrorCode != errcode.CollectionNotFound {
		t.Fatalf("answer = %+v, want code 409 and %s", doc, errcode.CollectionNotFound)
	}

	if !strings.Contains(doc.Message, "payments") {
		t.Fatalf("message %q does not name the collection", doc.Message)
	}
}

// TestCreateStackPlacementPlainNotFound proves that a plain
// collection.ErrNotFound on the placement path does not get the answer of a
// rule whose collection is missing: only the typed error of that condition
// does.
func TestCreateStackPlacementPlainNotFound(t *testing.T) {
	t.Parallel()

	h, stores := newPlacingHandler(
		t, selectiveAuthorizer{deny: nil}, nil, stategate.Off("the test keeps no gates"), newFake().placer(),
	)
	stores.placeErr = collection.ErrNotFound

	rec := postStack(t, h, "web", "prod")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d %s, want 500", rec.Code, rec.Body.String())
	}

	var doc struct {
		Code      int    `json:"code"`
		ErrorCode string `json:"errorCode"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode the answer %s: %v", rec.Body.String(), err)
	}

	if doc.Code != http.StatusInternalServerError || doc.ErrorCode != errcode.ServerInternal {
		t.Fatalf("answer = %+v, want code 500 and %s", doc, errcode.ServerInternal)
	}
}

// TestCreateStackPlacementRecordsRule proves that the placement names the
// collection that the rule chose and its stable ID, and that the audit entry
// of the placement says which rule put the stack there and who made it.
func TestCreateStackPlacementRecordsRule(t *testing.T) {
	t.Parallel()

	h, stores := newPlacingHandler(
		t, selectiveAuthorizer{deny: nil}, nil, stategate.Off("the test keeps no gates"), newFake().placer(),
	)

	if rec := postStack(t, h, "web", "prod"); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}

	got := stores.placed[0]
	if got.Collection.String() != "acme/payments" || got.CollectionID != "col-1" {
		t.Fatalf("placement = %+v", got)
	}

	entry := got.Entry
	if entry.Version != "from=none;to=col-1;rule=plr-1" || entry.Subject != "tester" ||
		entry.Action != string(identity.ActionCollectionCreateUnit) || entry.Object != "pulumi:acme/web/prod" {
		t.Fatalf("entry = %+v", entry)
	}
}
