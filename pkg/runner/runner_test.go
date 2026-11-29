package runner_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/client"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// pool returns a valid pool of the namespace acme for purpose.
func pool(purpose runner.Purpose) runner.Pool {
	return runner.Pool{
		ID: "rp-1", Namespace: "acme", Name: "prod", Purpose: purpose, Lease: 0, Concurrency: 0,
		Isolation: nil, GitCredentials: runner.GitCredentials{Mode: "", Helper: ""},
		CreatedAt: time.Time{}, UpdatedAt: time.Time{},
	}
}

func TestPoolValidate(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		change func(p *runner.Pool)
		ok     bool
	}{
		{"valid", func(*runner.Pool) {}, true},
		{"sweeps", func(p *runner.Pool) { p.Purpose = runner.PurposeSweeps }, true},
		{"empty name", func(p *runner.Pool) { p.Name = "" }, false},
		{"upper case name", func(p *runner.Pool) { p.Name = "Prod" }, false},
		{"name ends with dash", func(p *runner.Pool) { p.Name = "prod-" }, false},
		{"unknown purpose", func(p *runner.Pool) { p.Purpose = "scans" }, false},
		{"lease below minimum", func(p *runner.Pool) { p.Lease = 10 * time.Second }, false},
		{"lease at minimum", func(p *runner.Pool) { p.Lease = runner.MinLease }, true},
		{"lease above maximum", func(p *runner.Pool) { p.Lease = runner.MaxLease + time.Second }, false},
		{"negative concurrency", func(p *runner.Pool) { p.Concurrency = -1 }, false},
		{"concurrency at maximum", func(p *runner.Pool) { p.Concurrency = runner.MaxConcurrency }, true},
		{"concurrency above maximum", func(p *runner.Pool) { p.Concurrency = runner.MaxConcurrency + 1 }, false},
		{"unknown isolation", func(p *runner.Pool) { p.Isolation = []runner.Isolation{"vm"} }, false},
		{
			"process isolation listed",
			func(p *runner.Pool) { p.Isolation = []runner.Isolation{runner.IsolationProcess} },
			true,
		},
		{"forge git credentials", func(p *runner.Pool) { p.GitCredentials.Mode = runner.GitCredentialsForge }, true},
		{"custom helper bare", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: "git-credential-vault"}
		}, true},
		{"custom helper absolute", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: "/usr/bin/helper"}
		}, true},
		{"custom helper shell form", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: "!f() { echo; }; f"}
		}, false},
		{"custom helper with a newline", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{
				Mode:   runner.GitCredentialsCustom,
				Helper: "git-credential-x\n[core]\nsshCommand=evil",
			}
		}, false},
		{"custom helper absolute with a carriage return", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: "/usr/bin/helper\r"}
		}, false},
		{"custom helper with NUL", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: "git-credential-x\x00"}
		}, false},
		{"custom helper with DEL", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: "git-credential-x\x7f"}
		}, false},
		{"custom helper absolute with ESC", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: "/usr/bin/a\x1bb"}
		}, false},
		{"custom helper relative", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: "bin/helper"}
		}, false},
		{"custom helper not clean", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: "/usr/../bin/helper"}
		}, false},
		{"custom helper empty", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: ""}
		}, false},
		{
			"helper without custom mode",
			func(p *runner.Pool) { p.GitCredentials.Helper = "git-credential-vault" },
			false,
		},
		{"unknown git mode", func(p *runner.Pool) { p.GitCredentials.Mode = "ssh" }, false},
		{"custom helper with a quote", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: `/usr/bin/x"y`}
		}, false},
		{"custom helper with a backslash", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: `/usr/bin/x\y`}
		}, false},
		{"custom helper with a comment", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: "/usr/bin/x#y"}
		}, false},
		{"custom helper bare with a semicolon", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: "git-credential-x;y"}
		}, false},
		{"custom helper with a non-ASCII letter", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: "/usr/bin/hélper"}
		}, false},
		{"custom helper with dots and underscores", func(p *runner.Pool) {
			p.GitCredentials = runner.GitCredentials{Mode: runner.GitCredentialsCustom, Helper: "/opt/v_1.2/helper"}
		}, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := pool(runner.PurposeJobs)
			tc.change(&p)

			err := p.Validate()
			if tc.ok != (err == nil) {
				t.Fatalf("Validate = %v, want ok %v", err, tc.ok)
			}

			if err != nil && !errors.Is(err, runner.ErrInvalid) {
				t.Fatalf("Validate = %v, want ErrInvalid", err)
			}
		})
	}
}

