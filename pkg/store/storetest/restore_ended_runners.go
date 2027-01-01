package storetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/audit/audittest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// swapStores is the source of the backup and the destination of the restore.
// They can be the same store.
type swapStores struct{ src, dst RestoreStore }

// restoreKind exports the source, runs change, and restores the export into
// the destination with a swap of the kind.
func restoreKind(t *testing.T, stores swapStores, kind RestoreKind, change func()) {
	t.Helper()

	ps := portableRestoreStores(t, stores.src, stores.dst)
	sink, sum, files := exportPortable(t, ps.src)

	change()

	_, stageErr := ps.dst.StagePortable(t.Context(), sink.read, backup.WantOf(sum), files, StageAs(t, ps.dst))
	if stageErr != nil {
		t.Fatalf("stage portable backup: %v", stageErr)
	}

	ApplyStagedAs(t, ps.dst, kind)
}

// mustDo fails the test when a step of the case fails.
func mustDo(t *testing.T, what string, err error) {
	t.Helper()

	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// runnerCase drives the runners and the join tokens of one namespace of one
// store.
type runnerCase struct {
	ports   RunnerPorts
	ns      namespace.Namespace
	entries []audit.Entry
}

func newRunnerCase(t *testing.T, s RestoreStore) runnerCase {
	t.Helper()

	seeder, ok := s.(RunnerSeeder)
	if !ok {
		skipPartialStore(t, s)
		t.Fatal("the store keeps no runners")
	}

	ns := newNamespace(t, s, "acme")

	return runnerCase{
		ports: seeder.RunnerPorts(), ns: ns,
		entries: []audit.Entry{lifecycleEntry(ns.Name, "namespace:manage-runners")},
	}
}

// addPool creates a pool and returns its ID.
func (c runnerCase) addPool(t *testing.T, name string) string {
	t.Helper()

	return c.addPoolFor(t, name, runner.PurposeJobs)
}

// addPoolFor creates a pool with purpose and returns its ID.
func (c runnerCase) addPoolFor(t *testing.T, name string, purpose runner.Purpose) string {
	t.Helper()

	pool, err := c.ports.Pools.CreatePool(t.Context(), runner.Pool{
		PodCheck: "", ID: "", Namespace: c.ns.Name, Name: name, Purpose: purpose,
		Lease: runner.DefaultLease, Concurrency: 1, Isolation: []runner.Isolation{runner.IsolationKubernetes},
		GitCredentials: runner.GitCredentials{Mode: runner.GitCredentialsForge, Helper: ""},
		CreatedAt:      now(), UpdatedAt: now(),
	}, c.ns.Fence(), c.entries)
	mustDo(t, "create pool "+name, err)

	return pool.ID
}

// joinSecretHash returns the hash of the secret of the join token called name.
func joinSecretHash(name string) string {
	sum := sha256.Sum256([]byte(runner.JoinTokenPrefix + name))

	return hex.EncodeToString(sum[:])
}

// addToken creates a join token of the pool, with a secret that name gives,
// and returns its ID.
func (c runnerCase) addToken(t *testing.T, pool, name string) string {
	t.Helper()

	token, err := c.ports.Pools.CreateJoinToken(t.Context(), runner.JoinToken{
		ID: "", Pool: pool, SHA256: joinSecretHash(name), CreatedBy: "alice", CreatedAt: now(),
		ExpiresAt: now().Add(time.Hour), UsedAt: time.Time{}, UsedBy: "", RevokedAt: time.Time{},
	}, c.ns.Fence(), c.entries)
	mustDo(t, "create join token "+name, err)

	return token.ID
}

// join joins the runner called name with the join token called token.
func (c runnerCase) join(t *testing.T, token, name string) runner.Runner {
	t.Helper()

	joined, err := c.ports.Members.Join(t.Context(), runner.Joining{
		TokenSHA256: joinSecretHash(token),
		Request: runner.JoinRequest{
			Token: "", Name: name, Kind: runner.KindKubernetes, Isolation: runner.IsolationKubernetes,
			Labels: nil, Release: runner.Release{Major: 0, Minor: 14, Patch: 0, Pre: ""}, Key: newRunnerKey(t),
			Proof: nil,
		},
		At: now(),
	}, c.ns.Fence(), func(*runner.Joined) []audit.Entry {
		return []audit.Entry{lifecycleEntry(c.ns.Name, string(runner.ActionRunnerJoin))}
	})
	mustDo(t, "join runner "+name, err)

	return joined.Runner
}

// addRunner joins a runner with a join token of its own.
func (c runnerCase) addRunner(t *testing.T, pool, name string) runner.Runner {
	t.Helper()

	c.addToken(t, pool, "of-"+name)

	return c.join(t, "of-"+name, name)
}

// token returns the stored join token.
func (c runnerCase) token(t *testing.T, pool, id string) runner.JoinToken {
	t.Helper()

	tokens, err := c.ports.Pools.JoinTokens(t.Context(), pool)
	mustDo(t, "read the join tokens of pool "+pool, err)

	var found runner.JoinToken

	for i := range tokens {
		if tokens[i].ID == id {
			found = tokens[i]
		}
	}

	if found.ID != id {
		t.Fatalf("pool %s has no join token %s", pool, id)
	}

	return found
}

// checkWork wants the error want from a heartbeat of the runner, which each
// request of a runner starts with. A nil want is a runner that works.
func (c runnerCase) checkWork(t *testing.T, id string, want error) {
	t.Helper()

	rel := runner.Release{Major: 0, Minor: 14, Patch: 0, Pre: ""}
	if _, err := c.ports.Members.Heartbeat(t.Context(), id, rel, now()); !errors.Is(err, want) {
		t.Errorf("heartbeat of runner %s = %v, want %v", id, err, want)
	}
}

// checkRunnerChanges wants exactly one audit entry for each of want, which
// holds an action and the ID of a runner or a join token.
func checkRunnerChanges(t *testing.T, s RestoreStore, want ...string) {
	t.Helper()

	store, ok := s.(audit.Store)
	if !ok {
		t.Fatal("the store keeps no audit log")
	}

	actions := []string{
		backup.ActionKeptRunnerRetired, backup.ActionKeptRunnerKey, backup.ActionKeptRunnerDraining,
		backup.ActionKeptJoinTokenEnded, backup.ActionKeptRunnersActive,
	}

	var got []string

	entries := audittest.All(t, store, audit.ServerScope)
	for i := range entries {
		if slices.Contains(actions, entries[i].Action) {
			got = append(got, entries[i].Action+" "+entries[i].ObjectID)
		}
	}

	slices.Sort(got)
	slices.Sort(want)

	if !slices.Equal(got, want) {
		t.Errorf("audit entries of the runners = %q, want %q", got, want)
	}
}

// testRestoreKeepsRunnersEnded proves that a restore gives no access back that
// ended after the backup: a retired runner, a revoked and a used join token,
// a replaced runner key, a drained runner, and the runners and the join tokens of a deleted
// pool. The runner and the token that nobody changed work as before.
func testRestoreKeepsRunnersEnded(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()
		checkRunnersEnded(t, newStore(t), kind)
	})
}

