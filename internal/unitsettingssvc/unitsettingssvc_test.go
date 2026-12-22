package unitsettingssvc_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/unitsettingssvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

const (
	connRW   = "gitconn-00000000000000000000000000000001"
	connRO   = "gitconn-00000000000000000000000000000002"
	poolJobs = "rp-jobs"
	poolSwp  = "rp-sweeps"
	poolFar  = "rp-other"
	// connFar is a connection of the namespace beta.
	connFar = "gitconn-00000000000000000000000000000003"
)

type rig struct {
	svc   *unitsettingssvc.Service
	store *memStore
	unit  identity.Object
}

func newRig(t *testing.T, withDefaultConn bool) *rig {
	t.Helper()

	ns := namespace.Name("acme")

	return newRigWith(t, []forge.ConnectionRecord{
		connection(ns, connRW, true, withDefaultConn),
		connection(ns, connRO, false, false),
		connection("beta", connFar, true, false),
	})
}

// newRigWith builds the rig over the connections records.
func newRigWith(t *testing.T, records []forge.ConnectionRecord) *rig {
	t.Helper()

	ns := namespace.Name("acme")

	unit, err := identity.UnitObject("pulumi", ns, "web/prod")
	if err != nil {
		t.Fatal(err)
	}

	pools := memPools{pools: []runner.Pool{
		pool(poolJobs, ns, runner.PurposeJobs),
		pool(poolSwp, ns, runner.PurposeSweeps),
		pool(poolFar, "beta", runner.PurposeJobs),
	}}
	store := newMemStore()

	svc, err := unitsettingssvc.New(unitsettingssvc.Config{
		Store: store, Fences: fixedFences{}, Connections: memConnections{records: records}, Pools: pools,
		Now: fixedNow,
	})
	if err != nil {
		t.Fatal(err)
	}

	return &rig{svc: svc, store: store, unit: unit.WithUnitID("unit-1")}
}

func entry() audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "ada", IDPSubject: "", TokenID: "", Action: "", Object: "",
		Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "",
		ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "",
		Origin: nil,
	}
}

func emptyConfig() unitsettingssvc.Config {
	return unitsettingssvc.Config{Store: nil, Fences: nil, Connections: nil, Pools: nil, Now: nil}
}

func TestNewNeedsEveryDependency(t *testing.T) {
	t.Parallel()

	if _, err := unitsettingssvc.New(emptyConfig()); !errors.Is(err, unitsettingssvc.ErrMissingDependency) {
		t.Fatalf("New = %v, want ErrMissingDependency", err)
	}
}

func TestReadOfAUnitWithNoRecordShowsTheOriginOfEachField(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)

	view, err := r.svc.Read(t.Context(), r.unit)
	if err != nil {
		t.Fatal(err)
	}

	e := view.Effective
	if view.Settings.Version != 0 || e.Connection.Value != connRW ||
		e.Connection.Origin != unitsettings.OriginNamespaceDefault ||
		e.Executor.Value != job.ExecutorRunner || e.Executor.Origin != unitsettings.OriginBuiltIn ||
		e.Directory.Value != "." {
		t.Fatalf("Read = %+v", view)
	}

	if got := e.Files.Value; len(got) != 1 || got[0] != "Pulumi.prod.yaml" {
		t.Fatalf("default files = %v, want the stack file of the tool", got)
	}
}

func TestDefaultFilesByTool(t *testing.T) {
	t.Parallel()

	ns := namespace.Name("acme")

	tofu, err := identity.UnitObject("opentofu", ns, "network")
	if err != nil {
		t.Fatal(err)
	}

	other, err := identity.UnitObject("future", ns, "x")
	if err != nil {
		t.Fatal(err)
	}

	if got := unitsettingssvc.DefaultFiles(tofu); len(got) != 1 || got[0] != "network.auto.tfvars.json" {
		t.Fatalf("opentofu files = %v", got)
	}

	if got := unitsettingssvc.DefaultFiles(other); got != nil {
		t.Fatalf("unknown tool files = %v, want none", got)
	}
}

