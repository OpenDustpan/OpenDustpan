package issuercarry_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/internal/store/issuercarry"
	"opendustpan.org/opendustpan/internal/store/runnercarry"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/profile"
)

// keysIn returns a key for each state, with the IDs k0, k1 and so on.
func keysIn(states ...profile.KeyState) []issuercarry.Key {
	out := make([]issuercarry.Key, 0, len(states))
	for i, s := range states {
		out = append(out, issuercarry.Key{ID: "k" + strconv.Itoa(i), State: s})
	}

	return out
}

// decideFlags are the flags of one decision.
type decideFlags struct {
	fresh, unread, held, moved bool
}

func TestDecide(t *testing.T) {
	t.Parallel()

	const (
		active, next     = profile.KeyActive, profile.KeyNext
		retired, deleted = profile.KeyRetired, profile.KeyDeleted
	)

	none := backup.IssuerKeyChanges{EndedKeys: 0, KeptKeys: 0, NewKeyNamespaces: 0, ActiveKeys: 0}
	ended := backup.IssuerKeyChanges{EndedKeys: 3, KeptKeys: 0, NewKeyNamespaces: 1, ActiveKeys: 0}

	held := decideFlags{fresh: false, unread: false, held: true, moved: false}

	for _, tc := range []struct {
		name   string
		action string
		before []issuercarry.Key
		want   backup.IssuerKeyChanges
		in     decideFlags
	}{
		{
			name: "a rotation after the backup", in: held, action: backup.ActionKeptIssuerKeys,
			before: keysIn(retired, active, deleted, next),
			want:   backup.IssuerKeyChanges{EndedKeys: 2, KeptKeys: 2, NewKeyNamespaces: 0, ActiveKeys: 0},
		},
		{name: "the same keys", in: held, before: keysIn(active, next, retired), want: none, action: ""},
		{name: "no key", in: held, before: nil, want: ended, action: backup.ActionKeptIssuerKeys},
		{
			name: "a namespace that is not held", before: nil, want: ended, action: backup.ActionEndedIssuerKeys,
			in: decideFlags{fresh: false, unread: false, held: false, moved: false},
		},
		{
			name: "another primary installation", before: keysIn(active, next, retired),
			in:   decideFlags{fresh: false, unread: false, held: true, moved: true},
			want: ended, action: backup.ActionEndedIssuerKeys,
		},
		{
			name: "keys that nobody can read", before: keysIn(active, next, retired),
			in:   decideFlags{fresh: false, unread: true, held: true, moved: false},
			want: ended, action: backup.ActionEndedIssuerKeys,
		},
		{
			name: "an empty installation", before: nil, action: backup.ActionKeptIssuerKeysActive,
			in:   decideFlags{fresh: true, unread: false, held: false, moved: false},
			want: backup.IssuerKeyChanges{EndedKeys: 0, KeptKeys: 0, NewKeyNamespaces: 0, ActiveKeys: 2},
		},
	} {
		plan := issuercarry.Decide(issuercarry.Input{
			Fresh: tc.in.fresh, Unread: tc.in.unread,
			Namespaces: []issuercarry.Namespace{{
				ID: "ns-1", Name: "acme", Held: tc.in.held, Moved: tc.in.moved,
				Backup: keysIn(active, next, retired), Before: tc.before,
			}},
		})

		if plan.Counts != tc.want {
			t.Errorf("%s: counts = %+v, want %+v", tc.name, plan.Counts, tc.want)
		}

		action := ""
		if len(plan.Changes) > 0 {
			action = plan.Changes[0].Action
		}

		if action != tc.action || len(plan.Changes) > 1 {
			t.Errorf("%s: changes = %+v, want one %q", tc.name, plan.Changes, tc.action)
		}
	}
}

// TestDecideSplitsALongList checks that each audit entry of a namespace with
// many keys passes the check of the audit log, and that no key is lost.
func TestDecideSplitsALongList(t *testing.T) {
	t.Parallel()

	keys := keysIn(slices.Repeat([]profile.KeyState{profile.KeyRetired}, audit.MaxChanges+1)...)
	plan := issuercarry.Decide(issuercarry.Input{Fresh: false, Unread: false, Namespaces: []issuercarry.Namespace{{
		ID: "ns-1", Name: "acme", Held: false, Moved: false, Backup: keys, Before: nil,
	}}})

	total := 0

	for _, c := range plan.Changes {
		total += len(c.Keys)

		if len(c.Keys) > audit.MaxChanges {
			t.Errorf("one entry names %d keys, want at most %d", len(c.Keys), audit.MaxChanges)
		}
	}

	if total != len(keys) {
		t.Errorf("the entries name %d keys, want %d", total, len(keys))
	}
}

var errBusy = errors.New("the database is busy")

// busyDatabase cannot read the keys now.
type busyDatabase struct{ runs int }

func (d *busyDatabase) Run(context.Context, string, ...any) error {
	d.runs++

	return nil
}

func (*busyDatabase) Read(
	_ context.Context, _ string, row func(scan func(dest ...any) error) error, _ ...any,
) error {
	return row(func(dest ...any) error {
		if held, ok := dest[0].(*int64); ok {
			*held = 1
		}

		return nil
	})
}

func (*busyDatabase) Attempt(context.Context, func() error) error { return errBusy }

// TestApplyStopsOnAnErrorThatPasses checks that an error that is not damage
// stops the restore, and that it ends no key.
func TestApplyStopsOnAnErrorThatPasses(t *testing.T) {
	t.Parallel()

	db := &busyDatabase{runs: 0}

	_, err := issuercarry.Apply(t.Context(), db, runnercarry.Schemas{Restored: "r", Before: "b", Control: "b"}, 1)
	if !errors.Is(err, errBusy) || db.runs != 0 {
		t.Errorf("Apply = %v after %d writes, want the error and no write", err, db.runs)
	}
}
