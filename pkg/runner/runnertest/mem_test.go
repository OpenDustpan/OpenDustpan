package runnertest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/runnertest"
)

// TestReferenceStore runs the suite against the reference adapter in
// memory, so each case of the suite runs before a SQL adapter exists.
func TestReferenceStore(t *testing.T) {
	t.Parallel()

	runnertest.Run(t, func(*testing.T) runnertest.Harness {
		m := newMem()

		return runnertest.Harness{
			Pools: m, Members: m, Sessions: m, Domain: m, Canceler: m, Sweeps: m, SweepStarter: m,
			Records: m.records,
		}
	})
}

// op is a durable operation of the reference adapter, with the expiry of
// its claim and the claim time that the session store recorded for it.
type op struct {
	kind      durable.Kind
	owner     string
	token     int64
	expires   time.Time
	claimedAt time.Time
	recorded  bool
	job       string
	phase     int
	// canceled is true after Cancel. The claim stays live.
	canceled bool
	// canceledAt is the time of the cancel.
	canceledAt time.Time
	// key is the start key of the operation. A job claim of the suite has
	// none, and a sweep carries the sweep ID.
	key string
}

// nonceKey is a nonce of one subject.
type nonceKey struct {
	subject string
	nonce   string
}

// mem is the reference adapter: one lock over maps.
type mem struct {
	mu        sync.Mutex
	seq       int
	fences    map[namespace.Name]int64
	pools     map[string]runner.Pool
	inUse     map[string]bool
	tokens    map[string]runner.JoinToken
	runners   map[string]runner.Runner
	launches  map[string]runner.HandoffToken
	sessions  map[string]runner.Session
	ops       map[durable.ID]op
	ended     map[durable.ID]op
	entries   map[namespace.Name][]audit.Entry
	sessionOf map[sessionSlot]string
	nonces    map[nonceKey]time.Time
	records   *idempotencytest.Memory
}

func newMem() *mem {
	return &mem{
		mu: sync.Mutex{}, seq: 0, fences: map[namespace.Name]int64{}, pools: map[string]runner.Pool{},
		inUse: map[string]bool{}, tokens: map[string]runner.JoinToken{}, runners: map[string]runner.Runner{},
		launches: map[string]runner.HandoffToken{}, sessions: map[string]runner.Session{}, ops: map[durable.ID]op{},
		ended:   map[durable.ID]op{},
		entries: map[namespace.Name][]audit.Entry{}, sessionOf: map[sessionSlot]string{},
		nonces: map[nonceKey]time.Time{}, records: idempotencytest.NewMemory(),
	}
}

// id returns a new ID with prefix.
func nextID(m *mem, prefix string) string {
	m.seq++

	return prefix + strconv.Itoa(m.seq)
}

// fenced checks fence and appends e.
func checkFence(m *mem, fence namespace.Fence) error {
	v, ok := m.fences[fence.Namespace]
	if !ok || v != fence.FailoverVersion {
		return namespace.ErrFenced
	}

	return nil
}

func appendAudit(m *mem, fence namespace.Fence, e []audit.Entry) {
	m.entries[fence.Namespace] = append(m.entries[fence.Namespace], e...)
}

// Domain.

func (m *mem) CreateNamespace(_ context.Context, name namespace.Name) (namespace.Fence, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.fences[name] = 1

	return namespace.Fence{Namespace: name, FailoverVersion: 1}, nil
}

func (m *mem) BumpFence(_ context.Context, fence namespace.Fence) (namespace.Fence, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.fences[fence.Namespace]++

	return namespace.Fence{Namespace: fence.Namespace, FailoverVersion: m.fences[fence.Namespace]}, nil
}

// hour is the lease of the claims that Takeover makes.
const hour = time.Hour

func (m *mem) ClaimLease(
	_ context.Context, kind durable.Kind, owner string, lease time.Duration,
) (durable.Claim, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	id := durable.ID(nextID(m, "op-"))
	expires := time.Now().Add(lease)
	m.ops[id] = op{
		kind: kind, owner: owner, token: 1, expires: expires, claimedAt: time.Time{}, recorded: false, job: "",
		phase: 0, canceled: false, canceledAt: time.Time{}, key: "",
	}

	return durable.Claim{Operation: id, Owner: owner, Token: 1, ExpiresAt: expires}, nil
}

func (m *mem) Shorten(_ context.Context, c durable.Claim, lease time.Duration) (durable.Claim, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !liveClaim(m, c) {
		return durable.Claim{}, durable.ErrClaimLost
	}

	o := m.ops[c.Operation]
	o.expires = time.Now().Add(lease)
	m.ops[c.Operation] = o
	c.ExpiresAt = o.expires

	return c, nil
}

