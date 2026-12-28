package sqlite_test

import (
	"context"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// jobRunner is the jobstore.Runner of one store, for the late item key cases.
type jobRunner struct {
	s *sqlite.Store
}

func (r jobRunner) Write(ctx context.Context, fence namespace.Fence, fn func(jobstore.Tx) error) error {
	return sqlite.JobWrite(ctx, r.s, fence, fn)
}

func (r jobRunner) Read(ctx context.Context, fn func(jobstore.Tx) error) error {
	return sqlite.JobRead(ctx, r.s, fn)
}

func (r jobRunner) Logger() *slog.Logger { return nil }

func TestLateItemKeyCommits(t *testing.T) {
	t.Parallel()

	// The template must exist before a bubble starts: every test shares it.
	if _, err := migratedTemplatePath(); err != nil {
		t.Fatalf("build store template: %v", err)
	}

	storetest.RunLateItemKeyCommits(t, synctest.Test, func(t *testing.T) storetest.LateKeyRig {
		t.Helper()

		s := openTemplated(t)

		return storetest.LateKeyRig{
			Store: s, Jobs: jobRunner{s: s},
			SetAttemptDeadline: func(d time.Duration) { sqlite.SetItemKeyAttemptDeadline(s, d) },
			SetNow:             func(now func() time.Time) { sqlite.SetNowForTest(s, now) },
			UpdateClockReads:   3,
		}
	})
}
