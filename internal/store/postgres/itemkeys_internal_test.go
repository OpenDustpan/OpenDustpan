package postgres

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
)

// seedItemKey makes the namespace acme and one item key in it, and returns the
// reference of the key.
func seedItemKey(t *testing.T, s *Store) secret.ItemRef {
	t.Helper()

	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.UnixMilli(1_700_000_000_000).UTC(),
		Name:                "acme",
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	scope, err := secret.NewScope("acme", "unit-1")
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	ref, err := secret.NewItemRef(scope, secret.ItemKindPlan, "pln-1")
	if err != nil {
		t.Fatalf("item ref: %v", err)
	}

	if _, err = s.SeedItemKey(t.Context(), keyNow(t, s, ref), ns.Fence()); err != nil {
		t.Fatalf("create item key: %v", err)
	}

	return ref
}

// tamperedItemKeyRows lists changes of the only item key row that a record of
// the store never has.
func tamperedItemKeyRows() []struct{ name, update string } {
	return []struct{ name, update string }{
		{"an ID that is not an item key ID", `UPDATE item_keys SET id = 'x-1'`},
		{"an ID with a slash", `UPDATE item_keys SET id = 'ik-a/b'`},
		{"an empty scope", `UPDATE item_keys SET scope_id = ''`},
		{"a scope with a slash", `UPDATE item_keys SET scope_id = 'a/b'`},
		{"a scope with a space", `UPDATE item_keys SET scope_id = 'a b'`},
		{"an empty item", `UPDATE item_keys SET item = ''`},
		{"an item with a slash", `UPDATE item_keys SET item = 'a/b'`},
		{"an item with a parent segment", `UPDATE item_keys SET item = '..'`},
		{"an empty wrapper ID", `UPDATE item_keys SET wrapper_id = ''`},
	}
}

// TestCheckStagedItemKeys proves the restore check: it accepts the rows that
// the store wrote, and it refuses each row that a new record would not pass.
func TestCheckStagedItemKeys(t *testing.T) {
	t.Parallel()

	t.Run("a row that the store wrote passes", func(t *testing.T) {
		t.Parallel()

		s := openForSavedViews(t)
		seedItemKey(t, s)

		if err := checkStagedItemKeys(t.Context(), s.pool, currentSchema(t, s)); err != nil {
			t.Fatalf("check = %v, want nil", err)
		}
	})

	for _, tc := range tamperedItemKeyRows() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			ref := seedItemKey(t, s)

			if _, err := s.pool.Exec(t.Context(), tc.update); err != nil {
				t.Fatalf("change the row: %v", err)
			}

			err := checkStagedItemKeys(t.Context(), s.pool, currentSchema(t, s))
			if !errors.Is(err, backup.ErrCorrupt) {
				t.Fatalf("check = %v, want ErrCorrupt", err)
			}

			// The read path checks the row again, so a bad row is not served.
			if k, getErr := s.GetItemKey(t.Context(), ref); getErr == nil {
				t.Fatalf("get of a bad row = %+v, want an error", k)
			}
		})
	}
}

// TestCheckStagedItemKeysRefusesAMissingNamespace proves that a record whose
// namespace the backup does not hold is corrupt. An inner join would skip such
// a row, and the restore would bring it in.
func TestCheckStagedItemKeysRefusesAMissingNamespace(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	seedItemKey(t, s)

	// The foreign key refuses this change, so the test drops the key in its
	// own schema first.
	for _, stmt := range []string{
		`ALTER TABLE item_keys DROP CONSTRAINT item_keys_namespace_id_fkey`,
		`UPDATE item_keys SET namespace_id = 'ns-gone'`,
	} {
		if _, execErr := s.pool.Exec(t.Context(), stmt); execErr != nil {
			t.Fatalf("%s: %v", stmt, execErr)
		}
	}

	err := checkStagedItemKeys(t.Context(), s.pool, currentSchema(t, s))
	if !errors.Is(err, backup.ErrCorrupt) || !strings.Contains(fmt.Sprint(err), "has no namespace") {
		t.Fatalf("check = %v, want the refusal of a record with no namespace", err)
	}
}

