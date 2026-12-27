package runnersvc_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/runnersvc"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
)

var errRead = errors.New("the store is not there")

// members is a runnersvc.Members over one pool.
type members struct {
	runners    []runner.Runner
	errRunner  error
	errRunners error
}

func (m members) Runner(_ context.Context, id string) (runner.Runner, error) {
	for i := range m.runners {
		if m.runners[i].ID == id {
			return m.runners[i], m.errRunner
		}
	}

	return runner.Runner{}, fmt.Errorf("runner %s: %w", id, runner.ErrNotFound)
}

func (m members) Runners(_ context.Context, pool string) ([]runner.Runner, error) {
	var out []runner.Runner

	for i := range m.runners {
		if m.runners[i].Pool == pool {
			out = append(out, m.runners[i])
		}
	}

	return out, m.errRunners
}

func at() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }

// online returns an online runner of the pool pool-1 with the label zone=a.
func online(id string) runner.Runner {
	var r runner.Runner

	r.ID, r.Pool, r.LastSeenAt, r.Key.CreatedAt = id, "pool-1", at(), at()
	r.Labels = map[string]string{"zone": "a"}

	return r
}

// TestOtherRunner proves which runner counts as another runner for a refused phase.
func TestOtherRunner(t *testing.T) {
	t.Parallel()

	spec, err := new(job.Spec).WithRequiredLabels(map[string]string{"zone": "a"})
	if err != nil {
		t.Fatalf("WithRequiredLabels: %v", err)
	}

	for _, tc := range []struct {
		name   string
		change func(r *runner.Runner)
		want   bool
	}{
		{"online", func(*runner.Runner) {}, true},
		{"more labels", func(r *runner.Runner) { r.Labels["gpu"] = "yes" }, true},
		{"the same runner", func(r *runner.Runner) { r.ID = "run-1" }, false},
		{"a runner that refused before", func(r *runner.Runner) { r.ID = "run-0" }, false},
		{"another pool", func(r *runner.Runner) { r.Pool = "pool-2" }, false},
		{"offline", func(r *runner.Runner) { r.LastSeenAt = at().Add(-runner.OfflineAfter - time.Second) }, false},
		{"draining", func(r *runner.Runner) { r.Draining = true }, false},
		{"retired", func(r *runner.Runner) { r.RetiredAt = at() }, false},
		{"an expired key", func(r *runner.Runner) { r.Key.CreatedAt = at().Add(-runner.MaxKeyAge - time.Second) }, false},
		{"another value of a label", func(r *runner.Runner) { r.Labels["zone"] = "b" }, false},
		{"no labels", func(r *runner.Runner) { r.Labels = nil }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			other := online("run-2")
			tc.change(&other)

			o := runnersvc.NewOtherRunners(
				members{runners: []runner.Runner{online("run-1"), other}, errRunner: nil, errRunners: nil}, at,
			)

			got, err := o.OtherRunner(t.Context(), "run-1", []string{"run-1", "run-0"}, &spec)
			if err != nil || got != tc.want {
				t.Fatalf("OtherRunner = %t, %v; want %t", got, err, tc.want)
			}
		})
	}
}

// TestOtherRunnerIsNotTheSame proves that a runner is not another runner for itself,
// also when the caller does not name it as refused.
func TestOtherRunnerIsNotTheSame(t *testing.T) {
	t.Parallel()

	o := runnersvc.NewOtherRunners(
		members{runners: []runner.Runner{online("run-1")}, errRunner: nil, errRunners: nil}, at,
	)

	if got, err := o.OtherRunner(t.Context(), "run-1", nil, new(job.Spec)); err != nil || got {
		t.Fatalf("OtherRunner = %t, %v; want false", got, err)
	}
}

// TestOtherRunnerErrors proves that an unknown runner has no other runner, and that a
// failed read is an error.
func TestOtherRunnerErrors(t *testing.T) {
	t.Parallel()

	both := []runner.Runner{online("run-1"), online("run-2")}

	for _, tc := range []struct {
		name    string
		members members
		id      string
		want    error
	}{
		{"unknown runner", members{runners: both, errRunner: nil, errRunners: nil}, "instance-1", nil},
		{"failed read of the runner", members{runners: both, errRunner: errRead, errRunners: nil}, "run-1", errRead},
		{"failed read of the pool", members{runners: both, errRunner: nil, errRunners: errRead}, "run-1", errRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := runnersvc.NewOtherRunners(tc.members, at).
				OtherRunner(t.Context(), tc.id, []string{tc.id}, new(job.Spec))
			if got || !errors.Is(err, tc.want) {
				t.Fatalf("OtherRunner = %t, %v; want false, %v", got, err, tc.want)
			}
		})
	}
}
