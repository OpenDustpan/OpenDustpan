package jobtest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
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
	redactionStoreSeeder
	// PlanRecord returns the plan id as its row holds it. It fails the test when
	// the row is missing.
	PlanRecord(t *testing.T, ns namespace.Name, id string) job.PlanRef
	// Job returns the stored job id. It fails the test when the job is missing.
	Job(t *testing.T, id job.ID) job.Job
	// AuditEntries returns the stored audit entries of ns, oldest first.
	AuditEntries(ctx context.Context, ns namespace.Name) ([]audit.Entry, error)
}

// redactionStoreSeeder stores the jobs of the cases.
type redactionStoreSeeder interface {
	// SeedJob stores the job id of the namespace ns with one step. Its log
	// versions are versions, oldest first, and the last one is the current
	// version. Each version gets an item key record, not shredded, with the ID
	// that the version names.
	SeedJob(t *testing.T, ns namespace.Name, id job.ID, versions []job.LogRef)
	// SeedProxyLog stores the job id of the namespace ns with no step and with
	// SeededProxyLog of version as its one proxy log. The version gets an item
	// key record, as in SeedJob.
	SeedProxyLog(t *testing.T, ns namespace.Name, id job.ID, version job.LogRef)
	// SeedPlan stores the job id of the namespace ns in the state state, with one
	// plan phase that holds the plan, the plan row, and an item key record of the
	// plan, not shredded, with the ID that plan.ItemKey names. The suite uses
	// job.StateSucceeded for a job that has ended and job.StateRunning for a job
	// that has not. The unit of the job is the unit of redactionStoreUnit.
	SeedPlan(t *testing.T, ns namespace.Name, id job.ID, state job.State, plan job.PlanRef)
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
	// The person and the token of the audit entries and the records of the cases.
	redactionStoreSubject = "ana"
	redactionStoreToken   = "tok-1"
	// redactionStoreAction is the action of the audit entries of the cases.
	redactionStoreAction = "unit:redact"
)

// redactionStoreUnit returns the unit of the items of the cases.
func redactionStoreUnit() history.Unit {
	return history.Unit{Namespace: redactionStoreNamespace, Tool: "opentofu", ID: "unt-store"}
}

