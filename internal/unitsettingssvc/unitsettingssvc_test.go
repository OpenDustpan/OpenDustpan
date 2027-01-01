package unitsettingssvc_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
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
	authz *grants
	// profiles holds the profile profileOne with one revision.
	profiles *memRevisions
}

func newRig(t *testing.T, withDefaultConn bool) *rig {
	t.Helper()

	ns := namespace.Name("acme")

	return newRigWith(t, false, []forge.ConnectionRecord{
		connection(ns, connRW, true, withDefaultConn),
		connection(ns, connRO, false, false),
		connection("beta", connFar, true, false),
	})
}

// newRigWith builds the rig over the connections records. preMerge says that the server
// can apply before the merge.
func newRigWith(t *testing.T, preMerge bool, records []forge.ConnectionRecord) *rig {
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
	revisions := newMemRevisions()
	authz := &grants{mu: sync.Mutex{}, denied: nil, err: nil, checks: nil}

	svc, err := unitsettingssvc.New(unitsettingssvc.Config{
		Store: store, Fences: fixedFences{}, Connections: memConnections{records: records}, Pools: pools,
		PreMergeApply: preMerge, Profiles: revisions, Authorizer: authz, Now: fixedNow,
	})
	if err != nil {
		t.Fatal(err)
	}

	return &rig{svc: svc, store: store, unit: unit.WithUnitID("unit-1"), authz: authz, profiles: revisions}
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
	return unitsettingssvc.Config{
		Store:         nil,
		Fences:        nil,
		Connections:   nil,
		Pools:         nil,
		Profiles:      nil,
		Authorizer:    nil,
		PreMergeApply: false,
		Now:           nil,
	}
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

	view, err := r.svc.Put(t.Context(), byAda(), &s, 0)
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

	view, err := r.svc.Put(t.Context(), byAda(), &s, 0)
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

			if _, err := r.svc.Put(t.Context(), byAda(), &s, 0); !errors.Is(err, tc.want) {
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

	if _, err := r.svc.Put(t.Context(), byAda(), &s, 0); err != nil {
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

			r := newRigWith(t, false, tc.records)
			s := settingsFor(r.unit)
			s.Executor = job.ExecutorWriteBack
			s.ReviewRequests.Enabled = true

			_, err := r.svc.Put(t.Context(), byAda(), &s, 0)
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
		Namespace:            "acme",
		Pool:                 "rp-" + "0123456789abcdef",
		ApplyTiming:          "",
		ForbidTimingOverride: false,
		Version:              1,
		UpdatedAt:            time.Time{},
	}
	next := unitsettings.NamespaceDefaults{
		Namespace:            "acme",
		Pool:                 "rp-" + "fedcba9876543210",
		ApplyTiming:          "",
		ForbidTimingOverride: false,
		Version:              2,
		UpdatedAt:            time.Time{},
	}
	none := unitsettings.NamespaceDefaults{
		Namespace:            "acme",
		Pool:                 "",
		ApplyTiming:          "",
		ForbidTimingOverride: false,
		Version:              2,
		UpdatedAt:            time.Time{},
	}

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

			view, err := r.svc.Put(t.Context(), byAda(), &s, 0)
			if err != nil {
				t.Fatal(err)
			}

			if view.Levels.Namespace != tc.after {
				t.Fatalf("Put defaults = %+v, want %+v", view.Levels.Namespace, tc.after)
			}

			if view.Effective.Pool != tc.want {
				t.Fatalf("effective pool = %+v, want %+v", view.Effective.Pool, tc.want)
			}
		})
	}
}

func needs(fields []string, steps bool) unitsettingssvc.Needs {
	return unitsettingssvc.Needs{ConnectionFields: fields, Steps: steps, Execution: false, Profile: ""}
}

