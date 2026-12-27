package runnertest

import (
	"context"
	"reflect"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/runner"
)

// poolWrite is one write of a PoolStore that finishes a Completion. It returns
// the value that the store must pass to the Completion, or nil.
type poolWrite struct {
	name string
	run  func(ctx context.Context, f fixture, pool, token string) (any, error)
	// failure is the error of the write for an unknown pool or join token.
	failure error
}

// poolWrites returns the writes in an order that one pool allows.
func poolWrites() []poolWrite {
	return []poolWrite{
		{name: "create a pool", failure: nil, run: func(ctx context.Context, f fixture, _, _ string) (any, error) {
			return f.h.Pools.CreatePool(ctx, newPool("acme", "second", runner.PurposeJobs), f.fence, entries(f.fence))
		}},
		{name: "change a pool", failure: runner.ErrNotFound, run: func(
			ctx context.Context, f fixture, pool, _ string,
		) (any, error) {
			next := f.pool
			next.ID, next.Concurrency = pool, 7

			return f.h.Pools.UpdatePool(ctx, next, f.fence, entries(f.fence))
		}},
		{name: "create a join token", failure: runner.ErrNotFound, run: func(
			ctx context.Context, f fixture, pool, _ string,
		) (any, error) {
			return f.h.Pools.CreateJoinToken(ctx, newToken(pool, "second"), f.fence, entries(f.fence))
		}},
		{name: "revoke a join token", failure: runner.ErrNotFound, run: revokeToken},
		{name: "delete a pool", failure: runner.ErrNotFound, run: func(
			ctx context.Context, f fixture, pool, _ string,
		) (any, error) {
			return nil, f.h.Pools.DeletePool(ctx, pool, f.fence, entries(f.fence))
		}},
	}
}

func revokeToken(ctx context.Context, f fixture, _, token string) (any, error) {
	return nil, f.h.Pools.RevokeJoinToken(ctx, token, f.fence, entries(f.fence))
}

// newToken returns a join token of pool with no ID, which the store sets.
func newToken(pool, secret string) runner.JoinToken {
	return runner.JoinToken{
		ID: "", Pool: pool, SHA256: hash(secret), CreatedBy: "alice", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		UsedAt: time.Time{}, UsedBy: "", RevokedAt: time.Time{},
	}
}

func openToken(t *testing.T, f fixture) runner.JoinToken {
	t.Helper()

	tok, err := f.h.Pools.CreateJoinToken(t.Context(), newToken(f.pool.ID, "first"), f.fence, entries(f.fence))
	if err != nil {
		t.Fatalf("CreateJoinToken: %v", err)
	}

	return tok
}

// testPoolCompletionStored covers each write and a revoke of a revoked token,
// which changes nothing and still stores the answer.
func testPoolCompletionStored(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	tok := openToken(t, f)
	again := poolWrite{name: "revoke a join token again", failure: runner.ErrNotFound, run: revokeToken}

	writes := poolWrites()
	last := len(writes) - 1

	for _, w := range append(append(writes[:last:last], again), writes[last]) {
		var got any

		before := auditCount(t, f)
		ctx, done, ref := keyedBuild(t, h.Records, w.name, func(result any) (idempotency.Answer, error) {
			got = result

			return idempotency.Answer{Status: 204, Headers: nil, Body: nil}, nil
		})

		want, err := w.run(ctx, f, f.pool.ID, tok.ID)
		if err != nil {
			t.Fatalf("%s: %v", w.name, err)
		}

		if !done.Stored() {
			t.Fatalf("%s: the store did not finish the Completion", w.name)
		}

		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: the Completion got %+v, want %+v", w.name, got, want)
		}

		wantOutcome(t, h.Records, ref, idempotency.Replayed)

		added := 1
		if w.name == again.name {
			added = 0
		}

		if n := auditCount(t, f) - before; n != added {
			t.Fatalf("%s: %d audit entries, want %d", w.name, n, added)
		}
	}
}

// testPoolCompletionFailedWrite proves that a write that fails stores no
// answer.
func testPoolCompletionFailedWrite(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	// The name of the pool that the first write makes exists.
	if _, err := poolWrites()[0].run(t.Context(), f, "", ""); err != nil {
		t.Fatalf("CreatePool: %v", err)
	}

	for _, w := range poolWrites() {
		ctx, done, ref := keyed(t, h.Records, w.name)

		want := w.failure
		if want == nil {
			want = runner.ErrAlreadyExists
		}

		_, err := w.run(ctx, f, "rp-unknown", "rjt-unknown")
		wantErr(t, w.name, err, want)

		if done.Stored() {
			t.Fatalf("%s: a failed write stored an answer", w.name)
		}

		wantOutcome(t, h.Records, ref, idempotency.InProgress)
	}
}

// testPoolCompletionLost proves that a write whose pending record another
// request took changes nothing.
func testPoolCompletionLost(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	tok := openToken(t, f)
	pools, tokens := poolState(t, f)
	before := auditCount(t, f)

	for _, w := range poolWrites() {
		ctx, done, ref := keyedBuild(t, h.Records, w.name, func(any) (idempotency.Answer, error) {
			return idempotency.Answer{Status: 204, Headers: nil, Body: nil}, nil
		})

		retry, err := h.Records.Begin(t.Context(), ref, []byte("body"), now.Add(idempotency.PendingTTL+time.Second))
		if err != nil || retry.Outcome != idempotency.Started {
			t.Fatalf("retry = %d, %v, want Started", retry.Outcome, err)
		}

		_, err = w.run(ctx, f, f.pool.ID, tok.ID)
		wantErr(t, w.name+" with a lost record", err, idempotency.ErrLost)

		if done.Stored() {
			t.Fatalf("%s: a lost record stored an answer", w.name)
		}

		gotPools, gotTokens := poolState(t, f)
		if !reflect.DeepEqual(gotPools, pools) || !reflect.DeepEqual(gotTokens, tokens) {
			t.Fatalf("%s: a lost record changed a pool or a join token", w.name)
		}
	}

	if n := auditCount(t, f); n != before {
		t.Fatalf("%d audit entries after lost writes, want %d", n, before)
	}
}

func poolState(t *testing.T, f fixture) ([]runner.Pool, []runner.JoinToken) {
	t.Helper()

	pools, err := f.h.Pools.Pools(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("Pools: %v", err)
	}

	tokens, err := f.h.Pools.JoinTokens(t.Context(), f.pool.ID)
	if err != nil {
		t.Fatalf("JoinTokens: %v", err)
	}

	return pools, tokens
}
