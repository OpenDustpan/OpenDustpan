package jobtest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// RedactionStoreFixture is every port that RunRedactionStore exercises: the
// namespaces for the fence, the item keys that the writes make, and the
// RedactionStore under test. The suite reads the job through Job.
type RedactionStoreFixture interface {
	job.RedactionStore
	namespace.Store
	secret.ItemKeyIndex
	// SeedJob stores the job id of the namespace ns with one step. Its log
	// versions are versions, oldest first, and the last one is the current
	// version. Each version gets an item key record, not shredded, with the ID
	// that the version names.
	SeedJob(t *testing.T, ns namespace.Name, id job.ID, versions []job.LogRef)
	// Job returns the stored job id. It fails the test when the job is missing.
	Job(t *testing.T, id job.ID) job.Job
	// AuditEntries returns the stored audit entries of ns, oldest first.
	AuditEntries(ctx context.Context, ns namespace.Name) ([]audit.Entry, error)
}

// RedactionStoreFactory returns a fresh, empty fixture for one subtest.
type RedactionStoreFactory func(t *testing.T) RedactionStoreFixture

const (
	// redactionStoreJob is the job of the cases, and redactionStoreOther is a
	// second job of the same namespace.
	redactionStoreJob   job.ID = "job-store-1"
	redactionStoreOther job.ID = "job-store-2"
	// redactionStoreNamespace is the namespace of the cases.
	redactionStoreNamespace namespace.Name = "acme"
	// redactionStoreFenceVersion is the failover version of the namespace of
	// the cases. A fence with a lower version is stale.
	redactionStoreFenceVersion = 2
	// The IDs of the log versions of the cases.
	versionOne   = "jlv-1"
	versionTwo   = "jlv-2"
	versionThree = "jlv-3"
	versionFour  = "jlv-4"
)

// redactionStoreUnit returns the unit of the items of the cases.
func redactionStoreUnit() history.Unit {
	return history.Unit{Namespace: redactionStoreNamespace, Tool: "opentofu", ID: "unt-store"}
}

// RunRedactionStore runs the conformance suite of job.RedactionStore against
// the fixtures that newFixture returns. The cases cover the log versions of a
// job: the new version and its retry, the conflict, and the redaction of an
// old, open, current or redacted version.
func RunRedactionStore(t *testing.T, newFixture RedactionStoreFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, f RedactionStoreFixture)
		name string
	}{
		{
			name: "a new version becomes current and moves the older one to the earlier versions",
			test: testPutVersion,
		},
		{name: "a stale fence writes no version", test: testPutStaleFence},
		{name: "an unknown job is ErrNotFound", test: testPutUnknownJob},
		{name: "a version of another job is ErrNotFound", test: testPutOtherJobVersion},
		{name: "a next version that names another version is ErrInvalid", test: testPutWrongReplaces},
		{name: "an open version is ErrInProgress", test: testPutOpen},
		{name: "a retry returns the version that replaced From and writes nothing", test: testPutRetry},
		{name: "a From that the current version does not replace is ErrConflict", test: testPutConflict},
		{name: "an old version is redacted", test: testRedactOld},
		{name: "a second redaction is ErrRedacted with the stored record", test: testRedactTwice},
		{name: "the current version is ErrLatest", test: testRedactCurrent},
		{name: "an open version is ErrInProgress", test: testRedactOpen},
		{name: "a version that the job does not hold is ErrItemNotFound", test: testRedactMissing},
		{name: "a stale fence changes nothing when redacting", test: testRedactFenced},
		{name: "a failed audit write changes nothing when redacting", test: testRedactAuditFails},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.test(t, newFixture(t))
		})
	}
}

// redactionStoreFence creates the namespace of the cases and returns its fence.
func redactionStoreFence(t *testing.T, f RedactionStoreFixture) namespace.Fence {
	t.Helper()

	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC),
		Name:                redactionStoreNamespace,
		PrimaryInstallation: "local",
		FailoverVersion:     redactionStoreFenceVersion,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := f.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	return namespace.Fence{Namespace: redactionStoreNamespace, FailoverVersion: ns.FailoverVersion}
}

// staleRedactionFence returns a fence with a failover version that is not
// current.
func staleRedactionFence(f namespace.Fence) namespace.Fence {
	return namespace.Fence{Namespace: f.Namespace, FailoverVersion: f.FailoverVersion - 1}
}