func TestPutStampsTheEntryAndTheFence(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	s := settingsFor(r.unit)
	s.CodeLocation.Repository = "acme/infra"
	s.CodeLocation.Ref = "main"

	view, err := r.svc.Put(t.Context(), &s, 0, entry())
	if err != nil {
		t.Fatal(err)
	}

	if view.Settings.Version != 1 || view.Effective.Repository.Origin != unitsettings.OriginUnit {
		t.Fatalf("Put = %+v", view)
	}

	e := r.store.entries[0]
	if e.Namespace != "acme" || e.Object != r.unit.String() || e.ObjectID != "unit-1" || e.FenceVersion != 7 ||
		!e.At.Equal(time.Unix(1_800_000_000, 0)) {
		t.Fatalf("entry = %+v, want the namespace, object, fence and time of the service", e)
	}

	if r.store.fences[0].FailoverVersion != 7 {
		t.Fatalf("fence = %+v", r.store.fences[0])
	}
}

// TestPutStoresTheRootInItsStoredForm proves that the service accepts the
// root directory as a read shows it, and gives the store the empty directory.
// The fake store keeps what it gets, so the test does not rely on the store.
func TestPutStoresTheRootInItsStoredForm(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	s := settingsFor(r.unit)
	s.CodeLocation.Directory = unitsettings.RootDirectory

	view, err := r.svc.Put(t.Context(), &s, 0, entry())
	if err != nil {
		t.Fatalf("Put of the root directory = %v, want nil", err)
	}

	if got := r.store.records[r.unit.UnitID()].CodeLocation.Directory; got != "" {
		t.Fatalf("stored directory = %q, want empty", got)
	}

	if view.Settings.CodeLocation.Directory != "" || view.Effective.Directory.Value != unitsettings.RootDirectory ||
		view.Effective.Directory.Origin != unitsettings.OriginBuiltIn {
		t.Fatalf("view = %+v, %+v; want the empty directory and the root from the built-in default",
			view.Settings.CodeLocation, view.Effective.Directory)
	}

	if s.CodeLocation.Directory != unitsettings.RootDirectory {
		t.Fatalf("Put changed the settings of the caller to %q", s.CodeLocation.Directory)
	}
}

func TestPutRefusesWhatThePlannerCouldNotUse(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		mutate func(s *unitsettings.Settings)
		want   error
	}{
		{"unknown connection", func(s *unitsettings.Settings) {
			s.CodeLocation.Connection = "gitconn-0000000000000000000000000000ffff"
		}, unitsettingssvc.ErrConnectionUnknown},
		{"read-only connection for direct push", func(s *unitsettings.Settings) {
			s.CodeLocation.Connection = connRO
			s.WriteBack.Delivery = job.DeliveryDirectPush
		}, unitsettingssvc.ErrConnectionLacksCapability},
		{"read-only connection for a review request", func(s *unitsettings.Settings) {
			s.CodeLocation.Connection = connRO
			s.Executor = job.ExecutorWriteBack
		}, unitsettingssvc.ErrConnectionLacksCapability},
		{
			"connection of another namespace",
			func(s *unitsettings.Settings) { s.CodeLocation.Connection = connFar },
			unitsettingssvc.ErrConnectionUnknown,
		},
		{"unknown pool", func(s *unitsettings.Settings) { s.Pool = "rp-nope" }, unitsettingssvc.ErrPoolUnknown},
		{"pool for sweeps", func(s *unitsettings.Settings) { s.Pool = poolSwp }, unitsettingssvc.ErrPoolUnknown},
		{
			"pool of another namespace",
			func(s *unitsettings.Settings) { s.Pool = poolFar },
			unitsettingssvc.ErrPoolUnknown,
		},
		{
			"invalid directory",
			func(s *unitsettings.Settings) { s.CodeLocation.Directory = "../x" },
			unitsettings.ErrInvalid,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, true)
			s := settingsFor(r.unit)
			tc.mutate(&s)

			if _, err := r.svc.Put(t.Context(), &s, 0, entry()); !errors.Is(err, tc.want) {
				t.Fatalf("Put = %v, want %v", err, tc.want)
			}

			if len(r.store.entries) != 0 {
				t.Fatalf("a refused write wrote %d entries", len(r.store.entries))
			}
		})
	}
}

func TestPutAcceptsAReadWriteConnectionForWriteBack(t *testing.T) {
	t.Parallel()

	r := newRig(t, false)
	s := settingsFor(r.unit)
	s.Executor = job.ExecutorWriteBack
	s.CodeLocation.Connection = connRW
	s.ReviewRequests.Enabled = true

	if _, err := r.svc.Put(t.Context(), &s, 0, entry()); err != nil {
		t.Fatalf("Put: %v", err)
	}
}

