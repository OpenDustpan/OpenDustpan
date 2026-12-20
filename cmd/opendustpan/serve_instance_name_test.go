package main

import (
	"errors"
	"strings"
	"testing"
)

// TestServeCheckRefusesHostileInstanceName sends each hostile --instance-name
// straight to the flag check, as if the server and the store checks failed.
// The check must refuse each one with an error that names the flag and the
// variable, and must not quote the value.
func TestServeCheckRefusesHostileInstanceName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"Server-A", "server a", "server_a", "server/a", "server\na", "server\r\na", "-server", "server-",
		"ins-abcdefghijklmnopqrst", strings.Repeat("a", 65), "../server", "server\x00a",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := parseCheckFlags(t, "--instance-name", name).check()
			if !errors.Is(err, errInstanceName) {
				t.Fatalf("check with --instance-name %q = %v, want errInstanceName", name, err)
			}

			for _, want := range []string{"--instance-name", "DUSTPAN_INSTANCE_NAME"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %s", err, want)
				}
			}

			if strings.Contains(err.Error(), name) {
				t.Errorf("error %q quotes the refused value", err)
			}
		})
	}
}

// TestServeCheckKeepsInstanceName proves that the flag check keeps an empty
// name and a valid name, and changes neither.
func TestServeCheckKeepsInstanceName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"", "server-a", "opendustpan-7d9f8c6b5-x2x4z"} {
		f := parseCheckFlags(t, "--instance-name", name)
		if err := f.checkNames(); err != nil {
			t.Fatalf("checkNames with --instance-name %q = %v, want nil", name, err)
		}

		if f.instanceName != name || f.versionRowID() != name && name != "" {
			t.Fatalf("instance name = %q, row ID = %q, want %q", f.instanceName, f.versionRowID(), name)
		}
	}
}
