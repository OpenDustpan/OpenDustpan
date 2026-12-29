package secrettest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// ItemKeyStore is the fixture of the item key suites: namespaces for the fence,
// the secret.ItemKeyIndex under test, and a seed of its records.
type ItemKeyStore interface {
	namespace.Store
	secret.ItemKeyIndex
	// SeedItemKey stores the record of p with no item. It belongs to the fixture
	// and not to the port: in a server, only a store method that creates an item
	// writes a record. A fixture runs it in the transaction that the store uses
	// for a new item, with the same checks: the fence, the namespace of the
	// record, and the deadline of p before the write and before the commit. So
	// a fixture holds no record that the server refuses. It returns the stored
	// record, which is the first one for a second seed of an item, and
	// secret.ErrShredded with the stored record when that one is shredded.
	SeedItemKey(ctx context.Context, p secret.PreparedItemKey, fence namespace.Fence) (secret.ItemKey, error)
}

// ItemKeyFactory returns a fresh, empty store for one subtest.
type ItemKeyFactory func(t *testing.T) ItemKeyStore

// RunItemKeys runs the conformance suite for secret.ItemKeyIndex
// against the stores that newStore returns:
//
//	func TestItemKeyConformance(t *testing.T) {
//		t.Parallel()
//		secrettest.RunItemKeys(t, func(t *testing.T) secrettest.ItemKeyStore { return newMyStore(t) })
//	}
func RunItemKeys(t *testing.T, newStore ItemKeyFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, s ItemKeyStore)
		name string
	}{
		{name: "create then get returns the same record", test: testItemKeyCreateGet},
		{name: "a second seed returns the first record", test: testItemKeyCreateTwice},
		{name: "get of a missing record is ErrKeyNotFound", test: testItemKeyMissing},
		{name: "the read with the time answers as get, with and without a record", test: testItemKeyNow},
		{name: "kinds and items of one scope have their own keys", test: testItemKeyDistinctRefs},
		{name: "shred marks the record and get answers ErrShredded", test: testItemKeyShred},
		{name: "a second shred keeps the first shred time", test: testItemKeyShredTwice},
		{name: "a seed after a shred is ErrShredded", test: testItemKeyCreateAfterShred},
		{name: "shred of a missing record is ErrKeyNotFound", test: testItemKeyShredMissing},
		{name: "a stale fence refuses create and shred", test: testItemKeyFenced},
		{name: "a valid fence of another namespace refuses create and shred", test: testItemKeyOtherNamespaceFence},
		{name: "a prepared key whose deadline passed writes no record", test: testItemKeyLatePrepared},
		{
			name: "an attempt outside its window by the clock of the database writes no record",
			test: testItemKeyAttemptWindow,
		},
		{name: "the zero value of a prepared key is refused", test: testItemKeyZeroPrepared},
		{name: "list pages the records of one scope by ID", test: testItemKeyList},
		{name: "wrapper IDs leave out shredded records", test: testItemKeyWrapperIDs},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// itemKeyTime() returns the fixed creation time of the records of the suite.
func itemKeyTime() time.Time {
	return time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC)
}

// itemKeyFenceVersion is the failover version of the namespace of the
// suite. A fence with a lower version is stale.
const itemKeyFenceVersion = 2

// itemKeyNamespace creates the namespace "acme" and returns its fence.
func itemKeyNamespace(t *testing.T, s ItemKeyStore) namespace.Fence {
	t.Helper()

	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           itemKeyTime(),
		Name:                "acme",
		PrimaryInstallation: "local",
		FailoverVersion:     itemKeyFenceVersion,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	return namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion}
}

// itemRef returns a valid reference in the namespace "acme".
func itemRef(t *testing.T, scopeID string, kind secret.ItemKind, item string) secret.ItemRef {
	t.Helper()

	scope, err := secret.NewScope("acme", scopeID)
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	ref, err := secret.NewItemRef(scope, kind, item)
	if err != nil {
		t.Fatalf("item ref: %v", err)
	}

	return ref
}

