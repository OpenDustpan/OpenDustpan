package triggers_test

import (
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/trigger"
)

// errLimitsDown is a failed read of the trigger limits.
var errLimitsDown = errors.New("limit read down")

// sourceFull returns a usage where the unit has room and the source does not.
func sourceFull() trigger.LimitUsage {
	return trigger.LimitUsage{UnitLimit: 2, UnitCount: 1, SourceLimit: 3, SourceCount: 3}
}

// unitFull returns a usage where the unit is at its limit.
func unitFull() trigger.LimitUsage {
	return trigger.LimitUsage{UnitLimit: 2, UnitCount: 2, SourceLimit: 3, SourceCount: 0}
}

// guardedRig returns a rig whose audit entries the test reads.
func guardedRig(t *testing.T, holds ...string) (*rig, *recordingAudit) {
	t.Helper()

	records := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	r := newRigGuarded(t, newAuthorizer(holds...), slog.New(slog.DiscardHandler), nil,
		guardOptions{records: records, limiter: writingLimiter()})

	return r, records
}

func (r *rig) storeWrites() int {
	r.store.mu.Lock()
	defer r.store.mu.Unlock()

	return r.store.writes
}

// TestHandlerRefusesSaveAboveLimit sends each save that is above a limit
// straight to the HTTP adapter. The manager reads limits with room and the
// fake store has no limits, so only the check of the adapter can refuse the
// save. The refusal writes the same one entry as a refusal of the store.
func TestHandlerRefusesSaveAboveLimit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, method, path, body, reason string
		usage                            trigger.LimitUsage
	}{
		{
			"create at the unit limit", http.MethodPost, basePath, scheduleDoc, "trigger limit of the unit is 2",
			unitFull(),
		},
		{
			"create a follower at the source limit", http.MethodPost, basePath,
			`{"kind":"follows","source":{"id":"` + appID + `"}}`, "follower limit of the source is 3", sourceFull(),
		},
		{
			"move a follower to a source at its limit", http.MethodPut, basePath + "/trg-move",
			`{"kind":"follows","source":{"id":"` + appID + `"}}`, "follower limit of the source is 3", sourceFull(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r, records := guardedRig(t, holdsAll()...)
			r.store.plant(trigger.Trigger{
				ID: "trg-move", Unit: unitNet(), Kind: trigger.KindFollows,
				Frequency: trigger.Frequency{Preset: "", Cron: ""}, Source: graphUnit("opentofu", "ws-9"),
				Enabled: true, LastSaver: ada, LastSaverID: "prn-" + ada,
			})
			r.limits.set(tc.usage, nil)

			code, body, _ := do(t, r, tc.method, tc.path, tc.body)
			checkLimitDenial(t, records.denied(), limitAnswer{code: code, body: body}, tc.method, tc.reason)

			if r.storeWrites() != 0 || r.managerLimits.count() != 0 {
				t.Fatalf("writes = %d, manager reads = %d, want no write and no call of the manager",
					r.storeWrites(), r.managerLimits.count())
			}
		})
	}
}

// TestHandlerLimitReadFailsClosed checks that a failed read of the limits in
// the adapter refuses the save before the manager is called.
func TestHandlerLimitReadFailsClosed(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		usage trigger.LimitUsage
		err   error
	}{
		{"read error", trigger.LimitUsage{UnitLimit: 0, UnitCount: 0, SourceLimit: 0, SourceCount: 0}, errLimitsDown},
		{"limit that is not positive", trigger.LimitUsage{UnitLimit: 0, UnitCount: 0, SourceLimit: 5, SourceCount: 0}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r, records := guardedRig(t, holdsAll()...)
			r.limits.set(tc.usage, tc.err)

			code, body, _ := do(t, r, http.MethodPost, basePath, scheduleDoc)
			if code != http.StatusInternalServerError {
				t.Fatalf("status = %d %s, want 500", code, body)
			}

			if r.storeWrites() != 0 || r.managerLimits.count() != 0 || len(records.denied()) != 0 {
				t.Fatalf("writes = %d, manager reads = %d, denied = %d, want none", r.storeWrites(),
					r.managerLimits.count(), len(records.denied()))
			}
		})
	}
}

// TestHandlerCountsNoUnreadableSource checks that the adapter refuses a
// source that the caller cannot read before it counts its followers: a limit
// answer would tell the caller about the followers of that unit.
func TestHandlerCountsNoUnreadableSource(t *testing.T) {
	t.Parallel()

	holds := slices.DeleteFunc(holdsAll(), func(c string) bool { return c == "unit:read pulumi:acme/app" })
	r, records := guardedRig(t, holds...)
	r.limits.set(sourceFull(), nil)

	code, body, _ := do(t, r, http.MethodPost, basePath, `{"kind":"follows","source":{"id":"`+appID+`"}}`)
	if code != http.StatusForbidden || !strings.Contains(body, "access.denied") {
		t.Fatalf("status = %d %s, want 403 access.denied", code, body)
	}

	if r.limits.count() != 0 || r.managerLimits.count() != 0 || r.storeWrites() != 0 {
		t.Fatalf("limit reads = %d and %d, writes = %d, want none", r.limits.count(), r.managerLimits.count(),
			r.storeWrites())
	}

	denied := records.denied()
	if len(denied) != 1 || denied[0].Action != "unit:read" {
		t.Fatalf("denied = %+v, want one unit:read refusal", denied)
	}
}

// TestManagerLimitRefusalAuditedOnce checks that a refusal of the manager,
// with an adapter whose read shows room, writes one denied entry.
func TestManagerLimitRefusalAuditedOnce(t *testing.T) {
	t.Parallel()

	r, records := guardedRig(t, holdsAll()...)
	r.managerLimits.set(unitFull(), nil)

	code, body, _ := do(t, r, http.MethodPost, basePath, scheduleDoc)
	checkLimitDenial(t, records.denied(), limitAnswer{code: code, body: body}, http.MethodPost,
		"trigger limit of the unit is 2")

	if r.storeWrites() != 0 || r.limits.count() != 1 {
		t.Fatalf("writes = %d, adapter reads = %d, want no write and one read", r.storeWrites(), r.limits.count())
	}
}
