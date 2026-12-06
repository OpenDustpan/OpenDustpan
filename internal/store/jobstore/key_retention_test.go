package jobstore_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errAuditWrite is the error that the fake transaction gives when its audit
// write fails.
var errAuditWrite = errors.New("audit chain is down")

// startEntry returns the audit entry of a start of a job of unit, as the
// service gives it to Create.
func startEntry(unit identity.Object, at time.Time) audit.Entry {
	return audit.Entry{
		At: at, Namespace: testNamespace, Subject: "alice", IDPSubject: "", TokenID: "", Action: "job:start",
		Object: unit.String(), Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "",
		UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "",
		JobID: "", Reason: "", Origin: nil,
	}
}

// TestCreateKeyRetentionAtTheAge proves that a job of exactly the retention
// age still answers the replay, and stores no second job.
func TestCreateKeyRetentionAtTheAge(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	unit := testUnit(t)
	tx := newFakeTx(clock)
	s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

	first := testJob(unit, clock)
	first.ID = "job-first"
	first.IdempotencyKey = "start-1"
	first.CreatedAt = clock.Add(-idempotency.MinRetention)
	tx.put(t, &first)

	j := testJob(unit, clock)
	j.ID = "job-new"
	j.IdempotencyKey = "start-1"

	got, created, err := s.Create(t.Context(), j, nil, testFence(), nil)
	if err != nil || created || got.ID != first.ID {
		t.Fatalf("Create at the retention age = %s, created %v, error %v; want the job %s", got.ID, created,
			err, first.ID)
	}

	if _, ok, getErr := tx.Job(t.Context(), j.ID); getErr != nil || ok {
		t.Fatalf("Create stored job %s: ok %t, error %v; want no job", j.ID, ok, getErr)
	}
}

// TestCreateKeyRetentionPastTheAge proves that a job one millisecond older
// than the retention gives its key to the new job.
func TestCreateKeyRetentionPastTheAge(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	unit := testUnit(t)
	tx := newFakeTx(clock)
	s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

	old := testJob(unit, clock)
	old.ID = "job-old"
	old.IdempotencyKey = "start-1"
	old.CreatedAt = clock.Add(-idempotency.MinRetention - time.Millisecond)
	tx.put(t, &old)

	j := testJob(unit, clock)
	j.ID = "job-new"
	j.IdempotencyKey = "start-1"

	got, created, err := s.Create(t.Context(), j, nil, testFence(), []audit.Entry{startEntry(unit, clock)})
	if err != nil || !created || got.ID != j.ID {
		t.Fatalf("Create past the retention = %s, created %v, error %v; want the job %s", got.ID, created,
			err, j.ID)
	}

	row, ok, getErr := tx.Job(t.Context(), old.ID)
	if getErr != nil || !ok {
		t.Fatalf("get the old job: ok %t, error %v", ok, getErr)
	}

	if row.Key != "" {
		t.Errorf("the old job keeps the key %q, want no key", row.Key)
	}
}