// RunRedactionStore runs the conformance suite of job.RedactionStore against
// the fixtures that newFixture returns. The cases cover the log versions of a
// job: the reserve and the commit of a new version, the retry, the conflict,
// and the redaction of an old, open, current or redacted version.
func RunRedactionStore(t *testing.T, newFixture RedactionStoreFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, f RedactionStoreFixture)
		name string
	}{
		{
			name: "a reserved version is not current and the current log does not change",
			test: testReserveNotCurrent,
		},
		{
			name: "a reserved version that is never committed does not change the current log",
			test: testReserveNeverCommitted,
		},
		{name: "a stale fence reserves no version", test: testReserveStaleFence},
		{name: "a late item key reserves no version", test: testReserveLateKey},
		{name: "reserving for an unknown job is ErrNotFound", test: testReserveUnknownJob},
		{name: "reserving after a version of another job is ErrNotFound", test: testReserveOtherJobVersion},
		{name: "a next ID without the prefix of a log version is ErrInvalid", test: testReserveBadID},
		{name: "reserving after an open version is ErrInProgress", test: testReserveOpen},
		{name: "a proxy log takes no later version", test: testReplaceProxyLog},
		{name: "reserving after a version that the current one replaces writes nothing", test: testReserveRetry},
		{name: "reserving after a version that is not current is ErrConflict", test: testReserveConflict},
		{name: "reserving the same ID twice is ErrConflict", test: testReserveTwice},
		{
			name: "a committed version becomes current and moves the older one to the earlier versions",
			test: testCommitVersion,
		},
		{name: "a stale fence commits nothing", test: testCommitStaleFence},
		{name: "committing for an unknown job is ErrNotFound", test: testCommitUnknownJob},
		{name: "committing a version that is not reserved is ErrTransition", test: testCommitNotReserved},
		{name: "committing a version reserved for another job is ErrTransition", test: testCommitOtherJob},
		{name: "committing another item key than the reserved key is ErrTransition", test: testCommitOtherKey},
		{name: "committing a blob that is not a log blob of the job is ErrInvalid", test: testCommitForeignBlob},
		{name: "committing a chunk with no size or MD5 of its stored bytes is ErrInvalid", test: testCommitNoDigest},
		{name: "committing after another version became current is ErrTransition", test: testCommitLateLog},
		{name: "a second commit returns the current version and writes nothing", test: testCommitVersionTwice},
		{name: "an old version is redacted", test: testRedactOld},
		{name: "a second redaction is ErrRedacted with the stored record", test: testRedactTwice},
		{name: "the current version is ErrLatest", test: testRedactCurrent},
		{name: "a reserved version is ErrItemNotFound", test: testRedactReserved},
		{name: "an open version is ErrInProgress", test: testRedactOpen},
		{name: "a version that the job does not hold is ErrItemNotFound", test: testRedactMissing},
		{name: "a stale fence changes nothing when redacting", test: testRedactFenced},
		{name: "a failed audit write changes nothing when redacting", test: testRedactAuditFails},
		{name: "a plan of an ended job is redacted", test: testRedactPlan},
		{name: "a second redaction of a plan is ErrRedacted with the stored record", test: testRedactPlanTwice},
		{name: "a plan of a job that has not ended is ErrInProgress", test: testRedactPlanRunning},
		{name: "a plan that the namespace does not hold is ErrItemNotFound", test: testRedactPlanMissing},
		{name: "a plan named under another unit is ErrItemNotFound", test: testRedactPlanOtherUnit},
		{name: "a fence of another namespace cannot redact a log version", test: testRedactOtherNamespace},
		{name: "reserving a version with another item key reference is ErrInvalid", test: testReserveBadRef},
		{name: "reserving an ID that an earlier version of the job has is ErrConflict", test: testReserveStoredEarlier},
		{name: "reserving an ID that a version of another job has is ErrConflict", test: testReserveStoredOtherJob},
		{name: "reserving for a job with no step is ErrNotFound", test: testReservePlanOnlyJob},
		{name: "committing for a job with no step is ErrNotFound", test: testCommitPlanOnlyJob},
		{name: "committing a chunk count that Next.Chunks does not name is ErrInvalid", test: testCommitChunkCount},
		{name: "committing an open version is ErrInvalid", test: testCommitOpenNext},
		{name: "committing a redacted version is ErrInvalid", test: testCommitRedactedNext},
		{name: "a stale fence changes nothing when redacting a plan", test: testRedactPlanFenced},
		{name: "a failed audit write changes nothing when redacting a plan", test: testRedactPlanAuditFails},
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

// reserveRequest returns the request that reserves the version next after from
// of the job redactionStoreJob, with a prepared key whose record the store
// writes in its transaction.
func reserveRequest(
	t *testing.T, f namespace.Fence, from string, next job.LogRef, ref secret.ItemRef,
) job.LogVersionReserve {
	t.Helper()

	// The store checks the attempt deadline on its own clock.
	at := time.Now().UTC().Truncate(time.Millisecond)

	key, err := secret.NewPreparedItemKey(secret.ItemKey{
		CreatedAt: at, ShreddedAt: time.Time{}, Ref: ref, ID: next.ItemKey, WrapperID: "builtin-1",
		Blob: secret.ItemKeyBlobInfo{MD5: [16]byte{2}, Size: 1, Version: 1, Attempt: "abcdefghij0123456789"},
	}, at, at.Add(secret.ItemKeyAttemptDeadline))
	if err != nil {
		t.Fatalf("prepare item key of %s: %v", ref, err)
	}

	return job.LogVersionReserve{
		Namespace: f.Namespace, Fence: f, Job: redactionStoreJob, From: from, ID: next.ID, Key: key,
	}
}

// commitRequest returns the request that commits the reserved version next
// after from of the job id, with one confirmed chunk of a log blob of the job.
func commitRequest(f namespace.Fence, id job.ID, from string, next job.LogRef) job.LogVersionCommit {
	return job.LogVersionCommit{
		Namespace: f.Namespace, Fence: f, Job: id, From: from, Next: next,
		Chunks: []job.ChunkRow{{SHA256: "a1", Size: 1, Confirmed: true, BlobKey: "job/" + string(id) + "/log/x"}},
		Stored: []blob.Digest{{Size: 1, MD5: [16]byte{1}}},
	}
}

// reserve reserves the version next after from of the job of the cases, and
// fails the test when the store refuses it.
func reserve(
	t *testing.T, f RedactionStoreFixture, fence namespace.Fence, from string, next job.LogRef,
) job.LogRef {
	t.Helper()

	ref, err := job.LogItem(redactionStoreUnit(), next.ID).KeyRef()
	if err != nil {
		t.Fatalf("key ref of %s: %v", next.ID, err)
	}

	got, err := f.ReserveLogVersion(t.Context(), reserveRequest(t, fence, from, next, ref))
	if err != nil {
		t.Fatalf("ReserveLogVersion of %s = %v", next.ID, err)
	}

	return got
}

// commit commits the reserved version next after from of the job of the cases,
// and fails the test when the store refuses it.
func commit(t *testing.T, f RedactionStoreFixture, fence namespace.Fence, from string, next job.LogRef) {
	t.Helper()

	if _, err := f.CommitLogVersion(t.Context(), commitRequest(fence, redactionStoreJob, from, next)); err != nil {
		t.Fatalf("CommitLogVersion of %s = %v", next.ID, err)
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

// assertNotNamed checks that the job read does not show the version id: it is
// not the current version and not an earlier version.
func assertNotNamed(t *testing.T, f RedactionStoreFixture, id string) {
	t.Helper()

	j := f.Job(t, redactionStoreJob)
	if v := job.LogVersionOf(&j, id); v != nil {
		t.Errorf("LogVersionOf(%s) = %+v, want nil: the version is only reserved", id, v)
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

// testReserveNotCurrent checks the reserve of a version after a job with one
// closed version: the key record exists, the version is not named by the job,
// and the current log did not change.
func testReserveNotCurrent(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, ref := nextVersion(t, versionTwo, versionOne)

	got := reserve(t, f, fence, versionOne, next)
	if got.ID != versionTwo || got.Replaces != versionOne || got.ItemKey != next.ItemKey {
		t.Errorf("reserved version = %+v, want jlv-2 that replaces jlv-1 with its item key", got)
	}

	assertCurrent(t, f, versionOne)
	assertNotNamed(t, f, versionTwo)

	if _, keyErr := f.GetItemKey(t.Context(), ref); keyErr != nil {
		t.Errorf("item key of jlv-2 = %v, want the key stored with the reserve", keyErr)
	}

	if earlier := f.Job(t, redactionStoreJob).Phases[0].Steps[0].Earlier; len(earlier) != 0 {
		t.Errorf("earlier versions after a reserve = %+v, want none", earlier)
	}
}

// testReserveNeverCommitted checks that a reserved version that no commit
// follows is not current and does not change the current log, also when a
// second version is reserved after it.
func testReserveNeverCommitted(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	first, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, first)

	second, _ := nextVersion(t, versionThree, versionOne)
	reserve(t, f, fence, versionOne, second)

	assertCurrent(t, f, versionOne)
	assertNotNamed(t, f, versionTwo)
	assertNotNamed(t, f, versionThree)

	j := f.Job(t, redactionStoreJob)
	if cur := j.Phases[0].Steps[0].Log; cur == nil || cur.ReplacedBy != "" || !cur.RedactedAt.IsZero() {
		t.Errorf("current log after two reserves = %+v, want the version jlv-1 as seeded", cur)
	}

	if earlier := j.Phases[0].Steps[0].Earlier; len(earlier) != 0 {
		t.Errorf("earlier versions after two reserves = %+v, want none", earlier)
	}

	r := reservedRedaction(t, f, versionTwo)

	_, err := f.RedactItem(t.Context(), r, nil, redactionStoreEntry(r.Item), fence)
	if !errors.Is(err, history.ErrItemNotFound) {
		t.Errorf("RedactItem of a reserved version = %v, want history.ErrItemNotFound", err)
	}
}

// testReserveStaleFence checks that a stale fence reserves no version and no
// key.
func testReserveStaleFence(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, ref := nextVersion(t, versionTwo, versionOne)
	req := reserveRequest(t, staleRedactionFence(fence), versionOne, next, ref)

	_, err := f.ReserveLogVersion(t.Context(), req)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("ReserveLogVersion with a stale fence = %v, want ErrFenced", err)
	}

	assertCurrent(t, f, versionOne)
	assertNoItemKey(t, f, versionTwo)
}

// testReserveLateKey checks that a prepared key whose deadline passed reserves no
// version and no key.
func testReserveLateKey(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, ref := nextVersion(t, versionTwo, versionOne)
	req := reserveRequest(t, fence, versionOne, next, ref)
	req.Key = lateKey(t, ref)

	_, err := f.ReserveLogVersion(t.Context(), req)
	if !errors.Is(err, secret.ErrItemKeyAttemptExpired) {
		t.Fatalf("ReserveLogVersion with a late key = %v, want ErrItemKeyAttemptExpired", err)
	}

	assertCurrent(t, f, versionOne)
	assertNoItemKey(t, f, versionTwo)
}

// testReserveUnknownJob checks that a job that the namespace does not hold is
// ErrNotFound.
func testReserveUnknownJob(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	next, ref := nextVersion(t, versionTwo, versionOne)

	req := reserveRequest(t, fence, versionOne, next, ref)
	req.Job = "job-missing"

	_, err := f.ReserveLogVersion(t.Context(), req)
	if !errors.Is(err, job.ErrNotFound) {
		t.Errorf("ReserveLogVersion of an unknown job = %v, want ErrNotFound", err)
	}
}

// testReserveOtherJobVersion checks that the From of a version of another job
// is ErrNotFound, and the version of the job named is not changed.
func testReserveOtherJobVersion(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})
	f.SeedJob(t, redactionStoreNamespace, redactionStoreOther, []job.LogRef{closedVersion("jlv-9", "")})

	next, ref := nextVersion(t, versionTwo, "jlv-9")

	_, err := f.ReserveLogVersion(t.Context(), reserveRequest(t, fence, "jlv-9", next, ref))
	if !errors.Is(err, job.ErrNotFound) {
		t.Errorf("ReserveLogVersion with a version of another job = %v, want ErrNotFound", err)
	}

	assertCurrent(t, f, versionOne)
	assertNoItemKey(t, f, versionTwo)
}

// testReserveBadID checks that a next ID without the prefix of a log version
// is ErrInvalid and writes no key.
func testReserveBadID(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, ref := nextVersion(t, versionTwo, versionOne)
	next.ID = "other-2"

	_, err := f.ReserveLogVersion(t.Context(), reserveRequest(t, fence, versionOne, next, ref))
	if !errors.Is(err, job.ErrInvalid) {
		t.Errorf("ReserveLogVersion with an ID without the prefix = %v, want ErrInvalid", err)
	}

	assertCurrent(t, f, versionOne)
	assertNoItemKey(t, f, versionTwo)
}

// testReserveOpen checks that an open version cannot be replaced.
func testReserveOpen(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{openVersion(versionOne, "")})

	next, ref := nextVersion(t, versionTwo, versionOne)

	_, err := f.ReserveLogVersion(t.Context(), reserveRequest(t, fence, versionOne, next, ref))
	if !errors.Is(err, history.ErrInProgress) {
		t.Errorf("ReserveLogVersion of an open version = %v, want history.ErrInProgress", err)
	}

	assertNoItemKey(t, f, versionTwo)
}

