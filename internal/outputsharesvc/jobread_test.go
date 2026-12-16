package outputsharesvc_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

type liveJob struct {
	job.Store

	current job.Job
}

func (j *liveJob) Get(_ context.Context, id job.ID) (job.Job, error) {
	if id != j.current.ID {
		return job.Job{}, job.ErrNotFound
	}
	return j.current, nil
}

type currentUnits struct {
	inventory.Reader

	units map[string]inventory.Entry
}

func (u currentUnits) GetUnit(_ context.Context, id string) (inventory.Entry, error) {
	e, ok := u.units[id]
	if !ok {
		return inventory.Entry{}, inventory.ErrUnitNotFound
	}
	return e, nil
}

type readCollections struct {
	collection.Store
}

func (readCollections) GetCollection(_ context.Context, ref collection.Ref) (collection.Collection, error) {
	return collection.Collection{CreatedAt: time.Time{}, ID: "col-" + ref.Name.Key(), Ref: ref}, nil
}

type storedRules struct {
	outputshare.Store

	override *outputshare.Rule
	missing  bool
	calls    int
}

func (s *storedRules) Find(_ context.Context, p, c outputshare.Placement) (outputshare.Rule, error) {
	s.calls++
	if s.override != nil {
		return *s.override, nil
	}
	if s.missing || p.Unit.UnitID() != "ws-1" || c.Unit.UnitID() != "stk-2" {
		return outputshare.Rule{}, outputshare.ErrNoRule
	}
	return outputshare.Rule{
		CreatedAt: time.Time{},
		ID:        "rule-1",
		CreatedBy: "admin",
		Producer:  p.Unit,
		Consumer: outputshare.Consumer{
			Kind:      outputshare.ConsumerUnit,
			Namespace: c.Unit.Namespace(),
			ID:        c.Unit.UnitID(),
		},
	}, nil
}

type jobReadFixture struct {
	*checkerRig

	request outputshare.ReadRequest
	rules   *storedRules
	jobs    *liveJob
	units   currentUnits
}

