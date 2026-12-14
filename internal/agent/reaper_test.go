package agent_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	principalpkg "opendustpan.org/opendustpan/pkg/principal"
)

// reaperSubject is the subject of the principal of the purpose agent-reaper.
const reaperSubject = "housekeeping:agent-reaper"

// housekeepingPrincipal returns the principal of the housekeeping purpose name.
func housekeepingPrincipal(t *testing.T, name string) identity.Principal {
	t.Helper()

	purpose, ok := principalpkg.HousekeepingPurposeNamed(name)
	if !ok {
		t.Fatalf("no housekeeping purpose %q", name)
	}

	return principalpkg.Housekeeping(purpose)
}

// callerSubject returns a principal with the subject and no other field.
func callerSubject(subject string) identity.Principal {
	return identity.Principal{
		Subject: subject, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
}

// stubRuns is a run store with scripted orphans. It records each call that
// changes something, so a test sees what a refused check stopped.
type stubRuns struct {
	agent.RunStore

	orphans []agent.Run
	swept   int
	sweeps  int
	reaped  []agent.RunID
}

func (s *stubRuns) SweepReveals(context.Context) (int, error) {
	s.sweeps++

	return s.swept, nil
}

func (s *stubRuns) Orphans(context.Context, int) ([]agent.Run, error) { return s.orphans, nil }

func (s *stubRuns) Reap(_ context.Context, id agent.RunID) (agent.Run, error) {
	s.reaped = append(s.reaped, id)

	return orphanIn(id, ""), nil
}

// newStubRuns returns a run store with the swept count and the orphans.
func newStubRuns(swept int, orphans ...agent.Run) *stubRuns {
	return &stubRuns{RunStore: nil, orphans: orphans, swept: swept, sweeps: 0, reaped: nil}
}

// newRefusalLog returns an empty log of refusals.
func newRefusalLog() *refusalLog {
	return &refusalLog{mu: sync.Mutex{}, entries: nil}
}

// orphanIn returns a run in the namespace ns.
func orphanIn(id agent.RunID, ns namespace.Name) agent.Run {
	var r agent.Run

	r.ID, r.Namespace = id, ns

	return r
}

// denyActions refuses the listed actions and allows every other action, as an
// authorizer does after the revoke of the grant of one check.
type denyActions struct {
	deny map[identity.Action]bool
	// broken makes the authorizer fail with an error that is not a denial.
	broken bool
}

func (d denyActions) Authorize(_ context.Context, p identity.Principal, a identity.Action, o identity.Object) error {
	if d.broken {
		return errStoreWrite
	}

	if d.deny[a] {
		return &identity.DeniedError{Subject: p.Subject, Action: a, Object: o}
	}

	return nil
}

// denying returns an authorizer that refuses the actions.
func denying(actions ...identity.Action) denyActions {
	d := denyActions{deny: map[identity.Action]bool{}, broken: false}
	for _, a := range actions {
		d.deny[a] = true
	}

	return d
}

func reapConfigOf(
	t *testing.T, authz agent.Authorizer, runs agent.RunStore, log agent.RefusalAuditor,
) agent.ReapConfig {
	t.Helper()

	return agent.ReapConfig{
		Principal: housekeepingPrincipal(t, "agent-reaper"), Authorizer: authz, Audit: log, Runs: runs,
		Now: func() time.Time { return time.Unix(1_700_000_000, 0) },
	}
}

// reapCase is one case of TestReapChecksStandAlone.
type reapCase struct {
	name        string
	authz       denyActions
	wantReaped  []agent.RunID
	wantEntries []string
	wantSweeps  int
	wantDenied  bool
}

// TestReapChecksStandAlone proves that the sweep of reveals and the end of
// orphan runs each have their own check: a refusal of one stops only what it
// guards, the other check still runs and still decides, a refused run writes
// one denied entry for each namespace, and each entry names the principal and
// never the server.
func TestReapChecksStandAlone(t *testing.T) {
	t.Parallel()

	sweep, manage := identity.ActionServerSweepAgentReveals, identity.ActionNamespaceManageAgentRuns
	all := []agent.RunID{"r1", "r2", "r3"}

	cases := []reapCase{
		{name: "no refusal", authz: denying(), wantSweeps: 1, wantReaped: all, wantEntries: nil, wantDenied: false},
		{
			name: "the sweep is refused", authz: denying(sweep), wantSweeps: 0, wantReaped: all,
			wantEntries: []string{string(sweep)}, wantDenied: true,
		},
		{
			// Two runs of the namespace alpha give one entry, and beta gives one.
			name: "the end of runs is refused", authz: denying(manage), wantSweeps: 1, wantReaped: nil,
			wantEntries: []string{string(manage), string(manage)}, wantDenied: true,
		},
		{
			name: "both are refused", authz: denying(sweep, manage), wantSweeps: 0, wantReaped: nil,
			wantEntries: []string{string(sweep), string(manage), string(manage)}, wantDenied: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runs := newStubRuns(2, orphanIn("r1", "alpha"), orphanIn("r2", "alpha"), orphanIn("r3", "beta"))
			log := newRefusalLog()

			res, err := agent.Reap(t.Context(), reapConfigOf(t, tc.authz, runs, log))
			if errors.Is(err, identity.ErrDenied) != tc.wantDenied || (err != nil) != tc.wantDenied {
				t.Fatalf("Reap() error = %v, want a denial: %v", err, tc.wantDenied)
			}

			reaped := len(tc.wantReaped)
			if runs.sweeps != tc.wantSweeps || len(runs.reaped) != reaped || res.Reaped != reaped {
				t.Fatalf("sweeps = %d, reaped = %v (%+v), want %d sweeps and runs %v",
					runs.sweeps, runs.reaped, res, tc.wantSweeps, tc.wantReaped)
			}

			checkReapEntries(t, log.list(), reaperSubject, tc.wantEntries)
		})
	}
}

