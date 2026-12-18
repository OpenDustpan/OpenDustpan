package dustpan

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/secret"
)

// reportHeader is a valid report header for the aws target: the account scope.
const reportHeader = `{"format":"opendustpan-sweep-report","version":1,` +
	`"scopes":[{"provider":"aws","scope":"111111111111"}]}`

// reportBody returns a valid report for the aws target: a header with the
// account scope and one record.
func reportBody() string {
	return strings.Join([]string{
		reportHeader,
		`{"provider":"aws","id":"arn:aws:s3:::bucket","type":"AWS::S3::Bucket","name":"bucket"}`,
		"",
	}, "\n")
}

// reportSeed is a sweep in a fresh namespace with a live durable claim whose
// operation is the sweep ID.
type reportSeed struct {
	name  namespace.Name
	fence namespace.Fence
	claim durable.Claim
	sweep string
	store *sweepReportStore
}

// seedReportSweep makes a sweep in a fresh namespace with a live durable claim
// whose operation is the sweep ID, and returns the seed with the report store.
func seedReportSweep(t *testing.T, f sweepFixture) reportSeed {
	t.Helper()

	ns, scan, pool := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)

	op, err := f.store.DurableOperations().Claim(t.Context(), durable.ClaimRequest{
		Owner: "runner-1", Kinds: []durable.Kind{runner.SweepKind(pool)}, MaxVersions: nil,
		Lease: time.Minute, TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}

	if op.Key != scan.ID {
		t.Fatalf("claimed %q, want %q", op.Key, scan.ID)
	}

	store := newSweepReportStore(sweepReportPorts{
		blobs: f.blobs, secrets: f.svc.secrets, scans: f.store.UnmanagedScans(),
		operations: f.store.DurableOperations(), pools: f.store.Runners(),
	}, fixtureDenials(f))

	// The claimer moves the sweep to running before the report.
	states := newSweepStateStore(f.store.UnmanagedScans(), f.clock.Now, fixtureDenials(f))
	if err := states.MarkClaimed(t.Context(), scan.ID, op.Claim, fence); err != nil {
		t.Fatalf("MarkClaimed: %v", err)
	}

	return reportSeed{name: ns, fence: fence, claim: op.Claim, sweep: scan.ID, store: store}
}

// sweepReportCase is one subtest of TestSweepReport. Each case seeds its own
// namespace, so the cases do not share a sweep.
type sweepReportCase struct {
	name string
	run  func(t *testing.T, f sweepFixture)
}

func runValidReport(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(reportBody()))
	if err != nil {
		t.Fatalf("StoreSweepReport: %v", err)
	}

	scan, err := f.store.UnmanagedScans().Scan(t.Context(), seed.name, seed.sweep)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}

	if scan.Status != unmanaged.ScanMatching {
		t.Fatalf("status = %q, want matching", scan.Status)
	}
}

func runForeignScope(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)

	body := `{"format":"opendustpan-sweep-report","version":1,` +
		`"scopes":[{"provider":"aws","scope":"999999999999"}]}` + "\n"

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(body))
	if err == nil {
		t.Fatal("StoreSweepReport with a foreign scope: nil error, want an error")
	}

	// A scope that the target does not name refuses the report and fails the
	// sweep.
	requireSweepFailed(t, f, seed)
}

func runMalformedLine(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	body := reportHeader + "\n" + "{not json}\n"

	// The protocol answers runner.ErrInvalid with 400; any other error is 500.
	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(body))
	if !errors.Is(err, runner.ErrInvalid) || !errors.Is(err, unmanaged.ErrInvalidReport) {
		t.Fatalf("StoreSweepReport with a malformed line = %v, want runner.ErrInvalid and ErrInvalidReport", err)
	}

	// A malformed line refuses the report and fails the sweep.
	requireSweepFailed(t, f, seed)
}

func runOversizedReport(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	long := reportHeader + "\n" + strings.Repeat("x", unmanaged.MaxLineBytes+1)

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(long))
	if !errors.Is(err, runner.ErrReportTooLarge) {
		t.Fatalf("StoreSweepReport with a line above the bound = %v, want ErrReportTooLarge", err)
	}

	requireRefusedReport(t, f, seed, strings.NewReader(long))
}

func runLostClaim(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	seed.claim.Token++

	requireLostClaim(t, f, seed)
}

// runLostClaimOwner proves that a claim with the live token and operation but
// another owner is refused before the store reads the report.
func runLostClaimOwner(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	seed.claim.Owner = "runner-2"

	requireLostClaim(t, f, seed)
}

// runExpiredClaim proves that a claim with the live token, owner and operation
// whose stored lease is not after the clock is refused before the store reads
// the report, and that the refusal writes its denial entry. The caller's copy
// of the claim keeps its later expiry: the check reads the stored lease, not
// the copy that the caller sends.
func runExpiredClaim(t *testing.T, f sweepFixture) {
	t.Helper()

	for _, expiresAt := range []time.Time{
		f.clock.Now().Add(-time.Minute), f.clock.Now(), {},
	} {
		seed := seedReportSweep(t, f)

		op, err := f.store.DurableOperations().Get(t.Context(), seed.claim.Operation)
		if err != nil {
			t.Fatalf("get operation: %v", err)
		}

		op.Claim.ExpiresAt = expiresAt
		seed.store.operations = liveClaimOps{op: op}
		seed.claim.ExpiresAt = f.clock.Now().Add(time.Hour)

		requireLostClaim(t, f, seed)
	}
}

// runLostClaimOperation proves that a claim with the live token and owner but
// another operation is refused before the store reads the report. The
// operation reader answers the live operation for each ID, so that only the
// operation term of the claim check can refuse the claim.
func runLostClaimOperation(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)

	op, err := f.store.DurableOperations().Get(t.Context(), seed.claim.Operation)
	if err != nil {
		t.Fatalf("get operation: %v", err)
	}

	seed.store.operations = liveClaimOps{op: op}
	seed.claim.Operation = "op-other"

	requireRefusedLostClaim(t, f, seed)

	// The operation of the claim is not known, so the namespace of the sweep is
	// not known: the denial goes to the installation scope.
	requireUnknownHomeDenial(t, f, seed.name, unknownHomeDenial{
		subject: seed.claim.Owner, reason: "", object: "sweep:" + seed.sweep,
	}, 1)
}

// requireLostClaim fails the test when the report of the claim of the seed is
// not refused with durable.ErrClaimLost, when the store reads a byte of the
// report, when a report blob remains, or when the namespace of the sweep does
// not hold one denial entry.
func requireLostClaim(t *testing.T, f sweepFixture, seed reportSeed) {
	t.Helper()

	requireRefusedLostClaim(t, f, seed)
	requireDenial(t, f, seed.name, seed.claim.Owner, 1)
}

// requireRefusedLostClaim fails the test when the report of the claim of the
// seed is not refused with durable.ErrClaimLost, when the store reads a byte of
// the report, or when a report blob remains.
func requireRefusedLostClaim(t *testing.T, f sweepFixture, seed reportSeed) {
	t.Helper()

	// The body fails the test when the store reads it: a stale claim writes no
	// byte of the report.
	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, unreadReport{t: t})
	if !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("StoreSweepReport with a lost claim = %v, want ErrClaimLost", err)
	}

	if n := reportBlobs(t, f, seed); n != 0 {
		t.Fatalf("report blobs = %d after a lost claim, want 0", n)
	}
}

// unreadReport is a report body that fails the test when a caller reads it.
type unreadReport struct {
	t *testing.T
}

func (u unreadReport) Read([]byte) (int, error) {
	u.t.Error("the store read the report of a lost claim")

	return 0, io.EOF
}

// liveClaimOps is an operation reader that answers the claim as it was live, so
// that a second upload passes the early claim check and reaches CompleteScan.
type liveClaimOps struct {
	op durable.Operation
}

func (l liveClaimOps) Get(context.Context, durable.ID) (durable.Operation, error) {
	return l.op, nil
}

