package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

var _ accesstoken.Store = (*Store)(nil)

// CreateToken implements accesstoken.Store. When ctx carries an idempotency
// completion, the transaction also stores its answer for t.
func (s *Store) CreateToken(
	ctx context.Context, t accesstoken.Token, d accesstoken.Digest, e audit.Entry, check accesstoken.IssueCheck,
) error {
	// Defense in depth: require the check even if a caller bypasses the token service.
	if check == nil {
		return accesstoken.ErrInvalid
	}
	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		if err := check(ctx, grantReads{q: q}); err != nil {
			return err
		}
		if err := insertToken(ctx, q, t, d); err != nil {
			return err
		}

		return finishCompletion(ctx, q, t)
	})
}

// insertToken inserts t in the transaction of q. The statement also checks the
// kind of the principal, so a token request that started before a
// classification gives no token after it.
func insertToken(ctx context.Context, q *db.Queries, t accesstoken.Token, d accesstoken.Digest) error {
	// Defense in depth: the token service issues only known kinds. This check
	// stays so that no other caller of the store, and no row of another
	// version, writes a kind that the read path refuses.
	if !t.Kind.Valid() {
		return fmt.Errorf("insert access token %q: %w: %q", t.ID, accesstoken.ErrUnknownKind, string(t.Kind))
	}

	n, err := q.CreateAccessToken(ctx, db.CreateAccessTokenParams{
		ID:          t.ID,
		Name:        t.Name,
		Kind:        string(t.Kind),
		Digest:      d.String(),
		CreatedAtMs: codec.Millis(t.CreatedAt),
		ExpiresAtMs: codec.Millis(t.ExpiresAt),
		CreatedBy:   t.CreatedBy,
		MakerID:     t.MakerID,
		IpAllowlist: t.IPAllowlist().Encode(),
		PrincipalID: t.PrincipalID,
	})
	if err != nil {
		return fmt.Errorf("insert access token: %w", err)
	}

	if n == 1 {
		return nil
	}

	return refusedInsert(ctx, q, t)
}

// refusedInsert returns why the statement that inserts t wrote no row.
func refusedInsert(ctx context.Context, q *db.Queries, t accesstoken.Token) error {
	owner, err := q.GetTokenOwner(ctx, t.PrincipalID)

	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return accesstoken.ErrPrincipalNotFound
	case err != nil:
		return fmt.Errorf("select principal: %w", err)
	case owner.External != 0:
		return accesstoken.ErrExternalOwner
	case (principal.Kind(owner.Kind) == principal.KindPerson) != (t.Kind == accesstoken.KindPersonal):
		return fmt.Errorf(
			"%w: a principal of the kind %q gets no %s token", accesstoken.ErrWrongKind, owner.Kind, t.Kind,
		)
	default:
		return accesstoken.ErrAlreadyExists
	}
}

// OwnerIsExternal implements accesstoken.Store.
func (s *Store) OwnerIsExternal(ctx context.Context, principalID string) (bool, error) {
	owner, err := s.queries.GetTokenOwner(ctx, principalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, accesstoken.ErrPrincipalNotFound
	}

	if err != nil {
		return false, fmt.Errorf("select principal: %w", err)
	}

	return owner.External != 0, nil
}

// GetToken implements accesstoken.Store.
func (s *Store) GetToken(ctx context.Context, id string) (accesstoken.Token, error) {
	row, err := s.queries.GetAccessToken(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return accesstoken.Token{}, accesstoken.ErrNotFound
	}

	if err != nil {
		return accesstoken.Token{}, fmt.Errorf("select access token: %w", err)
	}

	t, err := codec.FromAccessTokenRow(tokenRow(db.ListAccessTokensRow(row)))
	if err != nil {
		return accesstoken.Token{}, fmt.Errorf("decode access token: %w", err)
	}

	return t, nil
}

