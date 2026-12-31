package job_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/blob/blobfault"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/blob/blobtest"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
)

const (
	artNamespace namespace.Name = "acme"
	artJob       job.ID         = "job-art-1"
	artOld                      = "jlv-old-1"
	artSecret                   = "token=hunter2"
)

// errArtInjected is the failure that the fake store gives on request.
var errArtInjected = errors.New("injected redaction failure")

// artStore is a fake of the job store for the adapter tests: the record store,
// the redaction store and the job store, over one job with one step. It does
// not check a fence and does not apply the rule of a redaction, so each test
// sends its input to the layer of the adapter alone. It records each call that
// changes something, and each read of a record.
type artStore struct {
	jobs     job.Job
	plan     *job.PlanRef
	rows     map[string][]job.ChunkRow
	stored   map[string][]blob.Digest
	reserved map[string]secret.ItemKey
	sealer   *secrettest.MemorySealer
	unit     identity.Object
	// foreign makes a read answer a record of a unit in another namespace.
	foreign bool
	// jobID is the job ID that a read of a log version answers.
	jobID job.ID
	// planAnswer, when set, is the plan that a read answers whatever the ID of
	// the read. It proves that the adapter checks the ID of the answer itself.
	planAnswer *job.PlanRef
	// logAnswer, when set, is the log version that a read answers whatever the
	// job holds. It proves that the adapter checks the job read itself.
	logAnswer *job.LogRef
	// otherUnit makes a read answer a record of another unit of the namespace.
	otherUnit bool
	// reserveAnswer, when set, is the error that a reserve answers after it stored
	// the version.
	reserveAnswer error
	// failRedact is the number of calls of RedactItem that fail.
	failRedact int
	calls      []string
	reads      int
	// jobReads is the number of reads of the job.
	jobReads int
	// nsReads is the number of reads of a namespace.
	nsReads int
}

func (s *artStore) count(prefix string) int {
	n := 0

	for _, c := range s.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}

	return n
}

// artRecords is the job.RecordStore side of artStore.
type artRecords struct {
	job.RecordStore

	s *artStore
}

// Log implements job.RecordStore.
func (r artRecords) Log(_ context.Context, _ namespace.Name, version string) (job.ArtifactRecord, error) {
	r.s.reads++

	v := job.LogVersionOf(&r.s.jobs, version)
	if r.s.logAnswer != nil {
		v = r.s.logAnswer
	}

	if v == nil {
		return job.ArtifactRecord{}, job.ErrNotFound
	}

	log := *v
	keys := make([]string, 0, len(r.s.rows[version]))

	for _, row := range r.s.rows[version] {
		keys = append(keys, row.BlobKey)
	}

	return job.ArtifactRecord{
		Job: r.s.jobID, Unit: r.s.unitOf(), Step: "plan", Plan: nil, Log: &log, ChunkKeys: keys,
	}, nil
}

// Plan implements job.RecordStore.
func (r artRecords) Plan(_ context.Context, _ namespace.Name, id string) (job.ArtifactRecord, error) {
	r.s.reads++

	if r.s.planAnswer != nil {
		plan := *r.s.planAnswer

		return job.ArtifactRecord{
			Job: r.s.jobID, Unit: r.s.unitOf(), Step: "", Plan: &plan, Log: nil, ChunkKeys: nil,
		}, nil
	}

	if r.s.plan == nil || r.s.plan.ID != id {
		return job.ArtifactRecord{}, job.ErrNotFound
	}

	plan := *r.s.plan

	return job.ArtifactRecord{
		Job: r.s.jobID, Unit: r.s.unitOf(), Step: "", Plan: &plan, Log: nil, ChunkKeys: nil,
	}, nil
}

// unitOf returns the unit that a record answers.
func (s *artStore) unitOf() identity.Object {
	if s.otherUnit {
		return s.unit.WithUnitID("unt-other")
	}

	if !s.foreign {
		return s.unit
	}

	other, err := identity.UnitObject("opentofu", "other-ns", "network")
	if err != nil {
		panic(err)
	}

	return other.WithUnitID("unt-art")
}

// artJobs is the job.Store side of artStore.
type artJobs struct {
	job.Store

	s *artStore
}

// Get implements job.Store. It returns a copy, so that a caller never changes
// the job of the store.
func (j artJobs) Get(_ context.Context, id job.ID) (job.Job, error) {
	j.s.jobReads++

	if id != j.s.jobID {
		return job.Job{}, job.ErrNotFound
	}

	out := j.s.jobs
	out.Phases = slices.Clone(out.Phases)

	for i := range out.Phases {
		out.Phases[i].Steps = slices.Clone(out.Phases[i].Steps)

		for k := range out.Phases[i].Steps {
			st := &out.Phases[i].Steps[k]
			st.Earlier = slices.Clone(st.Earlier)

			if st.Log != nil {
				log := *st.Log
				st.Log = &log
			}
		}
	}

	return out, nil
}

// artRedactions is the job.RedactionStore side of artStore.
type artRedactions struct {
	s *artStore
}

// step returns the only step of the job.
func (s *artStore) step() *job.StepRecord {
	return &s.jobs.Phases[0].Steps[0]
}

// ReserveLogVersion implements job.RedactionStore with the retry rule.
func (a artRedactions) ReserveLogVersion(_ context.Context, p job.LogVersionReserve) (job.LogRef, error) {
	s := a.s
	s.calls = append(s.calls, "reserve "+p.From)

	if cur := s.step().Log; cur != nil && cur.Replaces == p.From {
		return *cur, nil
	}

	key := p.Key.Record()
	s.reserved[p.ID] = key

	if s.reserveAnswer != nil {
		return job.LogRef{}, s.reserveAnswer
	}

	var out job.LogRef

	out.ID, out.ItemKey, out.Replaces = p.ID, key.ID, p.From

	return out, nil
}