// runSecondUpload proves that two uploads under one claim write two keys: the
// second upload fails in CompleteScan, and its drop deletes only its own blob,
// so the blob that the committed sweep names stays.
func runSecondUpload(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)

	op, err := f.store.DurableOperations().Get(t.Context(), seed.claim.Operation)
	if err != nil {
		t.Fatalf("get operation: %v", err)
	}

	seed.store.operations = liveClaimOps{op: op}

	err = seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(reportBody()))
	if err != nil {
		t.Fatalf("first StoreSweepReport: %v", err)
	}

	key, err := f.store.UnmanagedScans().ScanReportKey(t.Context(), seed.name, seed.sweep)
	if err != nil || key == "" {
		t.Fatalf("report key after the first upload = %q, %v, want a key", key, err)
	}

	err = seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(reportBody()))
	if err == nil {
		t.Fatal("second StoreSweepReport under the same claim: nil error, want an error")
	}

	if n := reportBlobs(t, f, seed); n != 1 {
		t.Fatalf("report blobs = %d after the second upload, want 1", n)
	}

	// The failed completion rolled back its own entry; the denial stays.
	requireDenial(t, f, seed.name, seed.claim.Owner, 1)

	blobKey, err := blob.ParseKey(key)
	if err != nil {
		t.Fatalf("parse key: %v", err)
	}

	rc, err := f.blobs.Get(t.Context(), blobKey)
	if err != nil {
		t.Fatalf("blob of the committed key after the second upload: %v", err)
	}

	if err = rc.Close(); err != nil {
		t.Fatalf("close blob: %v", err)
	}
}

// runStaleFence proves that an upload under a stale fence stores no blob and
// leaves the sweep running.
func runStaleFence(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	stale := seed.fence
	stale.FailoverVersion--

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, stale, strings.NewReader(reportBody()))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("StoreSweepReport under a stale fence = %v, want ErrFenced", err)
	}

	if n := reportBlobs(t, f, seed); n != 0 {
		t.Fatalf("report blobs = %d after a stale fence, want 0", n)
	}
}

// TestSweepFailStaleFenceInstallationScope proves that a fail of the sweep that
// the namespace refuses as stale writes its denial entry to the installation
// scope, with the namespace and the stale version. It fails when failSweep
// writes no entry for ErrFenced.
func TestSweepFailStaleFenceInstallationScope(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)
	seed := seedReportSweep(t, f)
	stale := seed.fence
	stale.FailoverVersion += 100

	seed.store.failSweep(t.Context(), stale, seed.sweep, seed.claim, "the report is not valid")

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("installation entries: %v", err)
	}

	want := fmt.Sprintf("namespace %s is stale at version %d", seed.name, stale.FailoverVersion)
	found := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action != "runner.sweep.denied" || e.Object != "sweep:"+seed.sweep {
			continue
		}

		found++

		if e.Outcome != audit.OutcomeFailure || e.Subject != seed.claim.Owner || !strings.Contains(e.Reason, want) {
			t.Fatalf("installation denial = %+v, want the failure outcome, subject %q and %q in the reason",
				*e, seed.claim.Owner, want)
		}
	}

	if found != 1 {
		t.Fatalf("installation denial entries for the sweep = %d, want 1", found)
	}
}

// TestSweepFailForeignFenceWritesToSweepNamespace proves that a fail of the
// sweep refused by a stale fence of another namespace writes its denial entry
// in the namespace of the sweep, not in the foreign namespace and not in the
// installation scope.
func TestSweepFailForeignFenceWritesToSweepNamespace(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)
	seed := seedReportSweep(t, f)

	foreignNs := namespace.Name("other-" + ident.NewID("ns"))
	if _, err := f.svc.namespaces.Create(t.Context(), foreignNs); err != nil {
		t.Fatalf("create foreign namespace: %v", err)
	}

	foreign := namespaceFence(t, f, foreignNs)
	foreign.FailoverVersion += 100

	seed.store.failSweep(t.Context(), foreign, seed.sweep, seed.claim, "the report is not valid")

	requireDenial(t, f, seed.name, seed.claim.Owner, 1)
	requireDenial(t, f, foreignNs, seed.claim.Owner, 0)

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("installation entries: %v", err)
	}

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action == "runner.sweep.denied" && e.Object == "sweep:"+seed.sweep {
			t.Fatalf("installation denial = %+v, want none for a foreign fence", *e)
		}
	}
}

// storedReport seals the report of a fresh sweep and returns its seed and the
// stored report key.
func storedReport(t *testing.T, f sweepFixture) (reportSeed, string) {
	t.Helper()

	seed := seedReportSweep(t, f)

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(reportBody()))
	if err != nil {
		t.Fatalf("StoreSweepReport: %v", err)
	}

	key, err := f.store.UnmanagedScans().ScanReportKey(t.Context(), seed.name, seed.sweep)
	if err != nil || key == "" {
		t.Fatalf("report key = %q, %v, want a stored key", key, err)
	}

	return seed, key
}

// TestSweepReportScope is the hostile table of the data key scope of a report.
// The scope is the stored namespace and the operation of the sweep. A report
// sealed for one operation does not open as another, and a request that names
// another namespace or operation changes nothing.
func TestSweepReportScope(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)

	cases := []scopeCase{
		{"the stored row opens its own report", runScopeOwnRow},
		{"a report sealed for operation A fails closed as operation B", runScopeOperationB},
		{"a request that names the namespace of B opens nothing of A", runScopeRequestNamespace},
		{"a request that names the operation of B opens nothing of A", runScopeRequestOperation},
		{"an operation that is not the operation of the sweep gives no scope", runScopeForeignOperation},
		{"a key that escapes the namespace opens nothing", runScopeEscapeOpen},
		{"a key that escapes the namespace deletes no blob", runScopeEscapeDrop},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a, keyA := storedReport(t, f)
			b := seedReportSweep(t, f)

			tc.run(t, a, b, keyA)
		})
	}
}

// scopeCase is one subtest of TestSweepReportScope: a sweep A with a stored
// report under keyA, and a sweep B in another namespace.
type scopeCase struct {
	name string
	run  func(t *testing.T, a, b reportSeed, keyA string)
}

// closeReport closes r and fails the test when the close fails.
func closeReport(t *testing.T, r io.Closer) {
	t.Helper()

	if err := r.Close(); err != nil {
		t.Fatalf("close the report: %v", err)
	}
}

func runScopeOwnRow(t *testing.T, a, _ reportSeed, _ string) {
	t.Helper()

	r, err := a.store.OpenSweepReport(t.Context(), a.name, a.claim.Operation)
	if err != nil {
		t.Fatalf("OpenSweepReport: %v", err)
	}

	body, err := io.ReadAll(r)
	closeReport(t, r)

	if err != nil || string(body) != reportBody() {
		t.Fatalf("report = %q, %v, want the sealed report", body, err)
	}
}

// runScopeOperationB opens the blob of A under the scope that the stored rows
// of B give. It fails closed.
func runScopeOperationB(t *testing.T, a, b reportSeed, keyA string) {
	t.Helper()

	op, err := b.store.operations.Get(t.Context(), b.claim.Operation)
	if err != nil {
		t.Fatalf("operation of B: %v", err)
	}

	sweepB, err := b.store.scans.Scan(t.Context(), b.name, b.sweep)
	if err != nil {
		t.Fatalf("sweep of B: %v", err)
	}

	scopeB, err := sweepReportScope(sweepB, op)
	if err != nil {
		t.Fatalf("scope of B: %v", err)
	}

	r, err := a.store.openReport(t.Context(), scopeB, keyA)
	if err == nil {
		body, readErr := io.ReadAll(r)
		closeReport(t, r)

		if readErr == nil {
			t.Fatalf("report of A opened as B: %q", body)
		}

		err = readErr
	}

	if !errors.Is(err, secret.ErrDecrypt) {
		t.Fatalf("report of A as B = %v, want secret.ErrDecrypt", err)
	}
}

func runScopeRequestNamespace(t *testing.T, a, b reportSeed, _ string) {
	t.Helper()

	r, err := a.store.OpenSweepReport(t.Context(), b.name, a.claim.Operation)
	if err == nil {
		closeReport(t, r)
		t.Fatal("OpenSweepReport with the namespace of B opened a report")
	}
}