func checkNeeds(t *testing.T, got, want unitsettingssvc.Needs) {
	t.Helper()

	if !slices.Equal(got.ConnectionFields, want.ConnectionFields) || got.Steps != want.Steps ||
		got.Execution != want.Execution || got.Profile != want.Profile {
		t.Fatalf("Needs = %+v, want %+v", got, want)
	}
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
		{"nothing new", func(*unitsettings.Settings) {}, needs(nil, false)},
		{
			"names a connection", func(s *unitsettings.Settings) { s.CodeLocation.Connection = connRO },
			needs([]string{unitsettingssvc.FieldConnection}, false),
		},
		{
			"names the default connection", func(s *unitsettings.Settings) { s.CodeLocation.Connection = connRW },
			needs([]string{unitsettingssvc.FieldConnection}, false),
		},
		{
			"sets a repository of the default connection",
			func(s *unitsettings.Settings) { s.CodeLocation.Repository = "acme/secrets" },
			needs([]string{unitsettingssvc.FieldRepository}, false),
		},
		{
			"changes only the branch",
			func(s *unitsettings.Settings) { s.CodeLocation.Ref = "release" },
			needs([]string{unitsettingssvc.FieldRef}, false),
		},
		{
			"changes only the directory",
			func(s *unitsettings.Settings) { s.CodeLocation.Directory = "stacks/net" },
			needs(nil, false),
		},
		{
			"changes only the pool",
			func(s *unitsettings.Settings) { s.Pool = poolJobs },
			needs(nil, false),
		},
		{
			"changes the connection and the repository",
			func(s *unitsettings.Settings) {
				s.CodeLocation.Connection = connRO
				s.CodeLocation.Repository = "acme/secrets"
			},
			needs([]string{unitsettingssvc.FieldConnection, unitsettingssvc.FieldRepository}, false),
		},
		{
			"changes every code location field that needs the action",
			func(s *unitsettings.Settings) {
				s.CodeLocation.Connection = connRO
				s.CodeLocation.Repository = "acme/secrets"
				s.CodeLocation.Ref = "release"
			},
			needs([]string{
				unitsettingssvc.FieldConnection, unitsettingssvc.FieldRepository, unitsettingssvc.FieldRef,
			}, false),
		},
		{
			"changes the steps", func(s *unitsettings.Settings) { s.Steps = []job.Step{step} },
			needs(nil, true),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := settingsFor(r.unit)
			tc.mutate(&s)

			checkNeeds(t, unitsettingssvc.NeedsOf(&cur, &s), tc.want)
		})
	}
}

// TestNeedsOfClearsCodeLocationFields proves that a write that clears the
// connection, the repository or the branch needs the use action, and that a
// write that keeps all three does not. It also proves that the rule does not
// look at the default connection.
func TestNeedsOfClearsCodeLocationFields(t *testing.T) {
	t.Parallel()

	r := newRig(t, false)
	s := settingsFor(r.unit)
	s.CodeLocation.Connection = connRO
	s.CodeLocation.Repository = "acme/infra"
	s.CodeLocation.Ref = "main"

	view, err := r.svc.Put(t.Context(), byAda(), &s, 0)
	if err != nil {
		t.Fatal(err)
	}

	if view.DefaultConnection != "" {
		t.Fatalf("default connection = %q, want none", view.DefaultConnection)
	}

	checkNeeds(t, unitsettingssvc.NeedsOf(&view, &s), needs(nil, false))

	kept := s
	kept.Pool = poolJobs
	kept.CodeLocation.Directory = "stacks/net"
	checkNeeds(t, unitsettingssvc.NeedsOf(&view, &kept), needs(nil, false))

	clearedConnection := s
	clearedConnection.CodeLocation.Connection = ""
	checkNeeds(t, unitsettingssvc.NeedsOf(&view, &clearedConnection),
		needs([]string{unitsettingssvc.FieldConnection}, false))

	clearedRepository := s
	clearedRepository.CodeLocation.Repository = ""
	checkNeeds(t, unitsettingssvc.NeedsOf(&view, &clearedRepository),
		needs([]string{unitsettingssvc.FieldRepository}, false))

	clearedRef := s
	clearedRef.CodeLocation.Ref = ""
	checkNeeds(t, unitsettingssvc.NeedsOf(&view, &clearedRef), needs([]string{unitsettingssvc.FieldRef}, false))

	moved := s
	moved.CodeLocation.Repository = "acme/secrets"
	checkNeeds(t, unitsettingssvc.NeedsOf(&view, &moved), needs([]string{unitsettingssvc.FieldRepository}, false))

	// The namespace has no default connection. A repository, a connection and a
	// branch still need the action, because a default connection can come
	// later.
	fresh := newRig(t, false)
	cur, err := fresh.svc.Read(t.Context(), fresh.unit)
	if err != nil {
		t.Fatal(err)
	}

	for _, mutate := range []func(*unitsettings.Settings) []string{
		func(s *unitsettings.Settings) []string {
			s.CodeLocation.Repository = "acme/secrets"

			return []string{unitsettingssvc.FieldRepository}
		},
		func(s *unitsettings.Settings) []string {
			s.CodeLocation.Connection = connRO

			return []string{unitsettingssvc.FieldConnection}
		},
		func(s *unitsettings.Settings) []string {
			s.CodeLocation.Ref = "release"

			return []string{unitsettingssvc.FieldRef}
		},
	} {
		next := settingsFor(fresh.unit)
		want := mutate(&next)
		checkNeeds(t, unitsettingssvc.NeedsOf(&cur, &next), needs(want, false))
	}
}

