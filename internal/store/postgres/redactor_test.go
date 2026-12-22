package postgres_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/history/historytest"
	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// redactorRefusals drops every out-of-scope refusal. The cases of the redactor
// suite write no blob.
type redactorRefusals struct{}

func (redactorRefusals) RecordOutOfScope(context.Context, namespace.ID, string, scopeaudit.Where) error {
	return nil
}

func (redactorRefusals) RecordMismatch(context.Context, namespace.ID, string) error {
	return nil
}

// RecordInvalidRecord implements scopeaudit.IntegrityRecorder.
func (redactorRefusals) RecordInvalidRecord(context.Context, namespace.ID, string) error {
	return nil
}

// redactorFixture is one PostgreSQL store seen as the fixture of the
// history.Redactor suite for the plans or the log versions of the job model.
// Redact is job.ArtifactStores over the real job store, blob store and item
// sealer.
type redactorFixture struct {
	*redactionStoreFixture

	art    *job.ArtifactStores
	cfg    job.ArtifactStoreConfig
	sealer secret.ItemSealer
	blobs  *job.ArtifactBlobs
	kind   secret.ItemKind
	// proxy makes Seed store a proxy log and not a log of a step.
	proxy bool
	next  atomic.Int64
}

var _ historytest.RedactorFixture = (*redactorFixture)(nil)

func TestArtifactStoreRedactorConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	t.Run("plans", func(t *testing.T) {
		t.Parallel()
		historytest.RunRedactor(t, historytest.JobArtifactSituations(), func(t *testing.T) historytest.RedactorFixture {
			t.Helper()

			return newRedactorFixture(t, base, secret.ItemKindPlan)
		})
	})

	t.Run("job logs", func(t *testing.T) {
		t.Parallel()
		historytest.RunRedactor(t, historytest.JobLogSituations(), func(t *testing.T) historytest.RedactorFixture {
			t.Helper()

			return newRedactorFixture(t, base, secret.ItemKindJobLog)
		})
	})

	// A proxy log has no older version. The end of the retention period redacts
	// it through the same path.
	t.Run("proxy logs", func(t *testing.T) {
		t.Parallel()

		situations := []historytest.Situation{historytest.SituationRunning, historytest.SituationCurrentLog}
		historytest.RunRedactor(t, situations, func(t *testing.T) historytest.RedactorFixture {
			t.Helper()

			f := newRedactorFixture(t, base, secret.ItemKindJobLog)
			f.proxy = true

			return f
		})
	})
}