// TestGitCredentialsNameTheHelperRule proves that each refused helper
// setting wraps ErrInvalidHelper, whose text names the field and the rule.
func TestGitCredentialsNameTheHelperRule(t *testing.T) {
	t.Parallel()

	for _, g := range []runner.GitCredentials{
		{Mode: runner.GitCredentialsCustom, Helper: "/usr/bin/x#y"},
		{Mode: runner.GitCredentialsCustom, Helper: "git-credential-x\n[core]"},
		{Mode: runner.GitCredentialsCustom, Helper: "bin/helper"},
		{Mode: runner.GitCredentialsCustom, Helper: ""},
		{Mode: runner.GitCredentialsNone, Helper: "git-credential-vault"},
	} {
		if err := g.Validate(); !errors.Is(err, runner.ErrInvalidHelper) {
			t.Errorf("Validate(%+v) = %v, want ErrInvalidHelper", g, err)
		}
	}

	if err := (runner.GitCredentials{Mode: "ssh", Helper: ""}).Validate(); errors.Is(err, runner.ErrInvalidHelper) {
		t.Errorf("Validate of an unknown mode = %v, want an error that names no helper", err)
	}

	if !strings.Contains(runner.ErrInvalidHelper.Error(), "gitCredentials.helper") {
		t.Errorf("ErrInvalidHelper = %q, want the name of the field", runner.ErrInvalidHelper)
	}
}

func TestCheckUpdatePurposeNeverChanges(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		change func(p *runner.Pool)
		want   error
	}{
		{"lease", func(p *runner.Pool) { p.Lease = 2 * time.Minute }, nil},
		{"purpose", func(p *runner.Pool) { p.Purpose = runner.PurposeSweeps }, runner.ErrImmutable},
		{"namespace", func(p *runner.Pool) { p.Namespace = "other" }, runner.ErrImmutable},
		{"id", func(p *runner.Pool) { p.ID = "rp-2" }, runner.ErrImmutable},
		{"bad name", func(p *runner.Pool) { p.Name = "" }, runner.ErrInvalid},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			old := pool(runner.PurposeJobs)
			next := pool(runner.PurposeJobs)
			tc.change(&next)

			err := runner.CheckUpdate(&old, &next)
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("CheckUpdate = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestClaimKindsFollowThePurpose(t *testing.T) {
	t.Parallel()

	cases := []struct {
		purpose runner.Purpose
		want    durable.Kind
	}{
		{runner.PurposeJobs, "job.runner.rp-1"},
		{runner.PurposeSweeps, "unmanaged.sweep.rp-1"},
	}

	for _, tc := range cases {
		p := pool(tc.purpose)

		kinds, err := runner.ClaimKinds(&p)
		if err != nil || len(kinds) != 1 || kinds[0] != tc.want {
			t.Errorf("ClaimKinds(%s) = %v, %v, want [%s]", tc.purpose, kinds, err, tc.want)
		}
	}

	p := pool("other")
	if _, err := runner.ClaimKinds(&p); !errors.Is(err, runner.ErrInvalid) {
		t.Errorf("ClaimKinds(other) = %v, want ErrInvalid", err)
	}

	if got := job.RunnerKind("rp-1"); got != "job.runner.rp-1" {
		t.Errorf("job.RunnerKind = %s", got)
	}
}

func TestCheckJobPool(t *testing.T) {
	t.Parallel()

	jobs := pool(runner.PurposeJobs)
	sweeps := pool(runner.PurposeSweeps)

	cases := []struct {
		name string
		pool *runner.Pool
		ns   string
		want error
	}{
		{"same namespace, jobs", &jobs, "acme", nil},
		{"other namespace", &jobs, "other", runner.ErrInvalid},
		{"sweep pool", &sweeps, "acme", runner.ErrPurpose},
	}

	for _, tc := range cases {
		err := runner.CheckJobPool(tc.pool, namespaceName(tc.ns))
		if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("%s: CheckJobPool = %v, want %v", tc.name, err, tc.want)
		}
	}

	if !sweeps.ReadOnly() || jobs.ReadOnly() {
		t.Error("only a pool for sweeps is read-only")
	}
}