func runScopeRequestOperation(t *testing.T, a, b reportSeed, _ string) {
	t.Helper()

	r, err := a.store.OpenSweepReport(t.Context(), a.name, b.claim.Operation)
	if err == nil {
		closeReport(t, r)
		t.Fatal("OpenSweepReport with the operation of B opened a report")
	}
}

func runScopeForeignOperation(t *testing.T, a, b reportSeed, _ string) {
	t.Helper()

	op, err := b.store.operations.Get(t.Context(), b.claim.Operation)
	if err != nil {
		t.Fatalf("operation of B: %v", err)
	}

	sweepA, err := a.store.scans.Scan(t.Context(), a.name, a.sweep)
	if err != nil {
		t.Fatalf("sweep of A: %v", err)
	}

	if _, err = sweepReportScope(sweepA, op); !errors.Is(err, runner.ErrInvalid) {
		t.Fatalf("sweepReportScope(A, op of B) = %v, want runner.ErrInvalid", err)
	}
}

// runScopeEscapeOpen sends a key that is not a blob key to openReport, as if
// every other layer failed. It is not found, and the blob store reads nothing.
func runScopeEscapeOpen(t *testing.T, a, _ reportSeed, _ string) {
	t.Helper()

	op, err := a.store.operations.Get(t.Context(), a.claim.Operation)
	if err != nil {
		t.Fatalf("operation of A: %v", err)
	}

	sweepA, err := a.store.scans.Scan(t.Context(), a.name, a.sweep)
	if err != nil {
		t.Fatalf("sweep of A: %v", err)
	}

	scope, err := sweepReportScope(sweepA, op)
	if err != nil {
		t.Fatalf("scope of A: %v", err)
	}

	r, err := a.store.openReport(t.Context(), scope, "../escape")
	if err == nil {
		closeReport(t, r)
		t.Fatal("openReport with a key that escapes opened a report")
	}

	if !errors.Is(err, unmanaged.ErrNotFound) {
		t.Fatalf("openReport(../escape) = %v, want unmanaged.ErrNotFound", err)
	}
}

// deleteRecorder is a blob store that counts the deletes that reach it.
type deleteRecorder struct {
	blob.Store

	deletes []blob.Key
}

func (d *deleteRecorder) Delete(_ context.Context, key blob.Key) error {
	d.deletes = append(d.deletes, key)

	return nil
}

// runScopeEscapeDrop sends a key that is not a blob key to drop. No delete
// reaches the blob store.
func runScopeEscapeDrop(t *testing.T, a, _ reportSeed, _ string) {
	t.Helper()

	recorder := &deleteRecorder{Store: a.store.blobs, deletes: nil}
	a.store.blobs = recorder

	a.store.drop(t.Context(), "../escape")

	if len(recorder.deletes) != 0 {
		t.Fatalf("drop(../escape) deleted %v, want no delete", recorder.deletes)
	}

	// The stored report of A stays.
	r, err := a.store.OpenSweepReport(t.Context(), a.name, a.claim.Operation)
	if err != nil {
		t.Fatalf("OpenSweepReport after drop: %v", err)
	}

	closeReport(t, r)
}

// goneTargetScans is a sweep store whose target list is empty, as after the
// target of the sweep was deleted.
type goneTargetScans struct {
	unmanaged.ScanStore
}

func (goneTargetScans) Targets(context.Context, namespace.Name) ([]unmanaged.Target, error) {
	return nil, nil
}

// runTargetGone proves that a report whose sweep has no target reads no byte
// of the report, fails the sweep under the live claim and writes one denial
// entry, so that the claim does not stay open until its lease ends.
func runTargetGone(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	seed.store.scans = goneTargetScans{ScanStore: f.store.UnmanagedScans()}

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, unreadReport{t: t})
	if !errors.Is(err, unmanaged.ErrNotFound) {
		t.Fatalf("StoreSweepReport with no target = %v, want ErrNotFound", err)
	}

	requireSweepFailed(t, f, seed)
	requireDenial(t, f, seed.name, seed.claim.Owner, 1)
}

// errReadRefused is the error of a test store whose read fails.
var errReadRefused = errors.New("the read was refused")

// failingOps is an operation reader whose read fails.
type failingOps struct{}

func (failingOps) Get(context.Context, durable.ID) (durable.Operation, error) {
	return durable.Operation{}, errReadRefused
}

// runOperationNotReadable proves that a report whose operation the store cannot
// read reads no byte of the report and writes one denial entry.
func runOperationNotReadable(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	seed.store.operations = failingOps{}

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, unreadReport{t: t})
	if !errors.Is(err, errReadRefused) {
		t.Fatalf("StoreSweepReport with an operation that is not readable = %v, want the read error", err)
	}

	requireDenial(t, f, seed.name, seed.claim.Owner, 1)
}

// failingScanRead is a sweep store whose read of a sweep fails.
type failingScanRead struct {
	unmanaged.ScanStore
}

func (failingScanRead) Scan(context.Context, namespace.Name, string) (unmanaged.Scan, error) {
	return unmanaged.Scan{}, errReadRefused
}

// runSweepNotReadable proves that a report whose sweep the store cannot read
// reads no byte of the report and writes one denial entry.
func runSweepNotReadable(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	seed.store.scans = failingScanRead{ScanStore: f.store.UnmanagedScans()}

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, unreadReport{t: t})
	if !errors.Is(err, errReadRefused) {
		t.Fatalf("StoreSweepReport with a sweep that is not readable = %v, want the read error", err)
	}

	requireDenial(t, f, seed.name, seed.claim.Owner, 1)
}

// runFailAfterLostClaim proves that a fail of the sweep that CompleteScan
// refuses because the claim is lost writes one denial entry.
func runFailAfterLostClaim(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	lost := seed.claim
	lost.Token++

	seed.store.failSweep(t.Context(), seed.fence, seed.sweep, lost, "the report is not valid")

	requireDenial(t, f, seed.name, seed.claim.Owner, 1)
}

// TestStagedKeyIsUniquePerCall proves that two calls with one claim build two
// keys under the sweep prefix.
func TestStagedKeyIsUniquePerCall(t *testing.T) {
	t.Parallel()

	claim := durable.Claim{Operation: "op-1", Owner: "runner-1", Token: 7, ExpiresAt: time.Time{}}

	a, err := stagedKey("acme", "scn-1", claim)
	if err != nil {
		t.Fatalf("stagedKey: %v", err)
	}

	b, err := stagedKey("acme", "scn-1", claim)
	if err != nil {
		t.Fatalf("stagedKey: %v", err)
	}

	if a == b {
		t.Fatalf("two calls built the key %q, want two keys", a)
	}

	if prefix := unmanaged.SweepReportPrefix("acme", "scn-1"); !strings.HasPrefix(a, prefix) {
		t.Fatalf("key %q has no prefix %q", a, prefix)
	}
}

// TestStagedKeyRefusesABadKey proves that stagedKey refuses a sweep ID or a
// namespace that makes a key that is not a blob key, with no help from write,
// the blob store or CompleteScan.
func TestStagedKeyRefusesABadKey(t *testing.T) {
	t.Parallel()

	claim := durable.Claim{Operation: "op-1", Owner: "runner-1", Token: 7, ExpiresAt: time.Time{}}

	cases := []struct {
		name  string
		ns    namespace.Name
		sweep string
	}{
		{"a sweep ID with a parent element", "acme", ".."},
		{"a sweep ID with a path element", "acme", "../escape"},
		{"an empty sweep ID", "acme", ""},
		{"a namespace with a parent element", "..", "scn-1"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			key, err := stagedKey(tc.ns, tc.sweep, claim)
			if !errors.Is(err, runner.ErrInvalid) {
				t.Fatalf("stagedKey(%q, %q) = %q, %v, want runner.ErrInvalid", tc.ns, tc.sweep, key, err)
			}

			if key != "" {
				t.Fatalf("stagedKey(%q, %q) key = %q, want no key", tc.ns, tc.sweep, key)
			}
		})
	}
}

