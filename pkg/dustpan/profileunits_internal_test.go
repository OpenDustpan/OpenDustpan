package dustpan

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

var errFinderDown = errors.New("the inventory is down")

// liveAnswers gives the answers of the reads by ID in their order. A nil one
// finds the unit "live".
type liveAnswers struct {
	t       *testing.T
	answers []error
	calls   int
}

func (l *liveAnswers) Unit(_ context.Context, ref identity.Object) (identity.Object, error) {
	return ref, l.next()
}

func (l *liveAnswers) UnitByID(_ context.Context, ns namespace.Name, id string) (identity.Object, error) {
	if ns != "acme" || id != "wks-1" {
		l.t.Errorf("read of %s in %s, want wks-1 in acme", id, ns)
	}

	return sourceOf(l.t, "live"), l.next()
}

func (l *liveAnswers) next() error {
	err := l.answers[l.calls]
	l.calls++

	return err
}

type deletedAnswer struct {
	inventory.DeletedReader

	t   *testing.T
	err error
}

func (d deletedAnswer) GetDeletedUnit(
	_ context.Context, ns namespace.Name, tool, id string,
) (inventory.DeletedEntry, error) {
	if ns != "acme" || tool != "opentofu" || id != "wks-1" {
		d.t.Errorf("read of the deleted %s %s in %s, want opentofu wks-1 in acme", tool, id, ns)
	}

	return inventory.DeletedEntry{
		DeletedAt: time.Time{}, PurgeAfter: time.Time{}, Namespace: ns, Tool: tool, UnitID: id, Name: "last",
	}, d.err
}

func sourceOf(t *testing.T, name string) identity.Object {
	t.Helper()

	o, err := identity.UnitObject("opentofu", "acme", name)
	if err != nil {
		t.Fatalf("unit reference: %v", err)
	}

	return o.WithUnitID("wks-1")
}

// TestProfileStoredUnit gives each answer of the inventory to the finder. Only
// a unit that no read finds is unknown: a fault never is.
func TestProfileStoredUnit(t *testing.T) {
	t.Parallel()

	gone := job.ErrNotFound

	for name, tc := range map[string]struct {
		live    []error
		deleted error
		noList  bool
		want    string
		err     error
	}{
		"live": {
			live: []error{nil}, deleted: errFinderDown, noList: false,
			want: "live", err: nil,
		},
		"deleted": {
			live: []error{gone}, deleted: nil, noList: false,
			want: "last", err: nil,
		},
		"purged": {
			live: []error{gone, gone}, deleted: inventory.ErrNotFound, noList: false,
			want: "", err: profile.ErrUnknownObject,
		},
		"restored between the reads": {
			live: []error{gone, nil}, deleted: inventory.ErrNotFound, noList: false,
			want: "live", err: nil,
		},
		"a fault of the live read": {
			live: []error{errFinderDown}, deleted: inventory.ErrNotFound, noList: false,
			want: "", err: errFinderDown,
		},
		"a fault of the deleted read": {
			live: []error{gone}, deleted: errFinderDown, noList: false,
			want: "", err: errFinderDown,
		},
		"a fault of the last read": {
			live: []error{gone, errFinderDown}, deleted: inventory.ErrNotFound, noList: false,
			want: "", err: errFinderDown,
		},
		"a store with no deleted list": {
			live: []error{gone}, deleted: nil, noList: true,
			want: "", err: errNoDeletedFacts,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			u := profileUnits{units: &liveAnswers{t: t, answers: tc.live, calls: 0}, deleted: nil}
			if !tc.noList {
				u.deleted = deletedAnswer{DeletedReader: nil, t: t, err: tc.deleted}
			}

			got, err := u.StoredUnit(t.Context(), sourceOf(t, "stored"))
			if !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}

			if errors.Is(err, profile.ErrUnknownObject) != errors.Is(tc.err, profile.ErrUnknownObject) {
				t.Errorf("error = %v reads as an unknown unit", err)
			}

			if tc.err == nil && got != sourceOf(t, tc.want) {
				t.Errorf("unit = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestProfileStoredUnitOfAnotherTool gives a stored stack the ID of a workspace. The
// answer is a fault and never an unknown unit, which a rollback skips.
func TestProfileStoredUnitOfAnotherTool(t *testing.T) {
	t.Parallel()

	stored, err := identity.UnitObject("pulumi", "acme", "app/prod")
	if err != nil {
		t.Fatalf("unit reference: %v", err)
	}

	for name, answers := range map[string][]error{"live": {nil}, "restored": {job.ErrNotFound, nil}} {
		u := profileUnits{
			units:   &liveAnswers{t: t, answers: answers, calls: 0},
			deleted: noDeletedUnit{DeletedReader: nil},
		}

		_, err := u.StoredUnit(t.Context(), stored.WithUnitID("wks-1"))
		if !errors.Is(err, errSourceTool) || errors.Is(err, profile.ErrUnknownObject) {
			t.Errorf("%s: error = %v, want errSourceTool only", name, err)
		}
	}
}

// noDeletedUnit is a store with no deleted unit.
type noDeletedUnit struct{ inventory.DeletedReader }

func (noDeletedUnit) GetDeletedUnit(context.Context, namespace.Name, string, string) (inventory.DeletedEntry, error) {
	var none inventory.DeletedEntry

	return none, inventory.ErrNotFound
}

// TestProfileUnitFault shows that a fault never reads as an unknown unit.
func TestProfileUnitFault(t *testing.T) {
	t.Parallel()

	u := profileUnits{
		units:   &liveAnswers{t: t, answers: []error{errFinderDown, job.ErrNotFound}, calls: 0},
		deleted: nil,
	}

	if _, err := u.Unit(t.Context(), sourceOf(t, "x")); !errors.Is(err, errFinderDown) ||
		errors.Is(err, profile.ErrUnknownObject) {
		t.Errorf("fault = %v, want the fault only", err)
	}

	if _, err := u.Unit(t.Context(), sourceOf(t, "x")); !errors.Is(err, profile.ErrUnknownObject) {
		t.Errorf("no unit = %v, want ErrUnknownObject", err)
	}
}