func (m *mem) Takeover(_ context.Context, c durable.Claim) (durable.Claim, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	o, ok := m.ops[c.Operation]
	if !ok {
		return durable.Claim{}, durable.ErrNotFound
	}

	o.token++
	o.owner, o.claimedAt, o.recorded, o.expires = c.Owner, time.Time{}, false, time.Now().Add(hour)
	m.ops[c.Operation] = o

	return durable.Claim{Operation: c.Operation, Owner: c.Owner, Token: o.token, ExpiresAt: o.expires}, nil
}

// Cancel keeps the time of the first cancel: a repeated cancel does not move it.
func (m *mem) Cancel(_ context.Context, c durable.Claim) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !liveClaim(m, c) {
		return durable.ErrClaimLost
	}

	o := m.ops[c.Operation]
	if !o.canceled {
		o.canceled = true
		o.canceledAt = time.Now()
		m.ops[c.Operation] = o
	}

	return nil
}

func (m *mem) CancelUntimed(ctx context.Context, c durable.Claim) error {
	if err := m.Cancel(ctx, c); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	o := m.ops[c.Operation]
	o.canceledAt = time.Time{}
	m.ops[c.Operation] = o

	return nil
}

func (m *mem) CancelAged(ctx context.Context, c durable.Claim, age time.Duration) error {
	if err := m.Cancel(ctx, c); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	o := m.ops[c.Operation]
	o.canceledAt = time.Now().Add(-age)
	m.ops[c.Operation] = o

	return nil
}

func (m *mem) End(_ context.Context, c durable.Claim) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !liveClaim(m, c) {
		return durable.ErrClaimLost
	}

	m.ended[c.Operation] = m.ops[c.Operation]
	delete(m.ops, c.Operation)

	return nil
}

func (m *mem) UsePool(_ context.Context, _ namespace.Fence, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.inUse[id] = true

	return nil
}

func (m *mem) AuditEntries(_ context.Context, ns namespace.Name) ([]audit.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.entries[ns]), nil
}

// PoolStore.

func (m *mem) CreatePool(
	ctx context.Context,
	p runner.Pool,
	fence namespace.Fence,
	e []audit.Entry,
) (runner.Pool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := checkFence(m, fence); err != nil {
		return runner.Pool{}, err
	}

	if err := p.Validate(); err != nil {
		return runner.Pool{}, err
	}

	if p.Namespace != fence.Namespace {
		return runner.Pool{}, runner.ErrInvalid
	}

	n := 0

	for k := range m.pools {
		q := m.pools[k]
		if q.Namespace != fence.Namespace {
			continue
		}

		n++

		if q.Name == p.Name {
			return runner.Pool{}, runner.ErrAlreadyExists
		}
	}

	if n >= runner.MaxPoolsPerNamespace {
		return runner.Pool{}, runner.ErrLimit
	}

	p.ID = nextID(m, runner.PoolIDPrefix)

	if err := finish(ctx, m, p); err != nil {
		return runner.Pool{}, err
	}

	m.pools[p.ID] = p
	appendAudit(m, fence, e)

	return p, nil
}

func (m *mem) UpdatePool(
	ctx context.Context,
	p runner.Pool,
	fence namespace.Fence,
	e []audit.Entry,
) (runner.Pool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := checkFence(m, fence); err != nil {
		return runner.Pool{}, err
	}

	old, ok := m.pools[p.ID]
	if !ok || old.Namespace != fence.Namespace {
		return runner.Pool{}, runner.ErrNotFound
	}

	if err := runner.CheckUpdate(&old, &p); err != nil {
		return runner.Pool{}, err
	}

	if err := finish(ctx, m, p); err != nil {
		return runner.Pool{}, err
	}

	m.pools[p.ID] = p
	appendAudit(m, fence, e)

	return p, nil
}

func (m *mem) DeletePool(ctx context.Context, id string, fence namespace.Fence, e []audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := checkFence(m, fence); err != nil {
		return err
	}

	p, ok := m.pools[id]
	if !ok || p.Namespace != fence.Namespace {
		return runner.ErrNotFound
	}

	if m.inUse[id] {
		return runner.ErrPoolInUse
	}

	if err := finish(ctx, m, nil); err != nil {
		return err
	}

	delete(m.pools, id)

	for k := range m.runners {
		if m.runners[k].Pool == id {
			delete(m.runners, k)
		}
	}

	for k := range m.tokens {
		if m.tokens[k].Pool == id {
			delete(m.tokens, k)
		}
	}

	appendAudit(m, fence, e)

	return nil
}