// newRedactorFixture builds a fresh store, a blob store and the item sealer, and
// the job.ArtifactStores over them.
func newRedactorFixture(t *testing.T, base string, kind secret.ItemKind) *redactorFixture {
	t.Helper()

	s := open(t, base)

	wrapper, err := secret.NewBuiltinWrapper(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := blobs.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	itemBlobs, err := secret.NewItemKeyBlobs(blobs, redactorRefusals{}, redactorRefusals{})
	if err != nil {
		t.Fatalf("item key blobs: %v", err)
	}

	sealer, err := secret.NewItemKeySealer(secret.ItemSealerConfig{
		Index: s, Blobs: itemBlobs, Wrapper: wrapper, Namespaces: s, Now: time.Now,
	})
	if err != nil {
		t.Fatalf("item sealer: %v", err)
	}

	artifactBlobs, err := job.NewArtifactBlobs(blobs, redactorRefusals{})
	if err != nil {
		t.Fatalf("artifact blobs: %v", err)
	}

	cfg := job.ArtifactStoreConfig{
		Records: s.Jobs(), Redactions: s.Jobs(), Jobs: s.Jobs(), Blobs: artifactBlobs, Sealer: sealer, Namespaces: s,
		Now: time.Now,
	}

	art, err := job.NewArtifactStore(cfg)
	if err != nil {
		t.Fatalf("artifact store: %v", err)
	}

	return &redactorFixture{
		redactionStoreFixture: &redactionStoreFixture{Store: s, jobs: s.Jobs()},
		art:                   art,
		cfg:                   cfg,
		sealer:                sealer,
		blobs:                 artifactBlobs,
		kind:                  kind,
		proxy:                 false,
		next:                  atomic.Int64{},
	}
}

// Redact implements history.Redactor.
func (f *redactorFixture) Redact(
	ctx context.Context, r history.Redaction, targets []string, e audit.Entry, fence namespace.Fence,
) (history.Redaction, error) {
	stored, err := f.art.Redact(ctx, r, targets, e, fence)
	if err != nil {
		return stored, fmt.Errorf("redact: %w", err)
	}

	return stored, nil
}

// Seed implements historytest.RedactorFixture. The unit of the item is the unit
// of the store fixture, and the suite uses the reference that Seed returns.
func (f *redactorFixture) Seed(
	t *testing.T, unit history.Unit, s historytest.Situation, _ namespace.Fence,
) history.ItemRef {
	t.Helper()

	n := strconv.FormatInt(f.next.Add(1), 10)
	id := job.ID("job-redactor-" + n)
	at := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)
	stored := history.Unit{Namespace: unit.Namespace, Tool: "opentofu", ID: "unt-store"}

	if f.kind == secret.ItemKindPlan {
		state := job.StateSucceeded
		if s == historytest.SituationRunning {
			state = job.StateRunning
		}

		plan := job.PlanRef{
			ID: job.PlanIDPrefix + n, ItemKey: secret.NewItemKeyID(), StateVersion: "sv-1",
			Parts: []job.PlanPart{{
				Kind: job.OutputPlanDisplay, Size: 1, SHA256: "a1", Secret: false, StoredSize: 2,
				StoredMD5: "00000000000000000000000000000000",
			}},
			CreatedAt: at, ExpiresAt: history.ExpiresAt(at, history.DefaultRetention), RedactedAt: time.Time{},
		}

		f.SeedPlan(t, unit.Namespace, id, state, plan)

		return job.PlanItem(stored, plan.ID)
	}

	versions := redactorVersions(n, s, at)
	if f.proxy {
		f.SeedProxyLog(t, unit.Namespace, id, versions[0])

		return job.LogItem(stored, versions[0].ID)
	}

	f.SeedJob(t, unit.Namespace, id, versions)

	return job.LogItem(stored, versions[0].ID)
}

// redactorVersions returns the log versions of a step in the situation s,
// oldest first. The item of the suite is the first one. An old version has a
// later version that replaces it. A running version is open.
func redactorVersions(n string, s historytest.Situation, at time.Time) []job.LogRef {
	first := job.LogRef{
		ID: job.LogVersionIDPrefix + n + "-1", ItemKey: secret.NewItemKeyID(), Version: 1, Chunks: 1, SHA256: "a1",
		Size: 1, CreatedAt: at, ClosedAt: at, ExpiresAt: history.ExpiresAt(at, history.DefaultRetention),
		RedactedAt: time.Time{}, ReplacedBy: "", Matches: 0, Replaces: "",
	}

	if s == historytest.SituationRunning {
		first.ClosedAt = time.Time{}

		return []job.LogRef{first}
	}

	if s == historytest.SituationOld {
		second := first
		second.ID = job.LogVersionIDPrefix + n + "-2"
		second.ItemKey = secret.NewItemKeyID()
		second.Version = 2
		second.Replaces = first.ID

		return []job.LogRef{first, second}
	}

	// Every other situation differs in other items of the unit. The step holds
	// one closed version.
	return []job.LogRef{first}
}

