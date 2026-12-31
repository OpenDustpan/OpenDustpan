// Package jobexpirytest holds the conformance suite of jobexpiry.Store.
package jobexpirytest

import (
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/jobexpiry"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// Fixture is a store that finds the expired plans and log versions,
// and the seeds of jobtest.RedactionStoreFixture.
type Fixture interface {
	jobtest.RedactionStoreFixture
	jobexpiry.Store
	// EndJob gives the job id of SeedJob the state job.StateFailed.
	EndJob(t *testing.T, id job.ID)
}

// Factory returns a fresh, empty fixture for one subtest.
type Factory func(t *testing.T) Fixture

// Run runs the conformance suite of jobexpiry.Store against the
// fixtures that newFixture returns.
func Run(t *testing.T, newFixture Factory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, f Fixture)
		name string
	}{
		{name: "a plan of an ended job is listed from the end of its period", test: testExpiredPlan},
		{name: "a plan of a job that has not ended is not listed", test: testExpiredPlanRunning},
		{name: "a redacted plan is not listed", test: testExpiredPlanRedacted},
		{name: "log versions are listed in the order of their end, in pages", test: testExpiredLogs},
		{name: "a job proxy log is listed until its redaction", test: testExpiredProxyLog},
		{name: "a redacted log version is not listed", test: testExpiredLogRedacted},
		{name: "an open log version of an ended job is listed until its redaction", test: testExpiredLogOpen},
		{name: "a new version is listed only after its commit", test: testExpiredLogReserved},
		{name: "a query that is not valid is ErrInvalid", test: testExpiredInvalid},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.test(t, newFixture(t))
		})
	}
}

// RunBackup proves that a backup keeps the end of each retention period: after
// restore, which exports the store of f and applies the export, the store finds the
// same plan and the same log version as before.
func RunBackup(t *testing.T, f Fixture, restore func(t *testing.T)) {
	t.Helper()

	createNamespace(t, f)

	plan, log := storedPlan(), closedVersion(versionOne, "")
	f.SeedPlan(t, testNamespace, planJob, job.StateSucceeded, plan)
	f.SeedJob(t, testNamespace, testJob, []job.LogRef{log})

	restore(t)

	wantExpired(t, f, expiredAt(secret.ItemKindPlan, plan.ExpiresAt), plan.ID)
	wantExpired(t, f, expiredAt(secret.ItemKindPlan, plan.ExpiresAt.Add(-time.Millisecond)))
	wantExpired(t, f, expiredAt(secret.ItemKindJobLog, log.ExpiresAt), log.ID)
	wantExpired(t, f, expiredAt(secret.ItemKindJobLog, log.ExpiresAt.Add(-time.Millisecond)))
}

// RunDamagedBackup proves that a restore refuses a log version whose row holds another end
// than its job records. The stage function sets the end of the row of the version id to
// endMs, exports the store of f and stages the export. It returns the error of the stage.
func RunDamagedBackup(
	t *testing.T, newFixture Factory, stage func(t *testing.T, f Fixture, id string, endMs int64) error,
) {
	t.Helper()

	log := closedVersion(versionOne, "")
	end := log.ExpiresAt.UnixMilli()

	for name, tc := range map[string]struct {
		endMs int64
		proxy bool
		want  error
	}{
		"the end of the record":    {end, false, nil},
		"no end":                   {0, false, backup.ErrCorrupt},
		"a late end":               {end + 1, false, backup.ErrCorrupt},
		"a proxy log with its end": {end, true, nil},
		"a proxy log with no end":  {0, true, backup.ErrCorrupt},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			createNamespace(t, f)

			if tc.proxy {
				f.SeedProxyLog(t, testNamespace, testJob, log)
			} else {
				f.SeedJob(t, testNamespace, testJob, []job.LogRef{log})
			}

			if err := stage(t, f, log.ID, tc.endMs); !errors.Is(err, tc.want) {
				t.Fatalf("stage = %v, want %v", err, tc.want)
			}
		})
	}
}

// The namespace, the jobs, the plan and the log versions of the cases.
const (
	testNamespace namespace.Name = "acme"
	testJob       job.ID         = "job-store-1"
	planJob       job.ID         = "job-store-2"
	planID                       = "jpl-1"
	versionOne                   = "jlv-1"
	versionTwo                   = "jlv-2"
)