func (m *mem) Pool(_ context.Context, id string) (runner.Pool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	p, ok := m.pools[id]
	if !ok {
		return runner.Pool{}, runner.ErrNotFound
	}

	return p, nil
}

func (m *mem) Pools(_ context.Context, ns namespace.Name) ([]runner.Pool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []runner.Pool

	for k := range m.pools {
		p := m.pools[k]
		if p.Namespace == ns {
			out = append(out, p)
		}
	}

	slices.SortFunc(out, func(a, b runner.Pool) int { return compare(a.Name, b.Name) })

	return out, nil
}

func (m *mem) CreateJoinToken(
	ctx context.Context, t runner.JoinToken, fence namespace.Fence, e []audit.Entry,
) (runner.JoinToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := checkFence(m, fence); err != nil {
		return runner.JoinToken{}, err
	}

	if p, ok := m.pools[t.Pool]; !ok || p.Namespace != fence.Namespace {
		return runner.JoinToken{}, runner.ErrNotFound
	}

	if _, err := runner.JoinTTL(t.ExpiresAt.Sub(t.CreatedAt)); err != nil {
		return runner.JoinToken{}, err
	}

	open := 0

	for k := range m.tokens {
		o := m.tokens[k]
		if o.Pool == t.Pool && o.CheckUse(t.CreatedAt) == nil {
			open++
		}
	}

	if open >= runner.MaxOpenJoinTokens {
		return runner.JoinToken{}, runner.ErrLimit
	}

	t.ID = nextID(m, runner.JoinTokenIDPrefix)

	if err := finish(ctx, m, t); err != nil {
		return runner.JoinToken{}, err
	}

	m.tokens[t.ID] = t
	appendAudit(m, fence, e)

	return t, nil
}

func (m *mem) RevokeJoinToken(ctx context.Context, id string, fence namespace.Fence, e []audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := checkFence(m, fence); err != nil {
		return err
	}

	t, ok := m.tokens[id]
	if !ok {
		return runner.ErrNotFound
	}

	p, ok := m.pools[t.Pool]
	if !ok || p.Namespace != fence.Namespace {
		return runner.ErrNotFound
	}

	if !t.UsedAt.IsZero() {
		return runner.ErrTokenUsed
	}

	if err := finish(ctx, m, nil); err != nil || !t.RevokedAt.IsZero() {
		return err
	}

	t.RevokedAt = t.CreatedAt
	m.tokens[id] = t
	appendAudit(m, fence, e)

	return nil
}

func (m *mem) JoinTokens(_ context.Context, pool string) ([]runner.JoinToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []runner.JoinToken

	for k := range m.tokens {
		t := m.tokens[k]
		if t.Pool == pool {
			out = append(out, t)
		}
	}

	return out, nil
}

// MemberStore.

func tokenByHash(m *mem, sum string) (runner.JoinToken, bool) {
	for k := range m.tokens {
		t := m.tokens[k]
		if t.SHA256 == sum {
			return t, true
		}
	}

	var none runner.JoinToken

	return none, false
}

func (m *mem) LookupJoin(_ context.Context, sum string) (runner.JoinToken, runner.Pool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := tokenByHash(m, sum)
	if !ok {
		return runner.JoinToken{}, runner.Pool{}, runner.ErrNotFound
	}

	return t, m.pools[t.Pool], nil
}

func (m *mem) Join(
	_ context.Context, j runner.Joining, fence namespace.Fence, e runner.JoinAudit,
) (runner.Joined, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := checkFence(m, fence); err != nil {
		return runner.Joined{}, err
	}

	req, now := j.Request, j.At

	t, ok := tokenByHash(m, j.TokenSHA256)
	if !ok {
		return runner.Joined{}, runner.ErrNotFound
	}

	if err := t.CheckUse(now); err != nil {
		return runner.Joined{}, err
	}

	p := m.pools[t.Pool]
	if !p.Allows(req.Isolation) {
		return runner.Joined{}, fmt.Errorf(
			"%w: the pool does not allow the isolation %s",
			runner.ErrInvalid,
			req.Isolation,
		)
	}

	r := runnerNamed(m, p.ID, req.Name)
	rejoined := r.ID != ""
	previousKeyID := r.Key.ID()

	var ended []string

	switch {
	case !rejoined:
		r.ID = nextID(m, runner.RunnerIDPrefix)
		r.JoinedAt = now
	case !r.CanRejoin(now):
		return runner.Joined{}, runner.ErrRunnerOnline
	default:
		ended = expireWaitingClaims(m, r.ID)
	}

	key := req.Key
	key.CreatedAt = now
	r.Pool, r.Namespace, r.Name, r.Kind, r.Isolation = p.ID, p.Namespace, req.Name, req.Kind, req.Isolation
	r.Labels, r.Release, r.Key, r.JoinedWith, r.LastSeenAt = req.Labels, req.Release, key, t.ID, now
	r.PreviousKey, r.RotatedAt = runner.Key{Public: nil, CreatedAt: time.Time{}}, time.Time{}
	m.runners[r.ID] = r

	t.UsedAt, t.UsedBy = now, r.ID
	m.tokens[t.ID] = t

	out := runner.Joined{Runner: r, Rejoined: rejoined, PreviousKeyID: "", EndedClaims: ended}
	if rejoined {
		out.PreviousKeyID = previousKeyID
	}

	appendAudit(m, fence, e(&out))

	return out, nil
}