// newItemKeyAt returns a record of ref that is not stored yet, with the creation
// time at.
func newItemKeyAt(ref secret.ItemRef, wrapperID string, at time.Time) secret.ItemKey {
	return secret.ItemKey{
		CreatedAt:  at,
		ShreddedAt: time.Time{},
		Ref:        ref,
		ID:         secret.NewItemKeyID(),
		WrapperID:  wrapperID,
		Blob: secret.ItemKeyBlobInfo{
			Version: 1,
			Size:    60,
			MD5:     [16]byte{1, 2, 3},
			Attempt: "abcdefghij0123456789",
		},
	}
}

// mustCreateItemKey stores a record of ref and returns it.
func mustCreateItemKey(
	t *testing.T, s ItemKeyStore, fence namespace.Fence, ref secret.ItemRef, wrapperID string,
) secret.ItemKey {
	t.Helper()

	got, err := s.SeedItemKey(t.Context(), preparedKeyOf(t, ref, wrapperID, secret.ItemKeyAttemptDeadline), fence)
	if err != nil {
		t.Fatalf("create item key %s: %v", ref, err)
	}

	return got
}

// sameItemKey compares two records by their fields, with times compared
// as instants.
func sameItemKey(a, b secret.ItemKey) bool {
	return a.ID == b.ID && a.Ref == b.Ref && a.WrapperID == b.WrapperID &&
		a.CreatedAt.Equal(b.CreatedAt) && a.ShreddedAt.Equal(b.ShreddedAt) && a.Blob == b.Blob
}

func testItemKeyCreateGet(t *testing.T, s ItemKeyStore) {
	t.Helper()
	fence := itemKeyNamespace(t, s)
	ref := itemRef(t, "stk-one", secret.ItemKindState, "upd-1")

	created := mustCreateItemKey(t, s, fence, ref, "builtin-1")
	if created.Shredded() {
		t.Fatal("a new record is shredded")
	}

	got, err := s.GetItemKey(t.Context(), ref)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	if !sameItemKey(got, created) {
		t.Errorf("get = %+v, want %+v", got, created)
	}
}

func testItemKeyCreateTwice(t *testing.T, s ItemKeyStore) {
	t.Helper()
	fence := itemKeyNamespace(t, s)
	ref := itemRef(t, "stk-one", secret.ItemKindState, "upd-1")

	first := mustCreateItemKey(t, s, fence, ref, "builtin-1")

	second, err := s.SeedItemKey(t.Context(), PreparedKey(t, ref), fence)
	if err != nil {
		t.Fatalf("second create: %v", err)
	}

	if second.ID != first.ID {
		t.Errorf("second create ID = %s, want the first ID %s", second.ID, first.ID)
	}
}

func testItemKeyMissing(t *testing.T, s ItemKeyStore) {
	t.Helper()
	itemKeyNamespace(t, s)

	_, err := s.GetItemKey(t.Context(), itemRef(t, "stk-one", secret.ItemKindState, "upd-1"))
	if !errors.Is(err, secret.ErrKeyNotFound) {
		t.Errorf("get missing err = %v, want ErrKeyNotFound", err)
	}
}

func testItemKeyDistinctRefs(t *testing.T, s ItemKeyStore) {
	t.Helper()
	fence := itemKeyNamespace(t, s)

	refs := []secret.ItemRef{
		itemRef(t, "ws-one", secret.ItemKindState, "sv-1"),
		itemRef(t, "ws-one", secret.ItemKindState, "sv-2"),
		itemRef(t, "ws-one", secret.ItemKindPlan, "sv-1"),
		itemRef(t, "ws-one", secret.ItemKindJobLog, "sv-1"),
		itemRef(t, "ws-two", secret.ItemKindState, "sv-1"),
	}

	seen := map[secret.ItemKeyID]bool{}

	for _, ref := range refs {
		k := mustCreateItemKey(t, s, fence, ref, "builtin-1")
		if seen[k.ID] {
			t.Errorf("%s shares the key %s with another reference", ref, k.ID)
		}

		seen[k.ID] = true
	}
}