// Mark implements historytest.RedactorFixture. The job store marks an item with
// the time of the redaction, and the redaction log holds its ID.
func (f *redactorFixture) Mark(ctx context.Context, item history.ItemRef) (history.RedactionID, error) {
	var redactedAt time.Time

	if f.kind == secret.ItemKindPlan {
		rec, err := f.jobs.Plan(ctx, item.Unit.Namespace, item.Item)
		if err != nil || rec.Plan == nil {
			return "", history.ErrItemNotFound
		}

		redactedAt = rec.Plan.RedactedAt
	} else {
		rec, err := f.jobs.Log(ctx, item.Unit.Namespace, item.Item)
		if err != nil || rec.Log == nil {
			return "", history.ErrItemNotFound
		}

		redactedAt = rec.Log.RedactedAt
	}

	if redactedAt.IsZero() {
		return "", nil
	}

	red, err := f.RedactionOf(ctx, item)
	if err != nil {
		return "", fmt.Errorf("redaction of %s: %w", item.Item, err)
	}

	return red.ID, nil
}

const (
	retryNamespace namespace.Name = "acme"
	retryJob       job.ID         = "job-retry-1"
	retryOld                      = job.LogVersionIDPrefix + "retry-old"
	retrySecret                   = "token=hunter2"
	retryRedacted                 = "token=[redacted]"
)

// errRetryInjected is the failure of the first redaction.
var errRetryInjected = errors.New("injected redaction failure")

// failOnceRedactions is the job.RedactionStore of the real job store, except
// that its first RedactItem fails before it changes anything.
type failOnceRedactions struct {
	job.RedactionStore

	failed atomic.Bool
}

// RedactItem implements job.RedactionStore.
func (r *failOnceRedactions) RedactItem(
	ctx context.Context, rd history.Redaction, targets []string, e audit.Entry, f namespace.Fence,
) (history.Redaction, error) {
	if r.failed.CompareAndSwap(false, true) {
		return history.Redaction{}, errRetryInjected
	}

	stored, err := r.RedactionStore.RedactItem(ctx, rd, targets, e, f)
	if err != nil {
		return stored, fmt.Errorf("redact item: %w", err)
	}

	return stored, nil
}

// retryRig is a job with one closed log version retryOld, sealed with its own
// item key, and an artifact store whose first redaction fails.
type retryRig struct {
	f     *redactorFixture
	art   *job.ArtifactStores
	fence namespace.Fence
	item  history.ItemRef
	ref   secret.ItemRef
	key   secret.ItemKey
	chunk job.LogChunkRef
}

// TestArtifactStoreRetryRedactsTheOlderVersion is the retry rule on the real
// job store: the Redact step fails once after the new version exists. The retry
// writes no second version and redacts the older version, and the older
// version does not open any more.
func TestArtifactStoreRetryRedactsTheOlderVersion(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL retry case", envURL)
	}

	r := newRetryRig(t, base)

	first, err := r.art.ReplaceLog(t.Context(), r.replacement())
	if err != nil {
		t.Fatalf("first ReplaceLog = %v", err)
	}

	if err = r.redact(t); !errors.Is(err, errRetryInjected) {
		t.Fatalf("first Redact = %v, want the injected failure", err)
	}

	if text, openErr := r.openLog(t, retryOld); openErr != nil || text != retrySecret {
		t.Fatalf("older version after the failure = %q, %v, want the text with the secret", text, openErr)
	}

	again, err := r.art.ReplaceLog(t.Context(), r.replacement())
	if err != nil || again.ID != first.ID {
		t.Fatalf("retry of ReplaceLog = %+v, %v, want the version %s that exists", again, err, first.ID)
	}

	r.assertOneNewVersion(t, first.ID)

	if err = r.redact(t); err != nil {
		t.Fatalf("retry of Redact = %v", err)
	}

	r.assertOlderVersionShredded(t)

	if text, openErr := r.openLog(t, first.ID); openErr != nil || text != retryRedacted {
		t.Errorf("new version = %q, %v, want the text with no secret", text, openErr)
	}
}

