package job

import "fmt"

// ValidateRequiredLabels returns an error that wraps ErrInvalid for a set of
// required labels that is not valid: more than MaxLabels labels, a key that
// is not 1 to MaxLabelKeyLength bytes of 'a' to 'z', '0' to '9', '.', '_'
// and '-' that starts and ends with a letter or a digit, or a value that is
// not 1 to MaxLabelValueLength bytes of 'A' to 'Z', 'a' to 'z', '0' to '9',
// '.', '_' and '-'. The syntax is an allowlist. The error never repeats a key
// or a value. A nil or empty map is valid and requires no label.
func ValidateRequiredLabels(labels map[string]string) error {
	if len(labels) > MaxLabels {
		return fmt.Errorf("%w: a job has at most %d required labels", ErrInvalid, MaxLabels)
	}

	for k, v := range labels {
		if !validLabelKey(k) {
			return fmt.Errorf("%w: a required label key must be 1 to %d bytes of lowercase letters, digits, "+
				"'.', '_' and '-', and start and end with a letter or a digit", ErrInvalid, MaxLabelKeyLength)
		}

		if !validLabelValue(v) {
			return fmt.Errorf("%w: a required label value must be 1 to %d bytes of letters, digits, "+
				"'.', '_' and '-'", ErrInvalid, MaxLabelValueLength)
		}
	}

	return nil
}

// validLabelKey reports whether k is 1 to MaxLabelKeyLength bytes of
// lowercase ASCII letters, digits, '.', '_' and '-', with a letter or a digit
// at the start and at the end.
func validLabelKey(k string) bool {
	if k == "" || len(k) > MaxLabelKeyLength {
		return false
	}

	if !lowerAlnum(k[0]) || !lowerAlnum(k[len(k)-1]) {
		return false
	}

	for i := range len(k) {
		if !lowerAlnum(k[i]) && !labelMark(k[i]) {
			return false
		}
	}

	return true
}

// validLabelValue reports whether v is 1 to MaxLabelValueLength bytes of
// ASCII letters, digits, '.', '_' and '-'.
func validLabelValue(v string) bool {
	if v == "" || len(v) > MaxLabelValueLength {
		return false
	}

	for i := range len(v) {
		c := v[i]
		if !lowerAlnum(c) && (c < 'A' || c > 'Z') && !labelMark(c) {
			return false
		}
	}

	return true
}

// lowerAlnum reports whether c is a lowercase ASCII letter or a digit.
func lowerAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

// labelMark reports whether c is one of the marks that a label can hold.
func labelMark(c byte) bool {
	return c == '.' || c == '_' || c == '-'
}
