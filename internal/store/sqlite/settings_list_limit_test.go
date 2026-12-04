package sqlite_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/ipallow"
)

// TestSettingsTableCheckOfTheLimit is the hostile table of the port adapter
// layer. Each row writes a value straight to the settings table, as if the
// service had already failed. The table check alone must hold the
// boundary of the limit: the longest list the grammar admits and a row of
// 4096 bytes of the list key go in, and a row of 4097 bytes of the list key
// does not. Any other key keeps the limit of 1024 bytes.
func TestSettingsTableCheckOfTheLimit(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "dustpan.db")
	copyTemplate(t, path)

	s := openPath(t, path)
	ctx := t.Context()

	if err := sqlite.SetSettingRow(ctx, s, ipallow.SettingInstallation, longestList()); err != nil {
		t.Fatalf("a list of 64 IPv6 entries in the longest form: %v", err)
	}

	if err := sqlite.SetSettingRow(ctx, s, ipallow.SettingInstallation, strings.Repeat("a", 4096)); err != nil {
		t.Fatalf("a row of 4096 bytes: %v", err)
	}

	if err := sqlite.SetSettingRow(ctx, s, ipallow.SettingInstallation, strings.Repeat("a", 4097)); err == nil {
		t.Fatal("a row of 4097 bytes: no error, want the table check to refuse it")
	}

	if err := sqlite.SetSettingRow(ctx, s, otherKey, strings.Repeat("a", 1024)); err != nil {
		t.Fatalf("a row of another key of 1024 bytes: %v", err)
	}

	if err := sqlite.SetSettingRow(ctx, s, otherKey, strings.Repeat("a", 1025)); err == nil {
		t.Fatal("a row of another key of 1025 bytes: no error, want the table check to refuse it")
	}

	// The limit counts bytes, not characters: "é" is 2 bytes in UTF-8, so each
	// of these rows holds fewer characters than the limit and more bytes.
	if err := sqlite.SetSettingRow(ctx, s, ipallow.SettingInstallation, strings.Repeat("é", 2049)); err == nil {
		t.Error(
			"a row of 2049 two-byte characters (4098 bytes) of the list key: no error, want the table check to refuse it",
		)
	}

	if err := sqlite.SetSettingRow(ctx, s, otherKey, strings.Repeat("é", 513)); err == nil {
		t.Error(
			"a row of 513 two-byte characters (1026 bytes) of another key: no error, want the table check to refuse it",
		)
	}
}

// otherKey is a key that is not the installation list, so the table check
// holds it at 1024 bytes.
const otherKey = "test.label"

// longestList returns a list of MaxEntries IPv6 entries in the longest form:
// each entry is a full address with a /128, which is 43 bytes, and the
// entries are distinct, so the list is 64 x 43 + 63 = 2815 bytes.
func longestList() string {
	items := make([]string, 0, ipallow.MaxEntries)
	for i := range ipallow.MaxEntries {
		items = append(items, fmt.Sprintf("ffff:ffff:ffff:ffff:ffff:ffff:ffff:%04x/128", 0x1000+i))
	}

	return strings.Join(items, ",")
}
