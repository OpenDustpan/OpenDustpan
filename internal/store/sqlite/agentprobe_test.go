package sqlite_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/agent/agenttest"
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
