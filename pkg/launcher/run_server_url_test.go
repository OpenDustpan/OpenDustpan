package launcher_test

import (
	"errors"
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

func TestParseRunServerQueryAndFragment(t *testing.T) {
	t.Parallel()

	// An encoded question mark or number sign belongs to the path.
	const base = server + "/team%3Fblue%23one"

	parse := func(address string) (launcher.Args, error) {
		return launcher.Parse([]string{"dustpan-launcher", "run", "--server", address, "--handoff", "pipe"})
	}

	valid, err := parse(base)
	if err != nil || valid.Server != base {
		t.Fatal("run must keep the encoded server path")
	}

	const reason = ": --server must be an https URL with no user, query or fragment"

	var empty launcher.Args

	for _, tc := range []struct {
		name   string
		suffix string
	}{
		{"query", "?key=query-canary"},
		{"fragment", "#fragment-canary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, parseErr := parse(base + tc.suffix)
			if !errors.Is(parseErr, launcher.ErrUsage) || parseErr.Error() != launcher.ErrUsage.Error()+reason {
				t.Error("want the usage error for --server without the supplied address")
			}

			if !reflect.DeepEqual(got, empty) {
				t.Error("Parse returned arguments for a refused server address")
			}
		})
	}
}
