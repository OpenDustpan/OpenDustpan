package sqlite_test

import (
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/agent/agenttest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestHMACKey_TwoInstances(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "key.db")
	a, dst := openPath(t, path), openPath(t, filepath.Join(t.TempDir(), "restore.db"))
	sealed := agenttest.HMACKeySuite(
		t,
		a,
		a,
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
	path := filepath.Join(t.TempDir(), "key.db")
	st := openPath(t, path)
	conn, err := openRawDB(path)
	if err != nil {
		t.Fatal("open test database")
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Error("close test database")
		}
	}()
	agenttest.HMACKeyFailures(t, st, func(stmt string) {
		t.Helper()
		if _, execErr := conn.ExecContext(t.Context(), stmt); execErr != nil {
			t.Fatal("prepare test table")
		}
	})
}

func TestAgentHMACKeyRestore(t *testing.T) {
	t.Parallel()
	agenttest.KeyRestore(
		t,
		func() agenttest.KeyRestoreStore { return openPath(t, filepath.Join(t.TempDir(), "key.db")) },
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
