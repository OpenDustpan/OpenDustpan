package postgres

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// TestSettingsAttachmentsOfAGoneUnit asks the write of the settings directly for the
// attachments of a unit. A unit that is gone, or that is in another namespace, must not
// look like a unit with no attachment.
func TestSettingsAttachmentsOfAGoneUnit(t *testing.T) {
	t.Parallel()

	s := openKeepLockStore(t, testPostgresURL(t))

	for _, stmt := range []string{
		`INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)
			VALUES ('acme', 'home', 1, 0, 'ns-acme'), ('other', 'home', 1, 0, 'ns-other')`,
		`INSERT INTO inventory (namespace, tool, name, unit_id, display_name, last_changed_ms)
			VALUES ('acme', 'opentofu', 'a', 'ws-a', 'a', 0), ('other', 'opentofu', 'b', 'ws-b', 'b', 0)`,
	} {
		if _, err := s.pool.Exec(t.Context(), stmt); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	tx := settingsTx{q: s.queries}

	got, err := tx.ProfileAttachments(t.Context(), "acme", "ws-a")
	if err != nil || len(got) != 0 {
		t.Errorf("a unit with no attachment = %v, %v, want none and no error", got, err)
	}

	for _, id := range []string{"ws-gone", "ws-b", ""} {
		if _, err = tx.ProfileAttachments(t.Context(), "acme", id); !errors.Is(err, unitsettings.ErrUnknownUnit) {
			t.Errorf("unit %q = %v, want ErrUnknownUnit", id, err)
		}
	}
}
