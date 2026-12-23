package runnercarry_test

import (
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/internal/store/runnercarry"
	"opendustpan.org/opendustpan/pkg/backup"
)

const (
	nowMs = int64(1000)
	pool  = "rp-1"
	noRow = "the data before the restore does not hold it"
)

// rn returns the runner rn-1 of the backup with its state before the swap.
func rn(held bool, retiredAtMs int64, newKey bool) runnercarry.Runner {
	return runnercarry.Runner{ID: "rn-1", Pool: pool, Held: held, RetiredAtMs: retiredAtMs, NewKey: newKey}
}

// decide returns the plan of one runner or one join token.
func decide(r []runnercarry.Runner, tok []runnercarry.Token, fresh bool) runnercarry.Plan {
	return runnercarry.Decide(runnercarry.Input{Runners: r, Tokens: tok, Fresh: fresh, NowMs: nowMs})
}

// TestDecideRunner checks the rule for one runner that the backup holds
// active.
func TestDecideRunner(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		in    runnercarry.Runner
		fresh bool
		// retireAt is the time of the retire that the plan writes, or 0.
		retireAt int64
		rekey    bool
		active   int64
		reason   string
	}{
		{name: "active on both sides", in: rn(true, 0, false)},
		{
			name: "retired after the backup", in: rn(true, 7, false), retireAt: 7,
			reason: "the runner was retired after the backup",
		},
		{
			name: "retired with a new key", in: rn(true, 7, true), retireAt: 7,
			reason: "the runner was retired after the backup",
		},
		{
			name: "another key after the backup", in: rn(true, 0, true), rekey: true,
			reason: "the runner got another key after the backup",
		},
		{name: "no row before the restore", in: rn(false, 0, false), retireAt: nowMs, reason: noRow},
		{name: "no row in an empty installation", in: rn(false, 0, false), fresh: true, active: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var want runnercarry.Plan

			want.Counts.ActiveRunners = tc.active
			action := backup.ActionKeptRunnerRetired

			if tc.retireAt != 0 {
				want.Retire = []runnercarry.Retire{{ID: "rn-1", AtMs: tc.retireAt}}
				want.Counts.RetiredRunners = 1
			}

			if tc.rekey {
				want.Rekey = []string{"rn-1"}
				want.Counts.KeptRunnerKeys = 1
				action = backup.ActionKeptRunnerKey
			}

			if tc.reason != "" {
				want.Changes = []backup.RunnerChange{{Action: action, ID: "rn-1", Pool: pool, Reason: tc.reason}}
			}

			if got := decide([]runnercarry.Runner{tc.in}, nil, tc.fresh); !reflect.DeepEqual(got, want) {
				t.Fatalf("Decide = %+v, want %+v", got, want)
			}
		})
	}
}

// tok returns the join token rjt-1 of the backup with its state before the swap.
func tok(expiresAtMs int64, held bool, usedAtMs, revokedAtMs int64) runnercarry.Token {
	out := runnercarry.Token{
		ID: "rjt-1", Pool: pool, ExpiresAtMs: expiresAtMs, Held: held, UsedAtMs: usedAtMs, UsedBy: "",
		RevokedAtMs: revokedAtMs,
	}
	if usedAtMs != 0 {
		out.UsedBy = "rn-9"
	}

	return out
}

// TestDecideToken checks the rule for one join token that the backup holds
// neither used nor revoked.
func TestDecideToken(t *testing.T) {
	t.Parallel()

	const later = nowMs + 1

	revokedAt := func(atMs int64) *runnercarry.End {
		return &runnercarry.End{ID: "rjt-1", UsedAtMs: 0, UsedBy: "", RevokedAtMs: atMs}
	}

	tests := []struct {
		name   string
		in     runnercarry.Token
		fresh  bool
		end    *runnercarry.End
		reason string
		open   int64
	}{
		{name: "open on both sides", in: tok(later, true, 0, 0)},
		{
			name: "revoked after the backup", in: tok(later, true, 0, 8), end: revokedAt(8),
			reason: "the join token was revoked after the backup",
		},
		{
			name: "used after the backup", in: tok(later, true, 9, 0),
			end:    &runnercarry.End{ID: "rjt-1", UsedAtMs: 9, UsedBy: "rn-9", RevokedAtMs: 0},
			reason: "the join token was used after the backup",
		},
		{
			name: "revoked and expired", in: tok(nowMs, true, 0, 8), end: revokedAt(8),
			reason: "the join token was revoked after the backup",
		},
		{name: "no row before the restore", in: tok(later, false, 0, 0), end: revokedAt(nowMs), reason: noRow},
		{name: "no row in an empty installation", in: tok(later, false, 0, 0), fresh: true, open: 1},
		{name: "expired in an empty installation", in: tok(nowMs, false, 0, 0), fresh: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var want runnercarry.Plan

			want.Counts.OpenJoinTokens = tc.open

			if tc.end != nil {
				want.End = []runnercarry.End{*tc.end}
				want.Counts.EndedJoinTokens = 1
				want.Changes = []backup.RunnerChange{{
					Action: backup.ActionKeptJoinTokenEnded, ID: "rjt-1", Pool: pool, Reason: tc.reason,
				}}
			}

			if got := decide(nil, []runnercarry.Token{tc.in}, tc.fresh); !reflect.DeepEqual(got, want) {
				t.Fatalf("Decide = %+v, want %+v", got, want)
			}
		})
	}
}
