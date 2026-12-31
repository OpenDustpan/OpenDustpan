package jobs_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// addressRefused refuses every check as the IP allowlist gate does for a
// client address outside the allowlist of the namespace.
type addressRefused struct{}

func (addressRefused) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return errors.Join(identity.ErrDenied, ipallow.ErrAddressNotAllowed)
}

func (addressRefused) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, errNoListing
}

// errAuthorizationFailed is the error of an authorizer that cannot decide.
var errAuthorizationFailed = errors.New("authorizer is unavailable")

// authorizationFailed fails every check with an error that is neither a denial
// nor an address refusal.
type authorizationFailed struct{}

func (authorizationFailed) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return errAuthorizationFailed
}

func (authorizationFailed) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, errNoListing
}

// newRefusalHandler returns a handler with authz, records and limiter for its
// refusals.
func newRefusalHandler(
	t *testing.T, authz identity.Authorizer, records audit.Store, limiter *denylimit.Limiter,
) *jobsapi.Handler {
	t.Helper()

	namespaces, err := namespace.NewService(
		namespace.Config{Store: fakeNamespaces{}, Now: nil, Installation: "test-region"},
	)
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	handler, err := jobsapi.NewHandler(jobsapi.Config{
		Idempotency: nil,
		Edits:       nil,
		Decisions:   nil,
		AddressGate: nil,
		Principals:  nil,
		Namespaces:  namespaces,
		Jobs:        newFakeJobs(runningJob(t, testJob)),
		Units:       nil,
		Artifacts:   nil,
		PlanReaders: nil, PlanRevealers: nil,
		Starter:           nil,
		Freezes:           nil,
		Workers:           nil,
		Pools:             nil,
		Runners:           nil,
		Authenticator:     tokenAuthenticator{},
		Authorizer:        authz,
		Audit:             records,
		OnAuditFailure:    nil,
		DenialLimiter:     limiter,
		Sessions:          nil,
		Logger:            slog.New(slog.DiscardHandler),
		Now:               nil,
		Logs:              nil,
		Cursors:           nil,
		Approvers:         gate.ApproverPolicy{Production: false, IsDev: nil},
		FreshPolicy:       nil,
		Unstored:          nil,
		UnstoredInstaller: nil,
		LastDurable:       nil,
		StateGuard:        nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return handler
}

// writingLimiter returns a limiter whose window ends between two refusals, so
// that each refusal writes one entry and the test can count them.
func writingLimiter() *denylimit.Limiter {
	var mu sync.Mutex

	now := time.Unix(1_800_000_000, 0)

	return denylimit.New(denylimit.Config{
		Window: time.Second, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()

			now = now.Add(2 * time.Second)

			return now
		},
	})
}

// checkDenialEntries checks the denial entries of one request: the count, and
// the outcome, the action, the start of the reason when reason is not empty,
// and the namespace when scope is not empty.
func checkDenialEntries(t *testing.T, got []audit.Entry, want int, reason string, scope namespace.Name) {
	t.Helper()

	if len(got) != want {
		t.Fatalf("wrote %d denial entries, want %d: %+v", len(got), want, got)
	}

	for i := range got {
		if got[i].Outcome != audit.OutcomeDenied || got[i].Action != string(identity.ActionNamespaceRead) {
			t.Errorf("entry %d = %+v, want a denial of %s", i, got[i], identity.ActionNamespaceRead)
		}

		if reason != "" && !strings.HasPrefix(got[i].Reason, reason) {
			t.Errorf("entry %d has reason %q, want the prefix %q", i, got[i].Reason, reason)
		}

		if scope != "" && got[i].Namespace != scope {
			t.Errorf("entry %d has namespace %q, want %q", i, got[i].Namespace, scope)
		}
	}
}

// TestAddressOutsideTheAllowlistAnswers403 proves that the read and the start
// of a job answer 403 with access.ip-not-allowed for a client address outside
// the IP allowlist, as the other routes of the namespace do, and not the 404
// of a job that the caller cannot read. No job starts.
func TestAddressOutsideTheAllowlistAnswers403(t *testing.T) {
	t.Parallel()

	want := func(name string) errcodetest.Cause {
		return errcodetest.Cause{
			Name: name, Err: nil, Code: errcode.AccessIPNotAllowed, Message: "forbidden", Fixed: true,
		}
	}

	// A job that exists, a job that does not exist, a job in a namespace that
	// does not exist and a malformed job ID all answer the same 403: the
	// refusal does not tell whether the object exists.
	read := newHandler(t, addressRefused{}, newFakeJobs(runningJob(t, testJob)))

	for _, path := range []string{
		jobPath("acme", testJob),
		jobPath("acme", "job-unknownunknownunknow"),
		jobPath("absent", testJob),
		jobPath("absent", "job-unknownunknownunknow"),
	} {
		rec := serve(t, read, request{method: http.MethodGet, path: path, token: testToken})
		errcodetest.Check(t, rec.Code, rec.Body.Bytes(), want("read "+path))
	}

	starter := newFakeStarter(t)
	start := newStartHandler(t, addressRefused{}, newFakeJobs(), starter, nil)
	rec := post(t, start, testToken, goodBody)
	errcodetest.Check(t, rec.Code, rec.Body.Bytes(), want("start a job"))

	if starter.calls() != 0 {
		t.Fatalf("the job service got %d starts, want none", starter.calls())
	}
}

// TestRefusedReadWritesOneDenialEntry proves that one refused read writes one
// denial entry. An address outside the allowlist writes its entry in
// checkAddress. A policy refusal of the namespace read writes its entry in
// AuthorizeObject, and checkAddress writes none. A policy refusal of a
// namespace that does not exist writes nothing, because the lookup answers 404
// and never checks the policy on that name. An authorizer that cannot decide
// is refused and writes one entry with a fixed reason.
func TestRefusedReadWritesOneDenialEntry(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		authz   identity.Authorizer
		path    string
		status  int
		entries int
		reason  string
		scope   namespace.Name
	}{
		{
			name: "address outside the allowlist", authz: addressRefused{},
			path: jobPath("acme", testJob), status: http.StatusForbidden, entries: 1, reason: "", scope: "",
		},
		{
			name: "policy refuses the namespace read", authz: newAuthorizer(),
			path: jobPath("acme", testJob), status: http.StatusNotFound, entries: 1, reason: "", scope: "",
		},
		{
			name: "unknown namespace under a policy that refuses everything", authz: newAuthorizer(),
			path: jobPath("absent", testJob), status: http.StatusNotFound, entries: 0, reason: "", scope: "",
		},
		{
			name: "allowed request", authz: newAuthorizer(holdsBoth()...),
			path: jobPath("acme", testJob), status: http.StatusOK, entries: 0, reason: "", scope: "",
		},
		{
			name: "authorizer failure", authz: authorizationFailed{},
			path: jobPath("acme", testJob), status: http.StatusInternalServerError, entries: 1,
			reason: refusal.ReasonFailed, scope: "",
		},
		{
			name: "authorizer failure on an unknown namespace", authz: authorizationFailed{},
			path: jobPath("absent", testJob), status: http.StatusInternalServerError, entries: 1,
			reason: refusal.ReasonFailed, scope: audit.ServerScope,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
			h := newRefusalHandler(t, tc.authz, store, writingLimiter())

			rec := serve(t, h, request{method: http.MethodGet, path: tc.path, token: testToken})
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}

			checkDenialEntries(t, store.entries, tc.entries, tc.reason, tc.scope)
		})
	}
}

