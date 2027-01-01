package postgres_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/agent/agenttest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestAgentProbes(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL is not configured")
	}
	agenttest.ProbesSuite(
		t,
		func(t *testing.T, now func() time.Time) agenttest.ProbeHarness {
			t.Helper()
			url := isolatedURL(t, base)
			a, b := openURL(t, url), openURL(t, url)
			return agenttest.ProbeHarness{
				First:       a.AgentProbes(now),
				Second:      b.AgentProbes(now),
				Connections: a.AgentConnections(),
			}
		},
	)
}

func TestAgentProbeStoredVersion(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL is not configured")
	}
	url := isolatedURL(t, base)
	s := openURL(t, url)
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal("open database")
	}
	defer func() {
		if closeErr := conn.Close(t.Context()); closeErr != nil {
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
		_, updateErr := conn.Exec(
			t.Context(),
			"UPDATE agent_connection_pending SET version = $1 WHERE probe_id = 'probe-A'",
			version,
		)
		if updateErr != nil {
			t.Fatal("change version")
		}
	})
}

func TestAgentProbeStoredRows(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL is not configured")
	}
	agenttest.ProbeStoredRows(t, func(t *testing.T) agenttest.ProbeRowsHarness {
		t.Helper()
		url := isolatedURL(t, base)
		s := openURL(t, url)
		conn, err := pgx.Connect(t.Context(), url)
		if err != nil {
			t.Fatal("open database")
		}
		t.Cleanup(func() {
			if closeErr := conn.Close(context.Background()); closeErr != nil {
				t.Error("close database")
			}
		})
		exec := func(t *testing.T, statement string) {
			t.Helper()
			if _, execErr := conn.Exec(t.Context(), statement); execErr != nil {
				t.Fatalf("exec: %v", execErr)
			}
		}
		exec(t, "ALTER TABLE agent_probes DROP CONSTRAINT agent_probes_state_check")
		exec(t, "ALTER TABLE agent_probes DROP CONSTRAINT agent_probes_started_at_ms_check")
		return agenttest.ProbeRowsHarness{
			Probes:      s.AgentProbes(func() time.Time { return time.Unix(1700000000, 0) }),
			Connections: s.AgentConnections(),
			Exec:        exec,
		}
	})
}

func TestAgentProbeUsage(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL is not configured")
	}
	url := isolatedURL(t, base)
	s, b := openURL(t, url), openURL(t, url)
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal("open database")
	}
	defer func() {
		if closeErr := conn.Close(t.Context()); closeErr != nil {
			t.Error("close database")
		}
	}()

	now := func() time.Time { return time.Unix(1700000000, 0) }
	exec := func(stmt string) {
		t.Helper()
		if _, execErr := conn.Exec(t.Context(), stmt); execErr != nil {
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
			rows, readErr := conn.Query(t.Context(), agenttest.ProbeUsageQuery)
			if readErr != nil {
				t.Fatal("read ledger")
			}
			defer rows.Close()
			result := agenttest.ScanProbeUsage(t, rows)
			if rows.Err() != nil {
				t.Fatal("read usage rows")
			}
			return result
		},
	}
	exec(`CREATE FUNCTION refuse_usage() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'canary'; END; $$`)
	exec(`CREATE TRIGGER refuse AFTER INSERT ON agent_probe_usage FOR EACH ROW EXECUTE FUNCTION refuse_usage()`)
	agenttest.ProbeUsageRollback(t, h)
	exec("DROP TRIGGER refuse ON agent_probe_usage")
	agenttest.ProbeUsageSuite(t, h)
}

// TestAgentProbeUsageHostileRestore proves that the staging of a portable
// backup refuses a ledger row that the store would not write.
func TestAgentProbeUsageHostileRestore(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL is not configured")
	}

	src, dst := openURL(t, isolatedURL(t, base)), openURL(t, isolatedURL(t, base))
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
