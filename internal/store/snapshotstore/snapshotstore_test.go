package snapshotstore_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/source/sourcetest"
	"opendustpan.org/opendustpan/internal/store/snapshotstore"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// row returns a valid row of a snapshot that is ready.
func row() snapshotstore.Row {
	r := sourcetest.Request("acme")

	return snapshotstore.Row{
		ID: "src-1", NamespaceID: "ns-1", Namespace: "acme", SnapshotKey: source.SnapshotKey(&r),
		Request: `{"connection":"github","repository":"acme/infra","commit":"` + r.Commit + `","format":"sha1",` +
			`"filter":{"submodules":[],"largeFiles":[],"failOnDenied":false,"protectedBranches":["main"]}}`,
		State: "ready", PackBlob: "pack-1", PackSha256: strings.Repeat("ab", 32), PackSize: 1, Reason: "",
		CreatedAtMs: 1, EndedAtMs: 2, FetchEnded: 1,
	}
}

func failed(r *snapshotstore.Row, reason string) {
	r.State, r.PackBlob, r.PackSha256, r.PackSize, r.Reason = "failed", "", "", 0, reason
}

func TestDecode(t *testing.T) {
	t.Parallel()

	ready := row()
	if s, err := snapshotstore.Decode(&ready); err != nil || !s.Ready || s.Pack.Blob != "pack-1" {
		t.Errorf("Decode = %+v, %v, want a ready snapshot", s, err)
	}

	ended := row()
	failed(&ended, "no access")

	if s, err := snapshotstore.Decode(&ended); err != nil || s.Ready || s.Failed != "no access" {
		t.Errorf("Decode = %+v, %v, want a failed snapshot", s, err)
	}
}

// repository gives the row another repository with the correct key, so only the
// check of the request can refuse it.
func repository(r *snapshotstore.Row, name string) {
	request := sourcetest.Request("acme")
	request.Repository = name
	r.Request = strings.Replace(r.Request, "acme/infra", name, 1)
	r.SnapshotKey = source.SnapshotKey(&request)
}

// TestDecodeHostile gives rows to Decode that the CHECKs of a table may let
// pass, as if another version or a person wrote them.
func TestDecodeHostile(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(r *snapshotstore.Row){
		"another commit in the request": func(r *snapshotstore.Row) {
			r.Request = strings.Replace(r.Request, "0123", "4567", 1)
		},
		"another repository":           func(r *snapshotstore.Row) { r.Request = strings.Replace(r.Request, "infra", "x", 1) },
		"the key of another row":       func(r *snapshotstore.Row) { r.SnapshotKey = strings.Repeat("0", 64) },
		"a character that nobody sees": func(r *snapshotstore.Row) { repository(r, "acme/in\u200bfra") },
		"an address above the limit":   func(r *snapshotstore.Row) { repository(r, strings.Repeat("a", 1025)) },
		"an unknown field":             func(r *snapshotstore.Row) { r.Request = `{"x":1,` + r.Request[1:] },
		"data after the request":       func(r *snapshotstore.Row) { r.Request += "{}" },
		"no namespace":                 func(r *snapshotstore.Row) { r.Namespace = "" },
		"an ID with a path":            func(r *snapshotstore.Row) { r.ID = "src-1/../src-2" },
		"an unknown state":             func(r *snapshotstore.Row) { r.State = "other" },
		"a blob with a path":           func(r *snapshotstore.Row) { r.PackBlob = "pack-1/../x" },
		"a hash that is not hex":       func(r *snapshotstore.Row) { r.PackSha256 = strings.Repeat("zz", 32) },
		"a size above the limit":       func(r *snapshotstore.Row) { r.PackSize = source.MaxPack + 1 },
		"a reason with a newline":      func(r *snapshotstore.Row) { failed(r, "a\nb") },
		"failed with no reason":        func(r *snapshotstore.Row) { failed(r, "") },
	} {
		r := row()
		change(&r)

		if s, err := snapshotstore.Decode(&r); !errors.Is(err, snapshotstore.ErrCorrupt) {
			t.Errorf("Decode of %s = %+v, %v, want ErrCorrupt", name, s, err)
		}
	}
}

// raceTx is a transaction whose first inserts lose against another one that
// ends its row before this one reads it.
type raceTx struct {
	snapshotstore.Tx

	lost int
	row  *snapshotstore.Row
}

func (*raceTx) NowMs(context.Context) (int64, error) { return 1, nil }

func (*raceTx) Link(context.Context, string, string, int64) error { return nil }

func (x *raceTx) Live(context.Context, namespace.Name, string) (snapshotstore.Row, bool, error) {
	var none snapshotstore.Row

	if x.row == nil {
		return none, false, nil
	}

	return *x.row, true, nil
}

func (x *raceTx) Insert(_ context.Context, r *snapshotstore.Row) (bool, error) {
	if x.lost > 0 {
		x.lost--

		return false, nil
	}

	x.row = r

	return true, nil
}

// TestBeginRace proves that Begin never inserts a row and hides it from its
// caller: a job start that does not see created starts no fetch.
func TestBeginRace(t *testing.T) {
	t.Parallel()

	r := sourcetest.Request("acme")
	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}

	for lost := range 10 {
		tx := &raceTx{Tx: nil, lost: lost, row: nil}
		_, created, err := snapshotstore.Begin(t.Context(), tx, &r, "job-1", fence)

		if inserted := tx.row != nil; created != inserted || (err == nil) != inserted {
			t.Errorf(
				"Begin after %d lost inserts: created %v, %v, and the row exists: %v",
				lost,
				created,
				err,
				inserted,
			)
		}

		if lost == 0 && err != nil || lost == 9 && !errors.Is(err, source.ErrConflict) {
			t.Errorf("Begin after %d lost inserts = %v", lost, err)
		}
	}
}
