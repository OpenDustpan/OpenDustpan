package decisionrecord_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/gatepasssvc"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
)

// storingPasses is fakePasses with the last step of the store: it keeps the
// answer of a keyed request.
type storingPasses struct {
	*fakePasses

	records *idempotencytest.Memory
}

func (s storingPasses) Issue(ctx context.Context, req *gatepasssvc.Request) (gatepasssvc.Issued, error) {
	issued, err := s.fakePasses.Issue(ctx, req)
	if err != nil {
		return issued, err
	}

	c, ok := idempotency.CompletionFrom(ctx)
	if !ok {
		return issued, nil
	}

	return issued, c.Finish(
		issued.Pass,
		func(token string, a idempotency.Answer) error { return s.records.Complete(ctx, c.Ref, token, a) },
	)
}

// The credentials of the keyed tests. Bo has a console session and an access
// token, and both have the same subject.
const (
	boSession = "bo-session"
	alSession = "al-session"
)

// sessionAuthenticator signs in the persons of the keyed tests.
type sessionAuthenticator struct{}

func (sessionAuthenticator) AuthenticateToken(ctx context.Context, token string) (identity.Principal, error) {
	p, err := tokenAuthenticator{}.AuthenticateToken(ctx, testToken)
	if err != nil {
		return p, err
	}

	switch token {
	case testToken:
	case boSession:
		p.Credential, p.TokenID = identity.CredentialSession, ""
	case alSession:
		p.Credential, p.TokenID, p.Subject = identity.CredentialSession, "", "al@example.com"
	default:
		return identity.Principal{}, identity.ErrUnauthenticated
	}

	return p, nil
}

// keyedPassRig is a handler that keeps the key records in memory.
type keyedPassRig struct {
	h      testHandler
	passes *fakePasses
	authz  *recordingAuthorizer
	sink   *testAudit
}

func newKeyedPassRig(t *testing.T) keyedPassRig {
	t.Helper()

	records := idempotencytest.NewMemory()

	idem, err := idempotent.New(idempotent.Config{
		Store: records, Logger: slog.New(slog.DiscardHandler), Now: nil, MaxBodyBytes: 64 << 10,
	})
	if err != nil {
		t.Fatalf("idempotency: %v", err)
	}

	passes, authz := &fakePasses{err: nil, got: nil, unanswered: false}, passHolder()
	sink := &testAudit{entries: nil}
	h := buildKeyed(t, authz, newFakeRecords(), storingPasses{fakePasses: passes, records: records},
		handlerParts{sink: sink, idem: idem, auth: sessionAuthenticator{}})

	return keyedPassRig{h: h, passes: passes, authz: authz, sink: sink}
}

// post sends body with the key "k1" in the console session of bo.
func (r keyedPassRig) post(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()

	return r.postAs(inSession(t), t, boSession, body)
}

// inSession returns a context that the session cookie authenticated.
func inSession(t *testing.T) context.Context {
	t.Helper()

	return sessionauth.WithSession(t.Context(), sessionauth.SignIn{
		At: time.UnixMilli(1), Provider: "corp",
		Fresh: sessionauth.FreshFact{MFAAt: time.Time{}, At: time.Time{}, Kind: session.FreshNone},
		Owner: session.Owner{
			ActiveAt: time.Time{}, DisabledAt: time.Time{}, ID: "", Subject: "", DisplayName: "",
			Kind: "", BreakGlass: false,
		},
	})
}

// postAs sends body with the key "k1" and the credential token.
func (r keyedPassRig) postAs(ctx context.Context, t *testing.T, token, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, breakGlassPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(idempotent.Header, "k1")

	rec := httptest.NewRecorder()
	r.h.served.ServeHTTP(rec, req)

	return rec
}

