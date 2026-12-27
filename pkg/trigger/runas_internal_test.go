package trigger

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

const (
	testSaverID   = "prn-ada"
	testServiceID = "prn-ci"
)

var errTestRead = errors.New("read failed")

// testRecords answers the two principals of a binding. A call of another
// method of ReachReads panics, because the checks here need no other read.
type testRecords struct {
	access.ReachReads

	rows map[string]principal.Principal
	err  error
}

func (r testRecords) GetPrincipal(_ context.Context, id string) (principal.Principal, error) {
	if r.err != nil {
		return principal.Principal{}, r.err
	}

	p, ok := r.rows[id]
	if !ok {
		return principal.Principal{}, principal.ErrNotFound
	}

	return p, nil
}

func newTestRecords() testRecords {
	at := time.Unix(1_800_000_000, 0).UTC()

	var saver, service principal.Principal
	saver.ID, saver.Subject, saver.DisplayName = testSaverID, "user:ada", "Ada"
	saver.Kind, saver.Source = principal.KindPerson, principal.SourceLocal
	saver.CreatedAt, saver.UpdatedAt = at, at
	service.ID, service.Subject, service.DisplayName = testServiceID, principal.NamespaceSubjectPrefix+testServiceID, "CI"
	service.Namespace, service.Kind, service.Source = "acme", principal.KindService, principal.SourceLocal
	service.CreatedAt, service.UpdatedAt = at, at
	service = service.WithStoredName("ci-plan")

	return testRecords{
		ReachReads: nil,
		rows:       map[string]principal.Principal{testSaverID: saver, testServiceID: service},
		err:        nil,
	}
}

func testBoundRow() Trigger {
	var row Trigger
	row.ID, row.Kind, row.Frequency.Preset, row.Enabled = "trg-1", KindSchedule, "daily", true
	row.Unit.Namespace, row.Unit.Tool, row.Unit.ID = "acme", "pulumi", "a"
	row.LastSaver, row.LastSaverID, row.RunAsID = "user:ada", testSaverID, testServiceID

	return row
}

// change edits the stored principal id.
func (r testRecords) change(id string, edit func(*principal.Principal)) {
	p := r.rows[id]
	edit(&p)
	r.rows[id] = p
}

// TestBindingCheckAlone sends one hostile value at a time straight to the check
// of the write transaction, as if each earlier check had passed.
func TestBindingCheckAlone(t *testing.T) {
	t.Parallel()

	at := time.Unix(1_800_000_100, 0).UTC()

	for _, tc := range []struct {
		name string
		edit func(b *Binding, r *testRecords, row *Trigger)
		ok   bool
	}{
		{"unchanged", func(*Binding, *testRecords, *Trigger) {}, true},
		{"different row", func(_ *Binding, _ *testRecords, row *Trigger) { row.Enabled = false }, false},
		{"no token check", func(b *Binding, _ *testRecords, _ *Trigger) { b.check = nil }, false},
		{"refused token check", func(b *Binding, _ *testRecords, _ *Trigger) {
			b.check = func(context.Context, access.ReachReads) error { return identity.ErrDenied }
		}, false},
		{"failed read", func(_ *Binding, r *testRecords, _ *Trigger) { r.err = errTestRead }, false},
		{"deleted saver", func(_ *Binding, r *testRecords, _ *Trigger) { delete(r.rows, testSaverID) }, false},
		{"disabled saver", func(_ *Binding, r *testRecords, _ *Trigger) {
			r.change(testSaverID, func(p *principal.Principal) { p.DisabledAt = at })
		}, false},
		{"saver with another ID", func(_ *Binding, r *testRecords, _ *Trigger) {
			r.change(testSaverID, func(p *principal.Principal) { p.ID = "prn-bob" })
		}, false},
		{"saver with another subject", func(_ *Binding, r *testRecords, _ *Trigger) {
			r.change(testSaverID, func(p *principal.Principal) { p.Subject = "user:bob" })
		}, false},
		{"deleted service", func(_ *Binding, r *testRecords, _ *Trigger) { delete(r.rows, testServiceID) }, false},
		{"disabled service", func(_ *Binding, r *testRecords, _ *Trigger) {
			r.change(testServiceID, func(p *principal.Principal) { p.DisabledAt = at })
		}, false},
		{"service of another namespace", func(_ *Binding, r *testRecords, _ *Trigger) {
			r.change(testServiceID, func(p *principal.Principal) { p.Namespace = "beta" })
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			row, records := testBoundRow(), newTestRecords()
			b := Binding{row: row, check: func(context.Context, access.ReachReads) error { return nil }}
			tc.edit(&b, &records, &row)

			err := b.Check(t.Context(), records, row)
			if tc.ok && err != nil {
				t.Fatalf("check = %v, want nil", err)
			}

			if !tc.ok && !errors.Is(err, ErrRunAs) {
				t.Fatalf("check = %v, want ErrRunAs", err)
			}
		})
	}
}

// TestRunAsKind holds the list of kinds that can store a run-as principal, on
// the check of a row.
func TestRunAsKind(t *testing.T) {
	t.Parallel()

	row := testBoundRow()
	if err := row.Validate(); err != nil {
		t.Fatalf("schedule with a run-as principal: %v", err)
	}

	row.Kind, row.Frequency.Preset = KindReviewRequestPush, ""
	if err := row.Validate(); !errors.Is(err, ErrRunAs) {
		t.Fatalf("review-request-push with a run-as principal = %v, want ErrRunAs", err)
	}

	row.RunAsID = ""
	if err := row.Validate(); err != nil {
		t.Fatalf("review-request-push with no run-as principal: %v", err)
	}
}

// allowingRecords is testRecords with an authorizer that allows each action.
type allowingRecords struct {
	identity.Authorizer
	testRecords
}

func (allowingRecords) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

// testUnits answers the object of each unit.
type testUnits struct{ Units }

func (testUnits) Object(_ context.Context, u graph.Unit) (identity.Object, error) {
	obj, err := identity.UnitObject(u.Tool, u.Namespace, u.ID)
	if err != nil {
		return identity.Object{}, fmt.Errorf("unit object: %w", err)
	}

	return obj.WithUnitID(u.ID), nil
}

// TestCheckServiceAlone sends the check another subject than the one of the
// stored service, as if actorOf had returned it.
func TestCheckServiceAlone(t *testing.T) {
	t.Parallel()

	row, records := testBoundRow(), newTestRecords()
	row.Source.Namespace, row.Source.Tool, row.Source.ID = "acme", "pulumi", "b"

	var d dispatcher
	d.units = testUnits{Units: nil}
	d.follows = allowingRecords{Authorizer: nil, testRecords: records}

	own := principal.NamespaceSubjectPrefix + testServiceID
	for subject, want := range map[string]error{
		own: nil, principal.NamespaceSubjectPrefix + "prn-other": ErrRunAs, "ci-plan": ErrRunAs, "": ErrRunAs,
	} {
		var service identity.Principal
		service.Subject = subject

		if err := d.checkService(t.Context(), &row, service); !errors.Is(err, want) {
			t.Errorf("checkService with the subject %q = %v, want %v", subject, err, want)
		}
	}
}