func TestNeedsKeyed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		mutate func(s *unitsettings.Settings)
		want   unitsettingssvc.Needs
	}{
		{"pool only", func(s *unitsettings.Settings) { s.Pool = poolJobs }, needs(nil, false)},
		{
			"names a connection", func(s *unitsettings.Settings) { s.CodeLocation.Connection = connRO },
			needs([]string{unitsettingssvc.FieldConnection}, false),
		},
		{
			"names a repository", func(s *unitsettings.Settings) { s.CodeLocation.Repository = "acme/infra" },
			needs([]string{unitsettingssvc.FieldRepository}, false),
		},
		{
			"names a branch", func(s *unitsettings.Settings) { s.CodeLocation.Ref = "main" },
			needs([]string{unitsettingssvc.FieldRef}, false),
		},
		{
			"names all three",
			func(s *unitsettings.Settings) {
				s.CodeLocation.Connection = connRO
				s.CodeLocation.Repository = "acme/infra"
				s.CodeLocation.Ref = "main"
			},
			needs([]string{
				unitsettingssvc.FieldConnection, unitsettingssvc.FieldRepository, unitsettingssvc.FieldRef,
			}, false),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := settingsFor(newRig(t, false).unit)
			tc.mutate(&s)
			checkNeeds(t, unitsettingssvc.NeedsKeyed(&s), tc.want)
		})
	}
}

// TestPutRefusesCodeLocationChangesWithoutTheUseAction proves the layer of the
// service: a write that changes the repository, the connection or the branch
// fails without the use action, names the fields that triggered it, writes
// nothing and does not name the connection of the body. A write that keeps
// those fields, such as a change of only the pool, needs no such action.
func TestPutRefusesCodeLocationChangesWithoutTheUseAction(t *testing.T) {
	t.Parallel()

	const unavailable = "gitconn-0000000000000000000000000000ffff"

	cases := []struct {
		name   string
		setup  func(t *testing.T, r *rig) unitsettings.Settings
		fields []string
	}{
		{
			name: "another repository without a default connection",
			setup: func(t *testing.T, r *rig) unitsettings.Settings {
				t.Helper()
				s := settingsFor(r.unit)
				s.CodeLocation.Repository = "acme/secrets"

				return s
			},
			fields: []string{unitsettingssvc.FieldRepository},
		},
		{
			name: "another connection",
			setup: func(t *testing.T, r *rig) unitsettings.Settings {
				t.Helper()
				s := settingsFor(r.unit)
				s.CodeLocation.Connection = unavailable

				return s
			},
			fields: []string{unitsettingssvc.FieldConnection},
		},
		{
			name: "another branch",
			setup: func(t *testing.T, r *rig) unitsettings.Settings {
				t.Helper()
				s := settingsFor(r.unit)
				s.CodeLocation.Repository = "acme/infra"
				s.CodeLocation.Ref = "main"
				mustPut(t, r, s)
				s.CodeLocation.Ref = "release"

				return s
			},
			fields: []string{unitsettingssvc.FieldRef},
		},
		{
			name: "cleared connection",
			setup: func(t *testing.T, r *rig) unitsettings.Settings {
				t.Helper()
				s := settingsFor(r.unit)
				s.CodeLocation.Connection = connRO
				s.CodeLocation.Repository = "acme/infra"
				mustPut(t, r, s)
				s.CodeLocation.Connection = ""

				return s
			},
			fields: []string{unitsettingssvc.FieldConnection},
		},
		{
			name: "cleared repository and branch",
			setup: func(t *testing.T, r *rig) unitsettings.Settings {
				t.Helper()
				s := settingsFor(r.unit)
				s.CodeLocation.Repository = "acme/infra"
				s.CodeLocation.Ref = "main"
				mustPut(t, r, s)
				s.CodeLocation.Repository = ""
				s.CodeLocation.Ref = ""

				return s
			},
			fields: []string{unitsettingssvc.FieldRepository, unitsettingssvc.FieldRef},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkPutRefusal(t, tc.setup, tc.fields, unavailable)
		})
	}
}

