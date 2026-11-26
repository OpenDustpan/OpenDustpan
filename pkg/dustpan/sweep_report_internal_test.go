package dustpan

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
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

	store := newSweepReportStore(
		f.blobs, f.svc.secrets, f.store.UnmanagedScans(), f.store.DurableOperations(),
		slog.New(slog.DiscardHandler),
	)

	// The claimer moves the sweep to running before the report.
	states := newSweepStateStore(f.store.UnmanagedScans(), f.clock.Now)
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

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(reportBody()))
	if err == nil {
		t.Fatal("StoreSweepReport with a lost claim: nil error, want an error")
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
	}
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

// requireRefusedReport fails the test when the report body is not refused with
// unmanaged.ErrInvalidReport, when a report blob remains, or when the sweep
// left the status running.
func requireRefusedReport(t *testing.T, f sweepFixture, seed reportSeed, body io.Reader) {
	t.Helper()

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, body)
	if err == nil {
		t.Fatal("StoreSweepReport: nil error, want a refusal")
	}

	if n := reportBlobs(t, f, seed); n != 0 {
		t.Fatalf("report blobs = %d after a refusal, want 0", n)
	}

	scan, err := f.store.UnmanagedScans().Scan(t.Context(), seed.name, seed.sweep)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}

	if scan.Status != unmanaged.ScanRunning {
		t.Fatalf("status = %q after a refusal, want running", scan.Status)
	}
}

func runNoHeader(t *testing.T, f sweepFixture) {
	t.Helper()

	seed := seedReportSweep(t, f)
	requireRefusedReport(t, f, seed, strings.NewReader(""))

	err := seed.store.StoreSweepReport(t.Context(), seed.claim, seed.fence, strings.NewReader(""))
	if !errors.Is(err, unmanaged.ErrInvalidReport) {
		t.Fatalf("StoreSweepReport with no header = %v, want ErrInvalidReport", err)
	}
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
	seed.store = newSweepReportStore(
		shortBlobs{Store: f.blobs}, f.svc.secrets, f.store.UnmanagedScans(), f.store.DurableOperations(),
		slog.New(slog.DiscardHandler),
	)

	requireRefusedReport(t, f, seed, strings.NewReader(reportBody()))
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
		{"a report of a lost claim is refused", runLostClaim},
		{"a report with no header is refused", runNoHeader},
		{"a report with a blank first line is refused", runBlankFirstLine},
		{"a malformed line after a record leaves no blob", runLateMalformedLine},
		{"a cut stream leaves no blob", runCutStream},
		{"a blob store that stops early leaves no blob", runShortBlobStore},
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
