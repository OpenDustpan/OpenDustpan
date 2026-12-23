package runnercarry_test

import (
	"reflect"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/store/runnercarry"
	"opendustpan.org/opendustpan/pkg/backup"
)

const (
	nowMs = int64(1000)
	pool  = "rp-1"
	noRow = "the data before the restore does not hold it"
	empty = "the installation was empty, so it cannot know what ended after the backup"
)

// rn returns the runner rn-1 of the backup with its state before the swap.
func rn(held bool, retiredAtMs int64, newKey bool) runnercarry.Runner {
	return runnercarry.Runner{
		ID: "rn-1", Pool: pool, Held: held, RetiredAtMs: retiredAtMs, NewKey: newKey, Drained: false,
	}
}

// decide returns the plan of one runner or one join token.
func decide(r []runnercarry.Runner, tok []runnercarry.Token, fresh bool) runnercarry.Plan {
	return runnercarry.Decide(runnercarry.Input{Runners: r, Tokens: tok, Fresh: fresh, NowMs: nowMs})
}

// runnerRule is one row of the rule for a runner.
type runnerRule struct {
	name  string
	in    runnercarry.Runner
	fresh bool
	// retireAt is the time of the retire that the plan writes, or 0.
	retireAt int64
	rekey    bool
	active   int64
	reason   string
}

// plan returns the plan that the row expects.
func (r runnerRule) plan() runnercarry.Plan {
	var want runnercarry.Plan

	want.Counts.ActiveRunners = r.active
	action := backup.ActionKeptRunnerRetired

	if r.retireAt != 0 {
		want.Retire = []runnercarry.Retire{{ID: "rn-1", AtMs: r.retireAt}}
		want.Counts.RetiredRunners = 1
	}

	if r.rekey {
		want.Rekey = []string{"rn-1"}
		want.Counts.KeptRunnerKeys = 1
		action = backup.ActionKeptRunnerKey
	}

	if r.reason != "" {
		want.Changes = []runnercarry.Change{{Action: action, ID: "rn-1", Pool: pool, Reason: r.reason}}
	}

	if r.active != 0 {
		want.Changes = activeChange()
	}

	return want
}

// TestDecideRunner checks the rule for one runner that the backup holds
// active.
func TestDecideRunner(t *testing.T) {
	t.Parallel()

	tests := []runnerRule{
		{
			name: "active on both sides", in: rn(true, 0, false), fresh: false, retireAt: 0, rekey: false,
			active: 0, reason: "",
		},
		{
			name: "retired after the backup", in: rn(true, 7, false), fresh: false, retireAt: 7, rekey: false,
			active: 0, reason: "the runner was retired after the backup",
		},
		{
			name: "retired with a new key", in: rn(true, 7, true), fresh: false, retireAt: 7, rekey: false,
			active: 0, reason: "the runner was retired after the backup",
		},
		{
			name: "another key after the backup", in: rn(true, 0, true), fresh: false, retireAt: 0, rekey: true,
			active: 0, reason: "the data before the restore has another key",
		},
		{
			name: "no row before the restore", in: rn(false, 0, false), fresh: false, retireAt: nowMs, rekey: false,
			active: 0, reason: noRow,
		},
		{
			name: "no row in an empty installation", in: rn(false, 0, false), fresh: true, retireAt: 0, rekey: false,
			active: 1, reason: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			want := tc.plan()
			if got := decide([]runnercarry.Runner{tc.in}, nil, tc.fresh); !reflect.DeepEqual(got, want) {
				t.Fatalf("Decide = %+v, want %+v", got, want)
			}
		})
	}
}

// TestDecideDrainedRunner checks that a runner that was drained after the
// backup stays drained, with or without another key, and that a retired one
// gets no second change.
func TestDecideDrainedRunner(t *testing.T) {
	t.Parallel()

	in := rn(true, 0, true)
	in.Drained = true

	got := decide([]runnercarry.Runner{in}, nil, false)
	want := []string{backup.ActionKeptRunnerKey, backup.ActionKeptRunnerDraining}

	if len(got.Changes) != len(want) || got.Changes[0].Action != want[0] || got.Changes[1].Action != want[1] {
		t.Errorf("changes = %+v, want the actions %q", got.Changes, want)
	}

	if !slices.Equal(got.Drain, []string{"rn-1"}) || got.Counts.DrainingRunners != 1 {
		t.Errorf("drained = %q with the count %d, want rn-1 and 1", got.Drain, got.Counts.DrainingRunners)
	}

	in.RetiredAtMs = 7
	if got := decide([]runnercarry.Runner{in}, nil, false); got.Drain != nil || len(got.Changes) != 1 {
		t.Errorf("plan of a retired runner = %+v, want the retire only", got)
	}
}

// activeChange returns the one record of the rows that an empty installation
// got back active.
func activeChange() []runnercarry.Change {
	return []runnercarry.Change{{Action: backup.ActionKeptRunnersActive, ID: "", Pool: "", Reason: empty}}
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
		{name: "open on both sides", in: tok(later, true, 0, 0), fresh: false, end: nil, reason: "", open: 0},
		{
			name: "revoked after the backup", in: tok(later, true, 0, 8), fresh: false, end: revokedAt(8),
			reason: "the join token was revoked after the backup", open: 0,
		},
		{
			name: "used after the backup", in: tok(later, true, 9, 0), fresh: false,
			end:    &runnercarry.End{ID: "rjt-1", UsedAtMs: 9, UsedBy: "rn-9", RevokedAtMs: 0},
			reason: "the join token was used after the backup", open: 0,
		},
		{
			name: "revoked and expired", in: tok(nowMs, true, 0, 8), fresh: false, end: revokedAt(8),
			reason: "the join token was revoked after the backup", open: 0,
		},
		{
			name: "no row before the restore", in: tok(later, false, 0, 0), fresh: false, end: revokedAt(nowMs),
			reason: noRow, open: 0,
		},
		{
			name: "no row in an empty installation", in: tok(later, false, 0, 0), fresh: true, end: nil,
			reason: "", open: 1,
		},
		{
			name: "expired in an empty installation", in: tok(nowMs, false, 0, 0), fresh: true, end: nil,
			reason: "", open: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var want runnercarry.Plan

			want.Counts.OpenJoinTokens = tc.open

			if tc.end != nil {
				want.End = []runnercarry.End{*tc.end}
				want.Counts.EndedJoinTokens = 1
				want.Changes = []runnercarry.Change{{
					Action: backup.ActionKeptJoinTokenEnded, ID: "rjt-1", Pool: pool, Reason: tc.reason,
				}}
			}

			if tc.open != 0 {
				want.Changes = activeChange()
			}

			if got := decide(nil, []runnercarry.Token{tc.in}, tc.fresh); !reflect.DeepEqual(got, want) {
				t.Fatalf("Decide = %+v, want %+v", got, want)
			}
		})
	}
}