// closedVersion returns a closed log version with the ID id, which replaces
// the version replaces. Its item key ID is new, so each version has its own key.
func closedVersion(id, replaces string) job.LogRef {
	at := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)

	return job.LogRef{
		ID: id, ItemKey: secret.NewItemKeyID(), Version: 1, Chunks: 1, SHA256: "a1", Size: 1, CreatedAt: at,
		ClosedAt: at, ExpiresAt: history.ExpiresAt(at, history.DefaultRetention), RedactedAt: time.Time{},
		ReplacedBy: "", Matches: 0, Replaces: replaces,
	}
}

// openVersion returns the log version closedVersion makes, with no close time.
func openVersion(id, replaces string) job.LogRef {
	ref := closedVersion(id, replaces)
	ref.ClosedAt = time.Time{}

	return ref
}

// nextVersion returns the version that replaces from, with the ID id, and
// its item key reference.
func nextVersion(t *testing.T, id, from string) (job.LogRef, secret.ItemRef) {
	t.Helper()

	next := closedVersion(id, from)
	next.Version = 2

	ref, err := job.LogItem(redactionStoreUnit(), id).KeyRef()
	if err != nil {
		t.Fatalf("key ref of %s: %v", id, err)
	}

	return next, ref
}

// putRequest returns the request that stores next as the version after from of
// the job id, with a key that the store creates in its transaction.
func putRequest(
	f namespace.Fence, id job.ID, from string, next job.LogRef, ref secret.ItemRef,
) job.LogVersionPut {
	k := secret.ItemKey{
		CreatedAt: time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC), ShreddedAt: time.Time{}, Ref: ref,
		ID: next.ItemKey, WrapperID: "builtin-1",
		Blob: secret.ItemKeyBlobInfo{MD5: [16]byte{2}, Size: 1, Version: 1, Attempt: "abcdefghij0123456789"},
	}

	return job.LogVersionPut{
		Namespace: f.Namespace, Fence: f, Job: id, From: from, Next: next, Ref: ref,
		NewKey: func(ctx context.Context, tx secret.ItemKeyTx, _ secret.ItemRef, _ namespace.Fence,
		) (secret.ItemKey, error) {
			return tx.CreateItemKey(ctx, k)
		},
		Chunks: []job.ChunkRow{{SHA256: "a1", Size: 1, Confirmed: true, BlobKey: "job/job-store-1/log/x"}},
	}
}

// currentVersionOf returns the current version of the step of the job id.
func currentVersionOf(t *testing.T, f RedactionStoreFixture, id job.ID) *job.LogRef {
	t.Helper()

	j := f.Job(t, id)

	return j.Phases[0].Steps[0].Log
}

// assertCurrent checks that the current version of the job is the version id.
func assertCurrent(t *testing.T, f RedactionStoreFixture, id string) {
	t.Helper()

	if cur := currentVersionOf(t, f, redactionStoreJob); cur == nil || cur.ID != id {
		t.Errorf("current version = %+v, want %s", cur, id)
	}
}

// assertNoItemKey checks that the key of the version id is not stored.
func assertNoItemKey(t *testing.T, f RedactionStoreFixture, id string) {
	t.Helper()

	ref, err := job.LogItem(redactionStoreUnit(), id).KeyRef()
	if err != nil {
		t.Fatalf("key ref of %s: %v", id, err)
	}

	if _, keyErr := f.GetItemKey(t.Context(), ref); !errors.Is(keyErr, secret.ErrKeyNotFound) {
		t.Errorf("item key of %s: err = %v, want ErrKeyNotFound", id, keyErr)
	}
}

// testPutVersion checks the new version of a job with one closed version.
func testPutVersion(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, ref := nextVersion(t, versionTwo, versionOne)

	got, err := f.PutLogVersion(t.Context(), putRequest(fence, redactionStoreJob, versionOne, next, ref))
	if err != nil {
		t.Fatalf("PutLogVersion = %v", err)
	}

	if got.ID != versionTwo || got.Replaces != versionOne || got.ItemKey != next.ItemKey {
		t.Errorf("stored version = %+v, want jlv-2 that replaces jlv-1 with its item key", got)
	}

	assertCurrent(t, f, versionTwo)

	j := f.Job(t, redactionStoreJob)
	if v := job.LogVersionOf(&j, versionOne); v == nil {
		t.Error("LogVersionOf(jlv-1) = nil, want the earlier version")
	}

	if _, keyErr := f.GetItemKey(t.Context(), ref); keyErr != nil {
		t.Errorf("item key of jlv-2 = %v, want the key stored with the version", keyErr)
	}
}

