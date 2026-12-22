package run

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestKeptOutputKnowsItsEnd checks that an output counts as complete only when
// the launcher read its end, and that the limit holds.
func TestKeptOutputKnowsItsEnd(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		src          io.Reader
		limit, size  int64
		ended, large bool
	}{
		{"complete", strings.NewReader("abcd"), 4, 4, true, false},
		{"above the limit", strings.NewReader("abcde"), 4, 4, true, true},
		{"closed before its end", io.MultiReader(strings.NewReader("ab"), closedReader{}), 4, 2, false, false},
		{"closed above the limit", io.MultiReader(strings.NewReader("abcde"), closedReader{}), 4, 4, false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			k, err := newKeptOutput(t.TempDir())
			if err != nil {
				t.Fatalf("newKeptOutput: %v", err)
			}

			defer closeQuietly(k.file)

			k.limit = tc.limit

			if err := k.readFrom(tc.src); (err == nil) != tc.ended {
				t.Fatalf("readFrom = %v, want ended %v", err, tc.ended)
			}

			if k.size != tc.size || k.ended != tc.ended || k.large != tc.large {
				t.Fatalf("size, ended, large = %d, %v, %v, want %d, %v, %v", k.size, k.ended, k.large, tc.size,
					tc.ended, tc.large)
			}
		})
	}
}

// closedReader is a pipe that the launcher closed before its end.
type closedReader struct{}

func (closedReader) Read([]byte) (int, error) { return 0, os.ErrClosed }

// TestKeptOutputHasNoName checks that the file of an output has mode 0600 and
// that no path leads to it.
func TestKeptOutputHasNoName(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	k, err := newKeptOutput(dir)
	if err != nil {
		t.Fatalf("newKeptOutput: %v", err)
	}

	defer closeQuietly(k.file)

	info, err := k.file.Stat()
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("stat = %v, %v, want mode 0600", info, err)
	}

	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatalf("entries = %v, %v, want none", left, err)
	}

	if _, err := newKeptOutput(dir + "/missing"); !errors.Is(err, ErrPlanFile) {
		t.Fatalf("newKeptOutput in a missing directory = %v, want ErrPlanFile", err)
	}
}

// TestKeepOutputRefusesAnIncompleteOutput checks that an output whose end the
// launcher did not read is never a plan, also when the program ended with
// success.
func TestKeepOutputRefusesAnIncompleteOutput(t *testing.T) {
	t.Parallel()

	k := &keptOutput{file: nil, limit: 4, size: 2, ended: false, large: false}
	if err := k.check("plan-display"); err == nil || !strings.Contains(err.Error(), "did not read the complete") {
		t.Fatalf("check = %v, want the refusal of an incomplete output", err)
	}
}

// TestValidOutputProgram sends hostile outputs to the check alone.
func TestValidOutputProgram(t *testing.T) {
	t.Parallel()

	good := protocol.Output{Kind: "plan-display", Path: "", Args: []string{"tofu", "show"}, Needed: false}
	if !validOutputProgram(good) {
		t.Fatal("the check refuses a good program")
	}

	for name, change := range map[string]func(o *protocol.Output){
		"the plan to apply": func(o *protocol.Output) { o.Kind = "plan-apply" },
		"a path too":        func(o *protocol.Output) { o.Path = "plan.json" },
		"a relative path":   func(o *protocol.Output) { o.Args = []string{"bin/tofu"} },
		"a NUL byte":        func(o *protocol.Output) { o.Args = []string{"tofu", "a\x00"} },
		"no program":        func(o *protocol.Output) { o.Args = []string{""} },
	} {
		o := good
		change(&o)

		if validOutputProgram(o) {
			t.Errorf("the check accepts %s", name)
		}
	}
}