// runnerNamed returns the runner of pool called name that is not retired,
// or a zero runner.
func runnerNamed(m *mem, pool, name string) runner.Runner {
	for k := range m.runners {
		r := m.runners[k]
		if r.Pool == pool && r.Name == name && r.RetiredAt.IsZero() {
			return r
		}
	}

	var none runner.Runner

	return none
}

func (m *mem) Runner(_ context.Context, id string) (runner.Runner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	r, ok := m.runners[id]
	if !ok {
		return runner.Runner{}, runner.ErrNotFound
	}

	return r, nil
}

func (m *mem) Runners(_ context.Context, pool string) ([]runner.Runner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []runner.Runner

	for k := range m.runners {
		r := m.runners[k]
		if r.Pool == pool && r.RetiredAt.IsZero() {
			out = append(out, r)
		}
	}

	slices.SortFunc(out, func(a, b runner.Runner) int { return compare(a.Name, b.Name) })

	return out, nil
}

// live returns the runner id when its key authenticates at now.
func liveRunner(m *mem, id string, now time.Time) (runner.Runner, error) {
	r, ok := m.runners[id]

	switch {
	case !ok:
		return runner.Runner{}, runner.ErrNotFound
	case !r.RetiredAt.IsZero():
		return runner.Runner{}, runner.ErrRetired
	case r.Key.ExpiredAt(now):
		return runner.Runner{}, runner.ErrKeyExpired
	default:
		return r, nil
	}
}

func (m *mem) Heartbeat(_ context.Context, id string, rel runner.Release, now time.Time) (runner.Runner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	r, err := liveRunner(m, id, now)
	if err != nil {
		return runner.Runner{}, err
	}

	r.Release, r.LastSeenAt = rel, now
	m.runners[id] = r

	return r, nil
}

func (m *mem) RotateKey(
	_ context.Context, rot runner.Rotation, fence namespace.Fence, e []audit.Entry,
) (runner.Runner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := checkFence(m, fence); err != nil {
		return runner.Runner{}, err
	}

	id, next := rot.Runner, rot.Next
	if err := next.Validate(); err != nil {
		return runner.Runner{}, err
	}

	if own, ok := m.runners[id]; ok && own.Namespace != fence.Namespace {
		return runner.Runner{}, runner.ErrNotFound
	}

	r, err := liveRunner(m, id, next.CreatedAt)
	if err != nil {
		return runner.Runner{}, err
	}

	rotate, err := r.CheckRotation(rot.Signer, next, next.CreatedAt)
	if err != nil || !rotate {
		return r, err
	}

	r.PreviousKey, r.RotatedAt, r.Key = r.Key, next.CreatedAt, next
	m.runners[id] = r
	appendAudit(m, fence, e)

	return r, nil
}

// finish stores the answer of the request in ctx, when it carries one. It runs
// before the write is applied, so an error leaves the write undone.
func finish(ctx context.Context, m *mem, result any) error {
	c, ok := idempotency.CompletionFrom(ctx)
	if !ok {
		return nil
	}

	err := c.Finish(result, func(token string, a idempotency.Answer) error {
		return m.records.Complete(ctx, c.Ref, token, a)
	})
	if err != nil {
		return fmt.Errorf("store the answer: %w", err)
	}

	return nil
}

func (m *mem) SetDraining(ctx context.Context, id string, draining bool, fence namespace.Fence, e []audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := checkFence(m, fence); err != nil {
		return err
	}

	r, ok := m.runners[id]

	switch {
	case !ok, r.Namespace != fence.Namespace:
		return runner.ErrNotFound
	case !r.RetiredAt.IsZero():
		return runner.ErrRetired
	}

	if err := finish(ctx, m, nil); err != nil {
		return err
	}

	r.Draining = draining
	m.runners[id] = r
	appendAudit(m, fence, e)

	return nil
}