// TestCreateKeyRetentionClearIsAudited proves that the clear of an expired
// key appends its own audit entry, with the ID of the old job, in the
// transaction of the new start.
func TestCreateKeyRetentionClearIsAudited(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	unit := testUnit(t)
	tx := newFakeTx(clock)
	s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

	old := testJob(unit, clock)
	old.ID = "job-old"
	old.IdempotencyKey = "start-1"
	old.CreatedAt = clock.Add(-idempotency.MinRetention - time.Millisecond)
	tx.put(t, &old)

	// The key is unique in the namespace, so the new start can name another
	// unit. The clear entry must name the unit of the old job, not that one.
	nextUnit, err := identity.UnitObject("opentofu", testNamespace, "other")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	nextUnit = nextUnit.WithUnitID("unt-2")

	j := testJob(nextUnit, clock)
	j.ID = "job-new"
	j.IdempotencyKey = "start-1"

	start := startEntry(nextUnit, clock)
	start.TokenID, start.IDPSubject = "tok-1", "idp-1"
	start.SourceIP, start.UserAgent, start.RequestID = "192.0.2.1", "test-agent", "req-1"
	start.PrincipalKind = audit.PrincipalKindPerson

	if _, _, err := s.Create(t.Context(), j, nil, testFence(), []audit.Entry{start}); err != nil {
		t.Fatalf("Create past the retention: %v", err)
	}

	if len(tx.audits) != 2 {
		t.Fatalf("Create appended %d audit entries, want 2 (the clear and the start)", len(tx.audits))
	}

	got := &tx.audits[0]
	if got.Action != jobstore.KeyExpiredAction || got.JobID != string(old.ID) || got.Subject != start.Subject ||
		got.Reason == "" {
		t.Errorf("clear entry = action %q, job %q, subject %q, reason %q; want %q, %q, %q and a reason",
			got.Action, got.JobID, got.Subject, got.Reason, jobstore.KeyExpiredAction, old.ID, start.Subject)
	}

	if got.Object != unit.String() || got.ObjectID != "" {
		t.Errorf("clear entry names object %q with ID %q, want the unit of the old job %q with no object ID",
			got.Object, got.ObjectID, unit.String())
	}

	if got.RequestID != "" {
		t.Errorf("clear entry copies request %q, want none", got.RequestID)
	}

	checkClearEntryActor(t, *got, start)

	if err := got.Validate(); err != nil {
		t.Errorf("clear entry is not valid: %v", err)
	}
}

// checkClearEntryActor checks that the clear entry carries the actor fields of
// the start entry and no other data of the start.
func checkClearEntryActor(t *testing.T, got, start audit.Entry) {
	t.Helper()

	if got.Origin != nil || got.ObjectID != "" || got.RequestID != "" {
		t.Errorf("clear entry copies the start: origin %v, object ID %q, request %q",
			got.Origin, got.ObjectID, got.RequestID)
	}

	for _, f := range []struct {
		name, got, want string
	}{
		{"namespace", string(got.Namespace), string(start.Namespace)},
		{"subject", got.Subject, start.Subject},
		{"IDP subject", got.IDPSubject, start.IDPSubject},
		{"token", got.TokenID, start.TokenID},
		{"source IP", got.SourceIP, start.SourceIP},
		{"user agent", got.UserAgent, start.UserAgent},
		{"channel", string(got.Channel), string(start.Channel)},
		{"principal kind", got.PrincipalKind, start.PrincipalKind},
	} {
		if f.got != f.want {
			t.Errorf("clear entry %s = %q, want the actor of the start %q", f.name, f.got, f.want)
		}
	}
}

// TestCreateKeyRetentionBreakGlassClearEntry proves that the clear of an
// expired key writes its own entry with the actor of the start and none of the
// other data of a break-glass start.
func TestCreateKeyRetentionBreakGlassClearEntry(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	unit := testUnit(t)
	tx := newFakeTx(clock)
	s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

	old := testJob(unit, clock)
	old.ID = "job-old"
	old.IdempotencyKey = "start-1"
	old.CreatedAt = clock.Add(-idempotency.MinRetention - time.Millisecond)
	tx.put(t, &old)

	nextUnit, err := identity.UnitObject("opentofu", testNamespace, "other")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	nextUnit = nextUnit.WithUnitID("unt-2")

	j := testJob(nextUnit, clock)
	j.ID = "job-new"
	j.IdempotencyKey = "start-1"

	origin, err := audit.NewOrigin(audit.OriginArgs{
		Run: "run-1", Session: "", Tool: "", ArgsDigest: "", BreakGlass: true, SecretStage: "", DelegationID: "",
	})
	if err != nil {
		t.Fatalf("origin: %v", err)
	}

	start := startEntry(nextUnit, clock)
	start.Subject = "break-glass-person"
	start.IDPSubject, start.TokenID = "idp-1", "tok-1"
	start.PrincipalKind = audit.PrincipalKindPerson
	start.SourceIP, start.UserAgent, start.Channel = "192.0.2.1", "test-agent", audit.ChannelConsole
	start.RequestID, start.ObjectID = "req-1", "unt-2"
	start.Kind, start.Origin = audit.KindOverride, origin

	if _, _, err := s.Create(t.Context(), j, nil, testFence(), []audit.Entry{start}); err != nil {
		t.Fatalf("Create past the retention: %v", err)
	}

	var cleared []audit.Entry

	for i := range tx.audits {
		if tx.audits[i].Action == jobstore.KeyExpiredAction {
			cleared = append(cleared, tx.audits[i])
		}
	}

	if len(cleared) != 1 {
		t.Fatalf("Create wrote %d job:key-expired entries, want 1", len(cleared))
	}

	got := cleared[0]
	if got.Kind != audit.KindChange || got.Outcome != audit.OutcomeSuccess {
		t.Errorf("clear entry kind %q and outcome %q, want %q and %q",
			got.Kind, got.Outcome, audit.KindChange, audit.OutcomeSuccess)
	}

	checkClearEntryActor(t, got, start)

	if err := got.Validate(); err != nil {
		t.Errorf("clear entry is not valid: %v", err)
	}
}