// seedTwoNamespaces makes the namespace acme with one item key, and the
// namespace other. It returns the key of acme and a reference in other.
func seedTwoNamespaces(t *testing.T, s *Store) (secret.ItemKey, secret.ItemRef) {
	t.Helper()

	ref := seedItemKey(t, s)

	other := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.UnixMilli(1_700_000_000_000).UTC(),
		Name:                "other",
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(t.Context(), other); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	scope, err := secret.NewScope("other", "unit-1")
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	otherRef, err := secret.NewItemRef(scope, secret.ItemKindPlan, "pln-9")
	if err != nil {
		t.Fatalf("item ref: %v", err)
	}

	stored, err := s.GetItemKey(t.Context(), ref)
	if err != nil {
		t.Fatalf("get item key: %v", err)
	}

	return stored, otherRef
}

// TestItemKeyStoreRefusesHostileCreate proves the checks of the store, which
// hold when a caller skipped its own: a record of another namespace than the
// fence, an invalid record, and a record created shredded.
func TestItemKeyStoreRefusesHostileCreate(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	stored, otherRef := seedTwoNamespaces(t, s)

	acme := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	good := secret.ItemKey{
		CreatedAt: stored.CreatedAt, ShreddedAt: time.Time{}, Ref: stored.Ref, ID: secret.NewItemKeyID(),
		WrapperID: "builtin-2", Blob: stored.Blob,
	}

	for _, tc := range refusedItemKeys(otherRef, acme) {
		err := storeRecord(t, s, tc.key(good), tc.fence)
		if !errors.Is(err, tc.wanted) {
			t.Errorf("%s: create = %v, want %v", tc.name, err, tc.wanted)
		}
	}

	// None of the refused calls changed the record that the store wrote.
	got, err := s.GetItemKey(t.Context(), stored.Ref)
	if err != nil || got.Shredded() || got.ID != stored.ID || got.WrapperID != stored.WrapperID {
		t.Fatalf("record after the refused creates = %+v, %v; want the first record, live", got, err)
	}
}

// TestItemKeyStoreRefusesHostileShredAndList proves that a shred names the
// namespace of its fence, needs a time, and that a page of a list is bounded.
func TestItemKeyStoreRefusesHostileShredAndList(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	stored, otherRef := seedTwoNamespaces(t, s)
	acme := namespace.Fence{Namespace: "acme", FailoverVersion: 1}

	_, err := s.ShredItemKey(t.Context(), otherRef, time.UnixMilli(5), acme)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("shred of a record of another namespace under the fence of acme = %v, want ErrFenced", err)
	}

	_, err = s.ShredItemKey(t.Context(), stored.Ref, time.Time{}, acme)
	if !errors.Is(err, secret.ErrInvalidItemRef) {
		t.Errorf("shred with no time = %v, want ErrInvalidItemRef", err)
	}

	for _, limit := range []int{0, -1, 1001} {
		_, err = s.ListItemKeys(t.Context(), stored.Ref.Scope, "", limit)
		if !errors.Is(err, secret.ErrInvalidItemRef) {
			t.Errorf("list with limit %d = %v, want ErrInvalidItemRef", limit, err)
		}
	}

	got, err := s.GetItemKey(t.Context(), stored.Ref)
	if err != nil || got.Shredded() {
		t.Fatalf("record after the refused calls = %+v, %v; want it live", got, err)
	}
}

// storeRecord sends k straight to the write of the record in a transaction under
// fence, as if the constructor of a prepared key had checked nothing.
func storeRecord(t *testing.T, s *Store, k secret.ItemKey, fence namespace.Fence) error {
	t.Helper()

	started := databaseTime(t, s)

	return jobRunner{s: s}.Write(t.Context(), fence, func(tx jobstore.Tx) error {
		keys, ok := tx.ItemKeys(fence).(itemKeyTx)
		if !ok {
			t.Fatal("the transaction has no item key part of this store")
		}

		_, err := keys.createRecord(t.Context(), k, started)

		return err
	})
}

// refusedItemKey is a create of an item key that the store refuses.
type refusedItemKey struct {
	name   string
	key    func(k secret.ItemKey) secret.ItemKey
	fence  namespace.Fence
	wanted error
}

