package storetest

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

const (
	releaseNS        = "acme"
	releaseActor     = "user:ann"
	releaseReason    = "checked resources"
	releaseJob       = "job-a"
	releaseOperation = "op-b"
	digestBytes      = 32
)

// StackReleaseFixture runs the preflight in a real transaction. SecondWriter
// checks the database constraint that lets ActiveUpdate read one row.
type StackReleaseFixture struct {
	Seed         func(string, ...any)
	SecondWriter func(string) bool
	Preflight    func(*changehold.Release) (*changehold.StackRelease, error)
}

// CheckStackRelease checks the locks, live identity and update of a stack.
func CheckStackRelease(t *testing.T, f StackReleaseFixture) {
	t.Helper()

	f.Seed(`INSERT INTO namespaces(name,id,primary_installation,failover_version,created_at_ms)
VALUES ('acme','ns-a','eu-west',1,1)`)
	f.Seed(`INSERT INTO stacks(id, namespace, project, name, version, created_at_ms, updated_at_ms)
VALUES ('stk-a','acme','web','prod',1,1,1), ('stk-b','acme','web','dev',1,1,1)`)
	f.Seed(strings.NewReplacer("ws-a", "stk-a", "opentofu", "pulumi").Replace(OpenHoldsForRelease))

	in := stackReleaseInput(t)

	check := func(want error, active bool) {
		t.Helper()
		got, err := f.Preflight(&in)
		if !errors.Is(err, want) {
			t.Fatalf("prepare = %v, want %v", err, want)
		}
		if err != nil {
			if got != nil {
				t.Fatal("a refusal returned a prepared release")
			}
			return
		}
		checkStackEnds(t, got)
		if (got.Active != nil) != active {
			t.Fatalf("running update present = %t, want %t", got.Active != nil, active)
		}
		if got.Active != nil {
			checkStackWriter(t, got.Active, &got.Entry)
		}
	}

	check(changehold.ErrOpeningPending, false)
	f.Seed("UPDATE change_holds SET opened_at_ms = 5, open_code = 'lease-ended' WHERE phase = 3")
	check(nil, false)
	in.Fence.FailoverVersion++
	check(namespace.ErrFenced, false)
	in.Fence.FailoverVersion--

	// The other stack can run an update with the same ID. A preview of
	// this stack never holds its state lock.
	f.Seed(`INSERT INTO updates(stack_id,id,kind,dry_run,status,version,revision,lease_digest,
lease_expires_at_ms,created_at_ms,started_at_ms,ended_at_ms,job_id,job_operation,job_claim,job_fence)
VALUES ('stk-b','up-1','update',false,'running',2,2,$1,9,1,2,0,'','',0,0),
       ('stk-a','up-2','preview',false,'running',1,2,$1,9,1,2,0,'','',0,0)`, make([]byte, digestBytes))
	check(nil, false)
	f.Seed(`INSERT INTO updates(stack_id,id,kind,dry_run,status,version,revision,lease_digest,
lease_expires_at_ms,created_at_ms,started_at_ms,ended_at_ms,job_id,job_operation,job_claim,job_fence)
VALUES ('stk-a','up-1','update',false,'running',2,2,$1,9,1,2,0,'job-a','op-b',8,1)`, make([]byte, digestBytes))
	check(nil, true)
	if !f.SecondWriter("UPDATE updates SET kind = 'update' WHERE id = 'up-2'") {
		t.Fatal("the stack admitted a second running writer")
	}

	f.Seed("UPDATE updates SET job_claim = 7 WHERE stack_id = 'stk-a' AND id = 'up-1'")
	check(stack.ErrUpdateConflict, false)
	f.Seed("UPDATE updates SET job_claim = 8, job_fence = 0 WHERE stack_id = 'stk-a' AND id = 'up-1'")
	check(stack.ErrUpdateConflict, false)
	f.Seed("UPDATE updates SET job_fence = 1, job_id = '' WHERE stack_id = 'stk-a' AND id = 'up-1'")
	check(stack.ErrUpdateConflict, false)
	f.Seed("UPDATE updates SET job_id = 'job-a' WHERE stack_id = 'stk-a' AND id = 'up-1'")
	check(nil, true)

	f.Seed("UPDATE stacks SET deleted_at_ms = 10 WHERE id = 'stk-a'")
	check(stack.ErrNotFound, false)
	f.Seed("UPDATE stacks SET name = 'gone' WHERE id = 'stk-a'")
	f.Seed("UPDATE stacks SET name = 'prod' WHERE id = 'stk-b'")
	check(stack.ErrNotFound, false)
}

func checkStackEnds(t *testing.T, got *changehold.StackRelease) {
	t.Helper()
	if got == nil || len(got.Ends) != 3 || got.Entry.ObjectID != "stk-a" || got.Entry.Subject != releaseActor ||
		got.Entry.Outcome != audit.OutcomeSuccess || got.Entry.Reason != releaseReason {
		t.Fatal("missing or incorrect release evidence")
	}
}

func checkStackWriter(t *testing.T, u *stack.Update, entry *audit.Entry) {
	t.Helper()
	if u.ID != "up-1" || u.Revision != 2 || u.Status != stack.StatusRunning ||
		u.JobClaim.Operation != releaseOperation || u.Lease.ExpiresAt.IsZero() || !u.ReadAt.Equal(entry.At) {
		t.Fatal("release lost or changed the running update")
	}
}

func stackReleaseInput(t *testing.T) changehold.Release {
	t.Helper()
	unit, err := identity.UnitObject(stack.InventoryTool, releaseNS, "web/prod")
	if err != nil {
		t.Fatal(err)
	}
	var in changehold.Release
	in.Unit = unit.WithUnitID("stk-a")
	in.Fence = namespace.Fence{Namespace: releaseNS, FailoverVersion: 1}
	in.Principal.Kind, in.Principal.Subject = identity.KindPerson, releaseActor
	in.By.Channel = audit.ChannelAPI
	in.Request = changehold.ReleaseRequest{Jobs: []string{releaseJob}, Reason: releaseReason}

	return in
}
