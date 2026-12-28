package sqlite

import (
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/signinpath"
)

// TestLastAdministratorRules sends each row state straight to the database, as
// a restored backup or a sign-in that suspends a member would. prn-alice is a
// temporary administrator. prn-bob is a site administrator by a group, so
// alice is the last one only when bob does not count. Each case fails when its
// condition is removed from the query.
func TestLastAdministratorRules(t *testing.T) {
	t.Parallel()

	const (
		principal = "INSERT INTO principals (id, subject, display_name, kind, source, created_at_ms, updated_at_ms)" +
			" VALUES "
		grant = "INSERT INTO grants (id, subject, subject_kind, subject_id, role, object, target, object_kind," +
			" created_at_ms) VALUES "
		record = "INSERT INTO temp_admins (principal_id, subject, expires_at_ms, created_at_ms, created_by, reason," +
			" ended_at_ms) VALUES "
		suspend = "UPDATE group_members SET state = 'suspended', suspended_at_ms = 5"
	)

	seed := []string{
		"INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)" +
			" VALUES ('acme', 'eu-west', 1, 0, 'ns-acme')",
		principal + "('prn-alice', 'alice', '', 'person', 'local', 1, 1)",
		principal + "('prn-bob', 'corp:bob', '', 'person', 'local', 1, 1)",
		"INSERT INTO principal_groups (id, name, name_key, created_at_ms, updated_at_ms)" +
			" VALUES ('grp-admins', 'admins', 'admins', 1, 1)",
		"INSERT INTO group_members (group_id, principal_id, added_at_ms) VALUES ('grp-admins', 'prn-bob', 1)",
		grant + "('grt-alice', 'principal:prn-alice', 'principal', 'prn-alice', 'site-administrator'," +
			" 'server:', 'server:', 'installation', 1)",
		grant + "('grt-admins', 'group:grp-admins', 'group', 'grp-admins', 'site-administrator'," +
			" 'server:', 'server:', 'installation', 1)",
		record + "('prn-alice', 'alice', 100, 1, 'host', 'test', NULL)",
	}

	for _, tc := range []struct {
		name   string
		change []string
		want   int
	}{
		{name: "bob counts", change: nil, want: 0},
		{
			name: "bob cannot sign in", want: 1,
			change: []string{"UPDATE principals SET subject = 'gone:bob' WHERE id = 'prn-bob'"},
		},
		{name: "the membership is suspended", change: []string{suspend}, want: 1},
		{
			name: "the membership ended", want: 1,
			change: []string{"UPDATE group_members SET removed_at_ms = 5"},
		},
		{name: "the group is deleted", want: 1, change: []string{"UPDATE principal_groups SET deleted_at_ms = 5"}},
		{
			name: "the grant is revoked", want: 1,
			change: []string{"UPDATE grants SET revoked_at_ms = 5 WHERE id = 'grt-admins'"},
		},
		{
			name: "bob is a temporary administrator with no sign-in", want: 0,
			change: []string{
				"UPDATE principals SET subject = 'gone:bob' WHERE id = 'prn-bob'",
				record + "('prn-bob', 'gone:bob', 1000, 1, 'host', 'test', NULL)",
			},
		},
		{
			name: "bob is deleted", want: 1,
			change: []string{"UPDATE principals SET deleted_at_ms = 5 WHERE id = 'prn-bob'"},
		},
		{
			name: "bob is of a namespace", want: 1,
			change: []string{"UPDATE principals SET namespace_id = 'ns-acme' WHERE id = 'prn-bob'"},
		},
		{
			name: "bob is a service", want: 1,
			change: []string{"UPDATE principals SET kind = 'service' WHERE id = 'prn-bob'"},
		},
		{
			name: "bob is disabled", want: 1,
			change: []string{"UPDATE principals SET disabled_at_ms = 5 WHERE id = 'prn-bob'"},
		},
		{
			name: "the record of bob ended early", want: 1,
			change: []string{record + "('prn-bob', 'corp:bob', 1000, 1, 'host', 'test', 5)"},
		},
		{
			name: "the record of alice ended early", want: 0,
			change: []string{suspend, "UPDATE temp_admins SET ended_at_ms = 5 WHERE principal_id = 'prn-alice'"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openInternalTemplated(t)

			for _, query := range slices.Concat(seed, tc.change) {
				if err := s.ExecForTest(t.Context(), query); err != nil {
					t.Fatalf("exec %q: %v", query, err)
				}
			}

			s.SetSignInFacts(signinpath.NewFacts([]string{"corp"}, nil))

			records, err := s.ListLastSiteAdministratorExpiries(t.Context(), time.UnixMilli(10), time.UnixMilli(200))
			if err != nil || len(records) != tc.want {
				t.Fatalf("records = %d, %v, want %d", len(records), err, tc.want)
			}
		})
	}
}