// GetTokenByDigest implements accesstoken.Store.
func (s *Store) GetTokenByDigest(ctx context.Context, d accesstoken.Digest) (accesstoken.Match, error) {
	row, err := s.queries.GetAccessTokenByDigest(ctx, d.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return accesstoken.Match{}, accesstoken.ErrNotFound
	}

	if err != nil {
		return accesstoken.Match{}, fmt.Errorf("select access token by digest: %w", err)
	}

	stored, err := accesstoken.ParseDigest(row.Digest)
	if err != nil {
		return accesstoken.Match{}, fmt.Errorf("access token %q: stored digest: %w", row.ID, err)
	}

	tok, err := codec.FromAccessTokenRow(tokenRow(db.ListAccessTokensRow{
		ID: row.ID, PrincipalID: row.PrincipalID, Name: row.Name, Kind: row.Kind,
		CreatedAtMs: row.CreatedAtMs, ExpiresAtMs: row.ExpiresAtMs, LastUsedAtMs: row.LastUsedAtMs,
		RevokedAtMs: row.RevokedAtMs, ReplacedBy: row.ReplacedBy, CreatedBy: row.CreatedBy, MakerID: row.MakerID,
		DisabledAtMs: row.DisabledAtMs, IpAllowlist: row.IpAllowlist,
	}))

	var badList *accesstoken.IPAllowlistError
	if err != nil && !errors.As(err, &badList) {
		return accesstoken.Match{}, fmt.Errorf("decode access token: %w", err)
	}

	m := accesstoken.Match{
		Token: tok,
		Owner: codec.FromAccessTokenOwnerRow(codec.AccessTokenOwnerRow{
			ID: row.PrincipalID, Subject: row.Subject, DisplayName: row.DisplayName, Kind: row.PrincipalKind,
			DisabledAtMs: row.PrincipalDisabledAtMs.Int64, ActiveAtMs: row.PrincipalActiveAtMs,
			BreakGlass: row.PrincipalBreakGlass, External: row.PrincipalExternal != 0,
		}),
		Digest: stored,
		Policy: policyOf(db.GetAccessTokenPolicyRow{
			MaxLifetimeMs: row.PolicyMaxLifetimeMs, InactivityMs: row.PolicyInactivityMs,
			DisableTokens: row.PolicyDisableTokens, DisableAccounts: row.PolicyDisableAccounts,
			DisableBreakGlass: row.PolicyDisableBreakGlass, UpdatedAtMs: row.PolicyUpdatedAtMs,
			ExchangeLifetimeMs: row.PolicyExchangeLifetimeMs,
		}),
	}

	if row.PrincipalDeletedAtMs.Valid {
		return m, accesstoken.ErrOwnerDeleted
	}

	if err != nil {
		return m, fmt.Errorf("decode access token: %w", err)
	}

	return m, nil
}

// ListTokens implements accesstoken.Store. It reads the page and the total
// in one REPEATABLE READ snapshot.
func (s *Store) ListTokens(ctx context.Context, tq accesstoken.Query) ([]accesstoken.Token, int64, error) {
	cols := codec.ToAccessTokenListQuery(tq)

	var (
		out   []accesstoken.Token
		total int64
	)

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		var (
			skipped int64
			err     error
		)

		out, skipped, err = s.readTokenPage(ctx, q, cols, tq.Limit)
		if err != nil {
			return err
		}

		total, err = q.CountAccessTokens(ctx, db.CountAccessTokensParams{
			PrincipalID: cols.PrincipalID, Status: cols.Status, AtMs: cols.AtMs, SoonMs: cols.SoonMs,
		})
		if err != nil {
			return fmt.Errorf("count access tokens: %w", err)
		}

		// The count holds the skipped rows of this page. Rows of an unknown
		// kind on other pages stay in it until their page is read.
		total -= skipped

		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	return out, total, nil
}