func checkRunnersEnded(t *testing.T, s RestoreStore, kind RestoreKind) {
	t.Helper()

	c := newRunnerCase(t, s)
	fence := c.ns.Fence()

	pool, gone := c.addPool(t, "builds"), c.addPool(t, "gone")
	retired, rotated, same := c.addRunner(t, pool, "a"), c.addRunner(t, pool, "b"), c.addRunner(t, pool, "c")
	orphan, orphanToken := c.addRunner(t, gone, "d"), c.addToken(t, gone, "orphan")
	revoked, used, open := c.addToken(t, pool, "revoked"), c.addToken(t, pool, "used"), c.addToken(t, pool, "open")

	// A runner that was retired before the backup needs no change.
	before := c.addRunner(t, pool, "e")
	mustDo(t, "retire before the backup", c.ports.Members.Retire(t.Context(), before.ID, now(), fence, c.entries))

	drained := c.addRunner(t, pool, "g")

	next := newRunnerKey(t)
	next.CreatedAt = now()

	var newcomer runner.Runner

	restoreKind(t, swapStores{src: s, dst: s}, kind, func() {
		mustDo(t, "retire", c.ports.Members.Retire(t.Context(), retired.ID, now(), fence, c.entries))

		_, err := c.ports.Members.RotateKey(
			t.Context(), runner.Rotation{Runner: rotated.ID, Signer: rotated.Key.ID(), Next: next}, fence,
			c.entries,
		)
		mustDo(t, "rotate the key", err)
		mustDo(t, "revoke", c.ports.Pools.RevokeJoinToken(t.Context(), revoked, fence, c.entries))

		mustDo(t, "drain", c.ports.Members.SetDraining(t.Context(), drained.ID, true, fence, c.entries))

		newcomer = c.join(t, "used", "f")

		mustDo(t, "delete the pool", c.ports.Pools.DeletePool(t.Context(), gone, fence, c.entries))
	})

	c.checkWork(t, retired.ID, runner.ErrRetired)
	c.checkWork(t, orphan.ID, runner.ErrRetired)
	c.checkWork(t, before.ID, runner.ErrRetired)
	c.checkWork(t, rotated.ID, nil)
	c.checkWork(t, same.ID, nil)

	for _, id := range []string{drained.ID, same.ID} {
		got, err := c.ports.Members.Runner(t.Context(), id)
		mustDo(t, "read the runner "+id, err)

		if got.Draining != (id == drained.ID) {
			t.Errorf("runner %s drains = %v after the restore", id, got.Draining)
		}
	}

	got, err := c.ports.Members.Runner(t.Context(), rotated.ID)
	mustDo(t, "read the runner with the new key", err)

	if got.Key.ID() != next.ID() || got.PreviousKey.ID() != rotated.Key.ID() {
		t.Errorf("key of the runner after the restore = %s, previous key %s, want %s and %s",
			got.Key.ID(), got.PreviousKey.ID(), next.ID(), rotated.Key.ID())
	}

	if tok := c.token(t, pool, used); tok.UsedAt.IsZero() || tok.UsedBy != newcomer.ID {
		t.Errorf("used join token = used at %v by %q, want the use by %s", tok.UsedAt, tok.UsedBy, newcomer.ID)
	}

	if c.token(t, pool, revoked).RevokedAt.IsZero() {
		t.Error("the revoked join token is open again")
	}

	if c.token(t, gone, orphanToken).RevokedAt.IsZero() {
		t.Error("the join token of the deleted pool is open again")
	}

	if tok := c.token(t, pool, open); !tok.UsedAt.IsZero() || !tok.RevokedAt.IsZero() {
		t.Error("the restore ended a join token that nobody used or revoked")
	}

	checkRunnerChanges(t, s,
		backup.ActionKeptRunnerRetired+" "+retired.ID, backup.ActionKeptRunnerRetired+" "+orphan.ID,
		backup.ActionKeptRunnerKey+" "+rotated.ID, backup.ActionKeptJoinTokenEnded+" "+revoked,
		backup.ActionKeptRunnerDraining+" "+drained.ID, backup.ActionKeptJoinTokenEnded+" "+used,
		backup.ActionKeptJoinTokenEnded+" "+orphanToken,
	)
}

