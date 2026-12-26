package dustpan_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/secret"
)

const runnerAdminToken = "runner-admin-token-0123456789abcdef"

// runnerOptions returns the options of a server over a SQLite store with the
// namespace acme. The public URL is publicURL. Each extra builds an option
// from the store, for example the runner stores.
func runnerOptions(
	t *testing.T, publicURL string, extra ...func(st *sqlite.Store) dustpan.Option,
) []dustpan.Option {
	t.Helper()

	return runnerOptionsOn(t, openSQLite(t), publicURL, extra...)
}

func runnerOptionsOn(
	t *testing.T, st *sqlite.Store, publicURL string, extra ...func(st *sqlite.Store) dustpan.Option,
) []dustpan.Option {
	t.Helper()

	blobs, err := fs.Open(filepath.Join(t.TempDir(), "blobs"))
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := blobs.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.Unix(0, 0),
		Name:                "acme",
		PrimaryInstallation: installationName,
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err = st.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("key wrapper: %v", err)
	}

	authn := tokenMapAuthenticator{tokens: map[string]identity.Principal{
		runnerAdminToken: {
			Subject: "operator", DisplayName: "operator", Admin: true, TokenID: "", TokenExpiresAt: time.Time{},
			TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
		},
	}}

	base := []dustpan.Option{
		dustpan.WithInstallation(installationName), dustpan.WithNamespaceStore(st), dustpan.WithStackStore(st),
		dustpan.WithUpdateStore(st), dustpan.WithCheckpointStore(st), dustpan.WithEventStore(st),
		dustpan.WithSecretKeyStore(st), dustpan.WithSecretWrapper(wrapper), dustpan.WithWorkspaceStore(st),
		dustpan.WithStateStore(st), dustpan.WithBlobStore(blobs), dustpan.WithInventoryReader(st),
		dustpan.WithAuthenticator(authn), dustpan.WithDurableStore(st.DurableOperations()),
		dustpan.WithPublicURL(publicURL),
		dustpan.WithSettings(st.SettingStore(), access.SettingDeclarations(), nil),
	}
	extras := make([]dustpan.Option, 0, len(extra))
	for _, option := range extra {
		extras = append(extras, option(st))
	}

	return slices.Concat(base, extras)
}

// runnerServer returns the started handler of a server over a SQLite store
// with the options of runnerOptions.
func runnerServer(
	t *testing.T, publicURL string, extra ...func(st *sqlite.Store) dustpan.Option,
) http.Handler {
	t.Helper()

	return runnerServerOn(t, openSQLite(t), publicURL, extra...)
}

