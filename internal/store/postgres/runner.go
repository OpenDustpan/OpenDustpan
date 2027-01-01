package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/handoffaudit"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

var (
	_ runner.PoolStore       = (*Runners)(nil)
	_ runner.MemberStore     = (*Runners)(nil)
	_ runner.SessionStore    = (*Runners)(nil)
	_ runner.SweepClaimStore = (*Runners)(nil)
)

// Runners is the store of runner pools, join tokens, runners, handoff tokens
// and job sessions on the database of a Store. It implements runner.PoolStore,
// runner.MemberStore and runner.SessionStore. A separate type keeps the method
// names of the three ports apart from the other ports of the Store.
//
// The live claim of a durable operation is the row of durable_operations: the
// operation is running, holds the owner and the token of the claim, and its
// lease did not pass on the clock of the database. A lease that passed ends
// the claim: the next claim of the operation takes it over with a new token.
type Runners struct {
	store *Store
}

// Runners returns the store of runner pools, runners and sessions on s.
func (s *Store) Runners() *Runners {
	return &Runners{store: s}
}

// appendRunnerAudit appends the entries e in order.
func appendRunnerAudit(ctx context.Context, locked auditlock.Tx, e []audit.Entry) error {
	for i := range e {
		if _, err := appendAuditEntry(ctx, locked, e[i]); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}
	}

	return nil
}

// loadPool returns the pool id, or runner.ErrNotFound.
func loadPool(ctx context.Context, q *db.Queries, id string) (runner.Pool, string, error) {
	row, err := q.GetRunnerPool(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return runner.Pool{}, "", runner.ErrNotFound
	}

	if err != nil {
		return runner.Pool{}, "", fmt.Errorf("select runner pool: %w", err)
	}

	p, err := codec.PoolFromRow(codec.RunnerPoolRow(row))

	return p, row.NamespaceID, err
}

// loadRunnerRow returns the runner id and the ID of its namespace, or
// runner.ErrNotFound.
func loadRunnerRow(ctx context.Context, q *db.Queries, id string) (runner.Runner, string, error) {
	row, err := q.GetRunner(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return runner.Runner{}, "", runner.ErrNotFound
	}

	if err != nil {
		return runner.Runner{}, "", fmt.Errorf("select runner: %w", err)
	}

	rn, err := codec.RunnerFromRow(codec.RunnerRow(row))

	return rn, row.NamespaceID, err
}

// loadRunner returns the runner id, or runner.ErrNotFound.
func loadRunner(ctx context.Context, q *db.Queries, id string) (runner.Runner, error) {
	rn, _, err := loadRunnerRow(ctx, q, id)

	return rn, err
}

// loadRunnerOf returns the runner id of the namespace nsID. A runner of
// another namespace is runner.ErrNotFound, as an unknown runner is.
func loadRunnerOf(ctx context.Context, q *db.Queries, id, nsID string) (runner.Runner, error) {
	rn, rnNS, err := loadRunnerRow(ctx, q, id)
	if err != nil {
		return runner.Runner{}, err
	}

	if rnNS != nsID {
		return runner.Runner{}, runner.ErrNotFound
	}

	return rn, nil
}

// CreatePool implements runner.PoolStore.
func (r *Runners) CreatePool(
	ctx context.Context, p runner.Pool, fence namespace.Fence, e []audit.Entry,
) (runner.Pool, error) {
	if err := p.Validate(); err != nil {
		return runner.Pool{}, fmt.Errorf("check pool: %w", err)
	}

	// Defense in depth: the handler sets the namespace of the pool too; this
	// check stays so that a new caller cannot create a pool in a namespace
	// that it did not name. It does not rely on the handler.
	if p.Namespace != fence.Namespace {
		return runner.Pool{}, fmt.Errorf(
			"%w: the pool names namespace %q and the fence is for %q", runner.ErrInvalid, p.Namespace, fence.Namespace,
		)
	}

	var stored runner.Pool

	err := r.inRunnerWrite(ctx, fence, e, finishRunnerResult(&stored), func(q *db.Queries, nsID string) error {
		named, err := q.CountRunnerPoolNamed(ctx, db.CountRunnerPoolNamedParams{NamespaceID: nsID, Name: p.Name})
		if err != nil {
			return fmt.Errorf("count pools named: %w", err)
		}

		if named > 0 {
			return runner.ErrAlreadyExists
		}

		total, err := q.CountRunnerPoolsOfNamespace(ctx, nsID)
		if err != nil {
			return fmt.Errorf("count pools: %w", err)
		}

		if total >= runner.MaxPoolsPerNamespace {
			return fmt.Errorf(
				"%w: a namespace has at most %d runner pools",
				runner.ErrLimit,
				runner.MaxPoolsPerNamespace,
			)
		}

		p.ID = ident.NewID(runner.PoolIDPrefix)

		row, err := codec.PoolToRow(&p)
		if err != nil {
			return fmt.Errorf("encode pool: %w", err)
		}

		err = q.InsertRunnerPool(ctx, db.InsertRunnerPoolParams{
			ID: row.ID, NamespaceID: nsID, Name: row.Name, Purpose: row.Purpose, LeaseMs: row.LeaseMs,
			Concurrency: row.Concurrency, Isolation: row.Isolation, GitMode: row.GitMode, GitHelper: row.GitHelper,
			PodCheck: row.PodCheck, CreatedAtMs: row.CreatedAtMs, UpdatedAtMs: row.UpdatedAtMs,
		})
		if err != nil {
			return fmt.Errorf("insert runner pool: %w", err)
		}

		stored = p

		return nil
	})
	if err != nil {
		return runner.Pool{}, err
	}

	return stored, nil
}

// UpdatePool implements runner.PoolStore.
func (r *Runners) UpdatePool(
	ctx context.Context, p runner.Pool, fence namespace.Fence, e []audit.Entry,
) (runner.Pool, error) {
	var stored runner.Pool

	err := r.inRunnerWrite(ctx, fence, e, finishRunnerResult(&stored), func(q *db.Queries, nsID string) error {
		old, oldNS, err := loadPool(ctx, q, p.ID)
		if err != nil {
			return err
		}

		if oldNS != nsID {
			return runner.ErrNotFound
		}

		if err = runner.CheckUpdate(&old, &p); err != nil {
			return fmt.Errorf("check pool update: %w", err)
		}

		if stepErr := checkRename(ctx, q, nsID, &old, &p); stepErr != nil {
			return stepErr
		}

		row, err := codec.PoolToRow(&p)
		if err != nil {
			return fmt.Errorf("encode pool: %w", err)
		}

		err = q.UpdateRunnerPool(ctx, db.UpdateRunnerPoolParams{
			ID: p.ID, Name: row.Name, LeaseMs: row.LeaseMs, Concurrency: row.Concurrency, Isolation: row.Isolation,
			GitMode: row.GitMode, GitHelper: row.GitHelper, PodCheck: row.PodCheck, UpdatedAtMs: row.UpdatedAtMs,
		})
		if err != nil {
			return fmt.Errorf("update runner pool: %w", err)
		}

		stored = p
		stored.CreatedAt = old.CreatedAt

		return nil
	})
	if err != nil {
		return runner.Pool{}, err
	}

	return stored, nil
}

// checkRename returns runner.ErrAlreadyExists when next renames the pool old
// to a name that the namespace nsID has.
func checkRename(ctx context.Context, q *db.Queries, nsID string, old, next *runner.Pool) error {
	if next.Name == old.Name {
		return nil
	}

	named, err := q.CountRunnerPoolNamed(ctx, db.CountRunnerPoolNamedParams{NamespaceID: nsID, Name: next.Name})
	if err != nil {
		return fmt.Errorf("count pools named: %w", err)
	}

	if named > 0 {
		return runner.ErrAlreadyExists
	}

	return nil
}