// TestCreateKeyRetentionClearValidatesEntry proves that an entry of the clear
// that fails validation refuses the start before the key is cleared.
func TestCreateKeyRetentionClearValidatesEntry(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	unit := testUnit(t)
	tx := newFakeTx(clock)
	s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

	// The reason of the clear holds the ID of the old job, so a hidden
	// character in that ID makes the entry of the clear invalid. A row that
	// another version of the server wrote can hold it.
	old := testJob(unit, clock)
	old.ID = "job-old\u200b1"
	old.IdempotencyKey = "start-1"
	old.CreatedAt = clock.Add(-idempotency.MinRetention - time.Millisecond)
	tx.put(t, &old)

	j := testJob(unit, clock)
	j.ID = "job-new"
	j.IdempotencyKey = "start-1"

	_, _, err := s.Create(t.Context(), j, nil, testFence(), []audit.Entry{startEntry(unit, clock)})
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("Create with an invalid clear entry = %v, want ErrInvalidEntry", err)
	}

	row, ok, getErr := tx.Job(t.Context(), old.ID)
	if getErr != nil || !ok {
		t.Fatalf("get the old job: ok %t, error %v", ok, getErr)
	}

	if row.Key != old.IdempotencyKey {
		t.Errorf("the old job key = %q, want %q", row.Key, old.IdempotencyKey)
	}

	if len(tx.audits) != 0 {
		t.Errorf("Create appended %d audit entries, want 0", len(tx.audits))
	}

	if _, ok, getErr := tx.Job(t.Context(), j.ID); getErr != nil || ok {
		t.Fatalf("Create stored job %s: ok %t, error %v; want no job", j.ID, ok, getErr)
	}
}

// TestCreateKeyRetentionClearRefusalsMatchErrInvalid proves that Create
// returns an error that matches job.ErrInvalid when the clear of an expired
// key has no entry, and when the entry of the clear does not validate. The
// service writes its denial entry only for that error, so each row fails when
// the wrap of job.ErrInvalid is removed from its refusal.
func TestCreateKeyRetentionClearRefusalsMatchErrInvalid(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	unit := testUnit(t)

	start := []audit.Entry{startEntry(unit, clock)}

	tests := []struct {
		name    string
		oldID   job.ID
		entries []audit.Entry
	}{
		{name: "no entry", oldID: "job-old", entries: nil},
		// The reason of the clear holds the ID of the old job, so a hidden
		// rune in that ID makes the entry of the clear invalid.
		{name: "an entry of the clear that does not validate", oldID: "job-old\u200b1", entries: start},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tx := newFakeTx(clock)
			s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

			old := testJob(unit, clock)
			old.ID = tt.oldID
			old.IdempotencyKey = "start-1"
			old.CreatedAt = clock.Add(-idempotency.MinRetention - time.Millisecond)
			tx.put(t, &old)

			j := testJob(unit, clock)
			j.ID = "job-new"
			j.IdempotencyKey = "start-1"

			_, _, err := s.Create(t.Context(), j, nil, testFence(), tt.entries)
			if !errors.Is(err, job.ErrInvalid) || !errors.Is(err, audit.ErrInvalidEntry) {
				t.Fatalf("Create = %v, want job.ErrInvalid and audit.ErrInvalidEntry", err)
			}
		})
	}
}