// CommitLogVersion implements job.RedactionStore.
func (a artRedactions) CommitLogVersion(_ context.Context, c job.LogVersionCommit) (job.LogRef, error) {
	s := a.s
	s.calls = append(s.calls, "commit "+c.Next.ID)

	if _, ok := s.reserved[c.Next.ID]; !ok {
		return job.LogRef{}, job.ErrTransition
	}

	prefix := "job/" + string(c.Job) + "/log/"
	for i := range c.Chunks {
		if !strings.HasPrefix(c.Chunks[i].BlobKey, prefix) {
			return job.LogRef{}, job.ErrInvalid
		}
	}

	s.rows[c.Next.ID], s.stored[c.Next.ID] = slices.Clone(c.Chunks), slices.Clone(c.Stored)

	st := s.step()
	st.Earlier = append(st.Earlier, *st.Log)
	next := c.Next
	st.Log = &next

	return next, nil
}

// RedactItem implements job.RedactionStore. It marks the version and shreds its
// key.
func (a artRedactions) RedactItem(
	_ context.Context, r history.Redaction, _ []string, _ audit.Entry, _ namespace.Fence,
) (history.Redaction, error) {
	s := a.s
	s.calls = append(s.calls, "redact "+r.Item.Item)

	if s.failRedact > 0 {
		s.failRedact--

		return history.Redaction{}, errArtInjected
	}

	if v := job.LogVersionOf(&s.jobs, r.Item.Item); v != nil {
		v.RedactedAt = r.At
	}

	ref, err := r.Item.KeyRef()
	if err != nil {
		return history.Redaction{}, fmt.Errorf("key ref: %w", err)
	}

	s.sealer.Shred(ref)

	r.AuditHash = "hash"

	return r, nil
}

// artNamespaces is the job.NamespaceReader of the tests.
type artNamespaces struct {
	ns namespace.Namespace
	s  *artStore
}

// GetNamespace implements job.NamespaceReader.
func (a artNamespaces) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	a.s.nsReads++

	if name != a.ns.Name {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	return a.ns, nil
}

// artSealer is the in-memory item sealer with the probe of the reader: the
// reader opens an empty stream to read the record of the item key before any
// blob read, and the real sealer accepts it.
type artSealer struct {
	*secrettest.MemorySealer

	discarded *[]secret.ItemRef
}

// DiscardItemKey implements secret.ItemSealer and records the reference.
func (a artSealer) DiscardItemKey(ctx context.Context, p secret.PreparedItemKey) {
	*a.discarded = append(*a.discarded, p.Ref())
	a.MemorySealer.DiscardItemKey(ctx, p)
}

// OpenContent implements secret.ItemSealer.
func (a artSealer) OpenContent(
	ctx context.Context, ref secret.ItemRef, binding []byte, r io.Reader,
) (io.ReadCloser, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read content: %w", err)
	}

	if len(data) == 0 {
		// The record of the key answers: a shredded key is ErrShredded.
		if _, sealErr := a.SealContent(ctx, ref, binding, strings.NewReader("")); sealErr != nil {
			return nil, fmt.Errorf("probe item key: %w", sealErr)
		}

		return io.NopCloser(strings.NewReader("")), nil
	}

	opened, openErr := a.MemorySealer.OpenContent(ctx, ref, binding, strings.NewReader(string(data)))
	if openErr != nil {
		return nil, fmt.Errorf("open content: %w", openErr)
	}

	return opened, nil
}

// artRig is the adapter under test, with the fake store, a real blob store
// that counts its calls, and an in-memory item sealer.
type artRig struct {
	ns     namespace.Namespace
	store  *artStore
	blobs  *blobfault.Store
	ab     *job.ArtifactBlobs
	sealer artSealer
	art    *job.ArtifactStores
	unit   history.Unit
	seeded int
}

// cfg returns the configuration of the adapter under test.
func (r *artRig) cfg() job.ArtifactStoreConfig {
	return job.ArtifactStoreConfig{
		Records: artRecords{RecordStore: nil, s: r.store}, Redactions: artRedactions{s: r.store},
		Jobs: artJobs{Store: nil, s: r.store}, Blobs: r.ab, Sealer: r.sealer,
		Namespaces: artNamespaces{ns: r.ns, s: r.store},
		Now: func() time.Time {
			return time.Date(2026, time.October, 20, 9, 0, 0, 0, time.UTC)
		},
	}
}

// puts returns the number of blob writes since the seed.
func (r *artRig) puts() int {
	return r.blobs.Calls("Put") - r.seeded
}

// gets returns the number of blob reads.
func (r *artRig) gets() int {
	return r.blobs.Calls("Get")
}

// fence returns the current fence of the namespace.
func (r *artRig) fence() namespace.Fence {
	return r.ns.Fence()
}