// TestReapReportsAFailedRefusalEntry proves that a refused reap whose audit
// entry cannot be written returns the refusal and the write error, for the
// check of the sweep and for the check of the end of runs, and changes only
// what the other check allows. Layer: the reaper. Remove the returned write error of
// check and this test fails.
func TestReapReportsAFailedRefusalEntry(t *testing.T) {
	t.Parallel()

	sweep, manage := identity.ActionServerSweepAgentReveals, identity.ActionNamespaceManageAgentRuns

	for name, tc := range map[string]struct {
		authz      denyActions
		wantSweeps int
		wantReaped int
	}{
		"the sweep is refused":       {authz: denying(sweep), wantSweeps: 0, wantReaped: 1},
		"the end of runs is refused": {authz: denying(manage), wantSweeps: 1, wantReaped: 0},
	} {
		runs := newStubRuns(2, orphanIn("r1", "alpha"))

		res, err := agent.Reap(t.Context(), reapConfigOf(t, tc.authz, runs, failingRefusalLog{}))
		if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, errRefusalAppend) {
			t.Errorf("%s: Reap() error = %v, want the denial and the append error", name, err)
		}

		if runs.sweeps != tc.wantSweeps || len(runs.reaped) != tc.wantReaped || res.Reaped != tc.wantReaped {
			t.Errorf("%s: sweeps = %d, reaped = %v (%+v), want %d sweeps and %d runs reaped",
				name, runs.sweeps, runs.reaped, res, tc.wantSweeps, tc.wantReaped)
		}
	}
}

// checkReapEntries checks that entries are denied entries of subject, with the
// actions in want, in order. The subject is never the server.
func checkReapEntries(t *testing.T, entries []audit.Entry, subject string, want []string) {
	t.Helper()

	if len(entries) != len(want) {
		t.Fatalf("entries of refusals = %d, want %d", len(entries), len(want))
	}

	for i, action := range want {
		e := entries[i]
		if e.Outcome != audit.OutcomeDenied || e.Subject != subject || e.Subject == history.ServerSubject ||
			e.Action != action {
			t.Fatalf("entry %d = %+v, want a denied entry of %q for the action %s", i, e, subject, action)
		}
	}
}

