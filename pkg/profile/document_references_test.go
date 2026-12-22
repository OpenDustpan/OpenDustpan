package profile_test

import (
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// TestRoutingChangesWithManyReferencesToOneValue compares documents near the size
// limit in which thousands of references, and each block, lead to one long text.
// The work must grow with the size of the document, not with its square: twice
// the references must not cost three times the memory. The memory does not depend
// on the speed of the machine.
func TestRoutingChangesWithManyReferencesToOneValue(t *testing.T) {
	t.Parallel()

	if !alone(t) {
		return
	}

	const references = 15_000

	half, full := memoryOfRoutingChanges(t, references/2), memoryOfRoutingChanges(t, references)
	if full > 3*half {
		t.Errorf("the comparison asked for %d MiB for %d references and %d MiB for half of them, want at most 3 times",
			full>>20, references, half>>20)
	}
}

// memoryOfRoutingChanges compares two documents with references references to one
// value, and returns the bytes that the comparison asked for.
func memoryOfRoutingChanges(t *testing.T, references int) uint64 {
	t.Helper()

	var text strings.Builder

	text.WriteString("schemaVersion: 1\nvalues:\n  a: \"")

	for i := range references {
		fmt.Fprintf(&text, "${values.a.x%d}", i)
	}

	text.WriteString("END\"\nproviders:\n")

	for i := range profile.MaxProviderBlocks {
		fmt.Fprintf(&text, "  p%d: {use: x/y, with: {t: \"${values.a}\"}}\n", i)
	}

	before := mustDoc(t, text.String())
	after := mustDoc(t, strings.Replace(text.String(), "END", "end", 1))

	var start, end runtime.MemStats

	runtime.ReadMemStats(&start)

	changes := profile.RoutingChanges(before, after)

	runtime.ReadMemStats(&end)

	// The value itself, and each path into it.
	if len(changes) != references+1 {
		t.Errorf("%d changes, want %d", len(changes), references+1)
	}

	return end.TotalAlloc - start.TotalAlloc
}

// TestRoutingChangesKeepsPathsApart changes a value that one block reads, while
// another block, or the same one, reads a path that looks like it: an empty key
// and the whole tree, and a key that holds a NUL byte or a dot.
func TestRoutingChangesKeepsPathsApart(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		decoy, read, want string
	}{
		"empty key and the whole tree": {`values[""]`, `values`, "values"},
		"NUL in a key":                 {"values[\"a\x00b\"]", `values.a.b`, "values.a.b"},
		"dot in a key":                 {`values["a.b"]`, `values.a.b`, "values.a.b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			doc := func(value, blocks string) *profile.Document {
				return mustDoc(t, "schemaVersion: 1\nvalues: {a: {b: "+value+"}}\nproviders:\n"+blocks)
			}
			decoy, read := strconv.Quote("${"+tc.decoy+"}"), strconv.Quote("${"+tc.read+"}")

			for where, blocks := range map[string]string{
				"two blocks": "  p: {use: x/y, with: {t: " + decoy + "}}\n  q: {use: x/y, with: {t: " + read + "}}\n",
				"one block":  "  p: {use: x/y, with: {t: " + decoy + ", u: " + read + "}}\n",
			} {
				got := profile.RoutingChanges(doc("old", blocks), doc("new", blocks))
				if !slices.Contains(got, tc.want) {
					t.Errorf("%s: changes = %q, want %q", where, got, tc.want)
				}
			}
		})
	}
}
