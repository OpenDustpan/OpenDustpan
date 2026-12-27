package outputsharesvc_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/trigger"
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

	err      error
	override *outputshare.Rule
	// all replaces the answer when it is not nil.
	all     []outputshare.Rule
	missing bool
	calls   int
}

func (s *storedRules) Find(_ context.Context, p, c outputshare.Placement) ([]outputshare.Rule, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	if s.all != nil {
		return s.all, nil
	}
	if s.override != nil {
		return []outputshare.Rule{*s.override}, nil
	}
	if s.missing || p.Unit.UnitID() != "ws-1" || c.Unit.UnitID() != "stk-2" {
		return nil, outputshare.ErrNoRule
	}
	return []outputshare.Rule{{
		CreatedAt: time.Time{},
		ID:        "rule-1",
		CreatedBy: "admin",
		Producer:  p.Unit,
		Consumer: outputshare.Consumer{
			Kind:      outputshare.ConsumerUnit,
			Namespace: c.Unit.Namespace(),
			ID:        c.Unit.UnitID(),
		},
		Shares:  outputshare.AllPlain(),
		Version: 1,
	}}, nil
}

type jobReadFixture struct {
	*checkerRig

	reads   *outputsharesvc.JobReads
	request outputshare.ReadRequest
	rules   *storedRules
	jobs    *liveJob
	units   currentUnits
	clock   *moveClock
	logs    *bytes.Buffer
}

// moveClock is a clock that a test moves forward.
type moveClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *moveClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *moveClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

func newJobReadFixture(t *testing.T) *jobReadFixture {
	t.Helper()
	return newJobReadFixtureWith(t, nil)
}

