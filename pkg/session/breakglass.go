package session

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/setting"
)

// SettingBreakGlassMaxLength is the key of the installation setting that
// sets the longest time a session of a break-glass account lasts. The limit
// is absolute: it counts from the sign-in and no use moves it. The settings
// resource shows the effective value and its source.
const SettingBreakGlassMaxLength = "session.breakGlassMaxLength"

// Bounds of the break-glass session limit.
const (
	// DefaultBreakGlassMaxLength is the limit of a break-glass session when no
	// administrator set another one.
	DefaultBreakGlassMaxLength = time.Hour
	// MinBreakGlassMaxLength is the shortest limit that the setting accepts.
	MinBreakGlassMaxLength = MinIdle
	// MaxBreakGlassMaxLength is the longest limit that the setting accepts.
	MaxBreakGlassMaxLength = 12 * time.Hour
)

// errBreakGlassLimit is the reason of a value that the setting refuses. The
// settings resource shows the text, so it holds no value.
var errBreakGlassLimit = errors.New("the value is not a duration of 5 minutes to 12 hours in whole seconds")

// ParseBreakGlassMaxLength parses the value of SettingBreakGlassMaxLength. It
// returns ErrInvalid for a value that is not a Go duration of
// MinBreakGlassMaxLength to MaxBreakGlassMaxLength in whole seconds.
func ParseBreakGlassMaxLength(value string) (time.Duration, error) {
	d, err := time.ParseDuration(value)
	if err != nil || d < MinBreakGlassMaxLength || d > MaxBreakGlassMaxLength || d%time.Second != 0 {
		return 0, fmt.Errorf("%w: %w", ErrInvalid, errBreakGlassLimit)
	}

	return d, nil
}

// SettingDeclarations returns the declarations of the settings of the console
// sessions, for the settings resource of the installation. The database layer
// holds each one, and the static layer can lock each one.
func SettingDeclarations() []setting.Declaration {
	return append(breakGlassSettingDeclarations(), KeyRotationSettingDeclarations()...)
}

// breakGlassSettingDeclarations returns the declaration of the break-glass
// session limit.
func breakGlassSettingDeclarations() []setting.Declaration {
	return []setting.Declaration{
		{
			Key: SettingBreakGlassMaxLength, Level: setting.LevelInstallation, Kind: setting.KindString,
			Default: DefaultBreakGlassMaxLength.String(), Secret: false, Database: true, StaticCredentialHost: false,
			Apply: setting.ApplyLive,
			Check: func(value string) error {
				_, err := ParseBreakGlassMaxLength(value)

				return err
			},
			// A longer limit gives the elevated session more time.
			ReducesSecurity: func(old, next string) bool {
				o, oErr := ParseBreakGlassMaxLength(old)
				n, nErr := ParseBreakGlassMaxLength(next)

				return oErr != nil || nErr != nil || n > o
			},
			Doc: fmt.Sprintf("The longest time a session of a break-glass account lasts, as a duration: %s to %s. "+
				"The time counts from the sign-in, and no use of the session moves it.",
				MinBreakGlassMaxLength, MaxBreakGlassMaxLength),
			Limit: 0,
		},
	}
}

// ErrBreakGlassLimitUnread reports that the server could not read a valid
// limit of a break-glass session. The session check fails closed: no session
// of a break-glass account authenticates while the limit is unknown.
var ErrBreakGlassLimitUnread = errors.New("the break-glass session limit could not be read")

// BreakGlassLimit reads the effective limit of a break-glass session. An
// error, or a value that is not valid, makes each check of a break-glass
// session fail closed with ErrBreakGlassLimitUnread.
type BreakGlassLimit func(ctx context.Context) (time.Duration, error)

// SetBreakGlassLimit sets the reader of the limit of a break-glass session
// and the recorder of a failed read. Without a reader, the limit is
// DefaultBreakGlassMaxLength. failed records one failed read: a reader error
// or a value outside the bounds, as an error that wraps
// ErrBreakGlassLimitUnread. The record is the log line and the audit entry
// that a person reads to learn why a break-glass session was refused. It
// returns ErrMissingDependency for a reader without a recorder, so that no
// failed read goes without a record.
func (s *Sessions) SetBreakGlassLimit(read BreakGlassLimit, failed func(ctx context.Context, err error)) error {
	if read != nil && failed == nil {
		return fmt.Errorf("%w: recorder of a failed break-glass limit read", ErrMissingDependency)
	}

	s.breakGlass = read
	s.breakGlassFailed = failed

	return nil
}

// BreakGlassMaxLength returns the limit of a break-glass session now. It
// fails closed: a reader that fails, or that answers a value outside the
// bounds, gives an error that wraps ErrBreakGlassLimitUnread, never the
// default and never no limit. Each failure goes to the recorder first.
func (s *Sessions) BreakGlassMaxLength(ctx context.Context) (time.Duration, error) {
	if s.breakGlass == nil {
		return DefaultBreakGlassMaxLength, nil
	}

	d, err := s.breakGlass(ctx)

	var fail error

	switch {
	case err != nil:
		fail = fmt.Errorf("%w: %w", ErrBreakGlassLimitUnread, err)
	case d < MinBreakGlassMaxLength || d > MaxBreakGlassMaxLength || d%time.Second != 0:
		// Defense in depth: the setting check and the reader parse the value
		// too. This check stays so that a reader that answers a value out of
		// the bounds never sets the limit; it does not rely on them.
		fail = fmt.Errorf("%w: the value is outside %s to %s",
			ErrBreakGlassLimitUnread, MinBreakGlassMaxLength, MaxBreakGlassMaxLength)
	default:
		return d, nil
	}

	// SetBreakGlassLimit refuses a reader without a recorder. This check
	// stays so that a Sessions value built another way still fails closed.
	if s.breakGlassFailed != nil {
		s.breakGlassFailed(ctx, fail)
	}

	return 0, fail
}

// limitsFor returns the limits that apply to a session of the owner o. A
// break-glass account has a maximum length of at most the break-glass limit,
// and an idle limit within it. It returns an error that wraps
// ErrBreakGlassLimitUnread when the limit of a break-glass account cannot be
// read.
func (s *Sessions) limitsFor(ctx context.Context, o *Owner, l Limits) (Limits, error) {
	if !o.BreakGlass {
		return l, nil
	}

	limit, err := s.BreakGlassMaxLength(ctx)
	if err != nil {
		return Limits{}, err
	}

	l.MaxLength = min(l.MaxLength, limit)
	l.Idle = min(l.Idle, l.MaxLength)

	return l, nil
}