// testRestoreKeepsLiveRunnerKey proves that the key of the data before the
// restore wins also when its creation time is earlier: the server that stored
// it had a clock that was behind.
func testRestoreKeepsLiveRunnerKey(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		c := newRunnerCase(t, s)
		rotated := c.addRunner(t, c.addPool(t, "builds"), "a")
		next := newRunnerKey(t)
		next.CreatedAt = rotated.Key.CreatedAt.Add(-time.Hour)

		restoreKind(t, swapStores{src: s, dst: s}, kind, func() {
			_, err := c.ports.Members.RotateKey(t.Context(),
				runner.Rotation{Runner: rotated.ID, Signer: rotated.Key.ID(), Next: next}, c.ns.Fence(), c.entries)
			mustDo(t, "rotate the key", err)
		})

		got, err := c.ports.Members.Runner(t.Context(), rotated.ID)
		mustDo(t, "read the runner", err)

		if got.Key.ID() != next.ID() {
			t.Errorf("key after the restore = %s, want the key from before it %s", got.Key.ID(), next.ID())
		}

		checkRunnerChanges(t, s, backup.ActionKeptRunnerKey+" "+rotated.ID)
	})
}

// rawExecer runs a statement on the store with no port.
type rawExecer interface {
	ExecForTest(ctx context.Context, query string, args ...any) error
}

// emptyCase is one state of the destination of a restore that holds no
// runner.
type emptyCase struct {
	name string
	// fill puts the state in place.
	fill func(t *testing.T, s RestoreStore)
	// active is true when the runners of the backup stay active.
	active bool
}

// earlierRestore is one ended restore of the destination.
type earlierRestore struct {
	state backup.RestoreState
	// tries is the count of its swap tries.
	tries string
	// operation is false when the durable operation of the restore is missing.
	operation bool
	// step is true when the operation recorded its swap step, and result is the
	// result of the step.
	step   bool
	result []byte
}