// runWriteBadKey proves that write refuses a key that is not a blob key before
// it reads the report or stores a blob, with no help from stagedKey or the blob
// store.
func runWriteBadKey(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)

	scope, err := secret.NewScope(seed.name, string(seed.claim.Operation))
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	// The body fails the test when write reads it: a bad key stores no byte.
	_, err = seed.store.write(t.Context(), reportInput{
		key: "../escape", scope: scope,
		reader: unreadReport{t: t}, target: reportTarget(),
	})
	if !errors.Is(err, runner.ErrInvalid) {
		t.Fatalf("write with the key ../escape = %v, want runner.ErrInvalid", err)
	}

	if n := reportBlobs(t, f, seed); n != 0 {
		t.Fatalf("report blobs = %d after a bad key, want 0", n)
	}
}

// reportRecord is a valid record line of the aws target, with its newline.
const reportRecord = `{"provider":"aws","id":"arn:aws:s3:::bucket","type":"AWS::S3::Bucket","name":"bucket"}` + "\n"

// reportTarget is the aws target of the sweep tests.
func reportTarget() unmanaged.Target {
	return unmanaged.Target{
		Namespace: "acme", Name: "aws", Pool: "sweepers",
		Scopes:  []unmanaged.TargetScope{{Provider: "aws", Scope: "111111111111", Regions: nil}},
		Command: []string{"inventory-sweep"}, Every: 24 * time.Hour, Timeout: 0, Enabled: true,
		ID: "",
	}
}

// recordWithTags returns one valid record line whose tags hold n entries.
func recordWithTags(n int) string {
	tags := make([]string, 0, n)

	for i := range n {
		tags = append(tags, fmt.Sprintf(`"tag-%03d":"value-%03d"`, i, i))
	}

	return `{"provider":"aws","id":"arn:aws:s3:::bucket","type":"AWS::S3::Bucket","name":"bucket",` +
		`"tags":{` + strings.Join(tags, ",") + `}}` + "\n"
}

// recordWithTag returns one record line whose tags hold one entry with the
// key and the value.
func recordWithTag(key, value string) string {
	return `{"provider":"aws","id":"arn:aws:s3:::bucket","type":"AWS::S3::Bucket","name":"bucket",` +
		`"tags":{` + fmt.Sprintf("%q:%q", key, value) + `}}` + "\n"
}

// headerWithScopes returns a valid header line whose scopes hold n scopes of
// the aws provider.
func headerWithScopes(n int) string {
	scopes := make([]string, 0, n)

	for i := range n {
		scopes = append(scopes, fmt.Sprintf(`{"provider":"aws","scope":"%012d","complete":true}`, i))
	}

	return `{"format":"opendustpan-sweep-report","version":1,"scopes":[` + strings.Join(scopes, ",") + `]}` + "\n"
}

// TestSweepReportReader is the hostile table of the checking reader of a
// report: each bound and each line rule, with small bounds.
func TestSweepReportReader(t *testing.T) {
	t.Parallel()

	header := reportHeader + "\n"
	long := header + strings.Repeat("x", unmanaged.MaxLineBytes+1)

	cases := []struct {
		name       string
		body       string
		maxBytes   int64
		maxRecords int
		want       error
	}{
		{"a valid report", header + reportRecord + "\n", 1 << 20, 10, nil},
		{"a report with no newline at the end", header + strings.TrimSuffix(reportRecord, "\n"), 1 << 20, 10, nil},
		{"an empty report", "", 1 << 20, 10, unmanaged.ErrInvalidReport},
		{"a blank first line", "\n" + header, 1 << 20, 10, unmanaged.ErrInvalidReport},
		{"a record as the first line", reportRecord, 1 << 20, 10, unmanaged.ErrInvalidReport},
		{"a malformed record", header + "{not json}\n", 1 << 20, 10, unmanaged.ErrInvalidReport},
		{"a report above the byte bound", header + reportRecord, int64(len(header)), 10, runner.ErrReportTooLarge},
		{"a report above the record bound", header + reportRecord + reportRecord, 1 << 20, 1, runner.ErrReportTooLarge},
		{"a line above the line bound", long, 1 << 30, 10, runner.ErrReportTooLarge},
		{
			// One tag more than the cap refuses the record, and the reader
			// gives no byte of it.
			name: "a record above the tag cap", body: header + recordWithTags(unmanaged.MaxTags+1),
			maxBytes: 1 << 20, maxRecords: 10, want: unmanaged.ErrInvalidReport,
		},
		{
			name: "a record at the tag cap", body: header + recordWithTags(unmanaged.MaxTags),
			maxBytes: 1 << 20, maxRecords: 10, want: nil,
		},
		{
			// One scope more than the cap refuses the header, and the reader
			// gives no byte of it.
			name: "a header above the scope cap", body: headerWithScopes(unmanaged.MaxReportScopes + 1),
			maxBytes: 1 << 20, maxRecords: 10, want: unmanaged.ErrInvalidReport,
		},
		{
			name:     "a record with a tag key above the bound",
			body:     header + recordWithTag(strings.Repeat("k", unmanaged.MaxTagKeyBytes+1), "v"),
			maxBytes: 1 << 20, maxRecords: 10, want: unmanaged.ErrInvalidReport,
		},
		{
			name:     "a record with a tag value above the bound",
			body:     header + recordWithTag("k", strings.Repeat("v", unmanaged.MaxTagValueBytes+1)),
			maxBytes: 1 << 20, maxRecords: 10, want: unmanaged.ErrInvalidReport,
		},
		{
			name: "a record with a tag key and value at the bound",
			body: header + recordWithTag(
				strings.Repeat("k", unmanaged.MaxTagKeyBytes), strings.Repeat("v", unmanaged.MaxTagValueBytes),
			),
			maxBytes: 1 << 20, maxRecords: 10, want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newReportReader(strings.NewReader(tc.body), reportTarget(), tc.maxBytes, tc.maxRecords)
			requireReportRead(t, r, tc.body, tc.want)
		})
	}
}

// requireReportRead reads r to its end and fails the test when the read does
// not give want, or when a valid read does not give the whole body.
func requireReportRead(t *testing.T, r *reportReader, body string, want error) {
	t.Helper()

	got, err := io.ReadAll(r)
	if want != nil {
		if !errors.Is(err, want) {
			t.Fatalf("read = %v, want %v", err, want)
		}

		if r.finished() {
			t.Fatal("finished after a refusal, want not finished")
		}

		return
	}

	if err != nil {
		t.Fatalf("read = %v, want nil", err)
	}

	if string(got) != body || !r.finished() {
		t.Fatalf("read %q (finished %v), want %q and finished", got, r.finished(), body)
	}
}

// TestSweepScopeReader is the hostile table of the scope reader of the sweeps:
// a kind that is not a sweep kind, a sweep kind with no pool ID and a kind
// that names no pool are refused, and a sweep kind of a pool gives the stored
// pool and the current fence of its namespace.
func TestSweepScopeReader(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)
	name, _, pool := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, name)
	scopes := newSweepScopeReader(f.store.Runners(), f.svc.namespaces)

	cases := []struct {
		name string
		kind durable.Kind
		want error
	}{
		{"a job kind", "job.run", runner.ErrInvalid},
		{"an empty kind", "", runner.ErrInvalid},
		{"the sweep prefix with no pool ID", durable.Kind(runner.SweepKindPrefix), runner.ErrInvalid},
		{"the sweep prefix inside the kind", durable.Kind("x" + runner.SweepKindPrefix + pool), runner.ErrInvalid},
		{"a pool ID with no sweep prefix", durable.Kind(pool), runner.ErrInvalid},
		{"an unknown pool", runner.SweepKind("pool-unknown"), runner.ErrNotFound},
		{"the sweep kind of the pool", runner.SweepKind(pool), nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if tc.want != nil {
				requireScopeRefused(t, scopes, tc.kind, tc.want)

				return
			}

			got, gotFence, err := scopes.Scope(t.Context(), tc.kind)
			if err != nil {
				t.Fatalf("Scope(%q): %v", tc.kind, err)
			}

			if got.ID != pool || got.Namespace != name || got.Purpose != runner.PurposeSweeps {
				t.Fatalf("Scope(%q) pool = %+v, want the sweep pool %s of %s", tc.kind, got, pool, name)
			}

			if gotFence != fence {
				t.Fatalf("Scope(%q) fence = %+v, want %+v", tc.kind, gotFence, fence)
			}
		})
	}
}

