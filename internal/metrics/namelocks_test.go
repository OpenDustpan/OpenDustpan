package metrics_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/metrics"
)

func nameLockSample(t *testing.T, reg *metrics.Registry, wantRows, wantErrors float64) {
	t.Helper()
	var buf strings.Builder
	if err := reg.Write(&buf); err != nil {
		t.Fatal(err)
	}
	if got := gaugeValue(t, buf.String(), "dustpan_name_locks"); got != wantRows {
		t.Errorf("rows = %g, want %g", got, wantRows)
	}
	if got := gaugeValue(t, buf.String(), "dustpan_name_locks_read_errors_total"); got != wantErrors {
		t.Errorf("errors = %g, want %g", got, wantErrors)
	}
}

func TestNameLockRowsGauge(t *testing.T) {
	t.Parallel()
	reg := metrics.NewRegistry()
	metrics.RegisterNameLockRows(reg, func(ctx context.Context) (int64, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("read has no deadline")
		}
		return 3, nil
	}, testNow)
	nameLockSample(t, reg, 3, 0)
}

func TestNameLockRowsReadsOncePerTTL(t *testing.T) {
	t.Parallel()
	reg := metrics.NewRegistry()
	now := testNow()
	reads := 0
	metrics.RegisterNameLockRows(reg, func(context.Context) (int64, error) {
		reads++
		now = now.Add(3 * time.Second)
		if reads == 1 {
			return 3, nil
		}
		return 1, nil
	}, func() time.Time { return now })
	nameLockSample(t, reg, 3, 0)
	now = now.Add(2*time.Second - time.Nanosecond)
	nameLockSample(t, reg, 3, 0)
	now = now.Add(time.Nanosecond)
	nameLockSample(t, reg, 1, 0)
	if reads != 2 {
		t.Errorf("reads = %d, want 2", reads)
	}
}

func TestNameLockRowsReadError(t *testing.T) {
	t.Parallel()
	reg := metrics.NewRegistry()
	metrics.RegisterNameLockRows(reg, func(context.Context) (int64, error) { return 3, readFailureError{} }, testNow)
	nameLockSample(t, reg, 0, 1)
	nameLockSample(t, reg, 0, 1)
}
