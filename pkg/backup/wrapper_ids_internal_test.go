package backup

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/secret"
)

// manyWrapperIDs returns n different IDs.
func manyWrapperIDs(n int) []string {
	ids := make([]string, 0, n)
	for i := range n {
		ids = append(ids, fmt.Sprintf("kek-%07d", i))
	}

	return ids
}

// TestWriteManifestRefusesWrapperIDs proves that the last write of a backup
// refuses alone a list that no reader accepts, as if the check before the copy
// failed. It writes nothing: a call to the nil store of the target panics.
func TestWriteManifestRefusesWrapperIDs(t *testing.T) {
	t.Parallel()

	prefix, err := newAttemptPrefix("bkp-ids", "abcdefghij0123456789")
	if err != nil {
		t.Fatalf("prefix: %v", err)
	}

	for name, ids := range map[string][]string{
		"too many":  manyWrapperIDs(MaxWrapperIDs + 1),
		"a repeat":  {"kek-1", "kek-1"},
		"no form":   {"kek\n1"},
		"no letter": {""},
	} {
		sum := emptySummary()
		sum.WrapperIDs = ids

		err := serviceOver(nil).writeManifest(t.Context(), manifestInput{
			startedAt: time.Time{}, kind: "", id: "bkp-ids", sum: sum, files: nil,
			ordered: copiedBlobs{refs: nil, skipped: nil},
			damaged: nil, size: 0, sha: [sha256.Size]byte{}, prefix: prefix,
		})
		if !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: write manifest = %v, want ErrCorrupt", name, err)
		}
	}
}

// TestCheckIDsOfALongManifest gives the key check a manifest list that the
// reader of the manifest would refuse. The time must not grow with the square
// of the list, and the check must stop with its context.
func TestCheckIDsOfALongManifest(t *testing.T) {
	t.Parallel()

	const n = 300_000

	var check backupKeyCheck

	check.manifest.WrapperIDs = append(manyWrapperIDs(n), manyWrapperIDs(n)...)
	check.key = namedWrapper("kek-server")

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	err := check.checkIDs(ctx, nil)

	missing, ok := errors.AsType[*MissingKeysError](err)
	if !ok || missing == nil || len(missing.WrapperIDs) != n {
		t.Fatalf("check of %d IDs = %.200v, want each ID one time", 2*n, err)
	}

	canceled, stop := context.WithCancel(t.Context())
	stop()

	if err := check.checkIDs(canceled, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("check with an ended context = %.200v, want context.Canceled", err)
	}
}

// TestMissingKeysErrorHasABound gives the error text IDs that each reader would
// refuse. The text goes to the restore row, so its length must not follow them.
func TestMissingKeysErrorHasABound(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("\x01", 8<<20)
	err := newMissingKeysError(namedWrapper("kek-1"), []string{long, long + "2", "kek-2"})

	text, ok := secretRestoreMessage(err)
	if !ok || !errors.Is(err, secret.ErrWrapperMismatch) || !strings.Contains(text, `"kek-2"`) {
		t.Fatalf("message = %.200q, %v, want one that names kek-2", text, ok)
	}

	const limit = 8 << 10
	if len(text) > limit || len(err.Error()) > limit {
		t.Fatalf("the message has %d bytes and the error %d, want %d at most", len(text), len(err.Error()), limit)
	}
}