// TestReapRefusesWhenTheAuthorizerCannotDecide proves that an authorizer that
// fails with no denial stops both checks, and that each stop has its entry.
func TestReapRefusesWhenTheAuthorizerCannotDecide(t *testing.T) {
	t.Parallel()

	runs := newStubRuns(1, orphanIn("r1", "alpha"))
	log := newRefusalLog()
	authz := denyActions{deny: nil, broken: true}

	_, err := agent.Reap(t.Context(), reapConfigOf(t, authz, runs, log))
	if !errors.Is(err, errStoreWrite) || runs.sweeps != 0 || len(runs.reaped) != 0 {
		t.Fatalf("Reap() = %v after %d sweeps and %v, want the error and no change", err, runs.sweeps, runs.reaped)
	}

	checkReapEntries(t, log.list(), reaperSubject, []string{
		string(identity.ActionServerSweepAgentReveals), string(identity.ActionNamespaceManageAgentRuns),
	})
}

// TestReapNeedsItsDependencies proves that a reap with a missing principal,
// authorizer, audit port, run store or clock fails closed and changes nothing.
func TestReapNeedsItsDependencies(t *testing.T) {
	t.Parallel()

	cases := map[string]func(c *agent.ReapConfig){
		"no principal":  func(c *agent.ReapConfig) { c.Principal = callerSubject("") },
		"no authorizer": func(c *agent.ReapConfig) { c.Authorizer = nil },
		"no audit":      func(c *agent.ReapConfig) { c.Audit = nil },
		"no runs":       func(c *agent.ReapConfig) { c.Runs = nil },
		"no clock":      func(c *agent.ReapConfig) { c.Now = nil },
	}

	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			runs := newStubRuns(1, orphanIn("r1", "alpha"))
			cfg := reapConfigOf(t, allowAuthorizer{}, runs, newRefusalLog())
			mutate(&cfg)

			if _, err := agent.Reap(t.Context(), cfg); !errors.Is(err, agent.ErrMissingDependency) {
				t.Fatalf("Reap() = %v, want ErrMissingDependency", err)
			}

			if runs.sweeps != 0 || len(runs.reaped) != 0 {
				t.Fatalf("sweeps = %d, reaped = %v, want no change", runs.sweeps, runs.reaped)
			}
		})
	}
}

// reachFixture is a store with the grants of the housekeeping principals, an
// access service, and the namespace gamma that the service made.
type reachFixture struct {
	store *sqlite.Store
	svc   *access.Service
	authz *access.Authorizer
}

// newReachFixture opens a store whose authorizer and access service read the
// setting of the reach as reaches, and makes the namespace gamma through the
// service, so that the principals of the purposes get their grants on it.
func newReachFixture(t *testing.T, reaches bool) *reachFixture {
	t.Helper()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: st, Callers: st, Collections: nil, Units: st, Principals: st,
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	authz = authz.WithSettingsPort(access.FixedSettings(reaches))

	svc, err := access.NewService(access.ServiceConfig{
		Store: st, Directory: st, Namespaces: st, Authorizer: authz,
		Reach: access.ReachConfig{
			Grants: st, Roles: st, Callers: st, Principals: st, Collections: nil, Units: st,
			Settings: access.FixedSettings(reaches),
			Now:      nil,
		},
		Now: nil, NewID: nil, BootstrapAdmins: []string{"admin"}, Settings: access.FixedSettings(reaches),
		LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	f := &reachFixture{store: st, svc: svc, authz: authz}

	_, err = svc.CreateNamespace(t.Context(), reachEntry(), reachAdmin(), namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.UnixMilli(1_700_000_000_000).UTC(), Name: "gamma",
		PrimaryInstallation: "", Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	}, access.CreateOptions{DefaultPlacement: false})
	if err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	return f
}

// reachAdmin is the bootstrap administrator of the fixture.
func reachAdmin() identity.Principal {
	p := callerSubject("admin")
	p.Admin = true

	return p
}

// reachEntry is the base entry of the writes of the fixture.
func reachEntry() audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "tester", IDPSubject: "", TokenID: "",
		Action: "server:manage-access", Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI, Kind: "", Outcome: "",
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "",
		PrincipalKind: "", JobID: "", Origin: nil,
	}
}

