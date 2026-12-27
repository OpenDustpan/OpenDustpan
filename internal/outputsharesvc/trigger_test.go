package outputsharesvc_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/trigger"
)

type triggerReads struct {
	trigger.Store
	identity.Authorizer

	gets    int
	current trigger.Trigger
	record  trigger.SaverRecord
	gone    bool
	revoked string
	// allowed is one more subject that holds the read action.
	allowed string
	// getErr is the error of each Get.
	getErr error
}

func (s *triggerReads) Get(_ context.Context, ns namespace.Name, id trigger.ID) (trigger.Trigger, error) {
	s.gets++
	if s.getErr != nil {
		return trigger.Trigger{}, s.getErr
	}
	if ns != "acme" || id != "trg-1" {
		return trigger.Trigger{}, trigger.ErrNotFound
	}
	return s.current, nil
}

func (s *triggerReads) Saver(_ context.Context, subject string) (trigger.SaverRecord, error) {
	if s.gone || subject != s.record.Principal.Subject {
		return trigger.SaverRecord{}, trigger.ErrSaverGone
	}
	return s.record, nil
}

func (s *triggerReads) Authorize(_ context.Context, p identity.Principal, a identity.Action, u identity.Object) error {
	if a != identity.ActionUnitReadOutputs || u != producerAcme().Unit || p.Subject == s.revoked ||
		(p.Subject != "alice" && p.Subject != "current" && (s.allowed == "" || p.Subject != s.allowed)) || p.Admin || p.TemporaryAdministrator {
		return identity.ErrDenied
	}
	return nil
}

func newTriggerRead(t *testing.T) (*jobReadFixture, *triggerReads) {
	t.Helper()
	s := new(triggerReads)
	s.current.ID = "trg-1"
	s.current.Kind = trigger.KindFollows
	s.current.Enabled = true
	s.current.Unit = graph.Unit{Namespace: "acme", Tool: "pulumi", ID: "stk-2"}
	s.current.Source = graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-1"}
	s.current.LastSaver, s.current.LastSaverID = "current", "prn-1"
	s.record.Principal.Subject, s.record.ID = "current", "prn-1"
	check, err := trigger.NewOutputReadCheck(s, s, s)
	if err != nil {
		t.Fatal(err)
	}
	f := newJobReadFixtureWith(t, check)
	f.jobs.current.Source = job.SourceAPI
	f.jobs.current.Trigger = &job.TriggerRef{ID: "trg-1", Saver: "old"}
	return f, s
}

func TestTriggerReadRechecksSaverAfterLoad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*triggerReads)
		class  string
	}{
		{"saver gone", func(s *triggerReads) { s.gone = true }, classSaverGone},
		{"reused subject", func(s *triggerReads) { s.record.ID = "prn-new" }, classSaverGone},
		{"saver lost grant", func(s *triggerReads) { s.revoked = "current" }, classGrant},
		{"caller lost grant", func(s *triggerReads) { s.revoked = "alice" }, classGrant},
		{"another saver", func(s *triggerReads) { s.current.LastSaver = "other" }, classSaverGone},
		{"missing stable ID", func(s *triggerReads) { s.current.LastSaverID, s.record.ID = "", "" }, classStore},
		{"wrong trigger", func(s *triggerReads) { s.current.ID = "other" }, classStore},
		{"wrong consumer", func(s *triggerReads) { s.current.Unit.ID = "other" }, classStore},
		{"trigger gone", func(s *triggerReads) { s.getErr = trigger.ErrNotFound }, classTriggerGone},
		{"store error", func(s *triggerReads) { s.getErr = errStoreDown }, classStore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, s := newTriggerRead(t)
			source := new(pinnedSource)
			source.state.ID = latestID
			source.after = func() { tc.change(s) }
			source.outputs = []outputshare.Output{
				{Name: "count", Secret: false, Value: []byte("1"), HoldsSecret: false},
			}
			reader, err := outputsharesvc.NewReader(outputsharesvc.ReaderConfig{
				States: f.states, Checker: f.checker, Sources: map[string]outputshare.Outputs{"opentofu": source},
			})
			if err != nil {
				t.Fatal(err)
			}
			got, err := reader.Read(t.Context(), f.request.Caller, f.request.Producer.Unit)
			if !errors.Is(err, outputshare.ErrUnknownProducer) || len(got.Outputs) != 0 ||
				strings.Contains(err.Error(), "current") {
				t.Fatalf("read = %v, want hidden refusal", err)
			}
			checkPinnedCounts(t, f, source)
			e := f.audit.entries[0]
			if e.Outcome != audit.OutcomeDenied || e.JobID != "job-1" ||
				!strings.Contains(e.Reason, outputshare.CheckGrant) || strings.Contains(e.Reason, "current") {
				t.Fatal("want one grant denial for the job")
			}
			checkClass(t, e.Reason, tc.class)
		})
	}
}

