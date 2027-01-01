package runnertest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

func testCreatePool(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	if f.pool.ID == "" || f.pool.Purpose != runner.PurposeJobs {
		t.Fatalf("CreatePool = %+v, want an ID and the purpose jobs", f.pool)
	}

	got, err := h.Pools.Pool(t.Context(), f.pool.ID)
	if err != nil || got.Name != "prod" || got.Namespace != "acme" {
		t.Fatalf("Pool = %+v, %v", got, err)
	}

	_, err = h.Pools.CreatePool(t.Context(), newPool("acme", "sweep", runner.PurposeSweeps), f.fence, entries(f.fence))
	if err != nil {
		t.Fatalf("CreatePool sweep: %v", err)
	}

	list, err := h.Pools.Pools(t.Context(), "acme")
	if err != nil || len(list) != 2 || list[0].Name != "prod" || list[1].Name != "sweep" {
		t.Fatalf("Pools = %+v, %v, want prod and sweep in order", list, err)
	}

	_, err = h.Pools.Pool(t.Context(), "rp-unknown")
	wantErr(t, "Pool of an unknown ID", err, runner.ErrNotFound)

	_, err = h.Pools.CreatePool(t.Context(), newPool("acme", "Bad Name", runner.PurposeJobs), f.fence, entries(f.fence))
	wantErr(t, "CreatePool with a bad name", err, runner.ErrInvalid)
}

// testPoolPodCheck checks that a pool keeps its pod check, that a pool with
// none has the effective pod check designed, and that an unknown pod check is refused.
func testPoolPodCheck(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	got, err := h.Pools.Pool(t.Context(), f.pool.ID)
	if err != nil || got.EffectivePodCheck() != runner.PodCheckDesigned {
		t.Fatalf("Pool = %q, %v, want the pod check %q", got.PodCheck, err, runner.PodCheckDesigned)
	}

	strict := newPool("acme", "strict", runner.PurposeJobs)
	strict.PodCheck = runner.PodCheckStrict

	created, err := h.Pools.CreatePool(t.Context(), strict, f.fence, entries(f.fence))
	if err != nil {
		t.Fatalf("CreatePool strict: %v", err)
	}

	got, err = h.Pools.Pool(t.Context(), created.ID)
	if err != nil || got.PodCheck != runner.PodCheckStrict {
		t.Fatalf("Pool = %q, %v, want the pod check %q", got.PodCheck, err, runner.PodCheckStrict)
	}

	got.PodCheck = runner.PodCheckDesigned

	if _, err = h.Pools.UpdatePool(t.Context(), got, f.fence, entries(f.fence)); err != nil {
		t.Fatalf("UpdatePool designed: %v", err)
	}

	got, err = h.Pools.Pool(t.Context(), created.ID)
	if err != nil || got.EffectivePodCheck() != runner.PodCheckDesigned {
		t.Fatalf("Pool after update = %q, %v, want the pod check %q", got.PodCheck, err, runner.PodCheckDesigned)
	}

	bad := newPool("acme", "lenient", runner.PurposeJobs)
	bad.PodCheck = "lenient"

	_, err = h.Pools.CreatePool(t.Context(), bad, f.fence, entries(f.fence))
	wantErr(t, "CreatePool with an unknown pod check", err, runner.ErrInvalid)

	got.PodCheck = "lenient"

	_, err = h.Pools.UpdatePool(t.Context(), got, f.fence, entries(f.fence))
	wantErr(t, "UpdatePool with an unknown pod check", err, runner.ErrInvalid)
}

func testPoolNameUnique(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	_, err := h.Pools.CreatePool(t.Context(), newPool("acme", "prod", runner.PurposeSweeps), f.fence, entries(f.fence))
	wantErr(t, "CreatePool of a name that exists", err, runner.ErrAlreadyExists)

	other, err := h.Domain.CreateNamespace(t.Context(), "other")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	_, err = h.Pools.CreatePool(t.Context(), newPool("other", "prod", runner.PurposeJobs), other, entries(other))
	if err != nil {
		t.Fatalf("CreatePool of the name in another namespace: %v", err)
	}
}

func testPurposeImmutable(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	next := f.pool
	next.Purpose = runner.PurposeSweeps

	_, err := h.Pools.UpdatePool(t.Context(), next, f.fence, entries(f.fence))
	wantErr(t, "UpdatePool of the purpose", err, runner.ErrImmutable)

	next = f.pool
	next.Lease = runner.MaxLease

	got, err := h.Pools.UpdatePool(t.Context(), next, f.fence, entries(f.fence))
	if err != nil || got.Lease != runner.MaxLease || got.Purpose != runner.PurposeJobs {
		t.Fatalf("UpdatePool of the lease = %+v, %v", got, err)
	}

	stored, err := h.Pools.Pool(t.Context(), f.pool.ID)
	if err != nil || stored.Purpose != runner.PurposeJobs {
		t.Fatalf("Pool after updates = %+v, %v", stored, err)
	}
}

func testPoolLimit(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i := 1; i < runner.MaxPoolsPerNamespace; i++ {
		name := fmt.Sprintf("pool-%02d", i)

		_, err := h.Pools.CreatePool(t.Context(), newPool("acme", name, runner.PurposeJobs), f.fence, entries(f.fence))
		if err != nil {
			t.Fatalf("CreatePool %d: %v", i, err)
		}
	}

	_, err := h.Pools.CreatePool(
		t.Context(),
		newPool("acme", "one-more", runner.PurposeJobs),
		f.fence,
		entries(f.fence),
	)
	wantErr(t, "CreatePool above the limit", err, runner.ErrLimit)
}

func testStaleFence(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	before, err := h.Domain.AuditEntries(t.Context(), "acme")
	if err != nil {
		t.Fatalf("AuditEntries: %v", err)
	}

	newer, err := h.Domain.BumpFence(t.Context(), f.fence)
	if err != nil {
		t.Fatalf("BumpFence: %v", err)
	}

	_, err = h.Pools.CreatePool(t.Context(), newPool("acme", "late", runner.PurposeJobs), f.fence, entries(f.fence))
	wantErr(t, "CreatePool with a stale fence", err, namespace.ErrFenced)

	err = h.Pools.DeletePool(t.Context(), f.pool.ID, f.fence, entries(f.fence))
	wantErr(t, "DeletePool with a stale fence", err, namespace.ErrFenced)

	after, err := h.Domain.AuditEntries(t.Context(), "acme")
	if err != nil || len(after) != len(before) {
		t.Fatalf("audit entries %d after a stale fence, want %d", len(after), len(before))
	}

	if _, err := h.Pools.Pool(t.Context(), f.pool.ID); err != nil {
		t.Fatalf("Pool after a fenced delete: %v", err)
	}

	if err := h.Pools.DeletePool(t.Context(), f.pool.ID, newer, entries(newer)); err != nil {
		t.Fatalf("DeletePool with the new fence: %v", err)
	}
}

func testPoolInUse(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	if err := h.Domain.UsePool(t.Context(), f.fence, f.pool.ID); err != nil {
		t.Fatalf("UsePool: %v", err)
	}

	err := h.Pools.DeletePool(t.Context(), f.pool.ID, f.fence, entries(f.fence))
	wantErr(t, "DeletePool of a pool in use", err, runner.ErrPoolInUse)

	err = h.Pools.DeletePool(t.Context(), "rp-unknown", f.fence, entries(f.fence))
	wantErr(t, "DeletePool of an unknown pool", err, runner.ErrNotFound)
}

func testJoinTokenSingleUse(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	secret := joinToken(t, f, time.Hour)

	tok, p, err := h.Members.LookupJoin(t.Context(), hash(secret))
	if err != nil || p.ID != f.pool.ID || !tok.UsedAt.IsZero() {
		t.Fatalf("LookupJoin = %+v, %+v, %v", tok, p, err)
	}

	r, err := join(t, f, secret, "cluster-a", now)
	if err != nil || r.ID == "" || r.Pool != f.pool.ID || !r.Key.CreatedAt.Equal(now) {
		t.Fatalf("Join = %+v, %v", r, err)
	}

	_, err = join(t, f, secret, "cluster-b", now)
	wantErr(t, "a second Join with one token", err, runner.ErrTokenUsed)

	runners, err := h.Members.Runners(t.Context(), f.pool.ID)
	if err != nil || len(runners) != 1 {
		t.Fatalf("Runners = %+v, %v, want one runner", runners, err)
	}

	_, err = join(t, f, runner.JoinTokenPrefix+"unknown", "cluster-c", now)
	wantErr(t, "Join with an unknown token", err, runner.ErrNotFound)
}

func testJoinTokenExpiredRevoked(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	expired := joinToken(t, f, time.Minute)

	_, err := join(t, f, expired, "cluster-a", now.Add(time.Minute))
	wantErr(t, "Join at the expiry of the token", err, runner.ErrTokenExpired)

	revoked := joinToken(t, f, time.Hour)

	tokens, err := h.Pools.JoinTokens(t.Context(), f.pool.ID)
	if err != nil || len(tokens) != 2 {
		t.Fatalf("JoinTokens = %+v, %v", tokens, err)
	}

	for i := range tokens {
		if tokens[i].SHA256 != hash(revoked) {
			continue
		}

		if err = h.Pools.RevokeJoinToken(t.Context(), tokens[i].ID, f.fence, entries(f.fence)); err != nil {
			t.Fatalf("RevokeJoinToken: %v", err)
		}
	}

	_, err = join(t, f, revoked, "cluster-a", now)
	wantErr(t, "Join with a revoked token", err, runner.ErrTokenUsed)
}

func testJoinIsolation(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	secret := joinToken(t, f, time.Hour)

	req := joinRequest(t, secret, "laptop")
	req.Kind = runner.KindMachine
	req.Isolation = runner.IsolationProcess

	_, err := joinWith(t, f, secret, req, now)
	wantErr(t, "Join with process isolation that the pool does not list", err, runner.ErrInvalid)

	next := f.pool
	next.Isolation = []runner.Isolation{runner.IsolationProcess}

	if _, err := h.Pools.UpdatePool(t.Context(), next, f.fence, entries(f.fence)); err != nil {
		t.Fatalf("UpdatePool: %v", err)
	}

	if _, err := joinWith(t, f, secret, req, now); err != nil {
		t.Fatalf("Join with listed process isolation: %v", err)
	}
}