// TestCreateKeyRetentionClearNeedsAudit proves that a start that gives no
// audit entry cannot clear an expired key: it gets ErrInvalidEntry, the old
// job keeps the key and no job is stored.
func TestCreateKeyRetentionClearNeedsAudit(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	unit := testUnit(t)
	tx := newFakeTx(clock)
	s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

	old := testJob(unit, clock)
	old.ID = "job-old"
	old.IdempotencyKey = "start-1"
	old.CreatedAt = clock.Add(-idempotency.MinRetention - time.Millisecond)
	tx.put(t, &old)

	j := testJob(unit, clock)
	j.ID = "job-new"
	j.IdempotencyKey = "start-1"

	_, _, err := s.Create(t.Context(), j, nil, testFence(), nil)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("Create with an expired key and no audit entry = %v, want ErrInvalidEntry", err)
	}

	row, ok, getErr := tx.Job(t.Context(), old.ID)
	if getErr != nil || !ok {
		t.Fatalf("get the old job: ok %t, error %v", ok, getErr)
	}

	if row.Key != old.IdempotencyKey {
		t.Errorf("the old job key = %q, want %q", row.Key, old.IdempotencyKey)
	}

	if len(tx.audits) != 0 {
		t.Errorf("Create appended %d audit entries, want 0", len(tx.audits))
	}

	if _, ok, getErr := tx.Job(t.Context(), j.ID); getErr != nil || ok {
		t.Fatalf("Create stored job %s: ok %t, error %v; want no job", j.ID, ok, getErr)
	}
}

// TestCreateKeyRetentionClearAuditFails proves that a start whose clear
// entry cannot be written fails, and that the clear is rolled back with it:
// the old job keeps its key and no job is stored.
func TestCreateKeyRetentionClearAuditFails(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	unit := testUnit(t)
	tx := newFakeTx(clock)
	s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

	old := testJob(unit, clock)
	old.ID = "job-old"
	old.IdempotencyKey = "start-1"
	old.CreatedAt = clock.Add(-idempotency.MinRetention - time.Millisecond)
	tx.put(t, &old)

	j := testJob(unit, clock)
	j.ID = "job-new"
	j.IdempotencyKey = "start-1"

	tx.auditErr = errAuditWrite

	_, _, err := s.Create(t.Context(), j, nil, testFence(), []audit.Entry{startEntry(unit, clock)})
	if !errors.Is(err, errAuditWrite) {
		t.Fatalf("Create with a failed audit write = %v, want %v", err, errAuditWrite)
	}

	row, ok, getErr := tx.Job(t.Context(), old.ID)
	if getErr != nil || !ok {
		t.Fatalf("get the old job: ok %t, error %v", ok, getErr)
	}

	if row.Key != old.IdempotencyKey {
		t.Errorf("the old job key = %q, want %q", row.Key, old.IdempotencyKey)
	}

	if len(tx.audits) != 0 {
		t.Errorf("Create appended %d audit entries, want 0", len(tx.audits))
	}

	if _, ok, getErr := tx.Job(t.Context(), j.ID); getErr != nil || ok {
		t.Fatalf("Create stored job %s: ok %t, error %v; want no job", j.ID, ok, getErr)
	}
}

// TestCreateKeyRetentionZeroValue proves that the zero retention refuses a
// start whose key names a job and stores no job.
func TestCreateKeyRetentionZeroValue(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	unit := testUnit(t)
	tx := newFakeTx(clock)
	s := jobstore.New(fakeRunner{tx: tx}, idempotency.Retention{})

	stored := testJob(unit, clock)
	stored.ID = "job-old"
	stored.IdempotencyKey = "start-1"
	tx.put(t, &stored)

	j := testJob(unit, clock)
	j.ID = "job-new"
	j.IdempotencyKey = "start-1"

	_, _, err := s.Create(t.Context(), j, nil, testFence(), nil)
	if !errors.Is(err, idempotency.ErrInvalid) {
		t.Fatalf("Create with the zero retention = %v, want ErrInvalid", err)
	}

	if _, ok, getErr := tx.Job(t.Context(), j.ID); getErr != nil || ok {
		t.Fatalf("Create stored job %s: ok %t, error %v; want no job", j.ID, ok, getErr)
	}
}