func (m *mem) Retire(ctx context.Context, id string, now time.Time, fence namespace.Fence, e []audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := checkFence(m, fence); err != nil {
		return err
	}

	r, ok := m.runners[id]

	switch {
	case !ok, r.Namespace != fence.Namespace:
		return runner.ErrNotFound
	}

	if err := finish(ctx, m, nil); err != nil || !r.RetiredAt.IsZero() {
		return err
	}

	r.RetiredAt = now
	m.runners[id] = r
	expireAllClaims(m, id)
	appendAudit(m, fence, e)

	return nil
}

// expireAllClaims ends every live claim of the runner id, as an expiry
// does: the next claim of each operation gets a new token.
func expireAllClaims(m *mem, id string) {
	for k := range m.ops {
		if m.ops[k].owner == id {
			releaseOp(m, k)
		}
	}
}

// expireWaitingClaims ends the live claims of the runner id that have no
// job session, and returns their operation IDs in order.
func expireWaitingClaims(m *mem, id string) []string {
	var ended []string

	for k := range m.ops {
		if m.ops[k].owner == id && !hasSession(m, k, m.ops[k].token) {
			releaseOp(m, k)

			ended = append(ended, string(k))
		}
	}

	slices.Sort(ended)

	return ended
}

// releaseOp ends the live claim of the operation id.
func releaseOp(m *mem, id durable.ID) {
	o := m.ops[id]
	o.token++
	o.owner, o.claimedAt, o.recorded, o.expires = "", time.Time{}, false, time.Time{}
	m.ops[id] = o
}

// StartOperation starts the operation of kind with the start key key, as a
// sweep start does: two starts with one key give one operation. The
// operation waits for a claim.
func (m *mem) StartOperation(_ context.Context, kind durable.Kind, key string) (durable.ID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if key == "" || kind == "" {
		return "", durable.ErrInvalid
	}

	for id := range m.ops {
		if m.ops[id].key == key {
			return id, nil
		}
	}

	id := durable.ID(nextID(m, "op-"))
	m.ops[id] = op{
		kind: kind, owner: "", token: 0, expires: time.Time{}, claimedAt: time.Time{}, recorded: false, job: "",
		phase: 0, canceled: false, canceledAt: time.Time{}, key: key,
	}

	return id, nil
}

// ClaimSweep claims one operation of the kinds for the pool of id, as
// durable.Store.Claim does for the sweeps of one pool. In the claim, it reads
// the stored pool, checks it with CheckSweepClaim and checks the fence, so a
// pool that does not run sweeps and a stale fence claim nothing. It returns
// durable.ErrNoWork when no sweep of the pool can run.
func (m *mem) ClaimSweep(
	_ context.Context, pool string, req durable.ClaimRequest, fence namespace.Fence,
) (durable.Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := req.Validate(); err != nil {
		return durable.Operation{}, fmt.Errorf("%w: %w", runner.ErrInvalid, err)
	}

	p, ok := m.pools[pool]
	if !ok {
		return durable.Operation{}, runner.ErrNotFound
	}

	if err := runner.CheckSweepClaim(p, req, fence); err != nil {
		return durable.Operation{}, err
	}

	if err := checkFence(m, fence); err != nil {
		return durable.Operation{}, err
	}

	id, ok := claimableSweep(m, req.Kinds)
	if !ok {
		return durable.Operation{}, durable.ErrNoWork
	}

	o := m.ops[id]
	o.token++
	o.owner, o.claimedAt, o.recorded = req.Owner, time.Time{}, false
	o.expires = time.Now().Add(req.Lease)
	m.ops[id] = o

	return durable.Operation{
		ID:               id,
		Key:              o.key,
		Kind:             o.kind,
		Version:          0,
		Input:            nil,
		State:            durable.StateRunning,
		Steps:            nil,
		Attempt:          int(o.token),
		Failures:         0,
		Expiries:         0,
		LivingExpiries:   0,
		DeadlineReleases: 0,
		LastError:        "",
		Claim:            durable.Claim{Operation: id, Owner: req.Owner, Token: o.token, ExpiresAt: o.expires},
		CancelRequested:  false,
		NotBefore:        time.Time{},
		CreatedAt:        time.Time{},
		UpdatedAt:        time.Time{},
	}, nil
}

// claimableSweep returns the operation of the kinds that a claim can take:
// not canceled, and with no claim or an expired claim. It prefers the oldest
// start, and reports false when no operation is due.
func claimableSweep(m *mem, kinds []durable.Kind) (durable.ID, bool) {
	best, bestSeq := durable.ID(""), -1

	for id := range m.ops {
		o := m.ops[id]

		if !slices.Contains(kinds, o.kind) || o.canceled {
			continue
		}

		if o.token != 0 && o.expires.After(time.Now()) {
			continue
		}

		if s := opSeq(id); best == "" || s < bestSeq {
			best, bestSeq = id, s
		}
	}

	return best, best != ""
}