func newJobReadFixture(t *testing.T) *jobReadFixture {
	t.Helper()
	req := personRequest(latestID, false)
	req.Caller.Credential = identity.CredentialJobToken
	req.Caller.TokenID = ""
	req.Caller.JobID = "job-1"
	now := time.UnixMilli(1_790_000_000_000)
	req.Caller.TokenExpiresAt = now.Add(time.Hour)
	consumer, err := identity.UnitObject("pulumi", "acme", "project/test")
	if err != nil {
		t.Fatal(err)
	}
	var j job.Job
	j.ID = "job-1"
	j.StartedBy = req.Caller.Subject
	j.State = job.StateRunning
	j.Spec.Unit = consumer.WithUnitID("stk-2")
	jobs := &liveJob{Store: nil, current: j}
	rules := &storedRules{Store: nil, missing: false, calls: 0, override: nil}
	units := currentUnits{Reader: nil, units: map[string]inventory.Entry{}}
	for _, u := range []*identity.Object{&req.Producer.Unit, &j.Spec.Unit} {
		var e inventory.Entry
		e.Name, e.Tool, e.Namespace, e.UnitID = u.UnitName(), u.Tool(), u.Namespace(), u.UnitID()
		units.units[e.UnitID] = e
	}
	collections, err := collection.NewService(
		collection.Config{Store: readCollections{Store: nil}, Namespaces: fakeNamespaces{}, Now: nil},
	)
	if err != nil {
		t.Fatal(err)
	}
	reads, err := outputsharesvc.NewJobReads(jobs, units, collections, rules)
	if err != nil {
		t.Fatal(err)
	}
	rig := newCheckerRig(t)
	rig.checker, err = outputsharesvc.NewChecker(outputsharesvc.CheckerConfig{
		Authorizer: rig.authz,
		States:     rig.states,
		Namespaces: rig.ns,
		Audit:      rig.audit,
		Logger:     slog.New(slog.DiscardHandler),
		Now:        func() time.Time { return now },
		JobReads:   reads,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &jobReadFixture{checkerRig: rig, request: req, rules: rules, jobs: jobs, units: units}
}

func TestJobReadRejectsAnotherNamespaceBeforeLookup(t *testing.T) {
	t.Parallel()
	f := newJobReadFixture(t)
	unit, err := identity.UnitObject("pulumi", "other", "project/test")
	if err != nil {
		t.Fatal(err)
	}
	f.jobs.current.Spec.Unit = unit.WithUnitID("stk-2")
	source := new(recordingSource)
	reader, err := outputsharesvc.NewReader(
		outputsharesvc.ReaderConfig{
			States:  f.states,
			Checker: f.checker,
			Sources: map[string]outputshare.Outputs{"opentofu": source},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	ns, err := reader.JobNamespace(t.Context(), f.request.Caller)
	if err != nil || ns != "other" {
		t.Fatalf("job namespace = %q, %v", ns, err)
	}
	_, err = reader.Read(t.Context(), f.request.Caller, f.request.Producer.Unit)
	if !errors.Is(err, outputshare.ErrUnknownProducer) || source.reads != 0 || f.states.calls != 0 ||
		f.rules.calls != 0 ||
		len(f.authz.calls) != 0 ||
		len(f.audit.entries) != 0 {
		t.Fatalf(
			"other namespace: %v, reads %d, states %d, rules %d, grants %v, entries %v",
			err,
			source.reads,
			f.states.calls,
			f.rules.calls,
			f.authz.calls,
			f.audit.entries,
		)
	}
}

func TestDirectJobReadRejectsAnotherNamespace(t *testing.T) {
	t.Parallel()
	f := newJobReadFixture(t)
	unit, err := identity.UnitObject("pulumi", "other", "project/test")
	if err != nil {
		t.Fatal(err)
	}
	f.jobs.current.Spec.Unit = unit.WithUnitID("stk-2")
	_, err = f.checker.CheckRead(t.Context(), f.request)
	if !errors.Is(err, outputshare.ErrUnknownProducer) || f.rules.calls != 0 || f.states.calls != 0 ||
		len(f.audit.entries) != 0 {
		t.Fatalf(
			"other namespace direct check: %v, rules %d, states %d, entries %v",
			err,
			f.rules.calls,
			f.states.calls,
			f.audit.entries,
		)
	}
}

func TestJobReadChecksStarterAndState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		edit     func(*jobReadFixture)
		check    string
		sentinel error
	}{
		{"missing grant", func(f *jobReadFixture) { f.authz.errs[identity.ActionUnitReadOutputs] = identity.ErrDenied }, outputshare.CheckGrant, identity.ErrDenied},
		{"secret value", func(f *jobReadFixture) { f.request.Secrets = true }, outputshare.CheckSecrets, identity.ErrDenied},
		{"no state", func(f *jobReadFixture) { f.states.state.ID = "" }, outputshare.CheckProducer, outputshare.ErrUnknownProducer},
		{"encrypted", func(f *jobReadFixture) { f.states.state.ClientEncrypted = true }, outputshare.CheckClientEncrypted, outputshare.ErrClientEncrypted},
		{"stale version", func(f *jobReadFixture) { f.request.Latest = "old" }, outputshare.CheckLatest, identity.ErrDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJobReadFixture(t)
			tc.edit(f)
			_, err := f.checker.CheckRead(t.Context(), f.request)
			wantDenial(t, err, tc.check, tc.sentinel)
			if len(f.audit.entries) != 1 || f.audit.entries[0].Outcome != audit.OutcomeDenied {
				t.Fatalf("audit = %v", f.audit.entries)
			}
		})
	}
}

func TestJobReadChecksBothCollectionIDs(t *testing.T) {
	t.Parallel()
	f := newJobReadFixture(t)
	for id, e := range f.units.units {
		e.Collection = "web"
		f.units.units[id] = e
	}
	f.rules.override = &outputshare.Rule{
		CreatedAt: time.Time{}, ID: "rule-web", CreatedBy: "admin",
		Producer: identity.CollectionObject("acme", "web").WithCollectionID("col-web"),
		Consumer: outputshare.Consumer{Kind: outputshare.ConsumerCollection, Namespace: "acme", ID: "col-web"},
	}
	if dec, err := f.checker.CheckRead(t.Context(), f.request); err != nil || dec.Rule != "rule-web" || dec.Secrets {
		t.Fatalf("collection decision = %+v, %v", dec, err)
	}
	e := f.units.units["stk-2"]
	e.Collection = "moved"
	f.units.units["stk-2"] = e
	_, err := f.checker.CheckRead(t.Context(), f.request)
	wantDenial(t, err, outputshare.CheckRule, identity.ErrDenied)
}

func TestJobReadChecksSelfGrant(t *testing.T) {
	t.Parallel()
	f := newJobReadFixture(t)
	f.jobs.current.Spec.Unit = f.request.Producer.Unit
	f.rules.missing = true
	if dec, err := f.checker.CheckRead(t.Context(), f.request); err != nil || dec.Rule != "" || dec.Secrets {
		t.Fatalf("self decision = %+v, %v", dec, err)
	}
	f.authz.errs[identity.ActionUnitReadOutputs] = identity.ErrDenied
	_, err := f.checker.CheckRead(t.Context(), f.request)
	wantDenial(t, err, outputshare.CheckGrant, identity.ErrDenied)
}

func TestJobReadChecksLiveStarter(t *testing.T) {
	t.Parallel()
	for _, edit := range []func(*jobReadFixture){
		func(f *jobReadFixture) { f.jobs.current.StartedBy = "someone-else" },
		func(f *jobReadFixture) { f.jobs.current.State = job.StateCanceled },
		func(f *jobReadFixture) { f.request.Caller.TokenExpiresAt = time.Time{} },
		func(f *jobReadFixture) { f.request.Caller.Credential = identity.CredentialAccessToken },
	} {
		f := newJobReadFixture(t)
		edit(f)
		_, err := f.checker.CheckRead(t.Context(), f.request)
		wantDenial(t, err, outputshare.CheckCaller, outputshare.ErrUnknownProducer)
		if f.rules.calls != 0 {
			t.Fatal("looked up a sharing rule for an invalid caller")
		}
	}
}