// refusedItemKeys lists the creates that the store refuses: a record of other
// as the reference, and the records that are not valid, under the fence acme.
func refusedItemKeys(other secret.ItemRef, acme namespace.Fence) []refusedItemKey {
	change := func(fn func(k *secret.ItemKey)) func(k secret.ItemKey) secret.ItemKey {
		return func(k secret.ItemKey) secret.ItemKey {
			fn(&k)

			return k
		}
	}

	return []refusedItemKey{
		{
			"a record of another namespace than the fence", change(func(k *secret.ItemKey) { k.Ref = other }), acme,
			namespace.ErrFenced,
		},
		{
			"a record with an ID that is not a key ID", change(func(k *secret.ItemKey) { k.ID = "x" }), acme,
			secret.ErrInvalidItemRef,
		},
		{
			"a record with no wrapper", change(func(k *secret.ItemKey) { k.WrapperID = "" }), acme,
			secret.ErrInvalidItemRef,
		},
		{
			"a record created shredded", change(func(k *secret.ItemKey) { k.ShreddedAt = time.UnixMilli(1) }), acme,
			secret.ErrInvalidItemRef,
		},
		{
			"a record with no creation time", change(func(k *secret.ItemKey) { k.CreatedAt = time.Time{} }), acme,
			secret.ErrInvalidItemRef,
		},
		{
			"a record of an unknown kind", change(func(k *secret.ItemKey) { k.Ref.Kind = "other" }), acme,
			secret.ErrInvalidItemRef,
		},
		{
			"a record with no blob version", change(func(k *secret.ItemKey) { k.Blob.Version = 0 }), acme,
			secret.ErrInvalidItemRef,
		},
		{
			"a record with a huge blob version",
			change(func(k *secret.ItemKey) { k.Blob.Version = secret.MaxItemKeyVersion + 1 }),
			acme,
			secret.ErrInvalidItemRef,
		},
		{
			"a record with no blob size", change(func(k *secret.ItemKey) { k.Blob.Size = 0 }), acme,
			secret.ErrInvalidItemRef,
		},
		{
			"a record with a huge blob size",
			change(func(k *secret.ItemKey) { k.Blob.Size = secret.MaxWrappedItemKeyBytes + 1 }),
			acme,
			secret.ErrInvalidItemRef,
		},
		{
			"a record with no attempt part", change(func(k *secret.ItemKey) { k.Blob.Attempt = "" }), acme,
			secret.ErrInvalidItemRef,
		},
		{
			"a record with a short attempt part", change(func(k *secret.ItemKey) { k.Blob.Attempt = "abc" }), acme,
			secret.ErrInvalidItemRef,
		},
		{
			"a record with an attempt part in upper case",
			change(func(k *secret.ItemKey) { k.Blob.Attempt = "ABCDEFGHIJ0123456789" }),
			acme,
			secret.ErrInvalidItemRef,
		},
		{
			"a record with an attempt part with a slash",
			change(func(k *secret.ItemKey) { k.Blob.Attempt = "abcdefghij/123456789" }),
			acme,
			secret.ErrInvalidItemRef,
		},
		{
			"a record with an attempt part with a line end",
			change(func(k *secret.ItemKey) { k.Blob.Attempt = "abcdefghij\n123456789" }),
			acme,
			secret.ErrInvalidItemRef,
		},
	}
}

// TestItemKeyBackupNamesTheAttemptKey proves that the backup names the blob
// key of a record with its attempt part, so a backup copies the blob that the
// record names and no other attempt.
func TestItemKeyBackupNamesTheAttemptKey(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		update string
		suffix func(k secret.ItemKey) string
	}{
		{
			name: "a record of the first version", update: "",
			suffix: func(k secret.ItemKey) string { return "/v1-" + k.Blob.Attempt },
		},
		{
			name: "a record of a rewrap", update: `UPDATE item_keys SET blob_version = 3`,
			suffix: func(k secret.ItemKey) string { return "/v3-" + k.Blob.Attempt },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			k := seedRowOfLayout(t, s, tc.update)

			if err := checkStagedItemKeys(t.Context(), s.pool, currentSchema(t, s)); err != nil {
				t.Fatalf("check = %v, want nil", err)
			}

			want := "/item-keys/" + string(k.ID) + tc.suffix(k)

			live := liveBlobRefs(t, s)

			staged, err := stagingBlobRefs(t.Context(), s.pool, currentSchema(t, s))
			if err != nil {
				t.Fatalf("staged blob refs: %v", err)
			}

			if l, st := countKeySuffix(live, want), countKeySuffix(staged, want); l != 1 || st != 1 {
				t.Errorf("blob key %q: %d live and %d staged references, want 1 and 1", want, l, st)
			}
		})
	}
}

