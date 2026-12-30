package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/stack"
)

func TestHeldJournalWriter(t *testing.T) {
	t.Parallel()
	for name, backup := range map[string]bool{"cleanup": false, "backup": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openChangeOrderStore(t)
			var cfg stack.UpdatesConfig
			cfg.Updates, cfg.Checkpoints, cfg.Stacks, cfg.Events = s, s, s, s
			storetest.CheckHeldJournalWriter(
				t,
				stackHoldFixture(t, s),
				&cfg,
				storetest.JournalWriterFixture{Namespaces: s, Rows: s, Store: s, Backup: backup},
			)
		})
	}
}

func TestDirectStackWithWriter(t *testing.T) {
	t.Parallel()
	s := openChangeOrderStore(t)
	storetest.CheckDirectStackWithWriter(t, s, stackHoldFixture(t, s))
}
