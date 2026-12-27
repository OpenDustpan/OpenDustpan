package runnertest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// errResult reports a store that passes a result to the Completion.
var errResult = errors.New("a drain or a retire passed a result")

// control is one write of a runner that finishes a Completion.
type control struct {
	name string
	run  func(ctx context.Context, f fixture, id string) error
}

func controls() []control {
	return []control{
		{name: "drain", run: func(ctx context.Context, f fixture, id string) error {
			return f.h.Members.SetDraining(ctx, id, true, f.fence, entries(f.fence))
		}},
		{name: "retire", run: func(ctx context.Context, f fixture, id string) error {
			return f.h.Members.Retire(ctx, id, now, f.fence, entries(f.fence))
		}},
	}
}

// keyed starts a replay record and returns a context that carries its
// Completion.
func keyed(
	t *testing.T, records idempotency.Store, key string,
) (context.Context, *idempotency.Completion, idempotency.Ref) {
	t.Helper()

	return keyedBuild(t, records, key, func(result any) (idempotency.Answer, error) {
		if result != nil {
			return idempotency.Answer{}, errResult
		}

		return idempotency.Answer{Status: 204, Headers: nil, Body: nil}, nil
	})
}

// keyedBuild is keyed with the function that makes the answer.
func keyedBuild(
	t *testing.T, records idempotency.Store, key string, build func(result any) (idempotency.Answer, error),
) (context.Context, *idempotency.Completion, idempotency.Ref) {
	t.Helper()

	ref := idempotency.Ref{Principal: "alice", Method: "POST", Path: "/runner", Key: idempotency.Key(key)}

	res, err := records.Begin(t.Context(), ref, []byte("body"), now)
	if err != nil || res.Outcome != idempotency.Started {
		t.Fatalf("Begin = %d, %v, want Started", res.Outcome, err)
	}

	c := idempotency.NewCompletion(ref, res.Token, build)

	return idempotency.WithCompletion(t.Context(), c), c, ref
}

// wantOutcome checks what a repeat of the request ref finds.
func wantOutcome(t *testing.T, records idempotency.Store, ref idempotency.Ref, want idempotency.Outcome) {
	t.Helper()

	res, err := records.Begin(t.Context(), ref, []byte("body"), now)
	if err != nil || res.Outcome != want {
		t.Fatalf("repeat = %d, %v, want outcome %d", res.Outcome, err, want)
	}

	if want == idempotency.Replayed && res.Answer.Status != 204 {
		t.Fatalf("stored status = %d, want 204", res.Answer.Status)
	}
}

func auditCount(t *testing.T, f fixture) int {
	t.Helper()

	got, err := f.h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("AuditEntries: %v", err)
	}

	return len(got)
}

func joinedRunner(t *testing.T, f fixture) runner.Runner {
	t.Helper()

	r, err := join(t, f, joinToken(t, f, time.Hour), "cluster-a", now)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	return r
}

// testCompletionStored covers the first write and a retire of a retired
// runner, which changes nothing and still stores the answer.
func testCompletionStored(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	r := joinedRunner(t, f)
	retire := controls()[1]
	retire.name = "retire again"

	for i, c := range append(controls(), retire) {
		before := auditCount(t, f)
		ctx, done, ref := keyed(t, h.Records, c.name)

		if err := c.run(ctx, f, r.ID); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}

		if !done.Stored() {
			t.Fatalf("%s: the store did not finish the Completion", c.name)
		}

		wantOutcome(t, h.Records, ref, idempotency.Replayed)

		want := 1
		if i == len(controls()) {
			want = 0
		}

		if got := auditCount(t, f) - before; got != want {
			t.Fatalf("%s: %d audit entries, want %d", c.name, got, want)
		}
	}
}

// testCompletionFailedWrite proves that a write that fails stores no answer.
func testCompletionFailedWrite(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for _, c := range controls() {
		ctx, done, ref := keyed(t, h.Records, c.name)

		wantErr(t, c.name+" of an unknown runner", c.run(ctx, f, "rn-unknown"), runner.ErrNotFound)

		if done.Stored() {
			t.Fatalf("%s: a failed write stored an answer", c.name)
		}

		wantOutcome(t, h.Records, ref, idempotency.InProgress)
	}
}

