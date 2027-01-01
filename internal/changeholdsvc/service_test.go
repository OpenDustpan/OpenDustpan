package changeholdsvc_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type transaction struct {
	calls int
	in    changehold.Release
	err   error
}

func (tx *transaction) ReleaseChangeHolds(_ context.Context, in *changehold.Release) error {
	tx.calls++
	tx.in = *in
	in.Principal.Subject = "private forged"
	in.Fence.Namespace = "wrong"

	return tx.err
}

func releaseInput(t *testing.T) changehold.Release {
	t.Helper()

	var in changehold.Release
	in.Unit, in.Fence = target(t)
	in.Principal.Subject, in.Principal.Kind, in.Principal.TokenID = "user:al", identity.KindPerson, "token-1"
	in.Request = changehold.ReleaseRequest{Jobs: []string{"job-b", "job-a"}, Reason: "private explanation"}
	in.By.UserAgent, in.By.RequestID, in.By.SourceIP = "cli", "req-1", "127.0.0.1"
	in.By.Subject, in.By.Action, in.By.Reason = "private forged", "private", "private"
	in.By.Outcome, in.By.JobID = audit.OutcomeSuccess, "job-forged"

	return in
}

func service(unit identity.Object, tx *transaction, log *logStore) changeholdsvc.Service {
	return changeholdsvc.Service{
		Guard: changeholdsvc.ReleaseGuard{
			Authorizer: grant{identity.AdminOnly{}, unit, identity.ActionUnitWriteForced}, Audit: log,
		},
		Releaser: tx,
	}
}

func TestReleasePassesOnlyVerifiedFacts(t *testing.T) {
	t.Parallel()
	in := releaseInput(t)
	var tx transaction
	var log logStore
	s := service(in.Unit, &tx, &log)
	ctx := audit.WithChannel(t.Context(), audit.ChannelConsole)
	if err := s.Release(ctx, &in); err != nil {
		t.Fatal(err)
	}
	if tx.calls != 1 || len(log.entries) != 0 {
		t.Fatalf("transactions %d and separate entries %d", tx.calls, len(log.entries))
	}
	var facts audit.Entry
	facts.UserAgent, facts.SourceIP, facts.RequestID, facts.Channel = "cli", "127.0.0.1", "req-1", audit.ChannelConsole
	in.By = facts
	if !reflect.DeepEqual(in, tx.in) {
		t.Fatalf("transaction received %+v, want %+v", tx.in, in)
	}
	in.Request.Jobs[0] = "job-edit"
	if tx.in.Request.Jobs[0] != "job-b" {
		t.Fatal("transaction kept the caller's job slice")
	}
}

func checkDenial(t *testing.T, in *changehold.Release, log *logStore) {
	t.Helper()
	if len(log.entries) != 1 || log.fence != in.Fence {
		t.Fatalf("expected one denial on the resolved fence, got %d on %v", len(log.entries), log.fence)
	}
	e := log.entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Subject != in.Principal.Subject || e.TokenID != in.Principal.TokenID ||
		e.ObjectID != in.Unit.UnitID() || e.RequestID != in.By.RequestID || e.JobID != in.Principal.JobID ||
		e.Reason == "" || strings.Contains(e.Reason, "private") {
		t.Fatalf("bad denial %+v", e)
	}
}

func TestReleaseRefusesBeforeTransaction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*changehold.Release)
		want   error
	}{
		{"service", func(in *changehold.Release) { in.Principal.Kind = identity.KindService }, identity.ErrDenied},
		{"agent", func(in *changehold.Release) { in.By.Channel = audit.ChannelAgent }, identity.ErrDenied},
		{"job", func(in *changehold.Release) { in.Principal.JobID = "job-a" }, identity.ErrDenied},
		{"no grant before validation", func(in *changehold.Release) { in.Principal.Subject = "user:b"; in.Request.Jobs = nil }, identity.ErrDenied},
		{"invalid ID", func(in *changehold.Release) { in.Request.Jobs[1] = "private/other" }, changehold.ErrInvalidRelease},
		{"duplicate", func(in *changehold.Release) { in.Request.Jobs[1] = "job-b" }, changehold.ErrInvalidRelease},
		{"empty reason", func(in *changehold.Release) { in.Request.Reason = "" }, changehold.ErrInvalidRelease},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := releaseInput(t)
			tc.change(&in)
			var tx transaction
			var log logStore
			err := service(in.Unit, &tx, &log).Release(t.Context(), &in)
			if !errors.Is(err, tc.want) || tx.calls != 0 {
				t.Fatalf("error %v and %d transactions", err, tx.calls)
			}
			checkDenial(t, &in, &log)
		})
	}
}

func TestReleaseRecordsRefusalsAfterRollback(t *testing.T) {
	t.Parallel()
	for _, refusal := range []error{
		changehold.ErrOpeningPending, stack.ErrUpdateConflict, workspace.ErrConcurrentModification,
		changehold.ErrNone, changehold.ErrChanged, changehold.ErrJobRuns, changehold.ErrInUse,
		changehold.ErrInvalid, changehold.ErrInvalidRelease, workspace.ErrLockedByOther,
		workspace.ErrClientEncrypted, identity.ErrDenied, inventory.ErrUnitNotFound,
	} {
		t.Run(refusal.Error(), func(t *testing.T) {
			t.Parallel()
			in := releaseInput(t)
			var tx transaction
			tx.err = fmt.Errorf("private detail: %w", refusal)
			var log logStore
			log.err = namespace.ErrFenced
			err := service(in.Unit, &tx, &log).Release(t.Context(), &in)
			if !errors.Is(err, refusal) || !errors.Is(err, log.err) || tx.calls != 1 {
				t.Fatalf("error %v and %d transactions", err, tx.calls)
			}
			checkDenial(t, &in, &log)
		})
	}
}

func TestReleaseNeverInfersRollback(t *testing.T) {
	t.Parallel()
	in := releaseInput(t)
	var tx transaction
	tx.err = namespace.ErrUnavailable
	var log logStore
	s := service(in.Unit, &tx, &log)
	if err := s.Release(t.Context(), &in); !errors.Is(err, tx.err) || tx.calls != 1 || len(log.entries) != 0 {
		t.Fatalf("unknown outcome: %v, %d calls and %d denials", err, tx.calls, len(log.entries))
	}
	if err := s.Release(t.Context(), nil); !errors.Is(err, changehold.ErrInvalidRelease) || tx.calls != 1 {
		t.Fatalf("missing release: %v", err)
	}
	s.Releaser = nil
	if err := s.Release(t.Context(), &in); !errors.Is(err, changeholdsvc.ErrMissingDependency) {
		t.Fatalf("missing transaction: %v", err)
	}
}
