package codec_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/stack"
)

// hostileCLIVersions are CLI versions that no release has. The store must
// neither write nor read one of them.
func hostileCLIVersions() []string {
	return []string{
		"v3.268.0",
		"3.268.0-rc1",
		"3.268",
		"3..0",
		"3.268.0\r\nX-Injected: 1",
		"3.268.0\x00",
		"<script>.1.2",
		strings.Repeat("9", 31) + ".1.2",
	}
}

// TestToUpdateRowRefusesInvalidCLIVersion checks the write side of the codec:
// an update with a CLI version that stack.ValidCLIVersion refuses gets
// stack.ErrInvalidCLIVersion and no row, as if StartBy had not checked it.
func TestToUpdateRowRefusesInvalidCLIVersion(t *testing.T) {
	t.Parallel()

	for _, version := range hostileCLIVersions() {
		t.Run(version, func(t *testing.T) {
			t.Parallel()

			u := validUpdate(t)
			u.CLIVersion = version

			row, err := codec.ToUpdateRow(u, "stk-1")
			if !errors.Is(err, stack.ErrInvalidCLIVersion) || row.ID != "" || row.CLIVersion != "" {
				t.Fatalf("ToUpdateRow(%q) = %+v, %v; want no row and ErrInvalidCLIVersion", version, row, err)
			}
		})
	}

	if _, err := codec.ToUpdateRow(validUpdate(t), "stk-1"); err != nil {
		t.Fatalf("ToUpdateRow of a valid update = %v", err)
	}
}

// TestFromUpdateRowRefusesInvalidCLIVersion checks the read side of the codec:
// a stored row with a CLI version that no release has, for example from a
// restored backup, is a corrupt row, as if the write had not checked it.
func TestFromUpdateRowRefusesInvalidCLIVersion(t *testing.T) {
	t.Parallel()

	good, err := codec.ToUpdateRow(validUpdate(t), "stk-1")
	if err != nil {
		t.Fatalf("ToUpdateRow = %v", err)
	}

	for _, version := range hostileCLIVersions() {
		t.Run(version, func(t *testing.T) {
			t.Parallel()

			row := good
			row.CLIVersion = version

			u, rowErr := codec.FromUpdateRow(row, mustRef(t))
			if !errors.Is(rowErr, codec.ErrCorruptRow) || u.CLIVersion != "" {
				t.Fatalf("FromUpdateRow(%q) = %q, %v; want ErrCorruptRow", version, u.CLIVersion, rowErr)
			}
		})
	}

	u, err := codec.FromUpdateRow(good, mustRef(t))
	if err != nil || u.CLIVersion != "3.268.0" {
		t.Fatalf("FromUpdateRow of a valid row = %q, %v; want 3.268.0", u.CLIVersion, err)
	}
}

// validUpdate returns a running update with a valid CLI version.
func validUpdate(t *testing.T) stack.Update {
	t.Helper()

	var u stack.Update
	u.ID = "upd-1"
	u.Ref = mustRef(t)
	u.Kind = stack.KindUpdate
	u.Status = stack.StatusRunning
	u.CLIVersion = "3.268.0"

	return u
}