func testItemKeyShred(t *testing.T, s ItemKeyStore) {
	t.Helper()
	fence := itemKeyNamespace(t, s)
	ref := itemRef(t, "stk-one", secret.ItemKindState, "upd-1")
	created := mustCreateItemKey(t, s, fence, ref, "builtin-1")
	at := itemKeyTime().Add(time.Hour)

	shredded, err := s.ShredItemKey(t.Context(), ref, at, fence)
	if err != nil {
		t.Fatalf("shred: %v", err)
	}

	if shredded.ID != created.ID || !shredded.ShreddedAt.Equal(at) {
		t.Errorf("shred = %+v, want ID %s shredded at %v", shredded, created.ID, at)
	}

	got, err := s.GetItemKey(t.Context(), ref)
	if !errors.Is(err, secret.ErrShredded) {
		t.Fatalf("get after shred err = %v, want ErrShredded", err)
	}

	if got.ID != created.ID || !got.ShreddedAt.Equal(at) {
		t.Errorf("get after shred = %+v, want the shredded record", got)
	}
}

func testItemKeyShredTwice(t *testing.T, s ItemKeyStore) {
	t.Helper()
	fence := itemKeyNamespace(t, s)
	ref := itemRef(t, "stk-one", secret.ItemKindState, "upd-1")
	mustCreateItemKey(t, s, fence, ref, "builtin-1")
	first := itemKeyTime().Add(time.Hour)

	if _, err := s.ShredItemKey(t.Context(), ref, first, fence); err != nil {
		t.Fatalf("first shred: %v", err)
	}

	again, err := s.ShredItemKey(t.Context(), ref, first.Add(time.Hour), fence)
	if err != nil {
		t.Fatalf("second shred: %v", err)
	}

	if !again.ShreddedAt.Equal(first) {
		t.Errorf("second shred time = %v, want the first %v", again.ShreddedAt, first)
	}
}

func testItemKeyCreateAfterShred(t *testing.T, s ItemKeyStore) {
	t.Helper()
	fence := itemKeyNamespace(t, s)
	ref := itemRef(t, "stk-one", secret.ItemKindState, "upd-1")
	created := mustCreateItemKey(t, s, fence, ref, "builtin-1")

	if _, err := s.ShredItemKey(t.Context(), ref, itemKeyTime().Add(time.Hour), fence); err != nil {
		t.Fatalf("shred: %v", err)
	}

	got, err := s.SeedItemKey(t.Context(), PreparedKey(t, ref), fence)
	if !errors.Is(err, secret.ErrShredded) {
		t.Fatalf("create after shred err = %v, want ErrShredded", err)
	}

	if got.ID != created.ID {
		t.Errorf("create after shred ID = %s, want the shredded record %s", got.ID, created.ID)
	}
}

func testItemKeyShredMissing(t *testing.T, s ItemKeyStore) {
	t.Helper()
	fence := itemKeyNamespace(t, s)

	_, err := s.ShredItemKey(
		t.Context(),
		itemRef(t, "stk-one", secret.ItemKindState, "upd-1"),
		itemKeyTime(),
		fence,
	)
	if !errors.Is(err, secret.ErrKeyNotFound) {
		t.Errorf("shred missing err = %v, want ErrKeyNotFound", err)
	}
}