// mustPut stores s as the settings of its unit.
func mustPut(t *testing.T, r *rig, s unitsettings.Settings) {
	t.Helper()

	if _, err := r.svc.Put(t.Context(), byAda(), &s, 0); err != nil {
		t.Fatal(err)
	}
}

// checkPutRefusal sends the settings of setup to the service without the use
// action, and checks that the service refuses the write and names the fields.
func checkPutRefusal(
	t *testing.T, setup func(t *testing.T, r *rig) unitsettings.Settings, fields []string, unavailable string,
) {
	t.Helper()

	r := newRig(t, false)
	s := setup(t, r)
	before := len(r.store.entries)
	r.authz.denied = map[identity.Action]bool{identity.ActionNamespaceUseGitHostConnection: true}

	_, err := r.svc.Put(t.Context(), byAda(), &s, int64(before))

	denied, ok := errors.AsType[*unitsettingssvc.DeniedError](err)
	if !ok || denied.Action != identity.ActionNamespaceUseGitHostConnection {
		t.Fatalf("Put = %v, want a denial of the use action", err)
	}

	if !slices.Equal(denied.Fields, fields) {
		t.Fatalf("denied fields = %v, want %v", denied.Fields, fields)
	}

	if strings.Contains(denied.Error(), unavailable) {
		t.Fatalf("denial text %q names the connection", denied.Error())
	}

	if len(r.store.entries) != before {
		t.Fatalf("a refused write wrote %d entries", len(r.store.entries)-before)
	}
}

// TestPutKeepingCodeLocationNeedsNoUseAction proves the service layer: a write
// that keeps the connection, repository and branch and changes only the pool
// succeeds without the use action.
func TestPutKeepingCodeLocationNeedsNoUseAction(t *testing.T) {
	t.Parallel()

	r := newRig(t, false)
	s := settingsFor(r.unit)
	s.CodeLocation.Repository = "acme/infra"
	s.CodeLocation.Ref = "main"

	if _, err := r.svc.Put(t.Context(), byAda(), &s, 0); err != nil {
		t.Fatal(err)
	}

	r.authz.denied = map[identity.Action]bool{identity.ActionNamespaceUseGitHostConnection: true}

	next := s
	next.Pool = poolJobs

	if _, err := r.svc.Put(t.Context(), byAda(), &next, 1); err != nil {
		t.Fatalf("Put of the pool until = %v, want nil", err)
	}

	if len(r.store.entries) != 2 {
		t.Fatalf("the store has %d entries, want 2", len(r.store.entries))
	}
}

