package jobs_test

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errFilterDriver is a port error with driver text that must not reach the
// caller.
var errFilterDriver = errors.New("pq: connection to 10.0.0.7 refused, password hunter2")

// TestStartRefusesRefProtectedField proves that a start body that carries
// refProtected is refused at the boundary with a text that names the field,
// and that no start reaches the service.
func TestStartRefusesRefProtectedField(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"true", "false", "null", `"yes"`} {
		starter := newFakeStarter(t)
		h := newStartHandler(t, newAuthorizer(readsNamespace()...), newFakeJobs(), starter, nil)

		b := `{"unit":{"tool":"opentofu","name":"net"},"operation":"plan","pool":"ci",` +
			`"location":{"repository":"acme/infra","ref":"main","directory":"net"},` +
			`"reason":"check","refProtected":` + value + `}`

		rec := post(t, h, testToken, b)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST body with refProtected %s = %d, want 400", value, rec.Code)
		}

		body := rec.Body.String()
		if !strings.Contains(body, `"errorCode":"job.invalid"`) ||
			!strings.Contains(body, "Unknown field refProtected. The server sets this fact.") {
			t.Errorf("body = %s, want job.invalid and the text that names the field", body)
		}

		starter.mu.Lock()
		starts := len(starter.requests)
		starter.mu.Unlock()

		if starts != 0 {
			t.Errorf("starts = %d, want none: the request creates no job", starts)
		}
	}
}

// TestStartPinnedRevisionReachesTheService proves that a start body with a
// protected ref and a pinned revision gives the starter both values. The
// service decides the flag from the revision, so a handler that drops the
// revision would let a pinned commit count as a protected ref.
func TestStartPinnedRevisionReachesTheService(t *testing.T) {
	t.Parallel()

	const revision = "0123456789abcdef0123456789abcdef01234567"

	starter := newFakeStarter(t)
	h := newStartHandler(t, newAuthorizer(readsNamespace()...), newFakeJobs(), starter, nil)

	b := `{"unit":{"tool":"opentofu","name":"net"},"operation":"plan","pool":"ci",` +
		`"location":{"repository":"acme/infra","ref":"main","revision":"` + revision + `","directory":"net"},` +
		`"reason":"check"}`

	rec := post(t, h, testToken, b)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("POST = %d %s, want a started job", rec.Code, rec.Body.String())
	}

	starter.mu.Lock()
	defer starter.mu.Unlock()

	if len(starter.requests) != 1 {
		t.Fatalf("starts = %d, want 1", len(starter.requests))
	}

	loc := starter.requests[0].Location
	if loc.Ref != "main" || loc.Revision != revision {
		t.Errorf("location = %+v, want ref main and the pinned revision", loc)
	}

	if strings.Contains(rec.Body.String(), `"refProtected":true`) {
		t.Errorf("body = %s, want refProtected not true for a pinned revision", rec.Body.String())
	}
}

// TestStartSourceFilterUnavailable proves that a start whose source filter
// the service cannot read answers 503 with a fixed text that names the
// namespace, holds no text of the port error, and writes a denial entry.
func TestStartSourceFilterUnavailable(t *testing.T) {
	t.Parallel()

	ns, err := namespace.ParseName("acme")
	if err != nil {
		t.Fatalf("ParseName = %v", err)
	}

	starter := newFakeStarter(t)
	starter.err = &job.SourceFilterError{Namespace: ns, Err: errFilterDriver}
	entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	h := newStartHandler(t, newAuthorizer(readsNamespace()...), newFakeJobs(), starter, entries)

	rec := post(t, h, testToken, goodBody)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d %s, want 503", rec.Code, rec.Body.String())
	}

	body := rec.Body.String()
	if !strings.Contains(body, "Source filter of acme is not available. Retry the start.") ||
		!strings.Contains(body, `"errorCode":"job.source-filter-unavailable"`) {
		t.Errorf("body = %s, want the code and the text of an unavailable source filter", body)
	}

	if loc := rec.Header().Get("Location"); loc != "" || strings.Contains(body, `"id":"job-`) {
		t.Errorf("Location = %q, body = %s, want no job in the answer", loc, body)
	}

	for _, leak := range []string{"hunter2", "10.0.0.7", "pq:"} {
		if strings.Contains(body, leak) {
			t.Errorf("body = %s, leaks %q", body, leak)
		}
	}

	assertSourceFilterDenial(t, entries)
}

// assertSourceFilterDenial checks that the start left one denial entry whose
// reason names the unreadable source filter and holds no driver text.
func assertSourceFilterDenial(t *testing.T, entries *recordingAudit) {
	t.Helper()

	if len(entries.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(entries.entries))
	}

	e := entries.entries[0]
	if e.Outcome != audit.OutcomeDenied ||
		!strings.HasPrefix(e.Reason, "the server cannot read the source filter on POST ") ||
		strings.Contains(e.Reason, "hunter2") {
		t.Errorf("entry = %+v, want a denial for an unreadable source filter", e)
	}
}
