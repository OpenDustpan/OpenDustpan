package agent_test

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
)

func TestProbeIdentityRefusals(t *testing.T) {
	t.Parallel()
	spec, err := agent.ParseConnectionSpec([]byte(
		`{"version":1,"format":"chat-completions","baseURL":"https://model.example.com","model":"canary",` +
			`"auth":{"none":true},"outputTokens":{"field":"max_tokens","max":8192},` +
			`"tools":{"choice":"auto","parallel":"omit"}}`,
	))
	if err != nil {
		t.Fatal("parse document")
	}
	pending := func(id agent.ProbeRef, version int64) *agent.PendingDocument {
		return &agent.PendingDocument{Probe: id, Spec: spec, Version: version}
	}
	cases := map[string]struct {
		in   agent.ProbeInput
		want error
	}{
		"inline negative version":  {agent.ProbeInput{Pending: nil, IfMatch: -1}, agent.ErrInvalid},
		"inline with a version":    {agent.ProbeInput{Pending: nil, IfMatch: 1}, agent.ErrInvalid},
		"pending negative version": {agent.ProbeInput{Pending: pending("probe-A", 1), IfMatch: -1}, agent.ErrInvalid},
		"pending invalid ID":       {agent.ProbeInput{Pending: pending("canary/bad", 1), IfMatch: 0}, agent.ErrInvalid},
		"pending other version":    {agent.ProbeInput{Pending: pending("probe-A", 2), IfMatch: 0}, agent.ErrProbeStale},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			id, hash, gotErr := tc.in.ProbeIdentity()
			if id != "" || hash != "" || !errors.Is(gotErr, tc.want) {
				t.Fatalf("ProbeIdentity = %q, %q, %v; want %v", id, hash, gotErr, tc.want)
			}
		})
	}
}

func TestCheckProbeStarts(t *testing.T) {
	t.Parallel()
	const now = int64(1700000000000)
	six := []int64{now, now - 1, now - 2, now - 3, now - 4, now - 5000}
	cases := map[string]struct {
		now    int64
		starts []int64
		want   error
		retry  time.Duration
	}{
		"no clock":            {0, nil, agent.ErrProbeStore, 0},
		"start in the future": {now, []int64{now + 1}, agent.ErrProbeStore, 0},
		"five starts":         {now, six[:5], nil, 0},
		"six starts":          {now, six, agent.ErrProbeRateLimited, 55 * time.Second},
		"seven starts": {
			now,
			append([]int64{now}, six...),
			agent.ErrProbeRateLimited,
			time.Minute - 4*time.Millisecond,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := agent.CheckProbeStarts(tc.now, tc.starts)
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("CheckProbeStarts = %v, want %v", err, tc.want)
			}
			var limit *agent.ProbeRateLimitError
			if errors.As(err, &limit) && limit.RetryAfter != tc.retry {
				t.Fatalf("RetryAfter = %v, want %v", limit.RetryAfter, tc.retry)
			}
		})
	}
}

func TestProbeUsageCalls(t *testing.T) {
	t.Parallel()
	for name, calls := range map[agent.CheckName]int64{
		"reach": 0, "auth": 1, "tools": 2, "tool-result": 1, "transport": 0, "usage": 0, "reasoning": 1, "cache": 2,
	} {
		for attempt := int64(1); attempt <= calls+1; attempt++ {
			r := agent.ProbeUsage{
				Probe:             "probe-A",
				Check:             name,
				Attempt:           attempt,
				Model:             "model",
				ProviderRequestID: "",
				Usage: agent.Usage{
					InputTokens:      0,
					OutputTokens:     0,
					CacheReadTokens:  0,
					CacheWriteTokens: 0,
				},
				At: time.Unix(1, 0),
			}
			var want error
			if attempt > calls {
				want = agent.ErrInvalid
			}
			if !errors.Is(r.Validate(), want) {
				t.Errorf("%s attempt %d", name, attempt)
			}
		}
	}
}

// TestProbeUsageHostileFields sends each bad field directly to the check of the
// record, without the store and its column checks.
func TestProbeUsageHostileFields(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*agent.ProbeUsage){
		"zero time":     func(r *agent.ProbeUsage) { r.At = time.Time{} },
		"epoch":         func(r *agent.ProbeUsage) { r.At = time.UnixMilli(0) },
		"wrapped time":  func(r *agent.ProbeUsage) { r.At = time.Unix(22<<54, 0) },
		"far time":      func(r *agent.ProbeUsage) { r.At = time.UnixMilli(math.MaxInt64) },
		"year 10000":    func(r *agent.ProbeUsage) { r.At = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) },
		"probe":         func(r *agent.ProbeUsage) { r.Probe = "../canary" },
		"empty model":   func(r *agent.ProbeUsage) { r.Model = "" },
		"blank model":   func(r *agent.ProbeUsage) { r.Model = "  " },
		"hidden model":  func(r *agent.ProbeUsage) { r.Model = "a\u200bb" },
		"invalid UTF-8": func(r *agent.ProbeUsage) { r.Model = "a\xff" },
		"long model":    func(r *agent.ProbeUsage) { r.Model = strings.Repeat("x", 1025) },
		"negative":      func(r *agent.ProbeUsage) { r.Usage.OutputTokens = -1 },
		"input limit":   func(r *agent.ProbeUsage) { r.Usage.InputTokens = math.MaxInt64/28 + 1 },
		"output limit":  func(r *agent.ProbeUsage) { r.Usage.OutputTokens = math.MaxInt64/28 + 1 },
		"read limit":    func(r *agent.ProbeUsage) { r.Usage.CacheReadTokens = math.MaxInt64/28 + 1 },
		"write limit":   func(r *agent.ProbeUsage) { r.Usage.CacheWriteTokens = math.MaxInt64/28 + 1 },
		"year in UTC": func(r *agent.ProbeUsage) {
			r.At = time.Date(9999, 12, 31, 23, 30, 0, 0, time.FixedZone("west", -3600))
		},
		"request ID": func(r *agent.ProbeUsage) { r.ProviderRequestID = "a\n" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := agent.ProbeUsage{
				Probe: "probe-A", Check: "auth", Attempt: 1, Model: "model", ProviderRequestID: "",
				Usage: agent.Usage{InputTokens: 0, OutputTokens: 0, CacheReadTokens: 0, CacheWriteTokens: 0},
				At:    time.Unix(1, 0),
			}
			if err := r.Validate(); err != nil {
				t.Fatalf("a valid record = %v, want nil", err)
			}
			change(&r)
			if err := r.Validate(); !errors.Is(err, agent.ErrInvalid) {
				t.Fatalf("Validate = %v, want ErrInvalid", err)
			}
		})
	}
}

// TestProbeUsageLimits proves that each limit accepts its last value.
func TestProbeUsageLimits(t *testing.T) {
	t.Parallel()
	const most = math.MaxInt64 / 28
	r := agent.ProbeUsage{
		Probe:             "probe-A",
		Check:             "cache",
		Attempt:           2,
		Model:             strings.Repeat("x", 1024),
		ProviderRequestID: strings.Repeat("a", 128),
		Usage: agent.Usage{
			InputTokens:      most,
			OutputTokens:     most,
			CacheReadTokens:  most,
			CacheWriteTokens: most,
		},
		At: time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
	}
	if err := r.Validate(); err != nil {
		t.Fatalf("Validate at each upper limit = %v, want nil", err)
	}
	r.At = time.UnixMilli(1)
	if err := r.Validate(); err != nil {
		t.Fatalf("Validate at the first millisecond = %v, want nil", err)
	}
}
