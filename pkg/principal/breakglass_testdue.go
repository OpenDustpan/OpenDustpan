package principal

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/setting"
)

// SettingBreakGlassTestPeriod is the key of the installation setting that
// sets how often each break-glass account must have a test. A test is a real
// sign-in of the account. The settings resource shows the effective value and
// its source.
const SettingBreakGlassTestPeriod = "principal.breakGlassTestPeriod"

// Bounds of the break-glass test period.
const (
	// DefaultBreakGlassTestPeriod is the test period when no administrator
	// set another one: 30 days.
	DefaultBreakGlassTestPeriod = 30 * 24 * time.Hour
	// MinBreakGlassTestPeriod is the shortest period that the setting
	// accepts: 1 day.
	MinBreakGlassTestPeriod = 24 * time.Hour
	// MaxBreakGlassTestPeriod is the longest period that the setting
	// accepts: 45 days.
	MaxBreakGlassTestPeriod = 45 * 24 * time.Hour
)

// errBreakGlassTestPeriod is the reason of a value that the setting refuses.
// The settings resource shows the text, so it holds no value.
var errBreakGlassTestPeriod = errors.New("the value is not a duration of 24 hours to 1080 hours in whole seconds")

// ParseBreakGlassTestPeriod parses the value of SettingBreakGlassTestPeriod.
// It returns ErrInvalid for a value that is not a Go duration of
// MinBreakGlassTestPeriod to MaxBreakGlassTestPeriod in whole seconds.
func ParseBreakGlassTestPeriod(value string) (time.Duration, error) {
	d, err := time.ParseDuration(value)
	if err != nil || d < MinBreakGlassTestPeriod || d > MaxBreakGlassTestPeriod || d%time.Second != 0 {
		return 0, fmt.Errorf("%w: %w", ErrInvalid, errBreakGlassTestPeriod)
	}

	return d, nil
}

// BreakGlassTestSettingDeclarations returns the declaration of the break-glass
// test period, for the settings resource of the installation. The database
// layer holds it, and the static layer can lock it.
func BreakGlassTestSettingDeclarations() []setting.Declaration {
	return []setting.Declaration{
		{
			Key: SettingBreakGlassTestPeriod, Level: setting.LevelInstallation, Kind: setting.KindString,
			Default: DefaultBreakGlassTestPeriod.String(), Secret: false, Database: true,
			StaticCredentialHost: false, Apply: setting.ApplyLive,
			Check: func(value string) error {
				_, err := ParseBreakGlassTestPeriod(value)

				return err
			},
			// A longer period lets a break-glass account stay untested longer.
			ReducesSecurity: func(old, next string) bool {
				o, oErr := ParseBreakGlassTestPeriod(old)
				n, nErr := ParseBreakGlassTestPeriod(next)

				return oErr != nil || nErr != nil || n > o
			},
			Doc: fmt.Sprintf("How often each break-glass account must have a test sign-in, as a duration: %s to %s. "+
				"The list of the break-glass accounts marks an account as due when its last sign-in, or its "+
				"creation when it never signed in, is this long ago or longer.",
				MinBreakGlassTestPeriod, MaxBreakGlassTestPeriod),
			Limit: 0,
		},
	}
}

// breakGlassTestPeriod reads the effective test period. An error or a value
// that is not valid makes BreakGlassTestPeriodNow fail.
type breakGlassTestPeriod func(ctx context.Context) (time.Duration, error)

// BreakGlassSignInReader reads the last sign-in of the break-glass accounts.
// A sign-in of a break-glass account is its test.
type BreakGlassSignInReader interface {
	// LastBreakGlassSignIns returns the time of the last sign-in of each
	// break-glass person of the installation that is not deleted and signed
	// in at least once, keyed by the principal ID. A person that is not a
	// break-glass account, a principal of a namespace and a deleted account
	// have no key. It returns ErrBreakGlassUnavailable when the store cannot
	// read.
	LastBreakGlassSignIns(ctx context.Context) (map[string]time.Time, error)
}

