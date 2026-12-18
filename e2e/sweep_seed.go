//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// sweepSeedAgent is the user agent of the audit entries of the seed.
	sweepSeedAgent = "e2e-sweep-seed"
	// sweepSeedIP is the source address of the audit entries of the seed.
	sweepSeedIP = "192.0.2.1"
	// sweepSeedEvery is the interval of the seeded sweep target.
	sweepSeedEvery = 24 * time.Hour
)

var errNoSweepRows = errors.New("the store keeps no sweep targets or scans")

// sweepSeedStore is the part of a store that the sweep seed uses.
type sweepSeedStore struct {
	getNamespace func(context.Context, namespace.Name) (namespace.Namespace, error)
	scans        unmanaged.ScanStore
	now          func(ctx context.Context) (time.Time, error)
}

// newSweepSeedStore finds the sweep ports of the adapter store st.
func newSweepSeedStore(st namespace.Store) (sweepSeedStore, bool) {
	switch s := st.(type) {
	case *sqlite.Store:
		return sweepSeedStore{getNamespace: s.GetNamespace, scans: s.UnmanagedScans(), now: s.DatabaseNow}, true
	case *postgres.Store:
		return sweepSeedStore{getNamespace: s.GetNamespace, scans: s.UnmanagedScans(), now: s.DatabaseNow}, true
	default:
		return sweepSeedStore{getNamespace: nil, scans: nil, now: nil}, false
	}
}

// SeedSweepTargetAndScan creates the sweep target targetName on the pool
// poolName and starts a cloud sweep. It returns the sweep ID. The pool itself
// is made through the API, so this helper only seeds the target and the scan.
// No API route makes a sweep target, so this is a direct store write. The
// binary server owns its database, so the write runs while the binary is
// stopped.
func (e *Env) SeedSweepTargetAndScan(
	ctx context.Context, tb testing.TB, poolName, targetName string,
) string {
	tb.Helper()

	var sweepID string

	e.withSweepStore(ctx, tb, func(st sweepSeedStore) error {
		id, err := seedSweepTargetAndScan(ctx, st, poolName, targetName)
		sweepID = id

		return err
	})

	return sweepID
}

// SweepStatus reads the status of the sweep sweepID.
func (e *Env) SweepStatus(ctx context.Context, tb testing.TB, sweepID string) string {
	tb.Helper()

	var status string

	e.withSweepStore(ctx, tb, func(st sweepSeedStore) error {
		scan, err := st.scans.Scan(ctx, Namespace, sweepID)
		if err != nil {
			return fmt.Errorf("scan %s: %w", sweepID, err)
		}

		status = string(scan.Status)

		return nil
	})

	return status
}

// withSweepStore runs fn on the store of the environment. The in-process
// server uses its own store. The binary server stops while fn runs on a second
// handle, and starts again after it.
func (e *Env) withSweepStore(ctx context.Context, tb testing.TB, fn func(st sweepSeedStore) error) {
	tb.Helper()

	run := func(st namespace.Store) error {
		rows, ok := newSweepSeedStore(st)
		if !ok {
			return errNoSweepRows
		}

		return fn(rows)
	}

	if e.binPath == "" {
		if err := run(e.inprocess); err != nil {
			tb.Fatalf("sweep store: %v", err)
		}

		return
	}

	e.StopServer(ctx, tb)
	e.writeStopped(ctx, tb, run)
	e.StartServer(ctx, tb)
}

// seedSweepTargetAndScan creates the target targetName on the pool poolName
// and starts a cloud sweep.
func seedSweepTargetAndScan(
	ctx context.Context, st sweepSeedStore, poolName, targetName string,
) (string, error) {
	ns, err := st.getNamespace(ctx, Namespace)
	if err != nil {
		return "", fmt.Errorf("namespace %s: %w", Namespace, err)
	}

	fence := ns.Fence()

	at, err := st.now(ctx)
	if err != nil {
		return "", fmt.Errorf("read the clock of the database: %w", err)
	}

	entry := audit.Entry{
		At: at, Namespace: Namespace, Subject: "admin", IDPSubject: "", TokenID: "",
		Action: "namespace:manage-sweeps", Object: "namespace:" + Namespace, Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: sweepSeedIP, UserAgent: sweepSeedAgent,
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: fence.FailoverVersion, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}

	target := unmanaged.Target{
		Namespace: Namespace, Name: targetName, Pool: poolName,
		Scopes: []unmanaged.TargetScope{
			{Provider: "aws", Scope: "111111111111", Regions: nil},
		},
		Command: []string{"inventory-sweep"}, Every: sweepSeedEvery, Timeout: 0, Enabled: true,
		ID: "",
	}

	scans := st.scans

	if err = scans.CreateTarget(ctx, target, fence, entry); err != nil {
		return "", fmt.Errorf("create sweep target: %w", err)
	}

	scan, err := scans.StartScan(ctx, unmanaged.Scan{
		CreatedAt: at, EndedAt: time.Time{}, ID: "", Namespace: Namespace, Target: target.Name,
		Kind: unmanaged.ScanCloud, Status: "", StartedBy: "", Reason: "", Scopes: nil,
		Counts: unmanaged.ScanCounts{
			Records: 0, Managed: 0, Elsewhere: 0, NotInAnyUnit: 0, LeftBehind: 0,
			ManagedTwice: 0, Resolved: 0, Rejected: 0, OutOfScope: 0,
		},
		TargetID: "",
	}, fence, entry)
	if err != nil {
		return "", fmt.Errorf("start sweep: %w", err)
	}

	return scan.ID, nil
}
