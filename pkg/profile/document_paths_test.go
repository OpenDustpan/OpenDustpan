package profile_test

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/testchild"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestParseDocumentLimitsThePathOfAValue parses values whose joined path is at,
// and one byte above, the limit. The error holds at most the first 40 bytes of the
// path.
func TestParseDocumentLimitsThePathOfAValue(t *testing.T) {
	t.Parallel()

	key := func(n int) string { return strings.Repeat("k", n) }

	for name, tc := range map[string]struct {
		values string
		want   error
	}{
		"key at the limit":    {"  " + key(profile.MaxPathBytes) + ": 1\n", nil},
		"key above the limit": {"  ? " + key(profile.MaxPathBytes+1) + "\n  : 1\n", profile.ErrLimit},
		"path at the limit":   {"  a:\n    " + key(profile.MaxPathBytes-2) + ": 1\n", nil},
		"path above the limit": {
			"  a:\n    " + key(profile.MaxPathBytes-1) + ": 1\n", profile.ErrLimit,
		},
		"dots that the path escapes": {
			"  \"" + strings.Repeat(".", profile.MaxPathBytes/2+1) + "\": 1\n", profile.ErrLimit,
		},
		"long key of an empty map": {"  ? " + key(profile.MaxPathBytes+1) + "\n  : {}\n", profile.ErrLimit},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := profile.ParseDocument([]byte("schemaVersion: 1\nvalues:\n" + tc.values))
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}

			if err != nil && strings.Contains(err.Error(), key(41)) {
				t.Errorf("error = %v, want at most the start of the long key", err)
			}
		})
	}
}

// alone reports whether the test runs in a process of its own. If it does not,
// alone runs it again in a child process: the test measures the memory of the
// whole process, and another test must not add to it.
func alone(t *testing.T) bool {
	t.Helper()

	const marker = "DUSTPAN_TEST_ALONE"

	if os.Getenv(marker) != "" {
		return true
	}

	if out, err := testchild.Run(t, "^"+t.Name()+"$", marker+"=1"); err != nil {
		t.Errorf("the test in its own process: %v\n%s", err, out)
	}

	return false
}

// TestParseDocumentDoesNotCopyALongKeyForEachChild parses a map under a long key,
// in each place where a document can hold one. The memory that the parse asks for
// must stay near the size of the document.
func TestParseDocumentDoesNotCopyALongKeyForEachChild(t *testing.T) {
	t.Parallel()

	if !alone(t) {
		return
	}

	const (
		children = 4000
		limit    = 128 << 20
	)

	var under strings.Builder

	under.WriteString("{")

	for n := range children {
		fmt.Fprintf(&under, "a%d: 1, ", n)
	}

	under.WriteString("}")

	// A YAML key of more than 1,024 characters needs the "?" form.
	long := func(indent string) string {
		return indent + "? " + strings.Repeat("k", 180_000) + "\n" + indent + ": " + under.String() + "\n"
	}

	for name, tc := range map[string]struct {
		doc  string
		want error
	}{
		"values":            {"values:\n" + long("  "), profile.ErrLimit},
		"value of an entry": {"values:\n  a:\n    $value:\n" + long("      "), nil},
		"provider":          {"providers:\n  p:\n    use: x/y\n    with:\n" + long("      "), nil},
	} {
		var before, after runtime.MemStats

		runtime.ReadMemStats(&before)

		_, err := profile.ParseDocument([]byte("schemaVersion: 1\n" + tc.doc))

		runtime.ReadMemStats(&after)

		if !errors.Is(err, tc.want) {
			t.Errorf("%s: error = %v, want %v", name, err, tc.want)
		}

		if got := after.TotalAlloc - before.TotalAlloc; got > limit {
			t.Errorf("%s: the parse asked for %d MiB, want at most %d", name, got>>20, limit>>20)
		}
	}
}

// TestParseDocumentCutsThePathOfAnEntryKey parses a long key that starts with "$"
// under many maps, outside values. The memory must stay near the size of the
// document, and the error must hold only the start of the path.
func TestParseDocumentCutsThePathOfAnEntryKey(t *testing.T) {
	t.Parallel()

	if !alone(t) {
		return
	}

	const (
		levels = 9000
		limit  = 256 << 20
	)

	doc := "schemaVersion: 1\nproviders:\n  p:\n    use: x/y\n    with: " + strings.Repeat("{a: ", levels) +
		"{? \"$" + strings.Repeat("k", 180_000) + "\" : 1}" + strings.Repeat("}", levels) + "\n"

	var before, after runtime.MemStats

	runtime.ReadMemStats(&before)

	_, err := profile.ParseDocument([]byte(doc))

	runtime.ReadMemStats(&after)

	if !errors.Is(err, profile.ErrInvalid) || !strings.Contains(err.Error(), "providers.p.with.a.a") {
		t.Fatalf("error = %.300v, want ErrInvalid with the start of the path", err)
	}

	if n := len(err.Error()); n > 1000 {
		t.Errorf("the error has %d bytes, want at most 1000", n)
	}

	if got := after.TotalAlloc - before.TotalAlloc; got > limit {
		t.Errorf("the parse asked for %d MiB, want at most %d", got>>20, limit>>20)
	}
}
