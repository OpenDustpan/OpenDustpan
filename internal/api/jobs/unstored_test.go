package jobs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type fakeUnstored struct {
	rec  job.UnstoredReceipt
	body []byte
	err  error
}

func (f *fakeUnstored) Receipt(
	context.Context, namespace.Name, job.ID, string, string,
) (job.UnstoredReceipt, error) {
	if f.err != nil {
		return job.UnstoredReceipt{}, f.err
	}

	return f.rec, nil
}

func (f *fakeUnstored) Receipts(context.Context, namespace.Name, job.ID) ([]job.UnstoredReceipt, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.rec.Attempt == "" {
		return nil, nil
	}

	return []job.UnstoredReceipt{f.rec}, nil
}

func (f *fakeUnstored) Open(context.Context, namespace.Name, job.UnstoredReceipt) (io.ReadCloser, error) {
	if f.err != nil {
		return nil, f.err
	}

	return io.NopCloser(bytes.NewReader(f.body)), nil
}

type fakeInstaller struct {
	called  bool
	in      workspace.UnstoredInstall
	err     error
	records *idempotencytest.Memory
	version workspace.StateVersion
}

func newFakeInstaller() *fakeInstaller { return new(fakeInstaller) }

func (f *fakeInstaller) InstallUnstoredState(
	ctx context.Context, in *workspace.UnstoredInstall,
) (workspace.StateVersion, error) {
	f.called, f.in = true, *in
	if f.err != nil {
		return workspace.StateVersion{}, f.err
	}

	version := f.version
	if version.ID == "" {
		version.ID = workspace.StateVersionID("sv-recovered")
		version.Workspace = in.Workspace
	}

	if c, ok := idempotency.CompletionFrom(ctx); ok {
		if f.records == nil {
			return workspace.StateVersion{}, errFakeInstallerRecords
		}

		err := c.Finish(version, func(token string, a idempotency.Answer) error {
			return f.records.Complete(ctx, c.Ref, token, a)
		})
		if err != nil {
			return workspace.StateVersion{}, err
		}
	}

	return version, nil
}

const (
	unstoredAttempt    = "att-0123456789abcdef0123456789abcdef"
	unstoredInvocation = "inv-0123456789abcdef0123456789abcdef"
	unstoredSHA        = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
)

func unstoredJob(t *testing.T) job.Job {
	t.Helper()
	j := runningJob(t, testJob)
	j.Current = 0
	j.Phases = []job.Phase{
		{
			Kind:      job.PhaseApply,
			Operation: "op-lost",
			Claims:    1,
			Executor:  "runner-1",
			Steps: []job.StepRecord{
				{
					Name:        "apply",
					Token:       1,
					ExitCode:    0,
					StartedAt:   time.Unix(1, 0),
					FinishedAt:  time.Unix(2, 0),
					Log:         nil,
					Earlier:     nil,
					CleanupMode: "",
					RunAs:       nil,
				},
			},
			Waits:        0,
			Refusals:     nil,
			HeldToken:    0,
			ProxyLogs:    nil,
			StateVersion: "",
			Plan:         nil,
			Gates:        nil,
			Approvals:    nil,
			Decision:     nil,
			StartedAt:    time.Time{},
			FinishedAt:   time.Time{},
			ReportedAt:   time.Time{},
			Earlier:      nil,
		},
	}
	j.Spec.Steps = []job.Step{{
		Name: "apply", Role: job.RoleTool, Phase: job.PhaseApply, Args: []string{"tofu", "apply"},
		ChangesResources: true,
		Env:              nil,
		Dir:              "",
		Timeout:          0,
		AllowFailure:     false,
		Outputs:          nil,
	}}

	return j
}

func unstoredReceipt(t *testing.T) job.UnstoredReceipt {
	t.Helper()
	size := int64(5)

	return job.UnstoredReceipt{
		Job: testJob, Attempt: unstoredAttempt, Invocation: unstoredInvocation, WorkspaceID: testUnit,
		SessionID: "ses-1", Step: "apply", ClaimID: "op-lost/1", Timing: job.UnstoredTimely,
		Result: job.UnstoredKept, SHA256: unstoredSHA, Size: &size, ReceivedAt: time.Unix(3, 0).UTC(),
		StoredAt:        time.Unix(3, 0).UTC(),
		NamespaceID:     "",
		Reason:          "",
		ItemKey:         "",
		BlobKey:         "",
		StoredMD5:       "",
		StoredSize:      0,
		ExpiresAt:       time.Time{},
		Reconciled:      time.Time{},
		StoredVersionID: "",
		StoredBy:        "",
	}
}