// newRetryRig builds the store, the job and the artifact store of the retry case.
func newRetryRig(t *testing.T, base string) *retryRig {
	t.Helper()

	f := newRedactorFixture(t, base, secret.ItemKindJobLog)

	cfg := f.cfg
	cfg.Redactions = &failOnceRedactions{RedactionStore: f.jobs, failed: atomic.Bool{}}

	art, err := job.NewArtifactStore(cfg)
	if err != nil {
		t.Fatalf("artifact store: %v", err)
	}

	fence := namespace.Fence{Namespace: retryNamespace, FailoverVersion: 2}
	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC), Name: retryNamespace,
		PrimaryInstallation: "local", FailoverVersion: fence.FailoverVersion,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	if createErr := f.CreateNamespace(t.Context(), ns); createErr != nil {
		t.Fatalf("create namespace: %v", createErr)
	}

	item := job.LogItem(history.Unit{Namespace: retryNamespace, Tool: "opentofu", ID: "unt-store"}, retryOld)

	ref, err := item.KeyRef()
	if err != nil {
		t.Fatalf("key ref: %v", err)
	}

	r := &retryRig{
		f: f, art: art, fence: fence, item: item, ref: ref,
		key: retryKey(t, f, ref, fence), chunk: retryChunk(t, f, ref, ns.ID),
	}

	r.seedJob(t)

	return r
}

// retryKey makes the real item key of retryOld.
func retryKey(t *testing.T, f *redactorFixture, ref secret.ItemRef, fence namespace.Fence) secret.ItemKey {
	t.Helper()

	var key secret.ItemKey

	err := f.InItemKeyTx(t.Context(), fence, func(tx secret.ItemKeyTx) error {
		k, newErr := f.sealer.NewItemKey(t.Context(), tx, ref, fence)
		key = k

		return newErr
	})
	if err != nil {
		t.Fatalf("new item key: %v", err)
	}

	return key
}

// retryChunk seals retrySecret with the item key of retryOld and writes it as
// the one chunk of that version.
func retryChunk(t *testing.T, f *redactorFixture, ref secret.ItemRef, id namespace.ID) job.LogChunkRef {
	t.Helper()

	key, err := job.LogChunkAttemptKey(retryJob, retryOld, 0, job.LogAttemptIDPrefix+"seed")
	if err != nil {
		t.Fatalf("chunk key: %v", err)
	}

	sealed, err := f.sealer.SealContent(t.Context(), ref, []byte(key.String()), strings.NewReader(retrySecret))
	if err != nil {
		t.Fatalf("seal chunk: %v", err)
	}

	chunk := job.LogChunkRef{Namespace: id, Job: retryJob, Version: retryOld, Seq: 0, BlobKey: key.String()}

	if err = f.blobs.PutLogChunk(t.Context(), chunk, sealed); err != nil {
		t.Fatalf("put chunk: %v", err)
	}

	return chunk
}

// seedJob stores the job whose current log version is retryOld, with the row of
// its chunk.
func (r *retryRig) seedJob(t *testing.T) {
	t.Helper()

	sum := sha256.Sum256([]byte(retrySecret))
	at := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)

	old := job.LogRef{
		ID: retryOld, ItemKey: r.key.ID, Version: 1, Chunks: 1, SHA256: hex.EncodeToString(sum[:]),
		Size: int64(len(retrySecret)), CreatedAt: at, ClosedAt: at,
		ExpiresAt: history.ExpiresAt(at, history.DefaultRetention), RedactedAt: time.Time{},
		ReplacedBy: "", Matches: 0, Replaces: "",
	}

	r.f.SeedJob(t, retryNamespace, retryJob, []job.LogRef{old})

	err := r.f.ExecForTest(t.Context(),
		`INSERT INTO job_log_chunks (log_id, seq, namespace_id, sha256, size, confirmed, blob_key)
		 SELECT $1::text, 0, n.id, $2::text, $3::bigint, 1, $4::text FROM namespaces AS n WHERE n.name = $5::text`,
		retryOld, old.SHA256, old.Size, r.chunk.BlobKey, retryNamespace.String())
	if err != nil {
		t.Fatalf("insert chunk row: %v", err)
	}
}

