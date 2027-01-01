package decisionrecord_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/gatepasssvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

const (
	breakGlassPath = "/api/dustpan/v1/namespaces/acme/decision-records/" + recordID + "/break-glass"
	reasonBody     = `{"reason":"incident 42"}`
)

// fakePasses answers each request with one pass, or with err.
type fakePasses struct {
	err error
	got []gatepasssvc.Request
	// unanswered makes each pass one for unanswered gates.
	unanswered bool
}

func (f *fakePasses) Issue(_ context.Context, req *gatepasssvc.Request) (gatepasssvc.Issued, error) {
	var none gatepasssvc.Issued

	f.got = append(f.got, *req)

	if f.err != nil {
		return none, f.err
	}

	obj, err := identity.UnitObject("opentofu", req.Namespace, "web")
	if err != nil {
		return none, err
	}

	key, err := gate.NewBreakGlassKey("prn-bo", obj.WithUnitID("ws-web"), gate.OperationApply)
	if err != nil {
		return none, err
	}

	pass, err := gate.NewBreakGlassPass(req.Reason, key, gate.RecordID(req.Record), time.UnixMilli(1_700_000_000_000))
	if err != nil {
		return none, err
	}

	if f.unanswered {
		pass = pass.WithUnansweredGates()
	}

	return gatepasssvc.Issued{Pass: pass, Unit: obj}, nil
}

func passHolder() *recordingAuthorizer {
	return newAuthorizer("namespace:read acme", "namespace:break-gate-error acme")
}

// postPass sends body to path and returns the answer and its decoded body.
func postPass(t *testing.T, h testHandler, path, token, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	rec := httptest.NewRecorder()
	h.served.ServeHTTP(rec, req)

	out := map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("the answer %d is not a JSON object: %v", rec.Code, err)
	}

	return rec, out
}

// TestIssueBreakGlassAnswersTheUnansweredMark checks that the answer shows
// whether the pass covers a gate that nobody evaluated.
func TestIssueBreakGlassAnswersTheUnansweredMark(t *testing.T) {
	t.Parallel()

	for _, want := range []bool{false, true} {
		passes := &fakePasses{err: nil, got: nil, unanswered: want}
		h := buildWith(t, passHolder(), newFakeRecords(), passes, &testAudit{entries: nil})

		rec, out := postPass(t, h, breakGlassPath, testToken, reasonBody)
		if rec.Code != http.StatusCreated || out["unansweredGates"] != want {
			t.Errorf("answer = %d %v, want 201 and unansweredGates %v", rec.Code, out, want)
		}
	}
}

func TestIssueBreakGlassAnswersThePass(t *testing.T) {
	t.Parallel()

	passes := &fakePasses{err: nil, got: nil, unanswered: false}
	h := buildWith(t, passHolder(), newFakeRecords(), passes, &testAudit{entries: nil})

	rec, out := postPass(t, h, breakGlassPath, testToken, reasonBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201: %s", rec.Code, rec.Body)
	}

	for key, want := range map[string]any{
		"record": recordID, "unit": "opentofu:acme/web", "unitID": "ws-web", "operationKind": "apply",
		"reason": "incident 42", "finalGates": false,
		"issuedAt": "2023-11-14T22:13:20Z", "expiresAt": "2023-11-14T22:28:20Z",
	} {
		if out[key] != want {
			t.Errorf("%s = %v, want %v", key, out[key], want)
		}
	}

	id := fmt.Sprint(out["id"])
	if err := gate.CheckPassID(id); err != nil {
		t.Errorf("id = %q: %v", id, err)
	}

	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	if len(passes.got) != 1 || passes.got[0].Principal.Subject != "bo@example.com" ||
		passes.got[0].Namespace != "acme" || passes.got[0].Entry.TokenID != "tok-1" {
		t.Errorf("the service got %+v", passes.got)
	}
}

