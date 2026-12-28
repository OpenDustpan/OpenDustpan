package outputsharesvc_test

import (
	"encoding/json"
	"testing"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

func TestAllowedReadWritesNoDenial(t *testing.T) {
	t.Parallel()
	f := newJobReadFixture(t)
	ctx := deniedReadContext(t, readRecorder(t, f.checkerRig), "192.0.2.9:8080", "reader", "req-a")
	source := &recordingSource{
		outputs: []outputshare.Output{{Name: "count", Secret: false, Value: json.RawMessage("42"), HoldsSecret: false}},
		err:     nil,
		reads:   0,
		gotID:   "",
	}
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
	f.rules.missing = true
	_, err = reader.Read(ctx, f.request.Caller, f.request.Producer.Unit)
	wantDenial(t, err, outputshare.CheckRule, identity.ErrDenied)
	f.rules.missing = false
	result, err := reader.Read(ctx, f.request.Caller, f.request.Producer.Unit)
	if err != nil || source.reads != 1 || len(result.Outputs) != 1 || string(result.Outputs[0].Value) != "42" {
		t.Fatalf("read after save = %+v, %v", result, err)
	}
	if len(f.audit.entries) != 2 || f.audit.entries[0].Outcome != audit.OutcomeDenied ||
		f.audit.entries[1].Outcome != audit.OutcomeSuccess {
		t.Fatalf("entries = %+v", f.audit.entries)
	}
}