// wantPassCode checks the status and the error code of rec.
func wantPassCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()

	var out struct {
		ErrorCode string `json:"errorCode"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != status || out.ErrorCode != code {
		t.Fatalf("answer = %d %s (%v), want %d %s", rec.Code, rec.Body, err, status, code)
	}
}

// TestIssueBreakGlassWithAKey proves that a request sent again makes no second pass
// and gets no stored pass. The answer names the decision record and never the pass.
// The record of the key holds no pass, so this also holds for a sign-in that is old
// now, and for a pass that is used or ended.
func TestIssueBreakGlassWithAKey(t *testing.T) {
	t.Parallel()

	r := newKeyedPassRig(t)

	first, second := r.post(t, reasonBody), r.post(t, reasonBody)
	if first.Code != http.StatusCreated || !strings.Contains(first.Body.String(), "bgp-") {
		t.Fatalf("first answer = %d %s, want 201 with the pass", first.Code, first.Body)
	}

	wantPassCode(t, second, http.StatusConflict, errcode.RequestIdempotencyKeyReplayedSecret)

	if body := second.Body.String(); strings.Contains(body, "bgp-") || !strings.Contains(body, recordID) ||
		!strings.Contains(body, "never answers a pass again") {
		t.Errorf("second answer = %s, want the decision record, the next step and no pass", body)
	}

	if len(r.passes.got) != 1 {
		t.Errorf("the service issued %d passes, want 1", len(r.passes.got))
	}

	wantPassCode(t, r.post(t, `{"reason":"another reason"}`),
		http.StatusUnprocessableEntity, errcode.RequestIdempotencyKeyReused)
}

// TestReplayOfAPassChecksTheAction proves that a caller who lost the action gets
// no stored pass.
func TestReplayOfAPassChecksTheAction(t *testing.T) {
	t.Parallel()

	r := newKeyedPassRig(t)
	if rec := r.post(t, reasonBody); rec.Code != http.StatusCreated {
		t.Fatalf("first answer = %d %s, want 201", rec.Code, rec.Body)
	}

	delete(r.authz.holds, "namespace:break-gate-error acme")

	if rec := r.post(t, reasonBody); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "bgp-") {
		t.Fatalf("answer after the action is lost = %d %s, want 403 with no pass", rec.Code, rec.Body)
	}
}

// TestReplayOfAPassNeedsASession proves that a caller with no console session gets
// no stored pass, also with the key of the same person. Each of the two marks of a
// session is needed.
func TestReplayOfAPassNeedsASession(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		token   string
		session bool
	}{
		"an access token": {testToken, false},
		"an access token in the context of a session": {testToken, true},
		"a session principal with no session context": {boSession, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newKeyedPassRig(t)
			if rec := r.post(t, reasonBody); rec.Code != http.StatusCreated {
				t.Fatalf("first answer = %d %s, want 201", rec.Code, rec.Body)
			}

			ctx := t.Context()
			if tc.session {
				ctx = inSession(t)
			}

			rec := r.postAs(ctx, t, tc.token, reasonBody)
			wantPassCode(t, rec, http.StatusForbidden, errcode.MFAFreshStepRequired)

			if strings.Contains(rec.Body.String(), "bgp-") || len(r.passes.got) != 1 {
				t.Errorf("answer = %s after %d issues, want no pass and one issue", rec.Body, len(r.passes.got))
			}

			if len(r.sink.entries) != 1 || r.sink.entries[0].Outcome != audit.OutcomeDenied {
				t.Errorf("entries = %+v, want one denied", r.sink.entries)
			}
		})
	}
}

// TestKeyOfAnotherPersonGivesNoStoredPass proves that a key belongs to one person:
// the same key of another person issues a new pass.
func TestKeyOfAnotherPersonGivesNoStoredPass(t *testing.T) {
	t.Parallel()

	r := newKeyedPassRig(t)
	first := r.post(t, reasonBody)
	second := r.postAs(inSession(t), t, alSession, reasonBody)

	if first.Code != http.StatusCreated || second.Code != http.StatusCreated ||
		first.Body.String() == second.Body.String() || second.Header().Get(idempotent.ReplayedHeader) != "" {
		t.Fatalf("answers = %d %s, then %d %s; want two passes", first.Code, first.Body, second.Code, second.Body)
	}

	if len(r.passes.got) != 2 || r.passes.got[1].Principal.Subject != "al@example.com" {
		t.Errorf("the service got %+v, want a second issue for the other person", r.passes.got)
	}
}

// TestRefusedPassFreesTheKey proves that a refusal is no stored answer.
func TestRefusedPassFreesTheKey(t *testing.T) {
	t.Parallel()

	r := newKeyedPassRig(t)
	r.passes.err = gatepasssvc.ErrNotInError

	wantPassCode(t, r.post(t, reasonBody), http.StatusConflict, errcode.GateNotInError)

	r.passes.err = nil

	if rec := r.post(t, reasonBody); rec.Code != http.StatusCreated {
		t.Fatalf("answer after a refusal = %d %s, want 201", rec.Code, rec.Body)
	}
}

// TestIssueBreakGlassWithNoKeyStore proves that a server without key records
// refuses the header and issues no pass.
func TestIssueBreakGlassWithNoKeyStore(t *testing.T) {
	t.Parallel()

	passes := &fakePasses{err: nil, got: nil, unanswered: false}
	r := keyedPassRig{
		h: buildKeyed(t, passHolder(), newFakeRecords(), passes,
			handlerParts{sink: &testAudit{entries: nil}, idem: nil, auth: sessionAuthenticator{}}),
		passes: passes, authz: nil, sink: nil,
	}

	wantPassCode(t, r.post(t, reasonBody), http.StatusBadRequest, errcode.RequestIdempotencyKeyUnavailable)

	if len(passes.got) != 0 {
		t.Errorf("the service issued %d passes, want 0", len(passes.got))
	}
}
