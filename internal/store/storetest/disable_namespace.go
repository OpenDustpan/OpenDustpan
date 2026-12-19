package storetest

import (
	"context"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
)

type disableNamespaceStore interface {
	principal.Store
	DisableNoticeCount(t *testing.T) int
	ExecForTest(ctx context.Context, query string, args ...any) error
}

// DisableNamespaceFixture exposes the adapter and its test connection.
type DisableNamespaceFixture struct {
	Store           disableNamespaceStore
	Outbox          notify.Outbox
	Rename          func(*testing.T, string, string)
	ForeignKeyError string
}

// RunDisableNamespace keeps the foreign key on the backing table. The view
// changes only what the lookup sees after the conditional disable.
func RunDisableNamespace(t *testing.T, open func(*testing.T) DisableNamespaceFixture) {
	t.Helper()
	for _, tc := range []struct {
		name  string
		fault string
	}{
		{"name reuse", ""},
		{"missing owner", `ALTER TABLE namespaces RENAME TO notice_owners;
 CREATE VIEW namespaces AS SELECT name, primary_installation, failover_version, created_at_ms,
 allow_forced_writes, allow_unlocked_writes, id FROM notice_owners WHERE name <> 'renamed-team'
 OR NOT EXISTS (SELECT 1 FROM principals WHERE disabled_at_ms IS NOT NULL)`},
		{"invalid name", `UPDATE namespaces SET name = 'bad/name' WHERE name = 'renamed-team'`},
		{"invalid ID", `INSERT INTO namespaces(name, primary_installation, failover_version, created_at_ms, id)
 VALUES ('damaged', '', 1, 0, 'ns-bad/id');
 UPDATE principals SET namespace_id = 'ns-bad/id' WHERE namespace_id =
 (SELECT id FROM namespaces WHERE name = 'renamed-team')`},
		// The ID lookup sees the owner. The reverse lookup sees the other ID first.
		{"different owner", `ALTER TABLE namespaces RENAME TO notice_owners;
 CREATE VIEW namespaces AS SELECT 'claimed' AS name, primary_installation, failover_version, created_at_ms,
 allow_forced_writes, allow_unlocked_writes, id FROM notice_owners ORDER BY notice_owners.name`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := open(t)
			want := 2
			var inject func()
			if tc.fault != "" {
				want = 0
				inject = func() { f.inject(t, tc.fault) }
			}
			principaltest.RunDisableNamespace(t, f.Store, f.Outbox, f.Rename, inject)
			if got := f.Store.DisableNoticeCount(t); got != want {
				t.Fatalf("disable notices across all scopes = %d, want %d", got, want)
			}
		})
	}
}

func (f *DisableNamespaceFixture) inject(t *testing.T, fault string) {
	t.Helper()
	err := f.Store.ExecForTest(t.Context(), "DELETE FROM namespaces WHERE name = 'renamed-team'")
	if err == nil || !strings.Contains(err.Error(), f.ForeignKeyError) {
		t.Fatal("the foreign key must prevent deletion")
	}
	if err = f.Store.ExecForTest(t.Context(), fault); err != nil {
		t.Fatal("prepare the namespace read")
	}
}
