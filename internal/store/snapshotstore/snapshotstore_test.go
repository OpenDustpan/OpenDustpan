package snapshotstore_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/source/sourcetest"
	"opendustpan.org/opendustpan/internal/store/snapshotstore"
)

// row returns a valid row of a snapshot that is ready.
func row() snapshotstore.Row {
	r := sourcetest.Request("acme")

	return snapshotstore.Row{
		ID: "src-1", NamespaceID: "ns-1", Namespace: "acme", SnapshotKey: source.SnapshotKey(&r),
		Request: `{"connection":"github","repository":"acme/infra","commit":"` + r.Commit + `","format":"sha1",` +
			`"filter":{"submodules":[],"largeFiles":[],"failOnDenied":false,"protectedBranches":["main"]}}`,
		State: "ready", PackBlob: "pack-1", PackSha256: strings.Repeat("ab", 32), PackSize: 1, Reason: "",
		CreatedAtMs: 1, EndedAtMs: 2,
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

// TestDecodeHostile gives rows to Decode that the CHECKs of a table may let
// pass, as if another version or a person wrote them.
func TestDecodeHostile(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(r *snapshotstore.Row){
		"another commit in the request": func(r *snapshotstore.Row) {
			r.Request = strings.Replace(r.Request, "0123", "4567", 1)
		},
		"another repository":      func(r *snapshotstore.Row) { r.Request = strings.Replace(r.Request, "infra", "x", 1) },
		"the key of another row":  func(r *snapshotstore.Row) { r.SnapshotKey = strings.Repeat("0", 64) },
		"an unknown field":        func(r *snapshotstore.Row) { r.Request = `{"x":1,` + r.Request[1:] },
		"data after the request":  func(r *snapshotstore.Row) { r.Request += "{}" },
		"no namespace":            func(r *snapshotstore.Row) { r.Namespace = "" },
		"an ID with a path":       func(r *snapshotstore.Row) { r.ID = "src-1/../src-2" },
		"an unknown state":        func(r *snapshotstore.Row) { r.State = "other" },
		"a blob with a path":      func(r *snapshotstore.Row) { r.PackBlob = "pack-1/../x" },
		"a hash that is not hex":  func(r *snapshotstore.Row) { r.PackSha256 = strings.Repeat("zz", 32) },
		"a size above the limit":  func(r *snapshotstore.Row) { r.PackSize = source.MaxPack + 1 },
		"a reason with a newline": func(r *snapshotstore.Row) { failed(r, "a\nb") },
		"failed with no reason":   func(r *snapshotstore.Row) { failed(r, "") },
	} {
		r := row()
		change(&r)

		if s, err := snapshotstore.Decode(&r); !errors.Is(err, snapshotstore.ErrCorrupt) {
			t.Errorf("Decode of %s = %+v, %v, want ErrCorrupt", name, s, err)
		}
	}
}