// newArtNamespace returns the namespace of the tests, with a new ID.
func newArtNamespace() namespace.Namespace {
	return namespace.Namespace{
		CreatedAt: time.Date(2026, time.October, 1, 9, 0, 0, 0, time.UTC), ID: namespace.NewID(),
		Name: artNamespace, PrimaryInstallation: "local", FailoverVersion: 2,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
}

// newArtRig builds the adapter over a job whose step holds the closed log
// version artOld with the content artSecret. faults apply to the blob store
// after the seed has written its blob (the first write counts as call 1).
func newArtRig(t *testing.T, faults ...blobfault.Fault) *artRig {
	t.Helper()

	inner, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := inner.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	counted, err := blobfault.New(inner, faults...)
	if err != nil {
		t.Fatalf("blobfault: %v", err)
	}

	ab, err := job.NewArtifactBlobs(counted, new(refusalCount))
	if err != nil {
		t.Fatalf("artifact blobs: %v", err)
	}

	object, err := identity.UnitObject("opentofu", artNamespace, "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	object = object.WithUnitID("unt-art")

	sealer := artSealer{MemorySealer: secrettest.NewMemorySealer(), discarded: new([]secret.ItemRef)}

	var empty job.Job

	store := &artStore{
		jobs: empty, plan: nil, rows: map[string][]job.ChunkRow{}, stored: map[string][]blob.Digest{},
		reserved: map[string]secret.ItemKey{},
		sealer:   sealer.MemorySealer, unit: object, foreign: false, jobID: artJob, planAnswer: nil, logAnswer: nil,
		otherUnit: false, reserveAnswer: nil, failRedact: 0, calls: nil, reads: 0, jobReads: 0, nsReads: 0,
	}

	r := &artRig{
		ns:     newArtNamespace(),
		store:  store,
		blobs:  counted,
		ab:     ab,
		sealer: sealer,
		art:    nil,
		unit:   history.Unit{Namespace: artNamespace, Tool: "opentofu", ID: "unt-art"},
		seeded: 0,
	}

	r.seedLog(t, artSecret, object)

	art, err := job.NewArtifactStore(r.cfg())
	if err != nil {
		t.Fatalf("NewArtifactStore: %v", err)
	}

	r.art = art

	return r
}

// seedLog stores the job with the closed log version artOld, sealed with its
// own item key, and writes its one chunk.
func (r *artRig) seedLog(t *testing.T, text string, object identity.Object) {
	t.Helper()

	ref, err := job.LogItem(r.unit, artOld).KeyRef()
	if err != nil {
		t.Fatalf("key ref: %v", err)
	}

	prepared, err := r.sealer.PrepareItemKey(t.Context(), ref, r.ns)
	if err != nil {
		t.Fatalf("prepare item key: %v", err)
	}

	key := prepared.Record()

	blobKey, err := job.LogChunkAttemptKey(artJob, artOld, 0, "jla-seed")
	if err != nil {
		t.Fatalf("chunk key: %v", err)
	}

	sealed, err := r.sealer.SealContent(t.Context(), ref, []byte(blobKey.String()), strings.NewReader(text))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}

	chunk := job.LogChunkRef{Namespace: r.ns.ID, Job: artJob, Version: artOld, Seq: 0, BlobKey: blobKey.String()}

	if putErr := r.ab.PutLogChunk(t.Context(), chunk, sealed); putErr != nil {
		t.Fatalf("put chunk: %v", putErr)
	}

	r.seeded = r.blobs.Calls("Put")

	sum := sha256.Sum256([]byte(text))
	at := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)

	old := job.LogRef{
		ID: artOld, ItemKey: key.ID, Version: 1, Chunks: 1, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(text)),
		CreatedAt: at, ClosedAt: at, ExpiresAt: at.Add(24 * time.Hour), RedactedAt: time.Time{}, ReplacedBy: "",
		Matches: 0, Replaces: "",
	}

	r.store.rows[artOld] = []job.ChunkRow{{
		SHA256: old.SHA256, Size: old.Size, Confirmed: true, BlobKey: blobKey.String(),
	}}

	var step job.StepRecord

	step.Name, step.Token, step.StartedAt, step.FinishedAt, step.Log = "plan", 1, at, at, &old

	var phase job.Phase

	phase.Kind, phase.Steps = job.PhasePlan, []job.StepRecord{step}

	r.store.jobs.ID, r.store.jobs.State, r.store.jobs.Phases = artJob, job.StateSucceeded, []job.Phase{phase}
	r.store.jobs.Spec.Unit = object
}

// replacement returns the request that replaces the log version from with body.
func (r *artRig) replacement(from, body string) job.LogReplacement {
	return job.LogReplacement{
		Namespace: artNamespace, Fence: r.fence(), From: from, Body: strings.NewReader(body), By: "carol",
	}
}

// redaction returns the record of a redaction of item.
func (r *artRig) redaction(item history.ItemRef, cause history.Cause) history.Redaction {
	return history.Redaction{
		At: time.Date(2026, time.October, 21, 9, 0, 0, 0, time.UTC), Item: item, ID: history.NewRedactionID(),
		By:     history.Actor{Subject: "carol", TokenID: "", JobID: ""},
		Reason: "a token in the log", Cause: cause, ItemKey: "itk-x", AuditHash: "", Blobs: nil,
		KeyBlobs: nil, Targets: nil,
	}
}

// redact sends rec to the adapter with the fence f and an empty audit entry.
func (r *artRig) redact(ctx context.Context, rec history.Redaction, f namespace.Fence) error {
	var entry audit.Entry

	_, err := r.art.Redact(ctx, rec, nil, entry, f)

	return err
}

// staleFence is the fence of an owner that is not the current owner.
func (r *artRig) staleFence() namespace.Fence {
	return namespace.Fence{Namespace: artNamespace, FailoverVersion: r.ns.FailoverVersion - 1}
}

