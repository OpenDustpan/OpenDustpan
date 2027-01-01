package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
)

// SettingStore returns the store of settings. Each write checks the installation
// state, and a write to a namespace checks the fence of the namespace. Each
// write appends its audit entry in its own transaction.
func (s *Store) SettingStore() SettingStore {
	return SettingStore{s: s}
}

// SettingStore is setting.Store over the database of a Store.
type SettingStore struct {
	s *Store
}

var _ setting.Store = SettingStore{s: nil}

// settingTx is the SQL of a change of settings inside a transaction. The
// rules are in setting.Change. entryScope is the audit scope that an entry of
// the transaction must name. srv is the locked transaction that appends an
// entry of the scope @server, and it is nil for an entry of a namespace, which
// locked appends.
type settingTx struct {
	q          *db.Queries
	locked     auditlock.Tx
	srv        *serverAuditTx
	entryScope namespace.Name
	digestID   string
	inherited  int64
}

var _ setting.Tx = settingTx{q: nil, locked: auditlock.Tx{}, srv: nil, entryScope: "", digestID: "", inherited: 0}

// serverScopeID is the scope_id of the settings of the installation.
const serverScopeID = string(audit.ServerScope)

// This installation-wide counter is separate from the revision of the
// installation settings. A namespace ID cannot start with @.
const inheritedScopeID = "@inherited"

// scopeID returns the scope_id of scope: the fixed ID of the installation, or
// the stable ID of the namespace. It returns namespace.ErrNotFound for a
// namespace that does not exist.
func scopeID(ctx context.Context, q *db.Queries, scope setting.Scope) (string, error) {
	if scope.IsInstallation() {
		return serverScopeID, nil
	}

	id, err := q.GetNamespaceID(ctx, scope.Namespace.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return "", namespace.ErrNotFound
	}

	if err != nil {
		return "", fmt.Errorf("select namespace ID: %w", err)
	}

	return id, nil
}

// loadSettings reads the values and the state of scope.
func loadSettings(ctx context.Context, q *db.Queries, scope setting.Scope) (setting.Stored, error) {
	id, err := scopeID(ctx, q, scope)
	if err != nil {
		return setting.Stored{Values: nil, Revision: 0, Digest: ""}, err
	}

	rows, err := q.ListSettingsWithState(ctx, id)
	if err != nil {
		return setting.Stored{Values: nil, Revision: 0, Digest: ""}, fmt.Errorf("select settings: %w", err)
	}

	stored := setting.Stored{Values: make(map[string]string, len(rows)), Revision: 0, Digest: ""}

	for _, row := range rows {
		// A scope that never changed has no state: its revision is 0.
		stored.Revision, stored.Digest = row.Revision.Int64, row.StaticDigest.String

		if row.Key.Valid {
			stored.Values[row.Key.String] = row.Value.String
		}
	}

	return stored, nil
}

func settingsState(ctx context.Context, q *db.Queries, id string, values map[string]string) (setting.Stored, error) {
	state, err := q.GetSettingsState(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return setting.Stored{Values: values, Revision: 0, Digest: ""}, nil
	}

	if err != nil {
		return setting.Stored{Values: nil, Revision: 0, Digest: ""}, fmt.Errorf("select settings state: %w", err)
	}

	return setting.Stored{Values: values, Revision: state.Revision, Digest: state.StaticDigest}, nil
}

// A namespace revision counts local writes and inherited changes. Read
// the counter once so a write stores only the local part of the revision.
func inheritedRevision(ctx context.Context, q *db.Queries, scope setting.Scope) (int64, error) {
	if scope.IsInstallation() {
		return 0, nil
	}
	state, err := settingsState(ctx, q, inheritedScopeID, nil)
	return state.Revision, err
}

// Load implements setting.Tx. The lock of the server audit scope, or the row of the
// namespace, orders two changes of one scope.
func (t settingTx) Load(ctx context.Context, scope setting.Scope) (setting.Stored, error) {
	if t.digestID != "" {
		return settingsState(ctx, t.q, t.digestID, nil)
	}
	stored, err := loadSettings(ctx, t.q, scope)
	stored.Revision += t.inherited
	return stored, err
}

