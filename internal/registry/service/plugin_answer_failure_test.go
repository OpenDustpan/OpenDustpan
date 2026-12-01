package service_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestRecordPluginAnswerFailure proves the failure entry of a plugin publish
// whose answer cannot be made: a namespace that exists gets one failure entry
// in its own audit log, a namespace that cannot be read gets one in the
// installation scope, and a caller with no subject writes nothing. Each entry
// has the outcome failure, the publish action and the fixed reason. It fails
// when the audit write of a branch is removed.
func TestRecordPluginAnswerFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		caller    *service.Caller
		ns        namespace.Name
		wantInNs  int
		wantInSrv int
	}{
		{name: "a namespace that exists", caller: callerOf(subject), ns: acme, wantInNs: 1, wantInSrv: 0},
		{name: "a namespace that does not exist", caller: callerOf(subject), ns: "nowhere", wantInNs: 0, wantInSrv: 1},
		{name: "a caller with no subject", caller: callerOf(""), ns: acme, wantInNs: 0, wantInSrv: 0},
		{name: "no caller", caller: nil, ns: acme, wantInNs: 0, wantInSrv: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := dlNew(t, nil)

			e.svc.RecordPluginAnswerFailure(context.Background(), tt.caller, tt.ns)

			inNs, inSrv := dlEntries(e), e.aud.serverEntries()
			if len(inNs) != tt.wantInNs || len(inSrv) != tt.wantInSrv {
				t.Fatalf("entries in the namespace = %d (%+v), in the installation scope = %d (%+v), want %d and %d",
					len(inNs), inNs, len(inSrv), inSrv, tt.wantInNs, tt.wantInSrv)
			}

			for _, en := range append(inNs, inSrv...) {
				if en.Outcome != audit.OutcomeFailure || en.Reason != service.ReasonPluginAnswerFailed ||
					en.Action != string(identity.ActionRegistryPublish) || en.Subject != subject {
					t.Fatalf("entry = %q %q %q %q, want outcome failure, reason %q, the publish action, subject %s",
						en.Outcome, en.Reason, en.Action, en.Subject, service.ReasonPluginAnswerFailed, subject)
				}
			}
		})
	}
}
