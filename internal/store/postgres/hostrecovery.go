package postgres

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

var (
	_ accesstoken.HostStore            = (*Store)(nil)
	_ accesstoken.RunningRestoreReader = (*Store)(nil)
)

// CreateHostRecovery implements accesstoken.HostStore: the person, the
// grant, the record and the token of r, and their four entries, in one
// transaction.
//
// The transaction pins READ COMMITTED, so a server default of REPEATABLE
// READ or SERIALIZABLE does not change it. It takes the advisory lock of
// the server audit scope first, so two recoveries run one after the
// other. Under READ COMMITTED each later statement takes a new snapshot,
// so the second recovery reads the rows that the first one committed: the
// unique subject refuses its person with principal.ErrAlreadyExists, and
// the token check finds the token of the first.
func (s *Store) CreateHostRecovery(ctx context.Context, r *accesstoken.HostRecovery) error {
	entries, err := hostRecoveryEntries(r)
	if err != nil {
		return err
	}

	opts := writeTxOptions()

	run := func(ctx context.Context, fn func(q *db.Queries) error) error {
		return pgx.BeginTxFunc(ctx, s.txs, opts, func(tx pgx.Tx) error { return fn(s.queries.WithTx(tx)) })
	}

	txErr := runServerAuditTx(ctx, run, func(tx serverAuditTx) error {
		if err := refuseDuringRestore(ctx, tx.q); err != nil {
			return err
		}

		if err := insertHostRecovery(ctx, tx.q, r); err != nil {
			return err
		}

		for i := range entries {
			if _, err := appendServerEntry(ctx, tx, entries[i]); err != nil {
				return fmt.Errorf("append audit entry: %w", err)
			}
		}

		return nil
	})
	if txErr != nil {
		return fmt.Errorf("transaction: %w", txErr)
	}

	return nil
}

// hostRecoveryEntries checks r and answers its four entries in the order
// of the writes.
func hostRecoveryEntries(r *accesstoken.HostRecovery) ([]audit.Entry, error) {
	if r.Person.Namespace != "" {
		return nil, fmt.Errorf("%w: a temporary administrator belongs to the installation", principal.ErrInvalid)
	}

	if err := r.Record.Validate(); err != nil {
		return nil, err
	}

	entries := []audit.Entry{r.PersonEntry, r.GrantEntry, r.RecordEntry, r.TokenEntry}

	for i := range entries {
		if err := validServerEntry(entries[i]); err != nil {
			return nil, err
		}
	}

	return entries, nil
}

// RunningRestores implements accesstoken.RunningRestoreReader: the IDs of the
// restores in the checking or applying state, in ID order.
func (s *Store) RunningRestores(ctx context.Context) ([]string, error) {
	ids, err := s.queries.ListRunningRestoreIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("select running restores: %w", err)
	}

	return ids, nil
}

// refuseDuringRestore returns accesstoken.ErrRestoreRunning with the ID of
// each restore that checks or applies, read in the transaction of q.
// Defense in depth: the host issuer reads the running restores before the
// transaction too; this check stays because only a read in the transaction
// sees the rows at the time of the writes, and a caller can skip the
// issuer.
//
// It takes the shared form of the blob delete lease lock first. Each start
// of a restore takes the exclusive form before it writes its checking row,
// so the read below sees every start that the lock ordered before this
// transaction, and a later start waits until the recovery commits. Without
// the lock, a start can commit between the read and the commit of the
// recovery: the read under READ COMMITTED sees no restore, and the restore
// then replaces the new person.
func refuseDuringRestore(ctx context.Context, q *db.Queries) error {
	if err := q.LockBlobDeleteLeaseShared(ctx, blobDeleteLockClass); err != nil {
		return fmt.Errorf("lock the blob delete leases: %w", err)
	}

	ids, err := q.ListRunningRestoreIDs(ctx)
	if err != nil {
		return fmt.Errorf("select running restores: %w", err)
	}

	if len(ids) > 0 {
		return fmt.Errorf("%w: %s", accesstoken.ErrRestoreRunning, strings.Join(ids, ", "))
	}

	return nil
}

// insertHostRecovery inserts the person, the grant, the record and the
// token of r in the transaction of q.
func insertHostRecovery(ctx context.Context, q *db.Queries, r *accesstoken.HostRecovery) error {
	if err := insertPrincipal(ctx, q, r.Person); err != nil {
		return err
	}

	if err := insertGrant(ctx, q, r.Grant); err != nil {
		return err
	}

	if err := insertTempAdmin(ctx, q, r.Record); err != nil {
		return err
	}

	return insertFirstHostToken(ctx, q, r.Token, r.Digest)
}

// insertFirstHostToken inserts t in the transaction of q when every token
// check of accesstoken.HostStore.CreateHostRecovery holds, or returns
// accesstoken.ErrNotOwnToken.
func insertFirstHostToken(ctx context.Context, q *db.Queries, t accesstoken.Token, d accesstoken.Digest) error {
	n, err := q.CreateFirstHostToken(ctx, db.CreateFirstHostTokenParams{
		ID:          t.ID,
		Name:        t.Name,
		Kind:        string(t.Kind),
		Digest:      d.String(),
		CreatedAtMs: codec.Millis(t.CreatedAt),
		ExpiresAtMs: codec.Millis(t.ExpiresAt),
		CreatedBy:   t.CreatedBy,
		MakerID:     t.MakerID,
		PrincipalID: t.PrincipalID,
		WindowMs:    accesstoken.HostFirstTokenWindow.Milliseconds(),
	})
	if err != nil {
		return fmt.Errorf("insert host access token: %w", err)
	}

	if n == 0 {
		return accesstoken.ErrNotOwnToken
	}

	return nil
}

// insertTempAdmin inserts r in the transaction of q, or returns
// tempadmin.ErrAlreadyExists when the principal has a record.
func insertTempAdmin(ctx context.Context, q *db.Queries, r tempadmin.TempAdmin) error {
	n, err := q.CreateTempAdmin(ctx, db.CreateTempAdminParams{
		PrincipalID: r.PrincipalID,
		Subject:     r.Subject,
		ExpiresAtMs: codec.Millis(r.ExpiresAt),
		CreatedAtMs: codec.Millis(r.CreatedAt),
		CreatedBy:   r.CreatedBy,
		Reason:      r.Reason,
	})
	if err != nil {
		return fmt.Errorf("insert temporary administrator: %w", err)
	}

	if n == 0 {
		return tempadmin.ErrAlreadyExists
	}

	return nil
}
