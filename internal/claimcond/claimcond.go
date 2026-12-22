// Package claimcond checks one condition on a claim of a token: the name of
// the claim and the values that the claim can have. The workload trust rules
// and the classification rules of service accounts share these checks, so a
// claim that one of them refuses is never open in the other.
//
// Each check takes the sentinel error of its caller as invalid, and each
// error that it returns wraps that sentinel.
package claimcond

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
)

// Limits of a condition.
const (
	// MaxValues is the most values of one condition.
	MaxValues = 32
	// MaxValueLength is the longest value of a condition, in bytes.
	MaxValueLength = 512
	// MaxClaimLength is the longest claim name of a condition, in bytes.
	MaxClaimLength = 64
)

// reservedClaims are the claims that the exchange checks on its own. A
// condition cannot name them: a condition on them would give a second, weaker
// rule for the same check.
func reservedClaims() []string {
	return []string{"iss", "aud", "exp", "nbf", "iat", "jti"}
}

// Check returns an error when a condition cannot name claim or cannot hold
// values. See CheckName and CheckValues.
func Check(invalid error, claim string, values []string) error {
	if err := CheckName(invalid, claim); err != nil {
		return err
	}

	return CheckValues(invalid, claim, values)
}

// CheckName returns an error for a claim name that is not 1 to MaxClaimLength
// ASCII letters, digits, '_', '-', '.' or ':', and for a claim that the
// exchange checks on its own.
func CheckName(invalid error, name string) error {
	if name == "" || len(name) > MaxClaimLength {
		return fmt.Errorf("%w: a claim name is 1 to %d characters", invalid, MaxClaimLength)
	}

	for _, c := range []byte(name) {
		if !nameByte(c) {
			return fmt.Errorf("%w: the claim name %s: use only ASCII letters, digits, '_', '-', '.' and ':' in it",
				invalid, ident.Echo(name))
		}
	}

	if slices.Contains(reservedClaims(), name) {
		return fmt.Errorf("%w: the claim %q is checked by the exchange, so a condition cannot name it", invalid, name)
	}

	return nil
}

// nameByte reports whether c can be in a claim name.
func nameByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
		c == '_' || c == '-' || c == '.' || c == ':'
}

// CheckValues returns an error when a condition on claim cannot hold values:
// none, more than MaxValues, a value that CheckText refuses, or a value
// twice.
func CheckValues(invalid error, claim string, values []string) error {
	if len(values) == 0 || len(values) > MaxValues {
		return fmt.Errorf("%w: the condition on %q holds 1 to %d values", invalid, claim, MaxValues)
	}

	for i, v := range values {
		if err := CheckText(invalid, "value of "+claim, v, MaxValueLength); err != nil {
			return err
		}

		if slices.Contains(values[:i], v) {
			return fmt.Errorf("%w: the condition on %q holds the value %s twice", invalid, claim, ident.Echo(v))
		}
	}

	return nil
}

// CheckText returns an error when s is empty, longer than maxLen bytes, not
// UTF-8, or holds a control or format character or white space at the start
// or the end.
func CheckText(invalid error, field, s string, maxLen int) error {
	switch {
	case s == "":
		return fmt.Errorf("%w: missing %s", invalid, field)
	case len(s) > maxLen:
		return fmt.Errorf("%w: the %s is longer than %d bytes", invalid, field, maxLen)
	case !utf8.ValidString(s):
		return fmt.Errorf("%w: the %s is not UTF-8", invalid, field)
	case strings.TrimSpace(s) != s:
		return fmt.Errorf("%w: the %s starts or ends with white space", invalid, field)
	}

	if r, found := ident.FirstHidden(s); found {
		return fmt.Errorf("%w: the %s holds the control, format or separator character %U", invalid, field, r)
	}

	return nil
}