// TestIssueBreakGlassRefusesAtTheBoundary is the hostile table of the handler.
// The service answers each request, so only the handler can refuse.
func TestIssueBreakGlassRefusesAtTheBoundary(t *testing.T) {
	t.Parallel()

	path := func(ns string) string { return strings.Replace(breakGlassPath, "acme", ns, 1) }

	cases := []struct {
		name  string
		authz *recordingAuthorizer
		path  string
		token string
		body  string
		want  int
	}{
		{"no token", passHolder(), breakGlassPath, "", reasonBody, http.StatusUnauthorized},
		{"no grant", newAuthorizer(), breakGlassPath, testToken, reasonBody, http.StatusNotFound},
		{
			"a reader with no break-glass action", newAuthorizer("namespace:read acme"), breakGlassPath, testToken,
			reasonBody, http.StatusForbidden,
		},
		{
			"the action in another namespace",
			newAuthorizer("namespace:read acme", "namespace:read other", "namespace:break-gate-error other"),
			breakGlassPath, testToken, reasonBody, http.StatusForbidden,
		},
		{"a namespace that is not a name", passHolder(), path("ACME%0a"), testToken, reasonBody, http.StatusNotFound},
		{"an empty body", passHolder(), breakGlassPath, testToken, "", http.StatusBadRequest},
		{"no reason", passHolder(), breakGlassPath, testToken, "{}", http.StatusBadRequest},
		{"a null reason", passHolder(), breakGlassPath, testToken, `{"reason":null}`, http.StatusBadRequest},
		{"a list", passHolder(), breakGlassPath, testToken, `[]`, http.StatusBadRequest},
		{"two objects", passHolder(), breakGlassPath, testToken, reasonBody + reasonBody, http.StatusBadRequest},
		{
			"an unknown field", passHolder(), breakGlassPath, testToken,
			`{"reason":"incident 42","finalGates":true}`, http.StatusBadRequest,
		},
		{
			"a body over the limit", passHolder(), breakGlassPath, testToken,
			`{"reason":"` + strings.Repeat("a", 9<<10) + `"}`, http.StatusRequestEntityTooLarge,
		},
		{
			"a reason that is not UTF-8", passHolder(), breakGlassPath, testToken,
			"{\"reason\":\"incident \xff\"}", http.StatusBadRequest,
		},
		{
			"a reason with half a character", passHolder(), breakGlassPath, testToken,
			`{"reason":"incident \ud800"}`, http.StatusBadRequest,
		},
		{
			"two reasons", passHolder(), breakGlassPath, testToken,
			`{"reason":"a","reason":"b"}`, http.StatusBadRequest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			passes, sink := &fakePasses{err: nil, got: nil, unanswered: false}, &testAudit{entries: nil}
			h := buildWith(t, tc.authz, newFakeRecords(), passes, sink)

			rec, _ := postPass(t, h, tc.path, tc.token, tc.body)
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}

			if len(passes.got) != 0 {
				t.Error("the request reached the service")
			}

			if bad := tc.want == http.StatusBadRequest; bad && len(sink.entries) != 1 {
				t.Errorf("%d audit entries, want 1 for a body that is not valid", len(sink.entries))
			}
		})
	}
}

// errOther is an error that the handler does not know.
var errOther = errors.New("other")

// checkDenial checks that e is a denial of action with a fixed reason: the
// reason holds neither storeText nor a text of the request.
func checkDenial(t *testing.T, e *audit.Entry, action identity.Action, storeText string) {
	t.Helper()

	if e.Outcome != audit.OutcomeDenied || e.Action != string(action) || e.Reason == "" ||
		strings.Contains(e.Reason, storeText) || strings.Contains(e.Reason, "incident 42") {
		t.Errorf("entry = %+v, want a denial of %s with a fixed reason", e, action)
	}
}

