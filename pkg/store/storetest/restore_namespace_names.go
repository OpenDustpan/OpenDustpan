package storetest

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// testRestoreStagingRefusesHostileNamespaceNames stages a portable backup with
// one added namespace. A name that no person could write fails the stage with
// ErrCorrupt, with a short error of one line, and the live rows stay. The
// backup is changed by hand, because no port writes such a name.
func testRestoreStagingRefusesHostileNamespaceNames(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	ps := portableRestoreStores(t, newStore(t), newStore(t))

	seedBackupStore(t, ps.src)

	files, sum, descs := PortableFiles(t, ps.src)

	seedBackupStore(t, ps.dst)

	before := portableSummaryOf(t, ps.dst)

	for _, tc := range []struct {
		name   string
		value  string
		refuse bool
	}{
		{name: "a name", value: "added", refuse: false},
		{name: "a line break", value: "added\nroot", refuse: true},
		{name: "a name of 200000 bytes", value: strings.Repeat("a", 200_000), refuse: true},
		{name: "the scope of the server", value: "@server", refuse: true},
		{name: "a parent directory", value: "../added", refuse: true},
		{name: "no name", value: "", refuse: true},
	} {
		edited, editedDescs, editedSum := AddPortableRows(t, files, descs, sum, "namespaces", map[string]any{
			"id": namespace.NewID().String(), "name": tc.value, "primary_installation": "eu-west",
			"failover_version": 1, "allow_forced_writes": false, "allow_unlocked_writes": false,
			"output_sharing_default": "nobody", "source_filter": "", "created_at_ms": 1,
		})

		_, err := ps.dst.StagePortable(
			t.Context(), PortableOpener(edited), backup.WantOf(editedSum), editedDescs, StageAs(t, ps.dst),
		)

		if tc.refuse != errors.Is(err, backup.ErrCorrupt) || (!tc.refuse && err != nil) {
			t.Fatalf("stage a backup with %s: err = %.300v, want a refusal %t", tc.name, err, tc.refuse)
		}

		const longest = 1000
		if err != nil && (len(err.Error()) > longest || strings.Contains(err.Error(), "\n")) {
			t.Fatalf("stage a backup with %s: the error has %d bytes, want one short line", tc.name, len(err.Error()))
		}

		assertSameSummary(t, portableSummaryOf(t, ps.dst), before)
		discardStaging(t, ps.dst)
	}
}
