package mfa

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/setting"
)

// Keys of the installation settings of built-in MFA. The settings resource
// shows the effective value and the source of each one.
const (
	// SettingEnabled turns built-in MFA on.
	SettingEnabled = "mfa.enabled"
	// SettingRequireForAll asks each password sign-in for a second factor.
	SettingRequireForAll = "mfa.requireForAll"
	// SettingEnrollmentGraceDays is the count of days in which a person with
	// no factor can skip the enrollment.
	SettingEnrollmentGraceDays = "mfa.enrollmentGraceDays"
	// SettingEnrollmentCodeLife is the life of a new enrollment code, as a Go
	// duration.
	SettingEnrollmentCodeLife = "mfa.enrollmentCodeLife"
)

// The text forms of a boolean setting.
const (
	textTrue  = "true"
	textFalse = "false"
)

// errSettingValue is the reason of a value that a check of these settings
// refuses. The settings resource shows the text, so it holds no value.
var errSettingValue = errors.New("the value is outside the allowed values")

// errRequireForAll is the reason of a refused "true" of SettingRequireForAll.
var errRequireForAll = errors.New(
	"a person with no factor cannot enroll one at the sign-in in this version, so the value true would lock them out",
)

// PolicySource reads the MFA policy of the installation.
type PolicySource interface {
	// Policy returns the effective policy. With an error it returns
	// StrictPolicy, so that a caller that uses the value still fails closed.
	Policy(ctx context.Context) (Policy, error)
}

// StrictPolicy returns the policy that applies when the stored policy cannot
// be read: built-in MFA is on, each person needs a second factor, and no grace
// applies.
func StrictPolicy() Policy {
	p := DefaultPolicy()
	p.Enabled, p.RequireForAll = true, true

	return p
}

// SettingDeclarations returns the declarations of the settings of built-in
// MFA, for the settings resource of the installation. The database layer holds
// each one, and a change applies live.
func SettingDeclarations() []setting.Declaration {
	return []setting.Declaration{
		boolDeclaration(SettingEnabled,
			"Built-in MFA. On asks a person with a factor for a second factor after a password."),
		requireForAllDeclaration(),
		{
			Key: SettingEnrollmentGraceDays, Level: setting.LevelInstallation, Kind: setting.KindInt, Default: "0",
			Secret: false, Database: true, StaticCredentialHost: false, Apply: setting.ApplyLive, Check: checkGrace,
			ReducesSecurity: graceReducesSecurity,
			Doc: fmt.Sprintf("The days in which a person with no factor can skip the enrollment: 0 to %d.",
				MaxEnrollmentGraceDays),
			Limit: 0,
		},
		{
			Key: SettingEnrollmentCodeLife, Level: setting.LevelInstallation, Kind: setting.KindString,
			Default: DefaultEnrollmentCodeLife.String(), Secret: false, Database: true, StaticCredentialHost: false,
			Apply: setting.ApplyLive, ReducesSecurity: codeLifeReducesSecurity,
			Check: func(value string) error {
				_, err := ParseEnrollmentCodeLife(value)

				return err
			},
			Doc: fmt.Sprintf("The life of a new enrollment code, as a duration: %s to %s.",
				MinEnrollmentCodeLife, MaxEnrollmentCodeLife),
			Limit: 0,
		},
	}
}

// codeLifeReducesSecurity reports a longer life. A value that is not a life
// counts as weaker.
func codeLifeReducesSecurity(old, next string) bool {
	o, oErr := ParseEnrollmentCodeLife(old)
	n, nErr := ParseEnrollmentCodeLife(next)

	return oErr != nil || nErr != nil || n > o
}

// ParseEnrollmentCodeLife parses the value of SettingEnrollmentCodeLife. It
// returns ErrInvalid for a value that is not a Go duration of
// MinEnrollmentCodeLife to MaxEnrollmentCodeLife in whole seconds.
//
// Defense in depth: the settings resource checks each value before it stores
// it, and EnrollmentCode.Validate checks the life of each code. This check does
// not rely on them.
func ParseEnrollmentCodeLife(value string) (time.Duration, error) {
	d, err := time.ParseDuration(value)
	if err != nil || d < MinEnrollmentCodeLife || d > MaxEnrollmentCodeLife || d%time.Second != 0 {
		return 0, fmt.Errorf("%w: %w", ErrInvalid, errSettingValue)
	}

	return d, nil
}

// requireForAllDeclaration returns the declaration of SettingRequireForAll. Its
// check refuses "true": a person with no factor would get no session, and only a
// session can enroll a factor. The check also covers a stored value of another
// version or of a restored backup, which the settings resource then ignores.
func requireForAllDeclaration() setting.Declaration {
	d := boolDeclaration(SettingRequireForAll,
		"Each password sign-in needs a second factor while built-in MFA is on. This version refuses true.")
	d.Check = func(value string) error {
		if value != textFalse {
			return errRequireForAll
		}

		return nil
	}

	return d
}

// boolDeclaration returns the declaration of a boolean setting that is off by
// default and makes the installation weaker when it turns off.
func boolDeclaration(key, doc string) setting.Declaration {
	return setting.Declaration{
		Key: key, Level: setting.LevelInstallation, Kind: setting.KindBool, Default: textFalse,
		Secret: false, Database: true, StaticCredentialHost: false, Apply: setting.ApplyLive, Check: nil,
		// Fail closed: an old value other than "false" counts as on.
		ReducesSecurity: func(old, next string) bool { return old != textFalse && next != textTrue },
		Doc:             doc, Limit: 0,
	}
}

// graceReducesSecurity reports a longer grace. A value that is not a number
// counts as weaker.
func graceReducesSecurity(old, next string) bool {
	o, oErr := strconv.Atoi(old)
	n, nErr := strconv.Atoi(next)

	return oErr != nil || nErr != nil || n > o
}

func checkGrace(value string) error {
	_, err := parseGrace(value)

	return err
}

func parseGrace(value string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 || n > MaxEnrollmentGraceDays {
		return 0, errSettingValue
	}

	return n, nil
}

// ParsePolicy builds the policy from the effective texts of the three
// settings. It returns StrictPolicy and ErrInvalid for a text that is not
// valid.
//
// Defense in depth: the settings resource checks each value before it stores
// it. This check does not rely on that, so that a row of another version or of
// a restored backup never turns MFA off.
func ParsePolicy(enabled, requireForAll, graceDays string) (Policy, error) {
	p := DefaultPolicy()

	for _, b := range []struct {
		to   *bool
		key  string
		text string
	}{
		{to: &p.Enabled, key: SettingEnabled, text: enabled},
		{to: &p.RequireForAll, key: SettingRequireForAll, text: requireForAll},
	} {
		if b.text != textTrue && b.text != textFalse {
			return StrictPolicy(), fmt.Errorf("%w: the setting %s is not a boolean", ErrInvalid, b.key)
		}

		*b.to = b.text == textTrue
	}

	days, err := parseGrace(graceDays)
	if err != nil {
		return StrictPolicy(), fmt.Errorf("%w: the setting %s: %w", ErrInvalid, SettingEnrollmentGraceDays, err)
	}

	p.EnrollmentGraceDays = days

	return p, nil
}