// noCalls reports whether the fake store saw no call that changes something
// and no read of a record.
func (r *artRig) noCalls() bool {
	return len(r.store.calls) == 0 && r.store.reads == 0
}

// readAll reads and closes rc.
func readAll(t *testing.T, rc io.ReadCloser) string {
	t.Helper()

	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if closeErr := rc.Close(); closeErr != nil {
		t.Fatalf("close: %v", closeErr)
	}

	return string(data)
}

func TestArtifactStoreReplaceLogSealsEachChunk(t *testing.T) {
	t.Parallel()

	body := strings.Repeat("0123456789abcdef", (2*job.MaxLogChunk+5)/16+1)[:2*job.MaxLogChunk+5]
	r := newArtRig(t)

	got, err := r.art.ReplaceLog(t.Context(), r.replacement(artOld, body))
	if err != nil {
		t.Fatalf("ReplaceLog = %v", err)
	}

	if got.Chunks != 3 || got.Replaces != artOld || got.Version != 2 || got.Size != int64(len(body)) ||
		got.ClosedAt.IsZero() || got.ReplacedBy != "carol" {
		t.Errorf("version = %+v, want 3 chunks, version 2, replaces %s, closed, replaced by carol", got, artOld)
	}

	assertSealedChunks(t, r, got.ID)

	rc, err := r.art.OpenLog(t.Context(), artNamespace, got.ID)
	if err != nil {
		t.Fatalf("OpenLog of the new version = %v", err)
	}

	if text := readAll(t, rc); text != body {
		t.Errorf("new version holds %d bytes that differ from the %d bytes written", len(text), len(body))
	}
}

// assertSealedChunks checks the calls, the chunk rows and the blobs that
// ReplaceLog made for the version id.
func assertSealedChunks(t *testing.T, r *artRig, id string) {
	t.Helper()

	if want := []string{"reserve " + artOld, "commit " + id}; !slices.Equal(r.store.calls, want) {
		t.Errorf("calls = %v, want %v", r.store.calls, want)
	}

	for i, row := range r.store.rows[id] {
		if row.Size > job.MaxLogChunk || !row.Confirmed {
			t.Errorf("chunk %d = %+v, want a confirmed chunk of at most %d bytes", i, row, job.MaxLogChunk)
		}
	}

	stored := make([]blob.Digest, 0, len(r.store.rows[id]))
	for _, row := range r.store.rows[id] {
		stored = append(stored, storedDigest(t, r, row.BlobKey))
	}

	if !slices.Equal(r.store.stored[id], stored) {
		t.Errorf("the commit records the stored bytes %+v, want %+v of the blobs", r.store.stored[id], stored)
	}

	// The blobs are under the namespace ID that the namespace reader gave.
	objects, err := blobtest.ListAll(t.Context(), r.blobs, "namespaces/"+r.ns.ID.String()+"/job/")
	if err != nil || len(objects) != 4 || r.puts() != 3 {
		t.Errorf("objects = %d, puts = %d, %v, want 4 objects (one seed, three chunks) and 3 puts",
			len(objects), r.puts(), err)
	}
}

// storedDigest returns the size and the MD5 of the bytes that the blob store
// holds for the chunk key of the namespace of r.
func storedDigest(t *testing.T, r *artRig, chunk string) blob.Digest {
	t.Helper()

	key, err := blob.ParseKey("namespaces/" + r.ns.ID.String() + "/" + chunk)
	if err != nil {
		t.Fatalf("blob key: %v", err)
	}

	rc, err := r.blobs.Get(t.Context(), key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}

	digest, err := blob.DigestOf(rc)
	if closeErr := rc.Close(); err != nil || closeErr != nil {
		t.Fatalf("measure %s: %v, close: %v", key, err, closeErr)
	}

	return digest
}

func TestArtifactStoreCrashAfterReserveLeavesNoCurrentVersion(t *testing.T) {
	t.Parallel()

	// The first write is the seed. The second write is the first new chunk.
	r := newArtRig(t, blobfault.Fault{Method: "Put", Call: 2, Kind: blobfault.KindFail, Err: nil, Delay: 0})

	_, err := r.art.ReplaceLog(t.Context(), r.replacement(artOld, "token=[redacted]"))
	if err == nil {
		t.Fatal("ReplaceLog with a failed blob write = nil, want an error")
	}

	if want := []string{"reserve " + artOld}; !slices.Equal(r.store.calls, want) {
		t.Errorf("calls = %v, want only the reserve", r.store.calls)
	}

	if cur := r.store.step().Log; cur == nil || cur.ID != artOld || len(r.store.step().Earlier) != 0 {
		t.Errorf("current log = %+v, want %s and no earlier version", cur, artOld)
	}

	rc, err := r.art.OpenLog(t.Context(), artNamespace, artOld)
	if err != nil || readAll(t, rc) != artSecret {
		t.Errorf("the older version after the crash = %v, want it readable", err)
	}
}

