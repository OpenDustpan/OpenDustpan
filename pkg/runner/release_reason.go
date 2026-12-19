package runner

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxReleaseReasonBytes is the longest reason of a claim release, in bytes.
const MaxReleaseReasonBytes = 256

// CheckReleaseReason returns ErrInvalid for the reason s of a claim release
// when s is longer than MaxReleaseReasonBytes, is not valid UTF-8, or holds a
// rune that is not printable: CR, LF, a tab, another control rune or a format
// rune. An empty reason is valid. The error never holds s.
func CheckReleaseReason(s string) error {
	if len(s) > MaxReleaseReasonBytes {
		return fmt.Errorf("%w: a release reason is at most %d bytes", ErrInvalid, MaxReleaseReasonBytes)
	}

	if !utf8.ValidString(s) {
		return fmt.Errorf("%w: a release reason is UTF-8 text", ErrInvalid)
	}

	if strings.IndexFunc(s, notPrintable) >= 0 {
		return fmt.Errorf("%w: a release reason has only printable characters", ErrInvalid)
	}

	return nil
}

// SafeReleaseReason returns s with each rune that is not printable removed,
// cut to at most MaxReleaseReasonBytes on a rune boundary. A record or a log
// line of a release reason uses it.
//
// Defense in depth: CheckReleaseReason refuses such a reason at the request.
// This function stays so that a caller that skips the check writes no CR, LF
// or control rune to a record or a log line, and no text over the limit.
func SafeReleaseReason(s string) string {
	s = strings.ToValidUTF8(s, "")

	var b strings.Builder

	for _, r := range s {
		if notPrintable(r) {
			continue
		}

		if b.Len()+utf8.RuneLen(r) > MaxReleaseReasonBytes {
			break
		}

		b.WriteRune(r)
	}

	return b.String()
}

// notPrintable reports whether r is a rune that a release reason must not
// hold.
func notPrintable(r rune) bool {
	return !unicode.IsPrint(r)
}