// opSeq is the start order of the operation id, which nextID gives as op-<n>.
func opSeq(id durable.ID) int {
	s := string(id)
	if len(s) <= len(opIDPrefix) || s[:len(opIDPrefix)] != opIDPrefix {
		return 0
	}

	n, err := strconv.Atoi(s[len(opIDPrefix):])
	if err != nil {
		return 0
	}

	return n
}

// opIDPrefix is the prefix of the operation IDs of the reference adapter.
const opIDPrefix = "op-"

// hasSession reports whether the claim token of the operation id has a
// job session.
func hasSession(m *mem, id durable.ID, token int64) bool {
	return hasSessionOfKind(m, id, token, runner.SessionKindLauncher)
}

// hasSessionOfKind reports whether the claim token of the operation id has a
// session of the kind kind.
func hasSessionOfKind(m *mem, id durable.ID, token int64, kind runner.SessionKind) bool {
	sid, ok := m.sessionOf[sessionSlot{op: id, kind: kind}]

	return ok && m.sessions[sid].Token == token
}

// sessionSlot is the place of the session of one kind of one operation.
type sessionSlot struct {
	op   durable.ID
	kind runner.SessionKind
}

// SessionStore.

func liveClaim(m *mem, c durable.Claim) bool {
	o, ok := m.ops[c.Operation]

	return ok && o.token == c.Token && o.owner == c.Owner && o.expires.After(time.Now())
}

func (m *mem) IssueHandoffToken(
	_ context.Context, t runner.HandoffToken, c durable.Claim, fence namespace.Fence, audited runner.HandoffAudit,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := checkFence(m, fence); err != nil {
		return err
	}

	if !liveClaim(m, c) || c.Owner != t.Runner || m.ops[c.Operation].owner != t.Runner {
		return runner.ErrClaimLost
	}

	if err := checkHandoffKind(m, t.Runner, m.ops[c.Operation].kind, fence); err != nil {
		return err
	}

	if _, err := runner.ParseSessionKind(string(t.Kind)); err != nil {
		return err
	}

	if hasSessionOfKind(m, c.Operation, c.Token, t.Kind) {
		return runner.ErrConflict
	}

	replaced := replacedLaunch(m, &t)
	if replaced.State != "" {
		if err := appendReplacement(m, fence, audited(replaced)); err != nil {
			return err
		}
	}

	dropLaunchesOfKind(m, &t)

	m.launches[t.SHA256] = t
	recordClaimTime(m, c.Operation, t.IssuedAt, "", 0)

	return nil
}

// checkHandoffKind returns nil when the pool of the runner id is of the namespace
// of fence and claims operations of the kind kind.
func checkHandoffKind(m *mem, id string, kind durable.Kind, fence namespace.Fence) error {
	r, ok := m.runners[id]
	if !ok {
		return runner.ErrNotFound
	}

	p := m.pools[r.Pool]
	if p.Namespace != fence.Namespace {
		return runner.ErrNotFound
	}

	kinds, err := runner.ClaimKinds(&p)
	if err != nil {
		return err
	}

	if !slices.Contains(kinds, kind) {
		return fmt.Errorf("%w: the operation is not of a kind of the pool", runner.ErrInvalid)
	}

	return nil
}

// appendReplacement appends the entries e of a replaced handoff token when each
// one is valid and of the namespace of fence.
func appendReplacement(m *mem, fence namespace.Fence, e []audit.Entry) error {
	for i := range e {
		if err := e[i].Validate(); err != nil {
			return fmt.Errorf("audit entry: %w", err)
		}

		if e[i].Namespace != fence.Namespace {
			return audit.ErrInvalidEntry
		}
	}

	appendAudit(m, fence, e)

	return nil
}

// replacedLaunch returns what t replaces: the handoff token of its claim and
// kind.
func replacedLaunch(m *mem, t *runner.HandoffToken) runner.HandoffReplacement {
	for h := range m.launches {
		if o := m.launches[h]; o.Operation == t.Operation && o.Token == t.Token && o.Kind == t.Kind {
			return o.ReplacedBy(t.IssuedAt)
		}
	}

	return runner.HandoffReplacement{State: "", ExpiresAt: time.Time{}}
}

// dropLaunchesOfKind deletes the handoff token of the claim and the kind of t.
func dropLaunchesOfKind(m *mem, t *runner.HandoffToken) {
	for h := range m.launches {
		if o := m.launches[h]; o.Operation == t.Operation && o.Token == t.Token && o.Kind == t.Kind {
			delete(m.launches, h)
		}
	}
}