// write writes e into s.
func (e earlierRestore) write(t *testing.T, s RestoreStore) {
	t.Helper()

	raw, ok := s.(rawExecer)
	if !ok {
		skipPartialStore(t, s)
		t.Fatal("the store runs no raw statement")
	}

	const id = backup.RestoreID("rst-aaaaaaaaaaaaaaaaaaaa")

	mustDo(t, "write the earlier restore", raw.ExecForTest(t.Context(),
		"INSERT INTO restores (id, state, backup_id, started_at_ms, ended_at_ms, swap_tries) VALUES "+
			"('"+id.String()+"', '"+e.state.String()+"', 'bkp-aaaaaaaaaaaaaaaaaaaa', 1, 2, "+e.tries+")"))

	if !e.operation {
		return
	}

	ops := s.DurableOperationsPort()

	_, _, err := ops.Start(t.Context(), restoreOpStart(id))
	mustDo(t, "start the operation of the earlier restore", err)

	held := mustClaimRestoreOp(t, ops, "earlier")

	if e.step {
		mustDo(
			t,
			"record the swap step",
			ops.RecordStep(t.Context(), held.Claim.Step(backup.RestoreStepSwap), e.result),
		)
	}

	failFinal(t, ops, held)
}

// swapRecord is the result that a swap records.
func swapRecord() []byte {
	return backup.EncodeRestoreSwap(noChanges(), backup.PlainSwap(false))
}

// noChanges returns the result of a swap that changed nothing.
func noChanges() backup.KeepAccessResult {
	var none backup.KeepAccessResult

	return none
}

// emptyCases returns the border of an empty installation: one namespace, or
// one earlier restore that replaced the data, makes it not empty.
func emptyCases() []emptyCase {
	return []emptyCase{
		{name: "nothing", fill: func(*testing.T, RestoreStore) {}, active: true},
		{name: "a check-only restore", active: true, fill: earlierRestore{
			state: backup.RestoreSucceeded, tries: "0", operation: true, step: true, result: nil,
		}.write},
		{name: "a restore whose swap rolled back", active: true, fill: earlierRestore{
			state: backup.RestoreFailed, tries: "3", operation: true, step: false, result: nil,
		}.write},
		{name: "a restore that replaced the data", active: false, fill: earlierRestore{
			state: backup.RestoreSucceeded, tries: "1", operation: true, step: true, result: swapRecord(),
		}.write},
		{name: "a restore that failed after its swap", active: false, fill: earlierRestore{
			state: backup.RestoreFailed, tries: "1", operation: true, step: true, result: swapRecord(),
		}.write},
		{name: "a restore with no operation", active: false, fill: earlierRestore{
			state: backup.RestoreFailed, tries: "1", operation: false, step: false, result: nil,
		}.write},
		{
			name: "one namespace with no pool", active: false,
			fill: func(t *testing.T, s RestoreStore) {
				t.Helper()
				newNamespace(t, s, "half-used")
			},
		},
	}
}

// testRestoreRunnersIntoEmpty proves the one exception: a restore into an
// installation that never held a namespace keeps the runners and the join
// tokens as the backup holds them. Any history of the destination ends them.
func testRestoreRunnersIntoEmpty(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	for _, kind := range RestoreKinds() {
		for _, tc := range emptyCases() {
			t.Run(kind.Name+": "+tc.name, func(t *testing.T) {
				t.Parallel()
				checkRunnersIntoEmpty(t, swapStores{src: newStore(t), dst: newStore(t)}, kind, tc)
			})
		}
	}
}

func checkRunnersIntoEmpty(t *testing.T, stores swapStores, kind RestoreKind, tc emptyCase) {
	t.Helper()

	c := newRunnerCase(t, stores.src)
	pool := c.addPool(t, "builds")
	joined, token := c.addRunner(t, pool, "a"), c.addToken(t, pool, "open")

	tc.fill(t, stores.dst)
	restoreKind(t, stores, kind, func() {})

	seeder, ok := stores.dst.(RunnerSeeder)
	if !ok {
		t.Fatal("the destination keeps no runners")
	}

	c.ports = seeder.RunnerPorts()

	if open := c.token(t, pool, token).RevokedAt.IsZero(); open != tc.active {
		t.Errorf("the join token is open = %v, want %v", open, tc.active)
	}

	if tc.active {
		c.checkWork(t, joined.ID, nil)
		checkRunnerChanges(t, stores.dst, backup.ActionKeptRunnersActive+" ")

		return
	}

	c.checkWork(t, joined.ID, runner.ErrRetired)
	checkRunnerChanges(t, stores.dst,
		backup.ActionKeptRunnerRetired+" "+joined.ID, backup.ActionKeptJoinTokenEnded+" "+token)
}