// testPutStaleFence checks that a stale fence writes no version and no key.
func testPutStaleFence(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, ref := nextVersion(t, versionTwo, versionOne)
	req := putRequest(staleRedactionFence(fence), redactionStoreJob, versionOne, next, ref)

	_, err := f.PutLogVersion(t.Context(), req)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("PutLogVersion with a stale fence = %v, want ErrFenced", err)
	}

	assertCurrent(t, f, versionOne)
	assertNoItemKey(t, f, versionTwo)
}

// testPutUnknownJob checks that a job that the namespace does not hold is
// ErrNotFound.
func testPutUnknownJob(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	next, ref := nextVersion(t, versionTwo, versionOne)

	_, err := f.PutLogVersion(t.Context(), putRequest(fence, "job-missing", versionOne, next, ref))
	if !errors.Is(err, job.ErrNotFound) {
		t.Errorf("PutLogVersion of an unknown job = %v, want ErrNotFound", err)
	}
}

// testPutOtherJobVersion checks that the From of a version of another job is
// ErrNotFound, and the version of the job named is not changed.
func testPutOtherJobVersion(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})
	f.SeedJob(t, redactionStoreNamespace, redactionStoreOther, []job.LogRef{closedVersion("jlv-9", "")})

	next, ref := nextVersion(t, versionTwo, "jlv-9")

	_, err := f.PutLogVersion(t.Context(), putRequest(fence, redactionStoreJob, "jlv-9", next, ref))
	if !errors.Is(err, job.ErrNotFound) {
		t.Errorf("PutLogVersion with a version of another job = %v, want ErrNotFound", err)
	}

	assertCurrent(t, f, versionOne)
}

// testPutWrongReplaces checks that a next version that names another version
// than From is ErrInvalid.
func testPutWrongReplaces(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, ref := nextVersion(t, versionTwo, "jlv-other")

	_, err := f.PutLogVersion(t.Context(), putRequest(fence, redactionStoreJob, versionOne, next, ref))
	if !errors.Is(err, job.ErrInvalid) {
		t.Errorf("PutLogVersion with another Replaces = %v, want ErrInvalid", err)
	}

	assertCurrent(t, f, versionOne)
}

// testPutOpen checks that an open version cannot be replaced.
func testPutOpen(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{openVersion(versionOne, "")})

	next, ref := nextVersion(t, versionTwo, versionOne)

	_, err := f.PutLogVersion(t.Context(), putRequest(fence, redactionStoreJob, versionOne, next, ref))
	if !errors.Is(err, history.ErrInProgress) {
		t.Errorf("PutLogVersion of an open version = %v, want history.ErrInProgress", err)
	}

	assertNoItemKey(t, f, versionTwo)
}

// testPutRetry checks that a second PutLogVersion for a version that its
// current version replaces returns the current version and writes nothing.
func testPutRetry(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, ref := nextVersion(t, versionTwo, versionOne)

	if _, err := f.PutLogVersion(t.Context(), putRequest(fence, redactionStoreJob, versionOne, next, ref)); err != nil {
		t.Fatalf("first PutLogVersion = %v", err)
	}

	again, againRef := nextVersion(t, versionThree, versionOne)

	got, err := f.PutLogVersion(t.Context(), putRequest(fence, redactionStoreJob, versionOne, again, againRef))
	if err != nil {
		t.Fatalf("retry of PutLogVersion = %v, want the current version and no error", err)
	}

	if got.ID != versionTwo {
		t.Errorf("retry answers %s, want the current version jlv-2", got.ID)
	}

	assertCurrent(t, f, versionTwo)
	assertNoItemKey(t, f, versionThree)
}