// SeededProxyLog returns the proxy log of the cases, with the log version
// version.
func SeededProxyLog(version job.LogRef) job.ProxyLog {
	return job.ProxyLog{
		Token: 1, Owner: "runner-1", Session: sessionOne, RulesDigest: proxyDigest, OpenedAt: version.CreatedAt,
		EndedAt: version.ClosedAt, EndedPhase: false, Counts: proxyrecord.RecordCounts{Allowed: 1, Refused: 0},
		Log: &version, Mark: nil,
	}
}

// testReplaceProxyLog checks that the reserve and the commit of a version after
// a proxy log are ErrInvalid. The server writes a proxy log from checked
// fields, so nobody replaces its text.
func testReplaceProxyLog(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedProxyLog(t, redactionStoreNamespace, redactionStoreJob, closedVersion(versionOne, ""))

	next, ref := nextVersion(t, versionTwo, versionOne)

	_, err := f.ReserveLogVersion(t.Context(), reserveRequest(t, fence, versionOne, next, ref))
	if !errors.Is(err, job.ErrInvalid) {
		t.Errorf("ReserveLogVersion after a proxy log = %v, want job.ErrInvalid", err)
	}

	_, err = f.CommitLogVersion(t.Context(), commitRequest(fence, redactionStoreJob, versionOne, next))
	if !errors.Is(err, job.ErrInvalid) {
		t.Errorf("CommitLogVersion after a proxy log = %v, want job.ErrInvalid", err)
	}

	assertNoItemKey(t, f, versionTwo)

	if l := f.Job(t, redactionStoreJob).Phases[0].ProxyLogs; len(l) != 1 || l[0].Log == nil ||
		l[0].Log.ID != versionOne {
		t.Errorf("proxy logs = %+v, want the version %s alone", l, versionOne)
	}
}