// requireScopeRefused fails the test when Scope does not refuse kind with
// want, or when it gives a pool or a fence with the refusal.
func requireScopeRefused(t *testing.T, scopes *sweepScopeReader, kind durable.Kind, want error) {
	t.Helper()

	got, gotFence, err := scopes.Scope(t.Context(), kind)
	if !errors.Is(err, want) {
		t.Fatalf("Scope(%q) = %v, want %v", kind, err, want)
	}

	if got.ID != "" || gotFence != (namespace.Fence{Namespace: "", FailoverVersion: 0}) {
		t.Fatalf("Scope(%q) = %+v, %+v with a refusal, want zero values", kind, got, gotFence)
	}
}

// TestSweepScopeReaderFence proves that Fence gives the current fence of a
// namespace and refuses a namespace that does not exist.
func TestSweepScopeReaderFence(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)
	scopes := newSweepScopeReader(f.store.Runners(), f.svc.namespaces)

	got, err := scopes.Fence(t.Context(), "acme")
	if err != nil {
		t.Fatalf("Fence(acme): %v", err)
	}

	if want := namespaceFence(t, f, "acme"); got != want {
		t.Fatalf("Fence(acme) = %+v, want %+v", got, want)
	}

	got, err = scopes.Fence(t.Context(), "missing")
	if !errors.Is(err, namespace.ErrNotFound) {
		t.Fatalf("Fence(missing) = %+v, %v, want namespace.ErrNotFound", got, err)
	}
}

// errCutStream is the read error of a report stream that the network cut.
var errCutStream = errors.New("stream cut")

// reportBlobs returns the number of report blobs of the sweep of the seed.
func reportBlobs(t *testing.T, f sweepFixture, seed reportSeed) int {
	t.Helper()

	page, err := f.blobs.ListPage(t.Context(), blob.PageRequest{
		Prefix: unmanaged.SweepReportPrefix(seed.name.String(), seed.sweep), After: "", Limit: blob.MaxPageLimit,
	})
	if err != nil {
		t.Fatalf("list report blobs: %v", err)
	}

	return len(page.Objects)
}

// requireRefusedReport fails the test when the report body is not refused, when
// a report blob remains, when the sweep did not fail, or when the fail of the
// sweep wrote no audit entry for the runner.
func requireRefusedReport(t *testing.T, f sweepFixture, seed reportSeed, body io.Reader) {
	t.Helper()

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, body)
	if err == nil {
		t.Fatal("StoreSweepReport: nil error, want a refusal")
	}

	requireSweepFailed(t, f, seed)
}

// requireSweepFailed fails the test when the sweep of the seed did not fail,
// when a report blob remains, or when the audit log holds not exactly one
// report entry of the runner with the outcome of a failure. A refused report
// fails the sweep, so its claim does not stay open.
func requireSweepFailed(t *testing.T, f sweepFixture, seed reportSeed) {
	t.Helper()

	if n := reportBlobs(t, f, seed); n != 0 {
		t.Fatalf("report blobs = %d after a refusal, want 0", n)
	}

	scan, err := f.store.UnmanagedScans().Scan(t.Context(), seed.name, seed.sweep)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}

	if scan.Status != unmanaged.ScanFailed {
		t.Fatalf("status = %q after a refusal, want failed", scan.Status)
	}

	listing, err := f.store.List(t.Context(), seed.name, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("audit entries: %v", err)
	}

	found := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action != "runner.sweep.report" {
			continue
		}

		found++

		if e.Outcome != audit.OutcomeFailure || e.Subject != seed.claim.Owner || e.Reason == "" {
			t.Fatalf("fail entry = %+v, want the runner as the subject, the failure outcome and a reason", *e)
		}
	}

	if found != 1 {
		t.Fatalf("sweep report entries = %d after a refusal, want 1 in %+v", found, listing.Entries)
	}
}

func runNoHeader(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(""))
	if !errors.Is(err, unmanaged.ErrInvalidReport) {
		t.Fatalf("StoreSweepReport with no header = %v, want ErrInvalidReport", err)
	}

	// A report with no header refuses the report and fails the sweep.
	requireSweepFailed(t, f, seed)
}

// runOversizedHeader sends a first line above the line bound, so the header
// read refuses it before the parser sees a line.
func runOversizedHeader(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)

	err := seed.store.StoreSweepReport(
		t.Context(), seed.claim, seed.fence, strings.NewReader(strings.Repeat("x", unmanaged.MaxLineBytes+1)),
	)
	if !errors.Is(err, runner.ErrReportTooLarge) {
		t.Fatalf("StoreSweepReport with a header above the bound = %v, want ErrReportTooLarge", err)
	}

	requireSweepFailed(t, f, seed)
}

// runBlankLineBeforeHeader sends an empty first line before a valid header:
// the first line must be the header.
func runBlankLineBeforeHeader(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader("\n"+reportBody()))
	if !errors.Is(err, unmanaged.ErrInvalidReport) {
		t.Fatalf("StoreSweepReport with a blank first line = %v, want ErrInvalidReport", err)
	}

	requireSweepFailed(t, f, seed)
}

func runBlankFirstLine(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	body := "\n" + `{"provider":"aws","id":"arn:aws:s3:::bucket","type":"AWS::S3::Bucket","name":"bucket"}` + "\n"

	requireRefusedReport(t, f, seed, strings.NewReader(body))
}

func runLateMalformedLine(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	requireRefusedReport(t, f, seed, strings.NewReader(reportBody()+"{not json}\n"))
}

func runCutStream(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	body := io.MultiReader(strings.NewReader(reportBody()), iotest.ErrReader(errCutStream))

	requireRefusedReport(t, f, seed, body)
}

// runCancelledContext proves that a context canceled in the middle of the
// stream writes one fail entry and leaves no staged blob.
func runCancelledContext(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)

	// Create a context that we can cancel after the header is read.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// Create a reader that cancels the context after the first record.
	body := &cancellingReader{
		r:       strings.NewReader(reportBody()),
		cancel:  cancel,
		trigger: `{"provider":"aws","id":"arn:aws:s3:::bucket","type":"AWS::S3::Bucket","name":"bucket"}`,
		hit:     false,
	}

	err := seed.store.StoreSweepReport(ctx, seed.claim, seed.fence, body)
	if err == nil {
		t.Fatal("StoreSweepReport with canceled context: nil error, want an error")
	}

	// The sweep should be failed.
	requireSweepFailed(t, f, seed)

	// The staged blob should not exist.
	if n := reportBlobs(t, f, seed); n != 0 {
		t.Fatalf("report blobs = %d after context cancellation, want 0", n)
	}
}

// cancellingReader wraps a reader and cancels the context after the trigger
// string is read.
type cancellingReader struct {
	r       io.Reader
	cancel  context.CancelFunc
	trigger string
	hit     bool
}

func (c *cancellingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if !c.hit && n > 0 {
		data := string(p[:n])
		if strings.Contains(data, c.trigger) {
			c.hit = true
			c.cancel()
		}
	}

	if err == nil {
		return n, nil
	}

	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}

	return n, fmt.Errorf("read the report body: %w", err)
}

// shortBlobs is a blob store that stores only the first bytes of each object
// and stops the read there.
type shortBlobs struct {
	blob.Store
}

func (s shortBlobs) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	return s.Store.Put(ctx, key, io.LimitReader(r, 16))
}

func runShortBlobStore(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	seed.store = newSweepReportStore(sweepReportPorts{
		blobs: shortBlobs{Store: f.blobs}, secrets: f.svc.secrets, scans: f.store.UnmanagedScans(),
		operations: f.store.DurableOperations(), pools: f.store.Runners(),
	}, fixtureDenials(f))

	requireRefusedReport(t, f, seed, strings.NewReader(reportBody()))
}

// errPutFailed is the error of a blob store that refuses each write.
var errPutFailed = errors.New("blob store refused the write")

