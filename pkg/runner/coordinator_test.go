package runner_test

import (
	"errors"
	"regexp"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
)

// step returns a step of the apply phase with timeout and changes.
func step(name string, timeout time.Duration, changes bool) job.Step {
	return job.Step{
		Name: name, Role: job.RoleTool, Phase: job.PhaseApply, Args: []string{"tofu", "apply"}, Env: nil, Dir: "",
		Timeout: timeout, AllowFailure: false, ChangesResources: changes, Outputs: nil,
	}
}

func TestLimitsFor(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		steps []job.Step
		want  runner.Limits
	}{
		{
			"no step", nil,
			runner.Limits{
				Deadline: runner.StartAllowance + runner.ReportTime,
				Grace:    runner.GraceOther + runner.ReportTime,
			},
		},
		{
			"default timeout, no change",
			[]job.Step{step("init", 0, false)},
			runner.Limits{
				Deadline: runner.StartAllowance + time.Hour + runner.GraceOther + runner.ReportTime,
				Grace:    runner.GraceOther + runner.ReportTime,
			},
		},
		{
			"a change",
			[]job.Step{step("init", time.Minute, false), step("apply", 2*time.Hour, true)},
			runner.Limits{
				Deadline: runner.StartAllowance + time.Minute + runner.GraceOther + 2*time.Hour + runner.GraceChanges +
					runner.ReportTime,
				Grace: runner.GraceChanges + runner.ReportTime,
			},
		},
	}

	for _, tc := range cases {
		if got := runner.LimitsFor(tc.steps, 0); got != tc.want {
			t.Errorf("%s: LimitsFor = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// TestLimitsForAPhaseLimit checks that the time limit of a phase lowers the deadline of
// the launcher, keeps the grace period of the step, and never raises the deadline.
func TestLimitsForAPhaseLimit(t *testing.T) {
	t.Parallel()

	steps := []job.Step{step("init", time.Minute, false), step("apply", 2*time.Hour, true)}
	fixed := runner.StartAllowance + runner.ReportTime

	if got, want := runner.LimitsFor(steps, time.Hour).Deadline, fixed+time.Hour+runner.GraceChanges; got != want {
		t.Errorf("deadline = %v, want %v", got, want)
	}

	if got, want := runner.LimitsFor(steps, 24*time.Hour), runner.LimitsFor(steps, 0); got != want {
		t.Errorf("limits with a long limit = %+v, want %+v", got, want)
	}
}

func TestKubernetesJobName(t *testing.T) {
	t.Parallel()

	dns := regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	a := runner.KubernetesJobName("op-1", 1)

	if a != runner.KubernetesJobName("op-1", 1) {
		t.Fatal("the name of one claim changes")
	}

	if a == runner.KubernetesJobName("op-1", 2) || a == runner.KubernetesJobName("op-2", 1) {
		t.Fatal("two claims have one name")
	}

	if len(a) != 28 || !dns.MatchString(a) {
		t.Fatalf("name %q is not a DNS label of 28 characters", a)
	}
}

func TestCheckHandoffPod(t *testing.T) {
	t.Parallel()

	want := runner.KubernetesJob{
		Name: "dustpan-abc", Namespace: "runners", Image: "", LauncherImage: "", ServiceAccount: "unit-network",
		Labels: map[string]string{runner.LabelOperation: "op-1", runner.LabelClaim: "1"}, Args: nil,
		ActiveDeadline: 0, TerminationGrace: 0, MemoryVolumeSize: 0,
	}
	pod := func() runner.PodIdentity {
		return runner.PodIdentity{
			Namespace: "runners", Name: "dustpan-abc-x1", UID: "uid-1", ServiceAccount: "unit-network",
			Job: "dustpan-abc", Labels: map[string]string{runner.LabelOperation: "op-1", runner.LabelClaim: "1"},
		}
	}

	cases := []struct {
		name     string
		reviewed func(p *runner.PodIdentity)
		read     func(p *runner.PodIdentity)
		ok       bool
	}{
		{"the pod of the Job", func(*runner.PodIdentity) {}, func(*runner.PodIdentity) {}, true},
		{"another UID", func(p *runner.PodIdentity) { p.UID = "uid-2" }, func(*runner.PodIdentity) {}, false},
		{"no UID", func(p *runner.PodIdentity) { p.UID = "" }, func(p *runner.PodIdentity) { p.UID = "" }, false},
		{
			"another namespace", func(p *runner.PodIdentity) { p.Namespace = "default" },
			func(p *runner.PodIdentity) { p.Namespace = "default" }, false,
		},
		{
			"another service account", func(p *runner.PodIdentity) { p.ServiceAccount = "admin" },
			func(p *runner.PodIdentity) { p.ServiceAccount = "admin" }, false,
		},
		{"a pod of another Job", func(*runner.PodIdentity) {}, func(p *runner.PodIdentity) { p.Job = "other" }, false},
		{
			"a pod with no Job and copied labels",
			func(*runner.PodIdentity) {},
			func(p *runner.PodIdentity) { p.Job = "" },
			false,
		},
		{
			"labels of another claim", func(*runner.PodIdentity) {},
			func(p *runner.PodIdentity) {
				p.Labels = map[string]string{runner.LabelOperation: "op-1", runner.LabelClaim: "2"}
			},
			false,
		},
	}

	for _, tc := range cases {
		reviewed, read := pod(), pod()
		tc.reviewed(&reviewed)
		tc.read(&read)

		err := runner.CheckHandoffPod(reviewed, read, want)
		if tc.ok != (err == nil) || (err != nil && !errors.Is(err, runner.ErrBadProof)) {
			t.Errorf("%s: CheckHandoffPod = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}

func TestEveryEventHasAnAuditRule(t *testing.T) {
	t.Parallel()

	events := []runner.Event{
		runner.EventPoolCreated,
		runner.EventPoolChanged,
		runner.EventPoolDeleted,
		runner.EventJoinTokenCreated,
		runner.EventJoinTokenRevoked,
		runner.EventRunnerJoined,
		runner.EventRunnerRejoined,
		runner.EventKeyRotated,
		runner.EventRunnerDrained,
		runner.EventRunnerRetired,
		runner.EventCredentialsIssued,
		runner.EventHandoffRefused,
		runner.EventHandoffReplaced,
		runner.EventClaimRefused,
		runner.EventClaimReleased,
		runner.EventPoolProxySettingsChanged,
		runner.EventProxySessionOpened,
		runner.EventProxyCredentialIssued,
	}
	rules := runner.AuditRules()

	if len(rules) != len(events) {
		t.Fatalf("AuditRules has %d rules, want %d", len(rules), len(events))
	}

	for _, e := range events {
		r, ok := rules[e]
		if !ok || r.Action == "" || r.Kind == "" {
			t.Errorf("event %s has no audit rule", e)
		}
	}

	if rules[runner.EventCredentialsIssued].Kind != audit.KindReveal {
		t.Error("the hand of credentials to a session is a reveal")
	}

	if rules[runner.EventProxyCredentialIssued].Kind != audit.KindReveal {
		t.Error("the hand of the upstream credential to a proxy session is a reveal")
	}
}

func TestServiceAccountFor(t *testing.T) {
	t.Parallel()

	sa := runner.ServiceAccounts{
		Own: "dustpan-coordinator", Sweep: "dustpan-sweep-readonly", Default: "units",
		Allowed: []string{"units", "network", "dustpan-coordinator"}, Previews: nil,
	}

	cases := []struct {
		name    string
		purpose runner.Purpose
		account string
		want    string
		ok      bool
	}{
		{"job with the default", runner.PurposeJobs, "", "units", true},
		{"job with an allowed account", runner.PurposeJobs, "network", "network", true},
		{"job with an account that is not allowed", runner.PurposeJobs, "cluster-admin", "", false},
		{"job as the coordinator, also when listed", runner.PurposeJobs, "dustpan-coordinator", "", false},
		{"sweep takes the read-only account", runner.PurposeSweeps, "", "dustpan-sweep-readonly", true},
		{"sweep that names an account", runner.PurposeSweeps, "network", "", false},
		{"unknown purpose", "scans", "", "", false},
	}

	for _, tc := range cases {
		got, err := runner.ServiceAccountFor(tc.purpose, new(work(tc.account)), &sa)
		if tc.ok != (err == nil) || got != tc.want || (err != nil && !errors.Is(err, runner.ErrInvalid)) {
			t.Errorf("%s: ServiceAccountFor = %q, %v, want %q ok %v", tc.name, got, err, tc.want, tc.ok)
		}
	}

	own := sa
	own.Sweep = own.Own

	_, err := runner.ServiceAccountFor(runner.PurposeSweeps, new(work("")), &own)
	if !errors.Is(err, runner.ErrInvalid) {
		t.Errorf("ServiceAccountFor a sweep as the coordinator = %v, want ErrInvalid", err)
	}
}

func TestCheckRunnerRenew(t *testing.T) {
	t.Parallel()

	claimed := time.Date(2026, time.October, 17, 12, 0, 0, 0, time.UTC)

	if err := runner.CheckRunnerRenew(claimed, false, claimed.Add(runner.MaxSessionWait)); err != nil {
		t.Errorf("CheckRunnerRenew at the wait limit = %v, want nil", err)
	}

	err := runner.CheckRunnerRenew(claimed, true, claimed.Add(time.Minute))
	if !errors.Is(err, runner.ErrSessionOpen) || errors.Is(err, runner.ErrClaimLost) {
		t.Errorf("CheckRunnerRenew with a session = %v, want ErrSessionOpen and not ErrClaimLost", err)
	}

	err = runner.CheckRunnerRenew(claimed, false, claimed.Add(runner.MaxSessionWait+time.Second))
	if !errors.Is(err, runner.ErrClaimLost) {
		t.Errorf("CheckRunnerRenew after the wait limit = %v, want ErrClaimLost", err)
	}
}

func TestCheckSessionRenew(t *testing.T) {
	t.Parallel()

	canceled := time.Date(2026, time.October, 17, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name     string
		canceled bool
		at       time.Time
		now      time.Time
		want     error
	}{
		{"no cancel", false, time.Time{}, canceled.Add(24 * time.Hour), nil},
		{"no cancel, a stale time", false, canceled, canceled.Add(24 * time.Hour), nil},
		{"right after the cancel", true, canceled, canceled.Add(time.Second), nil},
		{"at the bound", true, canceled, canceled.Add(runner.SessionCancelBound), nil},
		{
			"after the bound", true, canceled,
			canceled.Add(runner.SessionCancelBound + time.Millisecond), runner.ErrClaimLost,
		},
		{"a day after the cancel", true, canceled, canceled.Add(24 * time.Hour), runner.ErrClaimLost},
		{"a cancel later than now, within the skew", true, canceled, canceled.Add(-runner.SessionCancelSkew), nil},
		{
			"a cancel later than now, over the skew", true, canceled,
			canceled.Add(-runner.SessionCancelSkew - time.Millisecond), runner.ErrClaimLost,
		},
		{"a cancel far in the future", true, canceled.Add(24 * 365 * time.Hour), canceled, runner.ErrClaimLost},
		{"a cancel with no time", true, time.Time{}, canceled, runner.ErrClaimLost},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cancel := runner.SessionCancel{Requested: tc.canceled, At: tc.at}

			if err := runner.CheckSessionRenew(cancel, tc.now); !errors.Is(err, tc.want) {
				t.Fatalf("CheckSessionRenew = %v, want %v", err, tc.want)
			}
		})
	}

	const maxSkew = 5 * time.Minute

	if runner.SessionCancelSkew <= 0 || runner.SessionCancelSkew > maxSkew {
		t.Fatalf("SessionCancelSkew = %v, want more than 0 and at most %v", runner.SessionCancelSkew, maxSkew)
	}

	if runner.SessionCancelBound != runner.GraceChanges+runner.ReportTime {
		t.Fatalf("SessionCancelBound = %v, want the longest grace period plus the report time (%v)",
			runner.SessionCancelBound, runner.GraceChanges+runner.ReportTime)
	}
}

// work returns the work of a phase with the service account sa.
func work(sa string) runner.Work {
	return runner.Work{
		Operation: "op-1", Token: 1, ExpiresAt: time.Time{}, Lease: runner.DefaultLease, Job: "", Phase: 0, Sweep: "",
		Image: "", ServiceAccount: sa, UntrustedPreview: false, Deadline: 0, Grace: 0,
	}
}

// TestCheckStepUserRefuses gives each hostile step user straight to the check.
//
// Removal test: remove the allowlist of the isolation, and the rows
// kubernetes and process pass; remove the maximum, and the rows of 4294967295
// pass; change a reason in CheckStepUser, and its rows fail.
func TestCheckStepUserRefuses(t *testing.T) {
	t.Parallel()

	const (
		wrongIsolation = "a step user is for the isolation firecracker or gvisor only, not "
		zeroID         = "the step user must have a user and a group, and neither can be 0"
		aboveMaximum   = "the step user must have a user and a group of at most 4294967294"
	)

	tests := []struct {
		name     string
		iso      runner.Isolation
		uid, gid uint32
		// reason is the text after ErrInvalid. It is empty for a valid step user.
		reason string
	}{
		{"kubernetes", runner.IsolationKubernetes, 3000, 3000, wrongIsolation + "kubernetes"},
		{"process", runner.IsolationProcess, 3000, 3000, wrongIsolation + "process"},
		{"unknown isolation", runner.Isolation("lxc"), 3000, 3000, wrongIsolation + "lxc"},
		{"empty isolation", runner.Isolation(""), 3000, 3000, wrongIsolation},
		{"gvisor user 0", runner.IsolationGVisor, 0, 3000, zeroID},
		{"gvisor group 0", runner.IsolationGVisor, 3000, 0, zeroID},
		{"gvisor user above the maximum", runner.IsolationGVisor, 4294967295, 1, aboveMaximum},
		{"gvisor group above the maximum", runner.IsolationGVisor, 1, 4294967295, aboveMaximum},
		{"firecracker group above the maximum", runner.IsolationFirecracker, 1, 4294967295, aboveMaximum},
		{"kubernetes none", runner.IsolationKubernetes, 0, 0, ""},
		{"process none", runner.IsolationProcess, 0, 0, ""},
		{"firecracker none", runner.IsolationFirecracker, 0, 0, ""},
		{"gvisor none", runner.IsolationGVisor, 0, 0, ""},
		{"firecracker", runner.IsolationFirecracker, 3000, 3000, ""},
		{"gvisor", runner.IsolationGVisor, 3000, 3000, ""},
		{"gvisor maximum", runner.IsolationGVisor, 4294967294, 4294967294, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := runner.CheckStepUser(tt.iso, tt.uid, tt.gid)
			if tt.reason == "" {
				if err != nil {
					t.Fatalf("CheckStepUser = %v, want nil", err)
				}

				return
			}

			want := runner.ErrInvalid.Error() + ": " + tt.reason
			if !errors.Is(err, runner.ErrInvalid) || err.Error() != want {
				t.Fatalf("CheckStepUser = %v, want ErrInvalid with the text %q", err, want)
			}
		})
	}
}

// TestOperationPreviewIdentity sends an untrusted preview straight to
// ServiceAccountForOperation, as if the decision of the preview failed: with no
// service account, with one that has no flag, and with the default. The
// default service account of the pool is never the fallback.
func TestOperationPreviewIdentity(t *testing.T) {
	t.Parallel()

	sa := runner.ServiceAccounts{
		Own: "dustpan-coordinator", Sweep: "dustpan-sweep-readonly", Default: "units",
		Allowed:  []string{"units", "network", "preview", "dustpan-coordinator"},
		Previews: []string{"preview", "dustpan-coordinator", "not-allowed"},
	}

	cases := []struct {
		name       string
		account    string
		preview    bool
		want       string
		previewErr bool
	}{
		{"preview with no account never takes the default", "", true, "", true},
		{"preview with an account with no flag", "network", true, "", true},
		{"preview as the default with no flag", "units", true, "", true},
		{"preview with a flagged account", "preview", true, "preview", false},
		{"preview as the coordinator, also when flagged", "dustpan-coordinator", true, "", false},
		{"preview flagged but not allowed", "not-allowed", true, "", false},
		{"trusted claim takes the default", "", false, "units", false},
	}

	for _, tc := range cases {
		w := work(tc.account)
		w.UntrustedPreview = tc.preview

		got, err := runner.ServiceAccountForOperation(runner.PurposeJobs, &w, &sa)
		if got != tc.want || errors.Is(err, runner.ErrPreviewIdentity) != tc.previewErr ||
			(tc.want == "") != (err != nil) || (err != nil && !errors.Is(err, runner.ErrInvalid)) {
			t.Errorf("%s: ServiceAccountForOperation = %q, %v; want %q, preview error %t", tc.name, got, err,
				tc.want, tc.previewErr)
		}
	}

	// A hostile list of flagged accounts that holds an empty name still gives
	// no default to a preview with no account.
	hostile := sa
	hostile.Previews = []string{"", "units"}

	noAccount := work("")
	noAccount.UntrustedPreview = true

	got, err := runner.ServiceAccountForOperation(runner.PurposeJobs, &noAccount, &hostile)
	if got != "" || !errors.Is(err, runner.ErrPreviewIdentity) {
		t.Errorf("ServiceAccountForOperation(empty name in the list) = %q, %v; want ErrPreviewIdentity", got, err)
	}

	if _, err := runner.ServiceAccountForOperation(runner.PurposeJobs, nil, &sa); !errors.Is(err, runner.ErrInvalid) {
		t.Errorf("ServiceAccountForOperation(nil work) = %v, want ErrInvalid", err)
	}

	if _, err := runner.ServiceAccountForOperation(runner.PurposeJobs, new(work("preview")), nil); !errors.Is(err,
		runner.ErrInvalid) {
		t.Errorf("ServiceAccountForOperation(nil accounts) = %v, want ErrInvalid", err)
	}
}