// testPutConflict checks that a From that the current version does not
// replace is ErrConflict. The chain is jlv-1, then jlv-2, then jlv-3.
func testPutConflict(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	second, secondRef := nextVersion(t, versionTwo, versionOne)
	req := putRequest(fence, redactionStoreJob, versionOne, second, secondRef)
	if _, err := f.PutLogVersion(t.Context(), req); err != nil {
		t.Fatalf("PutLogVersion of jlv-2 = %v", err)
	}

	third, thirdRef := nextVersion(t, versionThree, versionTwo)
	req = putRequest(fence, redactionStoreJob, versionTwo, third, thirdRef)
	if _, err := f.PutLogVersion(t.Context(), req); err != nil {
		t.Fatalf("PutLogVersion of jlv-3 = %v", err)
	}

	late, lateRef := nextVersion(t, versionFour, versionOne)

	_, err := f.PutLogVersion(t.Context(), putRequest(fence, redactionStoreJob, versionOne, late, lateRef))
	if !errors.Is(err, job.ErrConflict) {
		t.Errorf("PutLogVersion of jlv-1 when jlv-3 is current = %v, want ErrConflict", err)
	}

	assertCurrent(t, f, versionThree)
	assertNoItemKey(t, f, versionFour)
}

// redactionStoreEntry returns the audit entry of a redaction of the version of
// item by the person ana.
func redactionStoreEntry(item history.ItemRef) audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: item.Unit.Namespace, Subject: "ana", IDPSubject: "", TokenID: "tok-1",
		Action: "unit:redact", Object: item.Unit.Tool + ":" + item.Unit.Namespace.String() + "/" + item.Unit.ID,
		Version: item.Item, ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1",
		UserAgent: "jobtest", Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "req-1", ObjectID: item.Unit.ID, PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}
}

// redactionStoreRecord returns the item of version jlv-1 and a valid
// redaction of it, which names its item key.
func redactionStoreRecord(t *testing.T, f RedactionStoreFixture) (history.ItemRef, history.Redaction) {
	t.Helper()

	item := job.LogItem(redactionStoreUnit(), versionOne)

	k, err := itemKeyOfItem(t, f, item)
	if err != nil {
		t.Fatalf("item key of %s: %v", versionOne, err)
	}

	return item, history.Redaction{
		At: time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC), Item: item, ID: history.NewRedactionID(),
		By: history.Actor{Subject: "ana", TokenID: "tok-1", JobID: ""}, Reason: "a token in the log",
		Cause: history.CauseRequest, ItemKey: k.ID, AuditHash: "", Blobs: nil, Targets: nil,
	}
}

// itemKeyOfItem returns the item key record of the log version item.
func itemKeyOfItem(t *testing.T, f RedactionStoreFixture, item history.ItemRef) (secret.ItemKey, error) {
	t.Helper()

	ref, err := item.KeyRef()
	if err != nil {
		t.Fatalf("key ref of %+v: %v", item, err)
	}

	return f.GetItemKey(t.Context(), ref)
}

// seedTwoVersions stores the job with the closed versions jlv-1 and jlv-2,
// which is the current version.
func seedTwoVersions(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob,
		[]job.LogRef{closedVersion(versionOne, ""), closedVersion(versionTwo, versionOne)})
}

// testRedactOld checks that an old version is redacted once: its key is
// shredded, the record is stored, and one audit entry is written.
func testRedactOld(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	seedTwoVersions(t, f)

	item, r := redactionStoreRecord(t, f)

	stored, err := f.RedactItem(t.Context(), r, []string{"dir:/backups"}, redactionStoreEntry(item), fence)
	if err != nil {
		t.Fatalf("RedactItem = %v", err)
	}

	if stored.ID != r.ID || stored.AuditHash == "" {
		t.Errorf("stored record = %+v, want ID %s and an audit hash", stored, r.ID)
	}

	if _, keyErr := itemKeyOfItem(t, f, item); !errors.Is(keyErr, secret.ErrShredded) {
		t.Errorf("item key after the redaction = %v, want ErrShredded", keyErr)
	}

	entries, err := f.AuditEntries(t.Context(), redactionStoreNamespace)
	if err != nil || len(entries) != 1 || entries[0].Action != "unit:redact" || entries[0].Hash != stored.AuditHash {
		t.Errorf("audit entries = %+v, %v, want one unit:redact entry with the hash %q", entries, err, stored.AuditHash)
	}
}

