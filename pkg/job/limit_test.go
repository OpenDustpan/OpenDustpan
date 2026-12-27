package job_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

func TestOpenLimits(t *testing.T) {
	t.Parallel()

	unit := func(count int) error { return job.CheckUnitOpen("unt-1", count) }
	ns := func(count int) error { return job.CheckNamespaceOpen("acme", count) }

	for _, tt := range []struct {
		name  string
		check func(int) error
		limit string
		most  int
	}{
		{"unit", unit, job.OpenLimitUnit, job.MaxOpenPerUnit},
		{"namespace", ns, job.OpenLimitNamespace, job.MaxOpenPerNamespace},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkOpenLimit(t, tt.check, tt.limit, tt.most)
		})
	}
}

func checkOpenLimit(t *testing.T, check func(int) error, limit string, most int) {
	t.Helper()

	for _, count := range []int{0, most - 1} {
		if err := check(count); err != nil {
			t.Errorf("%d open jobs = %v, want no error", count, err)
		}
	}

	for _, count := range []int{most, most + 1} {
		err := check(count)
		full, ok := errors.AsType[*job.LimitError](err)
		if !ok || !errors.Is(err, job.ErrLimit) {
			t.Fatalf("%d open jobs = %v, want a LimitError that wraps ErrLimit", count, err)
		}

		if full.Limit() != limit || full.Max() != most {
			t.Errorf("%d open jobs = the limit %s of %d, want %s of %d", count, full.Limit(), full.Max(), limit, most)
		}
	}
}