func testItemKeyFenced(t *testing.T, s ItemKeyStore) {
	t.Helper()
	fence := itemKeyNamespace(t, s)
	stale := namespace.Fence{Namespace: fence.Namespace, FailoverVersion: fence.FailoverVersion - 1}
	ref := itemRef(t, "stk-one", secret.ItemKindState, "upd-1")

	_, err := s.SeedItemKey(t.Context(), PreparedKey(t, ref), stale)
	if !errors.Is(
		err,
		namespace.ErrFenced,
	) {
		t.Errorf("create with a stale fence err = %v, want ErrFenced", err)
	}

	if _, err := s.GetItemKey(t.Context(), ref); !errors.Is(err, secret.ErrKeyNotFound) {
		t.Errorf("a fenced create left a record: err = %v", err)
	}

	mustCreateItemKey(t, s, fence, ref, "builtin-1")

	if _, err := s.ShredItemKey(t.Context(), ref, itemKeyTime(), stale); !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("shred with a stale fence err = %v, want ErrFenced", err)
	}

	if _, err := s.GetItemKey(t.Context(), ref); err != nil {
		t.Errorf("a fenced shred changed the record: err = %v", err)
	}
}

func testItemKeyList(t *testing.T, s ItemKeyStore) {
	t.Helper()
	fence := itemKeyNamespace(t, s)

	want := make([]secret.ItemKeyID, 0, 3)

	for _, item := range []string{"sv-1", "sv-2", "sv-3"} {
		want = append(
			want,
			mustCreateItemKey(t, s, fence, itemRef(t, "ws-one", secret.ItemKindState, item), "builtin-1").ID,
		)
	}

	mustCreateItemKey(t, s, fence, itemRef(t, "ws-two", secret.ItemKindState, "sv-1"), "builtin-1")

	_, err := s.ShredItemKey(
		t.Context(),
		itemRef(t, "ws-one", secret.ItemKindState, "sv-2"),
		itemKeyTime(),
		fence,
	)
	if err != nil {
		t.Fatalf("shred: %v", err)
	}

	slices.Sort(want)

	scope, err := secret.NewScope("acme", "ws-one")
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	first, err := s.ListItemKeys(t.Context(), scope, "", 2)
	if err != nil {
		t.Fatalf("list first page: %v", err)
	}

	rest, err := s.ListItemKeys(t.Context(), scope, first[len(first)-1].ID, 2)
	if err != nil {
		t.Fatalf("list second page: %v", err)
	}

	items := slices.Concat(first, rest)
	got := make([]secret.ItemKeyID, 0, len(items))
	for i := range items {
		k := items[i]
		got = append(got, k.ID)
	}

	if !slices.Equal(got, want) {
		t.Errorf("listed IDs = %v, want %v (shredded records included, other scopes left out)", got, want)
	}
}

func testItemKeyWrapperIDs(t *testing.T, s ItemKeyStore) {
	t.Helper()
	fence := itemKeyNamespace(t, s)

	empty, err := s.ListItemKeyWrapperIDs(t.Context())
	if err != nil || len(empty) != 0 {
		t.Fatalf("wrapper IDs of an empty store = %v, %v, want none", empty, err)
	}

	mustCreateItemKey(t, s, fence, itemRef(t, "ws-one", secret.ItemKindState, "sv-1"), "builtin-b")
	mustCreateItemKey(t, s, fence, itemRef(t, "ws-one", secret.ItemKindState, "sv-2"), "builtin-a")
	mustCreateItemKey(t, s, fence, itemRef(t, "ws-one", secret.ItemKindPlan, "pln-1"), "builtin-a")
	gone := itemRef(t, "ws-one", secret.ItemKindJobLog, "job-1")
	mustCreateItemKey(t, s, fence, gone, "builtin-old")

	if _, shredErr := s.ShredItemKey(t.Context(), gone, itemKeyTime(), fence); shredErr != nil {
		t.Fatalf("shred: %v", shredErr)
	}

	got, err := s.ListItemKeyWrapperIDs(t.Context())
	if err != nil {
		t.Fatalf("wrapper IDs: %v", err)
	}

	if want := []string{"builtin-a", "builtin-b"}; !slices.Equal(got, want) {
		t.Errorf("wrapper IDs = %v, want %v", got, want)
	}
}

