package stack

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/setting"
)

// SettingSupersededGraceMinutes is the key of the installation setting that
// holds the grace period of a superseded checkpoint blob, in minutes: the
// sweep deletes a marked blob only when its mark is older than this period.
const SettingSupersededGraceMinutes = "stack.supersededGraceMinutes"

// The bounds and the default of the grace period, in minutes. The grace must
// be longer than the longest read of a checkpoint blob: a blob write or read
// attempt ends before blob.UnnamedGracePeriod, so the floor is that period.
// The ceiling keeps a marked blob for at most 7 days.
const (
	MinSupersededGraceMinutes     = int(blob.UnnamedGracePeriod / time.Minute)
	DefaultSupersededGraceMinutes = MinSupersededGraceMinutes
	MaxSupersededGraceMinutes     = 7 * 24 * 60
)

// ErrSupersededGrace reports a grace period that is not a whole number of
// minutes from MinSupersededGraceMinutes to MaxSupersededGraceMinutes.
var ErrSupersededGrace = errors.New("invalid grace period of superseded checkpoint blobs")

// ParseSupersededGrace returns the grace period that value holds. It returns
// ErrSupersededGrace for a value that is not a whole decimal number of
// minutes from MinSupersededGraceMinutes to MaxSupersededGraceMinutes.
func ParseSupersededGrace(value string) (time.Duration, error) {
	minutes, err := strconv.Atoi(value)
	if err != nil || minutes < MinSupersededGraceMinutes || minutes > MaxSupersededGraceMinutes ||
		strconv.Itoa(minutes) != value {
		return 0, fmt.Errorf("%w: %s must be a whole number from %d to %d",
			ErrSupersededGrace, SettingSupersededGraceMinutes, MinSupersededGraceMinutes, MaxSupersededGraceMinutes)
	}

	return time.Duration(minutes) * time.Minute, nil
}

// SupersededGraceDeclarations returns the declaration of the grace period
// for the settings resource of the installation. The database layer holds it,
// and the sweep reads it at each run. A shorter period is weaker: a reader of
// an old checkpoint has less time before its blob goes.
func SupersededGraceDeclarations() []setting.Declaration {
	return []setting.Declaration{
		{
			Key: SettingSupersededGraceMinutes, Level: setting.LevelInstallation, Kind: setting.KindInt,
			Default: strconv.Itoa(DefaultSupersededGraceMinutes), Secret: false, Database: true,
			StaticCredentialHost: false, Apply: setting.ApplyLive,
			Check: func(value string) error {
				_, err := ParseSupersededGrace(value)

				return err
			},
			ReducesSecurity: func(old, next string) bool {
				o, oErr := ParseSupersededGrace(old)
				n, nErr := ParseSupersededGrace(next)

				return oErr != nil || nErr != nil || n < o
			},
			Doc: fmt.Sprintf("The minutes that a checkpoint blob that a later save replaced stays before the "+
				"sweep deletes it: %d to %d. The sweep reads the value at each run, about every 15 minutes.",
				MinSupersededGraceMinutes, MaxSupersededGraceMinutes),
			Limit: 0,
		},
	}
}

// supersededGrace returns the grace period of the next sweep run: the value
// of the reader, or the default when the service has no reader. It returns
// ErrSupersededGrace for a period below the floor.
func (s *Updates) supersededGrace(ctx context.Context) (time.Duration, error) {
	if s.grace == nil {
		return time.Duration(DefaultSupersededGraceMinutes) * time.Minute, nil
	}

	grace, err := s.grace(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the grace period: %w", err)
	}

	// Defense in depth: the check of the setting refuses a value below the
	// floor at the write. This check stays so that a stored value of another
	// version, or a new reader, cannot make the sweep delete a blob that a
	// reader may still use.
	if grace < blob.UnnamedGracePeriod || grace > time.Duration(MaxSupersededGraceMinutes)*time.Minute {
		return 0, fmt.Errorf("%w: %s is outside %d to %d minutes",
			ErrSupersededGrace, grace, MinSupersededGraceMinutes, MaxSupersededGraceMinutes)
	}

	return grace, nil
}
