package dustpan

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
)

const (
	artifactRouteToken = "artifact-route-token-0123456789abcdef0123456789"
	artifactRouteJob   = job.ID("job-redact-route")
	artifactRouteLog   = job.LogVersionIDPrefix + "routeold1"
	artifactRouteText  = "the log holds the value s3cr3t"
	artifactRouteMatch = "s3cr3t"
)

// TestJobServiceWiresTheArtifactStore checks that the server gives the job
// service the store of job logs when it has every port, and none when a port
// is missing. With the store, a redaction of an unknown job is job.ErrNotFound:
// the service got past the check of the store. Without a blob store, the
// service answers job.ErrUnsupported, which the route answers with 422 and the
// code job.unsupported.
func TestJobServiceWiresTheArtifactStore(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		blobs     bool
		wantStore bool
		want      error
	}{
		{name: "every port", blobs: true, wantStore: true, want: job.ErrNotFound},
		{name: "no blob store", blobs: false, wantStore: false, want: job.ErrUnsupported},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env := artifactWiring(t)

			if tc.blobs {
				setArtifactBlobStore(t, env.cfg)
			}

			store, ok, err := newJobArtifactStore(env.svc, env.cfg)
			if err != nil || ok != tc.wantStore || (store != nil) != tc.wantStore {
				t.Fatalf("newJobArtifactStore = %v, %v, %v, want a store: %v", store, ok, err, tc.wantStore)
			}

			starter, err := newJobService(env.svc, env.cfg)
			if err != nil || starter == nil {
				t.Fatalf("newJobService = %v, %v", starter, err)
			}

			_, err = starter.RedactLog(t.Context(), driftActor(), "job-unknown", validRedaction())
			if !errors.Is(err, tc.want) {
				t.Errorf("RedactLog = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestJobRedactRouteUsesTheArtifactStore checks the wiring of the route. With
// every port and a closed log version, the route answers 200 and redacts the
// match. Without a blob store, the server gives the service no artifact store,
// and the route answers 422 with the code job.unsupported.
func TestJobRedactRouteUsesTheArtifactStore(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		prepare func(t *testing.T, env artifactEnv)
		want    int
		check   func(t *testing.T, body string)
	}{
		{
			name: "every port",
			prepare: func(t *testing.T, env artifactEnv) {
				t.Helper()
				setArtifactBlobStore(t, env.cfg)
				seedArtifactRouteJobWithLog(t, env)
			},
			want: http.StatusOK,
			check: func(t *testing.T, body string) {
				t.Helper()

				if !strings.Contains(body, `"redactedVersion":"`+artifactRouteLog+`"`) {
					t.Errorf("body = %s, want the redacted version %s", body, artifactRouteLog)
				}
			},
		},
		{
			name: "no blob store",
			prepare: func(t *testing.T, env artifactEnv) {
				t.Helper()
				seedArtifactRouteJob(t, env)
			},
			want: http.StatusUnprocessableEntity,
			check: func(t *testing.T, body string) {
				t.Helper()

				if !strings.Contains(body, "job.unsupported") {
					t.Errorf("body = %s, want the code job.unsupported", body)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runArtifactRouteCase(t, tc.prepare, tc.want, tc.check)
		})
	}
}

// runArtifactRouteCase runs one route case: it prepares the job, serves the
// redaction request and checks the status and the body.
func runArtifactRouteCase(
	t *testing.T, prepare func(t *testing.T, env artifactEnv), want int, check func(t *testing.T, body string),
) {
	t.Helper()

	env := artifactWiring(t)
	prepare(t, env)

	authn, err := identity.NewStaticToken("admin", artifactRouteToken)
	if err != nil {
		t.Fatalf("authenticator: %v", err)
	}

	env.cfg.authenticator = authn

	starter, err := newJobService(env.svc, env.cfg)
	if err != nil || starter == nil {
		t.Fatalf("newJobService = %v, %v", starter, err)
	}

	handler, err := newJobsHandler(env.svc, env.cfg, func() {}, starter)
	if err != nil || handler == nil {
		t.Fatalf("newJobsHandler = %v, %v", handler, err)
	}

	body := `{"version":"` + artifactRouteLog + `","substitutions":[{"match":"` +
		artifactRouteMatch + `"}],"reason":"a token in the log"}`

	req := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost,
		"/api/dustpan/v1/namespaces/acme/jobs/"+string(artifactRouteJob)+"/log-redactions",
		strings.NewReader(body),
	)
	req.Header.Set("Authorization", "token "+artifactRouteToken)
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != want {
		t.Fatalf("status = %d, want %d, body %s", rec.Code, want, rec.Body.String())
	}

	check(t, rec.Body.String())
}

// artifactEnv is the wiring of one test: the settings, the services, the store
// and its database path.
type artifactEnv struct {
	cfg   *settings
	svc   services
	store *sqlite.Store
	ns    namespace.Namespace
	path  string
}

// artifactWiring returns the settings and the services of a server with one
// SQLite store, the namespace acme and the job service ports, with no blob
// store.
func artifactWiring(t *testing.T) artifactEnv {
	t.Helper()

	path := sqlitetest.Path(t)

	st, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	created := time.Unix(0, 0).UTC()
	ns := createCollectionNamespace(t, st, created)

	wrapper, err := secret.NewBuiltinWrapper(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	cfg := defaultSettings()
	cfg.namespaceStore = st
	cfg.jobStore = st.Jobs()
	cfg.inventoryReader = st
	cfg.runners = st.Runners()
	cfg.updateStore = st
	cfg.secretWrapper = wrapper
	cfg.authorizer = identity.AdminOnly{}
	cfg.now = func() time.Time { return created }

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: cfg.now, Installation: "eu-west"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	gates, err := newStateWriteGates(cfg, namespaces, cfg.authorizer)
	if err != nil || gates.svc == nil {
		t.Fatalf("gate service: %v, %v", gates.svc, err)
	}

	return artifactEnv{
		cfg: cfg,
		svc: services{
			holdRelease:        nil,
			forgeSvc:           nil,
			jobReads:           nil,
			namespaces:         namespaces,
			stacks:             nil,
			updates:            nil,
			secrets:            nil,
			workspaces:         nil,
			manualLocks:        nil,
			tokens:             nil,
			collections:        nil,
			placements:         nil,
			gates:              gates.svc,
			stateWrite:         gates,
			deleted:            nil,
			claimSweeper:       nil,
			grantExpiry:        nil,
			historyExpiry:      nil,
			changeOrders:       nil,
			changeOrderExpirer: nil,
			access:             nil,
			tempAdmins:         nil,
			issuer:             nil,
		},
		store: st,
		ns:    ns,
		path:  path,
	}
}

// setArtifactBlobStore gives the settings a file blob store in a temporary
// directory. The test closes the store at its end.
func setArtifactBlobStore(t *testing.T, cfg *settings) {
	t.Helper()

	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := blobs.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	cfg.blobStore = blobs
}

// seedArtifactRouteJob stores the job of the route test with no log version,
// for the case with no blob store.
func seedArtifactRouteJob(t *testing.T, env artifactEnv) {
	t.Helper()

	insertArtifactRouteJob(t, env, job.LogRef{
		ID: "", ItemKey: "", Version: 0, Chunks: 0, SHA256: "", Size: 0, CreatedAt: time.Time{},
		ClosedAt: time.Time{}, ExpiresAt: time.Time{}, RedactedAt: time.Time{}, ReplacedBy: "", Matches: 0,
		Replaces: "",
	})
}

// seedArtifactRouteJobWithLog stores the job of the route test with the closed
// log version that the service reads and replaces.
func seedArtifactRouteJobWithLog(t *testing.T, env artifactEnv) {
	t.Helper()

	logRef, chunk := sealArtifactRouteLog(t, env)
	insertArtifactRouteJob(t, env, logRef)
	insertArtifactRouteLogRows(t, env, logRef, chunk)
}

// sealArtifactRouteLog seals the log text with a real item key and writes its
// one chunk, and returns the log version and its chunk.
func sealArtifactRouteLog(t *testing.T, env artifactEnv) (job.LogRef, job.LogChunkRef) {
	t.Helper()

	parts, ok, err := newJobArtifactParts(env.svc, env.cfg)
	if err != nil || !ok {
		t.Fatalf("artifact parts = %v, want every port: %v", ok, err)
	}

	unit := history.Unit{Namespace: env.ns.Name, Tool: "opentofu", ID: "unt-route"}
	item := job.LogItem(unit, artifactRouteLog)

	ref, err := item.KeyRef()
	if err != nil {
		t.Fatalf("key ref: %v", err)
	}

	key := secrettest.StoreNewKey(t, newSeedStore(t, env.store, env.path), parts.sealer, ref, env.ns)

	chunkKey, err := job.LogChunkAttemptKey(artifactRouteJob, artifactRouteLog, 0, job.LogAttemptIDPrefix+"seed")
	if err != nil {
		t.Fatalf("chunk key: %v", err)
	}

	sealed, err := parts.sealer.SealContent(
		t.Context(), ref, []byte(chunkKey.String()), strings.NewReader(artifactRouteText),
	)
	if err != nil {
		t.Fatalf("seal chunk: %v", err)
	}

	chunk := job.LogChunkRef{
		Namespace: env.ns.ID, Job: artifactRouteJob, Version: artifactRouteLog, Seq: 0, BlobKey: chunkKey.String(),
	}

	if err = parts.blobs.PutLogChunk(t.Context(), chunk, sealed); err != nil {
		t.Fatalf("put chunk: %v", err)
	}

	sum := sha256.Sum256([]byte(artifactRouteText))
	at := time.Unix(0, 0).UTC()

	logRef := job.LogRef{
		ID: artifactRouteLog, ItemKey: key.ID, Version: 1, Chunks: 1, SHA256: hex.EncodeToString(sum[:]),
		Size: int64(len(artifactRouteText)), CreatedAt: at, ClosedAt: at,
		ExpiresAt: history.ExpiresAt(at, history.DefaultRetention), RedactedAt: time.Time{},
		ReplacedBy: "", Matches: 0, Replaces: "",
	}

	return logRef, chunk
}

// insertArtifactRouteJob stores the job with the log version log and its
// inventory row in the namespace of env.
func insertArtifactRouteJob(t *testing.T, env artifactEnv, logRef job.LogRef) {
	t.Helper()

	j := artifactRouteJobValue(t, env.ns.Name, logRef)

	raw := openArtifactRouteDB(t, env)

	defer func() {
		if closeErr := raw.Close(); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	}()

	// The job store creates a job only on a unit that is live in the inventory,
	// so the row exists before the job.
	_, err := raw.ExecContext(t.Context(),
		`INSERT INTO inventory (namespace, tool, name, unit_id, display_name, last_changed_ms, status)
		 VALUES (?, 'opentofu', 'network', 'unt-route', 'network', 0, '')`,
		env.ns.Name.String())
	if err != nil {
		t.Fatalf("insert inventory row: %v", err)
	}

	if _, _, createErr := env.store.Jobs().Create(t.Context(), j, nil, env.ns.Fence(), nil); createErr != nil {
		t.Fatalf("create job: %v", createErr)
	}
}

// insertArtifactRouteLogRows writes the rows of the log version and its one
// chunk, so that the service can read and replace the version.
func insertArtifactRouteLogRows(t *testing.T, env artifactEnv, logRef job.LogRef, chunk job.LogChunkRef) {
	t.Helper()

	raw := openArtifactRouteDB(t, env)

	defer func() {
		if closeErr := raw.Close(); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	}()

	_, err := raw.ExecContext(t.Context(),
		`INSERT INTO job_logs (id, namespace_id, job_id, phase, step, token, created_at_ms, expires_at_ms)
		 SELECT ?, n.id, ?, 0, 'plan', 1, 0, ? FROM namespaces AS n WHERE n.name = ?`,
		logRef.ID, string(artifactRouteJob), logRef.ExpiresAt.UnixMilli(), env.ns.Name.String())
	if err != nil {
		t.Fatalf("insert log row: %v", err)
	}

	_, err = raw.ExecContext(t.Context(),
		`INSERT INTO job_log_chunks (log_id, seq, namespace_id, sha256, size, confirmed, blob_key)
		 SELECT ?, 0, n.id, ?, ?, 1, ? FROM namespaces AS n WHERE n.name = ?`,
		logRef.ID, logRef.SHA256, logRef.Size, chunk.BlobKey, env.ns.Name.String())
	if err != nil {
		t.Fatalf("insert chunk row: %v", err)
	}
}

// openArtifactRouteDB opens the SQLite database of env for the direct row
// writes of the route test.
func openArtifactRouteDB(t *testing.T, env artifactEnv) *sql.DB {
	t.Helper()

	raw, err := sql.Open("sqlite3", "file:"+env.path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	return raw
}

// artifactRouteJobValue returns the queued job of the route test, with one
// closed plan step. A zero log leaves the step without a log version.
func artifactRouteJobValue(t *testing.T, ns namespace.Name, log job.LogRef) job.Job {
	t.Helper()

	object, err := identity.UnitObject("opentofu", ns, "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	at := time.Unix(0, 0).UTC()

	step := job.StepRecord{
		Name: "plan", Token: 1, ExitCode: 0, StartedAt: at, FinishedAt: at, Log: nil, Earlier: nil,
		CleanupMode: "",
		RunAs:       nil,
	}
	if log.ID != "" {
		step.Log = &log
	}

	phase := job.Phase{
		Kind: job.PhasePlan, Operation: "", Claims: 0, Executor: "", Steps: []job.StepRecord{step},
		StateVersion: "", Plan: nil, Gates: nil, Approvals: nil, StartedAt: time.Time{},
		FinishedAt: time.Time{},
		ProxyLogs:  nil, Refusals: nil,
		Waits:      0,
		HeldToken:  0,
		Decision:   nil,
		Earlier:    nil,
		ReportedAt: time.Time{},
	}

	var spec job.Spec
	spec.Unit = object.WithUnitID("unt-route")
	spec.Operation = job.OperationPlan
	spec.Executor = job.ExecutorRunner
	spec.Location = job.Location{
		Connection: "github", Repository: "acme/infra", Ref: "main", Directory: "network", Revision: "abc123",
	}
	spec.LocationSource = job.LocationSourceRequest

	var j job.Job
	j.ID = artifactRouteJob
	j.Spec = spec
	j.State = job.StateQueued
	j.Wait = job.WaitNone
	j.Phases = []job.Phase{phase}
	j.StartedBy = "al"
	j.Source = job.SourceAPI
	j.Verification = job.VerificationNone

	return j
}