// DeletePool implements runner.PoolStore.
func (r *Runners) DeletePool(ctx context.Context, id string, fence namespace.Fence, e []audit.Entry) error {
	return r.inRunnerWrite(ctx, fence, e, finishRunnerControl, func(q *db.Queries, nsID string) error {
		_, poolNS, err := loadPool(ctx, q, id)
		if err != nil {
			return err
		}

		if poolNS != nsID {
			return runner.ErrNotFound
		}

		if freeErr := checkPoolFree(ctx, q, id); freeErr != nil {
			return freeErr
		}

		if err = q.DeleteRunnerPoolJoinTokens(ctx, id); err != nil {
			return fmt.Errorf("delete join tokens: %w", err)
		}

		if err = q.DeleteRunnerPoolRunners(ctx, id); err != nil {
			return fmt.Errorf("delete runners: %w", err)
		}

		if err = q.DeleteRunnerPoolProxySettings(ctx, id); err != nil {
			return fmt.Errorf("delete proxy settings: %w", err)
		}

		if err = q.DeleteRunnerPool(ctx, id); err != nil {
			return fmt.Errorf("delete runner pool: %w", err)
		}

		return nil
	})
}

// checkPoolFree returns runner.ErrPoolInUse while a job that is not terminal
// or a sweep target names the pool id.
func checkPoolFree(ctx context.Context, q *db.Queries, id string) error {
	kinds := codec.PoolOperationKinds(id)

	open, err := q.CountOpenOperationsOfKinds(ctx, db.CountOpenOperationsOfKindsParams{
		KindA: string(kinds[0]), KindB: string(kinds[1]),
	})
	if err != nil {
		return fmt.Errorf("count open operations of pool: %w", err)
	}

	if open > 0 {
		return runner.ErrPoolInUse
	}

	targets, err := q.CountUnmanagedTargetsOfPool(ctx, id)
	if err != nil {
		return fmt.Errorf("count sweep targets of pool: %w", err)
	}

	if targets > 0 {
		return runner.ErrPoolInUse
	}

	return nil
}

// Pool implements runner.PoolStore.
func (r *Runners) Pool(ctx context.Context, id string) (runner.Pool, error) {
	p, _, err := loadPool(ctx, r.store.queries, id)

	return p, err
}

// Pools implements runner.PoolStore.
func (r *Runners) Pools(ctx context.Context, ns namespace.Name) ([]runner.Pool, error) {
	return listRunnerPools(ctx, r.store.queries, ns)
}

func listRunnerPools(ctx context.Context, q *db.Queries, ns namespace.Name) ([]runner.Pool, error) {
	rows, err := q.ListRunnerPools(ctx, ns.String())
	if err != nil {
		return nil, fmt.Errorf("select runner pools: %w", err)
	}

	out := make([]runner.Pool, 0, len(rows))

	for i := range rows {
		p, decodeErr := codec.PoolFromRow(codec.RunnerPoolRow(rows[i]))
		if decodeErr != nil {
			return nil, decodeErr
		}

		out = append(out, p)
	}

	return out, nil
}

// CreateJoinToken implements runner.PoolStore.
func (r *Runners) CreateJoinToken(
	ctx context.Context, t runner.JoinToken, fence namespace.Fence, e []audit.Entry,
) (runner.JoinToken, error) {
	var stored runner.JoinToken

	err := r.inRunnerWrite(ctx, fence, e, finishRunnerResult(&stored), func(q *db.Queries, nsID string) error {
		_, poolNS, err := loadPool(ctx, q, t.Pool)
		if err != nil {
			return err
		}

		if poolNS != nsID {
			return runner.ErrNotFound
		}

		if _, err = runner.JoinTTL(t.ExpiresAt.Sub(t.CreatedAt)); err != nil {
			return fmt.Errorf("check join token expiry: %w", err)
		}

		open, err := q.CountOpenRunnerJoinTokens(ctx, db.CountOpenRunnerJoinTokensParams{
			PoolID: t.Pool, NowMs: t.CreatedAt.UnixMilli(),
		})
		if err != nil {
			return fmt.Errorf("count open join tokens: %w", err)
		}

		if open >= runner.MaxOpenJoinTokens {
			return fmt.Errorf("%w: a pool has at most %d open join tokens", runner.ErrLimit, runner.MaxOpenJoinTokens)
		}

		t.ID = ident.NewID(runner.JoinTokenIDPrefix)

		err = q.InsertRunnerJoinToken(ctx, db.InsertRunnerJoinTokenParams{
			ID: t.ID, NamespaceID: nsID, PoolID: t.Pool, Sha256: t.SHA256, CreatedBy: t.CreatedBy,
			CreatedAtMs: t.CreatedAt.UnixMilli(), ExpiresAtMs: t.ExpiresAt.UnixMilli(),
		})
		if err != nil {
			return fmt.Errorf("insert join token: %w", err)
		}

		stored = t

		return nil
	})
	if err != nil {
		return runner.JoinToken{}, err
	}

	return stored, nil
}

// RevokeJoinToken implements runner.PoolStore.
//
// It runs on the control path, so it works in maintenance mode: it only ends
// a token. The fence and the entries stay. The transaction journals the
// revocation in maintenance mode, and a restore applies it again.
func (r *Runners) RevokeJoinToken(ctx context.Context, id string, fence namespace.Fence, e []audit.Entry) error {
	if len(e) == 0 {
		return fmt.Errorf("%w: a revocation needs an audit entry", audit.ErrInvalidEntry)
	}

	// A revoke of a revoked token changes nothing, and appends nothing: the
	// transaction returns errNoChange to roll back its audit entries and the
	// journal row.
	rev := revocation{kind: maintenance.RevokedJoinToken, target: id, endReason: ""}

	err := r.inRevokingRunnerTx(ctx, fence, e, rev, func(q *db.Queries, nsID string) error {
		row, err := q.GetRunnerJoinToken(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.NamespaceID != nsID) {
			return runner.ErrNotFound
		}

		if err != nil {
			return fmt.Errorf("select join token: %w", err)
		}

		t := codec.JoinTokenFromRow(codec.RunnerJoinTokenRow(row))

		switch {
		case !t.UsedAt.IsZero():
			return runner.ErrTokenUsed
		case !t.RevokedAt.IsZero():
			return errNoChange
		}

		now, err := storeNow(ctx, q)
		if err != nil {
			return err
		}

		if err = q.RevokeRunnerJoinToken(ctx, db.RevokeRunnerJoinTokenParams{RevokedAtMs: now, ID: id}); err != nil {
			return fmt.Errorf("revoke join token: %w", err)
		}

		return nil
	})
	if errors.Is(err, errNoChange) {
		return r.finishRevokedToken(ctx, fence, id)
	}

	return err
}

// errNoChange ends a transaction that found nothing to write. The caller
// turns it into success.
var errNoChange = errors.New("nothing to change")

// JoinTokens implements runner.PoolStore.
func (r *Runners) JoinTokens(ctx context.Context, pool string) ([]runner.JoinToken, error) {
	rows, err := r.store.queries.ListRunnerJoinTokens(ctx, pool)
	if err != nil {
		return nil, fmt.Errorf("select join tokens: %w", err)
	}

	out := make([]runner.JoinToken, 0, len(rows))

	for i := range rows {
		out = append(out, codec.JoinTokenFromRow(codec.RunnerJoinTokenRow(rows[i])))
	}

	return out, nil
}

// LookupJoin implements runner.MemberStore.
func (r *Runners) LookupJoin(ctx context.Context, sum string) (runner.JoinToken, runner.Pool, error) {
	var (
		row db.RunnerJoinToken
		p   runner.Pool
	)

	// One snapshot, so the token and its pool come from one state.
	err := r.store.inSnapshotTx(ctx, func(q *db.Queries) error {
		var err error

		row, err = q.GetRunnerJoinTokenBySHA256(ctx, sum)
		if errors.Is(err, pgx.ErrNoRows) {
			return runner.ErrNotFound
		}

		if err != nil {
			return fmt.Errorf("select join token: %w", err)
		}

		p, _, err = loadPool(ctx, q, row.PoolID)

		return err
	})
	if err != nil {
		return runner.JoinToken{}, runner.Pool{}, err
	}

	return codec.JoinTokenFromRow(codec.RunnerJoinTokenRow(row)), p, nil
}