func testJoinedWithTokenID(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	secret := joinToken(t, f, time.Hour)

	tok, _, err := h.Members.LookupJoin(t.Context(), hash(secret))
	if err != nil || tok.ID == "" {
		t.Fatalf("LookupJoin = %+v, %v", tok, err)
	}

	r, err := join(t, f, secret, "cluster-a", now)
	if err != nil || r.JoinedWith != tok.ID {
		t.Fatalf("Join = %+v, %v, want JoinedWith %q, the ID of the join token", r, err, tok.ID)
	}

	later := now.Add(runner.OfflineAfter + time.Second)
	secret = joinTokenAt(t, f, later, time.Hour)

	tok, _, err = h.Members.LookupJoin(t.Context(), hash(secret))
	if err != nil || tok.ID == "" {
		t.Fatalf("LookupJoin of the second token = %+v, %v", tok, err)
	}

	joined, err := joinWith(t, f, secret, joinRequest(t, secret, "cluster-a"), later)
	if err != nil || !joined.Rejoined || joined.Runner.JoinedWith != tok.ID {
		t.Fatalf("Join again = %+v, %v, want JoinedWith %q, the ID of the second join token", joined, err, tok.ID)
	}

	stored, err := h.Members.Runner(t.Context(), r.ID)
	if err != nil || stored.JoinedWith != tok.ID {
		t.Fatalf("Runner = %+v, %v, want JoinedWith %q", stored, err, tok.ID)
	}
}

func testRejoinKeepsID(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	secret := joinToken(t, f, time.Hour)

	first, err := joinWith(t, f, secret, joinRequest(t, secret, "cluster-a"), now)
	if err != nil || first.Rejoined {
		t.Fatalf("Join = %+v, %v, want a new runner", first, err)
	}

	r := first.Runner
	next := newKey(t)
	next.CreatedAt = now.Add(runner.RotateKeyAfter)

	if _, err = rotate(t, f, r.ID, r.Key, next); err != nil {
		t.Fatalf("RotateKey: %v", err)
	}

	later := now.Add(runner.RotateKeyAfter + runner.OfflineAfter + time.Second)
	secret = joinTokenAt(t, f, later, time.Hour)

	joined, err := joinWith(t, f, secret, joinRequest(t, secret, "cluster-a"), later)
	again := joined.Runner

	if err != nil || !joined.Rejoined || again.ID != r.ID || bytes.Equal(again.Key.Public, next.Public) {
		t.Fatalf("Join again = %+v, %v, want a join again of ID %s with a new key", joined, err, r.ID)
	}

	if len(again.PreviousKey.Public) != 0 || !again.RotatedAt.IsZero() || len(again.RotationKeys(later)) != 1 {
		t.Fatalf("Join again kept the previous key %x of %v, want none", again.PreviousKey.Public, again.RotatedAt)
	}

	_, err = rotate(t, f, r.ID, r.Key, again.Key)
	wantErr(t, "RotateKey with a key from before the join again", err, runner.ErrBadProof)

	if _, err = h.Members.Heartbeat(t.Context(), again.ID, again.Release, later); err != nil {
		t.Fatalf("Heartbeat after the join again: %v", err)
	}
}

func testKeyExpired(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	r, err := join(t, f, joinToken(t, f, time.Hour), "cluster-a", now)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	got, err := h.Members.Heartbeat(t.Context(), r.ID, r.Release, now.Add(runner.MaxKeyAge))
	if err != nil || !got.LastSeenAt.Equal(now.Add(runner.MaxKeyAge)) {
		t.Fatalf("Heartbeat at the key age limit = %+v, %v", got, err)
	}

	_, err = h.Members.Heartbeat(t.Context(), r.ID, r.Release, now.Add(runner.MaxKeyAge+time.Second))
	wantErr(t, "Heartbeat after the key age limit", err, runner.ErrKeyExpired)

	late := newKey(t)
	late.CreatedAt = now.Add(runner.MaxKeyAge + time.Second)

	_, err = rotate(t, f, r.ID, r.Key, late)
	wantErr(t, "RotateKey after the key age limit", err, runner.ErrKeyExpired)
}

func testRetired(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	r, err := join(t, f, joinToken(t, f, time.Hour), "cluster-a", now)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	if err = h.Members.SetDraining(t.Context(), r.ID, true, f.fence, entries(f.fence)); err != nil {
		t.Fatalf("SetDraining: %v", err)
	}

	got, err := h.Members.Heartbeat(t.Context(), r.ID, r.Release, now)
	if err != nil || !got.Draining {
		t.Fatalf("Heartbeat of a draining runner = %+v, %v", got, err)
	}

	for range 2 {
		if err = h.Members.Retire(t.Context(), r.ID, now, f.fence, entries(f.fence)); err != nil {
			t.Fatalf("Retire: %v", err)
		}
	}

	_, err = h.Members.Heartbeat(t.Context(), r.ID, r.Release, now)
	wantErr(t, "Heartbeat of a retired runner", err, runner.ErrRetired)

	runners, err := h.Members.Runners(t.Context(), f.pool.ID)
	if err != nil || len(runners) != 0 {
		t.Fatalf("Runners after Retire = %+v, %v", runners, err)
	}

	secret := joinToken(t, f, time.Hour)

	fresh, err := joinWith(t, f, secret, joinRequest(t, secret, "cluster-a"), now)
	if err != nil || fresh.Rejoined || fresh.Runner.ID == r.ID {
		t.Fatalf("Join with the name of a retired runner = %+v, %v, want a new runner", fresh, err)
	}
}

func testRotateKey(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	r, err := join(t, f, joinToken(t, f, time.Hour), "cluster-a", now)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	at := now.Add(runner.RotateKeyAfter + time.Hour)
	next := newKey(t)
	next.CreatedAt = at

	got, err := rotate(t, f, r.ID, r.Key, next)
	if err != nil || !bytes.Equal(got.Key.Public, next.Public) || !got.Key.CreatedAt.Equal(at) {
		t.Fatalf("RotateKey = %+v, %v", got, err)
	}

	if !bytes.Equal(got.PreviousKey.Public, r.Key.Public) || !got.RotatedAt.Equal(at) {
		t.Fatalf("RotateKey kept the previous key %x at %v, want %x at %v", got.PreviousKey.Public, got.RotatedAt,
			r.Key.Public, at)
	}

	retry := next
	retry.CreatedAt = at.Add(time.Minute)

	again, err := rotate(t, f, r.ID, r.Key, retry)
	if err != nil || !again.Key.CreatedAt.Equal(at) || !bytes.Equal(again.PreviousKey.Public, r.Key.Public) {
		t.Fatalf("RotateKey retry = %+v, %v, want no change", again, err)
	}

	checkRotationKeys(t, &again, r.Key, at)

	if _, err := h.Members.Heartbeat(t.Context(), r.ID, r.Release, now.Add(runner.MaxKeyAge+time.Hour)); err != nil {
		t.Fatalf("Heartbeat after a rotation, past the age of the old key: %v", err)
	}
}

func testRotateWithPreviousKey(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	r, err := join(t, f, joinToken(t, f, time.Hour), "cluster-a", now)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	at := now.Add(runner.RotateKeyAfter)
	rotateTo := func(signer, k runner.Key, when time.Time) (runner.Runner, error) {
		k.CreatedAt = when

		return rotate(t, f, r.ID, signer, k)
	}

	second, third := newKey(t), newKey(t)
	if _, err = rotateTo(r.Key, second, at); err != nil {
		t.Fatalf("RotateKey: %v", err)
	}

	_, err = rotateTo(r.Key, third, at.Add(time.Minute))
	wantErr(t, "RotateKey to another key with the previous key in the grace window", err, runner.ErrBadProof)

	_, err = rotateTo(newKey(t), third, at.Add(time.Minute))
	wantErr(t, "RotateKey with a key that the runner never had", err, runner.ErrBadProof)

	_, err = rotateTo(r.Key, second, at.Add(runner.RotateGrace+time.Second))
	wantErr(t, "RotateKey retry with the previous key after the grace window", err, runner.ErrBadProof)

	stored, err := h.Members.Runner(t.Context(), r.ID)
	if err != nil || !bytes.Equal(stored.Key.Public, second.Public) || !bytes.Equal(stored.PreviousKey.Public,
		r.Key.Public) {
		t.Fatalf("Runner after refused rotations = %+v, %v, want the second key, after the first", stored, err)
	}

	got, err := rotateTo(second, third, at.Add(runner.RotateGrace+time.Second))
	if err != nil || !bytes.Equal(got.Key.Public, third.Public) || !bytes.Equal(got.PreviousKey.Public,
		second.Public) {
		t.Fatalf("RotateKey with the current key = %+v, %v, want the third key, after the second", got, err)
	}

	_, err = rotateTo(r.Key, third, at.Add(runner.RotateGrace+2*time.Second))
	wantErr(t, "RotateKey with a key from before the previous key", err, runner.ErrBadProof)
}

// handoff is a runner with a claim of its pool and a handoff token for it,
// issued at now.
type handoff struct {
	f      fixture
	r      runner.Runner
	c      durable.Claim
	tok    runner.HandoffToken
	secret string
}

// handoffSetUp joins a runner and claims an operation of the pool for it.
func handoffSetUp(t *testing.T, h Harness) handoff {
	t.Helper()

	return handoffOfJob(t, h, "")
}

// handoffOfJob is handoffSetUp for a claim of the job jobID. The store keeps
// the first record of a claim, and a handoff token writes one with no job. So
// the record of the job comes first, as in the poll.
func handoffOfJob(t *testing.T, h Harness, jobID string) handoff {
	t.Helper()

	f := setUp(t, h)

	r, err := join(t, f, joinToken(t, f, time.Hour), "cluster-a", now)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	c, err := h.Domain.ClaimLease(t.Context(), job.RunnerKind(f.pool.ID), r.ID, longLease)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	if jobID != "" {
		if err = h.Sessions.RecordClaim(t.Context(), c, jobID, 2); err != nil {
			t.Fatalf("RecordClaim: %v", err)
		}
	}

	tok, secret := handoffToken(t, c, r.ID, now)

	if err = issueHandoff(t, h, tok, c, f.fence); err != nil {
		t.Fatalf("IssueHandoffToken: %v", err)
	}

	return handoff{f: f, r: r, c: c, tok: tok, secret: secret}
}

