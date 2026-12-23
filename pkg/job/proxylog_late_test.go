package job_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
)

// lateJob returns a job whose claim 3 of builder-1 ended its phase at end, with the
// claim.
func lateJob(end time.Time) (job.Job, job.PhaseClaim) {
	var (
		j job.Job
		l job.ProxyLog
		c job.PhaseClaim
	)

	l.Session, l.Owner, l.Token, l.EndedAt = "rps-1", "builder-1", 3, end
	j.ID, j.Phases = "job-1", make([]job.Phase, 1)
	j.Phases[0].Kind, j.Phases[0].Operation, j.Phases[0].ProxyLogs = job.PhasePlan, "op-1", []job.ProxyLog{l}
	c.Job, c.Claim.Operation, c.Claim.Owner, c.Claim.Token = "job-1", "op-1", "builder-1", 3

	return j, c
}

// TestLateProxyKeyLimits is the hostile table of the rule of late records: who writes,
// and when.
//
// Guards under test: each check of LateProxyKey and lateProxyLog.
func TestLateProxyKeyLimits(t *testing.T) {
	t.Parallel()

	end := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)

	for name, tt := range map[string]struct {
		mod  func(j *job.Job, c *job.PhaseClaim)
		now  time.Time
		want error
	}{
		"at the end":                  {nil, end, nil},
		"at the limit":                {nil, end.Add(30 * time.Second), nil},
		"one millisecond after":       {nil, end.Add(30*time.Second + time.Millisecond), job.ErrClaimLost},
		"before the end":              {nil, end.Add(-time.Millisecond), job.ErrClaimLost},
		"no time":                     {nil, time.Time{}, job.ErrClaimLost},
		"another owner":               {func(_ *job.Job, c *job.PhaseClaim) { c.Claim.Owner = "builder-2" }, end, job.ErrClaimLost},
		"another operation":           {func(_ *job.Job, c *job.PhaseClaim) { c.Claim.Operation = "op-2" }, end, job.ErrClaimLost},
		"an earlier claim":            {func(_ *job.Job, c *job.PhaseClaim) { c.Claim.Token = 2 }, end, job.ErrClaimLost},
		"a claim that does not exist": {func(_ *job.Job, c *job.PhaseClaim) { c.Claim.Token = 4 }, end, job.ErrClaimLost},
		"a phase below":               {func(_ *job.Job, c *job.PhaseClaim) { c.Phase = -1 }, end, job.ErrClaimLost},
		"a phase above":               {func(_ *job.Job, c *job.PhaseClaim) { c.Phase = 1 }, end, job.ErrClaimLost},
		"the log is open": {
			func(j *job.Job, _ *job.PhaseClaim) { j.Phases[0].ProxyLogs[0].EndedAt = time.Time{} }, end, job.ErrClaimLost,
		},
		"a later claim has a log": {
			func(j *job.Job, _ *job.PhaseClaim) {
				l := j.Phases[0].ProxyLogs[0]
				l.Token = 4
				j.Phases[0].ProxyLogs = append(j.Phases[0].ProxyLogs, l)
			},
			end, job.ErrClaimLost,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j, c := lateJob(end)
			if tt.mod != nil {
				tt.mod(&j, &c)
			}

			k, err := job.LateProxyKey(&j, &c, tt.now)
			if !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
				t.Fatalf("LateProxyKey = %v, want %v", err, tt.want)
			}

			if err == nil && (!k.LateAt.Equal(tt.now) || k.Name != job.ProxyLogStep || k.Token != 3) {
				t.Errorf("key = %+v, want the late key of the proxy log", k)
			}
		})
	}
}

