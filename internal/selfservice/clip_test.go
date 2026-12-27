package selfservice_test

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/selfservice"
)

// TestClipReason proves that each reason becomes text that a store can hold.
func TestClipReason(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ give, want string }{
		"text stays":        {"the plan failed\n", "the plan failed\n"},
		"the limit stays":   {strings.Repeat("a", 64<<10), strings.Repeat("a", 64<<10)},
		"a NUL":             {"a\x00b", "a\uFFFDb"},
		"no UTF-8":          {"a\xff\xfeb", "a\uFFFDb"},
		"above the limit":   {strings.Repeat("a", 64<<10+1), strings.Repeat("a", 64<<10-6) + " [cut]"},
		"a cut in a letter": {strings.Repeat("ä", 64<<10), strings.Repeat("ä", 32<<10-3) + " [cut]"},
		"a text that grows": {strings.Repeat("\x00", 64<<10), strings.Repeat("\uFFFD", 21843) + " [cut]"},
	} {
		if got := selfservice.ClipReason(tc.give); got != tc.want {
			t.Errorf("ClipReason(%s) = %d bytes, want %d", name, len(got), len(tc.want))
		}
	}
}

// TestClipFailures proves that each list of failures fits the record of a
// revision as valid text, and that a cut list says how many it leaves out.
func TestClipFailures(t *testing.T) {
	t.Parallel()

	if got := selfservice.ClipFailures(nil); got != nil {
		t.Errorf("ClipFailures(nil) = %v, want nil", got)
	}

	short := []selfservice.Failure{{Input: "size", Code: selfservice.FailureType, Message: "Give a number."}}
	if got := selfservice.ClipFailures(short); len(got) != 1 || got[0] != short[0] {
		t.Errorf("ClipFailures(short) = %v, want %v", got, short)
	}

	hostile := strings.Repeat("\x01\xff\u2028<", 1<<18)
	one := selfservice.Failure{Input: hostile, Code: selfservice.FailureCode(hostile), Message: hostile}

	for name, give := range map[string][]selfservice.Failure{
		"one hostile failure": {one},
		"hostile failures":    repeat(one, 10),
		"short failures":      repeat(short[0], 20000),
	} {
		got := selfservice.ClipFailures(give)
		checkClipped(t, name, got)

		if len(got) == 0 {
			t.Fatalf("ClipFailures(%s) is empty", name)
		}

		last := got[len(got)-1]
		if cut := last.Code == selfservice.FailureCut; cut != (len(give) > 1) {
			t.Errorf("ClipFailures(%s) ends with %q, want a count only for a cut list", name, last.Code)
		}
	}

	got := selfservice.ClipFailures(repeat(short[0], 20000))
	if len(got) == 0 {
		t.Fatal("ClipFailures(short failures) is empty")
	}

	kept := len(got) - 1

	var left int
	if err := json.Unmarshal([]byte(strings.Fields(got[kept].Message)[0]), &left); err != nil || kept+left != 20000 {
		t.Errorf("the last failure says %q after %d failures, want the sum 20000", got[kept].Message, kept)
	}
}

func repeat(f selfservice.Failure, n int) []selfservice.Failure {
	out := make([]selfservice.Failure, n)
	for i := range out {
		out[i] = f
	}

	return out
}

func checkClipped(t *testing.T, name string, got []selfservice.Failure) {
	t.Helper()

	doc, err := json.Marshal(got)
	if err != nil || len(doc) > selfservice.MaxFailuresBytes || len(got) == 0 {
		t.Fatalf("ClipFailures(%s) = %d failures of %d bytes, %v", name, len(got), len(doc), err)
	}

	for _, f := range got {
		for _, text := range []string{f.Input, string(f.Code), f.Message} {
			if !utf8.ValidString(text) || strings.Contains(text, "\x00") {
				t.Errorf("ClipFailures(%s) holds %.20q, want valid text", name, text)
			}
		}
	}
}
