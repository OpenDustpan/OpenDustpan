package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/pkg/access/accesstest"
)

func TestDelegationOneConnection(t *testing.T) {
	t.Parallel()
	s := openStoreURL(t, pgtest.MigratedURL(t, testURL(t))+"&pool_max_conns=1")
	accesstest.RunDelegationOneConnection(t, s, s.SettingStore())
}