// Join implements runner.MemberStore.
func (r *Runners) Join(
	ctx context.Context, j runner.Joining, fence namespace.Fence, audited runner.JoinAudit,
) (runner.Joined, error) {
	var out runner.Joined

	// The entries come from the result, so the transaction appends them
	// after fn, and the fence check and the audit validation run in it.
	err := r.store.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		joined, err := join(ctx, q, j, fence)
		if err != nil {
			return err
		}

		e := audited(&joined)
		for i := range e {
			if err = e[i].Validate(); err != nil {
				return fmt.Errorf("audit entry: %w", err)
			}

			if e[i].Namespace != fence.Namespace {
				return fmt.Errorf("%w: entry names %q, fence names %q",
					audit.ErrInvalidEntry, e[i].Namespace, fence.Namespace)
			}
		}

		if stepErr := appendRunnerAudit(ctx, locked, e); stepErr != nil {
			return stepErr
		}

		out = joined

		return nil
	})
	if err != nil {
		return runner.Joined{}, err
	}

	return out, nil
}

// join registers the runner of j in the transaction of q.
func join(ctx context.Context, q *db.Queries, j runner.Joining, fence namespace.Fence) (runner.Joined, error) {
	nsID, err := q.GetNamespaceID(ctx, fence.Namespace.String())
	if err != nil {
		return runner.Joined{}, fmt.Errorf("select namespace ID: %w", err)
	}

	tok, err := usableJoinToken(ctx, q, nsID, j.TokenSHA256, j.At)
	if err != nil {
		return runner.Joined{}, err
	}

	pool, _, err := loadPool(ctx, q, tok.Pool)
	if err != nil {
		return runner.Joined{}, err
	}

	req := j.Request
	if !pool.Allows(req.Isolation) {
		return runner.Joined{}, fmt.Errorf(
			"%w: the pool does not allow the isolation %s",
			runner.ErrInvalid,
			req.Isolation,
		)
	}

	labels, err := codec.LabelsToJSON(req.Labels)
	if err != nil {
		return runner.Joined{}, fmt.Errorf("encode labels: %w", err)
	}

	pl := placement{nsID: nsID, tokenID: tok.ID, pool: &pool, joining: &j, labels: labels}

	placed, err := placeRunner(ctx, q, &pl)
	if err != nil {
		return runner.Joined{}, err
	}

	err = q.UseRunnerJoinToken(ctx, db.UseRunnerJoinTokenParams{
		UsedAtMs: j.At.UnixMilli(), UsedBy: placed.id, ID: tok.ID,
	})
	if err != nil {
		return runner.Joined{}, fmt.Errorf("use join token: %w", err)
	}

	stored, err := loadRunner(ctx, q, placed.id)
	if err != nil {
		return runner.Joined{}, err
	}

	return runner.Joined{
		Runner: stored, Rejoined: placed.rejoined, PreviousKeyID: placed.previousKeyID, EndedClaims: placed.ended,
	}, nil
}

// usableJoinToken returns the join token with the hash sum of the namespace
// nsID, when a join at the time at may use it.
func usableJoinToken(
	ctx context.Context, q *db.Queries, nsID, sum string, at time.Time,
) (runner.JoinToken, error) {
	row, err := q.GetRunnerJoinTokenBySHA256(ctx, sum)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.NamespaceID != nsID) {
		return runner.JoinToken{}, runner.ErrNotFound
	}

	if err != nil {
		return runner.JoinToken{}, fmt.Errorf("select join token: %w", err)
	}

	tok := codec.JoinTokenFromRow(codec.RunnerJoinTokenRow(row))
	if err = tok.CheckUse(at); err != nil {
		return runner.JoinToken{}, fmt.Errorf("check join token: %w", err)
	}

	return tok, nil
}

// placement is what placeRunner needs to place the runner of a join.
type placement struct {
	nsID    string
	tokenID string
	pool    *runner.Pool
	joining *runner.Joining
	labels  string
}

// placed is the result of placeRunner: the ID of the runner, and for a join
// again the ID of its key before the join and the claims that the join ended.
type placed struct {
	id            string
	rejoined      bool
	previousKeyID string
	ended         []string
}

// placeRunner inserts the runner of j, or takes the runner of the same name
// over, and returns its ID.
func placeRunner(ctx context.Context, q *db.Queries, pl *placement) (placed, error) {
	none := placed{id: "", rejoined: false, previousKeyID: "", ended: nil}

	nsID, pool, j, labels := pl.nsID, pl.pool, pl.joining, pl.labels
	req := j.Request

	existing, err := q.GetRunnerNamed(ctx, db.GetRunnerNamedParams{PoolID: pool.ID, Name: req.Name})
	if errors.Is(err, pgx.ErrNoRows) {
		count, countErr := q.CountRunnersOfPool(ctx, pool.ID)
		if countErr != nil {
			return none, fmt.Errorf("count runners: %w", countErr)
		}

		if count >= runner.MaxRunnersPerPool {
			return none, fmt.Errorf("%w: a pool has at most %d runners", runner.ErrLimit, runner.MaxRunnersPerPool)
		}

		id := ident.NewID(runner.RunnerIDPrefix)

		err = q.InsertRunner(ctx, db.InsertRunnerParams{
			ID: id, NamespaceID: nsID, PoolID: pool.ID, Name: req.Name, Kind: string(req.Kind),
			Isolation: string(req.Isolation), Labels: labels, Release: releaseString(req.Release),
			KeyPublic: req.Key.Public, KeyCreatedAtMs: j.At.UnixMilli(), JoinedWith: pl.tokenID,
			LastSeenAtMs: j.At.UnixMilli(), JoinedAtMs: j.At.UnixMilli(),
		})
		if err != nil {
			return none, fmt.Errorf("insert runner: %w", err)
		}

		return placed{id: id, rejoined: false, previousKeyID: "", ended: nil}, nil
	}

	if err != nil {
		return none, fmt.Errorf("select runner: %w", err)
	}

	known, err := codec.RunnerFromRow(codec.RunnerRow(existing))
	if err != nil {
		return none, err
	}

	if !known.CanRejoin(j.At) {
		return none, runner.ErrRunnerOnline
	}

	ended, err := q.ListRunnerClaimsWithoutSession(ctx, known.ID)
	if err != nil {
		return none, fmt.Errorf("select waiting claims: %w", err)
	}

	if err = q.ExpireRunnerClaimsWithoutSession(ctx, known.ID); err != nil {
		return none, fmt.Errorf("expire waiting claims: %w", err)
	}

	err = q.RejoinRunner(ctx, db.RejoinRunnerParams{
		ID: known.ID, Kind: string(req.Kind), Isolation: string(req.Isolation), Labels: labels,
		Release: releaseString(req.Release), KeyPublic: req.Key.Public, KeyCreatedAtMs: j.At.UnixMilli(),
		JoinedWith: pl.tokenID, LastSeenAtMs: j.At.UnixMilli(),
	})
	if err != nil {
		return none, fmt.Errorf("rejoin runner: %w", err)
	}

	return placed{id: known.ID, rejoined: true, previousKeyID: known.Key.ID(), ended: ended}, nil
}

// releaseString encodes a release, with the empty string for the zero
// release.
func releaseString(rel runner.Release) string {
	if rel == (runner.Release{Major: 0, Minor: 0, Patch: 0, Pre: ""}) {
		return ""
	}

	return rel.String()
}

// Runner implements runner.MemberStore.
func (r *Runners) Runner(ctx context.Context, id string) (runner.Runner, error) {
	return loadRunner(ctx, r.store.queries, id)
}

// Runners implements runner.MemberStore.
func (r *Runners) Runners(ctx context.Context, pool string) ([]runner.Runner, error) {
	rows, err := r.store.queries.ListRunners(ctx, pool)
	if err != nil {
		return nil, fmt.Errorf("select runners: %w", err)
	}

	out := make([]runner.Runner, 0, len(rows))

	for i := range rows {
		rn, decodeErr := codec.RunnerFromRow(codec.RunnerRow(rows[i]))
		if decodeErr != nil {
			return nil, decodeErr
		}

		out = append(out, rn)
	}

	return out, nil
}