// failBlobs is a blob store whose Put fails before it stores a byte.
type failBlobs struct {
	blob.Store
}

func (f failBlobs) Put(context.Context, blob.Key, io.Reader) error {
	return errPutFailed
}

// runFailingBlobStore proves that a blob store whose write fails refuses the
// report, leaves no blob and fails the sweep under the live claim.
func runFailingBlobStore(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	seed.store = newSweepReportStore(sweepReportPorts{
		blobs: failBlobs{Store: f.blobs}, secrets: f.svc.secrets, scans: f.store.UnmanagedScans(),
		operations: f.store.DurableOperations(), pools: f.store.Runners(),
	}, fixtureDenials(f))

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(reportBody()))
	if err == nil || !errors.Is(err, errPutFailed) || !strings.Contains(err.Error(), "write the sweep report blob") {
		t.Fatalf("StoreSweepReport with a failing blob store = %v, want the write error of the blob", err)
	}

	requireSweepFailed(t, f, seed)
}

// badIDScans is a scan store that returns a sweep with an invalid ID.
type badIDScans struct {
	unmanaged.ScanStore
}

func (b badIDScans) Scan(_ context.Context, _ namespace.Name, _ string) (unmanaged.Scan, error) {
	// Return a sweep with an invalid ID that will cause stagedKey to fail.
	return unmanaged.Scan{
		CreatedAt: time.Time{},
		EndedAt:   time.Time{},
		ID:        "../escape", // Invalid ID that makes the key invalid
		Namespace: "",
		Target:    "aws",
		Kind:      unmanaged.ScanCloud,
		Status:    unmanaged.ScanRunning,
		StartedBy: "",
		Reason:    "",
		Scopes: []unmanaged.ReportScope{{
			Provider: "aws", Scope: "111111111111", Error: "", Regions: nil, Complete: true,
		}},
		Counts:   zeroCounts(),
		TargetID: "utg-aws",
	}, nil
}

func (b badIDScans) Targets(_ context.Context, _ namespace.Name) ([]unmanaged.Target, error) {
	return []unmanaged.Target{{
		Namespace: "acme",
		Name:      "aws",
		Pool:      "sweepers",
		Scopes: []unmanaged.TargetScope{{
			Provider: "aws", Scope: "111111111111", Regions: nil,
		}},
		Command: []string{"inventory-sweep"},
		Every:   24 * time.Hour,
		Timeout: 0,
		Enabled: true,
		ID:      "utg-aws",
	}}, nil
}

// testDenials returns a sweepDenials that logs to the test output.
func testDenials(t *testing.T, f sweepFixture) *sweepDenials {
	t.Helper()

	logger := slog.New(slog.NewTextHandler(&testWriter{t: t}, &slog.HandlerOptions{Level: slog.LevelDebug}))

	return newSweepDenials(f.store, f.clock.Now, logger).
		withServer(f.store).
		withHome(&sweepHome{
			operations: f.store.DurableOperations(),
			scopes:     newSweepScopeReader(f.store.Runners(), f.svc.namespaces),
		})
}

// runStagedKeyRefusal proves that when stagedKey refuses a key, the function
// returns the error, writes no blob, fails the sweep of the claim and writes
// one fail entry, as a refused report does.
func runStagedKeyRefusal(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	// The scan store returns a sweep row with an ID that makes the staged key
	// not valid.
	seed.store = newSweepReportStore(sweepReportPorts{
		blobs: f.blobs, secrets: f.svc.secrets, scans: badIDScans{ScanStore: f.store.UnmanagedScans()},
		operations: f.store.DurableOperations(), pools: f.store.Runners(),
	}, testDenials(t, f))

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(reportBody()))
	if !errors.Is(err, runner.ErrInvalid) {
		t.Fatalf("StoreSweepReport with bad sweep ID = %v, want runner.ErrInvalid", err)
	}

	requireSweepFailed(t, f, seed)
}

// testWriter writes to the test log.
type testWriter struct {
	t *testing.T
}

func (w *testWriter) Write(p []byte) (int, error) {
	w.t.Log(string(p))
	return len(p), nil
}

func runStoredReportBlob(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(reportBody()))
	if err != nil {
		t.Fatalf("StoreSweepReport: %v", err)
	}

	if n := reportBlobs(t, f, seed); n != 1 {
		t.Fatalf("report blobs = %d, want 1", n)
	}
}

// plainTagValue is distinctive tag text of the encrypted blob case: the
// stored blob must hold none of it in plain text.
const plainTagValue = "plain-tag-team-encrypted-check-7f3a"

// taggedReportBody returns a valid report with one record that carries the
// distinctive tag text.
func taggedReportBody() string {
	return strings.Join([]string{
		reportHeader,
		`{"provider":"aws","id":"arn:aws:s3:::bucket","type":"AWS::S3::Bucket","name":"bucket",` +
			`"tags":{"team":"` + plainTagValue + `"}}`,
		"",
	}, "\n")
}

// storedReportBytes returns the bytes of the one report blob of the seed.
func storedReportBytes(t *testing.T, f sweepFixture, seed reportSeed) []byte {
	t.Helper()

	page, err := f.blobs.ListPage(t.Context(), blob.PageRequest{
		Prefix: unmanaged.SweepReportPrefix(seed.name.String(), seed.sweep), After: "", Limit: blob.MaxPageLimit,
	})
	if err != nil {
		t.Fatalf("list report blobs: %v", err)
	}

	if len(page.Objects) != 1 {
		t.Fatalf("report blobs = %d, want 1", len(page.Objects))
	}

	rc, err := f.blobs.Get(t.Context(), page.Objects[0].Key)
	if err != nil {
		t.Fatalf("get report blob: %v", err)
	}

	defer func() {
		if closeErr := rc.Close(); closeErr != nil {
			t.Errorf("close report blob: %v", closeErr)
		}
	}()

	out, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read report blob: %v", err)
	}

	return out
}

// runStoredReportEncrypted proves the valid report stored encrypted scenario:
// the server stores the stream encrypted, so the stored blob holds no plain
// tag text.
func runStoredReportEncrypted(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(taggedReportBody()))
	if err != nil {
		t.Fatalf("StoreSweepReport: %v", err)
	}

	stored := storedReportBytes(t, f, seed)
	if strings.Contains(string(stored), plainTagValue) {
		t.Fatalf("stored blob holds plain tag text %q", plainTagValue)
	}
}

func TestOpenSweepReportRefusalWritesDenial(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)

	cases := []struct {
		name string
		run  func(t *testing.T, f sweepFixture)
	}{
		{"unreadable operation", runOpenReportOperationNotReadable},
		{"unreadable sweep", runOpenReportSweepNotReadable},
		{"scope error", runOpenReportScopeError},
		{"unreadable report key", runOpenReportKeyNotReadable},
		{"bad blob key", runOpenReportBadBlobKey},
		{"decrypt failure", runOpenReportDecryptFailure},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.run(t, f)
		})
	}
}

func runOpenReportOperationNotReadable(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	store := newSweepReportStore(sweepReportPorts{
		blobs: f.blobs, secrets: f.svc.secrets, scans: f.store.UnmanagedScans(), operations: failingOps{},
		pools: f.store.Runners(),
	}, fixtureDenials(f))

	_, err := store.OpenSweepReport(t.Context(), seed.name, seed.claim.Operation)
	if !errors.Is(err, errReadRefused) {
		t.Fatalf("OpenSweepReport with an unreadable operation = %v, want the read error", err)
	}

	requireDenial(t, f, seed.name, "unknown-runner", 1)
}

func runOpenReportSweepNotReadable(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	store := newSweepReportStore(sweepReportPorts{
		blobs: f.blobs, secrets: f.svc.secrets, scans: failingScanRead{ScanStore: f.store.UnmanagedScans()},
		operations: f.store.DurableOperations(), pools: f.store.Runners(),
	}, fixtureDenials(f))

	_, err := store.OpenSweepReport(t.Context(), seed.name, seed.claim.Operation)
	if !errors.Is(err, errReadRefused) {
		t.Fatalf("OpenSweepReport with an unreadable sweep = %v, want the read error", err)
	}

	requireDenial(t, f, seed.name, seed.claim.Owner, 1)
}

