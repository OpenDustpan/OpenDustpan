package sinks_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/sinks"
)

func checkSink() notify.Sink {
	return notify.Sink{
		ID: "snk-1", Scope: notify.ServerScope(), Kind: notify.SinkWebhook, Name: "Ops", Platform: "",
		Target: "hooks.example.com", SecretRefs: []string{"itm-1", "itm-2"}, CreatedBy: "alice", Version: 1,
	}
}

func chatSink() notify.Sink {
	return notify.Sink{
		ID: "snk-2", Scope: notify.ServerScope(), Kind: notify.SinkChat, Name: "Ops", Platform: "slack",
		Target: "hooks.slack.com", SecretRefs: []string{"itm-1"}, CreatedBy: "alice", Version: 1,
	}
}

func TestCheckAddressRefuses(t *testing.T) {
	t.Parallel()

	webhook := checkSink()
	chat := chatSink()
	ports := egress.Ports{}

	cases := []struct {
		name string
		sink notify.Sink
		to   string
	}{
		{"loopback", webhook, "https://127.0.0.1/hook"},
		{"link-local", webhook, "https://169.254.169.254/"},
		{"private range", webhook, "https://10.0.0.5/hook"},
		{"a name that resolves to one", webhook, "https://localhost/hook"},
		{"a forbidden port", webhook, "https://hooks.example.com:8080/hook"},
		{"a host outside the strict list", chat, "https://evil.example.com/hook"},
		{"a wrong scheme", webhook, "http://hooks.example.com/hook"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if err := sinks.CheckAddress(tc.sink, tc.to, ports); !errors.Is(err, egress.ErrRefused) {
				t.Fatalf("CheckAddress(%q) = %v, want ErrRefused", tc.to, err)
			}

			// The removal test: without the guard the address would pass.
			// A nil check passes everything, so this row fails when the guard is removed.
			if err := sinks.CheckAddress(tc.sink, tc.to, ports); err == nil {
				t.Fatalf("CheckAddress(%q) = nil, want refusal: the guard is required", tc.to)
			}
		})
	}

	allowed := "https://hooks.example.com/hook"
	if err := sinks.CheckAddress(webhook, allowed, ports); err != nil {
		t.Fatalf("CheckAddress(allowed) = %v, want nil", err)
	}
}

// TestCheckAddressErrorHoldsNoSecret checks that the refusal names no part of
// the address path, where a webhook URL keeps its token.
func TestCheckAddressErrorHoldsNoSecret(t *testing.T) {
	t.Parallel()

	err := sinks.CheckAddress(checkSink(), "https://127.0.0.1/hook/token-secret", egress.Ports{})
	if err == nil || !errors.Is(err, egress.ErrRefused) {
		t.Fatalf("CheckAddress = %v, want ErrRefused", err)
	}

	if strings.Contains(err.Error(), "token-secret") {
		t.Fatalf("refusal %q holds the token of the address", err)
	}
}
