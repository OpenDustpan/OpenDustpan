package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

// TestCountDeclaredFollowersScope writes rows that a save refuses but that a
// restored database could hold. A delete in acme must count only the followers
// that acme holds, of the source in acme.
func TestCountDeclaredFollowersScope(t *testing.T) {
	t.Parallel()

	s := openKeepLockStore(t, testPostgresURL(t))

	for _, stmt := range []string{
		`INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)
			VALUES ('acme', 'home', 1, 0, 'ns-acme'), ('other', 'home', 1, 0, 'ns-other')`,
		`INSERT INTO inventory (namespace, tool, name, unit_id, display_name, last_changed_ms)
			VALUES ('acme', 'opentofu', 'a', 'ws-a', 'a', 0), ('acme', 'opentofu', 'b', 'ws-b', 'b', 0),
				('other', 'opentofu', 'c', 'ws-c', 'c', 0), ('other', 'opentofu', 'd', 'ws-d', 'd', 0)`,
		// Only trg-1 and trg-2 count, and they name one follower.
		`INSERT INTO triggers (namespace_id, id, unit_tool, unit_id, kind, preset, cron, source_namespace,
				source_tool, source_unit_id, enabled, last_saver_subject, last_saver_id, created_at_ms, updated_at_ms, paths)
			VALUES
				('ns-acme', 'trg-1', 'opentofu', 'ws-a', 'follows', '', '', 'acme', 'pulumi', 'stk-1', 1, 'u', 'u', 0, 0, ''),
				('ns-acme', 'trg-2', 'opentofu', 'ws-a', 'follows', '', '', 'acme', 'pulumi', 'stk-1', 0, 'u', 'u', 0, 0, ''),
				('ns-acme', 'trg-3', 'opentofu', 'ws-b', 'follows', '', '', 'other', 'pulumi', 'stk-1', 1, 'u', 'u', 0, 0, ''),
				('ns-acme', 'trg-4', 'opentofu', 'ws-c', 'follows', '', '', 'acme', 'pulumi', 'stk-1', 1, 'u', 'u', 0, 0, ''),
				('ns-other', 'trg-5', 'opentofu', 'ws-c', 'follows', '', '', 'other', 'pulumi', 'stk-1', 1, 'u', 'u', 0, 0, ''),
				('ns-other', 'trg-6', 'opentofu', 'ws-d', 'follows', '', '', 'acme', 'pulumi', 'stk-1', 1, 'u', 'u', 0, 0, '')`,
	} {
		if _, err := s.pool.Exec(t.Context(), stmt); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	for ns, want := range map[string]int64{"acme": 1, "other": 1, "missing": 0} {
		got, err := s.queries.CountDeclaredFollowers(t.Context(), db.CountDeclaredFollowersParams{
			Namespace: ns, SourceTool: "pulumi", SourceUnitID: "stk-1",
		})
		if err != nil || got != want {
			t.Errorf("followers in %s = %d, %v, want %d", ns, got, err, want)
		}
	}
}