func TestPoolDefaultsAndIsolation(t *testing.T) {
	t.Parallel()

	p := pool(runner.PurposeJobs)
	if p.EffectiveLease() != runner.DefaultLease || p.EffectiveConcurrency() != runner.DefaultConcurrency {
		t.Fatalf("defaults: lease %v, concurrency %d", p.EffectiveLease(), p.EffectiveConcurrency())
	}

	if runner.RenewEvery(runner.DefaultLease) != 30*time.Second {
		t.Fatalf("RenewEvery(%v) = %v, want 30s", runner.DefaultLease, runner.RenewEvery(runner.DefaultLease))
	}

	cases := []struct {
		allowed []runner.Isolation
		kind    runner.Isolation
		want    bool
	}{
		{nil, runner.IsolationKubernetes, true},
		{nil, runner.IsolationFirecracker, true},
		{nil, runner.IsolationGVisor, true},
		{nil, runner.IsolationProcess, false},
		{nil, "vm", false},
		{[]runner.Isolation{runner.IsolationProcess}, runner.IsolationProcess, true},
		{[]runner.Isolation{runner.IsolationFirecracker}, runner.IsolationGVisor, false},
	}

	for _, tc := range cases {
		p.Isolation = tc.allowed
		if got := p.Allows(tc.kind); got != tc.want {
			t.Errorf("Allows(%s) with %v = %v, want %v", tc.kind, tc.allowed, got, tc.want)
		}
	}
}

func TestIsolationFitsAndHandoff(t *testing.T) {
	t.Parallel()

	cases := []struct {
		iso     runner.Isolation
		kind    runner.Kind
		fits    bool
		handoff runner.Handoff
	}{
		{runner.IsolationKubernetes, runner.KindKubernetes, true, runner.HandoffKubernetes},
		{runner.IsolationKubernetes, runner.KindMachine, false, runner.HandoffKubernetes},
		{runner.IsolationFirecracker, runner.KindMachine, true, runner.HandoffVsock},
		{runner.IsolationGVisor, runner.KindMachine, true, runner.HandoffStdin},
		{runner.IsolationGVisor, runner.KindKubernetes, false, runner.HandoffStdin},
		{runner.IsolationProcess, runner.KindMachine, true, runner.HandoffPipe},
	}

	for _, tc := range cases {
		if got := tc.iso.Fits(tc.kind); got != tc.fits {
			t.Errorf("%s.Fits(%s) = %v, want %v", tc.iso, tc.kind, got, tc.fits)
		}

		h, err := runner.HandoffFor(tc.iso)
		if err != nil || h != tc.handoff {
			t.Errorf("HandoffFor(%s) = %s, %v, want %s", tc.iso, h, err, tc.handoff)
		}
	}

	if _, err := runner.HandoffFor("vm"); !errors.Is(err, runner.ErrInvalid) {
		t.Errorf("HandoffFor(vm) = %v, want ErrInvalid", err)
	}
}