// TestKeyExpiredEntriesRefusesNoEntry proves that the builder of the clear
// entry fails closed when it gets no entry, so a caller that skips its own
// guard cannot clear a key with no record.
func TestKeyExpiredEntriesRefusesNoEntry(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	old := testJob(testUnit(t), clock)

	tests := []struct {
		name    string
		entries []audit.Entry
	}{
		{name: "nil", entries: nil},
		{name: "empty", entries: []audit.Entry{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := jobstore.BuildKeyExpiredEntries(tt.entries, &old, old.Spec.Unit, clock)
			if !errors.Is(err, audit.ErrInvalidEntry) {
				t.Fatalf("BuildKeyExpiredEntries(%s) = %v, %v; want ErrInvalidEntry", tt.name, got, err)
			}

			if got != nil {
				t.Fatalf("BuildKeyExpiredEntries(%s) = %v, want no entry", tt.name, got)
			}
		})
	}
}

// TestCreateKeyRetentionLostClear proves that a clear that finds a newer
// version of the old row runs one more attempt, which replays the new job.
func TestCreateKeyRetentionLostClear(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	unit := testUnit(t)
	tx := newFakeTx(clock)
	s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

	expired := testJob(unit, clock)
	expired.ID = "job-old"
	expired.IdempotencyKey = "start-1"
	expired.CreatedAt = clock.Add(-25 * time.Hour)
	expired.Version = 5
	tx.put(t, &expired)
	stale := tx.rows[expired.ID]

	// The other writer cleared the key of the old row and inserted the
	// new job. The read of this attempt still sees the old row.
	cleared := expired
	cleared.IdempotencyKey = ""
	cleared.Version = 6
	tx.put(t, &cleared)

	next := testJob(unit, clock)
	next.ID = "job-new"
	next.IdempotencyKey = "start-1"
	next.CreatedAt = clock
	tx.put(t, &next)

	tx.keyRead = &stale

	j := testJob(unit, clock)
	j.ID = "job-later"
	j.IdempotencyKey = "start-1"

	got, created, err := s.Create(t.Context(), j, nil, testFence(), []audit.Entry{startEntry(unit, clock)})
	if err != nil || created || got.ID != next.ID {
		t.Fatalf("Create after the lost clear = %s, created %v, error %v; want the job %s", got.ID, created,
			err, next.ID)
	}

	if _, ok, getErr := tx.Job(t.Context(), j.ID); getErr != nil || ok {
		t.Fatalf("Create stored job %s: ok %t, error %v; want no job", j.ID, ok, getErr)
	}
}

// TestKeyExpiredEntryNamesBothUnits proves that the entry of the clear names
// the unit of the old job in its object and the unit of the new start in its
// reason, and that the actor and the old job are those the entry must name.
func TestKeyExpiredEntryNamesBothUnits(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	oldUnit := testUnit(t)
	old := testJob(oldUnit, clock)

	newUnit, err := identity.UnitObject("opentofu", testNamespace, "other")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	newUnit = newUnit.WithUnitID("unit-other")

	start := startEntry(newUnit, clock)

	got, err := jobstore.BuildKeyExpiredEntries([]audit.Entry{start}, &old, newUnit, clock)
	if err != nil || len(got) != 1 {
		t.Fatalf("BuildKeyExpiredEntries = %v, %v; want one entry", got, err)
	}

	if got[0].Object != oldUnit.String() || got[0].Subject != "alice" || got[0].JobID != string(old.ID) {
		t.Fatalf("entry = %+v, want the old unit, the principal and the old job", got[0])
	}

	wantReason := "the idempotency key of job " + string(old.ID) + " on unit ID " + testUnitID +
		" is older than the key retention; the new start is on unit ID unit-other"
	if got[0].Reason != wantReason {
		t.Fatalf("reason = %q, want %q", got[0].Reason, wantReason)
	}
}

