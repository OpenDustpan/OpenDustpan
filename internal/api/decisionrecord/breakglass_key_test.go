package decisionrecord_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/gatepasssvc"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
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
		issued.Pass.WithUnitName(issued.Unit.String()),
		func(token string, a idempotency.Answer) error { return s.records.Complete(ctx, c.Ref, token, a) },
	)
}

// keyedPassRig is a handler that keeps the key records in memory.
type keyedPassRig struct {
	h      testHandler
	passes *fakePasses
	authz  *recordingAuthorizer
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
	h := buildKeyed(t, authz, newFakeRecords(), storingPasses{fakePasses: passes, records: records},
		handlerParts{sink: &testAudit{entries: nil}, idem: idem})

	return keyedPassRig{h: h, passes: passes, authz: authz}
}

// post sends body with the key "k1".
func (r keyedPassRig) post(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, breakGlassPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testToken)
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

// TestIssueBreakGlassWithAKey proves that a request sent again gets the first
// pass, and that the server issues one pass.
func TestIssueBreakGlassWithAKey(t *testing.T) {
	t.Parallel()

	r := newKeyedPassRig(t)

	first, second := r.post(t, reasonBody), r.post(t, reasonBody)
	if first.Code != http.StatusCreated || second.Code != http.StatusCreated ||
		first.Body.String() != second.Body.String() {
		t.Fatalf("answers = %d %s, then %d %s; want 201 with one body",
			first.Code, first.Body, second.Code, second.Body)
	}

	if first.Header().Get(idempotent.ReplayedHeader) != "" ||
		second.Header().Get(idempotent.ReplayedHeader) != "true" ||
		second.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("headers = %v, then %v; want only the second marked, with no-store", first.Header(), second.Header())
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
		h: buildWith(t, passHolder(), newFakeRecords(), passes, &testAudit{entries: nil}), passes: passes, authz: nil,
	}

	wantPassCode(t, r.post(t, reasonBody), http.StatusBadRequest, errcode.RequestIdempotencyKeyUnavailable)

	if len(passes.got) != 0 {
		t.Errorf("the service issued %d passes, want 0", len(passes.got))
	}
}
