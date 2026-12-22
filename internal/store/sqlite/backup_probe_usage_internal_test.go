package sqlite

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
)

// probeUsageSeed writes one valid row of the probe ledger.
const probeUsageSeed = `INSERT INTO agent_probe_usage (probe_id, check_name, attempt, origin, model, provider_request_id, ` +
	`input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, recorded_at_ms) ` +
	`VALUES ('probe-A', 'cache', 2, 'probe', 'vendor/model:v2', '', 1, 2, 3, 4, 1700000000000)`

// TestCheckStagedProbeUsage proves that a restore accepts a ledger row that the
// store would write, and refuses each row that passes the column checks but not
// the rules of a write.
func TestCheckStagedProbeUsage(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, update string
		want         error
	}{
		{"a row that the store writes", `UPDATE agent_probe_usage SET provider_request_id = 'req-1'`, nil},
		{"a probe ID that is a path", `UPDATE agent_probe_usage SET probe_id = '../canary'`, backup.ErrCorrupt},
		{"an empty probe ID", `UPDATE agent_probe_usage SET probe_id = ''`, backup.ErrCorrupt},
		{"a hidden character in the model", `UPDATE agent_probe_usage SET model = 'a' || char(8203)`, backup.ErrCorrupt},
		{"a line break in the model", `UPDATE agent_probe_usage SET model = 'a' || char(10)`, backup.ErrCorrupt},
		{"a blank model", `UPDATE agent_probe_usage SET model = ' '`, backup.ErrCorrupt},
		{"a model above the byte limit", `UPDATE agent_probe_usage SET model = replace(hex(zeroblob(300)), '0', 'é')`, backup.ErrCorrupt},
		{"a request ID with a slash", `UPDATE agent_probe_usage SET provider_request_id = 'canary/1'`, backup.ErrCorrupt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openInternalTemplated(t)
			for _, stmt := range []string{probeUsageSeed, tc.update} {
				if _, err := s.conn.ExecContext(t.Context(), stmt); err != nil {
					t.Fatalf("write the row: %v", err)
				}
			}

			err := checkStagedTrustAndAgentRecords(t.Context(), s.conn, time.UnixMilli(1_800_000_000_000))
			if !errors.Is(err, tc.want) {
				t.Fatalf("check = %v, want %v", err, tc.want)
			}
			if err != nil && strings.Contains(err.Error(), "canary") {
				t.Fatal("the error holds a value of the row")
			}
		})
	}
}

// TestCheckStagedProbeUsageWithoutColumnChecks proves that the staged check
// refuses each bad value alone, when the column checks do not run.
func TestCheckStagedProbeUsageWithoutColumnChecks(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, update string }{
		{"another origin", `UPDATE agent_probe_usage SET origin = 'run'`},
		{"an unknown check", `UPDATE agent_probe_usage SET check_name = 'reach'`},
		{"a third attempt", `UPDATE agent_probe_usage SET attempt = 3`},
		{"a negative count", `UPDATE agent_probe_usage SET input_tokens = -1`},
		{"a count above the limit", `UPDATE agent_probe_usage SET cache_write_tokens = 329406144173384851`},
		{"no time", `UPDATE agent_probe_usage SET recorded_at_ms = 0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openInternalTemplated(t)
			writeWithoutColumnChecks(t, s, tc.update)

			if err := checkStagedProbeUsage(t.Context(), s.conn); !errors.Is(err, backup.ErrCorrupt) {
				t.Fatalf("check = %v, want ErrCorrupt", err)
			}
		})
	}
}

// TestProbeUsageColumnChecks proves that the column checks refuse each bad value
// alone, for a write that skips the check of the record.
func TestProbeUsageColumnChecks(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	if _, err := s.conn.ExecContext(t.Context(), probeUsageSeed); err != nil {
		t.Fatalf("write the row: %v", err)
	}

	const update = `UPDATE agent_probe_usage SET `

	for _, stmt := range []string{
		update + `check_name = 'reach', attempt = 1`,
		update + `attempt = 0`,
		update + `attempt = 3`,
		update + `check_name = 'auth'`,
		update + `origin = 'run'`,
		update + `model = ''`,
		update + `model = printf('%.*c', 1025, 'x')`,
		update + `provider_request_id = printf('%.*c', 129, 'a')`,
		update + `input_tokens = -1`,
		update + `output_tokens = -1`,
		update + `cache_read_tokens = -1`,
		update + `cache_write_tokens = -1`,
		update + `input_tokens = 329406144173384851`,
		update + `output_tokens = 329406144173384851`,
		update + `cache_read_tokens = 329406144173384851`,
		update + `cache_write_tokens = 329406144173384851`,
		update + `recorded_at_ms = 0`,
	} {
		if _, err := s.conn.ExecContext(t.Context(), stmt); err == nil {
			t.Errorf("the table accepted %q", stmt)
		}
	}
}

// writeWithoutColumnChecks writes one valid row of the probe ledger and runs
// update on a connection that ignores the column checks.
func writeWithoutColumnChecks(t *testing.T, s *Store, update string) {
	t.Helper()

	pinned, err := s.conn.Conn(t.Context())
	if err != nil {
		t.Fatalf("take a connection: %v", err)
	}

	for _, stmt := range []string{probeUsageSeed, `PRAGMA ignore_check_constraints = ON`, update} {
		if _, execErr := pinned.ExecContext(t.Context(), stmt); execErr != nil {
			t.Fatalf("write the row: %v", execErr)
		}
	}

	if closeErr := pinned.Close(); closeErr != nil {
		t.Fatalf("release the connection: %v", closeErr)
	}
}
