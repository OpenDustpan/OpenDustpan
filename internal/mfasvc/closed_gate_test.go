package mfasvc_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
)

// TestClosedGate checks that a server with no place for a second factor
// refuses each password while built-in MFA is on, or while the policy cannot be
// read, with one denial.
func TestClosedGate(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err     error
		enabled bool
		refused bool
	}{
		"MFA off":              {err: nil, enabled: false, refused: false},
		"MFA on":               {err: nil, enabled: true, refused: true},
		"policy not available": {err: errDown, enabled: false, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := newGateFixture(t)
			p := mfa.DefaultPolicy()
			p.Enabled = tc.enabled

			closed, err := mfasvc.NewClosedGate(
				fixedPolicy{err: tc.err, policy: p},
				g.cfg.Audit,
				g.clock.now,
				slog.Default(),
			)
			if err != nil {
				t.Fatalf("new closed gate: %v", err)
			}

			// The client closed its connection: the denial is still written.
			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			got, err := closed.Begin(ctx, g.entryBase(), g.first(t, alice))
			if errors.Is(err, mfa.ErrUnavailable) != tc.refused || got.Needed || got.Cookie != "" {
				t.Fatalf("needed %t, %v; want refused %t", got.Needed, err, tc.refused)
			}

			denials := g.deniedFactors(t)
			if (denials == 1) != tc.refused {
				t.Errorf("%d denials, want one for a refusal and none else", denials)
			}
		})
	}
}

// deniedFactors counts the denials of a second factor in the audit log.
func (g *gateFixture) deniedFactors(t *testing.T) int {
	t.Helper()

	n := 0

	entries := g.entries(t, mfasvc.ActionSecondFactorRefused)
	for i := range entries {
		if entries[i].Outcome == audit.OutcomeDenied {
			n++
		}
	}

	return n
}