// TestRequirementsNameTheFields checks that the requirement on the connection
// carries the fields that triggered it and that the other requirements name no
// fields.
func TestRequirementsNameTheFields(t *testing.T) {
	t.Parallel()

	r := newRig(t, false)
	reqs, err := unitsettingssvc.Needs{
		ConnectionFields: []string{unitsettingssvc.FieldRepository, unitsettingssvc.FieldRef},
		Steps:            true, Execution: false, Profile: "",
	}.Requirements(r.unit)
	if err != nil {
		t.Fatal(err)
	}

	want := []unitsettingssvc.Requirement{
		{
			Action: identity.ActionNamespaceUseGitHostConnection,
			Object: identity.NamespaceObject(r.unit.Namespace()),
			Fields: []string{unitsettingssvc.FieldRepository, unitsettingssvc.FieldRef},
		},
		{Action: identity.ActionUnitDefineSteps, Object: r.unit, Fields: nil},
	}

	if len(reqs) != len(want) {
		t.Fatalf("Requirements = %+v, want %+v", reqs, want)
	}

	for i := range reqs {
		if reqs[i].Action != want[i].Action || reqs[i].Object.String() != want[i].Object.String() ||
			!slices.Equal(reqs[i].Fields, want[i].Fields) {
			t.Errorf("Requirement %d = %+v, want %+v", i, reqs[i], want[i])
		}
	}
}

// TestResetRefusesCustomCodeLocationWithoutTheUseAction proves the service
// layer of the reset path: a removal that clears the connection, the repository
// or the branch needs the use action, names the fields and writes nothing.
// Removal test: set n.ConnectionFields to nil in NeedsReset, and Reset succeeds.
func TestResetRefusesCustomCodeLocationWithoutTheUseAction(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		setup  func(s *unitsettings.Settings)
		fields []string
	}{
		{
			name:   "connection",
			setup:  func(s *unitsettings.Settings) { s.CodeLocation.Connection = connRW },
			fields: []string{unitsettingssvc.FieldConnection},
		},
		{
			name:   "repository",
			setup:  func(s *unitsettings.Settings) { s.CodeLocation.Repository = "acme/infra" },
			fields: []string{unitsettingssvc.FieldRepository},
		},
		{
			name:   "branch",
			setup:  func(s *unitsettings.Settings) { s.CodeLocation.Ref = "main" },
			fields: []string{unitsettingssvc.FieldRef},
		},
		{
			name: "all three",
			setup: func(s *unitsettings.Settings) {
				s.CodeLocation.Connection = connRW
				s.CodeLocation.Repository = "acme/infra"
				s.CodeLocation.Ref = "main"
			},
			fields: []string{
				unitsettingssvc.FieldConnection, unitsettingssvc.FieldRepository, unitsettingssvc.FieldRef,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkResetRefusal(t, tc.setup, tc.fields)
		})
	}
}

// checkResetRefusal stores the settings of setup, then checks that Reset
// without the use action is refused with fields and keeps the record.
func checkResetRefusal(t *testing.T, setup func(s *unitsettings.Settings), fields []string) {
	t.Helper()

	r := newRig(t, false)
	s := settingsFor(r.unit)
	setup(&s)
	mustPut(t, r, s)
	r.authz.denied = map[identity.Action]bool{identity.ActionNamespaceUseGitHostConnection: true}

	err := r.svc.Reset(t.Context(), byAda(), r.unit, 1)

	denied, ok := errors.AsType[*unitsettingssvc.DeniedError](err)
	if !ok || denied.Action != identity.ActionNamespaceUseGitHostConnection {
		t.Fatalf("Reset = %v, want a denial of the use action", err)
	}

	if !slices.Equal(denied.Fields, fields) {
		t.Fatalf("denied fields = %v, want %v", denied.Fields, fields)
	}

	if strings.Contains(denied.Error(), connRW) {
		t.Fatalf("denial text %q names the connection", denied.Error())
	}

	if len(r.store.entries) != 1 {
		t.Fatalf("a refused reset wrote %d entries, want 1", len(r.store.entries))
	}
}

// TestResetWithoutCustomCodeLocationNeedsNoUseAction proves the service layer:
// a reset of a record that names no connection, repository or branch needs no
// use action, also when the record sets a directory and a pool.
func TestResetWithoutCustomCodeLocationNeedsNoUseAction(t *testing.T) {
	t.Parallel()

	for name, setup := range map[string]func(s *unitsettings.Settings){
		"no code location": func(s *unitsettings.Settings) { s.Pool = poolJobs },
		"directory only": func(s *unitsettings.Settings) {
			s.Pool = poolJobs
			s.CodeLocation.Directory = "stacks/net"
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, false)
			s := settingsFor(r.unit)
			setup(&s)
			mustPut(t, r, s)
			r.authz.denied = map[identity.Action]bool{identity.ActionNamespaceUseGitHostConnection: true}

			if err := r.svc.Reset(t.Context(), byAda(), r.unit, 1); err != nil {
				t.Fatalf("Reset = %v, want nil", err)
			}

			if len(r.store.entries) != 2 {
				t.Fatalf("the store has %d entries, want 2", len(r.store.entries))
			}
		})
	}
}

