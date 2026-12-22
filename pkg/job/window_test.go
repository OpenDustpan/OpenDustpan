package job_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// windowSeconds is the window of the gates of the tests.
const windowSeconds = 300

func windowOf(seconds int) gate.FreshAuth { return gate.FreshAuth{Set: true, Seconds: seconds} }

// windowGate returns the gate name of one approval with the window f.
func windowGate(name string, f gate.FreshAuth) job.Gate {
	g := matchGate(name, 1, false)
	g.FreshAuth = f

	return g
}

// TestGateAcceptsStep is the table of hostile steps of the domain rule, and of
// the count of a stored approval. The count sees each row as a restored
// approval that no earlier layer checked.
func TestGateAcceptsStep(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	window := windowSeconds * time.Second

	for _, tc := range []struct {
		name     string
		window   gate.FreshAuth
		auth     job.ConfirmAuth
		authAt   time.Time
		required bool
		want     bool
	}{
		{"no window, no step", gate.NoFreshAuth(), "", time.Time{}, true, true},
		{"MFA in the window", windowOf(windowSeconds), job.ConfirmAuthMFA, now.Add(-time.Minute), true, true},
		{"SSO in the window", windowOf(windowSeconds), job.ConfirmAuthSSO, now.Add(-time.Minute), true, true},
		{"at the limit", windowOf(windowSeconds), job.ConfirmAuthMFA, now.Add(-window), true, true},
		{"over the limit", windowOf(windowSeconds), job.ConfirmAuthMFA, now.Add(-window - time.Millisecond), true, false},
		{"no step", windowOf(windowSeconds), "", time.Time{}, true, false},
		{"no kind", windowOf(windowSeconds), "", now, true, false},
		{"kind none", windowOf(windowSeconds), job.ConfirmAuthNone, now, true, false},
		{"unknown kind", windowOf(windowSeconds), "password", now, true, false},
		{"no time", windowOf(windowSeconds), job.ConfirmAuthMFA, time.Time{}, true, false},
		{"after the approval", windowOf(windowSeconds), job.ConfirmAuthMFA, now.Add(time.Second), true, false},
		{"window 0 and a step now", windowOf(0), job.ConfirmAuthMFA, now, true, false},
		{"negative window", windowOf(-1), job.ConfirmAuthMFA, now, true, false},
		{"window over the bound", windowOf(86400), job.ConfirmAuthMFA, now.Add(-time.Hour), true, false},
		{"setting off, no step", windowOf(windowSeconds), "", time.Time{}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := windowGate("a", tc.window)
			if got := g.AcceptsStep(tc.auth, tc.authAt, now); tc.required && got != tc.want {
				t.Errorf("AcceptsStep = %t, want %t", got, tc.want)
			}

			ap := matchApproval("bo", "a")
			ap.At, ap.Auth, ap.AuthAt = now, tc.auth, tc.authAt

			want := job.GateWaiting
			if tc.want {
				want = job.GateOpen
			}

			got := job.GatesStatus([]job.Gate{g}, []job.Approval{ap}, "al", devInstallation, tc.required)
			if got != want {
				t.Errorf("GatesStatus = %s, want %s", got, want)
			}
		})
	}
}

// windowCase is one approval of carol on a phase with the gates of the case.
type windowCase struct {
	name  string
	gates []job.Gate
	edit  func(a *job.Actor, now time.Time)
	off   bool
	// wantFor is nil for a refusal.
	wantFor  []string
	wantStep bool
}

func windowCases() []windowCase {
	none := gate.NoFreshAuth()
	short, long := windowOf(windowSeconds), windowOf(900)
	age := func(d time.Duration) func(*job.Actor, time.Time) {
		return func(a *job.Actor, now time.Time) { a.AuthAt = now.Add(-d) }
	}
	one := []job.Gate{windowGate("a", short)}
	withOpen := []job.Gate{windowGate("a", short), windowGate("b", none)}
	two := []job.Gate{windowGate("a", short), windowGate("b", long)}
	hostile := func(name string, edit func(*job.Actor, time.Time)) windowCase {
		return windowCase{name: name, gates: one, edit: edit, off: false, wantFor: nil, wantStep: false}
	}

	return []windowCase{
		{"two windows, a step in both", two, age(time.Minute), false, []string{"a", "b"}, true},
		{"two windows, a step in the longer one", two, age(10 * time.Minute), false, []string{"b"}, true},
		{
			"a stale step fills only the gate with no window",
			withOpen,
			age(10 * time.Minute),
			false,
			[]string{"b"},
			false,
		},
		{"step meets no window", two, age(16 * time.Minute), false, nil, false},
		{
			"setting off",
			one,
			func(a *job.Actor, _ time.Time) { a.ConfirmAuth, a.AuthAt = "", time.Time{} },
			true,
			[]string{"a"},
			false,
		},
		{
			"SSO step", one, func(a *job.Actor, _ time.Time) { a.ConfirmAuth = job.ConfirmAuthSSO },
			false,
			[]string{"a"},
			true,
		},
		hostile("no step", func(a *job.Actor, _ time.Time) { a.ConfirmAuth, a.AuthAt = "", time.Time{} }),
		hostile("future step", age(-time.Minute)),
		hostile(
			"access token",
			func(a *job.Actor, _ time.Time) { a.Principal.Credential = identity.CredentialAccessToken },
		),
		hostile("token ID", func(a *job.Actor, _ time.Time) { a.Principal.TokenID = "tok-1" }),
		hostile("service principal", func(a *job.Actor, _ time.Time) { a.Principal.Kind = identity.KindService }),
		hostile("kind none", func(a *job.Actor, _ time.Time) { a.ConfirmAuth = job.ConfirmAuthNone }),
		hostile("no time", func(a *job.Actor, _ time.Time) { a.AuthAt = time.Time{} }),
	}
}

