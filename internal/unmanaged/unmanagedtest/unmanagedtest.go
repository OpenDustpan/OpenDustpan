// Package unmanagedtest is the conformance suite of the ports of package
// unmanaged: the resource index, the findings and the sweeps.
package unmanagedtest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The runner pools that Harness.Namespace makes in each namespace, and their
// purposes.
const (
	// Pool is a pool of the purpose PurposeSweeps.
	Pool = "sweepers"
	// JobPool is a pool of the purpose PurposeJobs. A target refuses it.
	JobPool = "builders"
	// PurposeSweeps is the purpose of a pool that runs sweeps only.
	PurposeSweeps = "sweeps"
	// PurposeJobs is the purpose of a pool that runs jobs only.
	PurposeJobs = "jobs"
)

// Harness is one fresh, empty store for one subtest. The four ports share
// one store, as the SQL adapters do. Namespace makes the namespace name, a
// runner pool Pool and a runner pool JobPool in it, and returns the current
// fence of the namespace. PurgeNamespace deletes the namespace name, as the
// purge of a namespace does after it calls Links.DropNamespace: a later
// Namespace of the same name makes a new namespace with a new ID. A nil
// PurgeNamespace means that the adapter has no purge.
//
// Pool makes a runner pool name in the namespace ns, which exists, with the
// purpose PurposeSweeps or PurposeJobs. Failover raises the failover
// version of the namespace name and returns its new fence; the suite calls it
// from another goroutine, so it returns its error and never stops the test.
// SetPool changes the purpose of the pool name of ns, or deletes the pool when
// purpose is empty, as a restore of another version can leave it. An adapter
// that keeps pools under a foreign key passes the key in its test schema.
//
// RenameNamespace changes the name of the namespace ns to newName and keeps
// its ID. FailAudit makes each later append of an audit entry fail inside the
// write transaction, after the fence check and after the write of the rows.
// ClaimScan makes a live durable claim for the sweep id of ns and returns it;
// the suite uses it for CompleteScan. Audited returns the audit entries that
// the adapter appended for ns, oldest first. OperationState returns the state
// of the durable operation id, and ExtendClaim extends the lease of the claim c
// and returns its error; the suite reads the claim of a sweep after
// CompleteScan with them. Each is nil for an adapter that cannot do it.
type Harness struct {
	Index           unmanaged.Index
	Links           unmanaged.Links
	Findings        unmanaged.FindingStore
	Scans           unmanaged.ScanStore
	Namespace       func(t *testing.T, name string) namespace.Fence
	PurgeNamespace  func(t *testing.T, name string)
	Pool            func(t *testing.T, ns, name, purpose string)
	Failover        func(ctx context.Context, name string) (namespace.Fence, error)
	SetPool         func(t *testing.T, ns, name, purpose string)
	RenameNamespace func(t *testing.T, ns, newName string)
	FailAudit       func(t *testing.T)
	ClaimScan       func(t *testing.T, ns namespace.Name, id string) durable.Claim
	// ClaimScanFor is ClaimScan with the lease of the claim. The suite uses a
	// short lease to end the stored lease while the caller keeps a fresh copy.
	ClaimScanFor   func(t *testing.T, ns namespace.Name, id string, lease time.Duration) durable.Claim
	Audited        func(t *testing.T, ns namespace.Name) []audit.Entry
	OperationState func(t *testing.T, id durable.ID) durable.State
	ExtendClaim    func(t *testing.T, c durable.Claim) error
}

// Factory returns a fresh harness for one subtest.
type Factory func(t *testing.T) Harness

// at returns the time of the fixtures.
func at() time.Time {
	return time.UnixMilli(1_800_000_000_000).UTC()
}

type suiteCase struct {
	name string
	test func(t *testing.T, h Harness)
}

// Run runs every case of the suite.
func Run(t *testing.T, newHarness Factory) {
	t.Helper()

	runCases(t, newHarness, slices.Concat(indexCases(), linkCases(), findingCases(), scanCases(), sweepStoreCases()))
}

// RunSweepStore runs the cases of the findings and of the sweeps. An adapter
// that holds the finding store and the sweep store runs it: the harness
// leaves Index and Links nil, and the sweep store starts the sweeps that the
// finding cases need.
func RunSweepStore(t *testing.T, newHarness Factory) {
	t.Helper()

	runCases(t, newHarness, slices.Concat(findingCases(), scanCases(), sweepStoreCases()))
}

// RunScanStore runs the cases of the sweeps alone. An adapter that holds the
// sweep store runs it, and the harness leaves Index, Links and Findings nil.
func RunScanStore(t *testing.T, newHarness Factory) {
	t.Helper()

	runCases(t, newHarness, slices.Concat(scanCases(), sweepStoreCases()))
}

// runCases runs each case of cases in its own subtest.
func runCases(t *testing.T, newHarness Factory, cases []suiteCase) {
	t.Helper()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newHarness(t))
		})
	}
}

// Unit returns a valid unit of namespace ns with ID id.
func Unit(ns, id string) graph.Unit {
	return graph.Unit{Namespace: namespace.Name(ns), Tool: "opentofu", ID: id}
}

// HostileSQLText returns names that hold SQL text. An adapter test sends each
// one as a namespace name, a target name and a pool name, and checks that the
// store binds it as data and never runs it.
func HostileSQLText() []string {
	return []string{
		`acme'; DROP TABLE unmanaged_targets; --`,
		`x' OR '1'='1`,
		`"); DELETE FROM unmanaged_scans; --`,
		`aws' UNION SELECT name FROM namespaces --`,
	}
}

// AWSKey returns the key of an S3 bucket named name.
func AWSKey(name string) unmanaged.ResourceKey {
	return unmanaged.ResourceKey{Provider: unmanaged.ProviderAWS, ID: "arn:aws:s3:::" + name}
}

func entry(u graph.Unit, keys ...unmanaged.ResourceKey) unmanaged.IndexEntry {
	return unmanaged.IndexEntry{Unit: u, Resource: "aws_s3_bucket.b", Type: "aws_s3_bucket", Keys: keys}
}

func auditOf(ns, action string) audit.Entry {
	return audit.Entry{
		At:            at(),
		Namespace:     namespace.Name(ns),
		Subject:       "user:ada",
		Action:        action,
		IDPSubject:    "",
		TokenID:       "",
		Object:        "",
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       "",
		Kind:          "",
		Outcome:       "",
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

func stale(f namespace.Fence) namespace.Fence {
	return namespace.Fence{Namespace: f.Namespace, FailoverVersion: f.FailoverVersion + 1}
}

func wantErr(t *testing.T, what string, err, want error) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Errorf("%s: %v, want %v", what, err, want)
	}
}

func must(t *testing.T, what string, err error) {
	t.Helper()

	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}