// readTokenPage reads up to limit rows of a known kind, newest first. A row
// of an unknown kind is skipped. When a batch holds one, the read goes on
// after the last row that it READ, not after the last row that it returned.
// So a skipped row never ends the pages early and a live token never drops
// out of the list.
func (s *Store) readTokenPage(
	ctx context.Context,
	q *db.Queries,
	cols codec.AccessTokenListQuery,
	limit int,
) ([]accesstoken.Token, int64, error) {
	out := make([]accesstoken.Token, 0, limit)

	var skipped int64

	params := db.ListAccessTokensParams{
		PrincipalID: cols.PrincipalID,
		Status:      cols.Status,
		AtMs:        cols.AtMs,
		SoonMs:      cols.SoonMs,
		HasAfter:    cols.HasAfter,
		AfterMs:     cols.AfterMs,
		AfterID:     cols.AfterID,
		RowLimit:    0,
	}

	for len(out) < limit {
		want := limit - len(out)
		params.RowLimit = rowLimit(want)

		rows, err := q.ListAccessTokens(ctx, params)
		if err != nil {
			return nil, 0, fmt.Errorf("select access tokens: %w", err)
		}

		toks, n, err := s.decodeTokenRows(ctx, rows)
		if err != nil {
			return nil, 0, err
		}

		out = append(out, toks...)
		skipped += n

		if len(rows) < want {
			break
		}

		last := rows[len(rows)-1]
		params.HasAfter, params.AfterMs, params.AfterID = true, last.CreatedAtMs, last.ID
	}

	return out, skipped, nil
}

// decodeTokenRows decodes rows. A row of a kind that this version does not
// know must not fail the page. The row never signs in. The list leaves it
// out and the log names it.
func (s *Store) decodeTokenRows(
	ctx context.Context,
	rows []db.ListAccessTokensRow,
) ([]accesstoken.Token, int64, error) {
	out := make([]accesstoken.Token, 0, len(rows))

	var skipped int64

	for i := range rows {
		t, err := codec.FromAccessTokenRow(tokenRow(rows[i]))
		if errors.Is(err, accesstoken.ErrUnknownKind) {
			skipped++

			s.logger.WarnContext(
				ctx,
				"access token list skips a row of an unknown kind",
				slog.String("error", err.Error()),
			)

			continue
		}

		if err != nil {
			return nil, 0, fmt.Errorf("decode access token: %w", err)
		}

		out = append(out, t)
	}

	return out, skipped, nil
}

// RevokeToken implements accesstoken.Store. When ctx carries an idempotency
// completion, the transaction also stores its answer for the revoke. It only
// reduces access, so it runs in maintenance mode and the maintenance journal
// records it.
func (s *Store) RevokeToken(ctx context.Context, id string, e audit.Entry) error {
	rev := revocation{kind: maintenance.RevokedToken, target: id, endReason: ""}

	return s.inRevokingTx(ctx, e, rev, func(q *db.Queries) error {
		// Fail closed: a row of a kind that this version does not know
		// is not revoked. The revoke answers ErrUnknownKind, the
		// transaction ends, and the row, the audit log and the
		// maintenance journal stay as they were.
		row, err := q.GetAccessToken(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return accesstoken.ErrNotFound
		}

		if err != nil {
			return fmt.Errorf("select access token: %w", err)
		}

		if _, err = codec.FromAccessTokenRow(tokenRow(db.ListAccessTokensRow(row))); err != nil {
			return fmt.Errorf("revoke access token: %w", err)
		}

		n, err := q.RevokeAccessToken(ctx, db.RevokeAccessTokenParams{RevokedAtMs: codec.Millis(e.At), ID: id})
		if err != nil {
			return fmt.Errorf("revoke access token: %w", err)
		}

		if n != 1 {
			return endedOrMissing(ctx, q, id)
		}

		return finishCompletion(ctx, q, nil)
	})
}

// RotateToken implements accesstoken.Store. When ctx carries an idempotency
// completion, the transaction also stores its answer for the new token.
func (s *Store) RotateToken(
	ctx context.Context,
	r accesstoken.Replacement,
	e audit.Entry,
	check accesstoken.IssueCheck,
) error {
	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		// Defense in depth: require a check before a caller can replace the old token.
		if check == nil {
			return accesstoken.ErrInvalid
		}
		if err := check(ctx, grantReads{q: q}); err != nil {
			return err
		}
		n, err := q.EndRotatedAccessToken(ctx, db.EndRotatedAccessTokenParams{
			EndsAtMs: codec.Millis(r.OldEndsAt), ReplacedBy: r.Next.ID, ID: r.OldID, NowMs: codec.Millis(e.At),
		})
		if err != nil {
			return fmt.Errorf("end rotated access token: %w", err)
		}

		if n != 1 {
			return endedOrMissing(ctx, q, r.OldID)
		}

		next, err := rotatedToken(ctx, q, r)
		if err != nil {
			return err
		}

		if err := insertToken(ctx, q, next, r.Digest); err != nil {
			return err
		}

		return finishCompletion(ctx, q, next)
	})
}

