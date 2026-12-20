package lockwatchsvc

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/setting"
)

// SettingLimit is the key of the namespace setting that holds the age at which
// a lock is held for too long.
const SettingLimit = "lock.heldTooLongLimit"

// The bounds and the default of the limit.
const (
	// DefaultLimit is the limit of a namespace where nobody set another value.
	DefaultLimit = time.Hour
	// MinLimit is the smallest limit. The check runs once each Interval, so a
	// smaller limit gives no earlier notification.
	MinLimit = time.Minute
	// MaxLimit is the largest limit: 30 days.
	MaxLimit = 30 * 24 * time.Hour
)

// errLimitRange is the reason of a refused limit. It holds no value, so a
// hostile value never reaches an answer or a log line.
var errLimitRange = fmt.Errorf("give a duration from %s to %s, for example 1h0m0s or 90m",
	MinLimit, MaxLimit)

// ErrLimit reports a limit that is not a duration in the bounds.
var ErrLimit = errors.New("invalid lock limit")

// ParseLimit returns the limit that value gives. It refuses a value that is
// not a Go duration, a value with spaces, and a value outside MinLimit and
// MaxLimit. It changes no value to make it valid.
func ParseLimit(value string) (time.Duration, error) {
	if value == "" || strings.TrimSpace(value) != value {
		return 0, fmt.Errorf("%w: %w", ErrLimit, errLimitRange)
	}

	d, err := time.ParseDuration(value)
	if err != nil || d < MinLimit || d > MaxLimit {
		return 0, fmt.Errorf("%w: %w", ErrLimit, errLimitRange)
	}

	return d, nil
}

// SettingDeclarations returns the declaration of the limit, for the settings
// resource of a namespace. The database layer holds it. The change applies at
// the next run of the check.
func SettingDeclarations() []setting.Declaration {
	return []setting.Declaration{{
		Key: SettingLimit, Level: setting.LevelNamespace, Kind: setting.KindString,
		Default: DefaultLimit.String(), Secret: false, Database: true, StaticCredentialHost: false,
		Apply: setting.ApplyLive,
		Check: func(value string) error {
			if _, err := ParseLimit(value); err != nil {
				return errLimitRange
			}

			return nil
		},
		// The limit changes when a notification comes. It grants nothing and
		// hides no record.
		ReducesSecurity: nil,
		Doc: fmt.Sprintf("The age at which a lock or a manual lock on a stack or workspace is held for too "+
			"long: a duration from %s to %s. The server then sends one lock.held-too-long notification for "+
			"the lock.", MinLimit, MaxLimit),
		Limit: 0,
	}}
}