// TestArtifactStoreRetryRedactsTheOlderVersion is the retry rule: the Redact
// step fails once after the new version exists. The retry skips the conflict of
// the older version, writes no second version and redacts the older version.
func TestArtifactStoreRetryRedactsTheOlderVersion(t *testing.T) {
	t.Parallel()

	r := newArtRig(t)
	r.store.failRedact = 1
	item := job.LogItem(r.unit, artOld)
	redacted := "token=[redacted]"

	first, err := r.art.ReplaceLog(t.Context(), r.replacement(artOld, redacted))
	if err != nil {
		t.Fatalf("first ReplaceLog = %v", err)
	}

	rec := r.redaction(item, history.CauseRequest)

	if err = r.redact(t.Context(), rec, r.fence()); !errors.Is(err, errArtInjected) {
		t.Fatalf("first Redact = %v, want the injected failure", err)
	}

	// After the failure the older version still holds the secret.
	rc, err := r.art.OpenLog(t.Context(), artNamespace, artOld)
	if err != nil {
		t.Fatalf("OpenLog of the older version = %v", err)
	}

	if text := readAll(t, rc); text != artSecret {
		t.Fatalf("older version = %q, want the text with the secret", text)
	}

	if n := len(*r.sealer.discarded); n != 0 {
		t.Errorf("the first ReplaceLog discarded %d item keys, want 0", n)
	}

	puts := r.puts()

	again, err := r.art.ReplaceLog(t.Context(), r.replacement(artOld, redacted))
	if err != nil {
		t.Fatalf("retry of ReplaceLog = %v, want the version that exists", err)
	}

	assertRetryReusesVersion(t, r, again, first.ID, puts)

	rec = r.redaction(item, history.CauseRequest)

	if err = r.redact(t.Context(), rec, r.fence()); err != nil {
		t.Fatalf("retry of Redact = %v", err)
	}

	assertOlderShredded(t, r, item)

	next, err := r.art.OpenLog(t.Context(), artNamespace, first.ID)
	if err != nil {
		t.Fatalf("OpenLog of the new version = %v", err)
	}

	if text := readAll(t, next); text != redacted || strings.Contains(text, "hunter2") {
		t.Errorf("new version = %q, want the text with no secret", text)
	}
}

// TestArtifactStoreDiscardsTheKeyOfARefusedReserve proves that ReplaceLog discards the
// prepared key after an answer that proves a rollback, and keeps it after an answer
// that does not.
func TestArtifactStoreDiscardsTheKeyOfARefusedReserve(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		answer error
		want   int
	}{
		{namespace.ErrFenced, 1},
		{namespace.ErrInMaintenance, 1},
		{job.ErrConflict, 1},
		{job.ErrInvalid, 1},
		{history.ErrInProgress, 1},
		{history.ErrRedacted, 1},
		{secret.ErrShredded, 1},
		{blob.ErrAttemptExpired, 1},
		// The commit can come after the deadline, so this error proves nothing.
		{secret.ErrItemKeyAttemptExpired, 0},
		{errArtInjected, 0},
		{context.Canceled, 0},
		{context.DeadlineExceeded, 0},
		{namespace.ErrUnavailable, 0},
	} {
		r := newArtRig(t)
		r.store.reserveAnswer = tc.answer

		_, err := r.art.ReplaceLog(t.Context(), r.replacement(artOld, "token=[redacted]"))
		if !errors.Is(err, tc.answer) {
			t.Errorf("ReplaceLog = %v, want %v", err, tc.answer)
		}

		if n := len(*r.sealer.discarded); n != tc.want {
			t.Errorf("ReplaceLog with the answer %v discarded %d item keys, want %d", tc.answer, n, tc.want)
		}
	}
}

// assertRetryReusesVersion checks that the retry of ReplaceLog returned the
// version id that exists, and wrote no blob and no second version.
func assertRetryReusesVersion(t *testing.T, r *artRig, again job.LogRef, id string, puts int) {
	t.Helper()

	if again.ID != id || r.puts() != puts || r.store.count("commit") != 1 || r.store.count("reserve") != 2 {
		t.Errorf("retry = %+v, puts %d (was %d), calls %v, want version %s, no blob write and no second commit",
			again, r.puts(), puts, r.store.calls, id)
	}

	// The retry prepared a key for a version that it did not create.
	if d := *r.sealer.discarded; len(d) != 1 || d[0].Item == id {
		t.Errorf("discarded item keys = %v, want the one key of the version that the retry did not create", d)
	}
}

// assertOlderShredded checks that neither the reader nor the sealer opens the
// older version of item after its redaction.
func assertOlderShredded(t *testing.T, r *artRig, item history.ItemRef) {
	t.Helper()

	_, err := r.art.OpenLog(t.Context(), artNamespace, artOld)
	if !errors.Is(err, secret.ErrShredded) {
		t.Errorf("OpenLog of the older version after the redaction = %v, want ErrShredded", err)
	}

	// The sealed blob of the older version does not open any more.
	rows := r.store.rows[artOld]
	if rows == nil {
		t.Fatalf("no chunk rows of %s", artOld)
	}

	blobKey := rows[0].BlobKey

	raw, err := r.ab.OpenLogChunk(t.Context(), job.LogChunkRef{
		Namespace: r.ns.ID, Job: artJob, Version: artOld, Seq: 0, BlobKey: blobKey,
	})
	if err != nil {
		t.Fatalf("open the raw chunk: %v", err)
	}

	ref, err := item.KeyRef()
	if err != nil {
		t.Fatalf("key ref: %v", err)
	}

	_, err = r.sealer.OpenContent(t.Context(), ref, []byte(blobKey), raw)
	if !errors.Is(err, secret.ErrShredded) {
		t.Errorf("OpenContent of the older chunk = %v, want ErrShredded", err)
	}

	if closeErr := raw.Close(); closeErr != nil {
		t.Errorf("close the raw chunk: %v", closeErr)
	}
}