// revokeReaperOnGamma revokes the grant of the namespace role of the reaper on
// the namespace gamma.
func (f *reachFixture) revokeReaperOnGamma(t *testing.T) {
	t.Helper()

	gamma := identity.NamespaceObject("gamma")

	list, _, err := f.store.ListGrantsOn(t.Context(), gamma, access.GrantQuery{
		AfterSubject: "", AfterRole: "", Subject: "", Role: "", Limit: access.MaxLimit,
	})
	if err != nil {
		t.Fatalf("list grants on gamma: %v", err)
	}

	for i := range list {
		if list[i].Grant.Role != access.RoleHousekeepingAgentRunReaper {
			continue
		}

		_, revokeErr := f.svc.Revoke(t.Context(), reachEntry(), reachAdmin(), gamma, list[i].Grant.ID)
		if revokeErr != nil {
			t.Fatalf("revoke: %v", revokeErr)
		}

		return
	}

	t.Fatalf("no grant of the role %s on gamma", access.RoleHousekeepingAgentRunReaper)
}

// TestReapNamespacePurposeDoesNotReadTheReach proves that the reaper ends the
// runs of a namespace by its stored grant on the namespace, with the setting
// access.installationGrantsReachNamespaces true and false, that the sweep of
// reveals on the installation passes with both values, and that the revoke of
// the grant on the namespace stops the end of runs for both values and leaves
// the sweep.
func TestReapNamespacePurposeDoesNotReadTheReach(t *testing.T) {
	t.Parallel()

	for _, reaches := range []bool{true, false} {
		name := "reach false"
		if reaches {
			name = "reach true"
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newReachFixture(t, reaches)
			runs := newStubRuns(1, orphanIn("r1", "gamma"))
			log := newRefusalLog()
			cfg := reapConfigOf(t, f.authz, runs, log)

			res, err := agent.Reap(t.Context(), cfg)
			if err != nil || res.Reaped != 1 || res.Swept != 1 || len(log.list()) != 0 {
				t.Fatalf("Reap() = %+v, %v with %d entries, want one run reaped and one reveal swept",
					res, err, len(log.list()))
			}

			f.revokeReaperOnGamma(t)

			runs.reaped, runs.sweeps = nil, 0

			res, err = agent.Reap(t.Context(), cfg)
			if !errors.Is(err, identity.ErrDenied) || res.Reaped != 0 || len(runs.reaped) != 0 || runs.sweeps != 1 {
				t.Fatalf("Reap() after the revoke = %+v, %v (sweeps %d), want a denial, no run reaped and the sweep",
					res, err, runs.sweeps)
			}

			checkReapEntries(t, log.list(), reaperSubject, []string{string(identity.ActionNamespaceManageAgentRuns)})
		})
	}
}

// TestReapNoGrantAndOtherPurposeAreDenied proves that, with the stored grants,
// a principal with no grant and the principal of another purpose can neither
// sweep reveals nor end runs.
func TestReapNoGrantAndOtherPurposeAreDenied(t *testing.T) {
	t.Parallel()

	for _, subject := range []string{"housekeeping:nobody", "housekeeping:token-sweep"} {
		t.Run(subject, func(t *testing.T) {
			t.Parallel()

			f := newReachFixture(t, true)
			runs := newStubRuns(1, orphanIn("r1", "gamma"))
			log := newRefusalLog()
			cfg := reapConfigOf(t, f.authz, runs, log)
			cfg.Principal = callerSubject(subject)

			_, err := agent.Reap(t.Context(), cfg)
			if !errors.Is(err, identity.ErrDenied) || runs.sweeps != 0 || len(runs.reaped) != 0 {
				t.Fatalf("Reap() = %v after %d sweeps and %v, want a denial and no change",
					err, runs.sweeps, runs.reaped)
			}

			checkReapEntries(t, log.list(), subject, []string{
				string(identity.ActionServerSweepAgentReveals), string(identity.ActionNamespaceManageAgentRuns),
			})
		})
	}
}