type foreignOpReader struct {
	op durable.Operation
}

func (r foreignOpReader) Get(context.Context, durable.ID) (durable.Operation, error) {
	return r.op, nil
}

type unreadableReportKey struct {
	unmanaged.ScanStore
}

func (unreadableReportKey) ScanReportKey(context.Context, namespace.Name, string) (string, error) {
	return "", errReadRefused
}

func runOpenReportKeyNotReadable(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	seed.store.scans = unreadableReportKey{ScanStore: f.store.UnmanagedScans()}
	r, err := seed.store.OpenSweepReport(t.Context(), seed.name, seed.claim.Operation)
	if r != nil {
		closeReport(t, r)
		t.Fatal("opened a report without reading its key")
	}
	if !errors.Is(err, errReadRefused) {
		t.Fatalf("OpenSweepReport = %v, want the key read error", err)
	}

	requireDenial(t, f, seed.name, seed.claim.Owner, 1)
}

type badReportKeyScans struct {
	unmanaged.ScanStore
}

func (badReportKeyScans) ScanReportKey(context.Context, namespace.Name, string) (string, error) {
	return "../escape", nil
}

func runOpenReportBadBlobKey(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	store := newSweepReportStore(sweepReportPorts{
		blobs: f.blobs, secrets: f.svc.secrets, scans: badReportKeyScans{ScanStore: f.store.UnmanagedScans()},
		operations: f.store.DurableOperations(), pools: f.store.Runners(),
	}, fixtureDenials(f))

	_, err := store.OpenSweepReport(t.Context(), seed.name, seed.claim.Operation)
	if !errors.Is(err, unmanaged.ErrInvalidReport) {
		t.Fatalf("OpenSweepReport with a bad blob key = %v, want ErrInvalidReport", err)
	}

	requireDenial(t, f, seed.name, seed.claim.Owner, 1)
}

type fixedScanStore struct {
	unmanaged.ScanStore

	scan unmanaged.Scan
}

func (s fixedScanStore) Scan(context.Context, namespace.Name, string) (unmanaged.Scan, error) {
	return s.scan, nil
}

func runOpenReportScopeError(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	op, err := f.store.DurableOperations().Get(t.Context(), seed.claim.Operation)
	if err != nil {
		t.Fatalf("get operation: %v", err)
	}

	scan, err := f.store.UnmanagedScans().Scan(t.Context(), seed.name, seed.sweep)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}

	badOp := op
	badOp.Key = "other-sweep"
	store := newSweepReportStore(sweepReportPorts{
		blobs: f.blobs, secrets: f.svc.secrets,
		scans:      fixedScanStore{ScanStore: f.store.UnmanagedScans(), scan: scan},
		operations: foreignOpReader{op: badOp}, pools: f.store.Runners(),
	}, fixtureDenials(f))

	_, err = store.OpenSweepReport(t.Context(), seed.name, seed.claim.Operation)
	if !errors.Is(err, runner.ErrInvalid) {
		t.Fatalf("OpenSweepReport with a scope error = %v, want runner.ErrInvalid", err)
	}

	requireDenial(t, f, seed.name, seed.claim.Owner, 1)
}

func runOpenReportDecryptFailure(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	scope, err := secret.NewScope(seed.name, "op-other")
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	ct, err := f.svc.secrets.Encrypt(t.Context(), scope, [][]byte{[]byte(reportBody())})
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}

	key := unmanaged.SweepReportPrefix(seed.name.String(), seed.sweep) + "bad"
	err = f.blobs.Put(t.Context(), blob.Key(key), strings.NewReader(string(ct[0])))
	if err != nil {
		t.Fatalf("put: %v", err)
	}

	_, err = f.store.UnmanagedScans().CompleteScan(t.Context(), unmanaged.ScanCompletion{
		Namespace: seed.name, ID: seed.sweep, Claim: seed.claim, Event: unmanaged.ScanEventUploaded,
		ReportKey: key,
		Update: unmanaged.ScanUpdate{
			Scopes: []unmanaged.ReportScope{{
				Provider: "aws",
				Scope:    "111111111111",
				Error:    "",
				Regions:  nil,
				Complete: false,
			}},
			Counts: nil,
			Reason: "",
		},
	}, seed.fence, audit.Entry{
		At: f.clock.Now(), Namespace: seed.name, Subject: seed.claim.Owner, IDPSubject: "", TokenID: "",
		Action: "namespace:complete-sweep", Object: seed.name.String(), Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: seed.fence.FailoverVersion, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	})
	if err != nil {
		t.Fatalf("complete with other key: %v", err)
	}

	store := newSweepReportStore(sweepReportPorts{
		blobs: f.blobs, secrets: f.svc.secrets, scans: f.store.UnmanagedScans(),
		operations: f.store.DurableOperations(), pools: f.store.Runners(),
	}, fixtureDenials(f))

	_, err = store.OpenSweepReport(t.Context(), seed.name, seed.claim.Operation)
	if !errors.Is(err, secret.ErrDecrypt) {
		t.Fatalf("OpenSweepReport with a decrypt failure = %v, want secret.ErrDecrypt", err)
	}

	requireDenial(t, f, seed.name, "unknown-runner", 1)
}

// TestUnknownReportVersionFailsTheSweep proves that a report whose header
// names an unknown version is refused through StoreSweepReport: the server
// answers ErrInvalidReport, the sweep ends failed and one audit entry is
// written.
func TestUnknownReportVersionFailsTheSweep(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)
	seed := seedReportSweep(t, f)

	body := `{"format":"opendustpan-sweep-report","version":99,` +
		`"scopes":[{"provider":"aws","scope":"111111111111"}]}` + "\n"

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(body))
	if !errors.Is(err, unmanaged.ErrInvalidReport) {
		t.Fatalf("StoreSweepReport with an unknown version = %v, want ErrInvalidReport", err)
	}

	requireSweepFailed(t, f, seed)
}

// countingPuts is a blob store that counts each Put that reaches it.
type countingPuts struct {
	blob.Store

	puts int
}

func (c *countingPuts) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	c.puts++

	return c.Store.Put(ctx, key, r)
}

// TestBadHeaderCreatesNoBlob proves that a refused header creates no blob:
// the intake reads and checks the header before it calls blobs.Put, so a bad
// header reaches no Put.
func TestBadHeaderCreatesNoBlob(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want error
	}{
		{
			name: "scope outside the target",
			body: `{"format":"opendustpan-sweep-report","version":1,` +
				`"scopes":[{"provider":"aws","scope":"999999999999"}]}` + "\n",
			want: nil,
		},
		{name: "empty body", body: "", want: errNoReportHeader},
		{name: "empty first line", body: "\n", want: errNoReportHeader},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newSweepFixture(t)
			seed := seedReportSweep(t, f)

			counting := &countingPuts{Store: f.blobs, puts: 0}
			seed.store.blobs = counting

			err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(tt.body))
			if err == nil {
				t.Fatal("StoreSweepReport with a refused header: nil error, want a refusal")
			}

			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("StoreSweepReport error = %v, want %v", err, tt.want)
			}

			if counting.puts != 0 {
				t.Fatalf("blob puts after a refused header = %d, want 0", counting.puts)
			}

			requireSweepFailed(t, f, seed)
		})
	}
}

// anyPoolStore returns a valid sweep pool of one namespace for every ID,
// the empty ID too. It stands for a pool store that does not refuse a bad ID,
// so a test reaches the layer above it.
type anyPoolStore struct {
	runner.PoolStore

	ns namespace.Name
}

func (a anyPoolStore) Pool(_ context.Context, id string) (runner.Pool, error) {
	var p runner.Pool

	p.ID = id
	p.Namespace = a.ns
	p.Purpose = runner.PurposeSweeps

	return p, nil
}

// operationOfKind returns an operation that has only the kind set.
func operationOfKind(kind durable.Kind) durable.Operation {
	var op durable.Operation

	op.Kind = kind

	return op
}