// newJobReadFixtureWith builds the fixture with the saver check triggers.
func newJobReadFixtureWith(t *testing.T, triggers *trigger.OutputReadCheck) *jobReadFixture {
	t.Helper()
	req := personRequest(latestID, false)
	req.Caller.Credential = identity.CredentialJobToken
	req.Caller.TokenID = ""
	req.Caller.JobID = "job-1"
	now := time.UnixMilli(1_790_000_000_000)
	clock := &moveClock{mu: sync.Mutex{}, at: now}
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
	rules := &storedRules{Store: nil, err: nil, missing: false, calls: 0, override: nil, all: nil}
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
	reads, err := outputsharesvc.NewJobReads(jobs, units, collections, rules, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	reads = reads.WithTriggers(triggers, nil)
	rig, logs := newCheckerRig(t), new(bytes.Buffer)
	rig.checker, err = outputsharesvc.NewChecker(outputsharesvc.CheckerConfig{
		Authorizer: rig.authz,
		States:     rig.states,
		Namespaces: rig.ns,
		Audit:      rig.audit,
		Logger:     slog.New(slog.NewTextHandler(logs, nil)),
		Now:        clock.Now,
		JobReads:   reads,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &jobReadFixture{
		reads: reads, checkerRig: rig, request: req, rules: rules, jobs: jobs, units: units, clock: clock, logs: logs,
	}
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
	err = reader.JobScope(t.Context(), f.request.Caller, "acme", "ws-1")
	if !errors.Is(err, outputshare.ErrUnknownProducer) {
		t.Fatalf("job scope = %v, want ErrUnknownProducer", err)
	}
	wantJobRefusal(t, f, jobRefusalWant{scope: "acme", path: "acme", unitID: "ws-1", check: outputshare.CheckCaller})
	if err = reader.JobScope(t.Context(), f.request.Caller, "other", "stk-9"); err != nil {
		t.Fatalf("job scope of the job namespace = %v", err)
	}
	_, err = reader.Read(t.Context(), f.request.Caller, f.request.Producer.Unit)
	if !errors.Is(err, outputshare.ErrUnknownProducer) || source.reads != 0 || f.states.calls != 0 ||
		f.rules.calls != 0 ||
		len(f.authz.calls) != 0 {
		t.Fatalf(
			"other namespace: %v, reads %d, states %d, rules %d, grants %v",
			err,
			source.reads,
			f.states.calls,
			f.rules.calls,
			f.authz.calls,
		)
	}
	// The budget of the job holds the second entry back and keeps its count.
	if len(f.audit.entries) != 1 {
		t.Fatalf("entries after the second refusal: %+v", f.audit.entries)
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
	_, err = f.checker.CheckRead(t.Context(), &f.request)
	if !errors.Is(err, outputshare.ErrUnknownProducer) || f.rules.calls != 0 || f.states.calls != 0 {
		t.Fatalf(
			"other namespace direct check: %v, rules %d, states %d",
			err,
			f.rules.calls,
			f.states.calls,
		)
	}
	wantJobRefusal(t, f, jobRefusalWant{scope: "acme", path: "acme", unitID: "ws-1", check: outputshare.CheckCaller})
}

// TestJobRefusalScope checks where the entry of a job refusal goes: the path
// namespace when it exists, else the namespace of the job, else the
// installation. A path value that fails its check never reaches the entry.
func TestJobRefusalScope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, jobNamespace, path, unitID, wantScope, wantPath, wantID string
	}{
		{"path namespace", "other", "acme", "ws-1", "acme", "acme", "ws-1"},
		{"job namespace", "acme", "missing", "ws-1", "acme", "missing", "ws-1"},
		{"installation", "other", "missing", "ws-1", "@server", "missing", "ws-1"},
		{"hostile path", "acme", "Acme\nforged", "ws-1\r\nx", "acme", "(invalid)", "(invalid)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJobReadFixture(t)
			unit, err := identity.UnitObject("pulumi", namespace.Name(tc.jobNamespace), "project/test")
			if err != nil {
				t.Fatal(err)
			}
			f.jobs.current.Spec.Unit = unit.WithUnitID("stk-2")
			reader, err := outputsharesvc.NewReader(outputsharesvc.ReaderConfig{
				States: f.states, Checker: f.checker,
				Sources: map[string]outputshare.Outputs{"opentofu": new(recordingSource)},
			})
			if err != nil {
				t.Fatal(err)
			}
			path, id := tc.path, tc.unitID
			want := jobRefusalWant{
				scope:  tc.wantScope,
				path:   tc.wantPath,
				unitID: tc.wantID,
				check:  outputshare.CheckCaller,
			}
			if tc.jobNamespace == "acme" {
				reader.JobRefusal(t.Context(), f.request.Caller, path, id, outputshare.CheckProducer)
				want.check = outputshare.CheckProducer
				wantJobRefusal(t, f, want)
				return
			}
			err = reader.JobScope(t.Context(), f.request.Caller, path, id)
			if !errors.Is(err, outputshare.ErrUnknownProducer) {
				t.Fatalf("job scope = %v", err)
			}
			wantJobRefusal(t, f, want)
		})
	}
}

// jobRefusalWant is the entry that wantJobRefusal requires.
type jobRefusalWant struct {
	scope, path, unitID, check string
}

// wantJobRefusal requires one denied entry in want.scope that names the job,
// the path namespace, the unit ID and the check, and no detail of the
// producer.
func wantJobRefusal(t *testing.T, f *jobReadFixture, want jobRefusalWant) {
	t.Helper()
	f.audit.mu.Lock()
	defer f.audit.mu.Unlock()
	if len(f.audit.entries) != 1 {
		t.Fatalf("entries = %+v, want one", f.audit.entries)
	}
	e := f.audit.entries[0]
	if err := e.Validate(); err != nil {
		t.Fatalf("entry %+v: %v", e, err)
	}
	if e.Namespace.String() != want.scope || e.Outcome != audit.OutcomeDenied || e.JobID != "job-1" ||
		e.Object != "unit:"+want.path+"/"+want.unitID {
		t.Fatalf("job refusal entry: %+v", e)
	}
	for _, part := range []string{
		"check " + want.check + " ", "job job-1", "unit " + want.unitID, "namespace " + want.path,
	} {
		if !strings.Contains(e.Reason, part) {
			t.Fatalf("reason %q has no %q", e.Reason, part)
		}
	}
	for _, producer := range []string{"opentofu", "project"} {
		if strings.Contains(e.Reason, producer) {
			t.Fatalf("reason %q names the producer", e.Reason)
		}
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
			_, err := f.checker.CheckRead(t.Context(), &f.request)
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
		Shares:   outputshare.AllPlain(), Version: 1,
	}
	f.request.Loaded = []outputshare.OutputName{{Name: "count", Secret: false}}
	dec, err := f.checker.CheckRead(t.Context(), &f.request)
	if err != nil || !slices.Equal(dec.Rules, []outputshare.ID{"rule-web"}) || dec.Secrets {
		t.Fatalf("collection decision = %+v, %v", dec, err)
	}
	e := f.units.units["stk-2"]
	e.Collection = "moved"
	f.units.units["stk-2"] = e
	_, err = f.checker.CheckRead(t.Context(), &f.request)
	wantDenial(t, err, outputshare.CheckRule, identity.ErrDenied)
}

func TestJobReadChecksSelfGrant(t *testing.T) {
	t.Parallel()
	f := newJobReadFixture(t)
	f.jobs.current.Spec.Unit = f.request.Producer.Unit
	f.rules.missing = true
	if dec, err := f.checker.CheckRead(t.Context(), &f.request); err != nil || len(dec.Rules) != 0 || dec.Secrets ||
		!dec.Shares("any") {
		t.Fatalf("self decision = %+v, %v", dec, err)
	}
	f.authz.errs[identity.ActionUnitReadOutputs] = identity.ErrDenied
	_, err := f.checker.CheckRead(t.Context(), &f.request)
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
		_, err := f.checker.CheckRead(t.Context(), &f.request)
		wantDenial(t, err, outputshare.CheckCaller, outputshare.ErrUnknownProducer)
		if f.rules.calls != 0 {
			t.Fatal("looked up a sharing rule for an invalid caller")
		}
	}
}