// TestKeyExpiredEntryNamesAUnitWithNoID proves that a unit with no stable ID
// shows the gap in the reason and the entry stays valid, so the clear works.
func TestKeyExpiredEntryNamesAUnitWithNoID(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	old := testJob(testUnit(t), clock)

	newUnit, err := identity.UnitObject("opentofu", testNamespace, "other")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	got, err := jobstore.BuildKeyExpiredEntries([]audit.Entry{startEntry(newUnit, clock)}, &old, newUnit, clock)
	if err != nil || len(got) != 1 {
		t.Fatalf("BuildKeyExpiredEntries = %v, %v; want one entry", got, err)
	}

	if !strings.HasSuffix(got[0].Reason, "the new start is on unit ID (none)") {
		t.Fatalf("reason = %q, want it to show that the new unit has no ID", got[0].Reason)
	}

	if err := got[0].Validate(); err != nil {
		t.Fatalf("entry is not valid: %v", err)
	}
}

// TestKeyExpiredEntryValidatesAtTheMaximumNames proves that the entry of the
// clear stays valid when both units have the longest names of their tool, so
// no expired key stays held because the reason is too long.
func TestKeyExpiredEntryValidatesAtTheMaximumNames(t *testing.T) {
	t.Parallel()

	ns, err := namespace.ParseName(strings.Repeat("n", namespace.MaxNameLength))
	if err != nil {
		t.Fatalf("namespace: %v", err)
	}

	longID := "unt-" + strings.Repeat("0", 36)
	tests := []struct {
		name string
		tool string
		unit string
	}{
		{name: "Pulumi", tool: "pulumi", unit: strings.Repeat("p", 100) + "/" + strings.Repeat("s", 100)},
		{name: "OpenTofu", tool: "opentofu", unit: strings.Repeat("w", identity.MaxUnitLength)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clock := time.UnixMilli(testClockMs).UTC()

			unit, uErr := identity.UnitObject(tt.tool, ns, tt.unit)
			if uErr != nil {
				t.Fatalf("unit object: %v", uErr)
			}

			unit = unit.WithUnitID(longID)
			old := testJob(unit, clock)
			old.ID = job.ID("job-" + strings.Repeat("0", 36))

			start := startEntry(unit, clock)
			start.Namespace = ns

			got, bErr := jobstore.BuildKeyExpiredEntries([]audit.Entry{start}, &old, unit, clock)
			if bErr != nil || len(got) != 1 {
				t.Fatalf("BuildKeyExpiredEntries = %v, %v; want one entry", got, bErr)
			}

			if vErr := got[0].Validate(); vErr != nil {
				t.Fatalf("entry of the clear is not valid (reason of %d runes): %v", len([]rune(got[0].Reason)), vErr)
			}
		})
	}
}

// TestCreateKeyRetentionClearSucceedsAtTheMaximumNames proves that Create
// clears the expired key when the old unit and the new unit have the longest
// names of their tools, and that the key goes to the new job.
func TestCreateKeyRetentionClearSucceedsAtTheMaximumNames(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	pulumiName := strings.Repeat("p", 100) + "/" + strings.Repeat("s", 100)

	oldUnit, err := identity.UnitObject("pulumi", testNamespace, pulumiName)
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	newUnit, err := identity.UnitObject("opentofu", testNamespace, strings.Repeat("w", identity.MaxUnitLength))
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	oldUnit = oldUnit.WithUnitID("unt-" + strings.Repeat("1", 36))
	newUnit = newUnit.WithUnitID("unt-" + strings.Repeat("2", 36))

	tx := newFakeTx(clock)
	s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

	old := testJob(oldUnit, clock)
	old.ID = job.ID("job-" + strings.Repeat("0", 36))
	old.IdempotencyKey = "start-1"
	old.CreatedAt = clock.Add(-idempotency.MinRetention - time.Millisecond)
	tx.put(t, &old)

	j := testJob(newUnit, clock)
	j.ID = "job-new"
	j.IdempotencyKey = "start-1"

	if _, _, err := s.Create(t.Context(), j, nil, testFence(), []audit.Entry{startEntry(newUnit, clock)}); err != nil {
		t.Fatalf("Create with the longest unit names: %v", err)
	}

	if len(tx.audits) != 2 || tx.audits[0].Action != jobstore.KeyExpiredAction {
		t.Fatalf("Create appended %d audit entries, want the clear and the start", len(tx.audits))
	}
}