// Put implements setting.Tx.
func (t settingTx) Put(ctx context.Context, scope setting.Scope, key, value string, atMs int64) error {
	id, err := scopeID(ctx, t.q, scope)
	if err != nil {
		return err
	}

	err = t.q.UpsertSetting(ctx, db.UpsertSettingParams{ScopeID: id, Key: key, Value: value, UpdatedAtMs: atMs})
	if err != nil {
		return fmt.Errorf("upsert setting: %w", err)
	}

	return nil
}

// Remove implements setting.Tx.
func (t settingTx) Remove(ctx context.Context, scope setting.Scope, key string) error {
	id, err := scopeID(ctx, t.q, scope)
	if err != nil {
		return err
	}

	if err := t.q.DeleteSetting(ctx, db.DeleteSettingParams{ScopeID: id, Key: key}); err != nil {
		return fmt.Errorf("delete setting: %w", err)
	}

	return nil
}

// SetRevision implements setting.Tx.
func (t settingTx) SetRevision(ctx context.Context, scope setting.Scope, revision int64) error {
	id, err := scopeID(ctx, t.q, scope)
	if err != nil {
		return err
	}

	params := db.UpsertSettingsRevisionParams{ScopeID: id, Revision: revision - t.inherited}
	if err := t.q.UpsertSettingsRevision(ctx, params); err != nil {
		return fmt.Errorf("upsert settings revision: %w", err)
	}

	return nil
}

// SetDigest implements setting.Tx.
func (t settingTx) SetDigest(ctx context.Context, digest string, revision int64) error {
	err := t.q.UpsertSettingsDigest(ctx, db.UpsertSettingsDigestParams{
		ScopeID: t.digestID, Revision: revision, StaticDigest: digest,
	})
	if err != nil {
		return fmt.Errorf("upsert settings digest: %w", err)
	}

	return nil
}

// Append implements setting.Tx. A transaction that holds no lock sends the
// entry to appendAuditEntry, which refuses an entry of the scope @server.
func (t settingTx) Append(ctx context.Context, e audit.Entry) error {
	if err := e.Validate(); err != nil {
		return fmt.Errorf("audit entry: %w", err)
	}

	// Defense in depth: Update checks the scope of the entry before it opens
	// the transaction. This check stays so that no entry reaches the log of a
	// scope other than the scope of the change.
	if e.Namespace != t.entryScope {
		return fmt.Errorf("%w: entry names %q, want the scope %q", audit.ErrInvalidEntry, e.Namespace, t.entryScope)
	}

	if _, err := appendAnyEntry(ctx, t.locked, t.srv, e); err != nil {
		return fmt.Errorf("append audit entry: %w", err)
	}

	return nil
}

// Load implements setting.Store.
func (st SettingStore) Load(ctx context.Context, scope setting.Scope) (setting.Stored, error) {
	offset, err := inheritedRevision(ctx, st.s.queries, scope)
	if err != nil {
		return setting.Stored{Values: nil, Revision: 0, Digest: ""}, err
	}
	tx := settingTx{q: st.s.queries, locked: auditlock.Tx{}, entryScope: "", digestID: "", inherited: offset, srv: nil}
	return tx.Load(ctx, scope)
}

