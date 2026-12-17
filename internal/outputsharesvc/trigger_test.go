package outputsharesvc_test

import (
	"context"
	"errors"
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

	current trigger.Trigger
	record  trigger.SaverRecord
	gone    bool
	revoked string
}

func (s *triggerReads) Get(_ context.Context, ns namespace.Name, id trigger.ID) (trigger.Trigger, error) {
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
		(p.Subject != "alice" && p.Subject != "current") || p.Admin || p.TemporaryAdministrator {
		return identity.ErrDenied
	}
	return nil
}

func newTriggerRead(t *testing.T) (*jobReadFixture, *triggerReads) {
	t.Helper()
	f := newJobReadFixture(t)
	f.jobs.current.Source = job.SourceAPI
	f.jobs.current.Trigger = &job.TriggerRef{ID: "trg-1", Saver: "old"}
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
	f.reads.Triggers = check
	return f, s
}

func TestTriggerReadRechecksSaverAfterLoad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*triggerReads)
	}{
		{"saver gone", func(s *triggerReads) { s.gone = true }},
		{"reused subject", func(s *triggerReads) { s.record.ID = "prn-new" }},
		{"saver lost grant", func(s *triggerReads) { s.revoked = "current" }},
		{"caller lost grant", func(s *triggerReads) { s.revoked = "alice" }},
		{"another saver", func(s *triggerReads) { s.current.LastSaver = "other" }},
		{"missing stable ID", func(s *triggerReads) { s.current.LastSaverID, s.record.ID = "", "" }},
		{"wrong trigger", func(s *triggerReads) { s.current.ID = "other" }},
		{"wrong consumer", func(s *triggerReads) { s.current.Unit.ID = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, s := newTriggerRead(t)
			source := new(pinnedSource)
			source.state.ID = latestID
			source.after = func() { tc.change(s) }
			source.outputs = []outputshare.Output{{Name: "count", Secret: false, Value: []byte("1")}}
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
		})
	}
}

func TestTriggerReadAuthority(t *testing.T) {
	t.Parallel()
	f, s := newTriggerRead(t)
	f.jobs.current.Source = job.SourceTrigger
	f.jobs.current.StartedBy = identity.NamespaceServiceSubject("acme")
	f.request.Caller.Subject = f.jobs.current.StartedBy
	f.authz.errs[identity.ActionUnitReadOutputs] = identity.ErrDenied
	d, err := f.checker.CheckRead(t.Context(), f.request)
	if err != nil || d.Kind != outputshare.ReadByJob || d.Rule != "rule-1" || d.Secrets {
		t.Fatalf("automatic read = %+v, %v", d, err)
	}
	f.request.Attachment.Attachment = "att-1"
	if _, err = f.checker.CheckRead(t.Context(), f.request); !errors.Is(err, outputshare.ErrInvalid) {
		t.Fatal("attachment used trigger authority")
	}
	f.request.Attachment.Attachment = ""
	s.revoked = "current"
	if _, err = f.checker.CheckRead(t.Context(), f.request); !errors.Is(err, outputshare.ErrUnknownProducer) {
		t.Fatal("next read used stale grants")
	}
}

func TestTriggerReadRefusesInvalidJob(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*job.Job)
	}{
		{"missing reference", func(j *job.Job) { j.Source = job.SourceTrigger; j.Trigger = nil }},
		{"damaged reference", func(j *job.Job) { j.Trigger.Saver = "" }},
		{"manual caller as service", func(j *job.Job) { j.Source = job.SourceTrigger }},
		{"another namespace", func(j *job.Job) {
			j.Source = job.SourceSchedule
			j.StartedBy = identity.NamespaceServiceSubject("other")
		}},
		{"agent", func(j *job.Job) { j.Source = job.SourceAgent }},
		{"self-service", func(j *job.Job) { j.Source = job.SourceSelfService }},
		{"unknown start", func(j *job.Job) { j.Source = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _ := newTriggerRead(t)
			tc.change(&f.jobs.current)
			f.request.Caller.Subject = f.jobs.current.StartedBy
			_, err := f.checker.CheckRead(t.Context(), f.request)
			if !errors.Is(err, outputshare.ErrUnknownProducer) {
				t.Fatalf("invalid job: %v, want hidden refusal", err)
			}
		})
	}
}