func unstoredPath(suffix string) string {
	return jobPath("acme", testJob) + "/attempts/" + unstoredAttempt + "/invocations/" + unstoredInvocation +
		"/unstored-state" + suffix
}

func mustUnstoredJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}

	return raw
}

func serveWith(
	t *testing.T, h http.Handler, method, path string, body []byte,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(body))
	req.Header.Set("Authorization", "token "+testToken)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

type unstoredHandlerArgs struct {
	t     *testing.T
	authz identity.Authorizer
	store job.Store
	svc   *fakeUnstored
	inst  *fakeInstaller
	audit *testAudit
}

func unstoredHandler(args unstoredHandlerArgs) http.Handler {
	t := args.t
	t.Helper()
	cfg := handlerConfig(
		t,
		args.authz,
		handlerDeps{
			jobs:        args.store,
			entries:     args.audit,
			units:       nil,
			starter:     nil,
			artifacts:   nil,
			planReaders: nil,
			logs:        nil,
			cursors:     nil,
		},
	)
	cfg.Unstored = args.svc
	cfg.UnstoredInstaller = args.inst
	cfg.StateGuard = stategate.Off("test")

	return serveConfig(t, cfg)
}

func TestUnstoredStateDownload(t *testing.T) {
	t.Parallel()

	body := []byte("hello")
	svc := &fakeUnstored{rec: unstoredReceipt(t), body: body, err: nil}
	store := newFakeJobs(unstoredJob(t))
	auditStore := newTestAudit()
	authz := newAuthorizer(append(holdsBoth(),
		string(identity.ActionUnitRead)+" opentofu:acme/net",
		string(identity.ActionUnitReadSecrets)+" opentofu:acme/net",
	)...)
	h := unstoredHandler(unstoredHandlerArgs{
		t: t, authz: authz, store: store, svc: svc, inst: newFakeInstaller(), audit: auditStore,
	})

	rec := serveWith(t, h, http.MethodGet, unstoredPath(""), nil)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), body) {
		t.Fatalf("GET = %d %q, want 200 with the file", rec.Code, rec.Body.String())
	}
	entries := auditStore.entries
	if len(entries) != 1 || entries[0].Kind != "reveal" || entries[0].JobID != "" {
		t.Fatalf("audit entries = %+v, want one reveal of the recovery file", entries)
	}

	// Without the reveal right the download is refused and writes no entry.
	noSecrets := newAuthorizer(append(holdsBoth(),
		string(identity.ActionUnitRead)+" opentofu:acme/net",
	)...)
	h = unstoredHandler(unstoredHandlerArgs{
		t: t, authz: noSecrets, store: store, svc: svc, inst: newFakeInstaller(), audit: auditStore,
	})
	rec = serveWith(t, h, http.MethodGet, unstoredPath(""), nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET without read-secrets = %d, want 403", rec.Code)
	}
	if len(auditStore.entries) != 2 || auditStore.entries[1].Outcome == "success" ||
		auditStore.entries[1].Action != string(identity.ActionUnitReadSecrets) {
		t.Fatalf("audit entries after refusal = %+v, want the reveal and one denied entry", auditStore.entries)
	}

	// A missing receipt is 404 unstored-state.none.
	svc.err = job.ErrUnstoredNone
	h = unstoredHandler(unstoredHandlerArgs{
		t: t, authz: authz, store: store, svc: svc, inst: newFakeInstaller(), audit: newTestAudit(),
	})
	rec = serveWith(t, h, http.MethodGet, unstoredPath(""), nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "unstored-state.none") {
		t.Fatalf("GET without receipt = %d %s", rec.Code, rec.Body.String())
	}
}

func TestUnstoredStateStore(t *testing.T) {
	t.Parallel()
	unstoredStoreSuccess(t)
	unstoredStorePermissionAndDigest(t)
}

