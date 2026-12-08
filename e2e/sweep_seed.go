//go:build e2e

package e2e

import (
	"context"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// SeedSweepTargetAndScan creates the sweep target targetName on the pool
// poolName and starts a cloud sweep, through a second handle to the database
// of the environment. It returns the sweep ID. The pool itself is made
// through the API, so this helper only seeds the target and the scan.
func (e *Env) SeedSweepTargetAndScan(
	ctx context.Context, tb testing.TB, poolName, targetName string,
) string {
	tb.Helper()

	switch e.store {
	case StoreSQLite:
		opened, err := sqlite.Open(ctx, strings.TrimPrefix(e.dbURL, "sqlite:"))
		if err != nil {
			tb.Fatalf("open the seed database: %v", err)
		}

		defer func() {
			if err := opened.Close(); err != nil {
				tb.Errorf("close the seed database: %v", err)
			}
		}()

		return seedSweepTargetAndScan(
			ctx, tb, poolName, targetName, opened.GetNamespace, opened.DatabaseNow, opened.UnmanagedScans(),
		)
	case StorePostgres:
		opened, err := postgres.Open(ctx, e.dbURL)
		if err != nil {
			tb.Fatalf("open the seed database: %v", err)
		}

		defer func() {
			opened.CloseContext(ctx)
		}()

		return seedSweepTargetAndScan(
			ctx, tb, poolName, targetName, opened.GetNamespace, opened.DatabaseNow, opened.UnmanagedScans(),
		)
	default:
		tb.Fatalf("unknown store: %s", e.store)

		return ""
	}
}

// SweepStatus reads the status of the sweep sweepID through a second handle
// to the database of the environment.
func (e *Env) SweepStatus(ctx context.Context, tb testing.TB, sweepID string) string {
	tb.Helper()

	switch e.store {
	case StoreSQLite:
		opened, err := sqlite.Open(ctx, strings.TrimPrefix(e.dbURL, "sqlite:"))
		if err != nil {
			tb.Fatalf("open the seed database: %v", err)
		}

		defer func() {
			if err := opened.Close(); err != nil {
				tb.Errorf("close the seed database: %v", err)
			}
		}()

		scan, err := opened.UnmanagedScans().Scan(ctx, Namespace, sweepID)
		if err != nil {
			tb.Fatalf("scan %s: %v", sweepID, err)
		}

		return string(scan.Status)
	case StorePostgres:
		opened, err := postgres.Open(ctx, e.dbURL)
		if err != nil {
			tb.Fatalf("open the seed database: %v", err)
		}

		defer func() {
			opened.CloseContext(ctx)
		}()

		scan, err := opened.UnmanagedScans().Scan(ctx, Namespace, sweepID)
		if err != nil {
			tb.Fatalf("scan %s: %v", sweepID, err)
		}

		return string(scan.Status)
	default:
		tb.Fatalf("unknown store: %s", e.store)

		return ""
	}
}

// seedSweepTargetAndScan creates the target targetName on the pool poolName
// and starts a cloud sweep with the namespace reader, the clock and the sweep
// store.
func seedSweepTargetAndScan(
	ctx context.Context,
	tb testing.TB,
	poolName, targetName string,
	getNamespace func(context.Context, namespace.Name) (namespace.Namespace, error),
	databaseNow func(context.Context) (time.Time, error),
	scans unmanaged.ScanStore,
) string {
	tb.Helper()

	ns, err := getNamespace(ctx, Namespace)
	if err != nil {
		tb.Fatalf("namespace %s: %v", Namespace, err)
	}

	fence := ns.Fence()

	at, err := databaseNow(ctx)
	if err != nil {
		tb.Fatalf("read the clock of the database: %v", err)
	}

	entry := audit.Entry{
		At: at, Namespace: Namespace, Subject: "admin", IDPSubject: "", TokenID: "",
		Action: "namespace:manage-sweeps", Object: "namespace:" + Namespace, Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: fence.FailoverVersion, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}

	target := unmanaged.Target{
		Namespace: Namespace, Name: targetName, Pool: poolName,
		Scopes: []unmanaged.TargetScope{
			{Provider: "aws", Scope: "111111111111", Regions: nil},
		},
		Command: []string{"inventory-sweep"}, Every: 24 * time.Hour, Timeout: 0, Enabled: true,
	}

	if err := scans.CreateTarget(ctx, target, fence, entry); err != nil {
		tb.Fatalf("create sweep target: %v", err)
	}

	scan, err := scans.StartScan(ctx, unmanaged.Scan{
		CreatedAt: at, EndedAt: time.Time{}, ID: "", Namespace: Namespace, Target: target.Name,
		Kind: unmanaged.ScanCloud, Status: "", StartedBy: "", Reason: "", Scopes: nil,
		Counts: unmanaged.ScanCounts{},
	}, fence, entry)
	if err != nil {
		tb.Fatalf("start sweep: %v", err)
	}

	return scan.ID
}