func TestArtifactStoreNeedsItsPorts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		mod  func(*job.ArtifactStoreConfig)
		name string
	}{
		{name: "no record store", mod: func(c *job.ArtifactStoreConfig) { c.Records = nil }},
		{name: "no redaction store", mod: func(c *job.ArtifactStoreConfig) { c.Redactions = nil }},
		{name: "no job store", mod: func(c *job.ArtifactStoreConfig) { c.Jobs = nil }},
		{name: "no blob store", mod: func(c *job.ArtifactStoreConfig) { c.Blobs = nil }},
		{name: "no item sealer", mod: func(c *job.ArtifactStoreConfig) { c.Sealer = nil }},
		{name: "no namespace reader", mod: func(c *job.ArtifactStoreConfig) { c.Namespaces = nil }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := newArtRig(t).cfg()
			tc.mod(&cfg)

			store, err := job.NewArtifactStore(cfg)
			if !errors.Is(err, job.ErrInvalid) || store != nil {
				t.Errorf("NewArtifactStore = %v, %v, want ErrInvalid and no store", store, err)
			}
		})
	}
}

// TestArtifactStoreHostileAdapterRefusesBeforeAnyWrite sends each hostile input
// to the adapter alone: the fake store checks nothing, so the adapter must
// refuse the input before it reserves a version, writes a blob or redacts.
func TestArtifactStoreHostileAdapterRefusesBeforeAnyWrite(t *testing.T) {
	t.Parallel()

	tests := []struct {
		replace func(r *artRig) job.LogReplacement
		// redactFence is the fence of the redaction of the current log item. A nil
		// function means that the case sends no redaction.
		redactFence func(r *artRig) namespace.Fence
		prepare     func(r *artRig)
		want        error
		wantRed     error
		name        string
	}{
		{
			name: "a fence of an old owner",
			replace: func(r *artRig) job.LogReplacement {
				req := r.replacement(artOld, "x")
				req.Fence = r.staleFence()

				return req
			},
			redactFence: (*artRig).staleFence,
			prepare:     nil,
			want:        namespace.ErrFenced,
			wantRed:     namespace.ErrFenced,
		},
		{
			name: "a request fence that names another namespace",
			replace: func(r *artRig) job.LogReplacement {
				req := r.replacement(artOld, "x")
				req.Fence = otherNamespaceFence(r)

				return req
			},
			redactFence: otherNamespaceFence,
			prepare:     nil,
			want:        namespace.ErrFenced,
			wantRed:     namespace.ErrFenced,
		},
		{
			name:        "a version row of another namespace",
			replace:     func(r *artRig) job.LogReplacement { return r.replacement(artOld, "x") },
			redactFence: (*artRig).fence,
			prepare:     func(r *artRig) { r.store.foreign = true },
			want:        job.ErrNotFound,
			wantRed:     history.ErrItemNotFound,
		},
		{
			name:        "a job ID with a parent directory segment in the blob key",
			replace:     func(r *artRig) job.LogReplacement { return r.replacement(artOld, "x") },
			redactFence: nil,
			prepare:     func(r *artRig) { r.store.jobID = "job-../other" },
			want:        job.ErrInvalid,
			wantRed:     nil,
		},
		{
			name:        "a version ID with a parent directory segment",
			replace:     func(r *artRig) job.LogReplacement { return r.replacement("jlv-../x", "x") },
			redactFence: nil,
			prepare:     nil,
			want:        job.ErrInvalid,
			wantRed:     nil,
		},
		{
			name: "no body",
			replace: func(r *artRig) job.LogReplacement {
				req := r.replacement(artOld, "")
				req.Body = nil

				return req
			},
			redactFence: nil,
			prepare:     nil,
			want:        job.ErrInvalid,
			wantRed:     nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newArtRig(t)
			if tc.prepare != nil {
				tc.prepare(r)
			}

			_, err := r.art.ReplaceLog(t.Context(), tc.replace(r))
			if !errors.Is(err, tc.want) {
				t.Errorf("ReplaceLog = %v, want %v", err, tc.want)
			}

			if len(r.store.calls) != 0 || r.puts() != 0 || r.gets() != 0 {
				t.Errorf("a refused replacement made the calls %v, %d blob writes and %d blob reads, want none",
					r.store.calls, r.puts(), r.gets())
			}

			if tc.redactFence != nil {
				assertRedactRefused(t, r, tc.redactFence(r), tc.wantRed)
			}
		})
	}
}

// assertRedactRefused sends a redaction of the log item to the adapter with the
// fence f and checks that the adapter refuses it with want before any change.
func assertRedactRefused(t *testing.T, r *artRig, f namespace.Fence, want error) {
	t.Helper()

	rec := r.redaction(job.LogItem(r.unit, artOld), history.CauseRequest)

	err := r.redact(t.Context(), rec, f)
	if !errors.Is(err, want) || len(r.store.calls) != 0 {
		t.Errorf("Redact = %v with the calls %v, want %v and no call", err, r.store.calls, want)
	}
}

// otherNamespaceFence is a fence with the failover version of the namespace of
// the rig and the name of another namespace.
func otherNamespaceFence(r *artRig) namespace.Fence {
	return namespace.Fence{Namespace: "other-ns", FailoverVersion: r.ns.FailoverVersion}
}