func unstoredStoreSuccess(t *testing.T) {
	t.Helper()
	body := []byte("hello")
	svc := &fakeUnstored{rec: unstoredReceipt(t), body: body, err: nil}
	inst := newFakeInstaller()
	store := newFakeJobs(unstoredJob(t))
	authz := unstoredFullWriteAuthorizer()
	h := unstoredHandler(unstoredHandlerArgs{
		t: t, authz: authz, store: store, svc: svc, inst: inst, audit: newTestAudit(),
	})
	payload := mustUnstoredJSON(t, map[string]string{"sha256": unstoredSHA, "version": ""})
	rec := serveWith(t, h, http.MethodPost, unstoredPath("/store"), payload)
	if rec.Code != http.StatusOK || !inst.called {
		t.Fatalf("POST = %d %s, called = %t", rec.Code, rec.Body.String(), inst.called)
	}
	if inst.in.Workspace != workspace.ID(testUnit) || inst.in.SHA256 != unstoredSHA ||
		!bytes.Equal(inst.in.Body, body) || inst.in.Job != testJob || inst.in.Phase != 0 ||
		inst.in.Attempt != unstoredAttempt || inst.in.Invocation != unstoredInvocation || inst.in.Actor != "ada" {
		t.Fatalf("install input = %+v", inst.in)
	}
}

func unstoredFullWriteAuthorizer() *recordingAuthorizer {
	return newAuthorizer(append(holdsBoth(),
		string(identity.ActionUnitReadSecrets)+" opentofu:acme/net",
		string(identity.ActionUnitWrite)+" opentofu:acme/net",
		string(identity.ActionUnitWriteForced)+" opentofu:acme/net",
	)...)
}

func unstoredWriteOnlyAuthorizer() *recordingAuthorizer {
	return newAuthorizer(append(holdsBoth(),
		string(identity.ActionUnitWrite)+" opentofu:acme/net",
	)...)
}

func unstoredStorePermissionAndDigest(t *testing.T) {
	t.Helper()
	body := []byte("hello")
	svc := &fakeUnstored{rec: unstoredReceipt(t), body: body, err: nil}
	store := newFakeJobs(unstoredJob(t))
	payload := mustUnstoredJSON(t, map[string]string{"sha256": unstoredSHA, "version": ""})
	inst2 := newFakeInstaller()
	h := unstoredHandler(unstoredHandlerArgs{
		t: t, authz: unstoredWriteOnlyAuthorizer(), store: store, svc: svc, inst: inst2, audit: newTestAudit(),
	})
	rec := serveWith(t, h, http.MethodPost, unstoredPath("/store"), payload)
	if rec.Code != http.StatusForbidden || inst2.called {
		t.Fatalf("POST without write-forced = %d called=%t", rec.Code, inst2.called)
	}
	noSecretsAuthz := newAuthorizer(append(holdsBoth(),
		string(identity.ActionUnitWrite)+" opentofu:acme/net",
		string(identity.ActionUnitWriteForced)+" opentofu:acme/net",
	)...)
	instSecrets := newFakeInstaller()
	h = unstoredHandler(unstoredHandlerArgs{
		t: t, authz: noSecretsAuthz, store: store, svc: svc, inst: instSecrets, audit: newTestAudit(),
	})
	rec = serveWith(t, h, http.MethodPost, unstoredPath("/store"), payload)
	if rec.Code != http.StatusForbidden || instSecrets.called {
		t.Fatalf("POST without read-secrets = %d called=%t", rec.Code, instSecrets.called)
	}
	inst3 := newFakeInstaller()
	h = unstoredHandler(unstoredHandlerArgs{
		t: t, authz: unstoredFullWriteAuthorizer(), store: store, svc: svc, inst: inst3, audit: newTestAudit(),
	})
	bad := mustUnstoredJSON(t, map[string]string{"sha256": "00", "version": ""})
	rec = serveWith(t, h, http.MethodPost, unstoredPath("/store"), bad)
	if rec.Code != http.StatusBadRequest || inst3.called {
		t.Fatalf("POST with bad digest = %d called=%t", rec.Code, inst3.called)
	}
}

var (
	_                       jobs.UnstoredService = (*fakeUnstored)(nil)
	errUnstoredStoreDown                         = errors.New("store down")
	errFakeInstallerRecords                      = errors.New("fake installer has no idempotency records")
)

// jobTokenAuthenticator signs in a job token of testJob for testToken.
type jobTokenAuthenticator struct{}