// testRedactTwice checks that a second redaction of the same version answers
// ErrRedacted with the stored record, and writes no second entry.
func testRedactTwice(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	seedTwoVersions(t, f)

	item, r := redactionStoreRecord(t, f)

	first, err := f.RedactItem(t.Context(), r, nil, redactionStoreEntry(item), fence)
	if err != nil {
		t.Fatalf("first RedactItem = %v", err)
	}

	again := r
	again.ID = history.NewRedactionID()

	got, err := f.RedactItem(t.Context(), again, nil, redactionStoreEntry(item), fence)
	if !errors.Is(err, history.ErrRedacted) || got.ID != first.ID {
		t.Errorf("second RedactItem = %+v, %v, want ErrRedacted with %s", got, err, first.ID)
	}

	entries, err := f.AuditEntries(t.Context(), redactionStoreNamespace)
	if err != nil || len(entries) != 1 {
		t.Errorf("audit entries after the second redaction = %d, %v, want 1", len(entries), err)
	}
}

// testRedactCurrent checks that the current version is refused for a request,
// with nothing changed.
func testRedactCurrent(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	item, r := redactionStoreRecord(t, f)

	_, err := f.RedactItem(t.Context(), r, nil, redactionStoreEntry(item), fence)
	if !errors.Is(err, history.ErrLatest) {
		t.Errorf("RedactItem of the current version = %v, want history.ErrLatest", err)
	}

	if _, keyErr := itemKeyOfItem(t, f, item); keyErr != nil {
		t.Errorf("item key after a refused redaction = %v, want the key kept", keyErr)
	}
}

// testRedactOpen checks that an open version is refused, with nothing changed.
func testRedactOpen(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob,
		[]job.LogRef{openVersion(versionOne, ""), closedVersion(versionTwo, versionOne)})

	item, r := redactionStoreRecord(t, f)

	_, err := f.RedactItem(t.Context(), r, nil, redactionStoreEntry(item), fence)
	if !errors.Is(err, history.ErrInProgress) {
		t.Errorf("RedactItem of an open version = %v, want history.ErrInProgress", err)
	}
}

// testRedactMissing checks that a version that the job does not hold is
// history.ErrItemNotFound.
func testRedactMissing(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	item, r := redactionStoreRecord(t, f)
	missing := job.LogItem(redactionStoreUnit(), "jlv-9")
	r.Item = missing

	if _, err := f.RedactItem(t.Context(), r, nil, redactionStoreEntry(missing), fence); !errors.Is(err,
		history.ErrItemNotFound) {
		t.Errorf("RedactItem of a missing version = %v, want history.ErrItemNotFound", err)
	}

	if _, keyErr := itemKeyOfItem(t, f, item); keyErr != nil {
		t.Errorf("item key of jlv-1 after a refused redaction = %v, want the key kept", keyErr)
	}
}

// testRedactFenced checks that a stale fence writes nothing.
func testRedactFenced(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	seedTwoVersions(t, f)

	item, r := redactionStoreRecord(t, f)

	_, err := f.RedactItem(t.Context(), r, nil, redactionStoreEntry(item), staleRedactionFence(fence))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("RedactItem with a stale fence = %v, want ErrFenced", err)
	}

	if _, keyErr := itemKeyOfItem(t, f, item); keyErr != nil {
		t.Errorf("item key after a fenced redaction = %v, want the key kept", keyErr)
	}

	if entries, auditErr := f.AuditEntries(t.Context(), redactionStoreNamespace); auditErr != nil ||
		len(entries) != 0 {
		t.Errorf("audit entries after a fenced redaction = %d, %v, want none", len(entries), auditErr)
	}
}

// testRedactAuditFails checks that an invalid audit entry changes nothing.
func testRedactAuditFails(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	seedTwoVersions(t, f)

	item, r := redactionStoreRecord(t, f)

	e := redactionStoreEntry(item)
	e.Action = ""

	if _, err := f.RedactItem(t.Context(), r, nil, e, fence); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Errorf("RedactItem with an invalid entry = %v, want audit.ErrInvalidEntry", err)
	}

	if _, keyErr := itemKeyOfItem(t, f, item); keyErr != nil {
		t.Errorf("item key after a failed audit = %v, want the key kept", keyErr)
	}

	if entries, auditErr := f.AuditEntries(t.Context(), redactionStoreNamespace); auditErr != nil ||
		len(entries) != 0 {
		t.Errorf("audit entries after a failed audit = %d, %v, want none", len(entries), auditErr)
	}
}
