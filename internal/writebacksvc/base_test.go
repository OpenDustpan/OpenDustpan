package writebacksvc_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/forge"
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
