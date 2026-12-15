package sqlite

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/access/accesstest"
)

func TestDelegationOneConnection(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	s.conn.SetMaxOpenConns(1)
	accesstest.RunDelegationOneConnection(t, s, s.SettingStore())
}