// TestCheckAddressRefusesAnAddressOutsideTheAllowlist proves that the address
// check alone refuses an address outside the allowlist and writes one denial
// entry, before any other check of the route runs.
func TestCheckAddressRefusesAnAddressOutsideTheAllowlist(t *testing.T) {
	t.Parallel()

	store := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	h := newRefusalHandler(t, addressRefused{}, store, writingLimiter())

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, jobPath("acme", testJob), http.NoBody)
	req.SetPathValue("namespace", "acme")

	p, authErr := tokenAuthenticator{}.AuthenticateToken(t.Context(), testToken)
	if authErr != nil {
		t.Fatalf("authentication: %v", authErr)
	}

	err := jobsapi.CheckAddress(t.Context(), h, req, p)
	if !errors.Is(err, ipallow.ErrAddressNotAllowed) {
		t.Fatalf("error = %v, want an address refusal", err)
	}

	checkDenialEntries(t, store.entries, 1, "", "")
}

// TestCheckAddressRefusesAnAuthorizerError proves that an authorizer error
// stops the address check and writes one denial entry.
func TestCheckAddressRefusesAnAuthorizerError(t *testing.T) {
	t.Parallel()

	store := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	h := newRefusalHandler(t, authorizationFailed{}, store, writingLimiter())

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, jobPath("acme", testJob), http.NoBody)
	req.SetPathValue("namespace", "acme")

	p, authErr := tokenAuthenticator{}.AuthenticateToken(t.Context(), testToken)
	if authErr != nil {
		t.Fatalf("authentication: %v", authErr)
	}

	err := jobsapi.CheckAddress(t.Context(), h, req, p)
	if !errors.Is(err, errAuthorizationFailed) {
		t.Fatalf("error = %v, want the authorizer error", err)
	}

	checkDenialEntries(t, store.entries, 1, refusal.ReasonFailed, "")
}

