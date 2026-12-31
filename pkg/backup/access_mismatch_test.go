package backup_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestAccessMismatchErrorText proves that the text names both IDs, the next
// step and no more than ten items, and that a hostile ID of a backup writes no
// line and no long text.
func TestAccessMismatchErrorText(t *testing.T) {
	t.Parallel()

	err := &backup.AccessMismatchError{
		Namespaces: []backup.NamespaceMismatchError{
			{Name: "acme", LiveID: "ns-new", BackupID: "ns-old"},
			{Name: "beta", LiveID: "ns-beta", BackupID: ""},
			{Name: "gamma", LiveID: "", BackupID: "x\nlevel=ERROR " + strings.Repeat("a", 4096)},
		},
		Objects: []string{`grant "grt-1" names "unit:u1", which the backup does not hold in that namespace`},
	}

	text := err.Error()

	for _, want := range []string{
		`namespace "acme" has the live ID "ns-new" and has the ID "ns-old" in the backup`,
		`namespace "beta" has the live ID "ns-beta" and is not in the backup`,
		`namespace "gamma" has no live ID and has the ID "x\nlevel=ERROR aaa`,
		`grant "grt-1" names "unit:u1"`,
		"Ask a site administrator, who holds server:restore-access, to restore this backup.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text %q lacks %q", text, want)
		}
	}

	if strings.Contains(text, "\n") || len(text) > 1024 {
		t.Errorf("text has a line break or is too long: %d bytes", len(text))
	}

	if !errors.Is(err, backup.ErrRestoreAccessMismatch) || errors.Is(err, backup.ErrCorrupt) {
		t.Error("the error must match ErrRestoreAccessMismatch only")
	}

	many := &backup.AccessMismatchError{Namespaces: make([]backup.NamespaceMismatchError, 25), Objects: nil}
	if got := strings.Count(many.Error(), "namespace \"\""); got != 10 || !strings.Contains(many.Error(), "15 more") {
		t.Errorf("text names %d namespaces, want 10 and the count of the others: %s", got, many.Error())
	}
}