// TestCheckSweepPoolRefusesBadKind proves that checkSweepPool refuses the kind
// of an operation that is not a sweep kind, with no help from the pool store:
// the fake store accepts every ID.
func TestCheckSweepPoolRefusesBadKind(t *testing.T) {
	t.Parallel()

	ns := namespace.Name("acme")
	var store sweepReportStore

	store.pools = anyPoolStore{PoolStore: nil, ns: ns}
	fence := namespace.Fence{Namespace: ns, FailoverVersion: 1}

	tests := []struct {
		name string
		kind durable.Kind
	}{
		{name: "kind of another form", kind: durable.Kind("runner.job")},
		{name: "sweep prefix with an empty ID", kind: durable.Kind(runner.SweepKindPrefix)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := store.checkSweepPool(t.Context(), operationOfKind(tt.kind), fence)
			if !errors.Is(err, durable.ErrClaimLost) {
				t.Fatalf("checkSweepPool(%q) = %v, want ErrClaimLost", tt.kind, err)
			}
		})
	}

	// Control: a sweep kind with an ID passes, so the refusals above come from the kind.
	good := operationOfKind(durable.Kind(runner.SweepKindPrefix + "pool-1"))
	if err := store.checkSweepPool(t.Context(), good, fence); err != nil {
		t.Fatalf("checkSweepPool with a sweep kind = %v, want nil", err)
	}
}

// poolIDOfClaim returns the pool ID of the operation of the claim, from its
// sweep kind.
func poolIDOfClaim(t *testing.T, f sweepFixture, seed reportSeed) string {
	t.Helper()

	op, err := f.store.DurableOperations().Get(t.Context(), seed.claim.Operation)
	if err != nil {
		t.Fatalf("get operation: %v", err)
	}

	id, ok := strings.CutPrefix(string(op.Kind), string(runner.SweepKindPrefix))
	if !ok || id == "" {
		t.Fatalf("operation kind %q is not a sweep kind", op.Kind)
	}

	return id
}

// setPoolPurpose sets the purpose of the pool id with direct SQL, as a row
// of another version would bring it in. The update route of the pool can
// change the purpose too; the test writes the row directly.
func setPoolPurpose(t *testing.T, f sweepFixture, id, purpose string) {
	t.Helper()

	raw, err := sql.Open("sqlite3", "file:"+f.dbPath+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	defer func() {
		if closeErr := raw.Close(); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	}()

	_, err = raw.ExecContext(t.Context(), `UPDATE runner_pools SET purpose = ? WHERE id = ?`, purpose, id)
	if err != nil {
		t.Fatalf("change the purpose of pool %s: %v", id, err)
	}
}

// movePoolToNamespace moves the pool id to the namespace other with direct
// SQL, as a row of another version would bring it in. The pool API never
// changes the namespace of a pool.
func movePoolToNamespace(t *testing.T, f sweepFixture, id string, other namespace.Name) {
	t.Helper()

	raw, err := sql.Open("sqlite3", "file:"+f.dbPath+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	defer func() {
		if closeErr := raw.Close(); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	}()

	_, err = raw.ExecContext(
		t.Context(), `UPDATE runner_pools SET namespace_id = (SELECT id FROM namespaces WHERE name = ?) WHERE id = ?`,
		other.String(), id,
	)
	if err != nil {
		t.Fatalf("move pool %s to %s: %v", id, other, err)
	}
}

// setOperationKind sets the kind of the operation of the claim with direct
// SQL, as a row of another version would bring it in. The durable API never
// changes the kind of an operation.
func setOperationKind(t *testing.T, f sweepFixture, seed reportSeed, kind string) {
	t.Helper()

	raw, err := sql.Open("sqlite3", "file:"+f.dbPath+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	defer func() {
		if closeErr := raw.Close(); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	}()

	_, err = raw.ExecContext(
		t.Context(), `UPDATE durable_operations SET kind = ? WHERE id = ?`, kind, string(seed.claim.Operation),
	)
	if err != nil {
		t.Fatalf("change the kind of operation %s: %v", seed.claim.Operation, err)
	}
}

// TestReportPoolCheckedAtIntake is the hostile table of the pool check at
// intake: the intake reads the stored pool of the claim and refuses the
// report with durable.ErrClaimLost when the pool is no longer a pool of the
// namespace with the sweep purpose, when the stored kind is not a sweep kind,
// or when the pool of the kind is not readable. Each case fails the sweep and
// writes one audit entry.
func TestReportPoolCheckedAtIntake(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		mutate func(t *testing.T, f sweepFixture, seed reportSeed)
	}{
		{
			"a pool that changed to the jobs purpose",
			func(t *testing.T, f sweepFixture, seed reportSeed) {
				t.Helper()

				setPoolPurpose(t, f, poolIDOfClaim(t, f, seed), string(runner.PurposeJobs))
			},
		},
		{
			"a pool of another namespace",
			func(t *testing.T, f sweepFixture, seed reportSeed) {
				t.Helper()

				other := namespace.Name("other-" + ident.NewID("ns"))
				if _, err := f.svc.namespaces.Create(t.Context(), other); err != nil {
					t.Fatalf("create other namespace: %v", err)
				}

				movePoolToNamespace(t, f, poolIDOfClaim(t, f, seed), other)
			},
		},
		{
			"an operation kind that is not a sweep kind",
			func(t *testing.T, f sweepFixture, seed reportSeed) {
				t.Helper()

				setOperationKind(t, f, seed, "runner.job")
			},
		},
		{
			"a sweep kind of a pool that does not exist",
			func(t *testing.T, f sweepFixture, seed reportSeed) {
				t.Helper()

				setOperationKind(t, f, seed, string(runner.SweepKind("rpl-missing")))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newSweepFixture(t)
			seed := seedReportSweep(t, f)
			tc.mutate(t, f, seed)

			err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(reportBody()))
			if !errors.Is(err, durable.ErrClaimLost) {
				t.Fatalf("StoreSweepReport after the pool changed = %v, want ErrClaimLost", err)
			}

			requireSweepFailed(t, f, seed)
		})
	}
}

// TestSweepReport is the hostile table of the sweep report store: a valid
// report ends the sweep, a scope outside the target is refused, an oversized
// report is refused, a malformed line is refused, a report with no header is
// refused, and the staged blob is dropped when a step fails. The encrypted
// case proves that a valid report is stored encrypted.
func TestSweepReport(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)

	cases := []sweepReportCase{
		{"a valid report ends the sweep", runValidReport},
		{"a scope outside the target is refused", runForeignScope},
		{"a malformed line is refused", runMalformedLine},
		{"an oversized report is refused", runOversizedReport},
		{"a report of a lost claim is refused and writes no blob", runLostClaim},
		{"a report of another owner is refused and writes no blob", runLostClaimOwner},
		{"a report of an expired claim is refused, writes no blob and a denial", runExpiredClaim},
		{"a report of another operation is refused and writes no blob", runLostClaimOperation},
		{"a second upload under one claim keeps the first blob", runSecondUpload},
		{"a report under a stale fence leaves no blob", runStaleFence},
		{"a report whose target is gone fails the sweep", runTargetGone},
		{"a report whose operation is not readable writes a denial", runOperationNotReadable},
		{"a report whose sweep is not readable writes a denial", runSweepNotReadable},
		{"a fail of the sweep after a lost claim writes a denial", runFailAfterLostClaim},
		{"a write with a key that is not a blob key is refused", runWriteBadKey},
		{"a report with no header is refused", runNoHeader},
		{"a header above the line bound is refused", runOversizedHeader},
		{"a blank line before the header is refused", runBlankLineBeforeHeader},
		{"a report with a blank first line is refused", runBlankFirstLine},
		{"a malformed line after a record leaves no blob", runLateMalformedLine},
		{"a cut stream leaves no blob", runCutStream},
		{"a canceled context writes one fail entry and no blob", runCancelledContext},
		{"a blob store that stops early leaves no blob", runShortBlobStore},
		{"a blob store that refuses the write leaves no blob", runFailingBlobStore},
		{"a stagedKey refusal fails the sweep and drops no blob", runStagedKeyRefusal},
		{"a valid report leaves one blob", runStoredReportBlob},
		{"a valid report is stored encrypted", runStoredReportEncrypted},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.run(t, f)
		})
	}
}
