package secret_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/secret"
)

// preparedRecord returns a record that a sealer can make, for the item called
// item.
func preparedRecord(t *testing.T, item string) secret.ItemKey {
	t.Helper()

	scope, err := secret.NewScope("acme", "stk-1")
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	ref, err := secret.NewItemRef(scope, secret.ItemKindState, item)
	if err != nil {
		t.Fatalf("item ref: %v", err)
	}

	return secret.ItemKey{
		CreatedAt: garbageNow(), ShreddedAt: time.Time{}, Ref: ref, ID: secret.NewItemKeyID(), WrapperID: "builtin-1",
		Blob: secret.ItemKeyBlobInfo{Version: 1, Size: 60, MD5: [16]byte{1}, Attempt: "abcdefghij0123456789"},
	}
}

// TestNewPreparedItemKeyChecksTheRecord sends records that no sealer makes to
// the constructor.
func TestNewPreparedItemKeyChecksTheRecord(t *testing.T) {
	t.Parallel()

	good := preparedRecord(t, "u1")
	deadline := good.CreatedAt.Add(secret.ItemKeyAttemptDeadline)

	p, err := secret.NewPreparedItemKey(good, deadline)
	if err != nil {
		t.Fatalf("a valid record: %v", err)
	}

	if p.Record() != good || p.Ref() != good.Ref || !p.Deadline().Equal(deadline) || p.Stored() {
		t.Errorf("prepared key = %+v, want the record and the deadline", p)
	}

	for name, change := range map[string]func(k *secret.ItemKey, deadline *time.Time){
		"a bad reference":        func(k *secret.ItemKey, _ *time.Time) { k.Ref.Item = "../x" },
		"a bad ID":               func(k *secret.ItemKey, _ *time.Time) { k.ID = "x" },
		"no blob version":        func(k *secret.ItemKey, _ *time.Time) { k.Blob.Version = 0 },
		"no attempt part":        func(k *secret.ItemKey, _ *time.Time) { k.Blob.Attempt = "" },
		"no blob size":           func(k *secret.ItemKey, _ *time.Time) { k.Blob.Size = 0 },
		"a huge blob":            func(k *secret.ItemKey, _ *time.Time) { k.Blob.Size = secret.MaxWrappedItemKeyBytes + 1 },
		"no wrapper":             func(k *secret.ItemKey, _ *time.Time) { k.WrapperID = "" },
		"no creation time":       func(k *secret.ItemKey, _ *time.Time) { k.CreatedAt = time.Time{} },
		"a shredded record":      func(k *secret.ItemKey, _ *time.Time) { k.ShreddedAt = garbageNow() },
		"no deadline":            func(_ *secret.ItemKey, d *time.Time) { *d = time.Time{} },
		"a deadline that is far": func(_ *secret.ItemKey, d *time.Time) { *d = d.Add(time.Millisecond) },
	} {
		k, d := good, deadline
		change(&k, &d)

		if _, err := secret.NewPreparedItemKey(k, d); !errors.Is(err, secret.ErrInvalidItemRef) {
			t.Errorf("%s: err = %v, want ErrInvalidItemRef", name, err)
		}
	}
}

// TestPreparedItemKeyCheckItem checks that a prepared key names one item only,
// and that the zero value names none.
func TestPreparedItemKeyCheckItem(t *testing.T) {
	t.Parallel()

	k := preparedRecord(t, "u1")

	p, err := secret.NewPreparedItemKey(k, k.CreatedAt.Add(time.Minute))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	if err = p.CheckItem(k.Ref); err != nil {
		t.Errorf("the item of the key: %v", err)
	}

	otherItem, otherKind, otherScope, otherNamespace := k.Ref, k.Ref, k.Ref, k.Ref
	otherItem.Item = "u2"
	otherKind.Kind = secret.ItemKindPlan
	otherScope.Scope.ID = "stk-2"
	otherNamespace.Scope.Namespace = "other"

	for name, want := range map[string]secret.ItemRef{
		"another item": otherItem, "another kind": otherKind, "another scope": otherScope,
		"another namespace": otherNamespace,
	} {
		if err := p.CheckItem(want); !errors.Is(err, secret.ErrInvalidItemRef) {
			t.Errorf("%s: err = %v, want ErrInvalidItemRef", name, err)
		}
	}

	var (
		zero secret.PreparedItemKey
		none secret.ItemRef
	)

	if err := zero.CheckItem(none); !errors.Is(err, secret.ErrInvalidItemRef) {
		t.Errorf("the zero key for the zero item: err = %v, want ErrInvalidItemRef", err)
	}
}
