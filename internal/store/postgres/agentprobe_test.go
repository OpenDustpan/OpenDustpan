package postgres_test

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/agent/agenttest"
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