// liveRunner returns the runner id when its key authenticates at now.
func liveRunner(ctx context.Context, q *db.Queries, id string, now time.Time) (runner.Runner, error) {
	rn, err := loadRunner(ctx, q, id)
	if err != nil {
		return runner.Runner{}, err
	}

	switch {
	case !rn.RetiredAt.IsZero():
		return runner.Runner{}, runner.ErrRetired
	case rn.Key.ExpiredAt(now):
		return runner.Runner{}, runner.ErrKeyExpired
	default:
		return rn, nil
	}
}

// Heartbeat implements runner.MemberStore.
func (r *Runners) Heartbeat(
	ctx context.Context, id string, rel runner.Release, now time.Time,
) (runner.Runner, error) {
	var out runner.Runner

	err := r.store.inTx(ctx, func(q *db.Queries) error {
		_, err := liveRunner(ctx, q, id, now)
		if err != nil {
			return err
		}

		err = q.TouchRunner(ctx, db.TouchRunnerParams{
			ID: id, Release: releaseString(rel), LastSeenAtMs: now.UnixMilli(),
		})
		if err != nil {
			return fmt.Errorf("touch runner: %w", err)
		}

		out, err = loadRunner(ctx, q, id)

		return err
	})
	if err != nil {
		return runner.Runner{}, err
	}

	return out, nil
}

// RotateKey implements runner.MemberStore.
func (r *Runners) RotateKey(
	ctx context.Context, rot runner.Rotation, fence namespace.Fence, e []audit.Entry,
) (runner.Runner, error) {
	if err := rot.Next.Validate(); err != nil {
		return runner.Runner{}, fmt.Errorf("check next key: %w", err)
	}

	var out runner.Runner

	// A request that changes nothing appends no audit entry: errNoChange
	// rolls the transaction back.
	err := r.inRunnerTx(ctx, fence, e, func(q *db.Queries, nsID string) error {
		if _, err := loadRunnerOf(ctx, q, rot.Runner, nsID); err != nil {
			return err
		}

		current, err := liveRunner(ctx, q, rot.Runner, rot.Next.CreatedAt)
		if err != nil {
			return err
		}

		rotate, err := current.CheckRotation(rot.Signer, rot.Next, rot.Next.CreatedAt)
		if err != nil {
			return fmt.Errorf("check rotation: %w", err)
		}

		if !rotate {
			out = current

			return errNoChange
		}

		err = q.RotateRunnerKey(ctx, db.RotateRunnerKeyParams{
			ID: rot.Runner, RotatedAtMs: rot.Next.CreatedAt.UnixMilli(), KeyPublic: rot.Next.Public,
			KeyCreatedAtMs: rot.Next.CreatedAt.UnixMilli(),
		})
		if err != nil {
			return fmt.Errorf("rotate runner key: %w", err)
		}

		out, err = loadRunner(ctx, q, rot.Runner)

		return err
	})
	if errors.Is(err, errNoChange) {
		return out, nil
	}

	if err != nil {
		return runner.Runner{}, err
	}

	return out, nil
}

// SetDraining implements runner.MemberStore.
func (r *Runners) SetDraining(
	ctx context.Context, id string, draining bool, fence namespace.Fence, e []audit.Entry,
) error {
	return r.inRunnerWrite(ctx, fence, e, finishRunnerControl, func(q *db.Queries, nsID string) error {
		rn, err := loadRunnerOf(ctx, q, id, nsID)
		if err != nil {
			return err
		}

		if !rn.RetiredAt.IsZero() {
			return runner.ErrRetired
		}

		if err = q.SetRunnerDraining(ctx, db.SetRunnerDrainingParams{ID: id, Draining: draining}); err != nil {
			return fmt.Errorf("set draining: %w", err)
		}

		return nil
	})
}

// Retire implements runner.MemberStore.
func (r *Runners) Retire(
	ctx context.Context, id string, now time.Time, fence namespace.Fence, e []audit.Entry,
) error {
	if len(e) == 0 {
		return fmt.Errorf("%w: a retire needs an audit entry", audit.ErrInvalidEntry)
	}

	rev := revocation{kind: maintenance.RevokedRunner, target: id, endReason: ""}

	err := r.inRevokingRunnerTx(ctx, fence, e, rev, func(q *db.Queries, nsID string) error {
		rn, err := loadRunnerOf(ctx, q, id, nsID)
		if err != nil {
			return err
		}

		if !rn.RetiredAt.IsZero() {
			return errNoChange
		}

		if err = q.RetireRunner(ctx, db.RetireRunnerParams{ID: id, RetiredAtMs: now.UnixMilli()}); err != nil {
			return fmt.Errorf("retire runner: %w", err)
		}

		if err = q.ExpireRunnerClaims(ctx, id); err != nil {
			return fmt.Errorf("expire claims: %w", err)
		}

		return nil
	})
	if errors.Is(err, errNoChange) {
		return r.finishRetired(ctx, fence, id)
	}

	return err
}

// operationClaim reports whether c is the live claim of the operation in
// row at nowMs, the time of the database: the lease of the claim did not
// pass. It returns the durable kind of the operation.
func operationClaim(row *db.DurableOperation, c durable.Claim, nowMs int64) (durable.Kind, bool) {
	live := row.State == string(durable.StateRunning) && row.ClaimToken == c.Token &&
		row.ClaimOwner.Valid && row.ClaimOwner.String == c.Owner &&
		row.ClaimExpiresAtMs.Valid && row.ClaimExpiresAtMs.Int64 > nowMs

	return durable.Kind(row.Kind), live
}

// liveClaim reports whether c is the live claim of its operation.
func liveClaim(ctx context.Context, q *db.Queries, c durable.Claim) (bool, error) {
	row, err := q.GetDurableOperation(ctx, string(c.Operation))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("select durable operation: %w", err)
	}

	nowMs, err := storeNow(ctx, q)
	if err != nil {
		return false, err
	}

	_, live := operationClaim(&row, c, nowMs)

	return live, nil
}

// lockClaim is liveClaim with a row lock held to the end of the transaction,
// so two instances never decide on one claim at once.
func lockClaim(ctx context.Context, q *db.Queries, c durable.Claim) (durable.Kind, bool, error) {
	row, err := q.LockDurableOperation(ctx, string(c.Operation))
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("lock durable operation: %w", err)
	}

	nowMs, err := storeNow(ctx, q)
	if err != nil {
		return "", false, err
	}

	kind, live := operationClaim(&row, c, nowMs)

	return kind, live, nil
}

// RecordClaim implements runner.SessionStore.
func (r *Runners) RecordClaim(ctx context.Context, c durable.Claim, jobID string, phase int) error {
	return r.store.inTx(ctx, func(q *db.Queries) error {
		_, live, err := lockClaim(ctx, q, c)
		if err != nil {
			return err
		}

		if !live {
			return runner.ErrClaimLost
		}

		nowMs, err := storeNow(ctx, q)
		if err != nil {
			return err
		}

		return recordClaimTime(ctx, q, c, claimStamp{atMs: nowMs, jobID: jobID, phase: phase})
	})
}

// LookupClaim implements runner.SessionStore.
func (r *Runners) LookupClaim(ctx context.Context, c durable.Claim) (runner.ClaimRecord, error) {
	var out runner.ClaimRecord

	err := r.store.inControlTx(ctx, func(q *db.Queries) error {
		_, live, err := lockClaim(ctx, q, c)
		if err != nil {
			return err
		}

		if !live {
			return runner.ErrClaimLost
		}

		row, err := q.GetRunnerClaim(ctx, db.GetRunnerClaimParams{OperationID: string(c.Operation), Token: c.Token})
		if errors.Is(err, pgx.ErrNoRows) {
			return runner.ErrNotFound
		}

		if err != nil {
			return fmt.Errorf("select claim: %w", err)
		}

		sessions, err := q.CountRunnerSessionsOfClaim(ctx, db.CountRunnerSessionsOfClaimParams{
			OperationID: string(c.Operation), Token: c.Token, Kind: string(runner.SessionKindLauncher),
		})
		if err != nil {
			return fmt.Errorf("count sessions: %w", err)
		}

		out = runner.ClaimRecord{
			Job:        row.JobID,
			Phase:      int(row.Phase),
			ClaimedAt:  codec.RunnerTime(row.ClaimedAtMs),
			HasSession: sessions > 0,
		}

		return nil
	})
	if err != nil {
		return runner.ClaimRecord{}, err
	}

	return out, nil
}