// testReserveRetry checks that a reserve after a version that its current
// version replaces returns the current version and writes nothing.
func testReserveRetry(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, next)

	commit(t, f, fence, versionOne, next)

	again, againRef := nextVersion(t, versionThree, versionOne)

	got, err := f.ReserveLogVersion(
		t.Context(),
		reserveRequest(t, fence, versionOne, again, againRef),
	)
	if err != nil {
		t.Fatalf("retry of ReserveLogVersion = %v, want the current version and no error", err)
	}

	if got.ID != versionTwo {
		t.Errorf("retry answers %s, want the current version jlv-2", got.ID)
	}

	assertCurrent(t, f, versionTwo)
	assertNoItemKey(t, f, versionThree)
}

// testReserveConflict checks that a From that the current version does not
// replace is ErrConflict. The chain is jlv-1, then jlv-2, then jlv-3.
func testReserveConflict(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	second, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, second)

	commit(t, f, fence, versionOne, second)

	third, _ := nextVersion(t, versionThree, versionTwo)
	reserve(t, f, fence, versionTwo, third)

	commit(t, f, fence, versionTwo, third)

	late, lateRef := nextVersion(t, versionFour, versionOne)

	_, err := f.ReserveLogVersion(t.Context(), reserveRequest(t, fence, versionOne, late, lateRef))
	if !errors.Is(err, job.ErrConflict) {
		t.Errorf("ReserveLogVersion after jlv-1 when jlv-3 is current = %v, want ErrConflict", err)
	}

	assertCurrent(t, f, versionThree)
	assertNoItemKey(t, f, versionFour)
}

// testReserveTwice checks that the ID of a version that is reserved already is
// ErrConflict.
func testReserveTwice(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, ref := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, next)

	_, err := f.ReserveLogVersion(t.Context(), reserveRequest(t, fence, versionOne, next, ref))
	if !errors.Is(err, job.ErrConflict) {
		t.Errorf("second ReserveLogVersion of jlv-2 = %v, want ErrConflict", err)
	}

	assertCurrent(t, f, versionOne)
}

// testReserveBadRef checks that a Ref that does not name the version p.ID of the
// unit of the job is ErrInvalid, and no key is written.
func testReserveBadRef(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, _ := nextVersion(t, versionTwo, versionOne)
	_, otherVersion := nextVersion(t, versionThree, versionOne)

	otherUnit := redactionStoreUnit()
	otherUnit.ID = "unt-other"

	otherUnitRef, err := job.LogItem(otherUnit, versionTwo).KeyRef()
	if err != nil {
		t.Fatalf("key ref: %v", err)
	}

	for name, ref := range map[string]secret.ItemRef{"another version": otherVersion, "another unit": otherUnitRef} {
		req := reserveRequest(t, fence, versionOne, next, ref)

		if _, reserveErr := f.ReserveLogVersion(t.Context(), req); !errors.Is(reserveErr, job.ErrInvalid) {
			t.Errorf("ReserveLogVersion with the reference of %s = %v, want ErrInvalid", name, reserveErr)
		}

		if _, keyErr := f.GetItemKey(t.Context(), ref); !errors.Is(keyErr, secret.ErrKeyNotFound) {
			t.Errorf("item key of the reference of %s: err = %v, want ErrKeyNotFound", name, keyErr)
		}
	}

	assertCurrent(t, f, versionOne)
	assertNoItemKey(t, f, versionTwo)
}

// testReserveStoredEarlier checks that the ID of an earlier version of the job is
// ErrConflict, and its key stays.
func testReserveStoredEarlier(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	seedTwoVersions(t, f)

	next, ref := nextVersion(t, versionOne, versionTwo)

	_, err := f.ReserveLogVersion(t.Context(), reserveRequest(t, fence, versionTwo, next, ref))
	if !errors.Is(err, job.ErrConflict) {
		t.Errorf("ReserveLogVersion with the ID of an earlier version = %v, want ErrConflict", err)
	}

	assertCurrent(t, f, versionTwo)

	if k, keyErr := f.GetItemKey(t.Context(), ref); keyErr != nil || k.ID == next.ItemKey {
		t.Errorf("item key of jlv-1 = %+v, %v, want the key of the seed", k, keyErr)
	}
}

// testReserveStoredOtherJob checks that the ID of a version of another job is
// ErrConflict, and the key of that version stays.
func testReserveStoredOtherJob(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})
	f.SeedJob(t, redactionStoreNamespace, redactionStoreOther, []job.LogRef{closedVersion("jlv-9", "")})

	next, ref := nextVersion(t, "jlv-9", versionOne)

	_, err := f.ReserveLogVersion(t.Context(), reserveRequest(t, fence, versionOne, next, ref))
	if !errors.Is(err, job.ErrConflict) {
		t.Errorf("ReserveLogVersion with the ID of a version of another job = %v, want ErrConflict", err)
	}

	assertCurrent(t, f, versionOne)

	if k, keyErr := f.GetItemKey(t.Context(), ref); keyErr != nil || k.ID == next.ItemKey {
		t.Errorf("item key of jlv-9 = %+v, %v, want the key of the seed", k, keyErr)
	}
}

// testReservePlanOnlyJob checks that a job with no step, which holds no version
// of a log, is ErrNotFound and writes no key.
func testReservePlanOnlyJob(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedPlan(t, redactionStoreNamespace, redactionStoreJob, job.StateSucceeded, storedPlan())

	next, ref := nextVersion(t, versionTwo, versionOne)

	_, err := f.ReserveLogVersion(t.Context(), reserveRequest(t, fence, versionOne, next, ref))
	if !errors.Is(err, job.ErrNotFound) {
		t.Errorf("ReserveLogVersion for a job with no step = %v, want ErrNotFound", err)
	}

	assertNoItemKey(t, f, versionTwo)
	assertPlanKept(t, f)
}

