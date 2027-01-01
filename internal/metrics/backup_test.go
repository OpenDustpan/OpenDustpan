package metrics_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/metrics"
)

// writeRegistry returns the exposition text of reg.
func writeRegistry(t *testing.T, reg *metrics.Registry) string {
	t.Helper()

	var buf bytes.Buffer
	if err := reg.Write(&buf); err != nil {
		t.Fatalf("write registry: %v", err)
	}

	return buf.String()
}

func TestBackupMetrics(t *testing.T) {
	t.Parallel()

	last := testNow().Add(-time.Hour)

	for _, tt := range []struct {
		name       string
		last       time.Time
		err        error
		want       float64
		wantErrors float64
	}{
		{name: "no good backup", last: time.Time{}, err: nil, want: 0, wantErrors: 0},
		{name: "a good backup", last: last, err: nil, want: float64(last.Unix()), wantErrors: 0},
		{name: "a failed read", last: last, err: readFailureError{}, want: 0, wantErrors: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			reg := metrics.NewRegistry()
			metrics.RegisterBackups(reg, []string{"target"}, func(context.Context) (time.Time, error) {
				return tt.last, tt.err
			}, testNow)

			// The first scrape makes the read, so the second one shows its error.
			writeRegistry(t, reg)
			out := writeRegistry(t, reg)

			if got := gaugeValue(t, out, "dustpan_backup_last_success_timestamp_seconds"); got != tt.want {
				t.Errorf("last success = %v, want %v", got, tt.want)
			}

			if got := gaugeValue(t, out, "dustpan_backup_read_errors_total"); got != tt.wantErrors {
				t.Errorf("read errors = %v, want %v", got, tt.wantErrors)
			}
		})
	}
}

// TestBackupMetricsReadTheStoreAgain proves that the gauge follows the store and
// does not keep the first value.
func TestBackupMetricsReadTheStoreAgain(t *testing.T) {
	t.Parallel()

	now, last := testNow(), testNow().Add(-time.Hour)

	reg := metrics.NewRegistry()
	metrics.RegisterBackups(reg, nil, func(context.Context) (time.Time, error) {
		return last, nil
	}, func() time.Time { return now })

	writeRegistry(t, reg)

	last, now = testNow().Add(-time.Minute), now.Add(time.Minute)

	const name = "dustpan_backup_last_success_timestamp_seconds"
	if got := gaugeValue(t, writeRegistry(t, reg), name); got != float64(last.Unix()) {
		t.Errorf("%s = %v, want %v", name, got, last.Unix())
	}
}

func TestBackupFailuresHaveEachCauseFromTheStart(t *testing.T) {
	t.Parallel()

	reg := metrics.NewRegistry()
	failures := metrics.RegisterBackups(reg, []string{"target", "stopped"}, func(context.Context) (time.Time, error) {
		return time.Time{}, nil
	}, testNow)

	out := writeRegistry(t, reg)
	for _, want := range []string{
		`dustpan_backup_failures_total{cause="target"} 0`, `dustpan_backup_failures_total{cause="stopped"} 0`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no line %s in:\n%s", want, out)
		}
	}

	failures.Inc("stopped")

	if out := writeRegistry(t, reg); !strings.Contains(out, `dustpan_backup_failures_total{cause="stopped"} 1`) {
		t.Errorf("the failure was not counted:\n%s", out)
	}
}
