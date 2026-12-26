package sourcesvc

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

// TestInside proves the check of a listed key alone, with no help from the blob store.
func TestInside(t *testing.T) {
	t.Parallel()

	const dir = "namespaces/a/source/src-1/"

	if err := inside(dir+"pack-1", dir); err != nil {
		t.Errorf("inside = %v for a key of the directory", err)
	}

	for _, key := range []blob.Key{
		"", "namespaces/b/source/src-1/pack-1", "namespaces/a/source/src-10/pack-1", "namespaces/a/source/src-2/pack-1",
		"/" + dir + "pack-1",
	} {
		if err := inside(key, dir); !errors.Is(err, blob.ErrOutOfScope) {
			t.Errorf("inside(%q) = %v, want ErrOutOfScope", key, err)
		}
	}
}

// TestRemoveOtherSnapshot proves the check of a delete alone: a key of another snapshot
// is refused before the call of the blob store, which is nil here.
func TestRemoveOtherSnapshot(t *testing.T) {
	t.Parallel()

	const id = "src-aaaaaaaaaaaaaaaaaaaa"

	b := &Blobs{store: nil, sealer: nil, refusals: nil}

	for _, key := range []blob.Key{
		"", "source/" + id, "source/" + id + "/", "source/src-bbbbbbbbbbbbbbbbbbbb/pack-1", "jobs/" + id + "/pack-1",
		"source/" + id + "x/pack-1",
	} {
		if err := b.remove(t.Context(), namespace.NewID(), id, key); !errors.Is(err, portsource.ErrInvalid) {
			t.Errorf("remove(%q) = %v, want ErrInvalid", key, err)
		}
	}
}

// TestSweptIDs proves that the result lists at most MaxSweptIDs IDs.
func TestSweptIDs(t *testing.T) {
	t.Parallel()

	var res SweepResult

	for range MaxSweptIDs {
		res.add("src-a")
	}

	if res.Truncated {
		t.Error("a full list is truncated")
	}

	res.add("src-b")

	if !res.Truncated || len(res.SnapshotIDs) != MaxSweptIDs {
		t.Errorf("the list has %d IDs, truncated %v", len(res.SnapshotIDs), res.Truncated)
	}
}

// TestSweeperLimit proves that a run has the limit SweepLimit when the caller gives none.
func TestSweeperLimit(t *testing.T) {
	t.Parallel()

	if got := orDefault(0); got != SweepLimit {
		t.Errorf("the limit is %s, want %s", got, SweepLimit)
	}
}
