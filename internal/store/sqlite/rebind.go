package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/session"
)

var _ dirrebind.Store = (*Store)(nil)

// insertBinding records the binding of the provider id when it has none. It
// refuses the binding of a directory when a principal of id signed in before,
// because the record was then lost, and the binding of another kind of provider
// when a principal of id came from a directory. The count and the insert run in the
// transaction of q.
func insertBinding(ctx context.Context, q *db.Queries, id, binding string, at time.Time) error {
	_, err := q.GetOIDCProviderIssuer(ctx, id)
	if err == nil {
		// Another start wrote the record after the read of the caller.
		return nil
	}

	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("select sign-in provider: %w", err)
	}

	principals, err := providerPrincipals(ctx, q, id)
	if err != nil {
		return err
	}

	err = session.CheckFirstBinding(binding, principals.SignedIn, principals.Directory, principals.Other)
	if err != nil {
		return err
	}

	err = q.InsertOIDCProvider(ctx, db.InsertOIDCProviderParams{
		ProviderID: id, Issuer: binding, CreatedAtMs: codec.Millis(at),
	})
	if err != nil {
		return fmt.Errorf("insert sign-in provider: %w", err)
	}

	return nil
}

// providerPrincipals counts the principals of the provider id.
func providerPrincipals(ctx context.Context, q *db.Queries, id string) (dirrebind.Principals, error) {
	row, err := q.CountProviderPrincipals(ctx, session.SubjectPrefix(id))
	if err != nil {
		return dirrebind.Principals{}, fmt.Errorf("count principals of sign-in provider: %w", err)
	}

	return dirrebind.Principals{
		Total: row.Total, Directory: row.Directory, Other: row.Other, SignedIn: row.SignedIn,
	}, nil
}

// RebindDirectory implements dirrebind.Store.
func (s *Store) RebindDirectory(
	ctx context.Context, r dirrebind.Rebind, e audit.Entry, check dirrebind.Check,
) (dirrebind.Result, error) {
	// Defense in depth: the service always gives a check. This guard stays so
	// that a new caller cannot rebind a directory that no check approved.
	if check == nil {
		return dirrebind.Result{}, fmt.Errorf(
			"%w: a rebind needs a check of the caller",
			session.ErrInvalidProvider,
		)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var res dirrebind.Result

	err := s.inTx(ctx, func(q *db.Queries) error {
		var err error

		res, err = checkedRebind(ctx, q, r, check)
		if err != nil {
			return err
		}

		entry := r.Entry(e, res)
		err = validServerEntry(entry)
		if err != nil {
			return err
		}

		err = appendProviderEntry(ctx, q, entry)
		if err != nil {
			return err
		}

		return appendNotifications(ctx, q, notify.ServerScope(), []notify.Notification{r.Alert(e.Subject, res)})
	})
	if err != nil {
		return dirrebind.Result{}, err
	}

	return res, nil
}

// checkedRebind reads the record of the provider of r, asks check for the
// caller, and writes the rebind. The check runs in the transaction of the
// change, so a grant or a membership that commits first counts.
func checkedRebind(
	ctx context.Context, q *db.Queries, r dirrebind.Rebind, check dirrebind.Check,
) (dirrebind.Result, error) {
	record, err := directoryRecord(ctx, q, r.ID())
	if err != nil {
		return dirrebind.Result{}, err
	}

	err = r.Allow(record)
	if err != nil {
		return dirrebind.Result{}, err
	}

	holders, err := reachHolders(ctx, q, r.ID())
	if err != nil {
		return dirrebind.Result{}, err
	}

	err = check(ctx, grantReads{q: q}, holders.principals, holders.groups)
	if err != nil {
		return dirrebind.Result{}, err
	}

	ended, err := rebindDirectory(ctx, q, r)
	if err != nil {
		return dirrebind.Result{}, err
	}

	return r.Effect(record, ended), nil
}

// directoryRecord reads what the store holds for the provider id, and locks
// its record.
func directoryRecord(ctx context.Context, q *db.Queries, id string) (dirrebind.Record, error) {
	var none, rec dirrebind.Record

	binding, err := q.LockOIDCProviderIssuer(ctx, id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return none, fmt.Errorf("select the record of the sign-in provider: %w", err)
	}

	rec.Binding = binding

	stored, err := q.GetSignInProvider(ctx, id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return none, fmt.Errorf("select sign-in provider: %w", err)
	}

	if err == nil {
		rec.StoredMode = session.ProviderMode(stored.Mode)
	}

	rec.Principals, err = providerPrincipals(ctx, q, id)
	if err != nil {
		return none, err
	}

	return rec, nil
}

// providerHolders names who gives the people of a provider their reach.
type providerHolders struct {
	principals []string
	groups     []string
}

// reachHolders returns the principals and the groups that give the people of
// the provider id their reach.
func reachHolders(ctx context.Context, q *db.Queries, id string) (providerHolders, error) {
	principals, err := q.ListProviderReachPrincipals(ctx, session.SubjectPrefix(id))
	if err != nil {
		return providerHolders{}, fmt.Errorf("list principals of sign-in provider: %w", err)
	}

	groups, err := q.ListProviderReachGroups(ctx, db.ListProviderReachGroupsParams{
		ProviderID: id, Prefix: session.SubjectPrefix(id),
	})
	if err != nil {
		return providerHolders{}, fmt.Errorf("list groups of sign-in provider: %w", err)
	}

	return providerHolders{principals: principals, groups: groups}, nil
}

// rebindDirectory writes the new record of r and ends the sessions of its
// provider. It returns the number of ended sessions.
func rebindDirectory(ctx context.Context, q *db.Queries, r dirrebind.Rebind) (int64, error) {
	err := q.SetOIDCProviderIssuer(ctx, db.SetOIDCProviderIssuerParams{
		ProviderID: r.ID(), Issuer: r.Binding(), CreatedAtMs: codec.Millis(r.At()),
	})
	if err != nil {
		return 0, fmt.Errorf("write the record of the sign-in provider: %w", err)
	}

	ended, err := q.EndSessionsWithSubjectPrefix(ctx, db.EndSessionsWithSubjectPrefixParams{
		AtMs: codec.Millis(r.At()), EndReason: string(session.ReasonEnded), Prefix: session.SubjectPrefix(r.ID()),
	})
	if err != nil {
		return 0, fmt.Errorf("end sessions of sign-in provider: %w", err)
	}

	return ended, nil
}
