package writebacksvc_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestBase checks that the base of a new job is the head of its branch, and that
// a bad edit or a connection that cannot write gives no base.
func TestBase(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		set   func(w *delivery)
		want  error
		calls int
	}{
		{"the head of the branch", func(*delivery) {}, nil, 1},
		{
			"a file that is no config file", func(w *delivery) { w.job.Spec.Edits[0].Path = "main.tf" },
			job.ErrInvalid, 0,
		},
		{
			"a path out of the directory",
			func(w *delivery) { w.job.Spec.Edits[0].Path = "../net.auto.tfvars.json" }, job.ErrInvalid, 0,
		},
		{"no push", func(w *delivery) { w.caps = nil }, job.ErrInvalid, 0},
		{"no branch", func(w *delivery) { w.job.Spec.Location.Ref = "gone" }, forge.ErrNotFound, 1},
		{
			"a host that is down",
			func(w *delivery) { w.fail["Open"] = []error{forge.ErrUnavailable} }, forge.ErrUnavailable, 0,
		},
	} {
		w := newDelivery(t)
		w.job.Spec.Location.Revision = ""
		tt.set(w)

		got, err := w.service().Base(t.Context(), &w.job.Spec)
		if !errors.Is(err, tt.want) || w.count("Head") != tt.calls || (err == nil) != (got == base) {
			t.Errorf("%s: Base = %q, %v with %d reads; want %v", tt.name, got, err, w.count("Head"), tt.want)
		}
	}
}

// TestBaseHasABudget starts more edits than one connection may start in one
// minute. The Git host gets no call for them.
func TestBaseHasABudget(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.job.Spec.Location.Revision = ""
	s := w.service()

	for range 30 {
		if _, err := s.Base(t.Context(), &w.job.Spec); err != nil {
			t.Fatalf("Base = %v", err)
		}
	}

	w.now = w.now.Add(59 * time.Second)

	_, err := s.Base(t.Context(), &w.job.Spec)
	if !errors.Is(err, writebacksvc.ErrTooManyStarts) || w.count("Open") != 30 {
		t.Errorf("Base = %v after %d calls, want ErrTooManyStarts", err, w.count("Open"))
	}

	// The budget belongs to one connection of one namespace.
	other := w.job.Spec
	other.Location.Connection = "con-2"
	w.connection = "con-2"

	if _, err := s.Base(t.Context(), &other); err != nil {
		t.Errorf("Base of a different connection = %v", err)
	}

	w.connection = "con-1"
	other = w.job.Spec

	unit, err := identity.UnitObject("opentofu", "beta", "net")
	if err != nil {
		t.Fatal(err)
	}

	other.Unit, w.namespace = unit, "beta"

	if _, err := s.Base(t.Context(), &other); err != nil {
		t.Errorf("Base of a different namespace = %v", err)
	}

	w.namespace = "acme"

	w.now = w.now.Add(time.Second)

	if _, err := s.Base(t.Context(), &w.job.Spec); err != nil {
		t.Errorf("Base in the next minute = %v", err)
	}
}
