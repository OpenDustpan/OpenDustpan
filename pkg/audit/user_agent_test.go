package audit_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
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

// TestUserAgentFromHeaderEscapesHostileValues checks that a hostile value
// gives ASCII text with the escaped prefix, that no hidden rune stays in it,
// and that the text keeps the whole value.
func TestUserAgentFromHeaderEscapesHostileValues(t *testing.T) {
	t.Parallel()

	for name, in := range hostileUserAgents() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkEscaped(t, in)
		})
	}
}

// checkEscaped fails the test when UserAgentFromHeader(in) is not ASCII text
// with the escaped prefix that holds the whole input.
func checkEscaped(t *testing.T, in string) {
	t.Helper()

	got := audit.UserAgentFromHeader(in)

	if !strings.HasPrefix(got, escapedPrefix) {
		t.Fatalf("UserAgentFromHeader(%q) = %q, want the prefix %q", in, got, escapedPrefix)
	}

	if !utf8.ValidString(got) || ident.HasHidden(got) {
		t.Fatalf("UserAgentFromHeader(%q) = %q holds a hidden rune or invalid UTF-8", in, got)
	}

	for i := range len(got) {
		if got[i] >= utf8.RuneSelf {
			t.Fatalf("UserAgentFromHeader(%q) = %q is not ASCII", in, got)
		}
	}

	quoted := strings.TrimPrefix(got, escapedPrefix)

	back, err := strconv.Unquote(quoted)
	if err != nil || back != in {
		t.Fatalf("unquote(%q) = %q, %v; want the input %q", quoted, back, err, in)
	}
}

// TestUserAgentFromHeaderKeepsCleanValues checks that a clean value stays as
// it is, a backslash included, and that a clean value never gives the same
// text as an escaped one.
func TestUserAgentFromHeaderKeepsCleanValues(t *testing.T) {
	t.Parallel()

	clean := []string{
		"", "curl/8.0", `Mozilla\5.0 (X11; Linux)`, "é€\U0001F600", "a\\u202eb",
	}

	for _, in := range clean {
		if got := audit.UserAgentFromHeader(in); got != in {
			t.Errorf("UserAgentFromHeader(%q) = %q, want it unchanged", in, got)
		}
	}

	// A clean value and a hostile value never give the same text: the
	// escaped form of the hostile value starts with the prefix, and a clean
	// value that starts with the prefix is escaped too.
	seen := map[string]string{}

	for _, in := range append(clean, mapValues(hostileUserAgents())...) {
		got := audit.UserAgentFromHeader(in)
		if other, ok := seen[got]; ok && other != in {
			t.Errorf("%q and %q both give %q", other, in, got)
		}

		seen[got] = in
	}
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}

	return out
}

// TestUserAgentFromHeaderLimit checks that the result is never longer than
// the limit, that the cut keeps valid UTF-8 for every rune width, and that a
// value that grows when it is escaped is cut after the escape.
func TestUserAgentFromHeaderLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		escaped bool
	}{
		{name: "ascii", in: strings.Repeat("a", audit.MaxUserAgentLen+5), escaped: false},
		{name: "two-byte runes", in: strings.Repeat("é", audit.MaxUserAgentLen), escaped: false},
		{name: "three-byte runes", in: strings.Repeat("€", audit.MaxUserAgentLen), escaped: false},
		{name: "four-byte runes", in: strings.Repeat("\U0001F600", audit.MaxUserAgentLen), escaped: false},
		{name: "offset four-byte runes", in: "a" + strings.Repeat("\U0001F600", audit.MaxUserAgentLen), escaped: false},
		{
			name: "rune across the limit", escaped: false,
			in: strings.Repeat("a", audit.MaxUserAgentLen-1) + "é" + "tail",
		},
		{
			name: "hidden rune that grows past the limit when escaped", escaped: true,
			in: strings.Repeat("\u202e", audit.MaxUserAgentLen/2),
		},
		{
			name: "hidden rune after the limit", escaped: true,
			in: strings.Repeat("a", audit.MaxUserAgentLen+10) + "\u202e",
		},
		{name: "invalid UTF-8 at the limit", escaped: true, in: strings.Repeat("\xff", audit.MaxUserAgentLen)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := checkLimit(t, tt.in)

			if tt.escaped != strings.HasPrefix(got, escapedPrefix) {
				t.Fatalf("escaped = %v, want %v", !tt.escaped, tt.escaped)
			}

			if !tt.escaped && (len(got) < audit.MaxUserAgentLen-3 || !strings.HasPrefix(tt.in, got)) {
				t.Fatalf("cut of %d bytes is not a long prefix of the input", len(got))
			}
		})
	}
}

// checkLimit fails the test when the result for in is over the limit or is
// not clean text. It returns the result.
func checkLimit(t *testing.T, in string) string {
	t.Helper()

	got := audit.UserAgentFromHeader(in)

	if len(got) > audit.MaxUserAgentLen {
		t.Fatalf("length %d is over the limit %d", len(got), audit.MaxUserAgentLen)
	}

	if !utf8.ValidString(got) || ident.HasHidden(got) {
		t.Fatal("result is not valid text without hidden runes")
	}

	return got
}

// TestEntryValidateRefusesHostileUserAgent checks the layer of Validate
// alone: raw hostile values, with no call of UserAgentFromHeader.
func TestEntryValidateRefusesHostileUserAgent(t *testing.T) {
	t.Parallel()

	for name, in := range hostileUserAgents() {
		// A value that only looks like the escaped form is clean text. Validate
		// does not check that rule; UserAgentFromHeader does.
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