func (jobTokenAuthenticator) AuthenticateToken(_ context.Context, token string) (identity.Principal, error) {
	if token != testToken {
		return identity.Principal{}, identity.ErrUnauthenticated
	}
	return identity.Principal{
		Subject: "job-token", DisplayName: "job-token", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindWorkload,
		Credential: identity.CredentialJobToken, JobID: testJob,
	}, nil
}

// denyGuard is a state.write guard that refuses every write.
type denyGuard struct{}

func (denyGuard) GuardStateWrite(context.Context, gate.StateWrite) (gate.Decision, error) {
	return gate.Decision{
		Record: "gdr-test", Result: gate.ResultError,
		Requirements: nil, Warnings: nil, AutoApply: false,
		Basis:    "",
		Revision: "",
	}, &gate.RefusalError{
		Err: gate.ErrDenied, Record: "gdr-test", Messages: []string{"the gate refuses state writes"}, Job: nil,
	}
}

func (denyGuard) GuardStateStart(ctx context.Context, w gate.StateWrite, _ string) (gate.Decision, error) {
	return denyGuard{}.GuardStateWrite(ctx, w)
}

func (denyGuard) GuardJobWrite(context.Context, gate.StateWrite) error { return nil }

// fakeLastDurable answers the current state version of testUnit.
type fakeLastDurable struct {
	version workspace.StateVersion
	err     error
}

func (f fakeLastDurable) Current(context.Context, workspace.ID) (workspace.StateVersion, error) {
	return f.version, f.err
}