// rotatedToken returns the new token of r with the IP allowlist of the old
// token, read in the transaction of q after the old row is ended. So a
// rotation never gives a token that admits more addresses than the old one,
// also when another request changed the list after the service read it.
func rotatedToken(ctx context.Context, q *db.Queries, r accesstoken.Replacement) (accesstoken.Token, error) {
	row, err := q.GetAccessToken(ctx, r.OldID)
	if errors.Is(err, pgx.ErrNoRows) {
		return accesstoken.Token{}, accesstoken.ErrNotFound
	}
	if err != nil {
		return accesstoken.Token{}, fmt.Errorf("select rotated access token: %w", err)
	}

	// Fail closed: a stored list that does not decode stops the rotation.
	old, err := codec.FromAccessTokenRow(tokenRow(db.ListAccessTokensRow(row)))
	if err != nil {
		return accesstoken.Token{}, fmt.Errorf("rotate access token: %w", err)
	}

	return r.Next.WithIPAllowlist(old.IPAllowlist()), nil
}

// endedOrMissing returns ErrEnded when the token id exists, and
// ErrNotFound when it does not.
func endedOrMissing(ctx context.Context, q *db.Queries, id string) error {
	count, err := q.CountAccessToken(ctx, id)
	if err != nil {
		return fmt.Errorf("select access token: %w", err)
	}

	if count == 0 {
		return accesstoken.ErrNotFound
	}

	return accesstoken.ErrEnded
}

// SetTokenIPAllowlist implements accesstoken.Store. The server audit lock
// serializes changes. The update also checks the previous list and status.
func (s *Store) SetTokenIPAllowlist(
	ctx context.Context,
	id string,
	list ipallow.List,
	narrowOnly bool,
	e audit.Entry,
) error {
	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		row, err := q.GetAccessToken(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return accesstoken.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("read token IP allowlist: %w", storeerr.Sentinel(namespace.ErrUnavailable, err))
		}

		current := tokenRow(db.ListAccessTokensRow(row))
		change := codec.TokenListChange{Next: list, NarrowOnly: narrowOnly}
		if checkErr := change.Check(current, e.At); checkErr != nil {
			return checkErr
		}

		n, err := q.SetAccessTokenIPAllowlist(ctx, db.SetAccessTokenIPAllowlistParams{
			ID: id, IpAllowlist: list.Encode(), PreviousList: current.IPAllowlist, AtMs: codec.Millis(e.At),
		})
		if err != nil {
			return fmt.Errorf("write token IP allowlist: %w", storeerr.Sentinel(namespace.ErrUnavailable, err))
		}
		if n != 1 {
			return accesstoken.ErrEnded
		}
		return nil
	})
}

// TouchToken implements accesstoken.Store.
func (s *Store) TouchToken(ctx context.Context, id string, at time.Time, every time.Duration) error {
	err := s.inTx(ctx, func(q *db.Queries) error {
		return q.TouchAccessToken(ctx, db.TouchAccessTokenParams{
			AtMs: codec.Millis(at), ID: id, BeforeMs: codec.Millis(at.Add(-every)),
		})
	})
	if err != nil {
		return fmt.Errorf("touch access token: %w", err)
	}

	return nil
}

// GetPolicy implements accesstoken.Store.
func (s *Store) GetPolicy(ctx context.Context) (accesstoken.Policy, error) {
	row, err := s.queries.GetAccessTokenPolicy(ctx)
	if err != nil {
		return accesstoken.Policy{}, fmt.Errorf("select access token policy: %w", err)
	}

	return policyOf(row), nil
}