// TestPutChecksTheDefaultConnectionWhenTheBodyNamesNone shows that settings that
// name no connection are checked against the default connection of the
// namespace, because a job uses it.
func TestPutChecksTheDefaultConnectionWhenTheBodyNamesNone(t *testing.T) {
	t.Parallel()

	ns := namespace.Name("acme")

	for _, tc := range []struct {
		name    string
		records []forge.ConnectionRecord
		want    error
	}{
		{
			name: "default without push access",
			records: []forge.ConnectionRecord{
				connection(ns, connRO, false, true), connection(ns, connRW, true, false),
			},
			want: unitsettingssvc.ErrConnectionLacksCapability,
		},
		{
			name:    "default with push access",
			records: []forge.ConnectionRecord{connection(ns, connRW, true, true)},
			want:    nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRigWith(t, tc.records)
			s := settingsFor(r.unit)
			s.Executor = job.ExecutorWriteBack
			s.ReviewRequests.Enabled = true

			_, err := r.svc.Put(t.Context(), &s, 0, entry())
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("Put = %v, want %v", err, tc.want)
			}

			if tc.want != nil && len(r.store.entries) != 0 {
				t.Fatalf("a refused write wrote %d entries", len(r.store.entries))
			}
		})
	}
}

// TestPutUsesTheDefaultsOfTheWrite checks that the view of a write uses the
// unit defaults that the store read in the transaction of the write, not the
// defaults that the earlier read of the service found.
func TestPutUsesTheDefaultsOfTheWrite(t *testing.T) {
	t.Parallel()

	before := unitsettings.NamespaceDefaults{
		Namespace: "acme", Pool: "rp-" + "0123456789abcdef", Version: 1, UpdatedAt: time.Time{},
	}
	next := unitsettings.NamespaceDefaults{
		Namespace: "acme", Pool: "rp-" + "fedcba9876543210", Version: 2, UpdatedAt: time.Time{},
	}
	none := unitsettings.NamespaceDefaults{Namespace: "acme", Pool: "", Version: 2, UpdatedAt: time.Time{}}

	cases := []struct {
		name  string
		after unitsettings.NamespaceDefaults
		want  unitsettings.Field[string]
	}{
		{
			name:  "a new pool before the write",
			after: next,
			want:  unitsettings.Field[string]{Value: next.Pool, Origin: unitsettings.OriginNamespaceDefault},
		},
		{
			name:  "the pool removed before the write",
			after: none,
			want:  unitsettings.Field[string]{Value: "", Origin: unitsettings.OriginBuiltIn},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, true)
			r.store.defaults = before
			r.store.defaultsAtPut = &tc.after

			s := settingsFor(r.unit)

			view, err := r.svc.Put(t.Context(), &s, 0, entry())
			if err != nil {
				t.Fatal(err)
			}

			if view.Defaults != tc.after {
				t.Fatalf("Put defaults = %+v, want %+v", view.Defaults, tc.after)
			}

			if view.Effective.Pool != tc.want {
				t.Fatalf("effective pool = %+v, want %+v", view.Effective.Pool, tc.want)
			}
		})
	}
}

func needs(connection, steps bool) unitsettingssvc.Needs {
	return unitsettingssvc.Needs{UseConnection: connection, Steps: steps}
}

