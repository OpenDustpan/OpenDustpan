package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/generationstore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

var (
	_ session.Store       = (*Store)(nil)
	_ session.AlertStore  = (*Store)(nil)
	_ session.PolicyStore = (*Store)(nil)
)

// CreateSession implements session.Store.
func (s *Store) CreateSession(
	ctx context.Context, ss session.Session, d session.Digest, e audit.Entry,
) (session.Session, error) {
	if err := ss.Validate(); err != nil {
		return session.Session{}, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.storeSession(ctx, e, func(q *db.Queries) (session.Session, error) {
		return insertSession(ctx, q, ss, d)
	})
}

// CreateSessionWithAlert implements session.AlertStore. The session, the
// entry and the notification commit together, or none does.
func (s *Store) CreateSessionWithAlert(
	ctx context.Context, ss session.Session, d session.Digest, e audit.Entry, n notify.Notification,
) (session.Session, error) {
	if err := ss.Validate(); err != nil {
		return session.Session{}, err
	}

	if err := n.Validate(); err != nil {
		return session.Session{}, fmt.Errorf("alert of a session: %w", err)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.storeSession(ctx, e, func(q *db.Queries) (session.Session, error) {
		stored, err := insertSession(ctx, q, ss, d)
		if err != nil {
			return session.Session{}, err
		}

		return stored, appendNotifications(ctx, q, notify.ServerScope(), []notify.Notification{n})
	})
}

// CheckStoredProvider implements session.ProviderSessionStore.
func (s *Store) CheckStoredProvider(ctx context.Context, used *session.ProviderConfig) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return checkStoredProvider(ctx, s.queries, used)
}

// CreateProviderSession implements session.ProviderSessionStore.
func (s *Store) CreateProviderSession(
	ctx context.Context, ss session.Session, used *session.ProviderConfig, d session.Digest, e audit.Entry,
) (session.Session, error) {
	if err := ss.Validate(); err != nil {
		return session.Session{}, err
	}

	// Defense in depth: the sign-in service sets both from one provider. This check
	// stays so that a check of one provider never starts a session of another one.
	if used == nil || used.ID != ss.Provider {
		return session.Session{}, fmt.Errorf(
			"%w: a session of %q with a check of another provider",
			session.ErrInvalidProvider,
			ss.Provider,
		)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.storeSession(ctx, e, func(q *db.Queries) (session.Session, error) {
		if err := checkStoredProvider(ctx, q, used); err != nil {
			return session.Session{}, err
		}

		return insertSession(ctx, q, ss, d)
	})
}

// storeSession runs create and the append of the entry e in one transaction, and
// returns the session that create stored.
func (s *Store) storeSession(
	ctx context.Context, e audit.Entry, create func(q *db.Queries) (session.Session, error),
) (session.Session, error) {
	var stored session.Session

	err := s.inAuditedTxThen(ctx, &e, func(q *db.Queries) error {
		if err := signinpath.CheckRequestKey(ctx, sessionKeyTx{q: q}.RetiredAt); err != nil {
			return err
		}
		var err error

		stored, err = create(q)

		return err
	}, func(q *db.Queries) error {
		// A keyed sign-in keeps only the session ID. Losing the reservation
		// rolls back the session, its audit entry and the last sign-in time.
		return finishCompletion(ctx, q, stored.ID)
	})
	if err != nil {
		return session.Session{}, err
	}

	return stored, nil
}

// checkStoredProvider compares used with the stored provider and its record. It
// returns ErrProviderNotFound when the provider is gone, and else the errors of
// session.ProviderConfig.CheckCurrent.
func checkStoredProvider(ctx context.Context, q *db.Queries, used *session.ProviderConfig) error {
	if used == nil {
		return fmt.Errorf("%w: a sign-in with no stored provider", session.ErrInvalidProvider)
	}

	row, err := q.GetSignInProviderState(ctx, used.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", session.ErrProviderNotFound, used.ID)
	}

	if err != nil {
		return fmt.Errorf("select sign-in provider: %w", err)
	}

	return used.CheckCurrent(row.Binding, row.Version, row.Enabled != 0)
}

// insertSession inserts ss with the digest d and sets the last sign-in of
// its principal, in the transaction of q. It returns the session that it stored: ss
// with the session generation of its principal.
func insertSession(ctx context.Context, q *db.Queries, ss session.Session, d session.Digest) (session.Session, error) {
	gen, err := generationstore.ToRow(ss.Generation)
	if err != nil {
		return session.Session{}, err
	}

	stored, err := q.CreateSession(ctx, db.CreateSessionParams{
		ID:           ss.ID,
		Digest:       d.String(),
		Provider:     ss.Provider,
		CreatedAtMs:  codec.Millis(ss.CreatedAt),
		AuthTimeMs:   codec.Millis(ss.AuthTime),
		SignInReason: ss.SignInReason,
		SourceIp:     ss.SourceIP,
		UserAgent:    ss.UserAgent,
		PrincipalID:  ss.PrincipalID,
		Generation:   gen,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return session.Session{}, refusedSession(ctx, q, ss.PrincipalID, gen)
	}

	if err != nil {
		return session.Session{}, fmt.Errorf("insert session: %w", err)
	}

	ss.Generation, err = generationstore.FromRow(stored)
	if err != nil {
		return session.Session{}, err
	}

	last := db.SetLastSignInParams{AtMs: codec.Millis(ss.CreatedAt), ID: ss.PrincipalID}
	if err := q.SetLastSignIn(ctx, last); err != nil {
		return session.Session{}, fmt.Errorf("set last sign-in: %w", err)
	}

	return ss, nil
}

// refusedSession names why the insert of a session of the principal id, with
// the session generation gen that the sign-in read (0 for none),
// inserted nothing: the principal, a changed generation, or a taken ID or
// digest.
func refusedSession(ctx context.Context, q *db.Queries, id string, gen int64) error {
	p, err := q.GetSessionPrincipal(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return session.ErrPrincipalNotFound
	}

	if err != nil {
		return fmt.Errorf("select principal: %w", err)
	}

	switch {
	case p.Kind != string(principal.KindPerson):
		return fmt.Errorf("%w: the principal is a %s", session.ErrPrincipalNotFound, p.Kind)
	case p.DisabledAtMs.Valid:
		return session.ErrPrincipalDisabled
	case gen != 0 && p.Generation != gen:
		return session.ErrGenerationChanged
	default:
		return session.ErrAlreadyExists
	}
}

// GetSession implements session.Store.
func (s *Store) GetSession(ctx context.Context, id string) (session.Session, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.GetSession(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return session.Session{}, session.ErrNotFound
	}

	if err != nil {
		return session.Session{}, fmt.Errorf("select session: %w", err)
	}

	return sessionOfRow(row), nil
}

// sessionOfRow maps the generated session row to the session.
func sessionOfRow(row db.GetSessionRow) session.Session {
	return session.Session{
		CreatedAt:    codec.FromMillis(row.CreatedAtMs),
		LastSeenAt:   codec.FromMillis(row.LastSeenAtMs),
		AuthTime:     codec.FromMillis(row.AuthTimeMs),
		EndedAt:      codec.FromOptionalMillis(row.EndedAtMs.Int64),
		ID:           row.ID,
		PrincipalID:  row.PrincipalID,
		Provider:     row.Provider,
		EndReason:    session.EndReason(row.EndReason),
		SignInReason: row.SignInReason,
		SourceIP:     row.SourceIp,
		UserAgent:    row.UserAgent,
		Generation:   generationstore.OfSession(row.Generation),
	}
}

// GetSessionByDigest implements session.Store.
func (s *Store) GetSessionByDigest(ctx context.Context, d session.Digest) (session.Match, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.GetSessionByDigest(ctx, d.String())
	if errors.Is(err, sql.ErrNoRows) {
		return session.Match{}, session.ErrNotFound
	}

	if err != nil {
		return session.Match{}, fmt.Errorf("select session by digest: %w", err)
	}

	stored, err := session.ParseDigest(row.Digest)
	if err != nil {
		return session.Match{}, fmt.Errorf("session %q: stored digest: %w", row.ID, err)
	}

	ownerGeneration, err := generationstore.FromRow(row.PrincipalGeneration)
	if err != nil {
		return session.Match{}, err
	}

	return session.Match{
		Session: session.Session{
			CreatedAt:    codec.FromMillis(row.CreatedAtMs),
			LastSeenAt:   codec.FromMillis(row.LastSeenAtMs),
			AuthTime:     codec.FromMillis(row.AuthTimeMs),
			EndedAt:      codec.FromOptionalMillis(row.EndedAtMs.Int64),
			ID:           row.ID,
			PrincipalID:  row.PrincipalID,
			Provider:     row.Provider,
			EndReason:    session.EndReason(row.EndReason),
			SignInReason: row.SignInReason,
			SourceIP:     row.SourceIp,
			UserAgent:    row.UserAgent,
			Generation:   generationstore.OfSession(row.Generation),
		},
		Owner: session.Owner{
			ActiveAt:    codec.FromMillis(row.PrincipalActiveAtMs),
			DisabledAt:  codec.FromOptionalMillis(row.PrincipalDisabledAtMs.Int64),
			ID:          row.PrincipalID,
			Subject:     row.Subject,
			DisplayName: row.DisplayName,
			Kind:        principal.Kind(row.PrincipalKind),
			BreakGlass:  row.PrincipalBreakGlass,
		},
		Digest: stored,
		Policy: codec.FromSessionPolicyRow(codec.SessionPolicyRow{
			IdleMs: row.PolicyIdleMs, MaxLengthMs: row.PolicyMaxLengthMs, UpdatedAtMs: row.PolicyUpdatedAtMs,
			TokenFreshnessMs: row.PolicyTokenFreshnessMs.Int64, TokenFreshnessSet: row.PolicyTokenFreshnessMs.Valid,
		}),
		Accounts:   codec.FromSessionAccountsRow(row.AccountsInactivityMs, row.AccountsDisable),
		Generation: ownerGeneration,
		// The session service sets it after it wrote the entry of the request.
		RequestRecorded: false,
	}, nil
}

// TouchSession implements session.Store.
func (s *Store) TouchSession(
	ctx context.Context, id string, at time.Time, every time.Duration, l session.Limits,
) error {
	bounds := l.ActiveAfter(at)

	s.mu.RLock()
	defer s.mu.RUnlock()

	err := s.inTx(ctx, func(q *db.Queries) error {
		return q.TouchSession(ctx, db.TouchSessionParams{
			AtMs: codec.Millis(at), ID: id, BeforeMs: codec.Millis(at.Add(-every)),
			SeenAfterMs: boundMillis(bounds.LastSeen), CreatedAfterMs: boundMillis(bounds.Created),
		})
	})
	if err != nil {
		return fmt.Errorf("touch session: %w", err)
	}

	return nil
}

// EndSession implements session.Store. It only reduces access, so it runs in
// maintenance mode and the maintenance journal records it.
func (s *Store) EndSession(ctx context.Context, id string, reason session.EndReason, e audit.Entry) error {
	if err := session.ValidEndReason(reason); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	rev := revocation{kind: maintenance.RevokedSession, target: id, endReason: string(reason)}

	return s.inRevokingTx(ctx, e, rev, func(q *db.Queries) error {
		n, err := q.EndSession(ctx, db.EndSessionParams{AtMs: codec.Millis(e.At), EndReason: string(reason), ID: id})
		if err != nil {
			return fmt.Errorf("end session: %w", err)
		}

		if n == 1 {
			return nil
		}

		count, err := q.CountSession(ctx, id)
		if err != nil {
			return fmt.Errorf("select session: %w", err)
		}

		if count == 0 {
			return session.ErrNotFound
		}

		return session.ErrEnded
	})
}

// RenewSession implements session.Store.
func (s *Store) RenewSession(
	ctx context.Context, sess session.Session, generation uint64, d session.Digest, e audit.Entry,
) error {
	// Defense in depth: the service validates the renewal too. This check does
	// not rely on it.
	if err := sess.ValidateRenewal(generation); err != nil {
		return err
	}

	gen, err := generationstore.ToRow(generation)
	if err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		n, err := q.RenewSession(ctx, db.RenewSessionParams{
			Digest: d.String(), Generation: gen, ID: sess.ID, PrincipalID: sess.PrincipalID,
		})
		if err != nil {
			return fmt.Errorf("renew session: %w", err)
		}

		if n != 1 {
			return refusedRenewal(ctx, q, sess, generation, gen)
		}

		return nil
	})
}

// refusedRenewal names why the renewal of sess at generation gen
// changed nothing.
func refusedRenewal(ctx context.Context, q *db.Queries, sess session.Session, generation uint64, gen int64) error {
	row, err := q.GetSession(ctx, sess.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return session.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("select session: %w", err)
	}

	switch old := sessionOfRow(row); {
	case old.PrincipalID != sess.PrincipalID:
		return session.ErrNotFound
	case !old.EndedAt.IsZero():
		return session.ErrEnded
	case old.Generation >= generation:
		return session.ErrGenerationChanged
	default:
		return refusedSession(ctx, q, sess.PrincipalID, gen)
	}
}

// GetSessionPolicy implements session.PolicyStore.
func (s *Store) GetSessionPolicy(ctx context.Context) (session.Policy, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.GetSessionPolicy(ctx)
	if err != nil {
		return session.Policy{}, fmt.Errorf("select session policy: %w", err)
	}

	return sessionPolicyOf(row), nil
}

// UpdateSessionPolicy implements session.PolicyStore. The write lock of the
// transaction orders it with every other change of @server.
func (s *Store) UpdateSessionPolicy(ctx context.Context, update session.PolicyUpdate) (session.Policy, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return updateServerSetting(ctx, s, func(q *db.Queries) (session.Policy, error) {
		row, err := q.GetSessionPolicy(ctx)
		if err != nil {
			return session.Policy{}, fmt.Errorf("select session policy: %w", err)
		}

		return sessionPolicyOf(row), nil
	}, update, func(q *db.Queries, p session.Policy) error {
		return setSessionPolicy(ctx, q, p)
	})
}

// sessionPolicyOf maps the generated policy row to the policy.
func sessionPolicyOf(row db.GetSessionPolicyRow) session.Policy {
	return codec.FromSessionPolicyRow(codec.SessionPolicyRow{
		IdleMs: row.IdleMs, MaxLengthMs: row.MaxLengthMs, UpdatedAtMs: row.UpdatedAtMs,
		TokenFreshnessMs: row.TokenFreshnessMs.Int64, TokenFreshnessSet: row.TokenFreshnessMs.Valid,
	})
}

// setSessionPolicy writes p in the transaction of q.
func setSessionPolicy(ctx context.Context, q *db.Queries, p session.Policy) error {
	row := codec.ToSessionPolicyRow(p)

	n, err := q.SetSessionPolicy(ctx, db.SetSessionPolicyParams{
		IdleMs: row.IdleMs, MaxLengthMs: row.MaxLengthMs, UpdatedAtMs: row.UpdatedAtMs,
		TokenFreshnessMs: sql.NullInt64{Int64: row.TokenFreshnessMs, Valid: row.TokenFreshnessSet},
	})
	if err != nil {
		return fmt.Errorf("update session policy: %w", err)
	}

	if n != 1 {
		return errNoSessionPolicyRow
	}

	return nil
}

// errNoSessionPolicyRow reports a database without the seeded session
// policy row.
var errNoSessionPolicyRow = errors.New("session policy row is missing")

// boundMillis returns t in Unix milliseconds, or the lowest value for the
// zero time: a bound that every stored time passes.
func boundMillis(t time.Time) int64 {
	if t.IsZero() {
		return math.MinInt64
	}

	return codec.Millis(t)
}

// BindProvider implements session.ProviderStore. The insert keeps an
// earlier record, so the read answers the issuer of the first start. The
// check of a lost record runs in the transaction of the insert.
func (s *Store) BindProvider(ctx context.Context, id, issuer string, at time.Time) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// A recorded provider needs no write, so a start in maintenance mode, which
	// refuses writes, still finds the issuer of its first binding.
	recorded, err := s.queries.GetOIDCProviderIssuer(ctx, id)
	if err == nil {
		// Defense in depth: the transaction of the first record refuses the
		// directory of a stored provider too. This check stays for a stored provider
		// that came after the record, and it does not rely on that transaction.
		freeErr := bindingFree(ctx, s.queries, id, issuer)
		if freeErr != nil {
			return "", freeErr
		}

		return recorded, nil
	}

	// Any error other than a missing record is a failed read, not a miss: the
	// write path must not hide it.
	if !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("select sign-in provider: %w", err)
	}

	err = s.inTx(ctx, func(q *db.Queries) error {
		return insertBinding(ctx, q, id, issuer, at)
	})
	if err != nil {
		return "", err
	}

	recorded, err = s.queries.GetOIDCProviderIssuer(ctx, id)
	if err != nil {
		return "", fmt.Errorf("select sign-in provider: %w", err)
	}

	return recorded, nil
}