func testHandoffTokenSingleUse(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	r, tok, secret := l.r, l.tok, l.secret

	s, err := h.Sessions.OpenSession(
		t.Context(),
		hash(secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	if err != nil || s.ID == "" || s.Operation != tok.Operation || s.Runner != r.ID {
		t.Fatalf("OpenSession = %+v, %v", s, err)
	}

	got, err := h.Sessions.Session(t.Context(), s.ID)
	if err != nil || got.Token != tok.Token {
		t.Fatalf("Session = %+v, %v", got, err)
	}

	_, err = h.Sessions.OpenSession(
		t.Context(),
		hash(secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	wantErr(t, "a second OpenSession with one handoff token", err, runner.ErrTokenUsed)

	_, err = h.Sessions.OpenSession(
		t.Context(),
		hash(runner.HandoffTokenPrefix+"unknown"),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	wantErr(t, "OpenSession with an unknown token", err, runner.ErrNotFound)
}

// handoffTokenChecker is the check of a handoff token that the session stores
// implement next to runner.SessionStore.
type handoffTokenChecker interface {
	CheckHandoffToken(ctx context.Context, sha256 string, kind runner.SessionKind, now time.Time) error
}

// testCheckHandoffToken checks that CheckHandoffToken gives the answer that
// OpenSession would give, and changes nothing: a live token passes any number
// of checks and still opens one session, a token of the other kind or an
// unknown token is not found, an unknown kind is invalid, a token after its
// expiry is expired, and a used token is used.
func testCheckHandoffToken(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	sum := hash(l.secret)

	checker, ok := h.Sessions.(handoffTokenChecker)
	if !ok {
		t.Fatal("the session store has no CheckHandoffToken")
	}

	for range 2 {
		if err := checker.CheckHandoffToken(t.Context(), sum, runner.SessionKindLauncher, now); err != nil {
			t.Fatalf("CheckHandoffToken of a live token = %v, want nil", err)
		}
	}

	wantErr(t, "CheckHandoffToken of the other kind",
		checker.CheckHandoffToken(t.Context(), sum, runner.SessionKindProxy, now), runner.ErrNotFound)
	wantErr(t, "CheckHandoffToken of an unknown token",
		checker.CheckHandoffToken(t.Context(), hash(runner.HandoffTokenPrefix+"unknown"),
			runner.SessionKindLauncher, now), runner.ErrNotFound)
	wantErr(t, "CheckHandoffToken of an unknown kind",
		checker.CheckHandoffToken(t.Context(), sum, runner.SessionKind("unknown"), now), runner.ErrInvalid)
	wantErr(t, "CheckHandoffToken after the expiry",
		checker.CheckHandoffToken(t.Context(), sum, runner.SessionKindLauncher,
			now.Add(runner.HandoffTokenTTL+time.Second)), runner.ErrTokenExpired)

	_, err := h.Sessions.OpenSession(
		t.Context(), sum,
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil}, now,
	)
	if err != nil {
		t.Fatalf("OpenSession after the checks = %v, want a session: a check must not use the token", err)
	}

	wantErr(t, "CheckHandoffToken of a used token",
		checker.CheckHandoffToken(t.Context(), sum, runner.SessionKindLauncher, now), runner.ErrTokenUsed)
}

// testSessionStepUser checks that OpenSession stores the step user and that
// Session returns it, and that a proxy session refuses a step user.
func testSessionStepUser(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	step := &runner.StepUser{UID: 3000, GID: 3001}

	_, err := h.Sessions.OpenSession(
		t.Context(),
		hash(l.secret),
		runner.SessionOpen{Kind: runner.SessionKindProxy, Key: newKey(t), StepUser: step},
		now,
	)
	wantErr(t, "OpenSession of a proxy session with a step user", err, runner.ErrInvalid)

	s, err := h.Sessions.OpenSession(
		t.Context(),
		hash(l.secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: step},
		now,
	)
	if err != nil || s.StepUser == nil || *s.StepUser != *step {
		t.Fatalf("OpenSession = %+v, %v, want the step user %+v", s, err, *step)
	}

	got, err := h.Sessions.Session(t.Context(), s.ID)
	if err != nil || got.StepUser == nil || *got.StepUser != *step {
		t.Fatalf("Session = %+v, %v, want the step user %+v", got, err, *step)
	}

	// The returned value is a copy: a change of it does not reach the store.
	s.StepUser.UID = 1

	again, err := h.Sessions.Session(t.Context(), s.ID)
	if err != nil || again.StepUser == nil || again.StepUser.UID != step.UID {
		t.Fatalf("Session after a change of the copy = %+v, %v, want the stored step user", again, err)
	}
}

// testSessionNoStepUser checks that a session opened with no step user has a
// nil StepUser, in the answer of OpenSession and in the answer of Session.
func testSessionNoStepUser(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)

	plain, err := h.Sessions.OpenSession(
		t.Context(),
		hash(l.secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	if err != nil || plain.StepUser != nil {
		t.Fatalf("OpenSession with no step user = %+v, %v, want a nil StepUser", plain, err)
	}

	read, err := h.Sessions.Session(t.Context(), plain.ID)
	if err != nil || read.StepUser != nil {
		t.Fatalf("Session with no step user = %+v, %v, want a nil StepUser", read, err)
	}
}

func testHandoffTokenClaim(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	f, r, secret := l.f, l.r, l.secret

	_, err := h.Sessions.OpenSession(
		t.Context(),
		hash(secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now.Add(runner.HandoffTokenTTL),
	)
	wantErr(t, "OpenSession at the expiry of the token", err, runner.ErrTokenExpired)

	sweep, err := h.Domain.ClaimLease(t.Context(), runner.SweepKind(f.pool.ID), r.ID, longLease)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	tok, _ := handoffToken(t, sweep, r.ID, now)

	err = issueHandoff(t, h, tok, sweep, f.fence)
	wantErr(t, "IssueHandoffToken for a kind of the other purpose", err, runner.ErrInvalid)

	c, err := h.Domain.ClaimLease(t.Context(), job.RunnerKind(f.pool.ID), r.ID, longLease)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	if _, err = h.Domain.Takeover(t.Context(), c); err != nil {
		t.Fatalf("Takeover: %v", err)
	}

	tok.Operation, tok.Token = string(c.Operation), c.Token

	err = issueHandoff(t, h, tok, c, f.fence)
	wantErr(t, "IssueHandoffToken for a claim that a takeover replaced", err, runner.ErrClaimLost)
}

func testSessionAfterTakeover(t *testing.T, h Harness) {
	t.Helper()

	l := handoffOfJob(t, h, "job-1")
	r, secret := l.r, l.secret

	s, err := h.Sessions.OpenSession(
		t.Context(),
		hash(secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	_, err = h.Sessions.EndedSession(t.Context(), s.ID)
	wantErr(t, "EndedSession with a live claim", err, runner.ErrNotFound)

	_, err = h.Sessions.EndedSession(t.Context(), "rjs-unknown")
	wantErr(t, "EndedSession of an unknown session", err, runner.ErrNotFound)

	if _, err = h.Domain.Takeover(t.Context(), durableClaim(s, r)); err != nil {
		t.Fatalf("Takeover: %v", err)
	}

	_, err = h.Sessions.Session(t.Context(), s.ID)
	wantErr(t, "Session after a takeover", err, runner.ErrClaimLost)

	ended, err := h.Sessions.EndedSession(t.Context(), s.ID)
	if err != nil {
		t.Fatalf("EndedSession after a takeover: %v", err)
	}

	if ended.ID != s.ID || ended.Kind != s.Kind || !slices.Equal(ended.Key.Public, s.Key.Public) ||
		string(ended.Claim.Operation) != s.Operation || ended.Claim.Token != s.Token || ended.Claim.Owner != s.Runner ||
		ended.Job != "job-1" {
		t.Fatalf("EndedSession = %+v, want the facts of %+v and job-1", ended, s)
	}
}

// claimSessions are the two sessions of one claim.
type claimSessions struct{ launcher, proxy runner.Session }

// bothSessions opens a launcher session and a proxy session of the claim of l.
func bothSessions(t *testing.T, h Harness, l *handoff) claimSessions {
	t.Helper()

	secret := runner.HandoffTokenPrefix + randomHex(t)
	tok := l.tok
	tok.Kind, tok.SHA256 = runner.SessionKindProxy, hash(secret)

	if err := issueHandoff(t, h, tok, l.c, l.f.fence); err != nil {
		t.Fatalf("IssueHandoffToken of kind proxy: %v", err)
	}

	open := func(s string, kind runner.SessionKind) runner.Session {
		out, err := h.Sessions.OpenSession(
			t.Context(), hash(s), runner.SessionOpen{Kind: kind, Key: newKey(t), StepUser: nil}, now,
		)
		if err != nil {
			t.Fatalf("OpenSession of kind %s: %v", kind, err)
		}

		return out
	}

	return claimSessions{
		launcher: open(l.secret, runner.SessionKindLauncher), proxy: open(secret, runner.SessionKindProxy),
	}
}

func testLateProxySession(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	both := bothSessions(t, h, &l)
	launcher, proxy := &both.launcher, &both.proxy

	_, err := h.Sessions.LateProxySession(t.Context(), proxy.ID)
	wantErr(t, "LateProxySession before the end", err, runner.ErrClaimLost)

	if err = h.Domain.End(t.Context(), l.c); err != nil {
		t.Fatalf("End: %v", err)
	}

	got, err := h.Sessions.LateProxySession(t.Context(), proxy.ID)
	if err != nil || got.Session.ID != proxy.ID || got.Session.Kind != runner.SessionKindProxy ||
		got.Session.Token != proxy.Token || got.Session.Runner != l.r.ID ||
		!bytes.Equal(got.Session.Key.Public, proxy.Key.Public) {
		t.Fatalf("LateProxySession after the end = %+v, %v; want the proxy session", got, err)
	}

	_, err = h.Sessions.LateProxySession(t.Context(), launcher.ID)
	wantErr(t, "LateProxySession of a launcher session", err, runner.ErrClaimLost)

	_, err = h.Sessions.LateProxySession(t.Context(), "rps-unknown")
	wantErr(t, "LateProxySession of an unknown session", err, runner.ErrNotFound)

	// The other calls still refuse the session.
	_, err = h.Sessions.Session(t.Context(), proxy.ID)
	wantErr(t, "Session after the end", err, runner.ErrClaimLost)
}

func testLateProxySessionReplaced(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	proxy := bothSessions(t, h, &l).proxy

	next, err := h.Domain.Takeover(t.Context(), l.c)
	if err != nil {
		t.Fatalf("Takeover: %v", err)
	}

	_, err = h.Sessions.LateProxySession(t.Context(), proxy.ID)
	wantErr(t, "LateProxySession after a takeover", err, runner.ErrClaimLost)

	if err = h.Domain.End(t.Context(), next); err != nil {
		t.Fatalf("End: %v", err)
	}

	_, err = h.Sessions.LateProxySession(t.Context(), proxy.ID)
	wantErr(t, "LateProxySession of the replaced claim after the end", err, runner.ErrClaimLost)
}

func testLateProxySessionRetired(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	proxy := bothSessions(t, h, &l).proxy

	if err := h.Domain.End(t.Context(), l.c); err != nil {
		t.Fatalf("End: %v", err)
	}

	if err := h.Members.Retire(t.Context(), l.r.ID, now, l.f.fence, entries(l.f.fence)); err != nil {
		t.Fatalf("Retire: %v", err)
	}

	_, err := h.Sessions.LateProxySession(t.Context(), proxy.ID)
	wantErr(t, "LateProxySession of a retired runner", err, runner.ErrRetired)
}

func testAuditEntries(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	secret := joinToken(t, f, time.Hour)

	if _, err := join(t, f, secret, "cluster-a", now); err != nil {
		t.Fatalf("Join: %v", err)
	}

	got, err := h.Domain.AuditEntries(t.Context(), "acme")
	if err != nil || len(got) != 3 {
		t.Fatalf("AuditEntries = %d, %v, want 3: the pool, the join token and the join", len(got), err)
	}

	for i := range got {
		if got[i].FenceVersion != f.fence.FailoverVersion {
			t.Errorf("entry %s has the fence version %d, want %d", got[i].Action, got[i].FenceVersion,
				f.fence.FailoverVersion)
		}
	}
}

func testRejoinNeedsOffline(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	first, err := join(t, f, joinToken(t, f, time.Hour), "cluster-a", now)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	c, err := h.Domain.ClaimLease(t.Context(), job.RunnerKind(f.pool.ID), first.ID, longLease)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	online := now.Add(runner.OfflineAfter)

	_, err = join(t, f, joinTokenAt(t, f, online, time.Hour), "cluster-a", online)
	wantErr(t, "Join again of an online runner", err, runner.ErrRunnerOnline)

	offline := now.Add(runner.OfflineAfter + time.Second)
	secret := joinTokenAt(t, f, offline, time.Hour)

	joined, err := joinWith(t, f, secret, joinRequest(t, secret, "cluster-a"), offline)
	again := joined.Runner

	if err != nil || !joined.Rejoined || again.ID != first.ID || bytes.Equal(again.Key.Public, first.Key.Public) {
		t.Fatalf("Join again of an offline runner = %+v, %v, want a join again of ID %s with a new key", joined, err,
			first.ID)
	}

	if joined.PreviousKeyID != first.Key.ID() || !slices.Equal(joined.EndedClaims, []string{string(c.Operation)}) {
		t.Fatalf("Join again = previous key %q and ended claims %v, want %q and [%s]", joined.PreviousKeyID,
			joined.EndedClaims, first.Key.ID(), c.Operation)
	}

	tok, _ := handoffToken(t, c, first.ID, offline)

	err = issueHandoff(t, h, tok, c, f.fence)
	wantErr(t, "IssueHandoffToken for a claim of the old key", err, runner.ErrClaimLost)
}

func testRetireEndsSessions(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)

	s, err := h.Sessions.OpenSession(
		t.Context(),
		hash(l.secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	if err = h.Members.Retire(t.Context(), l.r.ID, now, l.f.fence, entries(l.f.fence)); err != nil {
		t.Fatalf("Retire: %v", err)
	}

	_, err = h.Sessions.Session(t.Context(), s.ID)
	wantErr(t, "Session of a retired runner", err, runner.ErrRetired)
}

func testHandoffTokenOwner(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	f := l.f

	other, err := join(t, f, joinToken(t, f, time.Hour), "cluster-b", now)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	c, err := h.Domain.ClaimLease(t.Context(), job.RunnerKind(f.pool.ID), l.r.ID, longLease)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	stolen, _ := handoffToken(t, c, other.ID, now)

	err = issueHandoff(t, h, stolen, c, f.fence)
	if !errors.Is(err, runner.ErrClaimLost) && !errors.Is(err, runner.ErrNotFound) {
		t.Fatalf("IssueHandoffToken for the claim of another runner = %v, want ErrClaimLost or ErrNotFound", err)
	}

	asOwner := c
	asOwner.Owner = other.ID

	err = issueHandoff(t, h, stolen, asOwner, f.fence)
	if !errors.Is(err, runner.ErrClaimLost) && !errors.Is(err, runner.ErrNotFound) {
		t.Fatalf("IssueHandoffToken with a claim that names another owner = %v, want ErrClaimLost or ErrNotFound", err)
	}

	_, err = h.Sessions.OpenSession(
		t.Context(),
		stolen.SHA256,
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	wantErr(t, "OpenSession with a refused token", err, runner.ErrNotFound)
}

func testHandoffTokenReplace(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	f, c := l.f, l.c

	replace := func(old, next runner.HandoffToken, want runner.HandoffTokenState) {
		t.Helper()

		var got []runner.HandoffReplacement

		before := auditCount(t, f)

		err := h.Sessions.IssueHandoffToken(t.Context(), next, c, f.fence,
			func(replaced runner.HandoffReplacement) []audit.Entry {
				got = append(got, replaced)

				return entries(f.fence)
			})
		if err != nil {
			t.Fatalf("IssueHandoffToken again: %v", err)
		}

		if len(got) != 1 || got[0].State != want || !got[0].ExpiresAt.Equal(old.ExpiresAt) {
			t.Fatalf("replacements = %+v, want one with the state %q and the expiry %v", got, want, old.ExpiresAt)
		}

		if n := auditCount(t, f); n != before+1 {
			t.Fatalf("audit entries after the replacement = %d, want %d", n, before+1)
		}
	}

	second := l.tok
	second.SHA256 = hash(runner.HandoffTokenPrefix + randomHex(t))
	second.IssuedAt = l.tok.ExpiresAt.Add(-time.Millisecond)
	second.ExpiresAt = now.Add(runner.HandoffTokenTTL / 2)
	replace(l.tok, second, runner.HandoffTokenGood)

	secret := runner.HandoffTokenPrefix + randomHex(t)
	next := l.tok
	next.SHA256 = hash(secret)
	next.IssuedAt = second.ExpiresAt
	replace(second, next, runner.HandoffTokenExpired)

	_, err := h.Sessions.OpenSession(
		t.Context(),
		hash(l.secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	wantErr(t, "OpenSession with the replaced token", err, runner.ErrNotFound)

	_, err = h.Sessions.OpenSession(
		t.Context(),
		hash(secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	if err != nil {
		t.Fatalf("OpenSession with the new token: %v", err)
	}

	late := next
	late.SHA256 = hash(runner.HandoffTokenPrefix + randomHex(t))

	err = issueHandoff(t, h, late, c, f.fence)
	wantErr(t, "IssueHandoffToken for a claim with a session", err, runner.ErrConflict)
}

// testHandoffTokenReplaceRefused checks the replacements that the store refuses:
// an entry that it cannot append, a stale fence and the fence of another
// namespace. The first token then still opens a session, the new one opens
// nothing, and no entry is stored.
func testHandoffTokenReplaceRefused(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	f := l.f

	other, err := h.Domain.CreateNamespace(t.Context(), "globex")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	stale := f.fence
	stale.FailoverVersion--

	badEntry := entries(f.fence)
	badEntry[0].Action = ""

	for _, tc := range []struct {
		name  string
		fence namespace.Fence
		entry []audit.Entry
		want  error
	}{
		{"an entry that is not valid", f.fence, badEntry, audit.ErrInvalidEntry},
		{"an entry of another namespace", f.fence, entries(other), audit.ErrInvalidEntry},
		{"a stale fence", stale, entries(stale), namespace.ErrFenced},
		{"the fence of another namespace", other, entries(other), runner.ErrNotFound},
	} {
		before, secret := auditCount(t, f), runner.HandoffTokenPrefix+randomHex(t)
		next := l.tok
		next.SHA256 = hash(secret)

		err = h.Sessions.IssueHandoffToken(t.Context(), next, l.c, tc.fence,
			func(runner.HandoffReplacement) []audit.Entry { return tc.entry })
		wantErr(t, "IssueHandoffToken with "+tc.name, err, tc.want)

		if n := auditCount(t, f); n != before {
			t.Fatalf("audit entries after %s = %d, want %d", tc.name, n, before)
		}

		_, err = h.Sessions.OpenSession(t.Context(), hash(secret),
			runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil}, now)
		wantErr(t, "OpenSession with the refused token", err, runner.ErrNotFound)
	}

	_, err = h.Sessions.OpenSession(t.Context(), hash(l.secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil}, now)
	if err != nil {
		t.Fatalf("OpenSession with the first token after the refused replacements: %v", err)
	}
}

// auditCount returns the number of audit entries of the namespace of f.
func auditCount(t *testing.T, f fixture) int {
	t.Helper()

	e, err := f.h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("AuditEntries: %v", err)
	}

	return len(e)
}

// issueHandoff stores the handoff token tok for the claim c, with the entry of
// a replacement.
func issueHandoff(t *testing.T, h Harness, tok runner.HandoffToken, c durable.Claim, fence namespace.Fence) error {
	t.Helper()

	return h.Sessions.IssueHandoffToken(t.Context(), tok, c, fence,
		func(runner.HandoffReplacement) []audit.Entry { return entries(fence) })
}

// testSessionKindOwn checks that a token opens only a session of its own kind,
// that a refused open uses no token, and that a token of the other kind does
// not replace the token of a kind.
func testSessionKindOwn(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	c := durable.Claim{
		Operation: durable.ID(l.tok.Operation),
		Owner:     l.r.ID,
		Token:     l.tok.Token,
		ExpiresAt: time.Time{},
	}

	proxySecret := runner.HandoffTokenPrefix + randomHex(t)
	proxy := l.tok
	proxy.Kind = runner.SessionKindProxy
	proxy.SHA256 = hash(proxySecret)

	if err := issueHandoff(t, h, proxy, c, l.f.fence); err != nil {
		t.Fatalf("IssueHandoffToken of kind proxy for a claim with a launcher token: %v", err)
	}

	_, err := h.Sessions.OpenSession(
		t.Context(),
		hash(l.secret),
		runner.SessionOpen{Kind: runner.SessionKindProxy, Key: newKey(t), StepUser: nil},
		now,
	)
	wantErr(t, "OpenSession of the launcher token as a proxy session", err, runner.ErrNotFound)

	_, err = h.Sessions.OpenSession(
		t.Context(),
		hash(proxySecret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	wantErr(t, "OpenSession of the proxy token as a launcher session", err, runner.ErrNotFound)

	p, err := h.Sessions.OpenSession(
		t.Context(),
		hash(proxySecret),
		runner.SessionOpen{Kind: runner.SessionKindProxy, Key: newKey(t), StepUser: nil},
		now,
	)
	if err != nil || p.Kind != runner.SessionKindProxy || p.Operation != l.tok.Operation || p.Token != l.tok.Token {
		t.Fatalf("OpenSession of the proxy token as a proxy session = %+v, %v", p, err)
	}

	s, err := h.Sessions.OpenSession(
		t.Context(),
		hash(l.secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	if err != nil || s.Kind != runner.SessionKindLauncher || s.Runner != l.r.ID {
		t.Fatalf("OpenSession of the launcher token as a launcher session = %+v, %v", s, err)
	}

	_, err = h.Sessions.OpenSession(
		t.Context(),
		hash(l.secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	wantErr(t, "a second OpenSession with the launcher token", err, runner.ErrTokenUsed)
}

// testSessionKindOnePerKind checks that a claim has at most one session of
// each kind, and that a token of a kind that has a session conflicts.
func testSessionKindOnePerKind(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	c := durable.Claim{
		Operation: durable.ID(l.tok.Operation),
		Owner:     l.r.ID,
		Token:     l.tok.Token,
		ExpiresAt: time.Time{},
	}

	_, err := h.Sessions.OpenSession(
		t.Context(),
		hash(l.secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	if err != nil {
		t.Fatalf("OpenSession of the launcher token: %v", err)
	}

	proxySecret := runner.HandoffTokenPrefix + randomHex(t)
	proxy := l.tok
	proxy.Kind = runner.SessionKindProxy
	proxy.SHA256 = hash(proxySecret)

	if err = issueHandoff(t, h, proxy, c, l.f.fence); err != nil {
		t.Fatalf("IssueHandoffToken of kind proxy for a claim with a launcher session: %v", err)
	}

	_, err = h.Sessions.OpenSession(
		t.Context(),
		hash(proxySecret),
		runner.SessionOpen{Kind: runner.SessionKindProxy, Key: newKey(t), StepUser: nil},
		now,
	)
	if err != nil {
		t.Fatalf("OpenSession of the proxy token: %v", err)
	}

	again := proxy
	again.SHA256 = hash(runner.HandoffTokenPrefix + randomHex(t))

	err = issueHandoff(t, h, again, c, l.f.fence)
	wantErr(t, "IssueHandoffToken of kind proxy for a claim with a proxy session", err, runner.ErrConflict)

	_, err = h.Sessions.OpenSession(
		t.Context(),
		hash(proxySecret),
		runner.SessionOpen{Kind: runner.SessionKindProxy, Key: newKey(t), StepUser: nil},
		now,
	)
	wantErr(t, "a second proxy OpenSession for the claim", err, runner.ErrTokenUsed)
}

// testNonce uses the time of the machine, because the clock of the store
// decides. No case passes a time to the store.
func testNonce(t *testing.T, h Harness) {
	t.Helper()

	nonce := randomHex(t)
	expires := time.Now().Add(runner.NonceTTL)
	use := func(subject, nonce string, expires time.Time) error {
		return h.Sessions.UseNonce(t.Context(), subject, nonce, expires)
	}

	if err := use("rn-1", nonce, expires); err != nil {
		t.Fatalf("UseNonce: %v", err)
	}

	wantErr(t, "UseNonce of a nonce that the store holds", use("rn-1", nonce, expires), runner.ErrReplay)

	if err := use("rn-2", nonce, expires); err != nil {
		t.Fatalf("UseNonce of the nonce for another subject: %v", err)
	}

	if err := use("rn-1", randomHex(t), expires); err != nil {
		t.Fatalf("UseNonce of another nonce: %v", err)
	}
}

// testNonceClocks gives the store the proofs of three instances: one with the
// clock of the store, one 10 minutes ahead and one 10 minutes behind. Each
// instance accepts proofs with a time near its own clock.
func testNonceClocks(t *testing.T, h Harness) {
	t.Helper()

	const skew = 10 * time.Minute

	uses := map[string]func(nonce string, at time.Time) error{
		"UseNonce": func(nonce string, at time.Time) error {
			return h.Sessions.UseNonce(t.Context(), "rn-1", nonce, at.Add(runner.NonceTTL))
		},
	}

	if s, ok := h.Sessions.(runner.ConditionalNonceStore); ok {
		uses["UseNonceIf"] = func(nonce string, at time.Time) error {
			p := runner.Proof{Subject: "rn-1", Nonce: nonce, At: at, Signature: nil}

			return s.UseNonceIf(t.Context(), p, runner.NonceExpiry(p), func() bool { return true })
		}
	}

	for name, use := range uses {
		at, nonce := time.Now(), randomHex(t)

		if err := use(nonce, at); err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		// The write of the instance that is ahead deletes no nonce early.
		if err := use(randomHex(t), at.Add(skew)); err != nil {
			t.Fatalf("%s of an instance that is ahead: %v", name, err)
		}

		wantErr(t, name+" again after a write of an instance that is ahead", use(nonce, at), runner.ErrReplay)

		// The store may have deleted the nonce of an old proof, so it refuses
		// the proof each time, and keeps no nonce for it.
		old := randomHex(t)
		for range 2 {
			wantErr(t, name+" of an instance that is behind", use(old, at.Add(-skew)), runner.ErrProofStale)
		}
	}
}

// checkRotationKeys checks the keys that r, rotated from old at at, gives
// for a proof.
func checkRotationKeys(t *testing.T, r *runner.Runner, old runner.Key, at time.Time) {
	t.Helper()

	inGrace := r.RotationKeys(at.Add(runner.RotateGrace))
	if len(inGrace) != len([]runner.Key{r.Key, old}) || !bytes.Equal(inGrace[1].Public, old.Public) {
		t.Fatalf("RotationKeys in the grace window = %d keys, want the new and the old", len(inGrace))
	}

	other := r.ProofKeys(at.Add(time.Minute))
	if len(other) != 1 || !bytes.Equal(other[0].Public, r.Key.Public) {
		t.Fatalf("ProofKeys of another request = %d keys, want the new key only", len(other))
	}

	if late := r.RotationKeys(at.Add(runner.RotateGrace + time.Second)); len(late) != 1 {
		t.Fatalf("RotationKeys after the grace window = %d keys, want the new key only", len(late))
	}
}

func testRejoinKeepsSessions(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	f, r := l.f, l.r

	s, err := h.Sessions.OpenSession(
		t.Context(),
		hash(l.secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	waiting, err := h.Domain.ClaimLease(t.Context(), job.RunnerKind(f.pool.ID), r.ID, longLease)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	tok, _ := handoffToken(t, waiting, r.ID, now)
	if err = issueHandoff(t, h, tok, waiting, f.fence); err != nil {
		t.Fatalf("IssueHandoffToken: %v", err)
	}

	offline := now.Add(runner.OfflineAfter + time.Second)
	if _, err = join(t, f, joinTokenAt(t, f, offline, time.Hour), "cluster-a", offline); err != nil {
		t.Fatalf("Join again: %v", err)
	}

	if got, lost := h.Sessions.Session(t.Context(), s.ID); lost != nil || got.ID != s.ID {
		t.Fatalf("Session of a launcher after a join again of its runner = %+v, %v, want it live", got, lost)
	}

	_, err = h.Sessions.RunnerRenew(t.Context(), l.c, f.fence, runner.DefaultLease, offline)
	wantErr(t, "RunnerRenew of the claim with a session after a join again", err, runner.ErrSessionOpen)

	_, err = h.Sessions.RunnerRenew(t.Context(), waiting, f.fence, runner.DefaultLease, offline)
	wantErr(t, "RunnerRenew of a claim with no session after a join again", err, runner.ErrClaimLost)

	_, err = h.Sessions.OpenSession(
		t.Context(),
		tok.SHA256,
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		offline,
	)
	wantErr(t, "OpenSession for a claim with no session after a join again", err, runner.ErrClaimLost)
}

func testRunnerRenew(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	f, r, c := l.f, l.r, l.c

	got, err := h.Sessions.RunnerRenew(t.Context(), c, f.fence, runner.DefaultLease, now.Add(time.Minute))
	if err != nil || got.Token != c.Token {
		t.Fatalf("RunnerRenew = %+v, %v, want the claim of the same token", got, err)
	}

	_, err = h.Sessions.RunnerRenew(t.Context(), c, f.fence, 0, now)
	wantErr(t, "RunnerRenew with no lease", err, runner.ErrInvalid)

	other := c
	other.Owner = "rn-other"

	_, err = h.Sessions.RunnerRenew(t.Context(), other, f.fence, runner.DefaultLease, now)
	wantErr(t, "RunnerRenew of a claim with another owner", err, runner.ErrClaimLost)

	limit := now.Add(runner.MaxSessionWait)

	if _, err = h.Sessions.RunnerRenew(t.Context(), c, f.fence, runner.DefaultLease, limit); err != nil {
		t.Fatalf("RunnerRenew at the session wait limit: %v", err)
	}

	late, _ := handoffToken(t, c, r.ID, now.Add(runner.MaxSessionWait-time.Minute))
	if err = issueHandoff(t, h, late, c, f.fence); err != nil {
		t.Fatalf("IssueHandoffToken near the session wait limit: %v", err)
	}

	after := now.Add(runner.MaxSessionWait + time.Second)

	_, err = h.Sessions.RunnerRenew(t.Context(), c, f.fence, runner.DefaultLease, after)
	wantErr(t, "RunnerRenew after the session wait limit", err, runner.ErrSessionWaitPassed)
	wantErr(t, "RunnerRenew after the session wait limit, as a lost claim", err, runner.ErrClaimLost)

	// The store releases nothing: the operation is still running with the
	// same token, and the caller releases it through its claimer.
	rec, err := h.Sessions.LookupClaim(t.Context(), c)
	if err != nil || rec.HasSession {
		t.Fatalf("LookupClaim after the session wait limit = %+v, %v, want the live claim with no session", rec, err)
	}

	_, err = h.Sessions.OpenSession(
		t.Context(),
		late.SHA256,
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		after,
	)
	wantErr(t, "OpenSession after the session wait limit", err, runner.ErrClaimLost)

	_, err = h.Sessions.RunnerRenew(t.Context(), c, f.fence, runner.DefaultLease, after)
	wantErr(t, "RunnerRenew again after the session wait limit", err, runner.ErrSessionWaitPassed)

	renewed, err := h.Domain.ClaimLease(t.Context(), job.RunnerKind(f.pool.ID), r.ID, longLease)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	_, err = h.Sessions.RunnerRenew(t.Context(), renewed, f.fence, runner.DefaultLease, time.Now())
	wantErr(t, "RunnerRenew of a claim with no record", err, runner.ErrClaimLost)

	// The claim time of a recorded claim is the database time: the times
	// below are from the clock of the cases, which is the same clock.
	start := time.Now()

	if err = h.Sessions.RecordClaim(t.Context(), renewed, "", 0); err != nil {
		t.Fatalf("RecordClaim: %v", err)
	}

	if _, err = h.Sessions.RunnerRenew(t.Context(), renewed, f.fence, runner.DefaultLease, start); err != nil {
		t.Fatalf("RunnerRenew before a handoff token: %v", err)
	}

	tok, _ := handoffToken(t, renewed, r.ID, start.Add(runner.MaxSessionWait-time.Minute))
	if err = issueHandoff(t, h, tok, renewed, f.fence); err != nil {
		t.Fatalf("IssueHandoffToken: %v", err)
	}

	pastLimit := start.Add(runner.MaxSessionWait + time.Second)

	_, err = h.Sessions.OpenSession(
		t.Context(),
		tok.SHA256,
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		pastLimit,
	)
	wantErr(t, "OpenSession after the session wait limit from the recorded claim time", err, runner.ErrClaimLost)
}

func testRunnerRenewStaleFence(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	f, c := l.f, l.c

	newer, err := h.Domain.BumpFence(t.Context(), f.fence)
	if err != nil {
		t.Fatalf("BumpFence: %v", err)
	}

	_, err = h.Sessions.RunnerRenew(t.Context(), c, f.fence, runner.DefaultLease, now)
	wantErr(t, "RunnerRenew with a stale fence", err, namespace.ErrFenced)

	if _, err = h.Sessions.RunnerRenew(t.Context(), c, newer, runner.DefaultLease, now); err != nil {
		t.Fatalf("RunnerRenew with the new fence: %v", err)
	}
}

// sessionOf opens the job session of the claim that handoffSetUp made.
func sessionOf(t *testing.T, h Harness, l *handoff) runner.Session {
	t.Helper()

	s, err := h.Sessions.OpenSession(
		t.Context(),
		hash(l.secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	return s
}

func testSessionRenew(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	s := sessionOf(t, h, &l)

	check := func(what string) {
		t.Helper()

		lo := time.Now().Truncate(time.Millisecond)

		got, err := h.Sessions.SessionRenew(t.Context(), s.ID, l.f.fence, runner.DefaultLease)
		if err != nil {
			t.Fatalf("SessionRenew %s: %v", what, err)
		}

		if got.Operation != l.c.Operation || got.Token != l.c.Token || got.Owner != l.r.ID {
			t.Fatalf("SessionRenew %s = %+v, want the claim of the session", what, got)
		}

		// The expiry comes from the clock of the database, not from the
		// lease that the claim had.
		earliest, latest := lo.Add(runner.DefaultLease), time.Now().Add(runner.DefaultLease)
		if got.ExpiresAt.Before(earliest) || got.ExpiresAt.After(latest) {
			t.Fatalf("SessionRenew %s expiry = %v, want between %v and %v: the database time plus the lease", what,
				got.ExpiresAt, earliest, latest)
		}

		if _, err = h.Sessions.Session(t.Context(), s.ID); err != nil {
			t.Fatalf("Session after SessionRenew %s: %v", what, err)
		}
	}

	check("of a live claim")

	// A cancel does not stop the renewal: the launcher stops its step with
	// the grace period and still writes its log and its finish.
	if err := h.Canceler.Cancel(t.Context(), l.c); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	check("during a cancel")
}

// testSessionRenewBeforeCancelBound proves that a renewal is accepted while
// the cancel is younger than runner.SessionCancelBound.
func testSessionRenewBeforeCancelBound(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	s := sessionOf(t, h, &l)

	if err := h.Canceler.CancelAged(t.Context(), l.c, runner.SessionCancelBound-time.Minute); err != nil {
		t.Fatalf("CancelAged: %v", err)
	}

	if _, err := h.Sessions.SessionRenew(t.Context(), s.ID, l.f.fence, runner.DefaultLease); err != nil {
		t.Fatalf("SessionRenew shortly before the bound: %v", err)
	}
}

// testSessionRenewAfterCancelBound proves that a renewal is refused with
// ErrClaimLost when the cancel is older than runner.SessionCancelBound.
func testSessionRenewAfterCancelBound(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	s := sessionOf(t, h, &l)

	if _, err := h.Sessions.SessionRenew(t.Context(), s.ID, l.f.fence, runner.DefaultLease); err != nil {
		t.Fatalf("SessionRenew before the cancel: %v", err)
	}

	if err := h.Canceler.CancelAged(t.Context(), l.c, runner.SessionCancelBound+time.Minute); err != nil {
		t.Fatalf("CancelAged: %v", err)
	}

	_, err := h.Sessions.SessionRenew(t.Context(), s.ID, l.f.fence, 5*runner.DefaultLease)
	wantErr(t, "SessionRenew after the bound", err, runner.ErrClaimLost)

	// The same rule holds on the next renewal: the refusal is not a one-time event.
	_, err = h.Sessions.SessionRenew(t.Context(), s.ID, l.f.fence, runner.DefaultLease)
	wantErr(t, "SessionRenew after the bound, again", err, runner.ErrClaimLost)
}

// testSessionRenewCancelWithoutTime proves that a renewal fails closed when a
// cancel is requested and the store holds no time for it.
func testSessionRenewCancelWithoutTime(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	s := sessionOf(t, h, &l)

	if err := h.Canceler.CancelUntimed(t.Context(), l.c); err != nil {
		t.Fatalf("CancelUntimed: %v", err)
	}

	_, err := h.Sessions.SessionRenew(t.Context(), s.ID, l.f.fence, runner.DefaultLease)
	wantErr(t, "SessionRenew of a cancel with no time", err, runner.ErrClaimLost)
}

// testSessionRenewFutureCancel proves that a renewal is refused when the time
// of the cancel is far in the future: such a time must not extend the bound.
func testSessionRenewFutureCancel(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	s := sessionOf(t, h, &l)

	if err := h.Canceler.CancelAged(t.Context(), l.c, -24*time.Hour); err != nil {
		t.Fatalf("CancelAged: %v", err)
	}

	_, err := h.Sessions.SessionRenew(t.Context(), s.ID, l.f.fence, runner.DefaultLease)
	wantErr(t, "SessionRenew of a cancel in the future", err, runner.ErrClaimLost)
}

// testSessionRenewRepeatedCancel proves that a second cancel keeps the time of
// the first, so a repeated cancel cannot move the bound of a renewal.
func testSessionRenewRepeatedCancel(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	s := sessionOf(t, h, &l)

	if err := h.Canceler.CancelAged(t.Context(), l.c, runner.SessionCancelBound+time.Minute); err != nil {
		t.Fatalf("CancelAged: %v", err)
	}

	if err := h.Canceler.Cancel(t.Context(), l.c); err != nil {
		t.Fatalf("second Cancel: %v", err)
	}

	_, err := h.Sessions.SessionRenew(t.Context(), s.ID, l.f.fence, runner.DefaultLease)
	wantErr(t, "SessionRenew after a repeated cancel", err, runner.ErrClaimLost)
}

// sessionRenewRefusal returns a case: setup changes the state of the claim of
// the session, and SessionRenew with the lease d then fails with want. The id
// that setup returns replaces the ID of the session.
func sessionRenewRefusal(
	d time.Duration, want error, setup func(t *testing.T, h Harness, l *handoff, s runner.Session) string,
) func(t *testing.T, h Harness) {
	return func(t *testing.T, h Harness) {
		t.Helper()

		l := handoffSetUp(t, h)
		s := sessionOf(t, h, &l)

		id := setup(t, h, &l, s)

		_, err := h.Sessions.SessionRenew(t.Context(), id, l.f.fence, d)
		wantErr(t, "SessionRenew", err, want)
	}
}

// sessionRenewRefusals returns the cases of a SessionRenew that fails. Each
// case has its own harness, because each makes its own namespace.
func sessionRenewRefusals() []struct {
	name string
	run  func(t *testing.T, h Harness)
} {
	type refusal = struct {
		name string
		run  func(t *testing.T, h Harness)
	}

	same := func(_ *testing.T, _ Harness, _ *handoff, s runner.Session) string { return s.ID }

	return []refusal{
		{"a renewal with no lease changes nothing", sessionRenewRefusal(0, runner.ErrInvalid, same)},
		{"a renewal of an unknown session is not found", sessionRenewRefusal(runner.DefaultLease, runner.ErrNotFound,
			func(_ *testing.T, _ Harness, _ *handoff, _ runner.Session) string {
				return runner.SessionIDPrefix + "unknown"
			})},
		{"a renewal of a session that a takeover replaced is lost", sessionRenewRefusal(
			runner.DefaultLease, runner.ErrClaimLost,
			func(t *testing.T, h Harness, l *handoff, s runner.Session) string {
				t.Helper()

				if _, err := h.Domain.Takeover(t.Context(), durableClaim(s, l.r)); err != nil {
					t.Fatalf("Takeover: %v", err)
				}

				return s.ID
			},
		)},
		{"a renewal of a session whose lease passed is lost", sessionRenewRefusal(
			runner.DefaultLease, runner.ErrClaimLost,
			func(t *testing.T, h Harness, l *handoff, s runner.Session) string {
				t.Helper()

				lapse(t, h, l.c)

				return s.ID
			},
		)},
		{"a renewal of a session whose claim ended is lost", sessionRenewRefusal(
			runner.DefaultLease, runner.ErrClaimLost,
			func(t *testing.T, h Harness, l *handoff, s runner.Session) string {
				t.Helper()

				if err := h.Domain.End(t.Context(), l.c); err != nil {
					t.Fatalf("End: %v", err)
				}

				return s.ID
			},
		)},
		{"a renewal of a session of a retired runner is refused", sessionRenewRefusal(
			runner.DefaultLease, runner.ErrRetired,
			func(t *testing.T, h Harness, l *handoff, s runner.Session) string {
				t.Helper()

				if err := h.Members.Retire(t.Context(), l.r.ID, now, l.f.fence, entries(l.f.fence)); err != nil {
					t.Fatalf("Retire: %v", err)
				}

				return s.ID
			},
		)},
	}
}

func testSessionRenewStaleFence(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	s := sessionOf(t, h, &l)

	newer, err := h.Domain.BumpFence(t.Context(), l.f.fence)
	if err != nil {
		t.Fatalf("BumpFence: %v", err)
	}

	if _, err = h.Sessions.SessionRenew(t.Context(), s.ID, newer, runner.DefaultLease); err != nil {
		t.Fatalf("SessionRenew with the new fence: %v", err)
	}

	// Shorten the lease, and then renew with the stale fence. A refused
	// renewal changes nothing, so the claim still ends at the short expiry.
	shorter, err := h.Domain.Shorten(t.Context(), l.c, shortLease)
	if err != nil {
		t.Fatalf("Shorten: %v", err)
	}

	_, err = h.Sessions.SessionRenew(t.Context(), s.ID, l.f.fence, runner.DefaultLease)
	wantErr(t, "SessionRenew with a stale fence", err, namespace.ErrFenced)

	timer := time.NewTimer(time.Until(shorter.ExpiresAt) + leaseMargin)
	defer timer.Stop()

	select {
	case <-t.Context().Done():
		t.Fatal("the case ended before the lease passed")
	case <-timer.C:
	}

	_, err = h.Sessions.Session(t.Context(), s.ID)
	wantErr(t, "Session after a refused renewal and the end of the short lease", err, runner.ErrClaimLost)
}

func testSessionNearWaitLimit(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)
	f, r, c := l.f, l.r, l.c
	limit := now.Add(runner.MaxSessionWait)

	tok, _ := handoffToken(t, c, r.ID, limit.Add(-time.Minute))
	if err := issueHandoff(t, h, tok, c, f.fence); err != nil {
		t.Fatalf("IssueHandoffToken: %v", err)
	}

	s, err := h.Sessions.OpenSession(
		t.Context(),
		tok.SHA256,
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		limit,
	)
	if err != nil {
		t.Fatalf("OpenSession at the session wait limit: %v", err)
	}

	_, err = h.Sessions.RunnerRenew(t.Context(), c, f.fence, runner.DefaultLease, limit.Add(time.Minute))
	wantErr(t, "RunnerRenew after the limit of a claim with a session", err, runner.ErrSessionOpen)

	if _, err = h.Sessions.Session(t.Context(), s.ID); err != nil {
		t.Fatalf("Session after a renewal by the runner past the limit: %v", err)
	}

	slow, err := h.Domain.ClaimLease(t.Context(), job.RunnerKind(f.pool.ID), r.ID, longLease)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	first, _ := handoffToken(t, slow, r.ID, now)
	if err = issueHandoff(t, h, first, slow, f.fence); err != nil {
		t.Fatalf("IssueHandoffToken: %v", err)
	}

	next, _ := handoffToken(t, slow, r.ID, limit.Add(-time.Minute))
	if err = issueHandoff(t, h, next, slow, f.fence); err != nil {
		t.Fatalf("IssueHandoffToken again: %v", err)
	}

	_, err = h.Sessions.OpenSession(
		t.Context(),
		next.SHA256,
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		limit.Add(time.Second),
	)
	wantErr(t, "OpenSession after the session wait limit with a new token", err, runner.ErrClaimLost)
}

// window is a span of the clock of the cases that holds the claim time of a
// claim: lo is at most the claim time, and hi is at least the claim time.
type window struct {
	lo, hi time.Time
}

// bracket records the claim c as the poll does, and returns the window of
// its claim time.
func bracket(t *testing.T, h Harness, c durable.Claim, jobID string, phase int) window {
	t.Helper()

	lo := time.Now().Truncate(time.Millisecond)

	if err := h.Sessions.RecordClaim(t.Context(), c, jobID, phase); err != nil {
		t.Fatalf("RecordClaim: %v", err)
	}

	return window{lo: lo, hi: time.Now()}
}

func testRecordClaim(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	r, err := join(t, f, joinToken(t, f, time.Hour), "cluster-a", now)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	c, err := h.Domain.ClaimLease(t.Context(), job.RunnerKind(f.pool.ID), r.ID, longLease)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	_, err = h.Sessions.LookupClaim(t.Context(), c)
	wantErr(t, "LookupClaim of a claim with no record", err, runner.ErrNotFound)

	w := bracket(t, h, c, "job-1", 2)

	rec, err := h.Sessions.LookupClaim(t.Context(), c)
	if err != nil || rec.Job != "job-1" || rec.Phase != 2 || rec.HasSession {
		t.Fatalf("LookupClaim = %+v, %v, want job-1, phase 2 and no session", rec, err)
	}

	if rec.ClaimedAt.Before(w.lo) || rec.ClaimedAt.After(w.hi) {
		t.Fatalf("claim time %v is not between %v and %v: it must be the time of the database", rec.ClaimedAt, w.lo,
			w.hi)
	}

	recordClaimIsOnce(t, h, &recordedClaim{fence: f.fence, runner: r, claim: c, record: rec, hi: w.hi})
}

// recordedClaim is a claim of a runner with its record and the end of the
// window of its claim time.
type recordedClaim struct {
	fence  namespace.Fence
	runner runner.Runner
	claim  durable.Claim
	record runner.ClaimRecord
	hi     time.Time
}

// recordClaimIsOnce proves that a second RecordClaim and a session change
// nothing of the record rec of the claim c, and that a claim of another owner
// has no record.
func recordClaimIsOnce(t *testing.T, h Harness, in *recordedClaim) {
	t.Helper()

	r, c, rec, hi := in.runner, in.claim, &in.record, in.hi

	if err := h.Sessions.RecordClaim(t.Context(), c, "job-2", 5); err != nil {
		t.Fatalf("RecordClaim again: %v", err)
	}

	tok, secret := handoffToken(t, c, r.ID, hi)
	if err := issueHandoff(t, h, tok, c, in.fence); err != nil {
		t.Fatalf("IssueHandoffToken: %v", err)
	}

	_, err := h.Sessions.OpenSession(
		t.Context(),
		hash(secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		hi,
	)
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	again, err := h.Sessions.LookupClaim(t.Context(), c)
	if err != nil || again.Job != "job-1" || again.Phase != 2 || !again.ClaimedAt.Equal(rec.ClaimedAt) ||
		!again.HasSession {
		t.Fatalf("LookupClaim after a second record and a session = %+v, %v, want the first record with a session",
			again, err)
	}

	stranger := c
	stranger.Owner = "rn-other"

	err = h.Sessions.RecordClaim(t.Context(), stranger, "", 0)
	wantErr(t, "RecordClaim of a claim with another owner", err, runner.ErrClaimLost)

	_, err = h.Sessions.LookupClaim(t.Context(), stranger)
	wantErr(t, "LookupClaim of a claim with another owner", err, runner.ErrClaimLost)
}

// The cases claim with longLease, do every write that needs a live claim,
// and then shorten the lease to shortLease with Domain.Shorten. A slow store
// cannot end the claim before the writes: only the wait for the end depends
// on time, and a slow store makes it longer, not shorter.
const (
	longLease  = time.Hour
	shortLease = 500 * time.Millisecond
	// leaseMargin is the time to wait after the expiry that the store
	// answered, so that the clock of the store has passed it.
	leaseMargin = 300 * time.Millisecond
)

// lapse shortens the lease of the claim c to shortLease and waits until the
// expiry that the store answered has passed. It fails at once when the
// store does not move the expiry earlier.
func lapse(t *testing.T, h Harness, c durable.Claim) {
	t.Helper()

	shorter, err := h.Domain.Shorten(t.Context(), c, shortLease)
	if err != nil {
		t.Fatalf("Shorten to a short lease: %v", err)
	}

	// A store that keeps the later expiry would make the case wait for the
	// first lease, up to the timeout of the test, with no message.
	if !shorter.ExpiresAt.Before(c.ExpiresAt) {
		t.Fatalf("Shorten to %v did not move the expiry earlier: %v after %v", shortLease, shorter.ExpiresAt,
			c.ExpiresAt)
	}

	timer := time.NewTimer(time.Until(shorter.ExpiresAt) + leaseMargin)
	defer timer.Stop()

	select {
	case <-t.Context().Done():
		t.Fatal("the case ended before the lease passed")
	case <-timer.C:
	}
}

func testClaimLeasePasses(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	r, err := join(t, f, joinToken(t, f, time.Hour), "cluster-a", now)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	waiting, err := h.Domain.ClaimLease(t.Context(), job.RunnerKind(f.pool.ID), r.ID, longLease)
	if err != nil {
		t.Fatalf("ClaimLease: %v", err)
	}

	at := bracket(t, h, waiting, "job-1", 0).hi

	tok, secret := handoffToken(t, waiting, r.ID, at)
	if err = issueHandoff(t, h, tok, waiting, f.fence); err != nil {
		t.Fatalf("IssueHandoffToken: %v", err)
	}

	withSession, err := h.Domain.ClaimLease(t.Context(), job.RunnerKind(f.pool.ID), r.ID, longLease)
	if err != nil {
		t.Fatalf("ClaimLease: %v", err)
	}

	bracket(t, h, withSession, "job-2", 0)

	open, openSecret := handoffToken(t, withSession, r.ID, at)
	if err = issueHandoff(t, h, open, withSession, f.fence); err != nil {
		t.Fatalf("IssueHandoffToken: %v", err)
	}

	s, err := h.Sessions.OpenSession(
		t.Context(),
		hash(openSecret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		at,
	)
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	// Shorten each lease after the last write under it, then wait for its end.
	lapse(t, h, withSession)
	lapse(t, h, waiting)

	_, err = h.Sessions.RunnerRenew(t.Context(), waiting, f.fence, runner.DefaultLease, time.Now())
	wantErr(t, "RunnerRenew after the lease passed", err, runner.ErrClaimLost)

	late, _ := handoffToken(t, waiting, r.ID, time.Now())

	err = issueHandoff(t, h, late, waiting, f.fence)
	wantErr(t, "IssueHandoffToken after the lease passed", err, runner.ErrClaimLost)

	_, err = h.Sessions.OpenSession(
		t.Context(),
		hash(secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		time.Now(),
	)
	wantErr(t, "OpenSession after the lease passed", err, runner.ErrClaimLost)

	_, err = h.Sessions.RunnerRenew(t.Context(), withSession, f.fence, runner.DefaultLease, time.Now())
	wantErr(t, "RunnerRenew of a claim with a session after the lease passed", err, runner.ErrClaimLost)

	_, err = h.Sessions.Session(t.Context(), s.ID)
	wantErr(t, "Session after the lease passed", err, runner.ErrClaimLost)

	err = h.Sessions.RecordClaim(t.Context(), waiting, "job-1", 0)
	wantErr(t, "RecordClaim after the lease passed", err, runner.ErrClaimLost)
}

func testRenewExpiryFromDatabase(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	r, err := join(t, f, joinToken(t, f, time.Hour), "cluster-a", now)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	c, err := h.Domain.ClaimLease(t.Context(), job.RunnerKind(f.pool.ID), r.ID, longLease)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	lo := bracket(t, h, c, "", 0).lo

	// The clock of the caller is far in the past. The expiry still comes
	// from the clock of the database.
	got, err := h.Sessions.RunnerRenew(t.Context(), c, f.fence, runner.DefaultLease, lo)
	if err != nil {
		t.Fatalf("RunnerRenew: %v", err)
	}

	earliest, latest := lo.Add(runner.DefaultLease), time.Now().Add(runner.DefaultLease)
	if got.ExpiresAt.Before(earliest) || got.ExpiresAt.After(latest) {
		t.Fatalf("RunnerRenew expiry = %v, want between %v and %v: the database time plus the lease", got.ExpiresAt,
			earliest, latest)
	}

	skewed, err := h.Sessions.RunnerRenew(t.Context(), c, f.fence, runner.DefaultLease, lo.Add(time.Minute))
	if err != nil {
		t.Fatalf("RunnerRenew with a clock a minute ahead: %v", err)
	}

	if skewed.ExpiresAt.Equal(lo.Add(time.Minute + runner.DefaultLease)) {
		t.Fatalf("RunnerRenew expiry = %v, which is the clock of the caller plus the lease", skewed.ExpiresAt)
	}
}

func testOtherNamespace(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	r, err := join(t, f, joinToken(t, f, time.Hour), "cluster-a", now)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	other, err := h.Domain.CreateNamespace(t.Context(), "globex")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	err = h.Members.SetDraining(t.Context(), r.ID, true, other, entries(other))
	wantErr(t, "SetDraining with the fence of another namespace", err, runner.ErrNotFound)

	err = h.Members.Retire(t.Context(), r.ID, now, other, entries(other))
	wantErr(t, "Retire with the fence of another namespace", err, runner.ErrNotFound)

	next := newKey(t)
	next.CreatedAt = now.Add(runner.RotateKeyAfter)

	_, err = h.Members.RotateKey(t.Context(), runner.Rotation{Runner: r.ID, Signer: r.Key.ID(), Next: next}, other,
		entries(other))
	wantErr(t, "RotateKey with the fence of another namespace", err, runner.ErrNotFound)

	stored, err := h.Members.Runner(t.Context(), r.ID)
	if err != nil || stored.Draining || !stored.RetiredAt.IsZero() || !bytes.Equal(stored.Key.Public, r.Key.Public) {
		t.Fatalf("Runner after refused changes = %+v, %v, want it unchanged", stored, err)
	}

	got, err := h.Domain.AuditEntries(t.Context(), "globex")
	if err != nil || len(got) != 0 {
		t.Fatalf("AuditEntries of the other namespace = %d, %v, want none", len(got), err)
	}
}

func testCreatePoolNamespaceMismatch(t *testing.T, h Harness) {
	t.Helper()

	_ = setUp(t, h)

	other, err := h.Domain.CreateNamespace(t.Context(), "globex")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	// The pool names acme, and the fence is the fence of globex.
	_, err = h.Pools.CreatePool(t.Context(), newPool("acme", "stray", runner.PurposeJobs), other, entries(other))
	wantErr(t, "CreatePool with the fence of another namespace", err, runner.ErrInvalid)

	for _, ns := range []namespace.Name{"acme", "globex"} {
		list, listErr := h.Pools.Pools(t.Context(), ns)
		if listErr != nil {
			t.Fatalf("Pools of %s: %v", ns, listErr)
		}

		for i := range list {
			if list[i].Name == "stray" {
				t.Fatalf("Pools of %s holds the refused pool %+v", ns, list[i])
			}
		}
	}

	written, err := h.Domain.AuditEntries(t.Context(), "globex")
	if err != nil || len(written) != 0 {
		t.Fatalf("AuditEntries of globex = %d, %v, want none", len(written), err)
	}
}

func testPoolStoreCrossNamespaceUpdateRefused(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	secret := joinToken(t, f, time.Hour)

	other, err := h.Domain.CreateNamespace(t.Context(), "globex")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	next := f.pool
	next.Lease = runner.MaxLease

	_, err = h.Pools.UpdatePool(t.Context(), next, other, entries(other))
	wantErr(t, "UpdatePool with the fence of another namespace", err, runner.ErrNotFound)

	if _, err = join(t, f, secret, "cluster-a", now); err != nil {
		t.Fatalf("Join with the kept token: %v", err)
	}

	checkCrossNamespaceWriteChangedNothing(t, h, f.pool)
}

func testPoolStoreCrossNamespaceDeleteRefused(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	secret := joinToken(t, f, time.Hour)

	other, err := h.Domain.CreateNamespace(t.Context(), "globex")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	err = h.Pools.DeletePool(t.Context(), f.pool.ID, other, entries(other))
	wantErr(t, "DeletePool with the fence of another namespace", err, runner.ErrNotFound)

	if _, err = join(t, f, secret, "cluster-a", now); err != nil {
		t.Fatalf("Join with the kept token: %v", err)
	}

	checkCrossNamespaceWriteChangedNothing(t, h, f.pool)
}

func testPoolStoreCrossNamespaceCreateTokenRefused(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	other, err := h.Domain.CreateNamespace(t.Context(), "globex")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	tok := runner.JoinToken{
		ID: "", Pool: f.pool.ID, SHA256: hash(randomHex(t)), CreatedBy: "alice", CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsedAt: time.Time{}, UsedBy: "", RevokedAt: time.Time{},
	}

	_, err = h.Pools.CreateJoinToken(t.Context(), tok, other, entries(other))
	wantErr(t, "CreateJoinToken with the fence of another namespace", err, runner.ErrNotFound)

	tokens, err := h.Pools.JoinTokens(t.Context(), f.pool.ID)
	if err != nil || len(tokens) != 0 {
		t.Fatalf("JoinTokens after the refused token create = %d, %v, want none", len(tokens), err)
	}

	checkCrossNamespaceWriteChangedNothing(t, h, f.pool)
}

func testPoolStoreCrossNamespaceRevokeRefused(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	secret := joinToken(t, f, time.Hour)

	tokens, err := h.Pools.JoinTokens(t.Context(), f.pool.ID)
	if err != nil || len(tokens) != 1 {
		t.Fatalf("JoinTokens = %d, %v, want one token", len(tokens), err)
	}

	other, err := h.Domain.CreateNamespace(t.Context(), "globex")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	err = h.Pools.RevokeJoinToken(t.Context(), tokens[0].ID, other, entries(other))
	wantErr(t, "RevokeJoinToken with the fence of another namespace", err, runner.ErrNotFound)

	kept, err := h.Pools.JoinTokens(t.Context(), f.pool.ID)
	if err != nil || len(kept) != 1 || !kept[0].RevokedAt.IsZero() {
		t.Fatalf("JoinTokens after the refused revoke = %+v, %v, want one live token", kept, err)
	}

	if _, err = join(t, f, secret, "cluster-a", now); err != nil {
		t.Fatalf("Join with the kept token: %v", err)
	}

	checkCrossNamespaceWriteChangedNothing(t, h, f.pool)
}

// checkCrossNamespaceWriteChangedNothing checks that the pool want is
// unchanged and that the other namespace has no audit entry after a
// refused cross-namespace write.
func checkCrossNamespaceWriteChangedNothing(t *testing.T, h Harness, want runner.Pool) {
	t.Helper()

	got, err := h.Pools.Pool(t.Context(), want.ID)
	if err != nil || got.Name != want.Name || got.Namespace != want.Namespace || got.Lease != want.Lease {
		t.Fatalf("Pool after the refused write = %+v, %v, want it unchanged", got, err)
	}

	written, err := h.Domain.AuditEntries(t.Context(), "globex")
	if err != nil || len(written) != 0 {
		t.Fatalf("AuditEntries of the other namespace = %d, %v, want none", len(written), err)
	}
}

func testSessionOfDeletedRunner(t *testing.T, h Harness) {
	t.Helper()

	l := handoffSetUp(t, h)

	s, err := h.Sessions.OpenSession(
		t.Context(),
		hash(l.secret),
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: newKey(t), StepUser: nil},
		now,
	)
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	if err = h.Domain.End(t.Context(), l.c); err != nil {
		t.Fatalf("End: %v", err)
	}

	if err = h.Pools.DeletePool(t.Context(), l.f.pool.ID, l.f.fence, entries(l.f.fence)); err != nil {
		t.Fatalf("DeletePool: %v", err)
	}

	_, err = h.Sessions.Session(t.Context(), s.ID)
	wantErr(t, "Session of a runner that the delete of its pool removed", err, runner.ErrRetired)
}

func testConditionalNonce(t *testing.T, h Harness) {
	t.Helper()

	s, ok := h.Sessions.(runner.ConditionalNonceStore)
	if !ok {
		t.Skip("store has no conditional nonce admission")
	}

	at := time.Now()
	proof := runner.Proof{Subject: "rn-1", Nonce: randomHex(t), At: at, Signature: nil}
	stale := runner.Proof{Subject: "rn-1", Nonce: randomHex(t), At: at.Add(-10 * time.Minute), Signature: nil}
	calls := 0
	use := func(p runner.Proof, accept bool) error {
		return s.UseNonceIf(t.Context(), p, runner.NonceExpiry(p), func() bool { calls++; return accept })
	}

	wantErr(t, "refused poll", use(proof, false), runner.ErrLimit)

	if err := use(proof, true); err != nil {
		t.Fatalf("refusal kept nonce: %v", err)
	}

	wantErr(t, "replayed poll", use(proof, false), runner.ErrReplay)
	wantErr(t, "stale poll", use(stale, true), runner.ErrProofStale)

	if calls != 2 {
		t.Fatalf("admission ran %d times, want twice", calls)
	}
}
