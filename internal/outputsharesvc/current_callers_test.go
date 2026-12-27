package outputsharesvc_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// TestOutputReadChecksCurrentCallers changes a caller while the outputs load.
// The request has read the callers before, as the check of a route does. The
// last check must see the change, for a job with and without a trigger.
func TestOutputReadChecksCurrentCallers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		trigger bool
		during  func(*jobReadFixture, *manualMembers)
		allowed bool
	}{
		{"unchanged", false, func(*jobReadFixture, *manualMembers) {}, true},
		{"starter leaves the group", false, func(_ *jobReadFixture, m *manualMembers) { m.removed = "alice" }, false},
		{"starter is disabled", false, func(_ *jobReadFixture, m *manualMembers) { m.disabled = "alice" }, false},
		{"another principal has the subject", false, replaceStarter, false},
		{"no starter ID", false, func(f *jobReadFixture, _ *manualMembers) { f.jobs.current.StartedByID = "" }, false},
		{"unchanged trigger job", true, func(*jobReadFixture, *manualMembers) {}, true},
		{"caller of a trigger job is disabled", true, func(_ *jobReadFixture, m *manualMembers) { m.disabled = "alice" }, false},
		{"saver is disabled", true, func(_ *jobReadFixture, m *manualMembers) { m.disabled = "current" }, false},
		{"another principal has the subject of a trigger job", true, replaceStarter, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := access.WithRequestCache(t.Context())
			f, members := manualFixture(ctx, t, "")
			if !tc.trigger {
				f.jobs.current.Source, f.jobs.current.Trigger = job.SourceAPI, nil
			}
			source := new(pinnedSource)
			source.state.ID = latestID
			source.outputs = []outputshare.Output{{
				Name: "canary", Secret: false, HoldsSecret: false, Value: []byte("731"),
			}}
			source.after = func() { tc.during(f, members) }
			reader, err := outputsharesvc.NewReader(outputsharesvc.ReaderConfig{
				States: f.states, Checker: f.checker, Sources: map[string]outputshare.Outputs{"opentofu": source},
			})
			if err != nil {
				t.Fatal(err)
			}
			got, err := reader.Read(ctx, f.request.Caller, f.request.Producer.Unit)
			if source.reads != 1 {
				t.Fatalf("checkpoint loads = %d, want 1", source.reads)
			}
			if tc.allowed != (err == nil) || tc.allowed != (len(got.Outputs) == 1) {
				t.Fatalf("read = %+v, %v, want allowed %t", got, err, tc.allowed)
			}
		})
	}
}

func replaceStarter(f *jobReadFixture, _ *manualMembers) { f.jobs.current.StartedByID = "prn-before" }