// testCommitPlanOnlyJob checks that a commit for a job with no step is
// ErrNotFound.
func testCommitPlanOnlyJob(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedPlan(t, redactionStoreNamespace, redactionStoreJob, job.StateSucceeded, storedPlan())

	next, _ := nextVersion(t, versionTwo, versionOne)

	_, err := f.CommitLogVersion(t.Context(), commitRequest(fence, redactionStoreJob, versionOne, next))
	if !errors.Is(err, job.ErrNotFound) {
		t.Errorf("CommitLogVersion for a job with no step = %v, want ErrNotFound", err)
	}

	assertPlanKept(t, f)
}

// testCommitChunkCount checks that a chunk row count that is not Next.Chunks is
// ErrInvalid, for fewer rows and for more rows, and nothing is committed.
func testCommitChunkCount(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, next)

	fewer := commitRequest(fence, redactionStoreJob, versionOne, next)
	fewer.Chunks = nil

	more := commitRequest(fence, redactionStoreJob, versionOne, next)
	more.Chunks = append(more.Chunks, more.Chunks[0])

	if _, err := f.CommitLogVersion(t.Context(), fewer); !errors.Is(err, job.ErrInvalid) {
		t.Errorf("CommitLogVersion with no rows for one chunk = %v, want ErrInvalid", err)
	}

	if _, err := f.CommitLogVersion(t.Context(), more); !errors.Is(err, job.ErrInvalid) {
		t.Errorf("CommitLogVersion with two rows for one chunk = %v, want ErrInvalid", err)
	}

	assertCurrent(t, f, versionOne)
	assertNotNamed(t, f, versionTwo)
}

// testCommitNoDigest checks that a commit that does not name the size and the
// MD5 of the stored bytes of each chunk is ErrInvalid, and nothing is committed.
// A backup finds such a chunk damaged.
func testCommitNoDigest(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, next)

	for name, stored := range map[string][]blob.Digest{
		"no entry":    nil,
		"two entries": {{Size: 1, MD5: [16]byte{1}}, {Size: 1, MD5: [16]byte{1}}},
		"no size":     {{Size: 0, MD5: [16]byte{1}}},
		"no MD5":      {{Size: 1, MD5: [16]byte{}}},
	} {
		req := commitRequest(fence, redactionStoreJob, versionOne, next)
		req.Stored = stored

		if _, err := f.CommitLogVersion(t.Context(), req); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("CommitLogVersion with %s for the stored bytes = %v, want ErrInvalid", name, err)
		}
	}

	assertCurrent(t, f, versionOne)
	assertNotNamed(t, f, versionTwo)
}

// testCommitOpenNext checks that a version with no close time is ErrInvalid.
func testCommitOpenNext(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, next)

	next.ClosedAt = time.Time{}

	_, err := f.CommitLogVersion(t.Context(), commitRequest(fence, redactionStoreJob, versionOne, next))
	if !errors.Is(err, job.ErrInvalid) {
		t.Errorf("CommitLogVersion of an open version = %v, want ErrInvalid", err)
	}

	assertCurrent(t, f, versionOne)
	assertNotNamed(t, f, versionTwo)
}

// testCommitRedactedNext checks that a version with a redaction time is
// ErrInvalid.
func testCommitRedactedNext(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, next)

	next.RedactedAt = time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC)

	_, err := f.CommitLogVersion(t.Context(), commitRequest(fence, redactionStoreJob, versionOne, next))
	if !errors.Is(err, job.ErrInvalid) {
		t.Errorf("CommitLogVersion of a redacted version = %v, want ErrInvalid", err)
	}

	assertCurrent(t, f, versionOne)
	assertNotNamed(t, f, versionTwo)
}

// testRedactOtherNamespace checks that a fence of the namespace acme cannot
// redact a log version of the namespace beta, also when the item names the unit
// of acme: the result is history.ErrItemNotFound and the key of beta stays.
func testRedactOtherNamespace(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)

	beta := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC), Name: "beta",
		PrimaryInstallation: "local", FailoverVersion: redactionStoreFenceVersion,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := f.CreateNamespace(t.Context(), beta); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	f.SeedJob(t, "beta", redactionStoreOther,
		[]job.LogRef{closedVersion(versionOne, ""), closedVersion(versionTwo, versionOne)})

	betaUnit := redactionStoreUnit()
	betaUnit.Namespace = "beta"

	betaItem := job.LogItem(betaUnit, versionOne)
	r := redactionOfItem(t, f, betaItem, "a token in the log")
	r.Item = job.LogItem(redactionStoreUnit(), versionOne)

	_, err := f.RedactItem(t.Context(), r, nil, redactionStoreEntry(r.Item), fence)
	if !errors.Is(err, history.ErrItemNotFound) {
		t.Errorf("RedactItem of a version of another namespace = %v, want history.ErrItemNotFound", err)
	}

	if _, keyErr := itemKeyOfItem(t, f, betaItem); keyErr != nil {
		t.Errorf("item key of the other namespace = %v, want the key kept", keyErr)
	}

	assertNoAuditEntries(t, f)
}

// testCommitVersion checks the commit of a reserved version: it becomes current
// and the older version moves to the earlier versions.
func testCommitVersion(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, next)

	got, err := f.CommitLogVersion(t.Context(), commitRequest(fence, redactionStoreJob, versionOne, next))
	if err != nil {
		t.Fatalf("CommitLogVersion = %v", err)
	}

	if got.ID != versionTwo || got.Replaces != versionOne || got.ItemKey != next.ItemKey {
		t.Errorf("committed version = %+v, want jlv-2 that replaces jlv-1 with its item key", got)
	}

	assertCurrent(t, f, versionTwo)

	j := f.Job(t, redactionStoreJob)
	if v := job.LogVersionOf(&j, versionOne); v == nil {
		t.Error("LogVersionOf(jlv-1) = nil, want the earlier version")
	}
}

