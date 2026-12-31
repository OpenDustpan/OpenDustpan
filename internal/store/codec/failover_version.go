package codec

import (
	"errors"
	"fmt"
	"math"

	"opendustpan.org/opendustpan/pkg/backup"
)

// maxBackupFailoverVersion is the highest failover version that a restore
// accepts from a backup of another installation. A version goes up by one at
// each failover and each restore, so a true version does not come near it: at
// one restore each second, it takes more than 30000 years. A backup is not
// authenticated, and a version near the end of the 64-bit range would leave no
// number for the next restore.
const maxBackupFailoverVersion int64 = 1 << 40

// ErrFailoverVersionsUsedUp reports that no failover version is left above the
// highest one that the installation used.
var ErrFailoverVersionsUsedUp = errors.New("no failover version is left")

// CheckBackupFailoverVersion returns backup.ErrCorrupt when version, the
// failover version of the namespace name in a backup, is below 1 or above the
// limit. used is the highest version that the installation used. A backup of
// this installation can hold used, so the limit is never below it.
func CheckBackupFailoverVersion(name string, version, used int64) error {
	limit := max(maxBackupFailoverVersion, used)

	if version < 1 || version > limit {
		return fmt.Errorf("staged namespace %q has the failover version %d, want 1 to %d: %w",
			name, version, limit, backup.ErrCorrupt)
	}

	return nil
}

// NextFailoverVersion returns the version above used, the highest failover
// version in use. It returns ErrFailoverVersionsUsedUp when there is none.
//
// Defense in depth: the stage refuses a backup with a version above the limit.
// This check does not rely on it. It stops a swap that would store a number
// that does not fit.
func NextFailoverVersion(used int64) (int64, error) {
	if used < 0 || used == math.MaxInt64 {
		return 0, fmt.Errorf("%w: the highest one in use is %d", ErrFailoverVersionsUsedUp, used)
	}

	return used + 1, nil
}
