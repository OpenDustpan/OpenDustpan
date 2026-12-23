package job_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestNewExecution sends evidence that no start makes. Each refused row has one part that
// is not valid.
func TestNewExecution(t *testing.T) {
	t.Parallel()

	digest := "sha256:" + strings.Repeat("0a", 32)
	profile, none := job.ProfileOrigin("prf-1", 2, digest), job.DefaultOrigin()
	hour := map[job.PhaseKind]time.Duration{job.PhaseApply: time.Hour}
	limit := func(p job.PhaseKind, d time.Duration) map[job.PhaseKind]time.Duration {
		return map[job.PhaseKind]time.Duration{p: d}
	}
	defaultWithID := none
	defaultWithID.ProfileID = "prf-1"
	unknown := none
	unknown.Source = "file"

	var zero job.Origin

	for name, tt := range map[string]struct {
		steps    job.Origin
		timeouts map[job.PhaseKind]time.Duration
		origin   job.Origin
		valid    bool
	}{
		"defaults":                 {none, nil, none, true},
		"all from a profile":       {profile, hour, profile, true},
		"steps only":               {profile, nil, none, true},
		"limits only":              {none, hour, profile, true},
		"smallest limit":           {none, limit(job.PhasePlan, time.Minute), profile, true},
		"largest limit":            {none, limit(job.PhasePlan, 24*time.Hour), profile, true},
		"limit too small":          {none, limit(job.PhasePlan, time.Minute-1), profile, false},
		"limit too large":          {none, limit(job.PhasePlan, 24*time.Hour+1), profile, false},
		"limit of another phase":   {none, limit(job.PhaseDeliver, time.Hour), profile, false},
		"limits with no origin":    {none, hour, none, false},
		"origin with no limits":    {none, nil, profile, false},
		"zero origin":              {zero, nil, none, false},
		"unknown source":           {unknown, nil, none, false},
		"default with a profile":   {defaultWithID, nil, none, false},
		"long profile ID":          {job.ProfileOrigin("prf-"+strings.Repeat("a", 61), 2, digest), nil, none, false},
		"no profile ID":            {job.ProfileOrigin("", 2, digest), nil, none, false},
		"profile ID with a line":   {job.ProfileOrigin("prf-1\nx", 2, digest), nil, none, false},
		"revision zero":            {job.ProfileOrigin("prf-1", 0, digest), nil, none, false},
		"no digest":                {job.ProfileOrigin("prf-1", 2, ""), nil, none, false},
		"digest with a line after": {job.ProfileOrigin("prf-1", 2, digest+"\n"), nil, none, false},
	} {
		if _, err := job.NewExecution(tt.steps, tt.timeouts, tt.origin); (err == nil) != tt.valid ||
			err != nil && !errors.Is(err, job.ErrInvalid) {
			t.Errorf("%s: err = %v, want valid %v", name, err, tt.valid)
		}
	}
}

// TestExecutionIsFixed checks that a caller cannot change the evidence of a job.
func TestExecutionIsFixed(t *testing.T) {
	t.Parallel()

	timeouts := map[job.PhaseKind]time.Duration{job.PhasePlan: time.Hour}

	e, err := job.NewExecution(job.DefaultOrigin(), timeouts,
		job.ProfileOrigin("prf-1", 1, "sha256:"+strings.Repeat("0a", 32)))
	if err != nil {
		t.Fatal(err)
	}

	timeouts[job.PhasePlan] = time.Minute
	e.Timeouts()[job.PhasePlan] = time.Minute

	if got := e.Timeout(job.PhasePlan); got != time.Hour {
		t.Errorf("limit = %v, want 1h0m0s", got)
	}

	if got := e.Timeout(job.PhaseApply); got != 0 {
		t.Errorf("limit of the apply phase = %v, want none", got)
	}
}

// TestZeroExecutionIsTheDefault checks the evidence of a job that an older server stored.
func TestZeroExecutionIsTheDefault(t *testing.T) {
	t.Parallel()

	var s job.Spec

	e := s.Execution()
	if e.StepsOrigin() != job.DefaultOrigin() || e.TimeoutsOrigin() != job.DefaultOrigin() || len(e.Timeouts()) != 0 {
		t.Errorf("execution = %+v, want the defaults of the tool", e)
	}
}

// TestWithExecutionReplaces gives a spec the zero evidence after a block. The spec keeps
// nothing of the block.
func TestWithExecutionReplaces(t *testing.T) {
	t.Parallel()

	origin := job.ProfileOrigin("prf-1", 1, "sha256:"+strings.Repeat("ab", 32))

	e, err := job.NewExecution(origin, map[job.PhaseKind]time.Duration{job.PhasePlan: time.Hour}, origin)
	if err != nil {
		t.Fatal(err)
	}

	var s job.Spec

	s = s.WithExecution(e)
	s = s.WithExecution(job.Execution{})

	x := s.Execution()
	if x.StepsOrigin() != job.DefaultOrigin() || len(x.Timeouts()) != 0 {
		t.Errorf("evidence = %+v, want the defaults", x)
	}
}