// testCommitStaleFence checks that a stale fence commits nothing.
func testCommitStaleFence(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, next)

	_, err := f.CommitLogVersion(t.Context(),
		commitRequest(staleRedactionFence(fence), redactionStoreJob, versionOne, next))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("CommitLogVersion with a stale fence = %v, want ErrFenced", err)
	}

	assertCurrent(t, f, versionOne)
	assertNotNamed(t, f, versionTwo)
}

// testCommitUnknownJob checks that a job that the namespace does not hold is
// ErrNotFound.
func testCommitUnknownJob(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	next, _ := nextVersion(t, versionTwo, versionOne)

	_, err := f.CommitLogVersion(t.Context(), commitRequest(fence, "job-missing", versionOne, next))
	if !errors.Is(err, job.ErrNotFound) {
		t.Errorf("CommitLogVersion of an unknown job = %v, want ErrNotFound", err)
	}
}

// testCommitNotReserved checks that a version that no reserve made is
// ErrTransition.
func testCommitNotReserved(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, _ := nextVersion(t, versionTwo, versionOne)

	_, err := f.CommitLogVersion(t.Context(), commitRequest(fence, redactionStoreJob, versionOne, next))
	if !errors.Is(err, job.ErrTransition) {
		t.Errorf("CommitLogVersion of a version that is not reserved = %v, want ErrTransition", err)
	}

	assertCurrent(t, f, versionOne)
	assertNotNamed(t, f, versionTwo)
}

// testCommitOtherJob checks that a version that a reserve made for one job is
// ErrTransition for another job of the namespace.
func testCommitOtherJob(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})
	f.SeedJob(t, redactionStoreNamespace, redactionStoreOther, []job.LogRef{closedVersion("jlv-9", "")})

	next, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, next)

	other := next
	other.Replaces = "jlv-9"

	_, err := f.CommitLogVersion(t.Context(), commitRequest(fence, redactionStoreOther, "jlv-9", other))
	if !errors.Is(err, job.ErrTransition) {
		t.Errorf("CommitLogVersion for the job that did not reserve = %v, want ErrTransition", err)
	}

	assertCurrent(t, f, versionOne)

	otherJob := f.Job(t, redactionStoreOther)
	if cur := otherJob.Phases[0].Steps[0].Log; cur == nil || cur.ID != "jlv-9" {
		t.Errorf("current version of the other job = %+v, want jlv-9", cur)
	}
}

// testCommitOtherKey checks that a version that names another item key than the
// reserved key is ErrTransition.
func testCommitOtherKey(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, next)

	other := next
	other.ItemKey = secret.NewItemKeyID()

	_, err := f.CommitLogVersion(t.Context(), commitRequest(fence, redactionStoreJob, versionOne, other))
	if !errors.Is(err, job.ErrTransition) {
		t.Errorf("CommitLogVersion with another item key = %v, want ErrTransition", err)
	}

	assertCurrent(t, f, versionOne)
}

// testCommitForeignBlob checks that a chunk row that names a blob of another
// job is ErrInvalid, and nothing is committed.
func testCommitForeignBlob(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, next)

	req := commitRequest(fence, redactionStoreJob, versionOne, next)
	req.Chunks[0].BlobKey = "job/" + string(redactionStoreOther) + "/log/x"

	if _, err := f.CommitLogVersion(t.Context(), req); !errors.Is(err, job.ErrInvalid) {
		t.Errorf("CommitLogVersion with a blob of another job = %v, want ErrInvalid", err)
	}

	assertCurrent(t, f, versionOne)
	assertNotNamed(t, f, versionTwo)
}

// testCommitLateLog checks that a commit after another version became current
// is ErrTransition. Two versions are reserved after jlv-1, and the commit of
// the second one comes after the commit of the first one.
func testCommitLateLog(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	first, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, first)

	second, _ := nextVersion(t, versionThree, versionOne)
	reserve(t, f, fence, versionOne, second)

	commit(t, f, fence, versionOne, first)

	_, err := f.CommitLogVersion(t.Context(), commitRequest(fence, redactionStoreJob, versionOne, second))
	if !errors.Is(err, job.ErrTransition) {
		t.Errorf("CommitLogVersion of jlv-3 after jlv-2 = %v, want ErrTransition", err)
	}

	assertCurrent(t, f, versionTwo)
	assertNotNamed(t, f, versionThree)
}

// testCommitVersionTwice checks that a second commit of the current version returns it
// and writes nothing.
func testCommitVersionTwice(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, _ := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, next)

	commit(t, f, fence, versionOne, next)

	got, err := f.CommitLogVersion(t.Context(), commitRequest(fence, redactionStoreJob, versionOne, next))
	if err != nil || got.ID != versionTwo {
		t.Errorf("second CommitLogVersion = %+v, %v, want jlv-2 and no error", got, err)
	}

	assertCurrent(t, f, versionTwo)

	if earlier := f.Job(t, redactionStoreJob).Phases[0].Steps[0].Earlier; len(earlier) != 1 {
		t.Errorf("earlier versions after two commits = %d, want 1", len(earlier))
	}
}

// redactionStoreEntry returns the audit entry of a redaction of the version of
// item by the person ana.
func redactionStoreEntry(item history.ItemRef) audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: item.Unit.Namespace, Subject: redactionStoreSubject, IDPSubject: "",
		TokenID: redactionStoreToken,
		Action:  redactionStoreAction, Object: item.Unit.Tool + ":" + item.Unit.Namespace.String() + "/" + item.Unit.ID,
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

	return item, redactionOfItem(t, f, item, "a token in the log")
}

