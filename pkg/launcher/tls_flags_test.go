package launcher_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func TestParseTLSFlags(t *testing.T) {
	t.Parallel()
	base := []string{launcher.Binary, "run", "--server", server, "--handoff", "stdin"}
	for _, v := range []string{"", "true", "false"} {
		argv := slices.Clone(base)
		if v != "" {
			argv = append(argv, "--allow-tls12", v)
		}
		a, err := launcher.Parse(argv)
		if err != nil || a.AllowTLS12 != (v == "true") || a.TLS12Destinations != nil {
			t.Errorf("allow %q: %+v, %v", v, a, err)
		}
	}
}

func TestRefuseTLSFlags(t *testing.T) {
	t.Parallel()
	base := []string{launcher.Binary, "run", "--server", server, "--handoff", "stdin"}
	for _, row := range []struct{ flag, value string }{
		{"--allow-tls12", "yes"},
		{"--allow-tls12", ""},
		{"--tls12-destinations", "*.corp.example:443"},
		{"--tls12-destinations", "10.0.0.0/8"},
		{"--tls12-destinations", "host.example"},
	} {
		_, err := launcher.Parse(append(slices.Clone(base), row.flag, row.value))
		if err == nil || !errors.Is(err, launcher.ErrUsage) || !strings.Contains(err.Error(), row.flag) {
			t.Errorf("%s %q: %v", row.flag, row.value, err)
		}
		if row.flag == "--tls12-destinations" && !errors.Is(err, tlspolicy.ErrBadKey) {
			t.Errorf("missing key error: %v", err)
		}
	}
}

func TestCommandTLSFlags(t *testing.T) {
	t.Parallel()
	keys := []string{"server.example:443", "registry.example:8443"}
	a, err := launcher.Parse(
		[]string{
			launcher.Binary,
			"run",
			"--server",
			server,
			"--handoff",
			"stdin",
			"--allow-tls12",
			"true",
			"--tls12-destinations",
			strings.Join(keys, ","),
		},
	)
	if err != nil || !a.AllowTLS12 || !slices.Equal(a.TLS12Destinations, keys) {
		t.Fatalf("parse: %+v, %v", a, err)
	}
	b, err := launcher.Parse(launcher.Command(launcher.DefaultBinDir, &a))
	if err != nil || !reflect.DeepEqual(a, b) {
		t.Fatalf("round trip: %+v, %v", b, err)
	}
}