// contentHash is the hash that the plan and the log versions name.
const contentHash = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"

// testUnit returns the unit of the jobs that the fixture seeds.
func testUnit() history.Unit {
	return history.Unit{Namespace: testNamespace, Tool: "opentofu", ID: "unt-store"}
}

// testTime is the time of the namespace, the plans and the log versions.
func testTime() time.Time { return time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC) }

// createNamespace creates the namespace of the cases and returns its fence.
func createNamespace(t *testing.T, f Fixture) namespace.Fence {
	t.Helper()

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: testTime(), Name: testNamespace, PrimaryInstallation: "local",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := f.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	return ns.Fence()
}

// closedVersion returns a closed log version that replaces the version replaces.
func closedVersion(id, replaces string) job.LogRef {
	at := testTime()

	return job.LogRef{
		ID: id, ItemKey: secret.NewItemKeyID(), Version: 1, Chunks: 1, SHA256: contentHash, Size: 1, CreatedAt: at,
		ClosedAt: at, ExpiresAt: history.ExpiresAt(at, history.DefaultRetention), RedactedAt: time.Time{},
		ReplacedBy: "", Matches: 0, Replaces: replaces,
	}
}

// storedPlan returns a plan with content.
func storedPlan() job.PlanRef {
	at := testTime()

	return job.PlanRef{
		ID: planID, ItemKey: secret.NewItemKeyID(), StateVersion: "sv-1",
		Parts: []job.PlanPart{{
			Kind: job.OutputPlanDisplay, Size: 1, SHA256: contentHash, Secret: false, StoredSize: 1,
			StoredMD5: "00000000000000000000000000000000",
		}},
		CreatedAt: at, ExpiresAt: history.ExpiresAt(at, history.DefaultRetention), RedactedAt: time.Time{},
	}
}

// reserve reserves the version next after versionOne.
func reserve(t *testing.T, f Fixture, fence namespace.Fence, next job.LogRef) {
	t.Helper()

	ref, err := job.LogItem(testUnit(), next.ID).KeyRef()
	if err != nil {
		t.Fatalf("key ref of %s: %v", next.ID, err)
	}

	// The store checks the attempt deadline on its own clock.
	at := time.Now().UTC().Truncate(time.Millisecond)

	key, err := secret.NewPreparedItemKey(secret.ItemKey{
		CreatedAt: at, ShreddedAt: time.Time{}, Ref: ref, ID: next.ItemKey, WrapperID: "builtin-1",
		Blob: secret.ItemKeyBlobInfo{MD5: [16]byte{2}, Size: 1, Version: 1, Attempt: "abcdefghij0123456789"},
	}, at, at.Add(secret.ItemKeyAttemptDeadline))
	if err != nil {
		t.Fatalf("prepare item key of %s: %v", ref, err)
	}

	_, err = f.ReserveLogVersion(t.Context(), job.LogVersionReserve{
		Namespace: testNamespace,
		Fence:     fence,
		Job:       testJob,
		From:      versionOne,
		ID:        next.ID,
		Key:       key,
	})
	if err != nil {
		t.Fatalf("ReserveLogVersion of %s = %v", next.ID, err)
	}
}

// expire redacts item, which holds the item key key, at the end of its period.
func expire(t *testing.T, f Fixture, fence namespace.Fence, item history.ItemRef, key secret.ItemKeyID) {
	t.Helper()

	if err := redact(t, f, fence, item, key); err != nil {
		t.Fatalf("RedactItem of %s = %v", item.Item, err)
	}
}

// redact asks the store for the redaction of item at the end of its period.
func redact(
	t *testing.T, f Fixture, fence namespace.Fence, item history.ItemRef, key secret.ItemKeyID,
) error {
	t.Helper()

	const subject = "housekeeping:history-retention"

	r := history.Redaction{
		At: testTime(), Item: item, ID: history.NewRedactionID(),
		By: history.Actor{Subject: subject, TokenID: "", JobID: ""}, Reason: history.RetentionReason,
		Cause: history.CauseRetention, ItemKey: key, AuditHash: "", Blobs: nil, KeyBlobs: nil, Targets: nil,
	}

	var e audit.Entry

	e.Namespace, e.Subject, e.Action = item.Unit.Namespace, subject, string(identity.ActionUnitRedact)
	e.Object = item.Unit.Tool + ":" + item.Unit.Namespace.String() + "/" + item.Unit.ID
	e.ObjectID, e.Version, e.Reason = item.Unit.ID, item.Item, history.RetentionReason
	e.Channel, e.Kind, e.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

	_, err := f.RedactItem(t.Context(), r, nil, e, fence)

	return err
}