// redactionOfItem returns a valid redaction of item with the reason, which names
// the item key that the store holds for item.
func redactionOfItem(t *testing.T, f RedactionStoreFixture, item history.ItemRef, reason string) history.Redaction {
	t.Helper()

	k, err := itemKeyOfItem(t, f, item)
	if err != nil {
		t.Fatalf("item key of %s: %v", item.Item, err)
	}

	return history.Redaction{
		At: time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC), Item: item, ID: history.NewRedactionID(),
		By:     history.Actor{Subject: redactionStoreSubject, TokenID: redactionStoreToken, JobID: ""},
		Reason: reason,
		Cause:  history.CauseRequest, ItemKey: k.ID, AuditHash: "", Blobs: nil, KeyBlobs: nil, Targets: nil,
	}
}

// reservedRedaction returns a valid redaction of the reserved version id, which
// names the reserved item key.
func reservedRedaction(t *testing.T, f RedactionStoreFixture, id string) history.Redaction {
	t.Helper()

	item := job.LogItem(redactionStoreUnit(), id)

	k, err := itemKeyOfItem(t, f, item)
	if err != nil {
		t.Fatalf("item key of %s: %v", id, err)
	}

	return history.Redaction{
		At: time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC), Item: item, ID: history.NewRedactionID(),
		By:     history.Actor{Subject: redactionStoreSubject, TokenID: redactionStoreToken, JobID: ""},
		Reason: "a token in the log",
		Cause:  history.CauseRequest, ItemKey: k.ID, AuditHash: "", Blobs: nil, KeyBlobs: nil, Targets: nil,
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

// testRedactReserved checks that a reserved version, which no commit made
// current, is history.ErrItemNotFound and its key stays.
func testRedactReserved(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedJob(t, redactionStoreNamespace, redactionStoreJob, []job.LogRef{closedVersion(versionOne, "")})

	next, ref := nextVersion(t, versionTwo, versionOne)
	reserve(t, f, fence, versionOne, next)

	r := reservedRedaction(t, f, versionTwo)

	_, err := f.RedactItem(t.Context(), r, nil, redactionStoreEntry(r.Item), fence)
	if !errors.Is(err, history.ErrItemNotFound) {
		t.Errorf("RedactItem of a reserved version = %v, want history.ErrItemNotFound", err)
	}

	if _, keyErr := f.GetItemKey(t.Context(), ref); keyErr != nil {
		t.Errorf("item key of the reserved version = %v, want the key kept", keyErr)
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

// planOne is the ID of the plan of the plan cases.
const planOne = "pln-1"

// planPartStoredSize is the size of the sealed bytes of each part of the plan of
// the cases.
const planPartStoredSize = 2

// storedPlan returns the plan planOne with both of its parts, not redacted. Its
// item key ID is new.
func storedPlan() job.PlanRef {
	at := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)

	return job.PlanRef{
		ID: planOne, ItemKey: secret.NewItemKeyID(), StateVersion: "sv-1",
		Parts: []job.PlanPart{
			{
				Kind: job.OutputPlanDisplay, Size: 1, SHA256: "a1", Secret: false, StoredSize: planPartStoredSize,
				StoredMD5: "00000000000000000000000000000000",
			},
			{
				Kind: job.OutputPlanApply, Size: 1, SHA256: "b2", Secret: true, StoredSize: planPartStoredSize,
				StoredMD5: "00000000000000000000000000000000",
			},
		},
		CreatedAt: at, ExpiresAt: history.ExpiresAt(at, history.DefaultRetention), RedactedAt: time.Time{},
	}
}

// planRedactionRecord returns the item of the plan planOne and a valid
// redaction of it, which names its item key.
func planRedactionRecord(t *testing.T, f RedactionStoreFixture) (history.ItemRef, history.Redaction) {
	t.Helper()

	item := job.PlanItem(redactionStoreUnit(), planOne)

	return item, redactionOfItem(t, f, item, "a secret in the plan")
}

// assertPlanKept checks that the plan planOne is as the seed made it: its key is
// not shredded, and neither the plan of the job nor the plan row has a
// redaction time.
func assertPlanKept(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	item := job.PlanItem(redactionStoreUnit(), planOne)

	if _, keyErr := itemKeyOfItem(t, f, item); keyErr != nil {
		t.Errorf("item key of %s = %v, want the key kept", planOne, keyErr)
	}

	j := f.Job(t, redactionStoreJob)
	if p := j.Phases[0].Plan; p == nil || !p.RedactedAt.IsZero() {
		t.Errorf("plan of the job = %+v, want the plan %s that is not redacted", p, planOne)
	}

	if row := f.PlanRecord(t, redactionStoreNamespace, planOne); !row.RedactedAt.IsZero() {
		t.Errorf("plan row = %+v, want a plan that is not redacted", row)
	}
}

// assertPlanRedacted checks that the plan planOne is redacted with the record
// r: its key is shredded, and the plan of the job and the plan row hold the
// time of r.
func assertPlanRedacted(t *testing.T, f RedactionStoreFixture, r *history.Redaction) {
	t.Helper()

	if _, keyErr := itemKeyOfItem(t, f, r.Item); !errors.Is(keyErr, secret.ErrShredded) {
		t.Errorf("item key after the redaction = %v, want ErrShredded", keyErr)
	}

	j := f.Job(t, redactionStoreJob)
	if p := j.Phases[0].Plan; p == nil || !p.RedactedAt.Equal(r.At) {
		t.Errorf("plan of the job = %+v, want the redaction time %v", p, r.At)
	}

	if row := f.PlanRecord(t, redactionStoreNamespace, planOne); !row.RedactedAt.Equal(r.At) {
		t.Errorf("plan row = %+v, want the redaction time %v", row, r.At)
	}
}

// assertNoAuditEntries checks that the audit log of the namespace is empty.
func assertNoAuditEntries(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	if entries, err := f.AuditEntries(t.Context(), redactionStoreNamespace); err != nil || len(entries) != 0 {
		t.Errorf("audit entries = %d, %v, want none", len(entries), err)
	}
}

// testRedactPlan checks that the plan of an ended job is redacted once: its key
// is shredded, the plan of the job and the plan row hold the redaction time, the
// record is stored, and one audit entry is written.
func testRedactPlan(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedPlan(t, redactionStoreNamespace, redactionStoreJob, job.StateSucceeded, storedPlan())

	item, r := planRedactionRecord(t, f)

	stored, err := f.RedactItem(t.Context(), r, []string{"dir:/backups"}, redactionStoreEntry(item), fence)
	if err != nil {
		t.Fatalf("RedactItem of a plan = %v", err)
	}

	if stored.ID != r.ID || stored.AuditHash == "" || len(stored.Targets) != 2 {
		t.Errorf("stored record = %+v, want ID %s, an audit hash and two targets", stored, r.ID)
	}

	assertPlanRedacted(t, f, &r)

	entries, err := f.AuditEntries(t.Context(), redactionStoreNamespace)
	if err != nil || len(entries) != 1 || entries[0].Action != redactionStoreAction ||
		entries[0].Hash != stored.AuditHash {
		t.Errorf("audit entries = %+v, %v, want one %s entry with the hash %q", entries, err, redactionStoreAction,
			stored.AuditHash)
	}
}

// testRedactPlanTwice checks that a second redaction of the same plan answers
// ErrRedacted with the stored record, and writes no second entry.
func testRedactPlanTwice(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedPlan(t, redactionStoreNamespace, redactionStoreJob, job.StateSucceeded, storedPlan())

	item, r := planRedactionRecord(t, f)

	first, err := f.RedactItem(t.Context(), r, nil, redactionStoreEntry(item), fence)
	if err != nil {
		t.Fatalf("first RedactItem of a plan = %v", err)
	}

	again := r
	again.ID = history.NewRedactionID()

	got, err := f.RedactItem(t.Context(), again, nil, redactionStoreEntry(item), fence)
	if !errors.Is(err, history.ErrRedacted) || got.ID != first.ID {
		t.Errorf("second RedactItem of a plan = %+v, %v, want ErrRedacted with %s", got, err, first.ID)
	}

	entries, err := f.AuditEntries(t.Context(), redactionStoreNamespace)
	if err != nil || len(entries) != 1 {
		t.Errorf("audit entries after the second redaction = %d, %v, want 1", len(entries), err)
	}
}

// testRedactPlanRunning checks that the plan of a job that has not ended is
// refused, with nothing changed.
func testRedactPlanRunning(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedPlan(t, redactionStoreNamespace, redactionStoreJob, job.StateRunning, storedPlan())

	item, r := planRedactionRecord(t, f)

	_, err := f.RedactItem(t.Context(), r, nil, redactionStoreEntry(item), fence)
	if !errors.Is(err, history.ErrInProgress) {
		t.Errorf("RedactItem of the plan of a running job = %v, want history.ErrInProgress", err)
	}

	assertPlanKept(t, f)
	assertNoAuditEntries(t, f)
}

// testRedactPlanMissing checks that a plan that the namespace does not hold is
// history.ErrItemNotFound, and the plan that it holds is not changed.
func testRedactPlanMissing(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedPlan(t, redactionStoreNamespace, redactionStoreJob, job.StateSucceeded, storedPlan())

	_, r := planRedactionRecord(t, f)
	missing := job.PlanItem(redactionStoreUnit(), "pln-9")
	r.Item = missing

	if _, err := f.RedactItem(t.Context(), r, nil, redactionStoreEntry(missing), fence); !errors.Is(err,
		history.ErrItemNotFound) {
		t.Errorf("RedactItem of a missing plan = %v, want history.ErrItemNotFound", err)
	}

	assertPlanKept(t, f)
	assertNoAuditEntries(t, f)
}

// testRedactPlanOtherUnit checks that the ID of a plan that the namespace holds
// is history.ErrItemNotFound when the item names another unit than the unit of
// the job of the plan, and the plan is not changed.
func testRedactPlanOtherUnit(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedPlan(t, redactionStoreNamespace, redactionStoreJob, job.StateSucceeded, storedPlan())

	_, r := planRedactionRecord(t, f)

	other := redactionStoreUnit()
	other.ID = "unt-other"
	r.Item = job.PlanItem(other, planOne)

	if _, err := f.RedactItem(t.Context(), r, nil, redactionStoreEntry(r.Item), fence); !errors.Is(err,
		history.ErrItemNotFound) {
		t.Errorf("RedactItem of a plan under another unit = %v, want history.ErrItemNotFound", err)
	}

	assertPlanKept(t, f)
	assertNoAuditEntries(t, f)
}

// testRedactPlanFenced checks that a stale fence writes nothing.
func testRedactPlanFenced(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedPlan(t, redactionStoreNamespace, redactionStoreJob, job.StateSucceeded, storedPlan())

	item, r := planRedactionRecord(t, f)

	_, err := f.RedactItem(t.Context(), r, nil, redactionStoreEntry(item), staleRedactionFence(fence))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("RedactItem of a plan with a stale fence = %v, want ErrFenced", err)
	}

	assertPlanKept(t, f)
	assertNoAuditEntries(t, f)
}

// testRedactPlanAuditFails checks that an invalid audit entry changes nothing.
func testRedactPlanAuditFails(t *testing.T, f RedactionStoreFixture) {
	t.Helper()

	fence := redactionStoreFence(t, f)
	f.SeedPlan(t, redactionStoreNamespace, redactionStoreJob, job.StateSucceeded, storedPlan())

	item, r := planRedactionRecord(t, f)

	e := redactionStoreEntry(item)
	e.Action = ""

	if _, err := f.RedactItem(t.Context(), r, nil, e, fence); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Errorf("RedactItem of a plan with an invalid entry = %v, want audit.ErrInvalidEntry", err)
	}

	assertPlanKept(t, f)
	assertNoAuditEntries(t, f)
}
