package audit_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

const escapedPrefix = "escaped-user-agent:"

// hostileUserAgents are values that look different from their bytes, or that
// are not text. Each one must give an escaped form.
func hostileUserAgents() map[string]string {
	return map[string]string{
		"right-to-left override":   "curl/8.0\u202e0.8/lruc",
		"left-to-right isolate":    "curl\u2066/8.0",
		"line separator":           "curl\u2028/8.0",
		"paragraph separator":      "curl\u2029/8.0",
		"zero width joiner":        "curl\u200d/8.0",
		"byte order mark":          string(rune(0xFEFF)) + "curl/8.0",
		"c1 control":               "curl\u0085/8.0",
		"invalid UTF-8":            "curl\xff/8.0",
		"truncated UTF-8 sequence": "curl\xe2\x82",
		"value with the prefix":    escapedPrefix + `"curl/8.0"`,
		"prefix only":              escapedPrefix,
	}
}

// TestEntryValidateRefusesHostileUserAgent checks the layer of Validate
// alone: raw hostile values, with no escape before it.
func TestEntryValidateRefusesHostileUserAgent(t *testing.T) {
	t.Parallel()

	for name, in := range hostileUserAgents() {
		// A value that only looks like the escaped form is clean text. Validate
		// does not check that rule; the requestfacts package does.
		if strings.HasPrefix(in, escapedPrefix) {
			continue
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := testEntry()
			e.UserAgent = in

			err := e.Validate()
			if !errors.Is(err, audit.ErrInvalidEntry) {
				t.Fatalf("Validate with user agent %q = %v, want ErrInvalidEntry", in, err)
			}
		})
	}

	for _, ok := range []string{"", "curl/8.0", `a\b`, "é€", escapedPrefix + `"x\` + `u202e"`} {
		e := testEntry()
		e.UserAgent = ok

		if err := e.Validate(); err != nil {
			t.Errorf("Validate with user agent %q = %v, want nil", ok, err)
		}
	}
}