func TestResetAndDefaults(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)
	s := settingsFor(r.unit)
	s.Pool = poolJobs

	if _, err := r.svc.Put(t.Context(), byAda(), &s, 0); err != nil {
		t.Fatal(err)
	}

	if err := r.svc.Reset(t.Context(), byAda(), r.unit, 1); err != nil {
		t.Fatalf("Reset: %v", err)
	}

	d, err := r.svc.SetDefaults(t.Context(), poolDefaults(poolJobs), 0, entry())
	if err != nil || d.Pool != poolJobs || d.Version != 1 {
		t.Fatalf("SetDefaults = %+v, %v", d, err)
	}

	_, err = r.svc.SetDefaults(t.Context(), poolDefaults(poolSwp), 1, entry())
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

func poolDefaults(pool string) unitsettings.NamespaceDefaults {
	return unitsettings.NamespaceDefaults{
		Namespace: "acme", Pool: pool, ApplyTiming: "", ForbidTimingOverride: false, Version: 0, UpdatedAt: time.Time{},
	}
}

// TestPutRefusesAForbiddenTimingBeforeTheStore checks the layer of the service: the
// fake store does not check the override.
func TestPutRefusesAForbiddenTimingBeforeTheStore(t *testing.T) {
	t.Parallel()

	r := newRigWith(t, true, nil)
	r.store.defaults = poolDefaults("")
	r.store.defaults.ApplyTiming = unitsettings.ApplyPostMerge
	r.store.defaults.ForbidTimingOverride = true

	in := settingsFor(r.unit)
	in.ApplyTiming = unitsettings.ApplyPreMerge

	if _, err := r.svc.Put(t.Context(), byAda(), &in, 0); !errors.Is(err, unitsettings.ErrOverrideForbidden) {
		t.Fatalf("Put = %v, want ErrOverrideForbidden", err)
	}

	if len(r.store.entries) != 0 {
		t.Fatalf("the refused write reached the store: %+v", r.store.entries)
	}
}

// TestPreMergeNeedsAServerThatAppliesBeforeTheMerge checks the unit and the defaults,
// each on a server that can apply before the merge and on one that cannot.
func TestPreMergeNeedsAServerThatAppliesBeforeTheMerge(t *testing.T) {
	t.Parallel()

	for _, able := range []bool{false, true} {
		r := newRigWith(t, able, nil)

		var want error
		if !able {
			want = unitsettingssvc.ErrPreMergeUnavailable
		}

		in := settingsFor(r.unit)
		in.ApplyTiming = unitsettings.ApplyPreMerge

		if _, err := r.svc.Put(t.Context(), byAda(), &in, 0); !errors.Is(err, want) {
			t.Fatalf("able %t: Put = %v, want %v", able, err, want)
		}

		d := poolDefaults("")
		d.ApplyTiming = unitsettings.ApplyPreMerge

		if _, err := r.svc.SetDefaults(t.Context(), d, 0, entry()); !errors.Is(err, want) {
			t.Fatalf("able %t: SetDefaults = %v, want %v", able, err, want)
		}

		if wrote := len(r.store.entries) != 0; wrote != able {
			t.Fatalf("able %t: the store has %d audit entries", able, len(r.store.entries))
		}
	}
}

// collectionTiming returns defaults of the collection of the fake store.
func collectionTiming(timing unitsettings.ApplyTiming, forbid bool) unitsettings.CollectionDefaults {
	d := noCollection()
	d.ApplyTiming, d.ForbidTimingOverride = timing, forbid

	return d
}

