package session

import (
	"errors"
	"fmt"
	"strconv"

	"opendustpan.org/opendustpan/pkg/setting"
)

// SettingKeyRotationDays is the key of the installation setting that holds
// the period between two session key versions, in days.
const SettingKeyRotationDays = "session.keyRotationDays"

// The bounds and the default of the rotation period. The seal budget of a
// version is computed for 30 days, so a period can be shorter, never longer.
const (
	DefaultKeyRotationDays = 30
	MinKeyRotationDays     = 1
	MaxKeyRotationDays     = 30
)

// ErrKeyRotationDays reports a rotation period that is not a whole number
// from MinKeyRotationDays to MaxKeyRotationDays.
var ErrKeyRotationDays = errors.New("invalid session key rotation period")

// ParseKeyRotationDays returns the period that value holds. It returns
// ErrKeyRotationDays for a value that is not a whole number from
// MinKeyRotationDays to MaxKeyRotationDays.
func ParseKeyRotationDays(value string) (int, error) {
	days, err := strconv.Atoi(value)
	if err != nil || days < MinKeyRotationDays || days > MaxKeyRotationDays {
		return 0, fmt.Errorf("%w: %s must be a whole number from %d to %d",
			ErrKeyRotationDays, SettingKeyRotationDays, MinKeyRotationDays, MaxKeyRotationDays)
	}

	return days, nil
}

// KeyRotationSettingDeclarations returns the declaration of the rotation
// period for the settings resource of the installation. The database layer
// holds it, and the ring reads it at each reload. A longer period is weaker.
func KeyRotationSettingDeclarations() []setting.Declaration {
	return []setting.Declaration{
		{
			Key: SettingKeyRotationDays, Level: setting.LevelInstallation, Kind: setting.KindInt,
			Default: strconv.Itoa(DefaultKeyRotationDays), Secret: false, Database: true,
			StaticCredentialHost: false, Apply: setting.ApplyLive,
			Check: func(value string) error {
				_, err := ParseKeyRotationDays(value)

				return err
			},
			ReducesSecurity: func(old, next string) bool {
				o, oErr := ParseKeyRotationDays(old)
				n, nErr := ParseKeyRotationDays(next)

				return oErr != nil || nErr != nil || n > o
			},
			Doc: fmt.Sprintf("The days between two session key versions: %d to %d. "+
				"The ring reads the value at its next reload.", MinKeyRotationDays, MaxKeyRotationDays),
			Limit: 0,
		},
	}
}
