package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/cron"
	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/serviceclass/serviceclasstest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// savedClass is the answer of a classification.
type savedClass struct {
	err error
	out serviceclass.SignInResult
}

// TestTriggerSaveAndClassificationAreOrdered stops a save after its read of the
// author and before its write, and classifies the author at that time. The
// classification waits for the save, so its count holds the trigger. Without the
// order, the trigger of a service principal is saved after the classification,
// and no record tells it.
func TestTriggerSaveAndClassificationAreOrdered(t *testing.T) {
	t.Parallel()

	for name, save := range map[string]func(trigger.Store) triggerSave{
		"Put": func(s trigger.Store) triggerSave { return s.Put },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			serviceclasstest.SeedTamper(t, classificationHarness(s))
			seedJobsPool(t, s)

			got, putErr := classifyDuringSave(t, s, save(s.Triggers()))
			if putErr != nil || got.err != nil {
				t.Fatalf("save = %v, classification = %v", putErr, got.err)
			}

			if got.out.Decision.Outcome() != serviceclass.OutcomeClassified || got.out.Ended.Triggers != 1 {
				t.Errorf("classification = %v with %d triggers, want one that counts the saved trigger",
					got.out.Decision.Outcome(), got.out.Ended.Triggers)
			}
		})
	}
}

type triggerSave func(ctx context.Context, t trigger.Trigger, f namespace.Fence, e audit.Entry) error

// classifyDuringSave holds a lock that stops the write of a trigger and not a
// read, starts the save, classifies its author, and then releases the lock.
func classifyDuringSave(t *testing.T, s *Store, save triggerSave) (savedClass, error) {
	t.Helper()

	holder, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	// The end of a failed test also releases the lock.
	defer func() {
		endErr := holder.Rollback(context.WithoutCancel(t.Context()))
		if endErr != nil && !errors.Is(endErr, pgx.ErrTxClosed) {
			t.Errorf("end the transaction: %v", endErr)
		}
	}()

	if _, lockErr := holder.Exec(t.Context(), `LOCK TABLE triggers IN EXCLUSIVE MODE`); lockErr != nil {
		t.Fatalf("lock the triggers: %v", lockErr)
	}

	tr := trigger.Trigger{
		ID: "trg-late", Unit: graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "b"}, Kind: trigger.KindSchedule,
		Frequency: trigger.Frequency{Preset: cron.PresetDaily, Cron: ""},
		Source:    graph.Unit{Namespace: "", Tool: "", ID: ""}, Enabled: true, LastSaver: "corp:admin",
		LastSaverID: "prn-admin", RunAsID: "", Paths: trigger.StoredPaths(""),
	}

	found, err := s.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("read the namespace: %v", err)
	}

	saved := make(chan error, 1)

	go func() { saved <- save(t.Context(), tr, found.Fence(), triggerAuditEntry()) }()

	WaitUntilBlocked(t, holder, saved)

	entry := triggerAuditEntry()
	entry.Namespace = audit.ServerScope
	classified := make(chan savedClass, 1)

	go func() {
		out, classErr := s.ClassifyOnSignIn(t.Context(), "corp:admin",
			serviceclass.Attempt{At: time.UnixMilli(5).UTC(), By: "system:sign-in", Username: "svc-admin"},
			serviceclass.DecideSignIn, entry)
		classified <- savedClass{out: out, err: classErr}
	}()

	early := waitForClassification(t, holder, classified)

	if commitErr := holder.Commit(t.Context()); commitErr != nil {
		t.Fatalf("release the lock: %v", commitErr)
	}

	putErr := <-saved

	if early != nil {
		return *early, putErr
	}

	return <-classified, putErr
}

// waitForClassification returns when the classification waits for the session of
// the save, or with the answer of a classification that did not wait.
func waitForClassification(t *testing.T, holder rowRunner, done <-chan savedClass) *savedClass {
	t.Helper()

	// The save waits for the holder. The classification waits for the save.
	const ask = `SELECT EXISTS (
		SELECT 1 FROM pg_locks w, unnest(pg_blocking_pids(w.pid)) AS save
		WHERE NOT w.granted AND pg_backend_pid() = ANY (pg_blocking_pids(save)))`

	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()

	for {
		select {
		case got := <-done:
			return &got
		case <-tick.C:
		}

		var waits bool
		if err := holder.QueryRow(t.Context(), ask).Scan(&waits); err != nil {
			t.Fatalf("read the lock waiters: %v", err)
		}

		if waits {
			return nil
		}
	}
}

// seedJobsPool stores a pool of the namespace acme that runs jobs.
func seedJobsPool(t *testing.T, s *Store) {
	t.Helper()

	err := s.ExecForTest(t.Context(), `INSERT INTO runner_pools
		(id, namespace_id, name, purpose, lease_ms, concurrency, isolation, git_mode, git_helper, created_at_ms, updated_at_ms)
		VALUES ('rpl-1', 'ns-acme', 'jobs', 'jobs', 60000, 1, '["kubernetes"]', 'forge', '', 1, 1)`)
	if err != nil {
		t.Fatalf("store a pool: %v", err)
	}
}
