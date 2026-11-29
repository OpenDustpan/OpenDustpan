package backup_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// totpRow is the values of one row of the table of TOTP factors, in the
// order of its columns.
type totpRow struct {
	id                  any
	personID            any
	sealed              any
	pending             any
	pendingUntilMs      any
	lastStep            any
	failures            any
	lockedUntilMs       any
	disabled            any
	signInFailures      any
	signInLockedUntilMs any
}

func (r totpRow) values() []any {
	return []any{
		r.id, r.personID, r.sealed, r.pending, r.pendingUntilMs, r.lastStep,
		r.failures, r.lockedUntilMs, r.disabled, r.signInFailures, r.signInLockedUntilMs,
	}
}

// validTOTPRow returns a row that the import check accepts.
func validTOTPRow() totpRow {
	return totpRow{
		id:                  "tot-aaaaaaaaaaaaaaaaaaaa",
		personID:            "usr-aaaaaaaaaaaaaaaaaaaa",
		sealed:              []byte("sealed"),
		pending:             false,
		pendingUntilMs:      int64(0),
		lastStep:            int64(0),
		failures:            int64(0),
		lockedUntilMs:       int64(0),
		disabled:            false,
		signInFailures:      int64(0),
		signInLockedUntilMs: int64(0),
	}
}

// TestPortableMFAFactorRowsAreChecked reads hostile rows of the table of TOTP
// factors through the public reader and expects ErrCorrupt.
func TestPortableMFAFactorRowsAreChecked(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		change func(*totpRow)
		want   bool
	}{
		{"row that passes", func(*totpRow) {}, false},
		{"negative failures", func(r *totpRow) { r.failures = int64(-1) }, true},
		{"failures above the disable limit", func(r *totpRow) { r.failures = int64(101) }, true},
		{"sign-in failures above five", func(r *totpRow) { r.signInFailures = int64(6) }, true},
		{"negative sign-in failures", func(r *totpRow) { r.signInFailures = int64(-1) }, true},
		{"ID with no prefix", func(r *totpRow) { r.id = "aaaaaaaaaaaaaaaaaaaa" }, true},
		{"ID with a bad character", func(r *totpRow) { r.id = "tot-a;b" }, true},
		{"empty person", func(r *totpRow) { r.personID = "" }, true},
		{"empty sealed secret", func(r *totpRow) { r.sealed = []byte{} }, true},
		{"sealed secret too large", func(r *totpRow) { r.sealed = make([]byte, 4097) }, true},
		{"negative lock end", func(r *totpRow) { r.lockedUntilMs = int64(-1) }, true},
		{"lock end far in the future", func(r *totpRow) { r.lockedUntilMs = int64(1) << 62 }, true},
		{"sign-in lock end far in the future", func(r *totpRow) { r.signInLockedUntilMs = int64(1) << 62 }, true},
		{"pending end far in the future", func(r *totpRow) { r.pendingUntilMs = int64(1) << 62 }, true},
		{"negative last step", func(r *totpRow) { r.lastStep = int64(-1) }, true},
		{"last step far in the future", func(r *totpRow) { r.lastStep = int64(1) << 62 }, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			row := validTOTPRow()
			tc.change(&row)

			err := readPortableRow(t, backup.TableMFATOTPFactors, row.values())
			if tc.want != errors.Is(err, backup.ErrCorrupt) || (!tc.want && err != nil) {
				t.Fatalf("read = %v, want corrupt = %v", err, tc.want)
			}
		})
	}
}