// UpdatePolicy implements accesstoken.Store. The transaction takes the advisory lock of @server first, as every audited
// change does.
func (s *Store) UpdatePolicy(ctx context.Context, update accesstoken.PolicyUpdate) (accesstoken.Policy, error) {
	return updateServerSetting(ctx, s, func(q *db.Queries) (accesstoken.Policy, error) {
		row, err := q.GetAccessTokenPolicy(ctx)
		if err != nil {
			return accesstoken.Policy{}, fmt.Errorf("select access token policy: %w", err)
		}

		return policyOf(row), nil
	}, update, func(q *db.Queries, p accesstoken.Policy) error {
		return setPolicy(ctx, q, p)
	})
}

// policyOf maps the generated policy row to the policy.
func policyOf(row db.GetAccessTokenPolicyRow) accesstoken.Policy {
	return codec.FromAccessTokenPolicyRow(codec.AccessTokenPolicyRow{
		MaxLifetimeMs:      row.MaxLifetimeMs,
		InactivityMs:       row.InactivityMs,
		UpdatedAtMs:        row.UpdatedAtMs,
		DisableTokens:      row.DisableTokens,
		DisableAccounts:    row.DisableAccounts,
		DisableBreakGlass:  row.DisableBreakGlass,
		ExchangeLifetimeMs: row.ExchangeLifetimeMs,
	})
}

// setPolicy writes p in the transaction of q.
func setPolicy(ctx context.Context, q *db.Queries, p accesstoken.Policy) error {
	row := codec.ToAccessTokenPolicyRow(p)

	n, err := q.SetAccessTokenPolicy(ctx, db.SetAccessTokenPolicyParams{
		MaxLifetimeMs:      row.MaxLifetimeMs,
		InactivityMs:       row.InactivityMs,
		DisableTokens:      row.DisableTokens,
		DisableAccounts:    row.DisableAccounts,
		DisableBreakGlass:  row.DisableBreakGlass,
		UpdatedAtMs:        row.UpdatedAtMs,
		ExchangeLifetimeMs: row.ExchangeLifetimeMs,
	})
	if err != nil {
		return fmt.Errorf("update access token policy: %w", err)
	}

	if n != 1 {
		return errNoPolicyRow
	}

	return nil
}

// SweepInactive implements accesstoken.Store. The transaction takes the
// advisory lock of @server first, as every audited change does. The time of
// the run comes from the database clock.
//
// A token create that commits while the sweep runs is not in the snapshot
// of the account rule, so the sweep can disable a person that just got its
// first token: the create holds no lock that the sweep takes. This race is
// accepted. The person shows as disabled, and an administrator can enable
// it again.
func (s *Store) SweepInactive(
	ctx context.Context, sw accesstoken.Sweep, entry accesstoken.SweepEntryFunc,
) (accesstoken.SweepResult, error) {
	return sweepInactiveAudited(ctx, s.inTx, sw, entry)
}

// sweepInactiveAudited runs the sweep and appends its audit entries in one
// transaction of run. When a read, a disable or an append fails, fn returns
// the error and run rolls the transaction back: no disable and no entry stay.
func sweepInactiveAudited(
	ctx context.Context, run txRunner, sw accesstoken.Sweep, entry accesstoken.SweepEntryFunc,
) (accesstoken.SweepResult, error) {
	var res accesstoken.SweepResult

	err := runServerAuditTx(ctx, run, func(tx serverAuditTx) error {
		var err error

		var skipped []string

		res, skipped, err = sweepInactive(ctx, tx.q, sw)
		if err != nil {
			return err
		}

		return appendSweepEntries(ctx, tx, res, skipped, entry)
	})
	if err != nil {
		return accesstoken.SweepResult{}, err
	}

	return res, nil
}

// sweepExemptReason is the reason of the audit record of a break-glass
// account that the inactivity sweep skipped. The record shows that the
// sweep saw the account and left it enabled.
const sweepExemptReason = "break-glass account is exempt"