// recordClaimTime records the claim time at of the live claim of the
// operation id, with its job and phase, when it has no record.
func recordClaimTime(m *mem, id durable.ID, at time.Time, jobID string, phase int) {
	if o := m.ops[id]; !o.recorded {
		o.claimedAt, o.recorded, o.job, o.phase = at, true, jobID, phase
		m.ops[id] = o
	}
}

func (m *mem) RecordClaim(_ context.Context, c durable.Claim, jobID string, phase int) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !liveClaim(m, c) {
		return runner.ErrClaimLost
	}

	recordClaimTime(m, c.Operation, time.Now(), jobID, phase)

	return nil
}

func (m *mem) LookupClaim(_ context.Context, c durable.Claim) (runner.ClaimRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !liveClaim(m, c) {
		return runner.ClaimRecord{}, runner.ErrClaimLost
	}

	o := m.ops[c.Operation]
	if !o.recorded {
		return runner.ClaimRecord{}, runner.ErrNotFound
	}

	return runner.ClaimRecord{
		Job: o.job, Phase: o.phase, ClaimedAt: o.claimedAt, HasSession: hasSession(m, c.Operation, c.Token),
	}, nil
}

func (m *mem) CheckHandoffToken(_ context.Context, sum string, kind runner.SessionKind, now time.Time) error {
	if _, err := runner.ParseSessionKind(string(kind)); err != nil {
		return fmt.Errorf("session kind: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.launches[sum]
	if !ok || t.Kind != kind {
		return runner.ErrNotFound
	}

	if err := t.CheckUse(now); err != nil {
		return err
	}

	op := durable.ID(t.Operation)
	if !liveClaim(m, durable.Claim{Operation: op, Owner: t.Runner, Token: t.Token, ExpiresAt: time.Time{}}) {
		return runner.ErrClaimLost
	}

	if !m.ops[op].recorded || now.Sub(m.ops[op].claimedAt) > runner.MaxSessionWait {
		return runner.ErrClaimLost
	}

	return nil
}

func (m *mem) OpenSession(
	_ context.Context, sum string, open runner.SessionOpen, now time.Time,
) (runner.Session, error) {
	kind, k, step := open.Kind, open.Key, open.StepUser

	m.mu.Lock()
	defer m.mu.Unlock()

	if step != nil && kind != runner.SessionKindLauncher {
		return runner.Session{}, fmt.Errorf("%w: a %s session has no step user", runner.ErrInvalid, kind)
	}

	t, ok := m.launches[sum]
	if !ok || t.Kind != kind {
		return runner.Session{}, runner.ErrNotFound
	}

	if err := t.CheckUse(now); err != nil {
		return runner.Session{}, err
	}

	op := durable.ID(t.Operation)
	if !liveClaim(m, durable.Claim{Operation: op, Owner: t.Runner, Token: t.Token, ExpiresAt: time.Time{}}) {
		return runner.Session{}, runner.ErrClaimLost
	}

	if !m.ops[op].recorded || now.Sub(m.ops[op].claimedAt) > runner.MaxSessionWait {
		return runner.Session{}, fmt.Errorf("%w: no job session %v after the claim", runner.ErrClaimLost,
			runner.MaxSessionWait)
	}

	t.UsedAt = now
	m.launches[sum] = t

	s := runner.Session{
		ID: nextID(m, runner.SessionIDPrefix), Kind: kind, Operation: t.Operation, Token: t.Token, Runner: t.Runner,
		Key: runner.Key{Public: k.Public, CreatedAt: now}, CreatedAt: now, StepUser: copyStepUser(step),
	}
	m.sessions[s.ID] = s
	m.sessionOf[sessionSlot{op: op, kind: kind}] = s.ID
	s.StepUser = copyStepUser(step)

	return s, nil
}

func (m *mem) RunnerRenew(
	_ context.Context, c durable.Claim, fence namespace.Fence, d time.Duration, now time.Time,
) (durable.Claim, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := checkFence(m, fence); err != nil {
		return durable.Claim{}, err
	}

	if d <= 0 {
		return durable.Claim{}, fmt.Errorf("%w: a renewal needs a positive lease", runner.ErrInvalid)
	}

	if !liveClaim(m, c) {
		return durable.Claim{}, runner.ErrClaimLost
	}

	if !m.ops[c.Operation].recorded {
		return durable.Claim{}, fmt.Errorf("%w: the claim has no record", runner.ErrClaimLost)
	}

	err := runner.CheckRunnerRenew(m.ops[c.Operation].claimedAt, hasSession(m, c.Operation, c.Token), now)
	if errors.Is(err, runner.ErrClaimLost) {
		return durable.Claim{}, runner.ErrSessionWaitPassed
	}

	if err != nil {
		return durable.Claim{}, err
	}

	o := m.ops[c.Operation]
	o.expires = time.Now().Add(d)
	m.ops[c.Operation] = o
	c.ExpiresAt = o.expires

	return c, nil
}

func (m *mem) SessionRenew(
	_ context.Context, id string, fence namespace.Fence, d time.Duration,
) (durable.Claim, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := checkFence(m, fence); err != nil {
		return durable.Claim{}, err
	}

	if d <= 0 {
		return durable.Claim{}, fmt.Errorf("%w: a renewal needs a positive lease", runner.ErrInvalid)
	}

	s, ok := m.sessions[id]
	if !ok {
		return durable.Claim{}, runner.ErrNotFound
	}

	if rn, found := m.runners[s.Runner]; !found || !rn.RetiredAt.IsZero() {
		return durable.Claim{}, runner.ErrRetired
	}

	c := durable.Claim{Operation: durable.ID(s.Operation), Owner: s.Runner, Token: s.Token, ExpiresAt: time.Time{}}
	if !liveClaim(m, c) {
		return durable.Claim{}, runner.ErrClaimLost
	}

	// A cancel does not stop the renewal at once: the launcher still writes
	// its log and its finish, until the bound.
	o := m.ops[c.Operation]
	if o.canceled {
		cancel := runner.SessionCancel{Requested: true, At: o.canceledAt}

		if err := runner.CheckSessionRenew(cancel, time.Now()); err != nil {
			return durable.Claim{}, err
		}
	}

	o.expires = time.Now().Add(d)
	m.ops[c.Operation] = o
	c.ExpiresAt = o.expires

	return c, nil
}

func (m *mem) Session(_ context.Context, id string) (runner.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	s, ok := m.sessions[id]
	if !ok {
		return runner.Session{}, runner.ErrNotFound
	}

	// A runner that no longer exists authenticates nothing, as a retired
	// runner does.
	if rn, found := m.runners[s.Runner]; !found || !rn.RetiredAt.IsZero() {
		return runner.Session{}, runner.ErrRetired
	}

	c := durable.Claim{Operation: durable.ID(s.Operation), Owner: s.Runner, Token: s.Token, ExpiresAt: time.Time{}}
	if !liveClaim(m, c) {
		return runner.Session{}, runner.ErrClaimLost
	}

	s.StepUser = copyStepUser(s.StepUser)

	return s, nil
}

func (m *mem) LateProxySession(_ context.Context, id string) (runner.LateSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	s, ok := m.sessions[id]
	if !ok {
		return runner.LateSession{}, runner.ErrNotFound
	}

	if s.Kind != runner.SessionKindProxy {
		return runner.LateSession{}, runner.ErrClaimLost
	}

	if rn, found := m.runners[s.Runner]; !found || !rn.RetiredAt.IsZero() {
		return runner.LateSession{}, runner.ErrRetired
	}

	o, ok := m.ended[durable.ID(s.Operation)]
	if !ok || o.token != s.Token {
		return runner.LateSession{}, runner.ErrClaimLost
	}

	return runner.LateSession{Session: s, Job: o.job, Phase: o.phase}, nil
}

func (m *mem) EndedSession(ctx context.Context, id string) (runner.EndedSession, error) {
	if _, err := m.Session(ctx, id); !errors.Is(err, runner.ErrClaimLost) {
		if err == nil {
			err = runner.ErrNotFound
		}

		return runner.EndedSession{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	s := m.sessions[id]

	return runner.EndedSession{
		ID: s.ID, Kind: s.Kind, Key: s.Key,
		Claim: durable.Claim{
			Operation: durable.ID(s.Operation), Owner: s.Runner, Token: s.Token, ExpiresAt: time.Time{},
		},
		Job: m.ops[durable.ID(s.Operation)].job,
	}, nil
}

func (m *mem) UseNonce(_ context.Context, subject, nonce string, expires time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	k := nonceKey{subject: subject, nonce: nonce}
	if _, ok := m.nonces[k]; ok {
		return runner.ErrReplay
	}

	if time.Now().After(expires) {
		return runner.ErrProofStale
	}

	m.nonces[k] = expires

	return nil
}

// compare orders two strings.
func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// copyStepUser returns a copy of u, or nil.
func copyStepUser(u *runner.StepUser) *runner.StepUser {
	if u == nil {
		return nil
	}

	c := *u

	return &c
}
