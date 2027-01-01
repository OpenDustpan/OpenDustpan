package launcherfiles_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/source/fileset/launcherfiles"
	"opendustpan.org/opendustpan/internal/source/fileset/launcherfilestest"
)

func TestUnpack(t *testing.T) {
	t.Parallel()
	launcherfilestest.Run(t, launcherfiles.Unpacker{})
}
