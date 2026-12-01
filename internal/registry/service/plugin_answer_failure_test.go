package service_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// answerFailureWant is the expected result of one row: the number of entries in
// the namespace and in the installation scope, and the outcome and the reason of
// each entry.
type answerFailureWant struct {
	inNs, inSrv int
	outcome     audit.Outcome
	reason      string
}

// checkAnswerFailureEntry fails the test when en is not an entry of the publish
// action of the test subject with the outcome and the reason of want.
func checkAnswerFailureEntry(t *testing.T, en audit.Entry, want answerFailureWant) {
	t.Helper()

	if en.Outcome != want.outcome || en.Reason != want.reason ||
		en.Action != string(identity.ActionRegistryPublish) || en.Subject != subject {
		t.Fatalf("entry = %q %q %q %q, want outcome %q, reason %q, the publish action, subject %s",
			en.Outcome, en.Reason, en.Action, en.Subject, want.outcome, want.reason, subject)
	}
}

// TestRecordPluginAnswerFailure proves the failure entry of a plugin publish
// whose answer cannot be made: a namespace that exists gets one failure entry
// in its own audit log, a namespace that cannot be read gets one in the
// installation scope, a caller without the publish action writes a denial in the
// installation scope and nothing in the namespace, and a caller with no subject
// writes nothing. Each entry has the publish action, its outcome and its fixed
// reason. It fails when the audit write of a branch or the check of the action is
// removed.
func TestRecordPluginAnswerFailure(t *testing.T) {
	t.Parallel()

	failed := func(inNs, inSrv int) answerFailureWant {
		return answerFailureWant{
			inNs: inNs, inSrv: inSrv, outcome: audit.OutcomeFailure, reason: service.ReasonPluginAnswerFailed,
		}
	}
	none := answerFailureWant{inNs: 0, inSrv: 0, outcome: "", reason: ""}

	tests := []struct {
		name   string
		caller *service.Caller
		ns     namespace.Name
		denied bool
		want   answerFailureWant
	}{
		{"a namespace that exists, caller with the publish action", callerOf(subject), acme, false, failed(1, 0)},
		{"a namespace that does not exist", callerOf(subject), "nowhere", false, failed(0, 1)},
		{
			"guard: a caller without the publish action", callerOf(subject), acme, true,
			answerFailureWant{inNs: 0, inSrv: 1, outcome: audit.OutcomeDenied, reason: "publish-denied"},
		},
		{"a caller with no subject", callerOf(""), acme, false, none},
		{"no caller", nil, acme, false, none},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			authz := testAuthz{deny: nil}
			if tt.denied {
				authz = testAuthz{deny: map[string]bool{subject: true}}
			}

			e := dlNewAuthz(t, nil, authz)

			e.svc.RecordPluginAnswerFailure(context.Background(), tt.caller, tt.ns)

			inNs, inSrv := dlEntries(e), e.aud.serverEntries()
			if len(inNs) != tt.want.inNs || len(inSrv) != tt.want.inSrv {
				t.Fatalf("entries in the namespace = %d (%+v), in the installation scope = %d (%+v), want %d and %d",
					len(inNs), inNs, len(inSrv), inSrv, tt.want.inNs, tt.want.inSrv)
			}

			for _, en := range append(inNs, inSrv...) {
				checkAnswerFailureEntry(t, en, tt.want)
			}
		})
	}
}