// TestArtifactStoreHostileFenceOfAnotherNamespaceReadsNothing sends a request
// whose fence names another namespace than the request. The adapter must refuse
// it before it reads the namespace, a record or a job: the comparison of the
// namespace names alone refuses it, without the namespace reader.
func TestArtifactStoreHostileFenceOfAnotherNamespaceReadsNothing(t *testing.T) {
	t.Parallel()

	r := newArtRig(t)
	req := r.replacement(artOld, "x")
	req.Fence = otherNamespaceFence(r)

	_, err := r.art.ReplaceLog(t.Context(), req)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("ReplaceLog = %v, want ErrFenced", err)
	}

	if !r.noCalls() || r.store.nsReads != 0 || r.store.jobReads != 0 || r.puts() != 0 || r.gets() != 0 {
		t.Errorf("a refused fence made the calls %v, %d record reads, %d namespace reads, %d job reads, want none",
			r.store.calls, r.store.reads, r.store.nsReads, r.store.jobReads)
	}
}

// TestArtifactStoreHostileRedactLogVersionOfTheRecordThatTheJobLacks sends a
// redaction of a log version that the record store answers and that the job
// read does not hold. The adapter must answer ErrItemNotFound and call neither
// the blob store nor a write of the store: without the check of the job read,
// the rule of the redaction would get a nil version.
func TestArtifactStoreHostileRedactLogVersionOfTheRecordThatTheJobLacks(t *testing.T) {
	t.Parallel()

	r := newArtRig(t)

	const ghost = "jlv-ghost"

	old := job.LogVersionOf(&r.store.jobs, artOld)
	if old == nil {
		t.Fatalf("the job holds no log version %s", artOld)
	}

	answer := *old
	answer.ID = ghost
	r.store.logAnswer = &answer

	rec := r.redaction(job.LogItem(r.unit, ghost), history.CauseRequest)

	err := r.redact(t.Context(), rec, r.fence())
	if !errors.Is(err, history.ErrItemNotFound) {
		t.Errorf("Redact = %v, want ErrItemNotFound", err)
	}

	if len(r.store.calls) != 0 || r.puts() != 0 || r.gets() != 0 || r.store.jobReads != 1 {
		t.Errorf("Redact made the calls %v, %d blob writes, %d blob reads and %d job reads, want one job read only",
			r.store.calls, r.puts(), r.gets(), r.store.jobReads)
	}
}

// TestArtifactStoreHostileRedactUnknownKind sends an item kind that no store
// redacts. The adapter must answer ErrInvalidRedaction before it reads a record.
func TestArtifactStoreHostileRedactUnknownKind(t *testing.T) {
	t.Parallel()

	r := newArtRig(t)
	item := job.LogItem(r.unit, artOld)
	item.Kind = secret.ItemKind("bogus")

	err := r.redact(t.Context(), r.redaction(item, history.CauseRequest), r.fence())
	if !errors.Is(err, history.ErrInvalidRedaction) || !r.noCalls() || r.store.jobReads != 0 {
		t.Errorf("Redact of an unknown kind = %v with the calls %v, %d reads and %d job reads, want "+
			"ErrInvalidRedaction and none", err, r.store.calls, r.store.reads, r.store.jobReads)
	}
}

// TestArtifactStoreHostileRedactRecordOfAnotherUnit sends a redaction whose
// record names another unit of the same namespace than the item. The fake of
// the job store holds the job under the unit of the item, so the refusal comes
// from the unit check on the record alone: the adapter must not read the job.
func TestArtifactStoreHostileRedactRecordOfAnotherUnit(t *testing.T) {
	t.Parallel()

	for _, kind := range []secret.ItemKind{secret.ItemKindJobLog, secret.ItemKindPlan} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()

			r := newArtRig(t)
			r.store.otherUnit = true
			r.store.plan = &job.PlanRef{
				ID: "pln-1", ItemKey: "", StateVersion: "", Parts: nil, CreatedAt: time.Time{}, ExpiresAt: time.Time{},
				RedactedAt: time.Time{},
			}

			item := job.LogItem(r.unit, artOld)
			if kind == secret.ItemKindPlan {
				item = job.PlanItem(r.unit, "pln-1")
			}

			err := r.redact(t.Context(), r.redaction(item, history.CauseRequest), r.fence())
			if !errors.Is(err, history.ErrItemNotFound) || len(r.store.calls) != 0 || r.store.jobReads != 0 {
				t.Errorf("Redact = %v with the calls %v and %d job reads, want ErrItemNotFound and none",
					err, r.store.calls, r.store.jobReads)
			}
		})
	}
}

// TestArtifactStoreHostileRedactOfAnotherNamespace sends a redaction whose item
// is in another namespace than its fence to the adapter. The fake store checks
// nothing, so the refusal and the absence of any read come from the namespace
// check of Redact alone: without it, the adapter reads the record and answers
// with ErrItemNotFound.
func TestArtifactStoreHostileRedactOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	r := newArtRig(t)
	item := job.LogItem(history.Unit{Namespace: "other-ns", Tool: "opentofu", ID: "unt-art"}, artOld)
	rec := r.redaction(item, history.CauseRetention)

	err := r.redact(t.Context(), rec, r.fence())
	if !errors.Is(err, namespace.ErrFenced) || !r.noCalls() {
		t.Errorf("Redact of another namespace = %v with the calls %v and %d reads, want ErrFenced and no read",
			err, r.store.calls, r.store.reads)
	}
}

// TestArtifactStoreHostileRedactOfStateItem sends a redaction of a state item to
// the adapter. The fake of RedactItem accepts any kind, so the refusal and the
// absence of a call come from the kind check of Redact alone.
func TestArtifactStoreHostileRedactOfStateItem(t *testing.T) {
	t.Parallel()

	r := newArtRig(t)
	item := job.LogItem(r.unit, artOld)
	item.Kind = secret.ItemKindState
	rec := r.redaction(item, history.CauseRetention)

	err := r.redact(t.Context(), rec, r.fence())
	if !errors.Is(err, history.ErrInvalidRedaction) || !r.noCalls() {
		t.Errorf("Redact of a state item = %v with the calls %v and %d reads, want ErrInvalidRedaction and no call",
			err, r.store.calls, r.store.reads)
	}
}