// checkSameAnswer checks that two answers have the same status, body and
// headers.
func checkSameAnswer(t *testing.T, a, b *httptest.ResponseRecorder) {
	t.Helper()

	if a.Code != b.Code {
		t.Fatalf("status = %d, want %d", a.Code, b.Code)
	}

	if !bytes.Equal(a.Body.Bytes(), b.Body.Bytes()) {
		t.Fatalf("body = %q, want %q", a.Body.String(), b.Body.String())
	}

	if !maps.EqualFunc(a.Header(), b.Header(), slices.Equal) {
		t.Fatalf("headers = %v, want %v", a.Header(), b.Header())
	}
}

// TestAuthorizerErrorAnswersTheSameForAnyNamespace proves that an authorizer
// error answers the same 500 to a request for a namespace that exists and to
// one for a namespace that does not exist, so the answer does not tell whether
// the namespace exists.
func TestAuthorizerErrorAnswersTheSameForAnyNamespace(t *testing.T) {
	t.Parallel()

	h := newRefusalHandler(
		t, authorizationFailed{},
		&recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}, writingLimiter(),
	)

	known := serve(t, h, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})
	unknown := serve(t, h, request{method: http.MethodGet, path: jobPath("absent", testJob), token: testToken})

	checkSameAnswer(t, known, unknown)

	for _, rec := range []*httptest.ResponseRecorder{known, unknown} {
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusInternalServerError, rec.Body.String())
		}
	}
}

// unitGrantOnly refuses the namespace read by policy, and allows every other
// check, as for a principal with a grant on a collection or a unit only. It
// does not check the client address.
type unitGrantOnly struct{}

func (unitGrantOnly) Authorize(
	_ context.Context,
	_ identity.Principal,
	action identity.Action,
	_ identity.Object,
) error {
	if action == identity.ActionNamespaceRead {
		return identity.ErrDenied
	}

	return nil
}

func (unitGrantOnly) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, errNoListing
}

// refusedAddresses is a policy-free address gate that refuses every address.
type refusedAddresses struct{}

func (refusedAddresses) CheckAddress(context.Context, namespace.Name) error {
	return errors.Join(identity.ErrDenied, ipallow.ErrAddressNotAllowed)
}

// TestAddressGateRefusesWithNoNamespaceRead proves that a principal without
// read on the namespace, with a grant on a unit only, gets the same 403 from a
// refused client address for a job that exists and for one that does not.
// The address gate asks no policy, so the policy refusal of the namespace
// read does not let the request reach the job store.
func TestAddressGateRefusesWithNoNamespaceRead(t *testing.T) {
	t.Parallel()

	namespaces, err := namespace.NewService(
		namespace.Config{Store: fakeNamespaces{}, Now: nil, Installation: "test-region"},
	)
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	store := newFakeJobs(runningJob(t, testJob))

	handler, err := jobsapi.NewHandler(jobsapi.Config{
		Idempotency: nil,
		Edits:       nil,
		Decisions:   nil,
		Principals:  nil,
		AddressGate: refusedAddresses{},
		Namespaces:  namespaces, Jobs: store, Units: nil, Artifacts: nil, PlanReaders: nil, PlanRevealers: nil,
		Starter: nil, Freezes: nil, Workers: nil, Pools: nil, Runners: nil,
		Authenticator: tokenAuthenticator{}, Authorizer: unitGrantOnly{},
		Audit: newTestAudit(), OnAuditFailure: nil, DenialLimiter: nil,
		Sessions: nil, Logger: slog.New(slog.DiscardHandler), Now: nil,
		Logs: nil, Cursors: nil, Approvers: gate.ApproverPolicy{Production: false, IsDev: nil},
		FreshPolicy:       nil,
		Unstored:          nil,
		UnstoredInstaller: nil,
		LastDurable:       nil,
		StateGuard:        nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	for _, path := range []string{jobPath("acme", testJob), jobPath("acme", "job-unknownunknownunknow")} {
		rec := serve(t, handler, request{method: http.MethodGet, path: path, token: testToken})
		errcodetest.Check(t, rec.Code, rec.Body.Bytes(), errcodetest.Cause{
			Name: "read " + path, Err: nil, Code: errcode.AccessIPNotAllowed, Message: "forbidden", Fixed: true,
		})
	}

	if got := store.called(); len(got) != 0 {
		t.Errorf("job store calls = %q, want none", got)
	}
}
