package inventory_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

func TestReleaseUsesForcedUnlockGates(t *testing.T) {
	t.Parallel()
	for _, rf := range guardRefusals() {
		t.Run(rf.name, func(t *testing.T) {
			t.Parallel()
			log := newTestAudit()
			guard := newRecordingGuard(rf.err)
			h := newReleaseHandlerWithAuth(
				t,
				wrongIDReader{Reader: nil, row: releaseUnit()},
				"",
				log,
				holdAccess{auth: releaseCaller{tokenAuthenticator{}}, guard: guard, sessions: nil},
			)
			var svc releaseStub
			rec := postHold(t, registeredHolds(t, h, log, &svc), releaseBody)
			if rec.Code != rf.status || svc.calls != 0 || len(guard.seen) != 1 || len(log.entries) != 1 {
				t.Fatalf(
					"status %d, releases %d, checks %d, audit entries %d",
					rec.Code,
					svc.calls,
					len(guard.seen),
					len(log.entries),
				)
			}
			got := guard.seen[0]
			if got.Operation != gate.OperationUnlock || got.Action != identity.ActionUnitWriteForced ||
				got.Source != gate.SourceAPI ||
				got.Unit.UnitID() != "ws-1" {
				t.Fatalf("wrong state gate request: %+v", got)
			}
			checkRefusalBody(t, rec, rf)
		})
	}
}

func TestReleaseFailsClosedWhenGuardIsDown(t *testing.T) {
	t.Parallel()
	var svc releaseStub
	log := newTestAudit()
	h := newReleaseHandlerWithAuth(
		t,
		wrongIDReader{Reader: nil, row: releaseUnit()},
		"",
		log,
		holdAccess{auth: releaseCaller{tokenAuthenticator{}}, guard: newRecordingGuard(errGuardDown), sessions: nil},
	)
	rec := postHold(t, registeredHolds(t, h, log, &svc), releaseBody)
	if rec.Code != http.StatusServiceUnavailable || svc.calls != 0 {
		t.Fatalf("status %d, releases %d", rec.Code, svc.calls)
	}
}