func TestRunnerStatus(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name   string
		change func(r *runner.Runner)
		want   runner.Status
	}{
		{"online", func(*runner.Runner) {}, runner.StatusOnline},
		{
			"offline",
			func(r *runner.Runner) { r.LastSeenAt = now.Add(-runner.OfflineAfter - time.Second) },
			runner.StatusOffline,
		},
		{"draining", func(r *runner.Runner) { r.Draining = true }, runner.StatusDraining},
		{"key expired wins over draining", func(r *runner.Runner) {
			r.Draining = true
			r.Key.CreatedAt = now.Add(-runner.MaxKeyAge - time.Second)
		}, runner.StatusMustRejoin},
		{"retired wins", func(r *runner.Runner) {
			r.RetiredAt = now
			r.Key.CreatedAt = now.Add(-runner.MaxKeyAge - time.Second)
		}, runner.StatusRetired},
	}

	for _, tc := range cases {
		r := member(now)
		tc.change(&r)

		if got := r.StatusAt(now); got != tc.want {
			t.Errorf("%s: StatusAt = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestCanRejoin(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name   string
		change func(r *runner.Runner)
		want   bool
	}{
		{"online", func(*runner.Runner) {}, false},
		{"draining and online", func(r *runner.Runner) { r.Draining = true }, false},
		{"offline", func(r *runner.Runner) { r.LastSeenAt = now.Add(-runner.OfflineAfter - time.Second) }, true},
		{"must rejoin", func(r *runner.Runner) { r.Key.CreatedAt = now.Add(-runner.MaxKeyAge - time.Second) }, true},
		{"retired", func(r *runner.Runner) {
			r.RetiredAt = now
			r.LastSeenAt = now.Add(-time.Hour)
		}, false},
	}

	for _, tc := range cases {
		r := member(now)
		tc.change(&r)

		if got := r.CanRejoin(now); got != tc.want {
			t.Errorf("%s: CanRejoin = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestJoinRequestValidate(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		change func(r *runner.JoinRequest)
		ok     bool
	}{
		{"valid", func(*runner.JoinRequest) {}, true},
		{"no token", func(r *runner.JoinRequest) { r.Token = "" }, false},
		{"bad name", func(r *runner.JoinRequest) { r.Name = "A_B" }, false},
		{"unknown kind", func(r *runner.JoinRequest) { r.Kind = "vm" }, false},
		{"isolation of the other kind", func(r *runner.JoinRequest) { r.Isolation = runner.IsolationGVisor }, false},
		{"short key", func(r *runner.JoinRequest) { r.Key.Public = []byte{1, 2, 3} }, false},
		{"too many labels", func(r *runner.JoinRequest) {
			r.Labels = make(map[string]string, runner.MaxLabels+1)
			for i := range runner.MaxLabels + 1 {
				r.Labels[string(rune('a'+i%26))+string(rune('a'+i/26))] = "x"
			}
		}, false},
	}

	for _, tc := range cases {
		req := joinRequest(t)
		tc.change(&req)

		err := req.Validate()
		if tc.ok != (err == nil) || (err != nil && !errors.Is(err, runner.ErrInvalid)) {
			t.Errorf("%s: Validate = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}

// TestPoolValidateGivesFieldErrors shows that each refusal of Validate is a
// FieldError that names its field, wraps ErrInvalid, and holds no part of the
// value that the caller sent.
func TestPoolValidateGivesFieldErrors(t *testing.T) {
	t.Parallel()

	const marker = "ZZ-marker"

	tests := []struct {
		name  string
		field string
		edit  func(*runner.Pool)
	}{
		{"name", "name", func(p *runner.Pool) { p.Name = marker + "\r\n\x00" + strings.Repeat("a", 10<<10) }},
		{"name empty", "name", func(p *runner.Pool) { p.Name = "" }},
		{"purpose", "purpose", func(p *runner.Pool) { p.Purpose = marker + "\r\n" }},
		{"purpose missing", "purpose", func(p *runner.Pool) { p.Purpose = "" }},
		{"lease low", "lease", func(p *runner.Pool) { p.Lease = time.Second }},
		{"lease negative", "lease", func(p *runner.Pool) { p.Lease = time.Duration(math.MinInt64) }},
		{"lease huge", "lease", func(p *runner.Pool) { p.Lease = time.Duration(math.MaxInt64) }},
		{"concurrency negative", "concurrency", func(p *runner.Pool) { p.Concurrency = math.MinInt }},
		{"concurrency huge", "concurrency", func(p *runner.Pool) { p.Concurrency = math.MaxInt }},
		{"isolation", "isolation", func(p *runner.Pool) { p.Isolation = []runner.Isolation{marker + "\x00"} }},
		{"git credential mode", "gitCredentials.mode", func(p *runner.Pool) {
			p.GitCredentials.Mode = marker + "\u202e"
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := pool(runner.PurposeJobs)
			tc.edit(&p)

			err := p.Validate()
			if !errors.Is(err, runner.ErrInvalid) {
				t.Fatalf("Validate = %v, want ErrInvalid", err)
			}

			fe, ok := errors.AsType[*runner.FieldError](err)
			if !ok || fe.Field() != tc.field {
				t.Fatalf("Validate = %v, want a FieldError for %q", err, tc.field)
			}

			checkNoInputInError(t, err.Error()+fe.Sentence())
		})
	}
}

const claimsPath = "/runner/v1/workspaces/ws-1/claims"

// claimServer is a fake server for the tests of a job that registers a claim.
// It gives one phase on the first poll and blocks the next polls until the
// test ends. With refuse set, it answers each claim registration with 409 and
// the code claim-overlap, and counts each call after that answer as a late
// call. Without refuse, it accepts the claim with 201.
type claimServer struct {
	mu        sync.Mutex
	refuse    bool
	refused   bool
	polls     int
	registers int
	late      int
}

// Do implements client.Transport.
func (s *claimServer) Do(ctx context.Context, req *session.Request) (*client.Answer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.refused && (req.Path == protocol.PathPoll || req.Path == claimsPath) {
		s.late++
	}

	switch req.Path {
	case protocol.PathPoll:
		s.polls++

		if s.polls == 1 {
			work, err := json.Marshal(protocol.Work{
				Operation: "op-1", Token: 1, ExpiresAt: time.Unix(4_102_444_800, 0),
				Lease: protocol.FromStd(runner.DefaultLease), Job: "job-c", Phase: 1,
				Image: "", ServiceAccount: "", Sweep: "", Deadline: 0, Grace: 0,
			})
			if err != nil {
				return nil, fmt.Errorf("encode the work: %w", err)
			}

			return &client.Answer{Status: http.StatusOK, RetryAfter: 0, Body: io.NopCloser(bytes.NewReader(work))}, nil
		}

		// Hold the poll until the test ends: a poll after the refusal is
		// counted as late and the test fails on it.
		<-ctx.Done()

		return nil, fmt.Errorf("poll: %w", ctx.Err())
	case claimsPath:
		s.registers++

		if !s.refuse {
			return &client.Answer{Status: http.StatusCreated, RetryAfter: 0, Body: nil}, nil
		}

		s.refused = true

		body, err := json.Marshal(protocol.Error{
			Code: protocol.ErrorClaimOverlap, Supported: "",
			Message: "claim cl-1 overlaps aws_instance.web",
		})
		if err != nil {
			return nil, fmt.Errorf("encode the refusal: %w", err)
		}

		return &client.Answer{
			Status: http.StatusConflict, RetryAfter: 0, Body: io.NopCloser(bytes.NewReader(body)),
		}, nil
	default:
		return &client.Answer{Status: http.StatusNoContent, RetryAfter: 0, Body: nil}, nil
	}
}

// counts returns the registrations and the calls after the refusal.
func (s *claimServer) counts() serverCounts {
	s.mu.Lock()
	defer s.mu.Unlock()

	return serverCounts{registers: s.registers, late: s.late}
}

// serverCounts are the counts of a claimServer.
type serverCounts struct {
	registers int
	late      int
}

// TestRunnerJobBlockedOnRefusal proves that a job whose claim registration the
// server refuses with claim-overlap stops at once, calls no provider step, and
// reports the refusal as a claim refusal that is neither a lost claim nor an
// error that the runner retries.
func TestRunnerJobBlockedOnRefusal(t *testing.T) {
	t.Parallel()

	run := runClaimJob(t, true)

	// The loop ends on its own after the refusal. Its timeout is only the
	// bound of a failure: a loop that polls again waits for it.
	if !errors.Is(run.err, client.ErrClaimRefused) {
		t.Fatalf("Run = %v, want client.ErrClaimRefused: the loop must stop on the refusal", run.err)
	}

	if run.applies != 0 {
		t.Errorf("provider apply calls = %d, want 0", run.applies)
	}

	if run.refusal == nil {
		t.Fatal("the job never registered its claim")
	}

	if !errors.Is(run.refusal, client.ErrClaimRefused) {
		t.Errorf("refusal = %v, want client.ErrClaimRefused", run.refusal)
	}

	if errors.Is(run.refusal, client.ErrClaimLost) || errors.Is(run.refusal, client.ErrRefused) {
		t.Errorf("refusal = %v, want a claim refusal that is not a lost claim or a generic refusal", run.refusal)
	}

	if run.registers != 1 {
		t.Errorf("claim registrations = %d, want 1: a refusal is not retried", run.registers)
	}

	if run.late != 0 {
		t.Errorf("calls after the refusal = %d, want 0: the runner must not poll or register again", run.late)
	}
}

// TestRunnerJobAppliesWithAcceptedClaim proves that the apply counter of
// TestRunnerJobBlockedOnRefusal counts: a job whose claim the server accepts
// reaches the provider apply step one time.
func TestRunnerJobAppliesWithAcceptedClaim(t *testing.T) {
	t.Parallel()

	run := runClaimJob(t, false)

	if run.err != nil {
		t.Fatalf("Run = %v, want nil", run.err)
	}

	if run.applies != 1 {
		t.Errorf("provider apply calls = %d, want 1", run.applies)
	}

	if run.refusal != nil {
		t.Errorf("refusal = %v, want nil", run.refusal)
	}
}

// claimJobRun is the result of runClaimJob.
type claimJobRun struct {
	err       error
	refusal   error
	applies   int
	registers int
	late      int
}

// runClaimJob runs a loop with a handler that registers a claim and, when the
// server accepts it, runs the provider apply step. It ends the run after the
// apply when the server accepts the claim. After a refusal the loop must end
// by itself.
func runClaimJob(t *testing.T, refuse bool) claimJobRun {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	srv := &claimServer{mu: sync.Mutex{}, refuse: refuse, refused: false, polls: 0, registers: 0, late: 0}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("make the runner key: %v", err)
	}

	loop, err := client.New(client.Config{
		Server: "https://dustpan.example", Transport: srv, RunnerID: "rn-1", Key: key, Release: "0.1.0",
		Lease: runner.DefaultLease, Wait: time.Second, Ticker: nil, Now: nil, Random: nil,
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("make the loop: %v", err)
	}

	var (
		applies   atomic.Int32
		refusedBy atomic.Pointer[error]
	)

	handle := func(hctx context.Context, w protocol.Work) error {
		answer, err := srv.Do(hctx, &session.Request{
			Method: http.MethodPost, Path: claimsPath, Body: nil, Header: nil,
		})
		if err != nil {
			return fmt.Errorf("register the claim of %s: %w", w.Job, err)
		}

		if answer.Status >= http.StatusBadRequest {
			var body protocol.Error
			if err := json.NewDecoder(answer.Body).Decode(&body); err != nil {
				return fmt.Errorf("decode the refusal of %s: %w", w.Job, err)
			}

			refusal := &client.Error{Status: answer.Status, Code: body.Code, Message: body.Message, RetryAfter: 0}
			refusedBy.Store(&[]error{refusal}[0])

			return refusal
		}

		// The provider apply step: the flow of the job reaches it only with an
		// accepted claim.
		applies.Add(1)
		cancel()

		return nil
	}

	runErr := loop.Run(ctx, handle)

	counts := srv.counts()
	out := claimJobRun{
		err: runErr, refusal: nil, applies: int(applies.Load()), registers: counts.registers, late: counts.late,
	}

	if refusal := refusedBy.Load(); refusal != nil {
		out.refusal = *refusal
	}

	return out
}

// checkNoInputInError fails when text holds a part of a hostile input.
func checkNoInputInError(t *testing.T, text string) {
	t.Helper()

	for _, bad := range []string{"ZZ-marker", "\r", "\n", "\x00", "\u202e", "9223372036854775807"} {
		if strings.Contains(text, bad) {
			t.Errorf("the error holds %q of the input: %q", bad, text)
		}
	}
}
