package profile_test

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// TestRoutingChangesWithManyReferencesToOneValue compares documents near the size
// limit in which thousands of references, and each block, lead to one long text.
// The work must grow with the size of the document, not with its square. The test
// measures the memory that the comparison asks for, which does not depend on the
// speed of the machine.
//
//nolint:paralleltest // The test measures the memory of the process.
func TestRoutingChangesWithManyReferencesToOneValue(t *testing.T) {
	const (
		references = 15_000
		limit      = 256 << 20
	)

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

	if got := end.TotalAlloc - start.TotalAlloc; got > limit {
		t.Errorf("the comparison asked for %d MiB, want at most %d", got>>20, limit>>20)
	}
}