// TestKeyExpiredEntryRefusesUnitsOfAnotherNamespace proves that the entry is
// built only when the old unit, the new unit and the start entry share one
// namespace. Each row fails when the check is removed.
func TestKeyExpiredEntryRefusesUnitsOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	other, err := namespace.ParseName("other-ns")
	if err != nil {
		t.Fatalf("namespace: %v", err)
	}

	otherUnit, err := identity.UnitObject("opentofu", other, "net")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	tests := []struct {
		name     string
		newUnit  identity.Object
		startNS  namespace.Name
		oldInNS2 bool
	}{
		{name: "new unit in another namespace", newUnit: otherUnit, startNS: testNamespace, oldInNS2: false},
		{name: "start entry in another namespace", newUnit: testUnit(t), startNS: other, oldInNS2: false},
		{name: "old unit in another namespace", newUnit: testUnit(t), startNS: testNamespace, oldInNS2: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clock := time.UnixMilli(testClockMs).UTC()
			old := testJob(testUnit(t), clock)

			if tt.oldInNS2 {
				old = testJob(otherUnit, clock)
			}

			start := startEntry(tt.newUnit, clock)
			start.Namespace = tt.startNS

			got, bErr := jobstore.BuildKeyExpiredEntries([]audit.Entry{start}, &old, tt.newUnit, clock)
			// ErrInvalid is what makes the service write a denial entry.
			if !errors.Is(bErr, audit.ErrInvalidEntry) || !errors.Is(bErr, job.ErrInvalid) || got != nil {
				t.Fatalf("BuildKeyExpiredEntries = %v, %v; want ErrInvalidEntry, ErrInvalid and no entry", got, bErr)
			}
		})
	}
}

// TestKeyExpiredEntryNamesAnInvalidUnitIDAsInvalid proves the second layer:
// a unit reference with a unit ID that is not a stable ID gives "(invalid)" in
// the reason, never the ID itself, even when the decode of the row did not
// run.
func TestKeyExpiredEntryNamesAnInvalidUnitIDAsInvalid(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()

	for _, id := range []string{
		"unt-1\nFORGED", "unt-1\r", "unt-1" + string(rune(0x202e)) + "x", "unt-1" + string(rune(0x2028)) + "x", "a sentence with spaces",
		"unt-" + strings.Repeat("a", 65),
	} {
		t.Run(fmt.Sprintf("%q", id), func(t *testing.T) {
			t.Parallel()

			old := testJob(testUnit(t), clock)

			newUnit, err := identity.UnitObject("opentofu", testNamespace, "other")
			if err != nil {
				t.Fatalf("unit object: %v", err)
			}

			newUnit = newUnit.WithUnitID(id)

			got, err := jobstore.BuildKeyExpiredEntries([]audit.Entry{startEntry(newUnit, clock)}, &old, newUnit, clock)
			if err != nil || len(got) != 1 {
				t.Fatalf("BuildKeyExpiredEntries = %v, %v; want one entry", got, err)
			}

			if !strings.HasSuffix(got[0].Reason, "the new start is on unit ID (invalid)") {
				t.Fatalf("reason = %q, want the new unit ID shown as invalid", got[0].Reason)
			}

			if err := got[0].Validate(); err != nil {
				t.Fatalf("entry is not valid: %v", err)
			}
		})
	}
}

// TestKeyExpiredRefusalsMatchErrInvalid proves that each refusal of the key
// clear matches job.ErrInvalid, so that the service writes a denial entry.
func TestKeyExpiredRefusalsMatchErrInvalid(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	old := testJob(testUnit(t), clock)

	if _, err := jobstore.BuildKeyExpiredEntries(nil, &old, old.Spec.Unit, clock); !errors.Is(err, job.ErrInvalid) ||
		!errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("BuildKeyExpiredEntries with no entry = %v, want ErrInvalid and ErrInvalidEntry", err)
	}
}