// liveBlobRefs returns the keys of the blob references of the live backup
// query.
func liveBlobRefs(t *testing.T, s *Store) []backup.BlobRef {
	t.Helper()

	rows, err := s.queries.BackupBlobs(t.Context())
	if err != nil {
		t.Fatalf("backup blobs: %v", err)
	}

	live := make([]backup.BlobRef, 0, len(rows))
	for i := range rows {
		live = append(live, backup.BlobRef{Key: rows[i].ContentKey, MD5: [16]byte{}, Size: 0, Sealed: false})
	}

	return live
}

// seedRowOfLayout seeds one item key, runs update on its row, and returns
// the record that the store reads back.
func seedRowOfLayout(t *testing.T, s *Store, update string) secret.ItemKey {
	t.Helper()

	ref := seedItemKey(t, s)

	if update != "" {
		if _, err := s.pool.Exec(t.Context(), update); err != nil {
			t.Fatalf("change the row: %v", err)
		}
	}

	k, err := s.GetItemKey(t.Context(), ref)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	return k
}

// countKeySuffix counts the references whose key ends with suffix.
func countKeySuffix(refs []backup.BlobRef, suffix string) int {
	n := 0

	for i := range refs {
		if strings.HasSuffix(refs[i].Key, suffix) {
			n++
		}
	}

	return n
}

// TestItemKeyAttemptColumnRefusesABadLength proves the check of the column:
// the database refuses an attempt part that is not 20 lowercase ASCII letters
// and digits, also an empty one and one that names another path, when a write
// skips every check of the store.
func TestItemKeyAttemptColumnRefusesABadLength(t *testing.T) {
	t.Parallel()

	for _, update := range []string{
		`UPDATE item_keys SET blob_attempt = ''`,
		`UPDATE item_keys SET blob_attempt = 'abc'`,
		`UPDATE item_keys SET blob_attempt = 'abcdefghij01234567890'`,
		`UPDATE item_keys SET blob_attempt = 'ABCDEFGHIJ0123456789'`,
		`UPDATE item_keys SET blob_attempt = 'aaaaaaaaaaaaaaaaa/x1'`,
		`UPDATE item_keys SET blob_attempt = 'aaaaaaaaaaaaaaaaa..1'`,
	} {
		s := openForSavedViews(t)
		seedItemKey(t, s)

		if _, err := s.pool.Exec(t.Context(), update); err == nil {
			t.Errorf("%s succeeded, want a refusal of the column check", update)
		}
	}
}

// TestItemKeyTransactionTimeoutEndsALateTransaction proves the deadline of the
// database alone: a transaction that sets the timeout of the attempt deadline
// and then stays open past it does not commit, with no deadline on the context
// and no check of the server before the commit.
func TestItemKeyTransactionTimeoutEndsALateTransaction(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	ref := seedItemKey(t, s)

	k, err := s.GetItemKey(t.Context(), ref)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	fence := namespace.Fence{Namespace: ref.Scope.Namespace, FailoverVersion: 1}

	err = s.inFencedTx(t.Context(), fence, func(q *db.Queries) error {
		if _, setErr := q.SetTransactionTimeout(t.Context(), 200); setErr != nil {
			return setErr
		}

		params := db.ShredItemKeyParams{
			ShreddedAtMs: 1_700_000_000_001, ScopeID: ref.Scope.ID, Kind: string(ref.Kind),
			Item: ref.Item, Namespace: ref.Scope.Namespace.String(),
		}

		if _, shredErr := q.ShredItemKey(t.Context(), params); shredErr != nil {
			return shredErr
		}

		timer := time.NewTimer(time.Second)
		defer timer.Stop()

		select {
		case <-timer.C:
		case <-t.Context().Done():
		}

		return nil
	})
	if err == nil {
		t.Fatal("a transaction past its timeout committed")
	}

	got, err := s.GetItemKey(t.Context(), ref)
	if err != nil || got.Shredded() || got.ID != k.ID {
		t.Errorf("record after the late transaction = %+v, %v, want the record unchanged", got, err)
	}
}