// otherItemKeyFence creates the namespace "other" and returns its current
// fence, which is valid for "other" and for no other namespace.
func otherItemKeyFence(t *testing.T, s ItemKeyStore) namespace.Fence {
	t.Helper()

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: itemKeyTime(), Name: "other", PrimaryInstallation: "local",
		FailoverVersion: itemKeyFenceVersion, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace other: %v", err)
	}

	return ns.Fence()
}

// testItemKeyOtherNamespaceFence sends the hostile call straight to the store:
// the fence is current, but it names another namespace than the record. The
// failover version check of the fence passes, so only the check of the
// namespace of the record refuses the call.
func testItemKeyOtherNamespaceFence(t *testing.T, s ItemKeyStore) {
	t.Helper()
	acme := itemKeyNamespace(t, s)
	other := otherItemKeyFence(t, s)
	ref := itemRef(t, "stk-one", secret.ItemKindState, "upd-1")

	_, err := s.SeedItemKey(t.Context(), PreparedKey(t, ref), other)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("seed under the fence of another namespace err = %v, want ErrFenced", err)
	}

	if _, err = s.GetItemKey(t.Context(), ref); !errors.Is(err, secret.ErrKeyNotFound) {
		t.Errorf("a refused create left a record: err = %v", err)
	}

	mustCreateItemKey(t, s, acme, ref, "builtin-1")

	if _, err = s.ShredItemKey(t.Context(), ref, itemKeyTime(), other); !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("shred under the fence of another namespace err = %v, want ErrFenced", err)
	}

	if _, err = s.GetItemKey(t.Context(), ref); err != nil {
		t.Errorf("a refused shred changed the record: err = %v", err)
	}
}

// testItemKeyLatePrepared sends a prepared key whose deadline passed before the
// write.
func testItemKeyLatePrepared(t *testing.T, s ItemKeyStore) {
	t.Helper()
	fence := itemKeyNamespace(t, s)
	ref := itemRef(t, "stk-one", secret.ItemKindState, "upd-late-key")

	_, err := s.SeedItemKey(t.Context(), PreparedKeyFor(t, ref, -time.Second), fence)
	if !errors.Is(err, secret.ErrItemKeyAttemptExpired) {
		t.Errorf("write of a late key = %v, want ErrItemKeyAttemptExpired", err)
	}

	if _, getErr := s.GetItemKey(t.Context(), ref); !errors.Is(getErr, secret.ErrKeyNotFound) {
		t.Errorf("a late key left a record: err = %v", getErr)
	}
}

// keyNow returns the time on the clock of the database.
func keyNow(t *testing.T, s ItemKeyStore, ref secret.ItemRef) time.Time {
	t.Helper()

	_, now, err := s.GetItemKeyNow(t.Context(), ref)
	if err != nil && !errors.Is(err, secret.ErrKeyNotFound) && !errors.Is(err, secret.ErrShredded) {
		t.Fatalf("read the clock of the database: %v", err)
	}

	return now
}

