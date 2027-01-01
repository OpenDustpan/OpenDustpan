package postgres_test

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/agent/agenttest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestHMACKey_TwoInstances(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL is not configured")
	}
	url := isolatedURL(t, base)
	a, b, dst := openURL(t, url), openURL(t, url), openURL(t, isolatedURL(t, base))
	sealed := agenttest.HMACKeySuite(
		t,
		a,
		b,
		func(s agent.SecretSealer) agent.SecretItems { return a.AgentSecretItems(s) },
	)
	ctx := t.Context()
	files, sum, descs := storetest.PortableFiles(t, a)
	_, err := dst.StagePortable(
		ctx,
		storetest.PortableOpener(files),
		backup.WantOf(sum),
		descs,
		storetest.StageAs(t, dst),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := dst.ApplyStaging(ctx); err != nil {
		t.Fatal(err)
	}
	agenttest.CheckKeyRestart(t, dst, sealed)
}

func TestAgentHMACKeyFailures(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL is not configured")
	}
	url := isolatedURL(t, base)
	st := openURL(t, url)
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal("open test database")
	}
	defer func() {
		if closeErr := conn.Close(t.Context()); closeErr != nil {
			t.Error("close test database")
		}
	}()
	agenttest.HMACKeyFailures(t, st, func(stmt string) {
		t.Helper()
		if _, execErr := conn.Exec(t.Context(), stmt); execErr != nil {
			t.Fatal("prepare test table")
		}
	})
}

func TestAgentHMACKeyRestore(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL is not configured")
	}
	agenttest.KeyRestore(
		t,
		func() agenttest.KeyRestoreStore { return openURL(t, isolatedURL(t, base)) },
		func(src, dst agenttest.KeyRestoreStore) {
			t.Helper()
			from, okFrom := src.(storetest.PortableStore)
			to, okTo := dst.(storetest.PortableStore)
			if !okFrom || !okTo {
				t.Fatal("unexpected store type")
			}
			files, sum, descs := storetest.PortableFiles(t, from)
			_, err := dst.StagePortable(
				t.Context(), storetest.PortableOpener(files), backup.WantOf(sum), descs, storetest.StageAs(t, to),
			)
			if err != nil {
				t.Fatal(err)
			}
		},
	)
}
