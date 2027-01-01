package sqlite_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/agent/agenttest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestAgentProbes(t *testing.T) {
	t.Parallel()

	agenttest.ProbesSuite(
		t,
		func(t *testing.T, now func() time.Time) agenttest.ProbeHarness {
			t.Helper()
			path := filepath.Join(t.TempDir(), "probe.db")
			a := openPath(t, path)
			return agenttest.ProbeHarness{
				First:       a.AgentProbes(now),
				Second:      a.AgentProbes(now),
				Connections: a.AgentConnections(),
			}
		},
	)
}

func TestAgentProbeStoredVersion(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "probe.db")
	s := openPath(t, path)
	conn, err := openRawDB(path)
	if err != nil {
		t.Fatal("open database")
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Error("close database")
		}
	}()
	id, clockErr := s.AgentProbes(nil).
		Start(t.Context(), agent.ProbeInput{Pending: nil, IfMatch: 0})
	if id != "" ||
		!errors.Is(clockErr, agent.ErrProbeStore) {
		t.Fatal("missing clock accepted")
	}
	p := s.AgentProbes(func() time.Time { return time.Unix(1700000000, 0) })
	agenttest.ProbeStoredVersion(t, p, s.AgentConnections(), func(version int64) {
		_, updateErr := conn.ExecContext(
			t.Context(),
			"UPDATE agent_connection_pending SET version = ? WHERE probe_id = 'probe-A'",
			version,
		)
		if updateErr != nil {
			t.Fatal("change version")
		}
	})
}

func TestAgentProbeStoredRows(t *testing.T) {
	t.Parallel()
	agenttest.ProbeStoredRows(t, func(t *testing.T) agenttest.ProbeRowsHarness {
		t.Helper()
		path := filepath.Join(t.TempDir(), "probe.db")
		s := openPath(t, path)
		raw, err := openRawDB(path)
		if err != nil {
			t.Fatal("open database")
		}
		conn, err := raw.Conn(t.Context())
		if err != nil {
			t.Fatal("open connection")
		}
		t.Cleanup(func() {
			if closeErr := errors.Join(conn.Close(), raw.Close()); closeErr != nil {
				t.Error("close database")
			}
		})
		exec := func(t *testing.T, statement string) {
			t.Helper()
			if _, execErr := conn.ExecContext(t.Context(), statement); execErr != nil {
				t.Fatalf("exec: %v", execErr)
			}
		}
		exec(t, "PRAGMA ignore_check_constraints = ON")
		return agenttest.ProbeRowsHarness{
			Probes:      s.AgentProbes(func() time.Time { return time.Unix(1700000000, 0) }),
			Connections: s.AgentConnections(),
			Exec:        exec,
		}
	})
}

func TestAgentProbeUsage(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "probe.db")
	s := openPath(t, path)
	b := s
	conn, err := openRawDB(path)
	if err != nil {
		t.Fatal("open database")
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Error("close database")
		}
	}()

	now := func() time.Time { return time.Unix(1700000000, 0) }
	exec := func(stmt string) {
		t.Helper()
		if _, execErr := conn.ExecContext(t.Context(), stmt); execErr != nil {
			t.Fatal("change ledger fixture")
		}
	}
	h := agenttest.UsageHarness{
		Stores: agenttest.ProbeHarness{
			First:       s.AgentProbes(now),
			Second:      b.AgentProbes(now),
			Connections: s.AgentConnections(),
		},
		Exec: exec,
		Rows: func() []agent.ProbeUsage {
			rows, readErr := conn.QueryContext(t.Context(), agenttest.ProbeUsageQuery)
			if readErr != nil {
				t.Fatal("read ledger")
			}
			defer func() {
				if closeErr := rows.Close(); closeErr != nil {
					t.Error("close rows")
				}
			}()
			result := agenttest.ScanProbeUsage(t, rows)
			if rows.Err() != nil {
				t.Fatal("read usage rows")
			}
			return result
		},
	}
	exec(`CREATE TRIGGER refuse AFTER INSERT ON agent_probe_usage BEGIN SELECT RAISE(ABORT, 'canary'); END`)
	agenttest.ProbeUsageRollback(t, h)
	exec("DROP TRIGGER refuse")
	agenttest.ProbeUsageSuite(t, h)
}

// TestAgentProbeUsageHostileRestore proves that the staging of a portable
// backup refuses a ledger row that the store would not write.
func TestAgentProbeUsageHostileRestore(t *testing.T) {
	t.Parallel()

	src, dst := openPath(t, filepath.Join(t.TempDir(), "probe.db")), openPath(t, filepath.Join(t.TempDir(), "probe.db"))
	const seed = `INSERT INTO agent_probe_usage (probe_id, check_name, attempt, origin, model, provider_request_id, ` +
		`input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, recorded_at_ms) ` +
		`VALUES ('../canary', 'cache', 2, 'probe', 'model', '', 1, 2, 3, 4, 1700000000000)`
	if err := src.ExecForTest(t.Context(), seed); err != nil {
		t.Fatalf("write the row: %v", err)
	}

	files, sum, descs := storetest.PortableFiles(t, src)
	_, err := dst.StagePortable(
		t.Context(), storetest.PortableOpener(files), backup.WantOf(sum), descs, storetest.StageAs(t, dst),
	)
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("stage = %v, want ErrCorrupt", err)
	}
	if strings.Contains(err.Error(), "canary") {
		t.Fatal("the error holds a value of the row")
	}
}