// testItemKeyAttemptWindow sends prepared keys straight to the store, each with a
// fresh deadline of the process and a start that no attempt in time has.
func testItemKeyAttemptWindow(t *testing.T, s ItemKeyStore) {
	t.Helper()
	fence := itemKeyNamespace(t, s)

	const day = 25 * time.Hour

	now := keyNow(t, s, itemRef(t, "stk-one", secret.ItemKindState, "upd-clock"))

	for name, started := range map[string]time.Time{
		"upd-no-start":     {},
		"upd-near-future":  now.Add(time.Minute),
		"upd-far-future":   now.Add(day),
		"upd-past-the-end": now.Add(-secret.ItemKeyAttemptDeadline - time.Second),
		"upd-day-old":      now.Add(-day),
	} {
		ref := itemRef(t, "stk-one", secret.ItemKindState, name)

		_, err := s.SeedItemKey(t.Context(), PreparedKeyStarted(t, ref, started, secret.ItemKeyAttemptDeadline), fence)
		if !errors.Is(err, secret.ErrItemKeyAttemptExpired) || !errors.Is(err, blob.ErrAttemptExpired) {
			t.Errorf("%s: write = %v, want ErrItemKeyAttemptExpired and blob.ErrAttemptExpired", name, err)
		}

		if _, getErr := s.GetItemKey(t.Context(), ref); !errors.Is(getErr, secret.ErrKeyNotFound) {
			t.Errorf("%s: the refused write left a record: err = %v", name, getErr)
		}
	}

	ref := itemRef(t, "stk-one", secret.ItemKindState, "upd-in-time")
	young := now.Add(-secret.ItemKeyAttemptDeadline + time.Minute)

	key := PreparedKeyStarted(t, ref, young, secret.ItemKeyAttemptDeadline)

	if _, err := s.SeedItemKey(t.Context(), key, fence); err != nil {
		t.Errorf("write of an attempt in time: %v", err)
	}
}

// testItemKeyNow compares the read with the time to the plain read: with no
// record, with a record and with a shredded record. The time is there each time.
func testItemKeyNow(t *testing.T, s ItemKeyStore) {
	t.Helper()
	fence := itemKeyNamespace(t, s)
	ref := itemRef(t, "stk-one", secret.ItemKindState, "upd-now")
	last := keyNow(t, s, ref)

	check := func(name string, want error) {
		plain, plainErr := s.GetItemKey(t.Context(), ref)
		got, now, err := s.GetItemKeyNow(t.Context(), ref)

		if !errors.Is(err, want) || !errors.Is(plainErr, want) || !sameItemKey(got, plain) {
			t.Errorf("%s: read with the time = %+v, %v, plain read = %+v, %v, want the same and %v",
				name, got, err, plain, plainErr, want)
		}

		if now.IsZero() || now.Before(last) {
			t.Errorf("%s: time = %s, want a time from %s on", name, now, last)
		}

		last = now
	}

	check("no record", secret.ErrKeyNotFound)

	if _, err := s.SeedItemKey(t.Context(), PreparedKey(t, ref), fence); err != nil {
		t.Fatalf("seed item key: %v", err)
	}

	check("a record", nil)

	// The record of an item is not the answer for another item or namespace.
	for _, other := range []secret.ItemRef{
		itemRef(t, "stk-one", secret.ItemKindState, "upd-other"), itemRef(t, "stk-two", secret.ItemKindState, "upd-now"),
		itemRef(t, "stk-one", secret.ItemKindPlan, "upd-now"),
	} {
		if _, now, err := s.GetItemKeyNow(t.Context(), other); !errors.Is(err, secret.ErrKeyNotFound) || now.IsZero() {
			t.Errorf("read of %s = %s, %v, want ErrKeyNotFound and a time", other, now, err)
		}
	}

	if _, err := s.ShredItemKey(t.Context(), ref, itemKeyTime(), fence); err != nil {
		t.Fatalf("shred item key: %v", err)
	}

	check("a shredded record", secret.ErrShredded)
}

// testItemKeyZeroPrepared sends the zero value of a prepared key straight to the
// store. No record stays.
func testItemKeyZeroPrepared(t *testing.T, s ItemKeyStore) {
	t.Helper()

	var zero secret.PreparedItemKey

	if _, err := s.SeedItemKey(t.Context(), zero, itemKeyNamespace(t, s)); !errors.Is(err, secret.ErrInvalidScope) {
		t.Errorf("write of the zero key = %v, want ErrInvalidScope", err)
	}

	if ids, err := s.ListItemKeyWrapperIDs(t.Context()); err != nil || len(ids) != 0 {
		t.Errorf("wrapper IDs after the zero key = %v, %v, want none", ids, err)
	}
}
