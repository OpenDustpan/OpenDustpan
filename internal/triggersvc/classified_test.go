package triggersvc_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/triggersvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/trigger/triggertest"
)

const (
	acme    = namespace.Name("acme")
	saver   = "user:ada"
	robotID = "prn-robot"
)

// classes answers the classification of each principal.
type classes struct {
	err        error
	classified bool
}

func (c classes) IsClassified(_ context.Context, id string) (bool, error) {
	if id != triggertest.SaverIDOf(saver) {
		return false, errStoreDown
	}

	return c.classified, c.err
}

// oneTrigger is a store that holds one trigger.
type oneTrigger struct {
	trigger.Store

	row trigger.Trigger
}

func (s oneTrigger) Get(context.Context, namespace.Name, trigger.ID) (trigger.Trigger, error) {
	return s.row, nil
}

type fences struct{}

func (fences) Fence(_ context.Context, ns namespace.Name) (namespace.Fence, error) {
	return namespace.Fence{Namespace: ns, FailoverVersion: 1}, nil
}

func savedTrigger(runAs string) trigger.Trigger {
	var row trigger.Trigger

	row.ID, row.Kind, row.Enabled = "trg-1", trigger.KindSchedule, true
	row.Unit = graph.Unit{Namespace: acme, Tool: "opentofu", ID: "ws-1"}
	row.Frequency.Preset = "daily"
	row.LastSaver, row.LastSaverID, row.RunAsID = saver, triggertest.SaverIDOf(saver), runAs

	return row
}

// TestClassifiedSaverStartsNoRun fires a trigger by hand. The saver check under
// the check of the classification takes each saver, so only the classification
// can refuse the start.
func TestClassifiedSaverStartsNoRun(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		want   error
		runAs  string
		state  classes
		starts int
	}{
		"a person":                        {state: classes{classified: false, err: nil}, starts: 1, runAs: "", want: nil},
		"a classified saver":              {state: classes{classified: true, err: nil}, starts: 0, runAs: "", want: trigger.ErrSaverClassified},
		"a classification with no answer": {state: classes{classified: false, err: errStoreDown}, starts: 0, runAs: "", want: errStoreDown},
		"a run-as principal":              {state: classes{classified: true, err: nil}, starts: 1, runAs: robotID, want: nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			doubles, starts := triggertest.NewDoubles(), triggertest.NewRecorder()

			check, err := triggersvc.RefuseClassified(doubles, tc.state)
			if err != nil {
				t.Fatalf("saver check: %v", err)
			}

			err = check.StillHolds(t.Context(), savedTrigger(tc.runAs))
			checkSaverResult(t, "saver flag check", err, tc.want, tc.state)

			d, err := trigger.NewDispatcher(trigger.DispatcherConfig{
				Follows: nil, Store: oneTrigger{Store: nil, row: savedTrigger(tc.runAs)}, Starter: starts,
				Savers: check, Units: doubles, Audit: doubles, Fences: fences{}, Versions: doubles, Now: nil,
			})
			if err != nil {
				t.Fatalf("dispatcher: %v", err)
			}

			_, err = d.Manual(t.Context(), triggertest.ActorOf("user:grace"), manualFire())
			checkSaverResult(t, "start", err, tc.want, tc.state)

			if n := len(starts.Starts()); n != tc.starts {
				t.Errorf("starts = %d, want %d", n, tc.starts)
			}

			checkRefusals(t, doubles.Refusals(acme), 1-tc.starts, refusalText(tc.state))
		})
	}
}

func checkSaverResult(t *testing.T, step string, err, want error, state classes) {
	t.Helper()
	if !errors.Is(err, want) || !wantFault(err, state) {
		t.Errorf("%s = %v, want %v", step, err, want)
	}
}

func manualFire() trigger.ManualRequest {
	var in trigger.ManualRequest

	in.Namespace, in.Trigger, in.Now, in.Reason = acme, "trg-1", time.UnixMilli(1_700_000_000_000), "by hand"
	in.Location = job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""}
	in.Request.Channel = audit.ChannelAPI

	return in
}

// wantFault reports whether err fits the read of state: a read that failed is a
// fault and no missing permission, and a classified saver is a denial.
func wantFault(err error, state classes) bool {
	return errors.Is(err, trigger.ErrSaverUnread) == (state.err != nil) &&
		errors.Is(err, identity.ErrDenied) == (err != nil && state.err == nil)
}

// refusalText returns the reason of the entry of a refused start.
func refusalText(state classes) string {
	if state.err != nil {
		return "the classification of the last saver of the trigger cannot be read"
	}

	return "a classification made the last saver of the trigger a service principal"
}

// checkRefusals wants n denied entries with the reason.
func checkRefusals(t *testing.T, got []audit.Entry, n int, reason string) {
	t.Helper()

	if len(got) != n {
		t.Fatalf("refusals = %+v, want %d", got, n)
	}

	for i := range got {
		if got[i].Outcome != audit.OutcomeDenied || got[i].Reason != reason {
			t.Errorf("refusal = %+v, want a denied entry with the reason %q", got[i], reason)
		}
	}
}

// TestClassifiedAuthorSavesNothing proves that the check of a save refuses the
// author also when the trigger has a run-as principal, and that it needs both
// ports.
func TestClassifiedAuthorSavesNothing(t *testing.T) {
	t.Parallel()

	doubles := triggertest.NewDoubles()

	for _, runAs := range []string{"", robotID} {
		for state, want := range map[classes]error{
			{classified: true, err: nil}:           trigger.ErrSaverClassified,
			{classified: false, err: errStoreDown}: errStoreDown,
			{classified: false, err: nil}:          nil,
		} {
			check, err := triggersvc.RefuseClassified(doubles, state)
			if err != nil {
				t.Fatalf("saver check: %v", err)
			}

			err = check.CheckSave(t.Context(), savedTrigger(runAs))
			if !errors.Is(err, want) || !wantFault(err, state) {
				t.Errorf("save with the run-as principal %q and %+v = %v, want %v", runAs, state, err, want)
			}
		}
	}

	_, err := triggersvc.RefuseClassified(nil, classes{classified: false, err: nil})
	if !errors.Is(err, trigger.ErrInvalid) {
		t.Errorf("a check with no saver check = %v, want ErrInvalid", err)
	}

	if _, err := triggersvc.RefuseClassified(doubles, nil); !errors.Is(err, trigger.ErrInvalid) {
		t.Errorf("a check with no classes = %v, want ErrInvalid", err)
	}
}

// TestClassifiedSaverKeepsItsRecord proves that the resolver, which the output
// reads of a running job use, still answers a saver that is a service principal
// now.
func TestClassifiedSaverKeepsItsRecord(t *testing.T) {
	t.Parallel()

	p := person("user:ann")
	p.Kind = principal.KindService

	resolver := triggersvc.SaverRecords{Records: &records{RecordStore: nil, p: p, err: nil}}

	got, err := resolver.Saver(t.Context(), "user:ann")
	if err != nil || got.ID != "prn-1" || got.Principal.Kind != identity.KindService {
		t.Errorf("saver = %+v, %v; want the record", got, err)
	}
}