// sweepInactive disables the inactive tokens and accounts of sw in the
// transaction of q, at the time of the database clock. The run keeps the
// temporary administrators that still work, and only their fixed expiry
// ends them. An expired record is a tombstone, not an exemption: it never
// keeps a token or a principal. It also returns the IDs of the break-glass
// accounts that the run skipped.
func sweepInactive(
	ctx context.Context, q *db.Queries, sw accesstoken.Sweep,
) (accesstoken.SweepResult, []string, error) {
	nowMs, err := q.DatabaseNowMs(ctx)
	if err != nil {
		return accesstoken.SweepResult{}, nil, fmt.Errorf("read database clock: %w", err)
	}

	res := accesstoken.SweepResult{
		At: codec.FromMillis(nowMs), Tokens: []accesstoken.SweptToken{}, Principals: []string{},
	}
	params := db.DisableInactiveAccessTokensParams{AtMs: nowMs, CutoffMs: nowMs - sw.Inactivity.Milliseconds()}

	if sw.Tokens {
		rows, tokenErr := q.DisableInactiveAccessTokens(ctx, params)
		if tokenErr != nil {
			return accesstoken.SweepResult{}, nil, fmt.Errorf("disable inactive access tokens: %w", tokenErr)
		}

		for _, r := range rows {
			res.Tokens = append(res.Tokens, accesstoken.SweptToken{ID: r.ID, PrincipalID: r.PrincipalID})
		}
	}

	if !sw.Accounts {
		return res, nil, nil
	}

	ids, err := q.DisableInactivePrincipals(ctx, db.DisableInactivePrincipalsParams(params))
	if err != nil {
		return accesstoken.SweepResult{}, nil, fmt.Errorf("disable inactive accounts: %w", err)
	}

	res.Principals = ids

	skipped, err := q.ListSweepSkippedBreakGlassPrincipals(ctx, db.ListSweepSkippedBreakGlassPrincipalsParams{
		CutoffMs: params.CutoffMs,
		AtMs:     params.AtMs,
	})
	if err != nil {
		return accesstoken.SweepResult{}, nil, fmt.Errorf("list skipped break-glass accounts: %w", err)
	}

	return res, skipped, nil
}

// appendSweepEntries appends one entry for each record of res and one
// exemption entry for each skipped break-glass account, in the locked
// transaction tx.
func appendSweepEntries(
	ctx context.Context, tx serverAuditTx, res accesstoken.SweepResult, skipped []string,
	entry accesstoken.SweepEntryFunc,
) error {
	objects := make([]string, 0, len(res.Tokens)+len(res.Principals))
	for _, t := range res.Tokens {
		objects = append(objects, accesstoken.TokenRef(t.PrincipalID, t.ID))
	}

	for _, id := range res.Principals {
		objects = append(objects, principal.Ref(id))
	}

	for _, object := range objects {
		e := entry(res.At, object)

		if _, err := appendServerEntry(ctx, tx, e); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}
	}

	// The record of each skipped break-glass account names an account that
	// the rule would have disabled, so an administrator can audit it. The
	// store sets the reason: the exemption is a fact of the store rule, not
	// a wording of the caller.
	for _, id := range skipped {
		e := entry(res.At, principal.Ref(id))
		e.Reason = sweepExemptReason

		// Defense in depth: the entry function of the service builds a server
		// entry, and appendServerEntry checks the entry again. This check does
		// not rely on either of them. A new caller or a change of the append
		// therefore cannot write the exemption record to a namespace scope or
		// write an entry that is not valid.
		if err := validServerEntry(e); err != nil {
			return err
		}

		if _, err := appendServerEntry(ctx, tx, e); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}
	}

	return nil
}

// errNoPolicyRow reports a database without the seeded policy row, which
// migration 0054 writes.
var errNoPolicyRow = errors.New("access token policy row is missing")

// tokenRow maps a generated token row to its codec row.
func tokenRow(r db.ListAccessTokensRow) codec.AccessTokenRow {
	return codec.AccessTokenRow{
		ID:           r.ID,
		PrincipalID:  r.PrincipalID,
		Name:         r.Name,
		Kind:         r.Kind,
		ReplacedBy:   r.ReplacedBy.String,
		CreatedBy:    r.CreatedBy,
		MakerID:      r.MakerID,
		CreatedAtMs:  r.CreatedAtMs,
		ExpiresAtMs:  r.ExpiresAtMs,
		LastUsedAtMs: r.LastUsedAtMs.Int64,
		RevokedAtMs:  r.RevokedAtMs.Int64,
		DisabledAtMs: r.DisabledAtMs.Int64,
		IPAllowlist:  r.IpAllowlist,
	}
}
