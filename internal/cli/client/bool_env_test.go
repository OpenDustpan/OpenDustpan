package client_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/cli/client"
)

// badBoolValue is a value that no bool variable accepts.
const badBoolValue = "maybe"

// countingServer answers 200 to each request and counts the requests, so a
// test can show that a command sent none.
func countingServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()

	var requests atomic.Int64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	return srv, &requests
}

// TestCommandsRefuseBadBoolVariable proves that each client command refuses a
// bool variable with a value that is not a bool, before it sends a request.
// The error names the variable and never the value.
func TestCommandsRefuseBadBoolVariable(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

	type command func(ctx context.Context, args []string) error

	backup := func(ctx context.Context, args []string) error {
		return client.BackupCommand(ctx, args, io.Discard, io.Discard)
	}
	restore := func(ctx context.Context, args []string) error {
		return client.RestoreCommand(ctx, append(args, "--backup", "bk-1"), io.Discard, io.Discard)
	}

	tests := []struct {
		name     string
		variable string
		run      command
	}{
		{"backup allow-tls12", "DUSTPAN_ALLOW_TLS12", backup},
		{"backup check allow-tls12", "DUSTPAN_ALLOW_TLS12", func(ctx context.Context, args []string) error {
			return client.BackupCheck(ctx, append(args, "--backup", "bk-1"), io.Discard, io.Discard)
		}},
		{"namespace create allow-tls12", "DUSTPAN_ALLOW_TLS12", func(ctx context.Context, args []string) error {
			return client.CreateNamespace(ctx, append(args, "team"), io.Discard, io.Discard)
		}},
		{"store check allow-tls12", "DUSTPAN_ALLOW_TLS12", func(ctx context.Context, args []string) error {
			return client.StoreCheck(ctx, args, io.Discard, io.Discard)
		}},
		{"audit-chain status allow-tls12", "DUSTPAN_ALLOW_TLS12", func(ctx context.Context, args []string) error {
			return client.AuditChainStatus(ctx, args, io.Discard, io.Discard)
		}},
		{"upgrade check allow-tls12", "DUSTPAN_ALLOW_TLS12", func(ctx context.Context, args []string) error {
			return client.UpgradeCheck(ctx, args, io.Discard, io.Discard, "v0.0.0")
		}},
		{"restore allow-tls12", "DUSTPAN_ALLOW_TLS12", restore},
		{"doctor allow-tls12", "DUSTPAN_ALLOW_TLS12", func(ctx context.Context, args []string) error {
			return client.Doctor(ctx, args, io.Discard, io.Discard, "v0.0.0")
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv, requests := countingServer(t)
			t.Setenv(tc.variable, badBoolValue)

			err := tc.run(t.Context(), []string{"--server", srv.URL})
			if !errors.Is(err, cli.ErrBadBool) {
				t.Fatalf("%s=%s: error = %v, want ErrBadBool", tc.variable, badBoolValue, err)
			}

			if !strings.Contains(err.Error(), tc.variable) || strings.Contains(err.Error(), badBoolValue) {
				t.Fatalf("error %q must name %s and not the value", err, tc.variable)
			}

			if got := requests.Load(); got != 0 {
				t.Fatalf("command sent %d requests, want none", got)
			}
		})
	}
}

// TestCommandsAcceptGoodBoolVariable proves that the check refuses only a
// bad value: each accepted spelling, and a blank value, passes the check.
func TestCommandsAcceptGoodBoolVariable(t *testing.T) {
	for _, value := range []string{"true", "false", "1", "0", "TRUE", " true ", "", "   "} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("DUSTPAN_ALLOW_TLS12", value)

			// No --server: the command stops after the flags with the error of
			// the missing server, not with ErrBadBool.
			err := client.RestoreCommand(t.Context(), []string{"--backup", "bk-1"}, io.Discard, io.Discard)
			if err == nil || errors.Is(err, cli.ErrBadBool) {
				t.Fatalf("DUSTPAN_ALLOW_TLS12=%q: error = %v, want the missing server error", value, err)
			}
		})
	}
}