func TestNeedsOf(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)

	cur, err := r.svc.Read(t.Context(), r.unit)
	if err != nil {
		t.Fatal(err)
	}

	step := job.Step{
		Name: "x", Role: job.RoleTool, Phase: job.PhasePlan, Args: []string{"tofu"}, Env: nil, Dir: "", Timeout: 0,
		AllowFailure: false, ChangesResources: false, Outputs: nil,
	}

	cases := []struct {
		name   string
		mutate func(s *unitsettings.Settings)
		want   unitsettingssvc.Needs
	}{
		{"nothing new", func(*unitsettings.Settings) {}, needs(false, false)},
		{
			"names a connection", func(s *unitsettings.Settings) { s.CodeLocation.Connection = connRO },
			needs(true, false),
		},
		{
			"names the default connection", func(s *unitsettings.Settings) { s.CodeLocation.Connection = connRW },
			needs(true, false),
		},
		{
			"sets a repository of the default connection",
			func(s *unitsettings.Settings) { s.CodeLocation.Repository = "acme/secrets" }, needs(true, false),
		},
		{
			"changes the steps", func(s *unitsettings.Settings) { s.Steps = []job.Step{step} },
			needs(false, true),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := settingsFor(r.unit)
			tc.mutate(&s)

			if got := unitsettingssvc.NeedsOf(&cur, &s); got != tc.want {
				t.Fatalf("NeedsOf = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestNeedsOfDropsToTheDefaultConnection(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	s := settingsFor(r.unit)
	s.CodeLocation.Connection = connRO

	view, err := r.svc.Put(t.Context(), &s, 0, entry())
	if err != nil {
		t.Fatal(err)
	}

	// The unit names a connection already. Another repository of it needs the
	// action again, and the same location does not.
	if got := unitsettingssvc.NeedsOf(&view, &s); got.UseConnection {
		t.Fatalf("NeedsOf = %+v for the same location, want nothing", got)
	}

	moved := s
	moved.CodeLocation.Repository = "acme/secrets"

	if got := unitsettingssvc.NeedsOf(&view, &moved); !got.UseConnection {
		t.Fatalf("NeedsOf = %+v for another repository, want the use action", got)
	}

	// A write that clears the named connection moves the effective connection
	// to the default one, which is a new connection for the unit.
	next := settingsFor(r.unit)
	if got := unitsettingssvc.NeedsOf(&view, &next); !got.UseConnection {
		t.Fatalf("NeedsOf = %+v, want the use action", got)
	}
}

// TestNeedsOfWithNoDefaultConnection proves that the rule does not need a
// default connection in the view: the namespace can get a default
// connection later, and a damaged one is not in the view.
func TestNeedsOfWithNoDefaultConnection(t *testing.T) {
	t.Parallel()

	r := newRig(t, false)

	view, err := r.svc.Read(t.Context(), r.unit)
	if err != nil {
		t.Fatal(err)
	}

	if view.DefaultConnection != "" {
		t.Fatalf("default connection = %q, want none", view.DefaultConnection)
	}

	// The write clears the connection of the record and keeps the repository.
	view.Settings.CodeLocation.Connection = connRO
	view.Settings.CodeLocation.Repository = "acme/infra"

	cleared := view.Settings
	cleared.CodeLocation.Connection = ""

	if got := unitsettingssvc.NeedsOf(&view, &cleared); !got.UseConnection {
		t.Fatalf("NeedsOf = %+v for a cleared connection, want the use action", got)
	}

	s := settingsFor(r.unit)
	s.CodeLocation.Repository = "acme/secrets"

	if got := unitsettingssvc.NeedsOf(&view, &s); !got.UseConnection {
		t.Fatalf("NeedsOf = %+v, want the use action", got)
	}

	if got := unitsettingssvc.NeedsKeyed(&s); !got.UseConnection {
		t.Fatalf("NeedsKeyed = %+v, want the use action", got)
	}
}

func TestResetAndDefaults(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	s := settingsFor(r.unit)
	s.Pool = poolJobs

	if _, err := r.svc.Put(t.Context(), &s, 0, entry()); err != nil {
		t.Fatal(err)
	}

	if err := r.svc.Reset(t.Context(), r.unit, 1, entry()); err != nil {
		t.Fatalf("Reset: %v", err)
	}

	d, err := r.svc.SetDefaults(t.Context(), "acme", poolJobs, 0, entry())
	if err != nil || d.Pool != poolJobs || d.Version != 1 {
		t.Fatalf("SetDefaults = %+v, %v", d, err)
	}

	_, err = r.svc.SetDefaults(t.Context(), "acme", poolSwp, 1, entry())
	if !errors.Is(err, unitsettingssvc.ErrPoolUnknown) {
		t.Fatalf("SetDefaults of a sweeps pool = %v, want ErrPoolUnknown", err)
	}

	view, err := r.svc.Read(t.Context(), r.unit)
	if err != nil || view.Effective.Pool.Value != poolJobs ||
		view.Effective.Pool.Origin != unitsettings.OriginNamespaceDefault {
		t.Fatalf("Read = %+v, %v, want the pool from the namespace default", view, err)
	}
}

func TestCapabilitiesFollowThePushFlag(t *testing.T) {
	t.Parallel()

	if c := unitsettingssvc.Capabilities(recordPtr(false)); c.Has(forge.CapCommit) || c.Has(forge.CapReview) {
		t.Fatalf("a read-only connection has %v", c)
	}

	if c := unitsettingssvc.Capabilities(recordPtr(true)); !c.Has(forge.CapCommit) || !c.Has(forge.CapReview) {
		t.Fatalf("a push connection has %v", c)
	}
}

func recordPtr(push bool) *forge.ConnectionRecord {
	rec := connection("acme", connRW, push, false)

	return &rec
}
