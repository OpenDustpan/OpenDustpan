package dustpan_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

type sharedReadStore interface {
	outputShareStore
	principal.Store
	access.Store
	access.Units
	access.Callers
	access.PrincipalNamespaces
	DatabaseNow(ctx context.Context) (time.Time, error)
}

func TestStarterChangesDuringOutputLoad(t *testing.T) {
	t.Parallel()
	for _, dialect := range []string{"sqlite", "postgres"} {
		for _, route := range []string{"inventory", "tfe"} {
			for _, change := range []string{"disabled", "removed"} {
				t.Run(dialect+"/"+route+"/"+change, func(t *testing.T) {
					t.Parallel()
					checkStarterDuringLoad(t, dialect, route, change)
				})
			}
		}
	}
}

func checkStarterDuringLoad(t *testing.T, dialect, route, change string) {
	t.Helper()
	race := new(readRace)
	g := sharedReadGate(t, dialect, race)
	e, st := g.gateEnv, g.store
	id := e.shareSource(t, st)
	e.startAsReader(t, st)
	e.readShared(t, route, id, http.StatusOK)

	entry := storetest.ServerChange(e.now, principal.Ref(outputReaderID))
	// TFE loads the current state immediately. Inventory first reads the
	// latest version for its preflight check, then loads the outputs.
	load := 1
	if route == "inventory" {
		load = 2
	}
	race.arm(load, func() {
		var err error
		if change == "disabled" {
			err = st.DisablePrincipal(t.Context(), outputReaderID, entry)
		} else {
			err = st.RemoveMember(t.Context(), outputReadersID, outputReaderID, entry)
		}
		if err != nil {
			t.Errorf("change starter: %v", err)
		}
	})
	e.readShared(t, route, id, http.StatusForbidden)
	if !race.disarm() {
		t.Error("shared read did not load the current state")
	}
}

type sharedGate struct {
	gateEnv

	store sharedReadStore
}

func sharedReadGate(t *testing.T, dialect string, race *readRace) sharedGate {
	t.Helper()
	opts, raw := outputShareOptions(t, dialect)
	st, ok := raw.(sharedReadStore)
	if !ok {
		t.Fatalf("missing shared read ports on %T", raw)
	}
	switch db := raw.(type) {
	case *sqlite.Store:
		opts = append(opts, dustpan.WithSettings(db.SettingStore(), access.SettingDeclarations(), nil))
	case *postgres.Store:
		opts = append(opts, dustpan.WithSettings(db.SettingStore(), access.SettingDeclarations(), nil))
	default:
		t.Fatalf("unexpected store %T", raw)
	}
	now, err := st.DatabaseNow(t.Context())
	if err != nil {
		t.Fatalf("database time: %v", err)
	}
	now = now.UTC().Truncate(time.Second)
	authn, err := identity.NewStaticToken("admin", adminToken)
	if err != nil {
		t.Fatalf("authenticator: %v", err)
	}
	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Store: st, Callers: st, Principals: st, Collections: nil, Units: st, Now: nil,
	})
	if err != nil {
		t.Fatalf("authorizer: %v", err)
	}
	jobs := &gateJobStore{Store: nil, mu: sync.Mutex{}, jobs: map[job.ID]job.Job{}, gets: 0}
	tokens := new(jobTokenStateTokenStore)
	srv, err := dustpan.NewServer(append(opts,
		dustpan.WithAuthenticator(authn), dustpan.WithAuthorizer(authz),
		dustpan.WithJobStore(jobs), dustpan.WithJobTokenStore(tokens),
		dustpan.WithClock(func() time.Time { return now }),
		dustpan.WithStateStore(raceStates{StateStore: st, race: race}),
	)...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	ts := httptest.NewServer(startedHandler(t, srv))
	t.Cleanup(ts.Close)
	f := fixture{store: nil, server: ts, srv: srv}
	scratch := new(jobTokenStateJobStore)
	seed := scratch.seedWithUnits(t, f, tokens, now, st)
	jobs.put(&scratch.j)
	e := gateEnv{f: f, jobs: jobs, tokens: tokens, token: seed.jobToken, wsID: "", now: now, claim: new(durable.Claim)}
	e.wsID = e.workspaceID(t, "web")
	e.setPhase(t, "job-1", 0)
	jobs.update(t, "job-1", func(j *job.Job) {
		j.Source = job.SourceAPI
		j.Spec.Operation = job.OperationPlan
		j.Phases[0].Operation = "op-1"
	})
	return sharedGate{gateEnv: e, store: st}
}