func TestUnstoredStateJobTokenRefused(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   []byte
	}{
		{"download", http.MethodGet, unstoredPath(""), nil},
		{"store", http.MethodPost, unstoredPath("/store"), []byte(`{"sha256":"` + unstoredSHA + `","version":""}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			auditStore := newTestAudit()
			cfg := handlerConfig(t, newAuthorizer(append(holdsBoth(),
				string(identity.ActionUnitRead)+" opentofu:acme/net",
				string(identity.ActionUnitReadSecrets)+" opentofu:acme/net",
				string(identity.ActionUnitWrite)+" opentofu:acme/net",
				string(identity.ActionUnitWriteForced)+" opentofu:acme/net",
			)...), handlerDeps{jobs: newFakeJobs(unstoredJob(t)), entries: auditStore, units: nil, starter: nil, artifacts: nil, planReaders: nil, logs: nil, cursors: nil})
			cfg.Authenticator = jobTokenAuthenticator{}
			cfg.Unstored = &fakeUnstored{rec: unstoredReceipt(t), body: []byte("hello"), err: nil}
			cfg.UnstoredInstaller = newFakeInstaller()
			cfg.StateGuard = stategate.Off("test")
			h := serveConfig(t, cfg)

			rec := serveWith(t, h, tc.method, tc.path, tc.body)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s = %d %s, want 404 for a job token", tc.name, rec.Code, rec.Body.String())
			}
			if len(auditStore.entries) == 0 || auditStore.entries[len(auditStore.entries)-1].Outcome == "success" {
				t.Fatalf("audit entries = %+v, want a denial", auditStore.entries)
			}
		})
	}
}

func TestUnstoredStateStoreRefusals(t *testing.T) {
	t.Parallel()

	body := []byte("hello")
	authz := newAuthorizer(append(holdsBoth(),
		string(identity.ActionUnitReadSecrets)+" opentofu:acme/net",
		string(identity.ActionUnitWrite)+" opentofu:acme/net",
		string(identity.ActionUnitWriteForced)+" opentofu:acme/net",
	)...)
	payload := mustUnstoredJSON(t, map[string]string{"sha256": unstoredSHA, "version": ""})

	for _, tc := range []struct {
		name     string
		install  error
		guard    stategate.Guard
		want     int
		wantCode string
	}{
		{"gate refusal", nil, denyGuard{}, http.StatusForbidden, "access.denied"},
		{"manual lock", workspace.ErrLocked, stategate.Off("test"), http.StatusConflict, "state-version.upload-locked"},
		{"hold ended", workspace.ErrUnstoredNotHeld, stategate.Off("test"), http.StatusConflict, "unstored-state.not-held"},
		{"already stored", workspace.ErrUnstoredStored, stategate.Off("test"), http.StatusConflict, "unstored-state.stored"},
		{"late receipt", workspace.ErrUnstoredLate, stategate.Off("test"), http.StatusConflict, "unstored-state.late"},
		{"partial claim", workspace.ErrUnstoredClaimed, stategate.Off("test"), http.StatusConflict, "unstored-state.claimed"},
		{"not next", workspace.ErrUnstoredNotNext, stategate.Off("test"), http.StatusConflict, "unstored-state.not-next"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := &fakeUnstored{rec: unstoredReceipt(t), body: body, err: nil}
			inst := newFakeInstaller()
			inst.err = tc.install
			cfg := handlerConfig(
				t,
				authz,
				handlerDeps{
					jobs:        newFakeJobs(unstoredJob(t)),
					entries:     newTestAudit(),
					units:       nil,
					starter:     nil,
					artifacts:   nil,
					planReaders: nil,
					logs:        nil,
					cursors:     nil,
				},
			)
			cfg.Unstored = svc
			cfg.UnstoredInstaller = inst
			cfg.StateGuard = tc.guard
			h := serveConfig(t, cfg)

			rec := serveWith(t, h, http.MethodPost, unstoredPath("/store"), payload)
			if rec.Code != tc.want {
				t.Fatalf("%s = %d %s, want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
			}
			if tc.wantCode != "" && !strings.Contains(rec.Body.String(), tc.wantCode) {
				t.Fatalf("%s body = %s, want code %s", tc.name, rec.Body.String(), tc.wantCode)
			}
			if tc.name == "gate refusal" && inst.called {
				t.Fatal("the installer ran after a gate refusal")
			}
		})
	}

	// A missing state.write guard refuses the store closed.
	cfg := handlerConfig(
		t,
		authz,
		handlerDeps{
			jobs:        newFakeJobs(unstoredJob(t)),
			entries:     newTestAudit(),
			units:       nil,
			starter:     nil,
			artifacts:   nil,
			planReaders: nil,
			logs:        nil,
			cursors:     nil,
		},
	)
	cfg.Unstored = &fakeUnstored{rec: unstoredReceipt(t), body: body, err: nil}
	cfg.UnstoredInstaller = newFakeInstaller()
	h := serveConfig(t, cfg)
	rec := serveWith(t, h, http.MethodPost, unstoredPath("/store"), payload)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "gate.unavailable") {
		t.Fatalf("POST without guard = %d %s, want 503 gate.unavailable", rec.Code, rec.Body.String())
	}
}

func TestUnstoredStateStoreReplaysAKey(t *testing.T) {
	t.Parallel()
	body := []byte("hello")
	svc := &fakeUnstored{rec: unstoredReceipt(t), body: body, err: nil}
	records := idempotencytest.NewMemory()
	var replayed workspace.StateVersion
	replayed.ID = "sv-replayed"
	inst := newFakeInstaller()
	inst.records = records
	inst.version = replayed
	store := newFakeJobs(unstoredJob(t))
	authz := unstoredFullWriteAuthorizer()
	idem, err := idempotent.New(idempotent.Config{
		Store: records, Logger: slog.New(slog.DiscardHandler), Now: nil, MaxBodyBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := unstoredReplayHandler(unstoredHandlerArgs{
		t: t, authz: authz, store: store, svc: svc, inst: inst, audit: newTestAudit(),
	}, idem)
	send := unstoredStoreSender(t, h)
	payload := `{"sha256":"` + unstoredSHA + `","version":""}`
	first := send(payload, "Idempotency-Key", "one")
	checkFirstReplay(t, first)
	again := send(payload, "Idempotency-Key", "one")
	if again.Code != http.StatusOK || again.Body.String() != first.Body.String() ||
		again.Header().Get("Idempotent-Replayed") != "true" ||
		again.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("repeat = %d %s, want the stored answer", again.Code, again.Body.String())
	}
	if !inst.called {
		t.Fatal("the installer ran no request")
	}
	other := send(`{"sha256":"`+unstoredSHA+`","version":"sv-other"}`, "Idempotency-Key", "one")
	if other.Code != http.StatusUnprocessableEntity {
		t.Fatalf("same key with another body = %d %s, want 422", other.Code, other.Body.String())
	}
	unstoredReplayWithoutRecords(t, authz, store, svc, payload)
}

func unstoredReplayHandler(args unstoredHandlerArgs, idem *idempotent.Middleware) http.Handler {
	t := args.t
	t.Helper()
	cfg := handlerConfig(t, args.authz, handlerDeps{
		jobs: args.store, entries: args.audit, units: nil, starter: nil, artifacts: nil,
		planReaders: nil, logs: nil, cursors: nil,
	})
	cfg.Unstored = args.svc
	cfg.UnstoredInstaller = args.inst
	cfg.StateGuard = stategate.Off("test")
	cfg.Idempotency = idem

	return serveConfig(t, cfg)
}

func unstoredStoreSender(t *testing.T, h http.Handler) func(string, ...string) *httptest.ResponseRecorder {
	t.Helper()
	return func(payload string, headers ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, unstoredPath("/store"),
			strings.NewReader(payload))
		req.Header.Set("Authorization", "token "+testToken)
		req.Header.Set("Content-Type", "application/json")
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Add(headers[i], headers[i+1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		return rec
	}
}

func checkFirstReplay(t *testing.T, first *httptest.ResponseRecorder) {
	t.Helper()
	if first.Code != http.StatusOK {
		t.Fatalf("first = %d %s, want 200", first.Code, first.Body.String())
	}
	if !strings.Contains(first.Body.String(), `"stored":{"version":"sv-replayed"`) {
		t.Fatalf("first body = %s, want the stored version", first.Body.String())
	}
	if first.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", first.Header().Get("Cache-Control"))
	}
}

func unstoredReplayWithoutRecords(
	t *testing.T, authz identity.Authorizer, store job.Store, svc *fakeUnstored, payload string,
) {
	t.Helper()
	noID := handlerConfig(t, authz, handlerDeps{
		jobs: store, entries: newTestAudit(), units: nil, starter: nil, artifacts: nil,
		planReaders: nil, logs: nil, cursors: nil,
	})
	noID.Unstored = svc
	noID.UnstoredInstaller = newFakeInstaller()
	noID.StateGuard = stategate.Off("test")
	h := serveConfig(t, noID)
	rec := unstoredStoreSender(t, h)(payload, "Idempotency-Key", "one")
	if rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "request.idempotency-key-unavailable") {
		t.Fatalf("key without records = %d %s, want 400", rec.Code, rec.Body.String())
	}
}

type unstoredDocumentResponse struct {
	UnstoredState []unstoredDocumentItem `json:"unstoredState"`
}

type unstoredDocumentItem struct {
	Attempt            string               `json:"attempt"`
	Invocation         string               `json:"invocation"`
	Step               string               `json:"step"`
	Result             string               `json:"result"`
	Scope              string               `json:"scope"`
	LastDurableVersion string               `json:"lastDurableVersion"`
	Size               *int64               `json:"size"`
	SHA256             string               `json:"sha256"`
	Limit              int64                `json:"limit"`
	Late               bool                 `json:"late"`
	ReceivedAt         string               `json:"receivedAt"`
	ExpiresAt          string               `json:"expiresAt"`
	ExpiringSoon       bool                 `json:"expiringSoon"`
	ReconciledAt       string               `json:"reconciledAt"`
	Stored             *unstoredStoredInDoc `json:"stored"`
}

type unstoredStoredInDoc struct {
	Version string `json:"version"`
	By      string `json:"by"`
	At      string `json:"at"`
}

func TestUnstoredStateJobDocument(t *testing.T) {
	t.Parallel()
	rec := unstoredReceipt(t)
	rec.Timing = job.UnstoredLate
	rec.ExpiresAt = time.Unix(5, 0).UTC()
	rec.StoredVersionID = "sv-recovered"
	rec.StoredBy = "alice"
	rec.StoredAt = time.Unix(4, 0).UTC()
	rec.Reconciled = time.Unix(4, 0).UTC()
	rec.ExpiresAt = time.Unix(4, 0).UTC().Add(job.UnstoredExpiryWarning - time.Hour)
	j := unstoredJob(t)
	authz := newAuthorizer(append(holdsBoth(),
		string(identity.ActionUnitRead)+" opentofu:acme/net",
		string(identity.ActionUnitReadSecrets)+" opentofu:acme/net",
	)...)
	cfg := handlerConfig(t, authz, handlerDeps{
		jobs: newFakeJobs(j), entries: newTestAudit(), units: nil, starter: nil, artifacts: nil,
		planReaders: nil, logs: nil, cursors: nil,
	})
	cfg.Unstored = &fakeUnstored{rec: rec, body: nil, err: nil}
	var current workspace.StateVersion
	current.ID = "sv-current"
	cfg.LastDurable = fakeLastDurable{version: current, err: nil}
	h := serveConfig(t, cfg)
	resp := serveWith(t, h, http.MethodGet, jobPath("acme", testJob), nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("GET job = %d %s", resp.Code, resp.Body.String())
	}
	var doc unstoredDocumentResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode job: %v", err)
	}
	if len(doc.UnstoredState) != 1 {
		t.Fatalf("unstoredState = %+v, want one item", doc.UnstoredState)
	}
	checkUnstoredDocumentItem(t, doc.UnstoredState[0])
}

func checkUnstoredDocumentItem(t *testing.T, got unstoredDocumentItem) {
	t.Helper()
	checkUnstoredDocumentIdentity(t, got)
	checkUnstoredDocumentState(t, got)
	checkUnstoredDocumentStored(t, got)
}

func checkUnstoredDocumentIdentity(t *testing.T, got unstoredDocumentItem) {
	t.Helper()
	if got.Attempt != unstoredAttempt || got.Invocation != unstoredInvocation || got.Step != "apply" ||
		got.Result != job.UnstoredKept {
		t.Fatalf("unstoredState item = %+v", got)
	}
	if got.LastDurableVersion != "sv-current" || got.SHA256 != unstoredSHA {
		t.Fatalf("unstoredState item = %+v", got)
	}
}

func checkUnstoredDocumentState(t *testing.T, got unstoredDocumentItem) {
	t.Helper()
	if got.Size == nil || *got.Size != 5 || got.Limit != job.MaxUnstoredStateBytes || !got.Late {
		t.Fatalf("unstoredState item = %+v", got)
	}
	if got.Scope != "whole-workspace" || got.ReceivedAt == "" || got.ExpiresAt == "" || !got.ExpiringSoon ||
		got.ReconciledAt == "" {
		t.Fatalf("unstoredState item = %+v", got)
	}
}

func checkUnstoredDocumentStored(t *testing.T, got unstoredDocumentItem) {
	t.Helper()
	if got.Stored == nil || got.Stored.Version != "sv-recovered" || got.Stored.By != "alice" ||
		got.Stored.At == "" {
		t.Fatalf("unstoredState item = %+v", got)
	}
}

func TestUnstoredStateDownloadRefusesBadShapes(t *testing.T) {
	t.Parallel()

	authz := newAuthorizer(append(holdsBoth(),
		string(identity.ActionUnitRead)+" opentofu:acme/net",
		string(identity.ActionUnitReadSecrets)+" opentofu:acme/net",
	)...)
	for _, tc := range []struct {
		name string
		path string
		rec  job.UnstoredReceipt
		err  error
	}{
		{"bad attempt", "/attempts/att-x/invocations/" + unstoredInvocation + "/unstored-state", unstoredReceipt(t), nil},
		{"other job", unstoredPath(""), func() job.UnstoredReceipt {
			r := unstoredReceipt(t)
			r.Job = otherJob
			return r
		}(), nil},
		{"loss record", unstoredPath(""), func() job.UnstoredReceipt {
			r := unstoredReceipt(t)
			r.Result = job.UnstoredLost
			return r
		}(), nil},
		{"store failure", unstoredPath(""), unstoredReceipt(t), errUnstoredStoreDown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := &fakeUnstored{rec: tc.rec, body: []byte("hello"), err: tc.err}
			cfg := handlerConfig(
				t,
				authz,
				handlerDeps{
					jobs:        newFakeJobs(unstoredJob(t)),
					entries:     newTestAudit(),
					units:       nil,
					starter:     nil,
					artifacts:   nil,
					planReaders: nil,
					logs:        nil,
					cursors:     nil,
				},
			)
			cfg.Unstored = svc
			cfg.UnstoredInstaller = newFakeInstaller()
			cfg.StateGuard = stategate.Off("test")
			h := serveConfig(t, cfg)
			path := tc.path
			if !strings.HasPrefix(path, "/") {
				path = "/api/dustpan/v1/namespaces/acme/jobs/" + testJob + path
			}
			rec := serveWith(t, h, http.MethodGet, path, nil)
			if rec.Code == http.StatusOK {
				t.Fatalf("%s GET succeeded with %q", tc.name, rec.Body.String())
			}
		})
	}
}
