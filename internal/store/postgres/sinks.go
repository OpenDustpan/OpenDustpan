package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/sinkstore"
	"opendustpan.org/opendustpan/pkg/notify"
)

// NotificationSinks returns the store of notification sinks. It is the store of
// Notifications, so a change of the destination of a sink also suspends its
// subscriptions and skips their pending deliveries. Each write checks the
// installation state and the fence of its scope, and appends its audit entry
// in its own transaction. The store keeps the sinks of namespaces and of
// audit.ServerScope.
//
//nolint:ireturn // Store-agnostic wiring takes the port.
func (s *Store) NotificationSinks() notify.SinkStore {
	return NotificationStore{s: s}
}

// putSinkRow checks the version and the scope of the stored sink, and writes
// the row of s. It returns the sink as stored.
func putSinkRow(ctx context.Context, q *db.Queries, s notify.Sink) (notify.Sink, error) {
	var prev *sinkstore.Row

	old, err := q.GetNotificationSink(ctx, s.ID)

	switch {
	case err == nil:
		prev = &sinkstore.Row{
			ID: old.ID, Scope: old.Namespace, ScopeName: s.Scope.Name().String(), Kind: old.Kind, Name: old.Name,
			Platform: old.Platform, Target: old.Target, CreatedBy: old.CreatedBy, Version: old.Version,
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return notify.Sink{}, fmt.Errorf("select sink: %w", err)
	default:
		// The sink is new.
	}

	stored, err := sinkstore.CheckWrite(prev, s)
	if err != nil {
		return notify.Sink{}, fmt.Errorf("put sink: %w", err)
	}

	if prev != nil {
		return stored, updateSinkRow(ctx, q, s)
	}

	return stored, insertSinkRow(ctx, q, s)
}

// updateSinkRow changes the name and the target of the stored sink at the
// version of s. It returns notify.ErrConflict when another write changed the
// sink since.
func updateSinkRow(ctx context.Context, q *db.Queries, s notify.Sink) error {
	n, err := q.UpdateNotificationSink(ctx, db.UpdateNotificationSinkParams{
		Name: s.Name, Target: s.Target, ID: s.ID, Version: s.Version, Namespace: s.Scope.ID().String(),
	})
	if err != nil {
		return fmt.Errorf("update sink: %w", err)
	}

	if n == 0 {
		return fmt.Errorf("put sink %s: %w", s.ID, notify.ErrConflict)
	}

	return nil
}

// insertSinkRow writes a new sink. It returns notify.ErrConflict when another
// write made the sink since.
func insertSinkRow(ctx context.Context, q *db.Queries, s notify.Sink) error {
	n, err := q.InsertNotificationSink(ctx, db.InsertNotificationSinkParams{
		ID: s.ID, Namespace: s.Scope.ID().String(), Kind: string(s.Kind), Name: s.Name, Platform: s.Platform,
		Target: s.Target, CreatedBy: s.CreatedBy,
	})
	if err != nil {
		return fmt.Errorf("insert sink: %w", err)
	}

	if n == 0 {
		return fmt.Errorf("put sink %s: %w", s.ID, notify.ErrConflict)
	}

	return nil
}

// putSinkSecrets writes the secret items of s: the new items, the order of the
// refs, and the drop of the items that s no longer names.
func putSinkSecrets(ctx context.Context, q *db.Queries, s notify.Sink, secrets []notify.SealedSecret) error {
	rows, err := q.ListNotificationSinkSecrets(
		ctx,
		db.ListNotificationSinkSecretsParams{Namespace: s.Scope.ID().String(), SinkID: s.ID},
	)
	if err != nil {
		return fmt.Errorf("select sink secrets: %w", err)
	}

	stored := make([]string, 0, len(rows))
	for _, r := range rows {
		stored = append(stored, r.Ref)
	}

	fresh := make([]string, 0, len(secrets))
	for _, sec := range secrets {
		fresh = append(fresh, sec.Ref())
	}

	change, err := sinkstore.Plan(s, stored, fresh)
	if err != nil {
		return fmt.Errorf("put sink: %w", err)
	}

	if applyErr := applySecretChange(ctx, q, s, change); applyErr != nil {
		return applyErr
	}

	return writeSinkSecrets(ctx, q, s, secrets)
}

// applySecretChange deletes the items that the sink no longer names, and
// records each new ref as held. A ref names one value for good, so a ref that
// the namespace held before is notify.ErrInvalid.
func applySecretChange(ctx context.Context, q *db.Queries, s notify.Sink, change sinkstore.Change) error {
	scope := s.Scope.ID().String()

	for _, ref := range change.Drop {
		err := q.DeleteNotificationSinkSecret(ctx, db.DeleteNotificationSinkSecretParams{
			Ref: ref, SinkID: s.ID, Namespace: scope,
		})
		if err != nil {
			return fmt.Errorf("delete sink secret: %w", err)
		}
	}

	for _, ref := range change.Claim {
		n, err := q.ClaimNotificationSinkRef(ctx, db.ClaimNotificationSinkRefParams{Namespace: scope, Ref: ref})
		if err != nil {
			return fmt.Errorf("claim sink secret ref: %w", err)
		}

		// The namespace held this ref before.
		if n == 0 {
			return fmt.Errorf("%w: the secret ref %s of sink %s was used before", notify.ErrInvalid, ref, s.ID)
		}
	}

	return nil
}

// writeSinkSecrets stores the new items of the write and sets the position of
// each ref of s.
func writeSinkSecrets(ctx context.Context, q *db.Queries, s notify.Sink, secrets []notify.SealedSecret) error {
	byRef := make(map[string]notify.SealedSecret, len(secrets))
	for _, sec := range secrets {
		byRef[sec.Ref()] = sec
	}

	for i, ref := range s.SecretRefs {
		place := secretPlace{sink: s, position: i, ref: ref, fresh: nil}

		if sec, isNew := byRef[ref]; isNew {
			place.fresh = &sec
		}

		if writeErr := writeSinkSecret(ctx, q, place); writeErr != nil {
			return writeErr
		}
	}

	return nil
}

// secretPlace is where one secret item of a sink goes: its position among the
// refs of the sink, and its new sealed value, which is nil for a stored item.
type secretPlace struct {
	sink     notify.Sink
	position int
	ref      string
	fresh    *notify.SealedSecret
}

// writeSinkSecret stores the new item of the place, or moves the stored item
// to the position of the place.
func writeSinkSecret(ctx context.Context, q *db.Queries, p secretPlace) error {
	scope := p.sink.Scope.ID().String()

	if p.fresh == nil {
		err := q.MoveNotificationSinkSecret(ctx, db.MoveNotificationSinkSecretParams{
			Position: int64(p.position), Ref: p.ref, SinkID: p.sink.ID, Namespace: scope,
		})
		if err != nil {
			return fmt.Errorf("move sink secret: %w", err)
		}

		return nil
	}

	err := q.InsertNotificationSinkSecret(ctx, db.InsertNotificationSinkSecretParams{
		Namespace: scope, Ref: p.ref, SinkID: p.sink.ID, Position: int64(p.position), Ciphertext: p.fresh.Ciphertext(),
	})
	if err != nil {
		return fmt.Errorf("insert sink secret: %w", err)
	}

	return nil
}

// SinkSecrets implements notify.SinkStore.
func (k NotificationStore) SinkSecrets(
	ctx context.Context,
	scope notify.Scope,
	id string,
) ([]notify.SealedSecret, error) {
	var rows []db.ListNotificationSinkSecretsRow

	// One snapshot, so the sink and its secrets come from one state.
	err := k.s.inSnapshotTx(ctx, func(q *db.Queries) error {
		row, err := q.GetNotificationSink(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && row.Namespace != scope.ID().String() {
			return fmt.Errorf("secrets of sink %s: %w", id, notify.ErrNotFound)
		}

		if err != nil {
			return fmt.Errorf("select sink: %w", err)
		}

		rows, err = q.ListNotificationSinkSecrets(ctx, db.ListNotificationSinkSecretsParams{
			Namespace: scope.ID().String(), SinkID: id,
		})
		if err != nil {
			return fmt.Errorf("select sink secrets: %w", err)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	out := make([]notify.SealedSecret, 0, len(rows))
	for _, r := range rows {
		out = append(out, notify.StoredSecret(scope.Name(), id, r.Ref, r.Ciphertext))
	}

	return out, nil
}

// claimedSink returns the sink id of scope with its sealed secret items. It
// returns notify.ErrPermanent when the scope holds none or the row fails its
// checks.
func (k NotificationStore) claimedSink(
	ctx context.Context, q *db.Queries, scope notify.Scope, id string,
) (notify.Sink, []notify.SealedSecret, error) {
	var none notify.Sink

	row, err := q.GetNotificationSink(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && row.Namespace != scope.ID().String() {
		return none, nil, fmt.Errorf("sink %s is gone: %w", id, notify.ErrPermanent)
	}

	if err != nil {
		return none, nil, fmt.Errorf("select sink: %w", err)
	}

	rows, err := q.ListNotificationSinkSecrets(ctx, db.ListNotificationSinkSecretsParams{
		Namespace: scope.ID().String(), SinkID: id,
	})
	if err != nil {
		return none, nil, fmt.Errorf("select sink secrets: %w", err)
	}

	refs := make([]string, 0, len(rows))
	sealed := make([]notify.SealedSecret, 0, len(rows))

	for _, r := range rows {
		refs = append(refs, r.Ref)
		sealed = append(sealed, notify.StoredSecret(scope.Name(), id, r.Ref, r.Ciphertext))
	}

	s, err := sinkstore.Sink(sinkstore.Row{
		ID: row.ID, Scope: row.Namespace, ScopeName: row.ScopeName, Kind: row.Kind, Name: row.Name,
		Platform: row.Platform, Target: row.Target, CreatedBy: row.CreatedBy, Version: row.Version,
	}, refs)
	if err != nil {
		// As in Sinks: the text of the check can hold a target, so it stays out of
		// the log and out of the error.
		k.s.logger.WarnContext(ctx, "notification destination left out: it fails its checks",
			slog.String("id", row.ID), slog.String("namespace", scope.String()))

		return none, nil, fmt.Errorf("sink %s fails its checks: %w", id, notify.ErrPermanent)
	}

	return s, sealed, nil
}

// Sinks implements notify.SinkStore. A row that fails its checks is left out.
func (k NotificationStore) Sinks(ctx context.Context, scope notify.Scope) ([]notify.Sink, error) {
	var (
		rows    []db.ListNotificationSinksRow
		refRows []db.ListNotificationSinkRefsRow
	)

	// One snapshot, so the sinks and their secret refs come from one state.
	err := k.s.inSnapshotTx(ctx, func(q *db.Queries) error {
		var err error

		rows, err = q.ListNotificationSinks(ctx, scope.ID().String())
		if err != nil {
			return fmt.Errorf("select sinks: %w", err)
		}

		refRows, err = q.ListNotificationSinkRefs(ctx, scope.ID().String())
		if err != nil {
			return fmt.Errorf("select sink refs: %w", err)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	refs := make(map[string][]string, len(rows))
	for _, r := range refRows {
		refs[r.SinkID] = append(refs[r.SinkID], r.Ref)
	}

	out := make([]notify.Sink, 0, len(rows))

	for i := range rows {
		row := &rows[i]
		s, sinkErr := sinkstore.Sink(sinkstore.Row{
			ID: row.ID, Scope: row.Namespace, ScopeName: row.ScopeName, Kind: row.Kind, Name: row.Name,
			Platform: row.Platform, Target: row.Target, CreatedBy: row.CreatedBy, Version: row.Version,
		}, refs[row.ID])
		// A row that fails its checks is not served. The warning names the row by
		// its ID and its namespace: the text of the check can hold a target, so
		// it stays out of the log.
		if sinkErr != nil || !s.Scope.SameID(scope) {
			k.s.logger.WarnContext(ctx, "notification destination left out: it fails its checks",
				slog.String("id", row.ID), slog.String("namespace", scope.String()))

			continue
		}

		out = append(out, s)
	}

	return out, nil
}