// IssueHandoffToken implements runner.SessionStore.
func (r *Runners) IssueHandoffToken(
	ctx context.Context, t runner.HandoffToken, c durable.Claim, fence namespace.Fence, audited runner.HandoffAudit,
) error {
	// Defense in depth: the service checks the kind too; this check stays so
	// that a caller that skips it never stores a token of an unknown kind.
	if _, err := runner.ParseSessionKind(string(t.Kind)); err != nil {
		return fmt.Errorf("handoff token kind: %w", err)
	}

	return r.store.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()
		if err := admitHandoff(ctx, q, t, c, fence); err != nil {
			return err
		}

		replaced, err := storeHandoffToken(ctx, q, t)
		if err != nil {
			return err
		}

		if replaced.State != "" {
			if err := appendReplacement(ctx, locked, fence, audited(replaced)); err != nil {
				return fmt.Errorf("%w: %w", handoffaudit.ErrReplacement, err)
			}
		}

		return recordClaimTime(ctx, q, c, claimStamp{atMs: t.IssuedAt.UnixMilli(), jobID: "", phase: 0})
	})
}

// admitHandoff locks the claim c and returns nil when it may have the handoff
// token t: the claim is live and of the runner of t, the pool of the runner is of
// the namespace of fence and claims the kind of the operation, and the claim has
// no session of the kind of t.
func admitHandoff(
	ctx context.Context, q *db.Queries, t runner.HandoffToken, c durable.Claim, fence namespace.Fence,
) error {
	kind, live, err := lockClaim(ctx, q, c)
	if err != nil {
		return err
	}

	if !live || c.Owner != t.Runner {
		return runner.ErrClaimLost
	}

	if err := checkHandoffKind(ctx, q, t.Runner, kind, fence); err != nil {
		return err
	}

	return refuseSessionOfClaim(ctx, q, c, t.Kind)
}

// appendReplacement appends the entries e of a replaced handoff token to the
// namespace of fence. An entry that is not valid stops the transaction.
func appendReplacement(ctx context.Context, locked auditlock.Tx, fence namespace.Fence, e []audit.Entry) error {
	if err := validRunnerEntries(fence, e); err != nil {
		return err
	}

	return appendRunnerAudit(ctx, locked, e)
}

// checkHandoffKind returns runner.ErrInvalid when the operation kind is not a
// kind that the pool of the runner id claims, and runner.ErrNotFound when the
// pool is not of the namespace of fence.
func checkHandoffKind(
	ctx context.Context, q *db.Queries, id string, kind durable.Kind, fence namespace.Fence,
) error {
	rn, err := loadRunner(ctx, q, id)
	if err != nil {
		return err
	}

	pool, _, err := loadPool(ctx, q, rn.Pool)
	if err != nil {
		return err
	}

	// Defense in depth: the handler takes the fence of the namespace of the
	// runner that signed the request. This check stays so that a caller with
	// another fence cannot write an entry into another namespace.
	if pool.Namespace != fence.Namespace {
		return runner.ErrNotFound
	}

	kinds, err := runner.ClaimKinds(&pool)
	if err != nil {
		return fmt.Errorf("claim kinds: %w", err)
	}

	if !slices.Contains(kinds, kind) {
		return fmt.Errorf("%w: the operation is not of a kind of the pool", runner.ErrInvalid)
	}

	return nil
}

// refuseSessionOfClaim returns runner.ErrConflict when the claim c has a job
// session of the kind kind.
func refuseSessionOfClaim(ctx context.Context, q *db.Queries, c durable.Claim, kind runner.SessionKind) error {
	sessions, err := q.CountRunnerSessionsOfClaim(ctx, db.CountRunnerSessionsOfClaimParams{
		OperationID: string(c.Operation), Token: c.Token, Kind: string(kind),
	})
	if err != nil {
		return fmt.Errorf("count sessions: %w", err)
	}

	if sessions > 0 {
		return runner.ErrConflict
	}

	return nil
}

// storeHandoffToken replaces the handoff token of the kind of t for the claim
// of t with t, and says what it replaced.
func storeHandoffToken(
	ctx context.Context, q *db.Queries, t runner.HandoffToken,
) (runner.HandoffReplacement, error) {
	var replaced runner.HandoffReplacement

	row, err := q.DeleteRunnerHandoffTokenOfClaim(ctx, db.DeleteRunnerHandoffTokenOfClaimParams{
		OperationID: t.Operation, Token: t.Token, Kind: string(t.Kind),
	})

	if err == nil {
		old := t
		old.ExpiresAt, old.UsedAt = codec.FromMillis(row.ExpiresAtMs), codec.FromOptionalMillis(row.UsedAtMs)
		replaced = old.ReplacedBy(t.IssuedAt)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return replaced, fmt.Errorf("delete handoff token: %w", err)
	}

	err = q.InsertRunnerHandoffToken(ctx, db.InsertRunnerHandoffTokenParams{
		Sha256: t.SHA256, OperationID: t.Operation, Token: t.Token, RunnerID: t.Runner,
		Kind: string(t.Kind), IssuedAtMs: t.IssuedAt.UnixMilli(), ExpiresAtMs: t.ExpiresAt.UnixMilli(),
	})
	if err != nil {
		return replaced, fmt.Errorf("insert handoff token: %w", err)
	}

	return replaced, nil
}

// claimStamp is the claim time in Unix milliseconds of a claim, with its job
// and phase.
type claimStamp struct {
	atMs  int64
	jobID string
	phase int
}

// recordClaimTime records the claim time of the claim c, with its job and
// phase, when it has no record.
func recordClaimTime(ctx context.Context, q *db.Queries, c durable.Claim, rec claimStamp) error {
	err := q.InsertRunnerClaimTime(ctx, db.InsertRunnerClaimTimeParams{
		OperationID: string(
			c.Operation,
		),
		Token:       c.Token,
		ClaimedAtMs: rec.atMs,
		JobID:       rec.jobID,
		Phase:       int64(rec.phase),
	})
	if err != nil {
		return fmt.Errorf("record claim time: %w", err)
	}

	return nil
}

// OpenSession implements runner.SessionStore.
func (r *Runners) OpenSession(
	ctx context.Context, sum string, open runner.SessionOpen, now time.Time,
) (runner.Session, error) {
	kind, k, step := open.Kind, open.Key, open.StepUser

	// Defense in depth: the handler passes the kind of its path; this check
	// stays so that a caller never opens a session of an unknown kind.
	if _, err := runner.ParseSessionKind(string(kind)); err != nil {
		return runner.Session{}, fmt.Errorf("session kind: %w", err)
	}

	// Defense in depth: the handler refuses a step user in the proxy exchange,
	// and the schema refuses the row; this check stays so that a caller of the
	// store cannot give a proxy session a user for steps it never runs.
	if step != nil && kind != runner.SessionKindLauncher {
		return runner.Session{}, fmt.Errorf("%w: a %s session has no step user", runner.ErrInvalid, kind)
	}

	cols := codec.StepUserToColumns(step)

	var out runner.Session

	err := r.store.inTx(ctx, func(q *db.Queries) error {
		t, err := openableHandoff(ctx, q, sum, kind, now)
		if err != nil {
			return err
		}

		err = q.UseRunnerHandoffToken(ctx, db.UseRunnerHandoffTokenParams{
			Sha256: sum, UsedAtMs: now.UnixMilli(),
		})
		if err != nil {
			return fmt.Errorf("use handoff token: %w", err)
		}

		out = runner.Session{
			ID: ident.NewID(runner.SessionIDPrefix), Kind: kind, Operation: t.Operation, Token: t.Token,
			Runner: t.Runner, Key: runner.Key{Public: k.Public, CreatedAt: now.UTC()}, CreatedAt: now.UTC(),
			StepUser: nil,
		}

		err = q.InsertRunnerSession(ctx, db.InsertRunnerSessionParams{
			ID: out.ID, OperationID: out.Operation, Token: out.Token, RunnerID: out.Runner, Kind: string(kind),
			KeyPublic:      k.Public,
			KeyCreatedAtMs: now.UnixMilli(), CreatedAtMs: now.UnixMilli(),
			StepUid: pgtype.Int8{Int64: cols.UID, Valid: cols.HasUID},
			StepGid: pgtype.Int8{Int64: cols.GID, Valid: cols.HasGID},
		})
		if err != nil {
			return fmt.Errorf("insert job session: %w", err)
		}

		if step != nil {
			copied := *step
			out.StepUser = &copied
		}

		return nil
	})
	if err != nil {
		return runner.Session{}, err
	}

	return out, nil
}