// TestArtifactStoreHostileRedactOfJobOfAnotherUnit sends a redaction of a log
// version whose record names the unit of the item, but whose job belongs to
// another unit in the same namespace. The fake of RedactItem checks nothing, so
// the refusal and the absence of a call come from the unit check of the job
// read alone.
func TestArtifactStoreHostileRedactOfJobOfAnotherUnit(t *testing.T) {
	t.Parallel()

	r := newArtRig(t)

	other, err := identity.UnitObject("opentofu", artNamespace, "other")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	r.store.jobs.Spec.Unit = other.WithUnitID("unt-other")
	rec := r.redaction(job.LogItem(r.unit, artOld), history.CauseRetention)

	err = r.redact(t.Context(), rec, r.fence())
	if !errors.Is(err, history.ErrItemNotFound) || len(r.store.calls) != 0 {
		t.Errorf("Redact with the job of another unit = %v with the calls %v, want ErrItemNotFound and no call",
			err, r.store.calls)
	}
}

// TestArtifactStoreHostilePlanRecordOfAnotherID sends a redaction of one plan
// whose record read answers another plan. The fake of RedactItem accepts any
// record, so the refusal and the absence of a call come from the plan ID check
// of the adapter alone.
func TestArtifactStoreHostilePlanRecordOfAnotherID(t *testing.T) {
	t.Parallel()

	r := newArtRig(t)
	r.store.plan = &job.PlanRef{
		ID: "pln-1", ItemKey: "itk-p", StateVersion: "sv-1", Parts: nil, CreatedAt: time.Time{},
		ExpiresAt: time.Time{}, RedactedAt: time.Time{},
	}
	r.store.planAnswer = &job.PlanRef{
		ID: "pln-other", ItemKey: "itk-q", StateVersion: "sv-1", Parts: nil, CreatedAt: time.Time{},
		ExpiresAt: time.Time{}, RedactedAt: time.Time{},
	}
	rec := r.redaction(job.PlanItem(r.unit, "pln-1"), history.CauseRequest)

	err := r.redact(t.Context(), rec, r.fence())
	if !errors.Is(err, history.ErrItemNotFound) || len(r.store.calls) != 0 {
		t.Errorf(
			"Redact of a plan whose record names another ID = %v with the calls %v, want ErrItemNotFound and no call",
			err,
			r.store.calls,
		)
	}
}

func TestArtifactStoreHostileVersionIDRefusedBeforeAnyRead(t *testing.T) {
	t.Parallel()

	r := newArtRig(t)

	_, err := r.art.ReplaceLog(t.Context(), r.replacement("jlv-../x", "x"))
	if !errors.Is(err, job.ErrInvalid) || r.store.reads != 0 {
		t.Errorf("ReplaceLog = %v with %d record reads, want ErrInvalid and no read", err, r.store.reads)
	}
}

// TestArtifactStoreHostileCurrentVersionIsErrLatest sends a redaction of the
// current version, with the cause of a request, to the adapter. The fake of
// RedactItem has no rule, so the adapter rule alone refuses it. The same
// version with the cause of the end of retention passes the rule and reaches
// RedactItem.
func TestArtifactStoreHostileCurrentVersionIsErrLatest(t *testing.T) {
	t.Parallel()

	r := newArtRig(t)
	item := job.LogItem(r.unit, artOld)

	rec := r.redaction(item, history.CauseRequest)

	err := r.redact(t.Context(), rec, r.fence())
	if !errors.Is(err, history.ErrLatest) || len(r.store.calls) != 0 {
		t.Errorf("Redact of the current version = %v with the calls %v, want ErrLatest and no call", err, r.store.calls)
	}

	rec = r.redaction(item, history.CauseRetention)

	if err = r.redact(t.Context(), rec, r.fence()); err != nil || r.store.count("redact") != 1 {
		t.Errorf("Redact at the end of retention = %v with the calls %v, want one call of RedactItem",
			err, r.store.calls)
	}
}

// TestArtifactStoreHostilePlanOfRunningJob sends the plan of a job that has not
// ended to the adapter: the rule of CheckPlanRedaction refuses it.
func TestArtifactStoreHostilePlanOfRunningJob(t *testing.T) {
	t.Parallel()

	r := newArtRig(t)
	r.store.plan = &job.PlanRef{
		ID: "pln-1", ItemKey: "itk-p", StateVersion: "sv-1", Parts: nil, CreatedAt: time.Time{}, ExpiresAt: time.Time{},
		RedactedAt: time.Time{},
	}
	r.store.jobs.State = job.StateRunning

	rec := r.redaction(job.PlanItem(r.unit, "pln-1"), history.CauseRequest)

	err := r.redact(t.Context(), rec, r.fence())
	if !errors.Is(err, history.ErrInProgress) || len(r.store.calls) != 0 {
		t.Errorf("Redact of a plan of a running job = %v with the calls %v, want ErrInProgress and no call", err,
			r.store.calls)
	}

	r.store.jobs.State = job.StateSucceeded

	if err = r.redact(t.Context(), rec, r.fence()); err != nil || r.store.count("redact") != 1 {
		t.Errorf("Redact of a plan of an ended job = %v with the calls %v, want one call of RedactItem", err,
			r.store.calls)
	}
}