// replacement returns the request that replaces retryOld with the text that has
// no secret.
func (r *retryRig) replacement() job.LogReplacement {
	return job.LogReplacement{
		Namespace: retryNamespace, Fence: r.fence, From: retryOld, Body: strings.NewReader(retryRedacted), By: "carol",
	}
}

// redact redacts retryOld on request.
func (r *retryRig) redact(t *testing.T) error {
	t.Helper()

	rec := history.Redaction{
		At: time.Date(2026, time.October, 21, 9, 0, 0, 0, time.UTC), Item: r.item, ID: history.NewRedactionID(),
		By:     history.Actor{Subject: "carol", TokenID: "", JobID: ""},
		Reason: "a token in the log", Cause: history.CauseRequest, ItemKey: r.key.ID,
		AuditHash: "", Blobs: nil, Targets: nil,
	}

	entry := audit.Entry{
		At: time.Time{}, Namespace: retryNamespace, Subject: "carol", IDPSubject: "", TokenID: "tok-1",
		Action: "unit:redact", Object: r.item.Unit.Tool + ":" + retryNamespace.String() + "/" + r.item.Unit.ID,
		Version: retryOld, ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: "192.0.2.1", UserAgent: "redactor test", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "req-1",
		ObjectID: r.item.Unit.ID, PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}

	if _, err := r.art.Redact(t.Context(), rec, nil, entry, r.fence); err != nil {
		return fmt.Errorf("redact %s: %w", retryOld, err)
	}

	return nil
}

// openLog reads a log version through the artifact store.
func (r *retryRig) openLog(t *testing.T, version string) (string, error) {
	t.Helper()

	rc, err := r.art.OpenLog(t.Context(), retryNamespace, version)
	if err != nil {
		return "", fmt.Errorf("open log %s: %w", version, err)
	}

	data, readErr := io.ReadAll(rc)

	return string(data), errors.Join(readErr, rc.Close())
}

// assertOneNewVersion checks that the step holds the version id as its current
// log, and retryOld as its only earlier version.
func (r *retryRig) assertOneNewVersion(t *testing.T, id string) {
	t.Helper()

	step := r.f.Job(t, retryJob).Phases[0].Steps[0]
	if step.Log == nil || step.Log.ID != id || len(step.Earlier) != 1 || step.Earlier[0].ID != retryOld {
		t.Errorf("step = %+v, want the current log %s and the one earlier version %s", step, id, retryOld)
	}
}

// assertOlderVersionShredded checks that retryOld is marked redacted, that the
// artifact store does not open it, and that its sealed chunk does not open.
func (r *retryRig) assertOlderVersionShredded(t *testing.T) {
	t.Helper()

	if _, err := r.openLog(t, retryOld); !errors.Is(err, secret.ErrShredded) {
		t.Errorf("OpenLog of the older version after the redaction = %v, want ErrShredded", err)
	}

	earlier := r.f.Job(t, retryJob).Phases[0].Steps[0].Earlier
	if len(earlier) != 1 || earlier[0].ID != retryOld || earlier[0].RedactedAt.IsZero() {
		t.Errorf("earlier versions = %+v, want %s with a redaction time", earlier, retryOld)
	}

	raw, err := r.f.blobs.OpenLogChunk(t.Context(), r.chunk)
	if errors.Is(err, blob.ErrNotFound) {
		return // The blob is gone, so it holds no secret.
	}

	if err != nil {
		t.Errorf("OpenLogChunk of the older chunk = %v, want a chunk or blob.ErrNotFound", err)

		return
	}

	_, err = r.f.sealer.OpenContent(t.Context(), r.ref, []byte(r.chunk.BlobKey), raw)
	if !errors.Is(err, secret.ErrShredded) {
		t.Errorf("OpenContent of the older chunk = %v, want ErrShredded", err)
	}

	if closeErr := raw.Close(); closeErr != nil {
		t.Errorf("close the raw chunk: %v", closeErr)
	}
}