// CheckHandoffToken implements runner.SessionStore.
func (r *Runners) CheckHandoffToken(ctx context.Context, sum string, kind runner.SessionKind, now time.Time) error {
	// Defense in depth: the handler passes the kind of its path; this check
	// stays so that a caller never checks a token for an unknown kind.
	if _, err := runner.ParseSessionKind(string(kind)); err != nil {
		return fmt.Errorf("session kind: %w", err)
	}

	return r.store.inTx(ctx, func(q *db.Queries) error {
		_, err := openableHandoff(ctx, q, sum, kind, now)

		return err
	})
}

// openableHandoff returns the handoff token with the hash sum when a session
// may open with it at now: the token is not used or expired, its claim is
// live, and the session wait limit did not pass. A token of another kind than
// kind is unknown to this call: it returns runner.ErrNotFound.
func openableHandoff(
	ctx context.Context, q *db.Queries, sum string, kind runner.SessionKind, now time.Time,
) (runner.HandoffToken, error) {
	row, err := q.LockRunnerHandoffToken(ctx, sum)
	if errors.Is(err, pgx.ErrNoRows) {
		return runner.HandoffToken{}, runner.ErrNotFound
	}

	if err != nil {
		return runner.HandoffToken{}, fmt.Errorf("select handoff token: %w", err)
	}

	// Fail closed: a stored kind that does not parse matches no kind.
	stored, err := runner.ParseSessionKind(row.Kind)
	if err != nil || stored != kind {
		return runner.HandoffToken{}, runner.ErrNotFound
	}

	t := codec.HandoffTokenFromRow(codec.RunnerHandoffTokenRow{
		Sha256: row.Sha256, OperationID: row.OperationID, Token: row.Token, RunnerID: row.RunnerID, Kind: stored,
		IssuedAtMs: row.IssuedAtMs, ExpiresAtMs: row.ExpiresAtMs, UsedAtMs: row.UsedAtMs,
	})

	if err = t.CheckUse(now); err != nil {
		return runner.HandoffToken{}, fmt.Errorf("check handoff token: %w", err)
	}

	c := durable.Claim{Operation: durable.ID(t.Operation), Owner: t.Runner, Token: t.Token, ExpiresAt: time.Time{}}

	_, live, err := lockClaim(ctx, q, c)
	if err != nil {
		return runner.HandoffToken{}, err
	}

	if !live {
		return runner.HandoffToken{}, runner.ErrClaimLost
	}

	claimed, err := q.GetRunnerClaim(ctx, db.GetRunnerClaimParams{OperationID: t.Operation, Token: t.Token})
	if errors.Is(err, pgx.ErrNoRows) {
		return runner.HandoffToken{}, fmt.Errorf("%w: the claim has no record", runner.ErrClaimLost)
	}

	if err != nil {
		return runner.HandoffToken{}, fmt.Errorf("select claim time: %w", err)
	}

	if now.Sub(codec.RunnerTime(claimed.ClaimedAtMs)) > runner.MaxSessionWait {
		return runner.HandoffToken{}, fmt.Errorf("%w: no job session %v after the claim", runner.ErrClaimLost,
			runner.MaxSessionWait)
	}

	return t, nil
}