// TestCollectionDefaultsAreStampedAndFenced checks that the service names the collection
// and the fence in the entry of the write, whatever the caller sent.
func TestCollectionDefaultsAreStampedAndFenced(t *testing.T) {
	t.Parallel()

	r := newRigWith(t, false, nil)
	d := collectionTiming(unitsettings.ApplyPostMerge, true)

	e := entry()
	e.Action, e.Object, e.ObjectID, e.Namespace = "forged", "other", "other", "beta"

	levels, err := r.svc.SetCollectionDefaults(t.Context(), &d, 0, e)
	if err != nil || levels.Collection.Version != 1 {
		t.Fatalf("SetCollectionDefaults = %+v, %v, want version 1", levels, err)
	}

	if len(r.store.entries) != 1 || len(r.store.fences) != 1 || r.store.fences[0].Namespace != "acme" {
		t.Fatalf("store got %d entries and the fences %+v, want one of acme", len(r.store.entries), r.store.fences)
	}

	got := r.store.entries[0]
	if got.Action != unitsettings.AuditActionCollectionDefaultsChanged || got.Namespace != "acme" ||
		got.Object != d.Collection.String() || got.ObjectID != "col-1" {
		t.Fatalf("entry = %+v, want the collection as the object", got)
	}

	read, err := r.svc.CollectionDefaults(t.Context(), d.Collection)
	if err != nil || read.Collection != levels.Collection {
		t.Fatalf("CollectionDefaults = %+v, %v, want %+v", read, err, levels)
	}
}

// TestCollectionDefaultsRefusals checks the refusals of the service. None reaches the
// store.
func TestCollectionDefaultsRefusals(t *testing.T) {
	t.Parallel()

	for _, able := range []bool{false, true} {
		r := newRigWith(t, able, nil)

		var want error
		if !able {
			want = unitsettingssvc.ErrPreMergeUnavailable
		}

		d := collectionTiming(unitsettings.ApplyPreMerge, false)
		if _, err := r.svc.SetCollectionDefaults(t.Context(), &d, 0, entry()); !errors.Is(err, want) {
			t.Fatalf("able %t: SetCollectionDefaults = %v, want %v", able, err, want)
		}

		if written := len(r.store.entries) == 1; written != able {
			t.Fatalf("able %t: the store holds %d entries", able, len(r.store.entries))
		}
	}

	r := newRigWith(t, true, nil)
	bad := collectionTiming("later", false)

	if _, err := r.svc.SetCollectionDefaults(t.Context(), &bad, 0, entry()); !errors.Is(err, unitsettings.ErrInvalid) {
		t.Fatalf("SetCollectionDefaults of an unknown timing = %v, want ErrInvalid", err)
	}

	if len(r.store.entries) != 0 {
		t.Fatal("the refused write reached the store")
	}
}

// TestPutRefusesATimingThatTheCollectionForbids checks the layer of the service: the fake
// store does not check the override of a unit.
func TestPutRefusesATimingThatTheCollectionForbids(t *testing.T) {
	t.Parallel()

	r := newRigWith(t, true, nil)
	r.store.collection = collectionTiming(unitsettings.ApplyPostMerge, true)

	in := settingsFor(r.unit)
	in.ApplyTiming = unitsettings.ApplyPreMerge

	_, err := r.svc.Put(t.Context(), byAda(), &in, 0)

	var override *unitsettings.OverrideError
	if !errors.As(err, &override) || override.Level != unitsettings.OriginCollectionDefault {
		t.Fatalf("Put = %v, want a refusal that names the collection", err)
	}

	if len(r.store.entries) != 0 {
		t.Fatal("the refused write reached the store")
	}
}

// TestPutRefusesAStaleApproval changes the default connection of the namespace
// between the check of the caller and the write.
func TestPutRefusesAStaleApproval(t *testing.T) {
	t.Parallel()

	r := newRig(t, true)

	var in unitsettings.Settings

	in.Unit = r.unit
	in.CodeLocation.Repository = "acme/infra"
	in.Approval = &unitsettings.Approval{Location: unitsettings.LocationOf(connRO, "acme/infra"), Attachments: nil}

	if _, err := r.svc.Put(t.Context(), byAda(), &in, 0); !errors.Is(err, unitsettings.ErrConflict) {
		t.Errorf("Put with an approval of the old connection = %v, want ErrConflict", err)
	}
}
