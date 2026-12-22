package postgres_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// lastFullPage is the last read that fullPages answers with a page, so a sweep
// that does not stop still ends.
const lastFullPage = 3

// fullPages lists one full page of expired units for each read, up to
// lastFullPage.
type fullPages struct{ reads int }

func (f *fullPages) ListExpiredDeleted(
	_ context.Context, _ time.Time, _ *inventory.ExpiredCursor, limit int,
) ([]inventory.DeletedEntry, error) {
	f.reads++
	if f.reads > lastFullPage {
		return nil, nil
	}

	page := make([]inventory.DeletedEntry, 0, limit)
	for i := range limit {
		page = append(page, inventory.DeletedEntry{
			DeletedAt: time.Time{}, PurgeAfter: time.Time{}, Namespace: "acme", Tool: "pulumi",
			UnitID: fmt.Sprintf("stk-%d-%d", f.reads, i), Name: "web/dev",
		})
	}

	return page, nil
}

// killingTool runs kill at its first purge.
type killingTool struct {
	once sync.Once
	kill func()
}

func (k *killingTool) PurgeExpired(context.Context, namespace.Name, string, time.Time, audit.Entry) error {
	k.once.Do(k.kill)

	return nil
}

func (*killingTool) DeletePurgedBlobs(context.Context, namespace.ID, string) error { return nil }

// TestSweepStopsWhenLockConnectionDies ends the session of the sweep lock in
// the first batch, as a failover does. The sweep stops before its second batch
// with an error that says that the database could not be reached, and another
// server process can take the lock.
func TestSweepStopsWhenLockConnectionDies(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL suite", envURL)
	}

	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatalf("random name: %v", err)
	}

	// The kill names the sessions of this run only.
	app := "odp_sweep_" + hex.EncodeToString(suffix)

	shared := isolatedURL(t, base)
	holder := openURL(t, withApplicationName(t, shared, app))
	other := openURL(t, withApplicationName(t, shared, app+"_other"))

	units := &fullPages{reads: 0}

	sweeper, err := inventory.NewSweeper(inventory.SweeperConfig{
		Expired: units, BlobPurges: holder, Lock: holder,
		Tools: map[string]inventory.SweepTool{"pulumi": &killingTool{
			once: sync.Once{}, kill: func() { terminateSessions(t.Context(), t, base, app) },
		}},
		Logger: slog.New(slog.DiscardHandler),
		Now:    nil,
	})
	if err != nil {
		t.Fatalf("new sweeper: %v", err)
	}

	res, err := sweeper.Sweep(t.Context(), deadLockEntry())
	if !errors.Is(err, namespace.ErrUnreachable) {
		t.Fatalf("sweep after its lock connection died = %v, want namespace.ErrUnreachable", err)
	}

	if len(res.Purged) != inventory.SweepPageSize || units.reads != 1 {
		t.Fatalf(
			"sweep purged %d units in %d reads, want %d in 1",
			len(res.Purged),
			units.reads,
			inventory.SweepPageSize,
		)
	}

	checkLockIsFree(t, other)
}

// checkLockIsFree takes and releases the sweep lock on s.
func checkLockIsFree(t *testing.T, s *postgres.Store) {
	t.Helper()

	check, release, err := s.TryLockSweep(t.Context())
	if err != nil {
		t.Fatalf("take the sweep lock after its holder lost it: %v", err)
	}

	if err := check(t.Context()); err != nil {
		t.Errorf("check a sweep lock that lives: %v", err)
	}

	release()
}

// deadLockEntry is the audit entry of the sweep.
func deadLockEntry() audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "@server", IDPSubject: "", TokenID: "", Action: "unit:purge",
		Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "",
		ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "", PrincipalKind: "",
		JobID: "", Origin: nil,
	}
}