// TestRecordJobRefusalWithoutAPathNamespace records a refusal of a route that
// names the unit by its ID alone. The entry goes to the namespace of the job.
// A principal that is not a job gets no entry.
func TestRecordJobRefusalWithoutAPathNamespace(t *testing.T) {
	t.Parallel()
	f := newJobReadFixture(t)
	f.checker.RecordJobRefusal(
		t.Context(),
		personRequest(latestID, false).Caller,
		"",
		"ws-nosuch",
		outputshare.CheckProducer,
	)
	if len(f.audit.entries) != 0 {
		t.Fatalf("a person got a job refusal entry: %+v", f.audit.entries)
	}
	f.checker.RecordJobRefusal(t.Context(), f.request.Caller, "", "ws-nosuch", outputshare.CheckProducer)
	wantJobRefusal(t, f, jobRefusalWant{
		scope: "acme", path: "(unknown)", unitID: "ws-nosuch", check: outputshare.CheckProducer,
	})
}

func TestTriggerReadWithoutSaverCheck(t *testing.T) {
	t.Parallel()
	f := newJobReadFixture(t)
	f.jobs.current.Source = job.SourceAPI
	f.jobs.current.Trigger = &job.TriggerRef{ID: "trg-1", Saver: "old"}
	_, err := f.checker.CheckRead(t.Context(), &f.request)
	if !errors.Is(err, outputshare.ErrUnknownProducer) || len(f.audit.entries) != 1 ||
		f.audit.entries[0].Outcome != audit.OutcomeDenied {
		t.Fatal("want one hidden denial when the saver check is unavailable")
	}
}

// TestJobReadNamesEachRule proves that the decision and the audit entry name
// each rule that matches, ordered by ID, and no rule of another consumer.
func TestJobReadNamesEachRule(t *testing.T) {
	t.Parallel()

	f := newJobReadFixture(t)
	producer := f.request.Producer.Unit
	ns := producer.Namespace()
	rule := func(id outputshare.ID, consumer outputshare.Consumer) outputshare.Rule {
		return outputshare.Rule{
			CreatedAt: time.Time{}, ID: id, CreatedBy: "admin", Producer: producer, Consumer: consumer,
			Shares: outputshare.AllPlain(), Version: 1,
		}
	}
	f.rules.all = []outputshare.Rule{
		rule("rule-c", outputshare.Consumer{Kind: outputshare.ConsumerNamespace, Namespace: ns, ID: ""}),
		rule("rule-b", outputshare.Consumer{Kind: outputshare.ConsumerUnit, Namespace: ns, ID: "stk-other"}),
		rule("rule-a", outputshare.Consumer{Kind: outputshare.ConsumerUnit, Namespace: ns, ID: "stk-2"}),
	}

	f.request.Loaded = []outputshare.OutputName{{Name: "count", Secret: false}}

	dec, err := f.checker.CheckRead(t.Context(), &f.request)
	if err != nil {
		t.Fatalf("CheckRead: %v", err)
	}

	if want := []outputshare.ID{"rule-a", "rule-c"}; !slices.Equal(dec.Rules, want) {
		t.Errorf("Rules = %q, want %q", dec.Rules, want)
	}

	if len(f.audit.entries) != 1 || changeText(&f.audit.entries[0], "rules") != "rule-a\nrule-c" ||
		changeText(&f.audit.entries[0], "outputs") != `"count" rule-a,rule-c` {
		t.Errorf("entries = %+v, want one entry with the changes outputs and rules", f.audit.entries)
	}

	f.rules.all = f.rules.all[1:2]
	_, err = f.checker.CheckRead(t.Context(), &f.request)
	wantDenial(t, err, outputshare.CheckRule, identity.ErrDenied)
}
