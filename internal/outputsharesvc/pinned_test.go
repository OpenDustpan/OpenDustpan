package outputsharesvc_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

type pinnedSource struct {
	recordingSource

	state    outputshare.State
	stateErr error
	after    func()
}

func (s *pinnedSource) LatestOutput(context.Context, identity.Object) (outputshare.State, bool, error) {
	return s.state, true, s.stateErr
}

func (s *pinnedSource) PinnedOutputs(ctx context.Context, u identity.Object, id string) ([]outputshare.Output, error) {
	s.after()
	return s.Outputs(ctx, u, id)
}

func TestReaderPinsRunningOutputAndRechecksRule(t *testing.T) {
	t.Parallel()
	for _, remove := range []bool{false, true} {
		rig := newJobReadFixture(t)
		source := new(pinnedSource)
		source.state.ID = latestID
		source.after = func() { rig.rules.missing = remove; rig.states.state.ID = "newer" }
		source.outputs = []outputshare.Output{{Name: "count", Secret: false, Value: []byte("1"), HoldsSecret: false}}
		reader, err := outputsharesvc.NewReader(
			outputsharesvc.ReaderConfig{
				States:  rig.states,
				Checker: rig.checker,
				Sources: map[string]outputshare.Outputs{"opentofu": source},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		got, err := reader.Read(t.Context(), rig.request.Caller, rig.request.Producer.Unit)
		if remove {
			if !errors.Is(err, identity.ErrDenied) || len(got.Outputs) != 0 {
				t.Fatalf("removed rule: %+v, %v", got, err)
			}
		} else if err != nil || !got.UpdateRunning || got.StateID != latestID || source.gotID != latestID || len(got.Outputs) != 1 {
			t.Fatalf("pinned result: %+v, %v", got, err)
		}
		checkPinnedCounts(t, rig, source)
	}
}

func checkPinnedCounts(t *testing.T, rig *jobReadFixture, source *pinnedSource) {
	t.Helper()
	if len(rig.audit.entries) != 1 {
		t.Fatalf("got %d entries for one read", len(rig.audit.entries))
	}
	if source.reads != 1 {
		t.Fatalf("loaded %d checkpoints", source.reads)
	}
}

func TestReaderCheckpointRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		noRule   bool
		noGrant  bool
		stateErr error
		want     error
	}{
		{"no checkpoint", false, false, nil, outputsharesvc.ErrNoState},
		{"deleted producer", false, false, outputshare.ErrUnknownProducer, outputshare.ErrUnknownProducer},
		{"no rule before no checkpoint", true, false, nil, identity.ErrDenied},
		{"no grant before no checkpoint", false, true, nil, identity.ErrDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newJobReadFixture(t)
			rig.rules.missing = tc.noRule
			if tc.noGrant {
				rig.authz.errs[identity.ActionUnitReadOutputs] = identity.ErrDenied
			}
			source := new(pinnedSource)
			source.stateErr = tc.stateErr
			source.after = func() { t.Fatal("read the blob of a refused checkpoint") }
			reader, err := outputsharesvc.NewReader(
				outputsharesvc.ReaderConfig{
					States:  rig.states,
					Checker: rig.checker,
					Sources: map[string]outputshare.Outputs{"opentofu": source},
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			got, err := reader.Read(t.Context(), rig.request.Caller, rig.request.Producer.Unit)
			if !errors.Is(err, tc.want) || len(got.Outputs) != 0 {
				t.Fatalf("got %+v, %v; want %v", got, err, tc.want)
			}
		})
	}
}