// TestTheDatabaseEndsALateJobWrite proves that the write of a record arms the
// deadline of the database in a write transaction of the job stores: a later
// write through the transaction after the deadline fails, and the record that was
// written in time goes with the transaction.
//
// The clock of the store stands still, 200 ms before the deadline of the
// context. So the database gets 200 ms from the moment that it sets the
// timeout, however slow the start of the transaction is, and no check of the
// server sees the end: only the database can stop the write. The real deadline
// of the context is a minute away, and the late write uses a context with none.
func TestTheDatabaseEndsALateJobWrite(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	s := openForSavedViews(t)
	s.logger = slog.New(slog.NewTextHandler(&logs, nil))
	ref := seedItemKey(t, s)
	late := lateItemKey(t, ref)
	first := late
	first.Ref.Item = "pln-in-time"
	firstKey, lateKey := keyNow(t, s, first.Ref), keyNow(t, s, late.Ref)
	fence := namespace.Fence{Namespace: ref.Scope.Namespace, FailoverVersion: 1}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	deadline, _ := ctx.Deadline()

	SetNowForTest(s, func() time.Time { return deadline.Add(-200 * time.Millisecond) })

	var (
		began    bool
		writeErr error
	)

	err := jobRunner{s: s}.Write(ctx, fence, func(tx jobstore.Tx) error {
		began = true

		keys := tx.ItemKeys(fence)
		if _, err := keys.CreateItemKey(ctx, firstKey); err != nil {
			t.Fatalf("write in time: %v", err)
		}

		waitPast(600 * time.Millisecond)

		_, writeErr = keys.CreateItemKey(context.WithoutCancel(ctx), lateKey)

		return writeErr
	})
	if !began {
		t.Fatalf("the transaction did not start, so no late write ran: %v", err)
	}

	if writeErr == nil || !errors.Is(err, secret.ErrItemKeyAttemptExpired) {
		t.Fatalf("a write after the deadline = %v, transaction = %v, want both to fail, the transaction "+
			"with ErrItemKeyAttemptExpired", writeErr, err)
	}

	if strings.Contains(logs.String(), "write reached its time limit") {
		t.Error("the log attributed the item key deadline to the namespace hold limit")
	}

	for _, ref := range []secret.ItemRef{first.Ref, late.Ref} {
		if _, getErr := s.GetItemKey(t.Context(), ref); !errors.Is(getErr, secret.ErrKeyNotFound) {
			t.Errorf("a late transaction left the record of %s: err = %v", ref, getErr)
		}
	}
}

// databaseTime returns the time on the clock of the database. A case can run on a
// fake clock of the process.
func databaseTime(t *testing.T, s *Store) time.Time {
	t.Helper()

	at, err := s.DatabaseNow(t.Context())
	if err != nil {
		t.Fatalf("clock of the database: %v", err)
	}

	return at
}

// keyNow returns a prepared key of ref that starts now by the clock of the
// database.
func keyNow(t *testing.T, s *Store, ref secret.ItemRef) secret.PreparedItemKey {
	t.Helper()

	return secrettest.PreparedKeyStarted(t, ref, databaseTime(t, s), secret.ItemKeyAttemptDeadline)
}

// lateItemKey returns a new record in the namespace of ref, for another item.
func lateItemKey(t *testing.T, ref secret.ItemRef) secret.ItemKey {
	t.Helper()

	other, err := secret.NewItemRef(ref.Scope, ref.Kind, "pln-late")
	if err != nil {
		t.Fatalf("item ref: %v", err)
	}

	return secret.ItemKey{
		CreatedAt: time.UnixMilli(1_700_000_000_000).UTC(), ShreddedAt: time.Time{}, Ref: other,
		ID: secret.NewItemKeyID(), WrapperID: "builtin-1",
		Blob: secret.ItemKeyBlobInfo{Version: 1, Size: 60, MD5: [16]byte{1, 2, 3}, Attempt: "abcdefghij0123456789"},
	}
}

// waitPast waits for d.
func waitPast(d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()

	<-timer.C
}
