package audit_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// restoredSet returns a hashed set entry of ServerScope that moves the chain
// to state at walkAt(seq).
func restoredSet(state audit.ChainState, seq int64) audit.Entry {
	caller := walkEntry(seq)
	e := audit.ChainSetEntry(caller, audit.ChainChange{At: walkAt(seq), By: "alice", To: state})
	e.Sequence = seq
	e.Hash = audit.ComputeHash(e, "")

	return e
}

// TestRestoredChainRecord proves which set entry turns the record of a
// restored log off. Each hostile case reads as on, so the check then wants a
// chain in each scope. The test fails when a guard of RestoredChainRecord
// is removed.
func TestRestoredChainRecord(t *testing.T) {
	t.Parallel()

	off := restoredSet(audit.ChainStateOff, 4)

	t.Run("a hashed change to off turns the record off", func(t *testing.T) {
		t.Parallel()

		got := audit.RestoredChainRecord(&off)
		if got.State != audit.ChainStateOff || !got.ChangedAt.Equal(walkAt(4)) || got.ChangedBy != "alice" {
			t.Fatalf("record = %+v, want off at %v by alice", got, walkAt(4))
		}
	})

	unhashed := off
	unhashed.Hash = ""

	otherScope := off
	otherScope.Namespace = "acme"
	otherScope.Hash = audit.ComputeHash(otherScope, "")

	otherAction := off
	otherAction.Action = "unit:read-secrets"
	otherAction.Hash = audit.ComputeHash(otherAction, "")

	on := restoredSet(audit.ChainStateOn, 4)

	for name, set := range map[string]*audit.Entry{
		"no set entry":                     nil,
		"a change to on":                   &on,
		"a change to off without a hash":   &unhashed,
		"a change to off in another scope": &otherScope,
		"another action":                   &otherAction,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := audit.RestoredChainRecord(set)
			if got.State != audit.ChainStateOn || !got.ChangedAt.IsZero() {
				t.Fatalf("record = %+v, want on with no time", got)
			}
		})
	}
}

// TestChainWalkFinishRestored proves that a restored scope must end whole,
// but not in agreement with the state of the record.
func TestChainWalkFinishRestored(t *testing.T) {
	t.Parallel()

	ended := chainedRun(3)
	ended = append(ended, walkMarker(4, audit.ActionEndChain, ended[2].Hash, nil))

	broken := chainedRun(3)
	broken[1].Subject = "mallory"

	for _, tc := range []struct {
		name    string
		scope   audit.ChainScope
		entries []audit.Entry
		want    bool
	}{
		{
			name: "an empty scope", scope: audit.ChainScope{Record: recordOf(audit.ChainStateOn, 0), Start: 0},
			entries: nil, want: true,
		},
		{
			name: "a whole chain", scope: audit.ChainScope{Record: recordOf(audit.ChainStateOn, 0), Start: 0},
			entries: chainedRun(3), want: true,
		},
		{
			name:    "an ended chain while the record is on",
			scope:   audit.ChainScope{Record: recordOf(audit.ChainStateOn, 0), Start: 0},
			entries: ended, want: true,
		},
		{
			name: "a changed entry", scope: audit.ChainScope{Record: recordOf(audit.ChainStateOn, 0), Start: 0},
			entries: broken, want: false,
		},
		{
			name:    "a start entry that never came",
			scope:   audit.ChainScope{Record: recordOf(audit.ChainStateOn, 0), Start: 9},
			entries: []audit.Entry{walkEntry(1), walkEntry(2)}, want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := audit.NewChainWalk(tc.scope)
			for i := range tc.entries {
				w.Step(tc.entries[i])
			}

			if got := w.FinishRestored(); got != tc.want {
				t.Fatalf("FinishRestored = %t, want %t", got, tc.want)
			}
		})
	}
}