// RunnerRenew implements runner.SessionStore.
func (r *Runners) RunnerRenew(
	ctx context.Context, c durable.Claim, fence namespace.Fence, d time.Duration, now time.Time,
) (durable.Claim, error) {
	if d <= 0 {
		return durable.Claim{}, fmt.Errorf("%w: a renewal needs a positive lease", runner.ErrInvalid)
	}

	var out durable.Claim

	err := r.store.inFencedTx(ctx, fence, func(q *db.Queries) error {
		lost, err := renewState(ctx, q, c, now)
		if err != nil {
			return err
		}

		if lost {
			return runner.ErrSessionWaitPassed
		}

		dbNow, err := storeNow(ctx, q)
		if err != nil {
			return err
		}

		expires := dbNow + d.Milliseconds()

		err = q.SetRunnerClaimExpiry(ctx, db.SetRunnerClaimExpiryParams{
			ID: string(c.Operation), Token: c.Token, ExpiresAtMs: pgtype.Int8{Int64: expires, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("move claim expiry: %w", err)
		}

		out = c
		out.ExpiresAt = codec.RunnerTime(expires)

		return nil
	})
	if err != nil {
		return durable.Claim{}, err
	}

	return out, nil
}

// ClaimSweep implements runner.SweepClaimStore. It runs in one transaction that
// refuses a binary below the minimum, as DurableOperations.Claim does: it
// reads the pool, checks it, holds the namespace row of the fence FOR SHARE,
// so a promotion waits until the claim commits, and then claims the oldest
// sweep of the pool.
func (r *Runners) ClaimSweep(
	ctx context.Context, pool string, req durable.ClaimRequest, fence namespace.Fence,
) (durable.Operation, error) {
	if err := req.Validate(); err != nil {
		return durable.Operation{}, fmt.Errorf("%w: %w", runner.ErrInvalid, err)
	}

	var (
		claimed durable.Operation
		found   bool
	)

	err := openTx(ctx, r.store.inMinimumTx, func(open auditlock.Open) error {
		q := open.Queries()

		p, _, loadErr := loadPool(ctx, q, pool)
		if loadErr != nil {
			return loadErr
		}

		if checkErr := runner.CheckSweepClaim(p, req, fence); checkErr != nil {
			return checkErr
		}

		if fenceErr := checkFenceForShare(ctx, open, fence); fenceErr != nil {
			return fenceErr
		}

		var claimErr error

		claimed, found, claimErr = claimNext(ctx, q, req)

		return claimErr
	})
	if err != nil {
		return durable.Operation{}, err
	}

	if !found {
		return durable.Operation{}, durable.ErrNoWork
	}

	return claimed, nil
}

// checkFenceForShare takes the write queue of the namespace of fence in the shared
// form, holds its row FOR SHARE and checks its
// failover version. It returns namespace.ErrNotFound for a missing namespace
// and namespace.ErrFenced for a stale version.
func checkFenceForShare(ctx context.Context, open auditlock.Open, fence namespace.Fence) error {
	version, err := auditlock.LockShared(ctx, open, fence.Namespace)
	if err != nil {
		return err
	}

	if version != fence.FailoverVersion {
		return namespace.ErrFenced
	}

	return nil
}

// lockSessionClaim returns the claim of the job session id, locked for the
// write of the transaction of q. It returns runner.ErrNotFound for an unknown
// session, runner.ErrRetired for a session of a retired runner, and
// runner.ErrClaimLost when the claim of the session is not live.
func lockSessionClaim(ctx context.Context, q *db.Queries, id string) (durable.Claim, error) {
	row, err := q.GetRunnerSession(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return durable.Claim{}, runner.ErrNotFound
	}

	if err != nil {
		return durable.Claim{}, fmt.Errorf("select job session: %w", err)
	}

	if row.RunnerRetiredAtMs != 0 {
		return durable.Claim{}, runner.ErrRetired
	}

	c := durable.Claim{
		Operation: durable.ID(row.OperationID), Owner: row.RunnerID, Token: row.Token, ExpiresAt: time.Time{},
	}

	_, live, err := lockClaim(ctx, q, c)
	if err != nil {
		return durable.Claim{}, err
	}

	if !live {
		return durable.Claim{}, runner.ErrClaimLost
	}

	return c, nil
}

// SessionRenew implements runner.SessionStore.
func (r *Runners) SessionRenew(
	ctx context.Context, id string, fence namespace.Fence, d time.Duration,
) (durable.Claim, error) {
	if d <= 0 {
		return durable.Claim{}, fmt.Errorf("%w: a renewal needs a positive lease", runner.ErrInvalid)
	}

	var out durable.Claim

	err := r.store.inFencedTx(ctx, fence, func(q *db.Queries) error {
		c, err := lockSessionClaim(ctx, q, id)
		if err != nil {
			return err
		}

		dbNow, err := storeNow(ctx, q)
		if err != nil {
			return err
		}

		op, err := q.LockDurableOperation(ctx, string(c.Operation))
		if errors.Is(err, pgx.ErrNoRows) {
			return runner.ErrClaimLost
		}

		if err != nil {
			return fmt.Errorf("read durable operation: %w", err)
		}

		// A renewal during a cancel is allowed, because the launcher still
		// needs its claim for its last writes, but only for
		// runner.SessionCancelBound after the cancel.
		cancel := runner.SessionCancel{
			Requested: op.CancelRequested, At: codec.RunnerTime(op.CancelRequestedAtMs),
		}

		err = runner.CheckSessionRenew(cancel, codec.RunnerTime(dbNow))
		if err != nil {
			return fmt.Errorf("renew session claim: %w", err)
		}

		expires := dbNow + d.Milliseconds()

		err = q.SetRunnerClaimExpiry(ctx, db.SetRunnerClaimExpiryParams{
			ID: string(c.Operation), Token: c.Token, ExpiresAtMs: pgtype.Int8{Int64: expires, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("move claim expiry: %w", err)
		}

		out = c
		out.ExpiresAt = codec.RunnerTime(expires)

		return nil
	})
	if err != nil {
		return durable.Claim{}, err
	}

	return out, nil
}

// renewState checks the renewal of the claim c at now. It returns
// true when the claim must be released, and any other refusal as an error.
func renewState(ctx context.Context, q *db.Queries, c durable.Claim, now time.Time) (bool, error) {
	_, live, err := lockClaim(ctx, q, c)
	if err != nil {
		return false, err
	}

	if !live {
		return false, runner.ErrClaimLost
	}

	claimed, err := q.GetRunnerClaim(ctx, db.GetRunnerClaimParams{
		OperationID: string(c.Operation), Token: c.Token,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("%w: the claim has no record", runner.ErrClaimLost)
	}

	if err != nil {
		return false, fmt.Errorf("select claim time: %w", err)
	}

	sessions, err := q.CountRunnerSessionsOfClaim(ctx, db.CountRunnerSessionsOfClaimParams{
		OperationID: string(c.Operation), Token: c.Token, Kind: string(runner.SessionKindLauncher),
	})
	if err != nil {
		return false, fmt.Errorf("count sessions: %w", err)
	}

	checkErr := runner.CheckRunnerRenew(codec.RunnerTime(claimed.ClaimedAtMs), sessions > 0, now)
	if checkErr != nil && !errors.Is(checkErr, runner.ErrClaimLost) {
		return false, checkErr
	}

	return checkErr != nil, nil
}

// Session implements runner.SessionStore.
func (r *Runners) Session(ctx context.Context, id string) (runner.Session, error) {
	var row db.GetRunnerSessionRow

	// One snapshot, so the session and its claim come from one state.
	err := r.store.inSnapshotTx(ctx, func(q *db.Queries) error {
		var err error

		row, err = q.GetRunnerSession(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return runner.ErrNotFound
		}

		if err != nil {
			return fmt.Errorf("select job session: %w", err)
		}

		if row.RunnerRetiredAtMs != 0 {
			return runner.ErrRetired
		}

		c := durable.Claim{
			Operation: durable.ID(row.OperationID),
			Owner:     row.RunnerID,
			Token:     row.Token,
			ExpiresAt: time.Time{},
		}

		live, err := liveClaim(ctx, q, c)
		if err != nil {
			return err
		}

		if !live {
			return runner.ErrClaimLost
		}

		return nil
	})
	if err != nil {
		return runner.Session{}, err
	}

	return jobSessionOf(&row)
}

// endedClaim returns the claim of the proxy session row, when the claim ended its
// operation and no later claim replaced it.
func endedClaim(ctx context.Context, q *db.Queries, row *db.GetRunnerSessionRow) (db.GetRunnerClaimRow, error) {
	var none db.GetRunnerClaimRow

	if row.Kind != string(runner.SessionKindProxy) {
		return none, runner.ErrClaimLost
	}

	if row.RunnerRetiredAtMs != 0 {
		return none, runner.ErrRetired
	}

	op, err := q.GetDurableOperation(ctx, row.OperationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return none, runner.ErrClaimLost
	}

	if err != nil {
		return none, fmt.Errorf("select durable operation: %w", err)
	}

	if !durable.State(op.State).Terminal() || op.ClaimToken != row.Token {
		return none, runner.ErrClaimLost
	}

	claim, err := q.GetRunnerClaim(ctx, db.GetRunnerClaimParams{OperationID: row.OperationID, Token: row.Token})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, runner.ErrClaimLost
	}

	if err != nil {
		return none, fmt.Errorf("select claim: %w", err)
	}

	return claim, nil
}

// LateProxySession implements runner.SessionStore.
func (r *Runners) LateProxySession(ctx context.Context, id string) (runner.LateSession, error) {
	var (
		row   db.GetRunnerSessionRow
		claim db.GetRunnerClaimRow
	)

	// One snapshot, so the session and its operation come from one state.
	err := r.store.inSnapshotTx(ctx, func(q *db.Queries) error {
		var err error

		row, err = q.GetRunnerSession(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return runner.ErrNotFound
		}

		if err != nil {
			return fmt.Errorf("select job session: %w", err)
		}

		claim, err = endedClaim(ctx, q, &row)

		return err
	})
	if err != nil {
		return runner.LateSession{}, err
	}

	sess, err := jobSessionOf(&row)
	if err != nil {
		return runner.LateSession{}, err
	}

	return runner.LateSession{Session: sess, Job: claim.JobID, Phase: int(claim.Phase)}, nil
}

// jobSessionOf maps the row of a job session.
func jobSessionOf(row *db.GetRunnerSessionRow) (runner.Session, error) {
	stepUser, hasStep, err := codec.StepUserFromColumns(codec.StepUserColumns{
		UID: row.StepUid.Int64, GID: row.StepGid.Int64, HasUID: row.StepUid.Valid, HasGID: row.StepGid.Valid,
	})
	if err != nil {
		return runner.Session{}, err
	}

	out := runner.Session{
		ID: row.ID, Kind: runner.SessionKind(row.Kind), Operation: row.OperationID, Token: row.Token,
		Runner:    row.RunnerID,
		Key:       runner.Key{Public: row.KeyPublic, CreatedAt: codec.RunnerTime(row.KeyCreatedAtMs)},
		CreatedAt: codec.RunnerTime(row.CreatedAtMs),
		StepUser:  nil,
	}

	if hasStep {
		out.StepUser = &stepUser
	}

	return out, nil
}

// EndedSession implements runner.SessionStore.
func (r *Runners) EndedSession(ctx context.Context, id string) (runner.EndedSession, error) {
	var out runner.EndedSession

	// One snapshot, so the session and its claim come from one state.
	err := r.store.inSnapshotTx(ctx, func(q *db.Queries) error {
		row, err := q.GetRunnerSession(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return runner.ErrNotFound
		}

		if err != nil {
			return fmt.Errorf("select ended job session: %w", err)
		}

		if row.RunnerRetiredAtMs != 0 {
			return runner.ErrRetired
		}

		c := durable.Claim{
			Operation: durable.ID(row.OperationID), Owner: row.RunnerID, Token: row.Token, ExpiresAt: time.Time{},
		}

		live, err := liveClaim(ctx, q, c)
		if err != nil {
			return err
		}

		if live {
			return runner.ErrNotFound
		}

		claimed, err := q.GetRunnerClaim(ctx, db.GetRunnerClaimParams{OperationID: row.OperationID, Token: row.Token})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("select ended claim: %w", err)
		}

		out = runner.EndedSession{
			ID: row.ID, Kind: runner.SessionKind(row.Kind),
			Key:   runner.Key{Public: row.KeyPublic, CreatedAt: codec.RunnerTime(row.KeyCreatedAtMs)},
			Claim: c, Job: claimed.JobID,
		}

		return nil
	})
	if err != nil {
		return runner.EndedSession{}, err
	}

	return out, nil
}

// UseNonce implements runner.SessionStore.
func (r *Runners) UseNonce(ctx context.Context, subject, nonce string, expires time.Time) error {
	return r.UseNonceIf(
		ctx,
		runner.Proof{Subject: subject, Nonce: nonce, At: time.Time{}, Signature: nil},
		expires,
		nil,
	)
}

// UseNonceIf implements runner.ConditionalNonceStore. A refusal rolls back the
// insert of the nonce and the delete.
func (r *Runners) UseNonceIf(ctx context.Context, p runner.Proof, expires time.Time, allow func() bool) error {
	return r.store.inTx(ctx, func(q *db.Queries) error {
		now, err := q.UseRunnerNonce(ctx, db.UseRunnerNonceParams{
			Subject: p.Subject, Nonce: p.Nonce, ExpiresAtMs: expires.UnixMilli(),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return runner.ErrReplay
		}

		if err != nil {
			return fmt.Errorf("keep nonce: %w", err)
		}

		// The delete of another transaction can have removed this nonce before
		// the insert. That delete used an earlier time of the same clock, so
		// the expiry passed at now too, and this check refuses the proof.
		if expires.UnixMilli() < now {
			return runner.ErrProofStale
		}

		if err = q.DeleteExpiredRunnerNonces(ctx, now); err != nil {
			return fmt.Errorf("delete expired nonces: %w", err)
		}
		if allow != nil && !allow() {
			return runner.ErrLimit
		}

		return nil
	})
}

// storeNow returns the time of the database clock in Unix milliseconds.
func storeNow(ctx context.Context, q *db.Queries) (int64, error) {
	now, err := q.DatabaseNowMs(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the database clock: %w", err)
	}

	return now, nil
}

// validRunnerEntries returns audit.ErrInvalidEntry when an entry of e fails
// validation or names another namespace than fence.
func validRunnerEntries(fence namespace.Fence, e []audit.Entry) error {
	for i := range e {
		if err := e[i].Validate(); err != nil {
			return fmt.Errorf("audit entry: %w", err)
		}

		if e[i].Namespace != fence.Namespace {
			return fmt.Errorf("%w: entry names %q, fence names %q",
				audit.ErrInvalidEntry, e[i].Namespace, fence.Namespace)
		}
	}

	return nil
}

// finishRetired runs after a no-op rolled back the provisional journal entry.
// Defense in depth: it checks the fence, membership and retirement again in the
// transaction that stores the answer. It does not rely on the checks of the
// handler and of the first transaction, because a restore or a failover between
// the transactions can change all three.
func (r *Runners) finishRetired(ctx context.Context, fence namespace.Fence, id string) error {
	if _, ok := idempotency.CompletionFrom(ctx); !ok {
		return nil
	}
	return r.store.inControlFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		nsID, err := q.GetNamespaceID(ctx, fence.Namespace.String())
		if err != nil {
			return fmt.Errorf("select namespace ID: %w", err)
		}
		rn, err := loadRunnerOf(ctx, q, id, nsID)
		if err != nil {
			return err
		}
		if rn.RetiredAt.IsZero() {
			return idempotency.ErrLost
		}
		return finishCompletion(ctx, q, nil)
	})
}

// finishRevokedToken runs after a revoke of a revoked token rolled back.
// Defense in depth: it checks the fence, the namespace of the token and the
// revocation again in the transaction that stores the answer. It does not rely
// on the checks of the handler and of the first transaction, because a restore
// or a failover between the transactions can change all three.
func (r *Runners) finishRevokedToken(ctx context.Context, fence namespace.Fence, id string) error {
	if _, ok := idempotency.CompletionFrom(ctx); !ok {
		return nil
	}

	return r.store.inControlFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		nsID, err := q.GetNamespaceID(ctx, fence.Namespace.String())
		if err != nil {
			return fmt.Errorf("select namespace ID: %w", err)
		}

		row, err := q.GetRunnerJoinToken(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.NamespaceID != nsID) {
			return runner.ErrNotFound
		}

		if err != nil {
			return fmt.Errorf("select join token: %w", err)
		}

		t := codec.JoinTokenFromRow(codec.RunnerJoinTokenRow(row))
		if t.RevokedAt.IsZero() {
			return idempotency.ErrLost
		}

		return finishCompletion(ctx, q, nil)
	})
}

