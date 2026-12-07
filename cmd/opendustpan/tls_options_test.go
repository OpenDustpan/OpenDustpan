package main

import (
	"crypto/tls"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// parseTLSServeFlags parses args as the flags of serve and runs the flag check.
func parseTLSServeFlags(t *testing.T, args ...string) *serveFlags {
	t.Helper()

	var f serveFlags

	if err := newTestFlagSet(&f).Parse(args); err != nil {
		t.Fatalf("parse %v: %v", args, err)
	}

	return &f
}

// serverOptionsOf calls serverOptions of f over a fresh SQLite store.
func serverOptionsOf(t *testing.T, f *serveFlags) ([]dustpan.Option, error) {
	t.Helper()

	st, err := openStore(
		t.Context(), "sqlite:"+filepath.Join(t.TempDir(), "dustpan.db"),
		slog.New(slog.DiscardHandler), openMigrate, "",
	)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(st.close)

	blobs, err := fs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob directory: %v", err)
	}

	return f.serverOptions(st, blobs, nil, nil, slog.New(slog.DiscardHandler))
}

// TestServerOptionsCarryTheListenerTLSVersion proves that --allow-tls12 reaches
// the options of the server, and so the listener. Without the option the
// listener would take TLS 1.3 again and no other test would fail.
func TestServerOptionsCarryTheListenerTLSVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want uint16
	}{
		{"default", nil, tls.VersionTLS13},
		{"--allow-tls12", []string{"--allow-tls12"}, tls.VersionTLS12},
		{
			"a destination key does not change the listener",
			[]string{"--tls12-destinations", "ldap.corp.example:636"},
			tls.VersionTLS13,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := parseTLSServeFlags(t, tc.args...)
			if err := f.check(); err != nil {
				t.Fatalf("check: %v", err)
			}

			opts, err := serverOptionsOf(t, f)
			if err != nil {
				t.Fatalf("serverOptions: %v", err)
			}

			if got := dustpan.ListenerMinVersionOf(opts...); got != tc.want {
				t.Errorf("listener minimum version = %#x, want %#x", got, tc.want)
			}
		})
	}
}

// TestServerOptionsRefuseABadTLS12Destination calls serverOptions alone, with
// no start check before it, and proves that it refuses a key that is not an
// exact host:port. A caller that skips the start check still gets the error.
func TestServerOptionsRefuseABadTLS12Destination(t *testing.T) {
	t.Parallel()

	keys := []string{"*.corp.example:636", "10.0.0.0/8", "ldap.corp.example", "ldap.corp.example:0"}

	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			t.Parallel()

			f := parseTLSServeFlags(t, "--tls12-destinations", key)

			opts, err := serverOptionsOf(t, f)
			if !errors.Is(err, errTLS12Destinations) {
				t.Fatalf("serverOptions(%q) = %v, want errTLS12Destinations", key, err)
			}

			if opts != nil {
				t.Errorf("serverOptions(%q) returned options with the error", key)
			}

			if !strings.Contains(err.Error(), "DUSTPAN_TLS12_DESTINATIONS") {
				t.Errorf("error %q does not name DUSTPAN_TLS12_DESTINATIONS", err)
			}
		})
	}
}