// TestLateWritesTrustNoKey sends a late key with a time that LateProxyKey refuses
// directly to each later step.
//
// Guards under test: lateProxyLog in CheckLateRecords, MarkProxyLogRecord and
// CountProxyRecords.
func TestLateWritesTrustNoKey(t *testing.T) {
	t.Parallel()

	end := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)

	for name, tt := range map[string]struct {
		at time.Time
		ok bool
	}{
		"in time": {end.Add(30 * time.Second), true},
		"late":    {end.Add(31 * time.Second), false},
		"before":  {end.Add(-time.Second), false},
	} {
		j, _ := lateJob(end)
		k := job.StepKey{Phase: 0, Token: 3, Name: job.ProxyLogStep, LateAt: tt.at}

		if err := job.CheckLateRecords(&j, k, end); (err == nil) != tt.ok {
			t.Errorf("%s: CheckLateRecords = %v, want ok %v", name, err, tt.ok)
		}

		if err := job.CountProxyRecords(&j, k, proxyrecord.RecordCounts{Allowed: 1, Refused: 0}); (err == nil) != tt.ok {
			t.Errorf("%s: CountProxyRecords = %v, want ok %v", name, err, tt.ok)
		}

		if e := job.LateProxyEntry(&j, k, proxyrecord.RecordCounts{Allowed: 1, Refused: 0}, nil); (e != nil) != tt.ok {
			t.Errorf("%s: LateProxyEntry = %v, want an entry %v", name, e, tt.ok)
		}

		if _, err := job.MarkProxyLogRecord(&j, k, "rps-1", job.ProxyLogMark{Batches: 0, Missing: 0}); (err == nil) != tt.ok {
			t.Errorf("%s: MarkProxyLogRecord = %v, want ok %v", name, err, tt.ok)
		}
	}
}

// TestCheckLateRecordsTime checks the time of the newest request against the end.
func TestCheckLateRecordsTime(t *testing.T) {
	t.Parallel()

	end := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)
	j, _ := lateJob(end)
	k := job.StepKey{Phase: 0, Token: 3, Name: job.ProxyLogStep, LateAt: end.Add(time.Second)}

	for _, tt := range []struct {
		newest time.Time
		want   error
	}{
		{time.Time{}, nil},
		{end, nil},
		{end.Add(time.Nanosecond), job.ErrInvalid},
		{end.Add(time.Hour), job.ErrInvalid},
	} {
		if err := job.CheckLateRecords(&j, k, tt.newest); !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
			t.Errorf("CheckLateRecords(%s) = %v, want %v", tt.newest, err, tt.want)
		}
	}

	k.LateAt = time.Time{}
	if err := job.CheckLateRecords(&j, k, end.Add(time.Hour)); err != nil {
		t.Errorf("CheckLateRecords under the live claim = %v, want nil", err)
	}
}

// TestProxyRecordsCompleteness checks that nothing but the word of each job proxy makes
// the records complete.
func TestProxyRecordsCompleteness(t *testing.T) {
	t.Parallel()

	end := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)
	log := func(token int64, ended time.Time, m *job.ProxyLogMark) job.ProxyLog {
		var l job.ProxyLog

		l.Token, l.EndedAt, l.Mark = token, ended, m

		return l
	}
	none, some := &job.ProxyLogMark{Batches: 1, Missing: 0}, &job.ProxyLogMark{Batches: 1, Missing: 12}
	limit := end.Add(30 * time.Second)

	for name, tt := range map[string]struct {
		logs    []job.ProxyLog
		now     time.Time
		state   job.RecordsState
		missing int64
	}{
		"no job proxy":                         {nil, end, "", -1},
		"it runs":                              {[]job.ProxyLog{log(1, time.Time{}, nil)}, end, job.RecordsPending, -1},
		"it ended now":                         {[]job.ProxyLog{log(1, end, nil)}, limit, job.RecordsPending, -1},
		"it ended with no mark":                {[]job.ProxyLog{log(1, end, nil)}, limit.Add(1), job.RecordsNotComplete, -1},
		"complete":                             {[]job.ProxyLog{log(1, end, none)}, end, job.RecordsComplete, 0},
		"12 are missing":                       {[]job.ProxyLog{log(1, end, some)}, end, job.RecordsNotComplete, 12},
		"the first claim gave no mark":         {[]job.ProxyLog{log(1, end, nil), log(2, end, none)}, end, job.RecordsNotComplete, -1},
		"the first claim misses 12":            {[]job.ProxyLog{log(1, end, some), log(2, end, none)}, end, job.RecordsNotComplete, 12},
		"the first misses 12, the second runs": {[]job.ProxyLog{log(1, end, some), log(2, end, nil)}, end, job.RecordsNotComplete, -1},
	} {
		var p job.Phase

		p.ProxyLogs = tt.logs

		got := job.ProxyRecordsCompleteness(&p, tt.now)
		if got == nil {
			got = &job.RecordsCompleteness{State: "", Missing: nil}
		}

		missing := int64(-1)
		if got.Missing != nil {
			missing = *got.Missing
		}

		if got.State != tt.state || missing != tt.missing {
			t.Errorf("%s: %s with %d missing, want %s with %d", name, got.State, missing, tt.state, tt.missing)
		}
	}
}