// TestIssueBreakGlassAnswersEachRefusal checks the answer and the audit entry
// of each error of the service. The entry never holds a text of the request.
func TestIssueBreakGlassAnswersEachRefusal(t *testing.T) {
	t.Parallel()

	const (
		storeText   = "text-of-the-store"
		serverCause = "the server could not issue the break-glass pass"
	)

	wrap := func(err error) error { return fmt.Errorf("%s: %w", storeText, err) }

	cases := []struct {
		name   string
		err    error
		status int
		code   string
		action identity.Action
		reason string
	}{
		{
			"not a person in a session",
			gatepasssvc.ErrSignInRequired,
			403,
			"mfa.fresh-step-required",
			"",
			gatepasssvc.ErrSignInRequired.Error(),
		},
		{
			"an old sign-in",
			gatepasssvc.ErrStaleSignIn,
			401,
			"mfa.fresh-step-required",
			"",
			gatepasssvc.ErrStaleSignIn.Error(),
		},
		{
			"a write with no gate in error",
			gatepasssvc.ErrNotInError,
			409,
			"gate.not-in-error",
			"",
			gatepasssvc.ErrNotInError.Error(),
		},
		{"a record that has a pass", gate.ErrPassIssued, 409, "gate.pass-issued", "", gate.ErrPassIssued.Error()},
		{
			"a record that is too old",
			gate.ErrRecordTooOld,
			409,
			"gate.record-too-old",
			"",
			gate.ErrRecordTooOld.Error(),
		},
		{
			"no such record",
			gate.ErrNotFound,
			404,
			"gate.not-found",
			"",
			"no state write of the caller has the decision record",
		},
		{
			"a reason that is not valid",
			gate.ErrInvalid,
			422,
			"gate.invalid",
			"",
			"the request for a break-glass pass is not valid",
		},
		{"a denied action", identity.ErrDenied, 403, "access.denied", "", "the caller may not get a break-glass pass"},
		{
			"a final gate of the installation", fmt.Errorf("%w: %w", gatepasssvc.ErrFinalGate, identity.ErrDenied),
			403, "access.denied", identity.ActionInstallationBreakGateError, gatepasssvc.ErrFinalGate.Error(),
		},
		{"a store that is down", gate.ErrUnavailable, 503, "gate.unavailable", "", serverCause},
		{"an unknown error", errOther, 500, "server.internal", "", serverCause},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sink := &testAudit{entries: nil}
			h := buildWith(
				t,
				passHolder(),
				newFakeRecords(),
				&fakePasses{err: wrap(tc.err), got: nil, unanswered: false},
				sink,
			)

			rec, out := postPass(t, h, breakGlassPath, testToken, reasonBody)
			if rec.Code != tc.status || out["errorCode"] != tc.code {
				t.Errorf("answer = %d %v, want %d %s", rec.Code, out["errorCode"], tc.status, tc.code)
			}

			if strings.Contains(rec.Body.String(), storeText) {
				t.Errorf("the answer holds the text of the error: %s", rec.Body)
			}

			if len(sink.entries) != 1 {
				t.Fatalf("%d audit entries, want 1", len(sink.entries))
			}

			checkDenial(t, &sink.entries[0], cmp.Or(tc.action, identity.ActionNamespaceBreakGateError), storeText)

			// The guard adds the method and the route after the reason.
			if got, _, _ := strings.Cut(sink.entries[0].Reason, " on POST "); got != tc.reason {
				t.Errorf("reason of the audit entry = %q, want %q", got, tc.reason)
			}
		})
	}
}

// TestPassRefusalsOfTwoCausesAreTwoEntries proves that many refusals of one
// cause do not hide another cause in the same window.
func TestPassRefusalsOfTwoCausesAreTwoEntries(t *testing.T) {
	t.Parallel()

	sink, passes := &testAudit{entries: nil}, &fakePasses{err: gatepasssvc.ErrStaleSignIn, got: nil, unanswered: false}
	h := buildWith(t, passHolder(), newFakeRecords(), passes, sink)

	for range 3 {
		postPass(t, h, breakGlassPath, testToken, reasonBody)
	}

	passes.err = gate.ErrNotFound

	postPass(t, h, breakGlassPath, testToken, reasonBody)

	if len(sink.entries) != 2 || sink.entries[0].Reason == sink.entries[1].Reason {
		t.Errorf("entries = %+v, want one for each of the two causes", sink.entries)
	}
}