// TestApproveWindows calls the service with each step directly, as if the
// handler had checked nothing.
func TestApproveWindows(t *testing.T) {
	t.Parallel()

	for _, tc := range windowCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkWindowCase(t, &tc)
		})
	}
}

func checkWindowCase(t *testing.T, tc *windowCase) {
	t.Helper()

	r := newRig(t, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Approvers = openPolicy()
		if tc.off {
			cfg.FreshGuard = freshOff(t)
		}

		for _, action := range []identity.Action{job.ActionJobRead, job.ActionJobApprove} {
			r.authz.allow[string(action)+" "+r.unit.String()] = true
		}
	})
	r.seed(func(j *job.Job) { j.Phases[1].Gates = slices.Clone(tc.gates) })

	a := actorOf("carol")
	a.Principal.Credential = identity.CredentialSession
	a.ConfirmAuth, a.AuthAt = job.ConfirmAuthMFA, r.now.Add(-time.Minute)
	tc.edit(&a, r.now)

	_, err := r.svc.Approve(t.Context(), a, approveID, job.VerdictApprove, r.binding(), "")
	if tc.wantFor == nil {
		if !errors.Is(err, job.ErrStepWindow) || !errors.Is(err, job.ErrAuthStale) || len(r.store.applies) != 0 {
			t.Fatalf("Approve = %v with %d changes, want ErrStepWindow and no write", err, len(r.store.applies))
		}

		return
	}

	if err != nil || len(r.store.applies) != 1 {
		t.Fatalf("Approve = %v with %d changes, want one change", err, len(r.store.applies))
	}

	ap := r.store.applies[0].Approval
	if !slices.Equal(ap.For, tc.wantFor) {
		t.Errorf("For = %v, want %v", ap.For, tc.wantFor)
	}

	if ap.Auth.Valid() != tc.wantStep || ap.AuthAt.IsZero() == tc.wantStep {
		t.Errorf("recorded step = %q at %s, want a step: %t", ap.Auth, ap.AuthAt, tc.wantStep)
	}
}

// freshOff returns a guard of an installation that requires no fresh step.
func freshOff(t *testing.T) freshstep.Guard {
	t.Helper()

	g, err := freshstep.NewGuard(
		freshstep.PolicyFunc(func(context.Context) bool { return false }),
		func(context.Context, string) error { return job.ErrAuthStale },
	)
	if err != nil {
		t.Fatalf("fresh guard: %v", err)
	}

	return g
}

// TestQueuedDefaultsRaiseTheWindow proves that a recheck takes the shorter
// window, and never widens or removes one.
func TestQueuedDefaultsRaiseTheWindow(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	none, short, long := gate.NoFreshAuth(), windowOf(windowSeconds), windowOf(900)

	for _, tc := range []struct {
		name            string
		stored, current gate.FreshAuth
		want            gate.FreshAuth
		changed         bool
		wantErr         error
	}{
		{"none to a window", none, short, short, true, nil},
		{"a shorter window", long, short, short, true, nil},
		{"the same window", short, short, short, false, nil},
		{"a longer window", short, long, short, false, nil},
		{"a removed window", short, none, short, false, nil},
		{"window 0", short, windowOf(0), none, false, job.ErrInvalid},
		{"window over the bound", short, windowOf(901), none, false, job.ErrInvalid},
		{"stored window 0", windowOf(0), short, none, false, job.ErrInvalid},
		{"stored window over the bound", windowOf(901), short, none, false, job.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			j := newFreezeJob(unit)
			j.Phases[0].Gates = []job.Gate{windowGate("default", tc.stored)}

			got, changed, err := job.QueuedDefaults(j, []job.Gate{windowGate("default", tc.current)})
			if !errors.Is(err, tc.wantErr) || changed != tc.changed {
				t.Fatalf("QueuedDefaults = %t, %v, want %t, %v", changed, err, tc.changed, tc.wantErr)
			}

			if tc.wantErr == nil && (len(got) != 1 || got[0].FreshAuth != tc.want) {
				t.Fatalf("gates = %+v, want the window %+v", got, tc.want)
			}
		})
	}
}

// TestConfirmCountsTheWindowWithTheSetting proves that a confirmation opens a
// phase whose window does not apply. With the setting on, the stored approval
// with no step fills no slot, so the job waits.
func TestConfirmCountsTheWindowWithTheSetting(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		fresh bool
		want  job.Event
	}{
		{"setting off", false, job.EventApproved},
		{"setting on", true, job.EventApprovalRecorded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, func(cfg *job.ServiceConfig, r *rig) {
				cfg.Approvers = openPolicy()
				cfg.FreshGuard = freshOff(t)
				if tc.fresh {
					cfg.FreshGuard = freshstep.Guard{}
				}
				cfg.Principals = &fakePrincipalIDs{id: "prn-1", err: nil, asked: nil}
				for _, a := range []identity.Action{job.ActionJobRead, job.ActionUnitRunApply} {
					r.authz.allow[string(a)+" "+r.unit.String()] = true
				}
			})
			r.seedConfirm(func(j *job.Job) {
				ap := matchApproval("bo", "default")
				ap.At = r.now
				j.Phases[1].Gates = []job.Gate{
					windowGate("default", windowOf(windowSeconds)),
					job.ConfirmationGate(true),
				}
				j.Phases[1].Approvals = []job.Approval{ap}
			})

			_, err := r.svc.Confirm(t.Context(), r.requester(), approveID, job.VerdictApprove, r.binding())
			if err != nil {
				t.Fatalf("Confirm = %v", err)
			}

			if got := r.store.applies[0].Event; got != tc.want {
				t.Fatalf("event = %s, want %s", got, tc.want)
			}
		})
	}
}