// finishRunnerResult returns the last step of a write that makes *stored: it
// appends the audit entries and then stores the answer that the Completion of
// the request builds from *stored. The write sets *stored before this step.
func finishRunnerResult[T any](stored *T) func(context.Context, auditlock.Tx, []audit.Entry) error {
	return func(ctx context.Context, locked auditlock.Tx, e []audit.Entry) error {
		if err := appendRunnerAudit(ctx, locked, e); err != nil {
			return err
		}

		return finishCompletion(ctx, locked.Queries(), *stored)
	}
}

// finishRunnerControl stores the empty answer after the audit append.
func finishRunnerControl(ctx context.Context, locked auditlock.Tx, e []audit.Entry) error {
	q := locked.Queries()

	if err := appendRunnerAudit(ctx, locked, e); err != nil {
		return err
	}
	return finishCompletion(ctx, q, nil)
}

// inRevokingRunnerTx is inRunnerTx on the control path, for a revocation: no
// installation state check, and rev is journaled in maintenance mode. The
// journal row comes from the first entry of e.
func (r *Runners) inRevokingRunnerTx(
	ctx context.Context, fence namespace.Fence, e []audit.Entry, rev revocation,
	fn func(q *db.Queries, nsID string) error,
) error {
	if err := validRunnerEntries(fence, e); err != nil {
		return err
	}

	return openTx(ctx, r.store.inControlTx, func(open auditlock.Open) error {
		q := open.Queries()

		if err := journalRevocation(ctx, q, rev, e[0]); err != nil {
			return err
		}

		locked, err := auditlock.Fence(ctx, open, fence)
		if err != nil {
			return err
		}

		nsID, err := q.GetNamespaceID(ctx, fence.Namespace.String())
		if err != nil {
			return fmt.Errorf("select namespace ID: %w", err)
		}

		if fnErr := fn(q, nsID); fnErr != nil {
			return fnErr
		}

		return finishRunnerControl(ctx, locked, e)
	})
}

// inRunnerTx runs fn in a transaction that checks fence and then appends the
// audit entries e, so an error changes nothing.
func (r *Runners) inRunnerTx(
	ctx context.Context, fence namespace.Fence, e []audit.Entry, fn func(q *db.Queries, nsID string) error,
) error {
	return r.inRunnerWrite(ctx, fence, e, appendRunnerAudit, fn)
}

// inRunnerWrite is inRunnerTx with the last step of the transaction as finish,
// which appends the entries e.
func (r *Runners) inRunnerWrite(ctx context.Context, fence namespace.Fence, e []audit.Entry,
	finish func(context.Context, auditlock.Tx, []audit.Entry) error, fn func(q *db.Queries, nsID string) error,
) error {
	if err := validRunnerEntries(fence, e); err != nil {
		return err
	}

	return r.store.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		nsID, err := q.GetNamespaceID(ctx, fence.Namespace.String())
		if err != nil {
			return fmt.Errorf("select namespace ID: %w", err)
		}

		if fnErr := fn(q, nsID); fnErr != nil {
			return fnErr
		}

		return finish(ctx, locked, e)
	})
}