// Update implements setting.Store. It runs setting.Change in one transaction
// with the audit entry. A namespace write carries the fence.
func (st SettingStore) Update(
	ctx context.Context, scope setting.Scope, fence namespace.Fence, in setting.ChangeInput,
) (setting.Result, error) {
	none := setting.Result{Resource: setting.Resource{Items: nil, Revision: 0}, Changed: nil}

	entryScope, err := settingEntryScope(scope, fence, in.Entry)
	if err != nil {
		return none, err
	}

	var result setting.Result

	change := func(open auditlock.Open, srv *serverAuditTx) error {
		q := open.Queries()

		var locked auditlock.Tx

		if !scope.IsInstallation() {
			var fenceErr error

			locked, fenceErr = auditlock.Fence(ctx, open, fence)
			if fenceErr != nil {
				return fenceErr
			}
		}

		offset, offsetErr := inheritedRevision(ctx, q, scope)
		if offsetErr != nil {
			return offsetErr
		}
		tx := settingTx{q: q, locked: locked, digestID: "", inherited: offset, srv: srv, entryScope: entryScope}
		res, changeErr := setting.Change(ctx, tx, scope, in)
		if changeErr != nil {
			return changeErr
		}

		result = res

		// The answer is stored in this transaction, so a replay of the
		// Idempotency-Key finds the result of the change or nothing.
		return finishCompletion(ctx, q, res)
	}

	// The lock order is the one of every audited write: an entry of the scope
	// @server takes the advisory lock of that scope first. No transaction
	// takes the scope lock after a namespace row, so two writes cannot
	// deadlock.
	if entryScope == audit.ServerScope {
		// Defense in depth: the guard of a sign-in path refuses "false" with no
		// identity provider, and beside a provider no password counts. This check
		// stays so that a caller with no guard cannot take the last site
		// administrator, and it does not rely on that guard.
		err = st.s.inGuardedServerAuditTx(ctx, func(tx serverAuditTx) error {
			return change(tx.open, &tx)
		})
	} else {
		err = openTx(ctx, st.s.inTx, func(open auditlock.Open) error {
			return change(open, nil)
		})
	}
	if err != nil {
		return none, err
	}

	return result, nil
}

// settingEntryScope checks the entry and the fence of a change before the
// transaction opens, and returns the audit scope that the entry names.
//
// Defense in depth: the service sets the scope of the entry, and the
// transaction checks it again. This check stays so that a caller that skips
// the service still writes nothing.
func settingEntryScope(scope setting.Scope, fence namespace.Fence, e audit.Entry) (namespace.Name, error) {
	if err := e.Validate(); err != nil {
		return "", fmt.Errorf("audit entry: %w", err)
	}

	want := audit.ServerScope

	if !scope.IsInstallation() {
		want = scope.Namespace

		if fence.Namespace != scope.Namespace {
			return "", fmt.Errorf(
				"%w: fence names %q, scope names %q",
				namespace.ErrFenced,
				fence.Namespace,
				scope.Namespace,
			)
		}
	}

	if e.Namespace != want {
		return "", fmt.Errorf("%w: entry names %q, want the scope %q", audit.ErrInvalidEntry, e.Namespace, want)
	}

	return want, nil
}

// Sync implements setting.Store.
func (st SettingStore) Sync(ctx context.Context, digest string) (int64, bool, error) {
	return st.syncDigest(ctx, st.s.inTx, serverScopeID, digest)
}

// SyncInherited implements setting.Store.
func (st SettingStore) SyncInherited(ctx context.Context, state string) error {
	// The audit chain can enter maintenance before startup records the
	// inherited revision. Only this startup record uses the control path.
	// Keep the minimum binary version check and the write guard on Sync.
	_, _, err := st.syncDigest(ctx, st.s.inMinimumTx, inheritedScopeID, state)
	return err
}

func (st SettingStore) syncDigest(ctx context.Context, run txRunner, id, digest string) (int64, bool, error) {
	var (
		revision int64
		changed  bool
	)

	err := runServerAuditTx(ctx, run, func(tx serverAuditTx) error {
		var syncErr error

		revision, changed, syncErr = setting.Sync(
			ctx,
			settingTx{
				q:          tx.q,
				locked:     auditlock.Tx{},
				srv:        &tx,
				entryScope: audit.ServerScope,
				digestID:   id,
				inherited:  0,
			},
			digest,
		)

		return syncErr
	})
	if err != nil {
		return 0, false, err
	}

	return revision, changed, nil
}