func runnerServerOn(
	t *testing.T, st *sqlite.Store, publicURL string, extra ...func(st *sqlite.Store) dustpan.Option,
) http.Handler {
	t.Helper()

	srv, err := dustpan.NewServer(runnerOptionsOn(t, st, publicURL, extra...)...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	return startedHandler(t, srv)
}

// claimerWithNoBlock is a job claimer that cannot block the job of a refused
// claim: it hides the Block method of the claimer that it wraps.
type claimerWithNoBlock struct {
	job.Claimer
}

// TestRunnerWiringRefusesAClaimerThatCannotBlock proves that a server that
// keeps claims does not start with a job claimer that cannot block the job of
// a refused claim: such a job would stay dispatched with a live token.
func TestRunnerWiringRefusesAClaimerThatCannotBlock(t *testing.T) {
	t.Parallel()

	opts := runnerOptions(t, "https://dustpan.test/",
		withRunnerStores,
		func(s *sqlite.Store) dustpan.Option { return dustpan.WithJobStore(s.Jobs()) },
		func(s *sqlite.Store) dustpan.Option {
			return dustpan.WithJobClaimer(func(g job.GateGuard) job.Claimer {
				return claimerWithNoBlock{Claimer: job.NewClaimer(s.Jobs(), s.DurableOperations(), s, g)}
			})
		},
	)

	srv, err := dustpan.NewServer(opts...)
	if err == nil {
		err = srv.Start(t.Context())
	}

	if err == nil || !strings.Contains(err.Error(), "cannot block") {
		t.Fatalf("server with a claimer that cannot block = %v, want a refusal", err)
	}
}

// claimerWithNoGate is a job claimer that can block the job of a refused
// claim but takes no apply gate: it is not the durable claimer.
type claimerWithNoGate struct {
	*job.DurableClaimer
}

// TestRunnerWiringRefusesAClaimerWithNoApplyGate proves that a server does not
// start with a job claimer that cannot take the apply gate: its Finish would
// end an apply phase that the job layer did not check.
func TestRunnerWiringRefusesAClaimerWithNoApplyGate(t *testing.T) {
	t.Parallel()

	opts := runnerOptions(t, "https://dustpan.test/",
		withRunnerStores,
		func(s *sqlite.Store) dustpan.Option { return dustpan.WithJobStore(s.Jobs()) },
		func(s *sqlite.Store) dustpan.Option {
			return dustpan.WithJobClaimer(func(g job.GateGuard) job.Claimer {
				return claimerWithNoGate{DurableClaimer: job.NewClaimer(s.Jobs(), s.DurableOperations(), s, g)}
			})
		},
	)

	srv, err := dustpan.NewServer(opts...)
	if err == nil {
		err = srv.Start(t.Context())
	}

	if err == nil || !strings.Contains(err.Error(), "apply gate") {
		t.Fatalf("server with a claimer that takes no apply gate = %v, want a refusal", err)
	}
}

// withRunnerStores gives the server the runner stores of the SQLite store.
func withRunnerStores(st *sqlite.Store) dustpan.Option {
	return dustpan.WithRunners(st.Runners())
}

func runnerRequest(t *testing.T, h http.Handler, path, token string) *httptest.ResponseRecorder {
	t.Helper()

	body := strings.NewReader(`{"name":"prod","purpose":"jobs"}`)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, body)
	if token != "" {
		req.Header.Set("Authorization", "token "+token)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

// TestOldRunnerPathsAnswerNotFound proves that a path under the old
// management prefix has no alias: it answers 404 with no redirect and
// creates nothing, even with an admin token.
func TestOldRunnerPathsAnswerNotFound(t *testing.T) {
	t.Parallel()

	mounted := runnerServer(t, "https://dustpan.test/", withRunnerStores)

	for _, path := range []string{
		"/api/runners/acme/pools",
		"/api/runners/acme/pools/rp-1/runners",
		"/api/runners/acme/runners/rn-1/retire",
	} {
		rec := runnerRequest(t, mounted, path, runnerAdminToken)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("POST %s = %d %s, want 404", path, rec.Code, rec.Body.String())
		}

		if rec.Header().Get("Location") != "" {
			t.Errorf("POST %s: answer redirects to %q, want no redirect", path, rec.Header().Get("Location"))
		}
	}
}

// TestRunnerRoutesAreMountedWithTheStores proves the server serves the
// management API and the protocol only with runner stores and a public URL.
func TestRunnerRoutesAreMountedWithTheStores(t *testing.T) {
	t.Parallel()

	mounted := runnerServer(t, "https://dustpan.test/", withRunnerStores)

	rec := runnerRequest(t, mounted, "/api/dustpan/v1/namespaces/acme/runner-pools", runnerAdminToken)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create pool = %d %s, want 201", rec.Code, rec.Body.String())
	}

	rec = runnerRequest(t, mounted, "/runner/v1/poll", "")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), protocol.ErrorInvalid) {
		t.Fatalf("poll with no release = %d %s, want 400 invalid in the protocol shape", rec.Code, rec.Body.String())
	}

	if rec.Header().Get(protocol.HeaderRelease) == "" {
		t.Errorf("the answer has no %s header", protocol.HeaderRelease)
	}

	for name, h := range map[string]http.Handler{
		"no runner stores": runnerServer(t, "https://dustpan.test"),
		"no public URL":    runnerServer(t, "", withRunnerStores),
	} {
		rec = runnerRequest(t, h, "/runner/v1/poll", "")
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: poll = %d %s, want a refusal of an unserved path", name, rec.Code, rec.Body.String())
		}

		rec = runnerRequest(t, h, "/api/dustpan/v1/namespaces/acme/runner-pools", runnerAdminToken)
		if rec.Code == http.StatusCreated {
			t.Errorf("%s: create pool = 201, want no runner API", name)
		}
	}
}