// testCompletionLost proves that a write whose pending record another request
// took changes nothing.
func testCompletionLost(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	r := joinedRunner(t, f)
	before := auditCount(t, f)

	for _, c := range controls() {
		ctx, done, ref := keyed(t, h.Records, c.name)

		retry, err := h.Records.Begin(t.Context(), ref, []byte("body"), now.Add(idempotency.PendingTTL+time.Second))
		if err != nil || retry.Outcome != idempotency.Started {
			t.Fatalf("retry = %d, %v, want Started", retry.Outcome, err)
		}

		wantErr(t, c.name+" with a lost record", c.run(ctx, f, r.ID), idempotency.ErrLost)

		if done.Stored() {
			t.Fatalf("%s: a lost record stored an answer", c.name)
		}
	}

	got, err := h.Members.Runner(t.Context(), r.ID)
	if err != nil || got.Draining || !got.RetiredAt.IsZero() {
		t.Fatalf("Runner after lost writes = %+v, %v, want it unchanged", got, err)
	}

	if n := auditCount(t, f); n != before {
		t.Fatalf("%d audit entries after lost writes, want %d", n, before)
	}
}

// noChange is a write that changes nothing the second time, for an adapter that
// stores the answer of the second time in a transaction of its own.
type noChange struct {
	// finish is that transaction.
	finish func(ctx context.Context, fence namespace.Fence, id string) error
	// maintain starts and ends maintenance mode of the installation.
	maintain func(on bool) error
	// write is the first write. It ends the object id.
	write func(f fixture, id string) error
	// id is the object of the write.
	id string
}

// FinishRetired checks the second transaction of a retire that changes nothing,
// for an adapter that stores the answer in a transaction of its own. A restore
// or a failover can land between the two. finish is that transaction, and
// maintain starts and ends maintenance mode of the installation of h.
func FinishRetired(
	t *testing.T, h Harness, finish func(ctx context.Context, fence namespace.Fence, id string) error,
	maintain func(on bool) error,
) {
	t.Helper()

	f := setUp(t, h)

	checkNoChange(t, f, noChange{
		finish: finish, maintain: maintain, id: joinedRunner(t, f).ID,
		write: func(f fixture, id string) error {
			return h.Members.Retire(t.Context(), id, now, f.fence, entries(f.fence))
		},
	})
}

// FinishRevokedToken is FinishRetired for the revoke of a join token.
func FinishRevokedToken(
	t *testing.T, h Harness, finish func(ctx context.Context, fence namespace.Fence, id string) error,
	maintain func(on bool) error,
) {
	t.Helper()

	f := setUp(t, h)

	checkNoChange(t, f, noChange{
		finish: finish, maintain: maintain, id: openToken(t, f).ID,
		write: func(f fixture, id string) error {
			return h.Pools.RevokeJoinToken(t.Context(), id, f.fence, entries(f.fence))
		},
	})
}

func checkNoChange(t *testing.T, f fixture, w noChange) {
	t.Helper()

	other, err := f.h.Domain.CreateNamespace(t.Context(), "globex")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	refuse := func(name string, fence namespace.Fence, id string, want error) {
		t.Helper()

		ctx, done, ref := keyed(t, f.h.Records, name)
		wantErr(t, name, w.finish(ctx, fence, id), want)

		if done.Stored() {
			t.Fatalf("%s: the answer was stored", name)
		}

		wantOutcome(t, f.h.Records, ref, idempotency.InProgress)
	}

	refuse("an object that is live again", f.fence, w.id, idempotency.ErrLost)

	if err = w.write(f, w.id); err != nil {
		t.Fatalf("first write: %v", err)
	}

	stale := f.fence
	stale.FailoverVersion++

	refuse("a stale fence", stale, w.id, namespace.ErrFenced)
	refuse("an object of another namespace", other, w.id, runner.ErrNotFound)
	refuse("an unknown object", f.fence, "unknown", runner.ErrNotFound)

	// The control transaction passes in maintenance mode, as the write does.
	ctx, _, ref := keyed(t, f.h.Records, "maintenance")
	if err = w.maintain(true); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	if err = w.finish(ctx, f.fence, w.id); err != nil {
		t.Fatalf("finish in maintenance mode: %v", err)
	}

	if err = w.maintain(false); err != nil {
		t.Fatalf("leave maintenance mode: %v", err)
	}

	wantOutcome(t, f.h.Records, ref, idempotency.Replayed)
}