func TestTriggerReadAuthority(t *testing.T) {
	t.Parallel()
	// A trigger job starts only by a manual fire. Its read follows the
	// trigger and the grants of its caller.
	f, s := newTriggerRead(t)
	f.request.Loaded = []outputshare.OutputName{{Name: "count", Secret: false}}
	d, err := f.checker.CheckRead(t.Context(), &f.request)
	if err != nil || d.Kind != outputshare.ReadByJob || !slices.Equal(d.Rules, []outputshare.ID{"rule-1"}) ||
		d.Secrets {
		t.Fatalf("read of a manual trigger job = %+v, %v", d, err)
	}
	f.request.Attachment.Attachment = "att-1"
	if _, err = f.checker.CheckRead(t.Context(), &f.request); !errors.Is(err, outputshare.ErrInvalid) {
		t.Fatal("attachment used trigger authority")
	}
	f.request.Attachment.Attachment = ""
	s.revoked = "current"
	if _, err = f.checker.CheckRead(t.Context(), &f.request); !errors.Is(err, outputshare.ErrUnknownProducer) {
		t.Fatal("next read used stale grants")
	}
}

func TestTriggerReadRefusesInvalidJob(t *testing.T) {
	t.Parallel()
	service := identity.NamespaceServiceSubject("acme")
	for _, tc := range []struct {
		name   string
		change func(*job.Job, *triggerReads)
	}{
		{"missing reference", func(j *job.Job, _ *triggerReads) { j.Source = job.SourceTrigger; j.Trigger = nil }},
		{"damaged reference", func(j *job.Job, _ *triggerReads) { j.Trigger.Saver = "" }},
		{"manual caller as service", func(j *job.Job, _ *triggerReads) { j.Source = job.SourceTrigger }},
		{"another namespace", func(j *job.Job, _ *triggerReads) {
			j.Source = job.SourceSchedule
			j.StartedBy = identity.NamespaceServiceSubject("other")
		}},
		{"agent", func(j *job.Job, _ *triggerReads) { j.Source = job.SourceAgent }},
		{"self-service", func(j *job.Job, _ *triggerReads) { j.Source = job.SourceSelfService }},
		{"unknown start", func(j *job.Job, _ *triggerReads) { j.Source = "" }},
		// The authorizer allows the service, so only the start check of a
		// manual job can refuse it.
		{"manual start by the service", func(j *job.Job, s *triggerReads) {
			j.Source = job.SourceAPI
			j.StartedBy = service
			s.allowed = service
		}},
		// The checker authorizer allows every action, so only the service
		// start can make this job a trigger job and refuse it.
		{"schedule start by the service without a trigger", func(j *job.Job, s *triggerReads) {
			j.Source = job.SourceSchedule
			j.StartedBy = service
			j.Trigger = nil
			s.allowed = service
		}},
		// No principal that the server makes starts a trigger job. A job
		// that the removed namespace service principal started reads nothing,
		// also when the authorizer allows the subject.
		{"trigger start by the removed service principal", func(j *job.Job, s *triggerReads) {
			j.Source = job.SourceTrigger
			j.StartedBy = service
			s.allowed = service
		}},
		{"schedule start by the removed service principal", func(j *job.Job, s *triggerReads) {
			j.Source = job.SourceSchedule
			j.StartedBy = service
			s.allowed = service
		}},
		{"forge start by the service without a trigger", func(j *job.Job, s *triggerReads) {
			j.Source = job.SourceForge
			j.StartedBy = service
			j.Trigger = nil
			s.allowed = service
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, s := newTriggerRead(t)
			tc.change(&f.jobs.current, s)
			f.request.Caller.Subject = f.jobs.current.StartedBy
			_, err := f.checker.CheckRead(f.claimContext(t.Context(), t), &f.request)
			if !errors.Is(err, outputshare.ErrUnknownProducer) {
				t.Fatalf("invalid job: %v, want hidden refusal", err)
			}
			if len(f.audit.entries) != 1 || f.audit.entries[0].Outcome != audit.OutcomeDenied {
				t.Fatal("want one denied audit entry")
			}
			checkClass(t, f.audit.entries[0].Reason, classStart)
		})
	}
}

// The classes of a refused trigger read in the audit entry.
const (
	classStart       = "the job has no valid trigger start"
	classTriggerGone = "the trigger of the job is gone"
	classSaverGone   = "the last saver of the trigger is gone"
	classRunAs       = "the run-as principal of the trigger does not allow the read"
	classGrant       = "a grant for the read is missing"
	classStore       = "the trigger check could not complete"
)

var errStoreDown = errors.New("store down")

// checkClass checks that reason names the class want and no other class.
func checkClass(t *testing.T, reason, want string) {
	t.Helper()
	for _, c := range []string{classStart, classTriggerGone, classSaverGone, classRunAs, classGrant, classStore} {
		if strings.Contains(reason, c) != (c == want) {
			t.Fatalf("audit reason %q, want class %q", reason, want)
		}
	}
}