// expiredAt returns the query of the first page of kind at the time now.
func expiredAt(kind secret.ItemKind, now time.Time) jobexpiry.Query {
	return jobexpiry.Query{
		Now: now, Namespace: testNamespace, Kind: kind, After: jobexpiry.Item{ID: "", ExpiresMs: 0},
		Limit: jobexpiry.MaxLimit,
	}
}

// wantExpired checks the IDs of the items that q finds. It returns the last item, or the
// zero item when q finds none.
func wantExpired(t *testing.T, f Fixture, q jobexpiry.Query, want ...string) jobexpiry.Item {
	t.Helper()

	items, err := f.ListExpired(t.Context(), q)
	if err != nil {
		t.Fatalf("ListExpired(%+v) = %v", q, err)
	}

	last := jobexpiry.Item{ID: "", ExpiresMs: 0}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
		last = item
	}

	if !slices.Equal(ids, want) {
		t.Fatalf("ListExpired(%+v) = %v, want %v", q, ids, want)
	}

	return last
}

func testExpiredPlan(t *testing.T, f Fixture) {
	t.Helper()

	createNamespace(t, f)

	plan := storedPlan()
	f.SeedPlan(t, testNamespace, testJob, job.StateSucceeded, plan)

	wantExpired(t, f, expiredAt(secret.ItemKindPlan, plan.ExpiresAt.Add(-time.Millisecond)))
	wantExpired(t, f, expiredAt(secret.ItemKindJobLog, plan.ExpiresAt))

	other := expiredAt(secret.ItemKindPlan, plan.ExpiresAt)
	other.Namespace = "beta"
	wantExpired(t, f, other)

	last := wantExpired(t, f, expiredAt(secret.ItemKindPlan, plan.ExpiresAt), planID)
	if last.ExpiresMs != plan.ExpiresAt.UnixMilli() {
		t.Errorf("end of the period = %d, want %d", last.ExpiresMs, plan.ExpiresAt.UnixMilli())
	}
}

func testExpiredPlanRunning(t *testing.T, f Fixture) {
	t.Helper()

	createNamespace(t, f)

	plan := storedPlan()
	f.SeedPlan(t, testNamespace, testJob, job.StateAwaitingApproval, plan)

	wantExpired(t, f, expiredAt(secret.ItemKindPlan, plan.ExpiresAt.Add(time.Hour)))
}

func testExpiredPlanRedacted(t *testing.T, f Fixture) {
	t.Helper()

	fence := createNamespace(t, f)

	plan := storedPlan()
	f.SeedPlan(t, testNamespace, testJob, job.StateSucceeded, plan)

	expire(t, f, fence, job.PlanItem(testUnit(), plan.ID), plan.ItemKey)

	wantExpired(t, f, expiredAt(secret.ItemKindPlan, plan.ExpiresAt))
}

func testExpiredLogs(t *testing.T, f Fixture) {
	t.Helper()

	createNamespace(t, f)

	first, second := closedVersion(versionOne, ""), closedVersion(versionTwo, versionOne)
	first.ExpiresAt = second.ExpiresAt.Add(time.Hour)

	f.SeedJob(t, testNamespace, testJob, []job.LogRef{first, second})

	page := expiredAt(secret.ItemKindJobLog, first.ExpiresAt)
	page.Limit = 1

	page.After = wantExpired(t, f, page, second.ID)
	page.After = wantExpired(t, f, page, first.ID)
	wantExpired(t, f, page)

	wantExpired(t, f, expiredAt(secret.ItemKindJobLog, second.ExpiresAt), second.ID)
}

func testExpiredProxyLog(t *testing.T, f Fixture) {
	t.Helper()

	fence := createNamespace(t, f)
	log := closedVersion(versionOne, "")
	f.SeedProxyLog(t, testNamespace, testJob, log)

	wantExpired(t, f, expiredAt(secret.ItemKindJobLog, log.ExpiresAt.Add(-time.Millisecond)))
	wantExpired(t, f, expiredAt(secret.ItemKindJobLog, log.ExpiresAt), log.ID)

	expire(t, f, fence, job.LogItem(testUnit(), log.ID), log.ItemKey)

	wantExpired(t, f, expiredAt(secret.ItemKindJobLog, log.ExpiresAt))
}