// WithBreakGlassTestPeriod returns a copy of s that reads the test period
// through read. A nil read gives DefaultBreakGlassTestPeriod. The copy shares
// every other dependency with s.
func (s *Service) WithBreakGlassTestPeriod(read func(ctx context.Context) (time.Duration, error)) *Service {
	out := *s
	out.testPeriod = read

	return &out
}

// BreakGlassTestPeriodNow returns the effective test period. A service with
// no reader has no setting, so the period is DefaultBreakGlassTestPeriod.
// Fail closed: a reader that fails, or that answers a value outside the
// bounds, returns ErrBreakGlassUnavailable and no period. The default could be
// longer than the stored value, so the service never uses it in place of a
// value that it cannot read.
func (s *Service) BreakGlassTestPeriodNow(ctx context.Context) (time.Duration, error) {
	if s.testPeriod == nil {
		return DefaultBreakGlassTestPeriod, nil
	}

	d, err := s.testPeriod(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the break-glass test period: %w: %w", ErrBreakGlassUnavailable, err)
	}

	// Defense in depth: the reader of the setting parses the value with its
	// bounds too. This check stays so that a reader that skips the parse
	// never gives a period outside the bounds.
	if d < MinBreakGlassTestPeriod || d > MaxBreakGlassTestPeriod {
		return 0, fmt.Errorf("read the break-glass test period: the period %s is out of bounds: %w",
			d, ErrBreakGlassUnavailable)
	}

	return d, nil
}

// LastBreakGlassTests returns the time of the last sign-in, the last test, of
// each account of accounts that signed in at least once, keyed by the
// principal ID. Each account must be a break-glass person of the
// installation: it returns ErrNotBreakGlass for any other principal. It
// returns ErrBreakGlassUnavailable when the store cannot read the sign-ins.
func (s *Service) LastBreakGlassTests(ctx context.Context, accounts []Principal) (map[string]time.Time, error) {
	for i := range accounts {
		// Defense in depth: ListBreakGlassAccounts gives only break-glass
		// persons of the installation. This check stays so that a new caller
		// cannot get a test time for another principal. It does not rely on
		// the list or on the store, which reads break-glass rows only.
		if a := &accounts[i]; !a.BreakGlass || a.Kind != KindPerson || a.Namespace != "" {
			return nil, fmt.Errorf("last test of principal %s: %w", a.ID, ErrNotBreakGlass)
		}
	}

	reader, ok := s.store.(BreakGlassSignInReader)
	// Defense in depth: the built-in stores implement the read. This check
	// stays so that a store without it fails closed and never shows an
	// account as tested. It does not rely on the wiring of the server.
	if !ok {
		return nil, fmt.Errorf("read the break-glass sign-ins: %w", ErrBreakGlassUnavailable)
	}

	last, err := reader.LastBreakGlassSignIns(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the break-glass sign-ins: %w", err)
	}

	out := make(map[string]time.Time, len(accounts))

	for i := range accounts {
		if at, found := last[accounts[i].ID]; found {
			out[accounts[i].ID] = at
		}
	}

	return out, nil
}

// BreakGlassTestDue returns the time at which the next test of a break-glass
// account is due, and whether it is due at the time now. The account was made
// at created, and its last test is last, or zero when it never signed in. The
// next test is due one period after the later of the two. It returns
// ErrInvalid for a period outside the bounds of the setting.
func BreakGlassTestDue(created, last, now time.Time, period time.Duration) (time.Time, bool, error) {
	// Defense in depth: BreakGlassTestPeriodNow gives only a period inside
	// the bounds. This check stays so that a new caller cannot use a period
	// of zero or less, which would hide a due test. It does not rely on the
	// settings service or on the reader of the setting.
	if period < MinBreakGlassTestPeriod || period > MaxBreakGlassTestPeriod {
		return time.Time{}, false, fmt.Errorf("break-glass test period %s: %w", period, ErrInvalid)
	}

	from := created
	if last.After(from) {
		from = last
	}

	due := from.Add(period)

	return due, !now.Before(due), nil
}