func testExpiredLogRedacted(t *testing.T, f Fixture) {
	t.Helper()

	fence := createNamespace(t, f)
	first, second := closedVersion(versionOne, ""), closedVersion(versionTwo, versionOne)

	f.SeedJob(t, testNamespace, testJob, []job.LogRef{first, second})

	expire(t, f, fence, job.LogItem(testUnit(), first.ID), first.ItemKey)
	wantExpired(t, f, expiredAt(secret.ItemKindJobLog, first.ExpiresAt), second.ID)

	// The end of the period also takes the current version.
	expire(t, f, fence, job.LogItem(testUnit(), second.ID), second.ItemKey)
	wantExpired(t, f, expiredAt(secret.ItemKindJobLog, first.ExpiresAt))
}

// testExpiredLogOpen covers the log of a runner that was lost: no one closed it, and
// its job ended.
func testExpiredLogOpen(t *testing.T, f Fixture) {
	t.Helper()

	fence := createNamespace(t, f)
	open := closedVersion(versionOne, "")
	open.ClosedAt = time.Time{}

	f.SeedJob(t, testNamespace, testJob, []job.LogRef{open})

	wantExpired(t, f, expiredAt(secret.ItemKindJobLog, open.ExpiresAt), open.ID)

	item := job.LogItem(testUnit(), open.ID)
	if err := redact(t, f, fence, item, open.ItemKey); !errors.Is(err, history.ErrInProgress) {
		t.Fatalf("RedactItem of an open log of a job that has not ended = %v, want ErrInProgress", err)
	}

	f.EndJob(t, testJob)
	expire(t, f, fence, item, open.ItemKey)
	wantExpired(t, f, expiredAt(secret.ItemKindJobLog, open.ExpiresAt))
}

func testExpiredLogReserved(t *testing.T, f Fixture) {
	t.Helper()

	fence := createNamespace(t, f)
	first := closedVersion(versionOne, "")
	f.SeedJob(t, testNamespace, testJob, []job.LogRef{first})

	next := closedVersion(versionTwo, versionOne)
	next.Version, next.ExpiresAt = 2, first.ExpiresAt.Add(time.Hour)

	reserve(t, f, fence, next)
	wantExpired(t, f, expiredAt(secret.ItemKindJobLog, next.ExpiresAt), versionOne)

	_, err := f.CommitLogVersion(t.Context(), job.LogVersionCommit{
		Namespace: testNamespace,
		Fence:     fence,
		Job:       testJob,
		From:      versionOne,
		Next:      next,
		Chunks: []job.ChunkRow{
			{SHA256: contentHash, Size: 1, Confirmed: true, BlobKey: "job/" + string(testJob) + "/log/x"},
		},
		Stored: []blob.Digest{{Size: 1, MD5: [16]byte{1}}},
	})
	if err != nil {
		t.Fatalf("CommitLogVersion = %v", err)
	}

	last := wantExpired(t, f, expiredAt(secret.ItemKindJobLog, next.ExpiresAt), versionOne, versionTwo)
	if last.ExpiresMs != next.ExpiresAt.UnixMilli() {
		t.Errorf("end of the period = %d, want %d", last.ExpiresMs, next.ExpiresAt.UnixMilli())
	}
}

func testExpiredInvalid(t *testing.T, f Fixture) {
	t.Helper()

	createNamespace(t, f)

	now := storedPlan().ExpiresAt

	kind, zero, none, large := expiredAt(secret.ItemKindState, now), expiredAt(secret.ItemKindPlan, time.Time{}),
		expiredAt(secret.ItemKindPlan, now), expiredAt(secret.ItemKindPlan, now)
	none.Limit, large.Limit = 0, jobexpiry.MaxLimit+1

	for name, q := range map[string]jobexpiry.Query{"kind": kind, "time": zero, "no limit": none, "limit": large} {
		if _, err := f.ListExpired(t.Context(), q); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("ListExpired with a bad %s = %v, want ErrInvalid", name, err)
		}
	}
}
